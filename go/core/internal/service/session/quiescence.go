package session

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	ateapipb "go.ate.dev/substrate/api/ateapi/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"sigs.k8s.io/controller-runtime/pkg/manager"

	"github.com/kagent-dev/kagent/go/core/internal/database"
	"github.com/kagent-dev/kagent/go/core/internal/substrate"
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
				work, err := w.store.ClaimSessionQuiescence(ctx)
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

// quiesceAttemptTimeout bounds one suspension attempt. It ends 30s before the
// claim lease, so a worker that takes over the claim does not overlap this
// attempt. Substrate cannot reject a late SuspendActor from an old claim.
const quiesceAttemptTimeout = database.SessionQuiescenceLease - 30*time.Second

// maxStrandedSuspendAttempts is the number of expired-lease takeovers allowed
// before a persistently failing suspension is retired without a snapshot, so
// cancellation and deletion cannot stay blocked forever.
const maxStrandedSuspendAttempts = 3

func isGRPCNotFound(err error) bool {
	st, ok := status.FromError(err)
	return ok && st.Code() == codes.NotFound
}

// quiesceIdleSession serves post-turn and idle-report suspension alike.
func (w *ActorWorkflow) quiesceIdleSession(ctx context.Context, work *database.SessionQuiescence) {
	runtimeCtx, cancel := context.WithTimeout(substrate.WithCallerDeadline(ctx), quiesceAttemptTimeout)
	snapshot, err := w.suspendRuntime(runtimeCtx, work.Session, work.UpgradeTarget, work.TaskID != "")
	cancel()
	if err != nil {
		if ctx.Err() == nil {
			// Shutdown cancels suspensions without a failure.
			w.quiescenceFailures.Add(ctx, 1)
		}
		if isGRPCNotFound(err) {
			// There is no Actor to suspend, now or later. Retiring the claim
			// unblocks cancellation and deletion instead of retrying every lease
			// interval against a missing Actor.
			w.retireQuiescence(ctx, work, "missing actor", err)
			return
		}
		if ctx.Err() == nil && work.ReconcileAttempts >= maxStrandedSuspendAttempts {
			w.handleExhaustedQuiescence(ctx, work, err)
			return
		}
		// Keep admission closed. Once the lease expires, a worker takes the
		// claim over and repeats the reentrant suspension.
		logging.FromContext(ctx).ErrorContext(ctx, "runtime boundary outcome unknown", "session_id", work.Session.Id, "version", work.Version, "error", err)
		return
	}
	w.finishQuiescence(ctx, work, snapshot)
}

// handleExhaustedQuiescence inspects the Actor once before abandoning a
// suspension that failed across maxStrandedSuspendAttempts lease takeovers.
// A CRASHED Actor keeps its claim for crash recovery, and a completed SUSPENDED
// Actor still records its snapshot; otherwise the claim is retired without a
// snapshot so CancelTask and DeleteSession are not blocked indefinitely.
func (w *ActorWorkflow) handleExhaustedQuiescence(ctx context.Context, work *database.SessionQuiescence, suspendErr error) {
	checkCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	revision, revErr := w.store.GetRuntimeRevision(checkCtx, work.Session.GetPreparedRevision())
	if revErr == nil {
		atespace, name := revision.ActorTemplateAtespace, substrate.ActorName(work.Session.GetId())
		actor, getErr := w.actors.GetActor(checkCtx, atespace, name)
		if isGRPCNotFound(getErr) {
			w.retireQuiescence(ctx, work, "missing actor", getErr)
			return
		}
		if getErr == nil && w.verifyActor(checkCtx, work.Session, revision, actor) == nil {
			switch actor.GetStatus().GetState() {
			case ateapipb.ActorState_ACTOR_STATE_CRASHED:
				// Leave crashed runtimes to crash recovery instead of retiring.
				logging.FromContext(ctx).WarnContext(ctx, "keeping quiescence claim for crashed actor",
					"session_id", work.Session.Id, "version", work.Version, "attempts", work.ReconcileAttempts, "error", suspendErr)
				return
			case ateapipb.ActorState_ACTOR_STATE_SUSPENDED:
				snapshot := substrate.LatestActorSnapshot(actor)
				uri := substrate.SnapshotURI(snapshot)
				if uri != "" &&
					snapshot.GetFidelity() == ateapipb.SnapshotFidelity_SNAPSHOT_FIDELITY_VOLUMES &&
					snapshot.GetDurableSnapshot().GetState() == ateapipb.SnapshotStorageState_SNAPSHOT_STORAGE_STATE_COMPLETED {
					w.finishQuiescence(ctx, work, &database.SessionTaskSnapshot{
						Atespace: atespace,
						URI:      uri,
						Fidelity: snapshot.GetFidelity().String(),
					})
					return
				}
				if work.TaskID == "" && uri == "" {
					w.finishQuiescence(ctx, work, nil)
					return
				}
			}
		}
	}

	logging.FromContext(ctx).ErrorContext(ctx, "abandoning stranded quiescence after repeated failures",
		"session_id", work.Session.Id, "version", work.Version, "attempts", work.ReconcileAttempts, "error", suspendErr)
	w.retireQuiescence(ctx, work, "abandoned after repeated failures", suspendErr)
}

func (w *ActorWorkflow) retireQuiescence(ctx context.Context, work *database.SessionQuiescence, reason string, cause error) {
	retireCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	err := w.store.RetireSessionQuiescence(retireCtx, work)
	cancel()
	if err != nil {
		if errors.Is(err, database.ErrNotFound) {
			return
		}
		logging.FromContext(ctx).ErrorContext(ctx, "retire stranded quiescence",
			"session_id", work.Session.Id, "version", work.Version, "reason", reason, "cause", cause, "error", err)
		return
	}
	logging.FromContext(ctx).InfoContext(ctx, "retired stranded quiescence",
		"session_id", work.Session.Id, "version", work.Version, "reason", reason, "attempts", work.ReconcileAttempts)
}

func (w *ActorWorkflow) finishQuiescence(ctx context.Context, work *database.SessionQuiescence, snapshot *database.SessionTaskSnapshot) {
	// Keep a known snapshot until its reference is stored. Retry database failures
	// without repeating runtime work; give shutdown one bounded completion attempt.
	for delay := 100 * time.Millisecond; ; delay = min(2*delay, 5*time.Second) {
		finishCtx, finishCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		err := w.store.FinishSessionQuiescence(finishCtx, work, snapshot)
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
