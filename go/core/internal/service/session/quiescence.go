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

// Start suspends idle sessions to VOLUMES independently of task publication.
// Startup and periodic recovery scans discover work missed by local signals.
// Workers drain claims with bounded concurrency; task reads never wait for them.
// After ctx ends no new work is claimed, and Start returns once the claimed
// suspensions finish or their shutdown grace ends.
func (w *ActorWorkflow) Start(ctx context.Context) error {
	counter, err := newWorkClaimCounter(ctx, w.meterProvider,
		conv.KagentSessionQuiescenceClaimed, conv.KagentSessionQuiescenceClaimedUnit, conv.KagentSessionQuiescenceClaimedDescription)
	if err != nil {
		return err
	}
	// Keep worker handoffs distinct from settlement hints for attribution.
	handoff := make(chan struct{}, 1)
	var workers sync.WaitGroup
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

// ManagerShutdownTimeout is the controller manager's graceful shutdown period:
// after SIGTERM it waits this long for runnables to return, then exits
// anyway. The pod's terminationGracePeriodSeconds must exceed it, with room
// for the process to exit, or the kubelet's SIGKILL can land mid-write.
const ManagerShutdownTimeout = 30 * time.Second

// idleSuspendShutdownGrace bounds how long shutdown waits for a claimed idle
// suspension, and idleFinishTimeout the one attempt shutdown then gives to
// record its outcome. Together they are shutdown's worst case for idle work,
// and they stay strictly inside ManagerShutdownTimeout with margin left for
// the rest of the shutdown.
const (
	idleSuspendShutdownGrace = 20 * time.Second
	idleFinishTimeout        = 5 * time.Second
)

func (w *ActorWorkflow) quiesceIdleSession(ctx context.Context, work *database.SessionQuiescence) {
	// Shutdown must not cut a claimed suspension at once: Substrate would leave
	// the Actor SUSPENDING with its worker and this claim would block the
	// session. The suspension gets the shutdown grace to finish, and Start
	// returns only after it. A suspension cut anyway, by the grace, a kill or a
	// lost process, keeps its claim, as before.
	runtimeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
	stopGrace := context.AfterFunc(ctx, func() {
		grace := time.NewTimer(w.shutdownGrace)
		defer grace.Stop()
		select {
		case <-grace.C:
			cancel()
		case <-runtimeCtx.Done():
		}
	})
	snapshot, err := w.Quiesce(runtimeCtx, work.Session)
	stopGrace()
	cancel()
	if err != nil {
		// No timeout-based takeover: the Substrate request may still complete.
		// Keep admission closed until its outcome can be safely reconciled.
		logging.FromContext(ctx).ErrorContext(ctx, "runtime boundary outcome unknown", "session_id", work.Session.Id, "version", work.Version, "error", err)
		return
	}
	// Keep a known snapshot until its reference is stored. Retry database failures
	// without repeating runtime work; give shutdown one bounded completion attempt.
	for delay := 100 * time.Millisecond; ; delay = min(2*delay, 5*time.Second) {
		finishCtx, finishCancel := context.WithTimeout(context.WithoutCancel(ctx), w.finishTimeout)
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
