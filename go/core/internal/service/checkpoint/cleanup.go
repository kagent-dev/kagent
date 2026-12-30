package checkpoint

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	semconv "go.opentelemetry.io/otel/semconv/v1.43.0"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"sigs.k8s.io/controller-runtime/pkg/manager"

	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
	"github.com/kagent-dev/kagent/go/core/internal/database"
	"github.com/kagent-dev/kagent/go/core/internal/service/serviceerrors"
	"github.com/kagent-dev/kagent/go/core/internal/version"
	"github.com/kagent-dev/kagent/go/pkg/logging"
	"github.com/kagent-dev/kagent/go/pkg/telemetry/conv"
)

const (
	cleanupPageSize = 100
	// unsharedGrace is how long a checkpoint saved for a share may go without a
	// share naming it before it is removed. Making a share takes well under a
	// minute; the margin covers a slow snapshot.
	unsharedGrace = 10 * time.Minute
	// abandonedGrace is how long a checkpoint saved for a share may stay
	// CREATING before its save is taken to have been interrupted. A save takes
	// seconds, and the Session accepts no turn until it ends.
	abandonedGrace = time.Minute
	// messageShareSaveInterrupted is the failure recorded on such a checkpoint.
	messageShareSaveInterrupted = "Saving the conversation state for sharing was interrupted"
	// cleanupTimeout bounds one checkpoint's Substrate and database calls so a
	// stuck one cannot hold up the rest of the pass.
	cleanupTimeout = 30 * time.Second
)

type cleanupStore interface {
	removalStore
	ListDeletingSessionCheckpoints(context.Context, string, int) ([]database.DeletingSessionCheckpoint, error)
	DiscardUnsharedCheckpoints(context.Context, time.Duration, int) (int, error)
	ListAbandonedShareCheckpoints(context.Context, time.Duration, int) ([]database.AbandonedShareCheckpoint, error)
	FinalizeSessionCheckpoint(ctx context.Context, id, tagUID, snapshotURI, failure string) (*apiv1.Checkpoint, error)
}

// CleanupWorker removes the tag and row of checkpoints whose owner deleted them
// while a fork still started from them, once no fork does. It also finishes a
// deletion whose tag removal failed and was never retried, removes checkpoints
// saved for a share that was never stored, and fails those whose save was
// interrupted, which would otherwise block their Session for good.
type CleanupWorker struct {
	store    cleanupStore
	tags     removalTags
	interval time.Duration
	metrics  *cleanupMetrics
}

var (
	_ manager.Runnable               = (*CleanupWorker)(nil)
	_ manager.LeaderElectionRunnable = (*CleanupWorker)(nil)
	_ cleanupStore                   = (*database.Client)(nil)
)

// NewCleanupWorker sweeps at startup and then every interval. The interval
// bounds how long a deleted checkpoint's tag outlives the last fork that started
// from it, and how long a share save interrupted by a stopped controller blocks
// its Session.
func NewCleanupWorker(store cleanupStore, tags removalTags, interval time.Duration, provider metric.MeterProvider) (*CleanupWorker, error) {
	if interval <= 0 {
		return nil, fmt.Errorf("checkpoint cleanup interval must be positive")
	}
	metrics, err := newCleanupMetrics(provider)
	if err != nil {
		return nil, err
	}
	return &CleanupWorker{store: store, tags: tags, interval: interval, metrics: metrics}, nil
}

func (*CleanupWorker) NeedLeaderElection() bool { return true }

func (w *CleanupWorker) Start(ctx context.Context) error {
	defer w.metrics.pending.Store(nil)
	ticker := time.NewTicker(w.interval)
	defer ticker.Stop()
	for {
		w.sweep(ctx)
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

// sweep visits every removable checkpoint once. A checkpoint that fails is left
// for the next pass and does not stop the ones after it.
func (w *CleanupWorker) sweep(ctx context.Context) {
	w.failAbandoned(ctx)
	// Before listing, so what it discards is removed in this same pass.
	if _, err := w.store.DiscardUnsharedCheckpoints(ctx, unsharedGrace, cleanupPageSize); err != nil && ctx.Err() == nil {
		logging.FromContext(ctx).ErrorContext(ctx, "discard unshared checkpoints", "error", err)
	}
	var afterID string
	var pending int64
	for ctx.Err() == nil {
		started := time.Now()
		checkpoints, err := w.store.ListDeletingSessionCheckpoints(ctx, afterID, cleanupPageSize)
		w.metrics.recordDuration(ctx, conv.KagentGCStageDiscovery, time.Since(started), err)
		if err != nil {
			if ctx.Err() == nil {
				logging.FromContext(ctx).ErrorContext(ctx, "list deleted checkpoints", "error", err)
			}
			return
		}
		for _, checkpoint := range checkpoints {
			if err := w.remove(ctx, checkpoint); err != nil {
				pending++
			}
		}
		if len(checkpoints) < cleanupPageSize {
			break
		}
		afterID = checkpoints[len(checkpoints)-1].ID
	}
	if ctx.Err() == nil {
		w.metrics.recordPending(pending)
	}
}

// failAbandoned records as failed the checkpoints saved for a share whose save
// was interrupted, removing any tag the save left first, as a save that fails
// does. They are then discarded like any other checkpoint no share names.
func (w *CleanupWorker) failAbandoned(ctx context.Context) {
	abandoned, err := w.store.ListAbandonedShareCheckpoints(ctx, abandonedGrace, cleanupPageSize)
	if err != nil {
		if ctx.Err() == nil {
			logging.FromContext(ctx).ErrorContext(ctx, "list abandoned share checkpoints", "error", err)
		}
		return
	}
	for _, checkpoint := range abandoned {
		if err := w.failOne(ctx, checkpoint); err != nil && ctx.Err() == nil {
			logging.FromContext(ctx).ErrorContext(ctx, "fail abandoned share checkpoint", "checkpoint_id", checkpoint.ID, "error", err)
		}
	}
}

func (w *CleanupWorker) failOne(ctx context.Context, checkpoint database.AbandonedShareCheckpoint) error {
	attempt, cancel := context.WithTimeout(ctx, cleanupTimeout)
	defer cancel()
	if err := w.tags.DeleteTag(attempt, checkpoint.Atespace, tagName(checkpoint.ID), ""); err != nil && status.Code(err) != codes.NotFound {
		return fmt.Errorf("delete snapshot tag: %w", err)
	}
	// A save that ended meanwhile has recorded its own result.
	if _, err := w.store.FinalizeSessionCheckpoint(attempt, checkpoint.ID, "", "", messageShareSaveInterrupted); err != nil && !errors.Is(err, database.ErrNotFound) {
		return err
	}
	return nil
}

func (w *CleanupWorker) remove(ctx context.Context, checkpoint database.DeletingSessionCheckpoint) error {
	started := time.Now()
	attempt, cancel := context.WithTimeout(ctx, cleanupTimeout)
	defer cancel()
	err := removeCheckpoint(attempt, w.store, w.tags, checkpoint)
	w.metrics.recordDuration(ctx, conv.KagentGCStageCollection, time.Since(started), err)
	if err != nil && ctx.Err() == nil {
		// A checkpoint that can never be removed, such as one whose tag was
		// replaced, fails every pass. The pending gauge reports it; an error a
		// minute would only repeat it.
		logging.FromContext(ctx).DebugContext(ctx, "remove deleted checkpoint", "checkpoint_id", checkpoint.ID, "error", err)
	}
	return err
}

const errorTypeOther = "_OTHER"

// statusCodes names this service's own failures the way gRPC does, so a
// checkpoint that fails for kagent's reasons is as legible as one Substrate
// refused.
var statusCodes = map[serviceerrors.Code]codes.Code{
	serviceerrors.CodeInvalidArgument:    codes.InvalidArgument,
	serviceerrors.CodeUnauthenticated:    codes.Unauthenticated,
	serviceerrors.CodePermissionDenied:   codes.PermissionDenied,
	serviceerrors.CodeNotFound:           codes.NotFound,
	serviceerrors.CodeAlreadyExists:      codes.AlreadyExists,
	serviceerrors.CodeFailedPrecondition: codes.FailedPrecondition,
	serviceerrors.CodeResourceExhausted:  codes.ResourceExhausted,
	serviceerrors.CodeAborted:            codes.Aborted,
	serviceerrors.CodeUnavailable:        codes.Unavailable,
	serviceerrors.CodeInternal:           codes.Internal,
}

type cleanupMetrics struct {
	pending  atomic.Pointer[int64]
	duration metric.Float64Histogram
}

func newCleanupMetrics(provider metric.MeterProvider) (*cleanupMetrics, error) {
	if provider == nil {
		return nil, fmt.Errorf("checkpoint cleanup metrics require a meter provider")
	}
	meter := provider.Meter("github.com/kagent-dev/kagent/go/core/internal/service/checkpoint",
		metric.WithInstrumentationVersion(version.Version))
	duration, err := meter.Float64Histogram(conv.KagentCheckpointGCDuration,
		metric.WithUnit(conv.KagentCheckpointGCDurationUnit),
		metric.WithDescription(conv.KagentCheckpointGCDurationDescription),
		metric.WithExplicitBucketBoundaries(0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60))
	if err != nil {
		return nil, fmt.Errorf("create checkpoint GC duration metric: %w", err)
	}
	metrics := &cleanupMetrics{duration: duration}
	_, err = meter.Int64ObservableGauge(conv.KagentCheckpointGCPending,
		metric.WithUnit(conv.KagentCheckpointGCPendingUnit),
		metric.WithDescription(conv.KagentCheckpointGCPendingDescription),
		metric.WithInt64Callback(func(_ context.Context, observer metric.Int64Observer) error {
			if count := metrics.pending.Load(); count != nil {
				observer.Observe(*count)
			}
			return nil
		}))
	if err != nil {
		return nil, fmt.Errorf("create checkpoint GC pending metric: %w", err)
	}
	return metrics, nil
}

func (m *cleanupMetrics) recordPending(count int64) {
	m.pending.Store(&count)
}

func (m *cleanupMetrics) recordDuration(ctx context.Context, stage string, duration time.Duration, err error) {
	if ctx.Err() != nil {
		return
	}
	attributes := []attribute.KeyValue{conv.KagentGCStageKey.String(stage)}
	if err != nil {
		errorType := errorTypeOther
		if st, ok := status.FromError(err); ok && st.Code() >= codes.Canceled && st.Code() <= codes.Unauthenticated {
			// A Substrate failure, reported as Substrate named it.
			errorType = st.Code().String()
		} else if code, ok := statusCodes[serviceerrors.CodeOf(err)]; ok {
			errorType = code.String()
		}
		attributes = append(attributes, semconv.ErrorTypeKey.String(errorType))
	}
	m.duration.Record(ctx, duration.Seconds(), metric.WithAttributes(attributes...))
}
