package session

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
	"github.com/kagent-dev/kagent/go/core/internal/database"
	"github.com/kagent-dev/kagent/go/core/internal/substrate"
)

// upgradeSettleWindow is how long an upgraded runtime must stay running before
// the upgrade commits. It shows that the target revision boots on the Actor's
// existing volumes. Runtimes load the conversation when a turn runs, so it does
// not show that the target can continue the conversation.
const upgradeSettleWindow = 3 * time.Second

// Upgrade moves the Session's Actor to its Agent's latest successful revision
// in place, keeping its volumes and therefore the conversation. A Session
// already on that revision is returned unchanged.
//
// An upgrade the new runtime cannot accept is rolled back: the Session stays on
// its previous revision and the error wraps database.ErrFailedPrecondition. Any
// other failure leaves the upgrade pending, and repeating the call continues it.
func (w *ActorWorkflow) Upgrade(ctx context.Context, session *apiv1.Session) (_ *apiv1.Session, err error) {
	ctx, cancelAttempt := context.WithTimeout(ctx, database.RuntimeOperationTimeout)
	defer cancelAttempt()
	sessionID := session.GetId()
	admitted, err := w.store.BeginSessionUpgrade(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	if admitted.TargetRevision == "" {
		return admitted.Instance, nil
	}
	operation := &admitted.SessionOperation
	transition, err := w.prepareUpgrade(ctx, admitted)
	if err != nil {
		return w.failUpgradePreparation(ctx, operation, err)
	}

	executorID := uuid.New()
	claimed, err := w.store.ClaimSessionOperation(ctx, sessionID, operation.ID, executorID)
	if err != nil {
		return nil, err
	}
	if !claimed {
		current, err := w.store.GetSessionOperation(ctx, sessionID, operation.ID)
		if err != nil {
			return nil, err
		}
		return operationOutcome(current)
	}
	// A disconnected client must not discard an already known runtime outcome.
	finish := func() (context.Context, context.CancelFunc) {
		return context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	}
	// The claim lasts until this attempt's deadline. Runtime work ends early
	// enough that its cleanup finishes before another attempt can claim.
	deadline, _ := ctx.Deadline()
	runtimeCtx, cancelRuntime := context.WithDeadline(substrate.WithCallerDeadline(ctx), deadline.Add(-substrate.ActorUpgradeCleanupTimeout))
	defer cancelRuntime()
	actor, err := substrate.ApplyActorUpgrade(runtimeCtx, w.actors, transition)
	if errors.Is(err, substrate.ErrActorUpgradeRolledBack) {
		finishCtx, cancel := finish()
		defer cancel()
		if _, abortErr := w.store.AbortSessionUpgrade(finishCtx, sessionID, operation.ID, executorID); abortErr != nil {
			return nil, fmt.Errorf("session upgrade was rolled back, but recording it failed: %w", errors.Join(err, abortErr))
		}
		return nil, fmt.Errorf("session stays on revision %s: %w: %w", admitted.Instance.GetPreparedRevision(), err, database.ErrFailedPrecondition)
	}
	if err != nil {
		finishCtx, cancel := finish()
		defer cancel()
		release := w.store.ReleaseRuntimeOperation(finishCtx, sessionID, operation.ID, executorID)
		return nil, errors.Join(fmt.Errorf("session upgrade %s remains pending: %w", operation.ID, err), release)
	}
	snapshot := substrate.LatestActorSnapshot(actor)
	finishCtx, cancel := finish()
	defer cancel()
	upgraded, err := w.store.FinishSessionUpgrade(finishCtx, sessionID, operation.ID, executorID, database.SessionTaskSnapshot{
		Atespace: actor.GetMetadata().GetAtespace(), URI: substrate.SnapshotURI(snapshot), Fidelity: snapshot.GetFidelity().String(),
	})
	if err != nil {
		return nil, errors.Join(err, w.store.ReleaseRuntimeOperation(finishCtx, sessionID, operation.ID, executorID))
	}
	return upgraded, nil
}

// prepareUpgrade makes only read-only calls, so any number of callers may run it
// before one of them claims the upgrade.
func (w *ActorWorkflow) prepareUpgrade(ctx context.Context, admitted *database.SessionUpgrade) (*substrate.ActorUpgradeTransition, error) {
	session := admitted.Instance
	source, err := w.store.GetRuntimeRevision(ctx, session.GetPreparedRevision())
	if err != nil {
		return nil, fmt.Errorf("load prepared revision: %w", err)
	}
	target, err := w.store.GetRuntimeRevision(ctx, admitted.TargetRevision)
	if err != nil {
		return nil, fmt.Errorf("load target revision: %w", err)
	}
	binding := func(revision *database.RuntimeRevision) substrate.ActorBinding {
		return substrate.ActorBinding{InstanceID: session.GetId(), Revision: revision.Revision, Atespace: source.ActorTemplateAtespace, Name: substrate.ActorName(session.GetId()),
			TemplateAtespace: revision.ActorTemplateAtespace, TemplateName: revision.ActorTemplateName}
	}
	transition, err := substrate.PrepareActorUpgrade(ctx, w.actors, substrate.ActorUpgrade{Source: binding(source), Target: binding(target), Settle: w.upgradeSettle})
	if err != nil {
		return nil, err
	}
	if _, err := w.store.GetSessionForRuntime(ctx, session.GetId(), transition.ActorUID()); err != nil {
		return nil, fmt.Errorf("verify runtime actor UID: %w", err)
	}
	return transition, nil
}

// failUpgradePreparation ends an upgrade no attempt has claimed, releasing its
// target revision. Claimed work may have reached the Actor, so it stays pending.
func (w *ActorWorkflow) failUpgradePreparation(ctx context.Context, admitted *database.SessionOperation, cause error) (*apiv1.Session, error) {
	if admitted.ExecutorID != uuid.Nil {
		return nil, cause
	}
	finishCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	_, err := w.store.AbortSessionUpgrade(finishCtx, admitted.Instance.Id, admitted.ID, uuid.Nil)
	if errors.Is(err, database.ErrConflict) {
		// Another caller claimed or finished this upgrade; report its state instead.
		operation, readErr := w.store.GetSessionOperation(finishCtx, admitted.Instance.Id, admitted.ID)
		if readErr != nil {
			return nil, errors.Join(cause, err, readErr)
		}
		return operationOutcome(operation)
	}
	return nil, errors.Join(cause, err)
}
