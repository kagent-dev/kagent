package substrate

import (
	"context"
	"errors"
	"fmt"
	"time"

	ateapipb "go.ate.dev/substrate/api/ateapi/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// ErrActorUpgradeRolledBack reports that an upgrade failed and its Actor is
// SUSPENDED on the source template with its state from before the upgrade. Any
// other upgrade error leaves the outcome unknown; the caller retries it.
var ErrActorUpgradeRolledBack = errors.New("actor upgrade was rolled back")

// ActorUpgradeCleanupTimeout bounds the work ApplyActorUpgrade still does after
// its context ended: suspending a started target, or restoring the source after
// a known failure. Callers end the context this long before their execution
// claim expires, so that work cannot overlap the next attempt.
const ActorUpgradeCleanupTimeout = 15 * time.Second

// ActorUpgrade moves one Actor from the Source binding's template to the
// Target's in place. Both bindings name the same Actor. Settle is how long the
// upgraded runtime must stay RUNNING before the upgrade commits.
type ActorUpgrade struct {
	Source ActorBinding
	Target ActorBinding
	Settle time.Duration
}

type ActorUpgradeTransition struct {
	upgrade ActorUpgrade
	uid     string
}

// ActorUID returns the identity observed before the durable claim.
func (t *ActorUpgradeTransition) ActorUID() string { return t.uid }

// PrepareActorUpgrade performs read-only checks before the store's durable
// claim. An earlier attempt may already have repointed the Actor, so either
// template is accepted.
func PrepareActorUpgrade(ctx context.Context, actors LifecycleClient, upgrade ActorUpgrade) (*ActorUpgradeTransition, error) {
	source, target := upgrade.Source, upgrade.Target
	if source.Atespace != target.Atespace || source.Name != target.Name {
		return nil, fmt.Errorf("actor upgrade requires one Actor")
	}
	if source.TemplateAtespace != target.TemplateAtespace {
		return nil, fmt.Errorf("actor upgrade cannot move templates between atespaces")
	}
	actor, err := actors.GetActor(ctx, source.Atespace, source.Name)
	if err != nil {
		return nil, fmt.Errorf("get Actor %s/%s: %w", source.Atespace, source.Name, err)
	}
	if !source.Matches(actor) && !target.Matches(actor) {
		return nil, fmt.Errorf("actor %s/%s identity or template changed", source.Atespace, source.Name)
	}
	return &ActorUpgradeTransition{upgrade: upgrade, uid: actor.GetMetadata().GetUid()}, nil
}

// ApplyActorUpgrade requires durable execution authority. It suspends the
// Actor, repoints it, starts the target runtime from the Actor's own volumes,
// and suspends it again. The returned Actor is SUSPENDED on the target template
// with a durable VOLUMES snapshot taken by the upgraded runtime.
//
// Every step first observes the Actor, so a retry continues an attempt whose
// response was lost. A retry that finds the Actor already suspended on the
// target cannot tell whether it has started there, and starts it again.
//
// Substrate refusing the repoint, or a target runtime that does not stay
// running, rolls the Actor back and returns ErrActorUpgradeRolledBack. A context
// that ends after the target started says nothing about the target: the Actor is
// suspended where it is and the upgrade stays pending.
func ApplyActorUpgrade(ctx context.Context, actors LifecycleClient, transition *ActorUpgradeTransition) (*ateapipb.Actor, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	source, target := transition.upgrade.Source, transition.upgrade.Target
	actor, err := transition.observe(ctx, actors)
	if err != nil {
		return nil, err
	}
	if source.onTemplate(actor) {
		if actor, err = transition.repoint(ctx, actors, actor); err != nil {
			return nil, err
		}
	}
	if !target.onTemplate(actor) {
		return nil, fmt.Errorf("actor %s/%s template changed during upgrade", target.Atespace, target.Name)
	}
	if startErr := transition.start(ctx, actors, actor); startErr != nil {
		if ctx.Err() != nil {
			return nil, transition.park(ctx, actors, startErr)
		}
		return nil, transition.rollBack(ctx, actors, startErr)
	}
	actor, err = actors.SuspendActor(ctx, target.Atespace, target.Name)
	if err != nil {
		err = fmt.Errorf("suspend upgraded Actor %s/%s: %w", target.Atespace, target.Name, err)
		if ctx.Err() != nil {
			return nil, transition.park(ctx, actors, err)
		}
		return nil, err
	}
	if err := transition.check(actor, target, ateapipb.ActorState_ACTOR_STATE_SUSPENDED); err != nil {
		return nil, err
	}
	if snapshot := LatestActorSnapshot(actor); SnapshotURI(snapshot) == "" || snapshot.GetFidelity() != ateapipb.SnapshotFidelity_SNAPSHOT_FIDELITY_VOLUMES {
		return nil, fmt.Errorf("upgraded Actor %s/%s requires a durable VOLUMES snapshot", target.Atespace, target.Name)
	}
	return actor, nil
}

func (t *ActorUpgradeTransition) observe(ctx context.Context, actors LifecycleClient) (*ateapipb.Actor, error) {
	binding := t.upgrade.Source
	actor, err := actors.GetActor(ctx, binding.Atespace, binding.Name)
	if err != nil {
		return nil, fmt.Errorf("get Actor %s/%s: %w", binding.Atespace, binding.Name, err)
	}
	if !binding.sameActor(actor) || actor.GetMetadata().GetUid() != t.uid {
		return nil, fmt.Errorf("actor %s/%s was replaced during upgrade", binding.Atespace, binding.Name)
	}
	return actor, nil
}

// repoint suspends an Actor that is still on the source template and moves it
// to the target. Nothing has changed if this fails, so a definite refusal
// counts as rolled back.
func (t *ActorUpgradeTransition) repoint(ctx context.Context, actors LifecycleClient, actor *ateapipb.Actor) (*ateapipb.Actor, error) {
	source, target := t.upgrade.Source, t.upgrade.Target
	var err error
	switch state := actor.GetStatus().GetState(); state {
	case ateapipb.ActorState_ACTOR_STATE_SUSPENDED:
	case ateapipb.ActorState_ACTOR_STATE_RUNNING, ateapipb.ActorState_ACTOR_STATE_RESUMING, ateapipb.ActorState_ACTOR_STATE_SUSPENDING:
		if actor, err = actors.SuspendActor(ctx, source.Atespace, source.Name); err != nil {
			return nil, fmt.Errorf("suspend Actor %s/%s: %w", source.Atespace, source.Name, err)
		}
		if err := t.check(actor, source, ateapipb.ActorState_ACTOR_STATE_SUSPENDED); err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("%w: actor cannot be upgraded from %s", ErrActorUpgradeRolledBack, state)
	}
	updated, err := actors.UpdateActorTemplate(ctx, actor, target.TemplateAtespace, target.TemplateName)
	switch status.Code(err) {
	case codes.OK:
	case codes.FailedPrecondition, codes.InvalidArgument:
		// Substrate owns template compatibility: volumes, mounts, snapshot location.
		return nil, fmt.Errorf("%w: %s", ErrActorUpgradeRolledBack, status.Convert(err).Message())
	default:
		return nil, fmt.Errorf("repoint Actor %s/%s: %w", source.Atespace, source.Name, err)
	}
	if err := t.check(updated, target, ateapipb.ActorState_ACTOR_STATE_SUSPENDED); err != nil {
		return nil, err
	}
	return updated, nil
}

// start runs the target runtime and requires it to stay RUNNING for the settle
// window, which shows that it boots on the Actor's existing volumes.
func (t *ActorUpgradeTransition) start(ctx context.Context, actors LifecycleClient, actor *ateapipb.Actor) error {
	target := t.upgrade.Target
	if err := actors.EnsureActorEgressPolicy(ctx, target.Atespace, target.Name, target.InstanceID, target.Revision); err != nil {
		return fmt.Errorf("apply target egress policy: %w", err)
	}
	if actor.GetStatus().GetState() != ateapipb.ActorState_ACTOR_STATE_RUNNING {
		resumed, err := actors.ResumeActor(ctx, target.Atespace, target.Name)
		if err != nil {
			return fmt.Errorf("start upgraded Actor %s/%s: %w", target.Atespace, target.Name, err)
		}
		if err := t.check(resumed, target, ateapipb.ActorState_ACTOR_STATE_RUNNING); err != nil {
			return err
		}
	}
	timer := time.NewTimer(t.upgrade.Settle)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
	}
	settled, err := t.observe(ctx, actors)
	if err != nil {
		return err
	}
	if state := settled.GetStatus().GetState(); state != ateapipb.ActorState_ACTOR_STATE_RUNNING {
		return fmt.Errorf("upgraded Actor %s/%s did not stay running: %s", target.Atespace, target.Name, state)
	}
	return nil
}

// cleanupContext ignores the attempt's cancellation and ends
// ActorUpgradeCleanupTimeout after the attempt's deadline, or after now when
// that deadline has passed.
func cleanupContext(ctx context.Context) (context.Context, context.CancelFunc) {
	end := time.Now()
	if deadline, ok := ctx.Deadline(); ok && deadline.After(end) {
		end = deadline
	}
	return context.WithDeadline(context.WithoutCancel(ctx), end.Add(ActorUpgradeCleanupTimeout))
}

// park suspends an Actor whose attempt ended while the target may be running,
// so an upgrade nobody retries does not leave it running. The upgrade stays
// pending either way; cause is always returned.
func (t *ActorUpgradeTransition) park(ctx context.Context, actors LifecycleClient, cause error) error {
	target := t.upgrade.Target
	ctx, cancel := cleanupContext(ctx)
	defer cancel()
	if _, err := actors.SuspendActor(ctx, target.Atespace, target.Name); err != nil {
		return fmt.Errorf("%w; suspending the upgraded Actor failed: %w", cause, err)
	}
	return cause
}

// rollBack restores the source runtime after the target failed to start. It
// acts only on an Actor observed CRASHED or SUSPENDED: a start whose response
// was lost may still be running, and that upgrade must be retried instead. The
// failure is already known, so a caller that disconnects does not interrupt it.
func (t *ActorUpgradeTransition) rollBack(ctx context.Context, actors LifecycleClient, cause error) error {
	source, target := t.upgrade.Source, t.upgrade.Target
	ctx, cancel := cleanupContext(ctx)
	defer cancel()
	failed := func(err error) error {
		return fmt.Errorf("%w; restoring the previous runtime failed: %w", cause, err)
	}
	actor, err := t.observe(ctx, actors)
	if err != nil {
		return failed(err)
	}
	switch state := actor.GetStatus().GetState(); state {
	case ateapipb.ActorState_ACTOR_STATE_SUSPENDED:
	case ateapipb.ActorState_ACTOR_STATE_CRASHED, ateapipb.ActorState_ACTOR_STATE_REVERTING:
		// The last durable snapshot predates the failed start.
		if actor, err = actors.RevertActor(ctx, target.Atespace, target.Name); err != nil {
			return failed(err)
		}
		if err := t.check(actor, target, ateapipb.ActorState_ACTOR_STATE_SUSPENDED); err != nil {
			return failed(err)
		}
	default:
		return failed(fmt.Errorf("actor is %s", state))
	}
	if target.onTemplate(actor) {
		if actor, err = actors.UpdateActorTemplate(ctx, actor, source.TemplateAtespace, source.TemplateName); err != nil {
			return failed(err)
		}
	}
	if err := t.check(actor, source, ateapipb.ActorState_ACTOR_STATE_SUSPENDED); err != nil {
		return failed(err)
	}
	if err := actors.EnsureActorEgressPolicy(ctx, source.Atespace, source.Name, source.InstanceID, source.Revision); err != nil {
		return failed(err)
	}
	return fmt.Errorf("%w: %w", ErrActorUpgradeRolledBack, cause)
}

func (t *ActorUpgradeTransition) check(actor *ateapipb.Actor, binding ActorBinding, state ateapipb.ActorState) error {
	if !binding.Matches(actor) || actor.GetMetadata().GetUid() != t.uid || actor.GetStatus().GetState() != state {
		return fmt.Errorf("actor returned unexpected identity, template, or state")
	}
	return nil
}
