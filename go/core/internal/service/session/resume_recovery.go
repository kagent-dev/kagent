package session

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	ateapipb "go.ate.dev/substrate/api/ateapi/v1"
	"go.opentelemetry.io/otel/metric"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/kagent-dev/kagent/go/core/internal/database"
	"github.com/kagent-dev/kagent/go/core/internal/substrate"
	"github.com/kagent-dev/kagent/go/pkg/logging"
	"github.com/kagent-dev/kagent/go/pkg/telemetry/conv"
)

const (
	// resumeRecoveryAttemptTimeout matches Substrate's router retry budget and
	// request timeout, so a single attempt can outlast one slow restore.
	resumeRecoveryAttemptTimeout = 60 * time.Second
	// resumeRecoveryBudget bounds one recovery, starting with its first attempt.
	resumeRecoveryBudget       = 2 * time.Minute
	resumeRecoveryFirstBackoff = 100 * time.Millisecond
	resumeRecoveryMaxBackoff   = 15 * time.Second
	// resumeRecoveryQueueSize caps the sessions this replica tracks, whether
	// waiting, attempting, or backing off. Each session counts once, and a
	// dropped one leaves its actor holding capacity, so the cap only guards
	// against runaway growth; resumeRecoveryConcurrency bounds Substrate load.
	resumeRecoveryQueueSize = 1024
	// resumeRecoveryConcurrency limits attempts running at once on this replica.
	resumeRecoveryConcurrency = 8
	// resumeRecoveryLifecycleCheck is how often an in-flight resume checks for a
	// lifecycle operation such as deletion. Substrate refuses other operations
	// on the actor until the resume ends, so recovery cancels it to yield.
	resumeRecoveryLifecycleCheck = time.Second
)

// QueueResumeRecovery finishes an actor resume that a canceled or failed
// delivery interrupted after the router started it. It never replays the
// message. Recovery is process-local and deduplicated per session; a request
// for a tracked session runs one more recovery after the current one, so a
// send that fails while recovery yields to it is not lost. It is best effort:
// a full queue, an exhausted budget, or a restart leaves the actor for the next
// send to resume. Once the actor runs, its runtime reports the idle wakeup and
// kagent suspends it.
func (w *ActorWorkflow) QueueResumeRecovery(ctx context.Context, sessionID string) {
	w.resumeMu.Lock()
	if _, exists := w.resumePending[sessionID]; exists {
		w.resumePending[sessionID] = true
		w.resumeMu.Unlock()
		return
	}
	if len(w.resumePending) >= resumeRecoveryQueueSize {
		w.resumeMu.Unlock()
		w.recordResumeRecoveryDrop(ctx, conv.KagentSessionResumeDropReasonQueueFull)
		logging.FromContext(ctx).WarnContext(ctx, "resume recovery queue full", "session_id", sessionID)
		return
	}
	w.resumePending[sessionID] = false
	w.resumeMu.Unlock()
	// A tracked request always has room in this buffer.
	w.resumeRecoveries <- sessionID
}

// finishResumeRecovery stops tracking a session, or queues it once more when a
// request arrived meanwhile. One more run covers any number of such requests
// because each run rechecks the actor's current state.
func (w *ActorWorkflow) finishResumeRecovery(sessionID string) {
	w.resumeMu.Lock()
	again := w.resumePending[sessionID]
	if again {
		w.resumePending[sessionID] = false
	} else {
		delete(w.resumePending, sessionID)
	}
	w.resumeMu.Unlock()
	if again {
		// The session still holds its slot in this buffer.
		w.resumeRecoveries <- sessionID
	}
}

func (w *ActorWorkflow) resumeRecoveryPending() int {
	w.resumeMu.Lock()
	defer w.resumeMu.Unlock()
	return len(w.resumePending)
}

// runResumeRecoveries owns this replica's recoveries until shutdown. Waiting
// retries hold no attempt slot; shutdown cancels and waits for active attempts.
func (w *ActorWorkflow) runResumeRecoveries(ctx context.Context) {
	slots := make(chan struct{}, resumeRecoveryConcurrency)
	var workers sync.WaitGroup
	defer workers.Wait()
	for {
		select {
		case <-ctx.Done():
			return
		case sessionID := <-w.resumeRecoveries:
			workers.Go(func() {
				defer w.finishResumeRecovery(sessionID)
				w.recoverResume(ctx, sessionID, slots)
			})
		}
	}
}

// recoverResume retries with capped exponential backoff within one budget.
// Waiting for the first attempt slot does not use the budget, so a backlog of
// slow resumes cannot abandon a recovery that was never attempted.
func (w *ActorWorkflow) recoverResume(ctx context.Context, sessionID string, slots chan struct{}) {
	var deadline time.Time
	for backoff := resumeRecoveryFirstBackoff; ; backoff = min(2*backoff, resumeRecoveryMaxBackoff) {
		select {
		case <-ctx.Done():
			return
		case slots <- struct{}{}:
		}
		if deadline.IsZero() {
			deadline = time.Now().Add(resumeRecoveryBudget)
		}
		err := w.resumeAttempt(ctx, sessionID, deadline)
		<-slots
		if err == nil || ctx.Err() != nil {
			return
		}
		if !time.Now().Add(backoff).Before(deadline) {
			w.recordResumeRecoveryDrop(ctx, conv.KagentSessionResumeDropReasonRetryBudgetExhausted)
			logging.FromContext(ctx).WarnContext(ctx, "resume recovery stopped", "session_id", sessionID, "error", err)
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
	}
}

// resumeAttempt rechecks the recorded actor on every attempt and resumes it
// only while that same actor is still RESUMING and the session has no lifecycle
// operation. Anything else is done: deleted sessions, lifecycle operations such
// as a user's deletion, replaced or missing actors, and actors that already left
// RESUMING follow their own lifecycle. A nil error means stop retrying.
func (w *ActorWorkflow) resumeAttempt(ctx context.Context, sessionID string, deadline time.Time) error {
	timeout := min(resumeRecoveryAttemptTimeout, time.Until(deadline))
	ctx, cancel := context.WithTimeout(substrate.WithCallerDeadline(ctx), timeout)
	defer cancel()
	generation, err := w.store.GetSessionGeneration(ctx, sessionID)
	if errors.Is(err, database.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if generation.ActorUID == "" {
		return nil
	}
	name := substrate.ActorName(sessionID)
	actor, err := w.actors.GetActor(ctx, generation.TemplateAtespace, name)
	if status.Code(err) == codes.NotFound {
		return nil
	}
	if err != nil {
		return err
	}
	if !recordedActor(actor, generation, name) || actor.GetStatus().GetState() != ateapipb.ActorState_ACTOR_STATE_RESUMING {
		return nil
	}
	if yield, err := w.yieldsResume(ctx, sessionID, generation.ActorUID); yield || err != nil {
		return err
	}
	// ResumeActor has no UID or state precondition. A follow-up turn may
	// suspend the actor first; a late resume then wakes it, and its idle
	// timer suspends it again.
	resumed, yielded, err := w.resumeUnlessYielded(ctx, generation, name)
	if yielded {
		return nil
	}
	if err != nil {
		return fmt.Errorf("resume interrupted actor: %w", err)
	}
	if !recordedActor(resumed, generation, name) {
		return nil
	}
	if state := resumed.GetStatus().GetState(); state != ateapipb.ActorState_ACTOR_STATE_RUNNING {
		return fmt.Errorf("resume interrupted actor returned state %s", state)
	}
	return nil
}

// yieldsResume reports whether recovery must leave the actor to its owner: a
// lifecycle operation, a send that resumes it, or a session that moved on.
func (w *ActorWorkflow) yieldsResume(ctx context.Context, sessionID, actorUID string) (bool, error) {
	return w.store.ResumeRecoveryYields(ctx, sessionID, actorUID)
}

// resumeUnlessYielded calls ResumeActor and cancels it once a lifecycle
// operation or a send takes over. A failed recheck leaves the resume running.
func (w *ActorWorkflow) resumeUnlessYielded(ctx context.Context, generation *database.SessionGeneration, name string) (*ateapipb.Actor, bool, error) {
	resumeCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	var yielded atomic.Bool
	watched := make(chan struct{})
	go func() {
		defer close(watched)
		ticker := time.NewTicker(resumeRecoveryLifecycleCheck)
		defer ticker.Stop()
		for {
			select {
			case <-resumeCtx.Done():
				return
			case <-ticker.C:
			}
			if yield, _ := w.yieldsResume(resumeCtx, generation.SessionID, generation.ActorUID); yield {
				yielded.Store(true)
				cancel()
				return
			}
		}
	}()
	actor, err := w.actors.ResumeActor(resumeCtx, generation.TemplateAtespace, name)
	cancel()
	<-watched
	return actor, yielded.Load(), err
}

// recordedActor reports whether actor is the session's recorded Actor.
func recordedActor(actor *ateapipb.Actor, generation *database.SessionGeneration, name string) bool {
	metadata, template := actor.GetMetadata(), actor.GetActorTemplate()
	return metadata.GetName() == name && metadata.GetAtespace() == generation.TemplateAtespace &&
		metadata.GetUid() == generation.ActorUID &&
		template.GetAtespace() == generation.TemplateAtespace && template.GetName() == generation.TemplateName
}

func (w *ActorWorkflow) recordResumeRecoveryDrop(ctx context.Context, reason string) {
	w.resumeRecoveryDrops.Add(ctx, 1, metric.WithAttributes(conv.KagentSessionResumeDropReasonKey.String(reason)))
}
