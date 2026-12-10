package session

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/manager"

	"github.com/kagent-dev/kagent/go/core/internal/database"
	"github.com/kagent-dev/kagent/go/pkg/logging"
	"github.com/kagent-dev/kagent/go/pkg/telemetry/conv"
)

var _ manager.Runnable = (*ActorWorkflow)(nil)
var _ manager.LeaderElectionRunnable = (*ActorWorkflow)(nil)

// Every API replica can process idle work; PostgreSQL grants each claim once.
func (*ActorWorkflow) NeedLeaderElection() bool { return false }

// Start suspends idle sessions to VOLUMES independently of task publication,
// whether a turn settled or the runtime reported an idle wakeup. Startup and
// periodic recovery scans discover work missed by local signals and expired claims.
// Workers drain claims with bounded concurrency; task reads never wait for them.
func (w *ActorWorkflow) Start(ctx context.Context) error {
	counter, err := newWorkClaimCounter(ctx, w.meterProvider,
		conv.KagentSessionQuiescenceClaimed, conv.KagentSessionQuiescenceClaimedUnit, conv.KagentSessionQuiescenceClaimedDescription)
	if err != nil {
		return err
	}
	// Keep worker handoffs distinct from settlement hints for attribution.
	handoff := make(chan struct{}, 1)
	var workers sync.WaitGroup
	workers.Go(func() { w.runResumeRecoveries(ctx) })
	for range 4 {
		workers.Go(func() {
			timer := time.NewTimer(w.recoveryInterval)
			defer timer.Stop()
			trigger := workStartup
			for ctx.Err() == nil {
				work, err := w.store.ClaimSessionQuiescence(ctx, w.quiescenceLease())
				if err == nil {
					// Hand off a hint before runtime I/O so a single settlement
					// burst can enlist all workers, even if this actor is slow.
					select {
					case handoff <- struct{}{}:
					default:
					}
					recordWorkClaim(ctx, counter, trigger)
					trigger.logRecoveryClaim(ctx, operationSessionQuiescence, w.recoveryInterval, slog.String("session_id", work.Session.GetId()))
					trigger = workBacklog
					w.quiesceIdleSession(ctx, work)
					continue
				}
				delay := min(time.Second, w.recoveryInterval)
				nextTrigger := workRetry
				if errors.Is(err, database.ErrNotFound) {
					pending, pendingErr := w.store.HasPendingSessionQuiescence(ctx)
					if pendingErr != nil {
						err = pendingErr
					} else if !pending {
						delay = w.recoveryInterval
						nextTrigger = workRecovery
					}
				}
				if !errors.Is(err, database.ErrNotFound) && ctx.Err() == nil {
					logging.FromContext(ctx).ErrorContext(ctx, "claim runtime boundary", "error", err)
				}
				timer.Reset(delay)
				select {
				case <-ctx.Done():
					return
				case <-timer.C:
					trigger = nextTrigger
				case <-w.quiescenceWake:
					trigger = workSignal
				case <-handoff:
					trigger = workBacklog
				}
			}
		})
	}
	workers.Wait()
	return nil
}

const (
	// defaultSuspendTimeout bounds one suspension attempt when no timeout is configured.
	defaultSuspendTimeout = 90 * time.Second
	// quiescenceLeaseMargin keeps the claim lease 30s longer than the attempt
	// deadline so a worker that takes over the claim does not overlap this
	// attempt. Substrate cannot reject a late SuspendActor from an old claim.
	quiescenceLeaseMargin = 30 * time.Second
)

func (w *ActorWorkflow) quiescenceLease() time.Duration {
	return w.suspendTimeout + quiescenceLeaseMargin
}

// quiesceIdleSession serves idle, post-turn, and drain suspension alike.
func (w *ActorWorkflow) quiesceIdleSession(ctx context.Context, work *database.SessionQuiescence) {
	runtimeCtx, cancel := context.WithTimeout(ctx, w.suspendTimeout)
	snapshot, err := w.suspendRuntime(runtimeCtx, work.Session, work.UpgradeTarget, work.TaskID != "")
	cancel()
	if err != nil {
		// Keep admission closed. Once the lease expires, a worker takes the
		// claim over and repeats the reentrant suspension.
		if ctx.Err() == nil {
			// Shutdown cancels suspensions without a failure.
			w.quiescenceFailures.Add(ctx, 1)
		}
		logging.FromContext(ctx).ErrorContext(ctx, "runtime boundary outcome unknown", "session_id", work.Session.Id, "version", work.Version, "error", err)
		return
	}
	// Keep a known snapshot until its reference is stored. Retry database failures
	// without repeating runtime work; give shutdown one bounded completion attempt.
	for delay := 100 * time.Millisecond; ; delay = min(2*delay, 5*time.Second) {
		finishCtx, finishCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		err = w.store.FinishSessionQuiescence(finishCtx, work, snapshot)
		finishCancel()
		if err == nil {
			return
		}
		logging.FromContext(ctx).ErrorContext(ctx, "record idle runtime outcome", "session_id", work.Session.Id, "version", work.Version, "error", err)
		if errors.Is(err, database.ErrNotFound) || errors.Is(err, database.ErrConflict) {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
	}
}
