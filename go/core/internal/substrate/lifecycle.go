package substrate

import (
	"context"
	"errors"
	"fmt"

	ateapipb "go.ate.dev/substrate/api/ateapi/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
)

type LifecycleClient interface {
	GetActor(context.Context, string, string) (*ateapipb.Actor, error)
	CreateActor(context.Context, string, string, string, string) (*ateapipb.Actor, error)
	CreateActorFromTag(context.Context, string, string, string, string, string, string) (*ateapipb.Actor, error)
	CheckActorEgressPolicy(context.Context, string, string) error
	EnsureActorEgressPolicy(context.Context, string, string, string) error
	ResumeActor(context.Context, string, string) (*ateapipb.Actor, error)
	RevertActor(context.Context, string, string) (*ateapipb.Actor, error)
	UpdateActorTemplate(context.Context, *ateapipb.Actor, string, string) (*ateapipb.Actor, error)
	SuspendActor(context.Context, string, string) (*ateapipb.Actor, error)
	DeleteActor(context.Context, string, string, string) error
}

var _ LifecycleClient = (*Client)(nil)

type ActorBinding struct {
	Revision         string
	Atespace         string
	Name             string
	TemplateAtespace string
	TemplateName     string
}

type ActorSnapshot struct {
	Tag      *ateapipb.ObjectRef
	URI      string
	Fidelity ateapipb.SnapshotFidelity
}

// ActorCreation describes runtime startup, independent of the owning API.
// Agent creation stays suspended; a standalone guest starts serving immediately.
type ActorCreation struct {
	Snapshot *ActorSnapshot
	Resume   bool
}

type ActorTransition struct {
	binding   ActorBinding
	operation apiv1.RuntimeOperation
	actor     *ateapipb.Actor
	creation  *ActorCreation
}

// ErrActorUnrecoverable reports that a crash recovery's Actor is missing or was
// replaced. No retry changes that, and no revert of it can still be in progress.
var ErrActorUnrecoverable = errors.New("actor is missing or was replaced")

// ActorUID returns the observed runtime identity, including after creation.
func (t *ActorTransition) ActorUID() string {
	return t.actor.GetMetadata().GetUid()
}

// PrepareActorTransition performs read-only checks before the store's durable
// claim. It never adopts an existing Actor for an unissued creation.
func PrepareActorTransition(ctx context.Context, actors LifecycleClient, binding ActorBinding, operation apiv1.RuntimeOperation, creation *ActorCreation) (*ActorTransition, error) {
	return prepareActorTransition(ctx, actors, binding, operation, creation, false, false)
}

// PrepareActorRetry resumes previously issued intent. Substrate serializes
// lifecycle mutations with its Actor lease and resumes incomplete workflows.
// The immutable runtime name and pinned template identify an existing creation.
func PrepareActorRetry(ctx context.Context, actors LifecycleClient, binding ActorBinding, operation apiv1.RuntimeOperation, creation *ActorCreation) (*ActorTransition, error) {
	return prepareActorTransition(ctx, actors, binding, operation, creation, true, false)
}

// PrepareActorDeletion prepares deletion of an Actor whose template may differ
// from the binding's: deletion can supersede an upgrade that already repointed
// the Actor. Nothing here ties the Actor to its owner, so the caller must verify
// the recorded UID before claiming.
func PrepareActorDeletion(ctx context.Context, actors LifecycleClient, binding ActorBinding) (*ActorTransition, error) {
	return prepareActorTransition(ctx, actors, binding, apiv1.RuntimeOperation_RUNTIME_OPERATION_DELETE, nil, false, true)
}

func prepareActorTransition(ctx context.Context, actors LifecycleClient, binding ActorBinding, operation apiv1.RuntimeOperation, creation *ActorCreation, reconcile, anyTemplate bool) (*ActorTransition, error) {
	if operation < apiv1.RuntimeOperation_RUNTIME_OPERATION_CREATE || operation > apiv1.RuntimeOperation_RUNTIME_OPERATION_DELETE {
		return nil, fmt.Errorf("invalid actor lifecycle operation %s", operation)
	}
	if operation == apiv1.RuntimeOperation_RUNTIME_OPERATION_CREATE {
		if creation == nil || binding.Revision == "" {
			return nil, fmt.Errorf("actor creation requires a prepared revision")
		}
		if snapshot := creation.Snapshot; snapshot != nil && (snapshot.Tag.GetAtespace() == "" || snapshot.Tag.GetName() == "" || snapshot.URI == "" || snapshot.Fidelity != ateapipb.SnapshotFidelity_SNAPSHOT_FIDELITY_VOLUMES) {
			return nil, fmt.Errorf("actor restoration requires a retained volume snapshot")
		}
	}
	actor, err := actors.GetActor(ctx, binding.Atespace, binding.Name)
	if status.Code(err) == codes.NotFound {
		if operation != apiv1.RuntimeOperation_RUNTIME_OPERATION_CREATE && operation != apiv1.RuntimeOperation_RUNTIME_OPERATION_DELETE {
			return nil, err
		}
		actor, err = nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get Actor %s/%s: %w", binding.Atespace, binding.Name, err)
	}
	if actor != nil {
		if operation == apiv1.RuntimeOperation_RUNTIME_OPERATION_CREATE && !reconcile {
			return nil, fmt.Errorf("refuse to adopt existing Actor %s/%s while creation is still pending", binding.Atespace, binding.Name)
		}
		if !binding.sameActor(actor) || (!anyTemplate && !binding.onTemplate(actor)) {
			return nil, fmt.Errorf("actor %s/%s identity or template changed", binding.Atespace, binding.Name)
		}
		if operation == apiv1.RuntimeOperation_RUNTIME_OPERATION_RESUME || operation == apiv1.RuntimeOperation_RUNTIME_OPERATION_SUSPEND {
			switch actor.GetStatus().GetState() {
			case ateapipb.ActorState_ACTOR_STATE_RUNNING, ateapipb.ActorState_ACTOR_STATE_SUSPENDED,
				ateapipb.ActorState_ACTOR_STATE_RESUMING, ateapipb.ActorState_ACTOR_STATE_SUSPENDING:
			default:
				return nil, fmt.Errorf("actor cannot perform %s from %s", operation, actor.GetStatus().GetState())
			}
		}
	}
	// Issued retries skip this so Ensure can still apply the deny-all fallback.
	if !reconcile && (operation == apiv1.RuntimeOperation_RUNTIME_OPERATION_CREATE || operation == apiv1.RuntimeOperation_RUNTIME_OPERATION_RESUME) {
		if err := actors.CheckActorEgressPolicy(ctx, binding.Atespace, binding.Revision); err != nil {
			return nil, fmt.Errorf("compile actor egress policy: %w", err)
		}
	}
	return &ActorTransition{binding: binding, operation: operation, actor: actor, creation: creation}, nil
}

// PrepareActorRevert reads the Actor before the store's durable claim, so a
// failed read leaves no claim. A missing or retemplated Actor is unrecoverable.
// The caller then checks the recorded UID; applyRevert checks the state.
func PrepareActorRevert(ctx context.Context, actors LifecycleClient, binding ActorBinding) (*ActorTransition, error) {
	actor, err := actors.GetActor(ctx, binding.Atespace, binding.Name)
	if status.Code(err) == codes.NotFound {
		return nil, fmt.Errorf("actor %s/%s is missing: %w", binding.Atespace, binding.Name, ErrActorUnrecoverable)
	}
	if err != nil {
		return nil, fmt.Errorf("get Actor %s/%s: %w", binding.Atespace, binding.Name, err)
	}
	if !binding.Matches(actor) {
		return nil, fmt.Errorf("actor %s/%s identity or template changed: %w", binding.Atespace, binding.Name, ErrActorUnrecoverable)
	}
	return &ActorTransition{binding: binding, operation: apiv1.RuntimeOperation_RUNTIME_OPERATION_REVERT, actor: actor}, nil
}

// ApplyActorTransition requires durable execution authority. Errors retain the
// claim's durable intent and pins. Another bounded attempt can retry that intent.
func ApplyActorTransition(ctx context.Context, actors LifecycleClient, transition *ActorTransition) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	binding, actor := transition.binding, transition.actor
	var err error
	switch transition.operation {
	case apiv1.RuntimeOperation_RUNTIME_OPERATION_CREATE:
		creation := transition.creation
		if actor == nil {
			if creation.Snapshot == nil {
				actor, err = actors.CreateActor(ctx, binding.Atespace, binding.Name, binding.TemplateAtespace, binding.TemplateName)
			} else {
				tag := creation.Snapshot.Tag
				actor, err = actors.CreateActorFromTag(ctx, binding.Atespace, binding.Name, binding.TemplateAtespace, binding.TemplateName, tag.Atespace, tag.Name)
			}
			if err == nil {
				err = transition.checkResult(actor, ateapipb.ActorState_ACTOR_STATE_SUSPENDED)
				if err == nil {
					transition.actor = actor
				}
			}
		}
		if err == nil && creation.Snapshot != nil {
			snapshot := creation.Snapshot
			observed := LatestActorSnapshot(actor)
			if !proto.Equal(actor.GetSourceTag(), snapshot.Tag) || SnapshotURI(observed) != snapshot.URI || observed.GetFidelity() != snapshot.Fidelity {
				err = fmt.Errorf("restored Actor does not match the retained checkpoint")
			}
		}
		if err == nil {
			err = actors.EnsureActorEgressPolicy(ctx, binding.Atespace, binding.Name, binding.Revision)
		}
		if err == nil && creation.Resume && actor.GetStatus().GetState() != ateapipb.ActorState_ACTOR_STATE_RUNNING {
			actor, err = actors.ResumeActor(ctx, binding.Atespace, binding.Name)
			if err == nil {
				err = transition.checkResult(actor, ateapipb.ActorState_ACTOR_STATE_RUNNING)
			}
		}
	case apiv1.RuntimeOperation_RUNTIME_OPERATION_RESUME:
		if err := actors.EnsureActorEgressPolicy(ctx, binding.Atespace, binding.Name, binding.Revision); err != nil {
			return err
		}
		actor, err = actors.ResumeActor(ctx, binding.Atespace, binding.Name)
		if err == nil {
			err = transition.checkResult(actor, ateapipb.ActorState_ACTOR_STATE_RUNNING)
		}
	case apiv1.RuntimeOperation_RUNTIME_OPERATION_SUSPEND:
		if actor.GetStatus().GetState() == ateapipb.ActorState_ACTOR_STATE_RESUMING {
			// Substrate refuses suspension while a canceled resume left the Actor
			// RESUMING. Finish the reentrant resume before suspending.
			actor, err = actors.ResumeActor(ctx, binding.Atespace, binding.Name)
			if err == nil {
				err = transition.checkResult(actor, ateapipb.ActorState_ACTOR_STATE_RUNNING)
			}
		}
		if err == nil {
			actor, err = actors.SuspendActor(ctx, binding.Atespace, binding.Name)
			if err == nil {
				err = transition.checkResult(actor, ateapipb.ActorState_ACTOR_STATE_SUSPENDED)
			}
		}
		if err == nil {
			snapshot := LatestActorSnapshot(actor)
			if SnapshotURI(snapshot) == "" || snapshot.GetFidelity() != ateapipb.SnapshotFidelity_SNAPSHOT_FIDELITY_VOLUMES {
				err = fmt.Errorf("suspended Actor requires a durable VOLUMES snapshot")
			}
		}
	case apiv1.RuntimeOperation_RUNTIME_OPERATION_REVERT:
		err = transition.applyRevert(ctx, actors)
	case apiv1.RuntimeOperation_RUNTIME_OPERATION_DELETE:
		if actor != nil {
			// An interrupted resume must not make deletion depend on a successful
			// suspension or final snapshot.
			err = actors.DeleteActor(ctx, binding.Atespace, binding.Name, actor.GetMetadata().GetUid())
			if status.Code(err) == codes.NotFound {
				err = nil
			}
		}
	}
	if err != nil {
		return fmt.Errorf("perform %s on Actor %s/%s: %w", transition.operation, binding.Atespace, binding.Name, err)
	}
	return nil
}

// applyRevert requires the same Actor back, SUSPENDED. Substrate restores the
// last completed durable snapshot, which is the one admission settled against:
// every suspend kagent issues is synchronous, so no upload completes in between.
func (t *ActorTransition) applyRevert(ctx context.Context, actors LifecycleClient) error {
	actor := t.actor
	if state := actor.GetStatus().GetState(); state == ateapipb.ActorState_ACTOR_STATE_CRASHED || state == ateapipb.ActorState_ACTOR_STATE_REVERTING {
		reverted, err := actors.RevertActor(ctx, t.binding.Atespace, t.binding.Name)
		if err != nil {
			return err
		}
		actor = reverted
	}
	return t.checkResult(actor, ateapipb.ActorState_ACTOR_STATE_SUSPENDED)
}

// Matches checks that the actor belongs to the expected runtime and template.
func (b ActorBinding) Matches(actor *ateapipb.Actor) bool {
	return b.sameActor(actor) && b.onTemplate(actor)
}

func (b ActorBinding) sameActor(actor *ateapipb.Actor) bool {
	return actor.GetMetadata().GetName() == b.Name && actor.GetMetadata().GetAtespace() == b.Atespace && actor.GetMetadata().GetUid() != ""
}

func (b ActorBinding) onTemplate(actor *ateapipb.Actor) bool {
	return actor.GetActorTemplate().GetAtespace() == b.TemplateAtespace && actor.GetActorTemplate().GetName() == b.TemplateName
}

func (t *ActorTransition) checkResult(actor *ateapipb.Actor, state ateapipb.ActorState) error {
	if !t.binding.Matches(actor) || actor.GetStatus().GetState() != state || (t.actor != nil && actor.GetMetadata().GetUid() != t.actor.GetMetadata().GetUid()) {
		return fmt.Errorf("actor returned unexpected identity or state")
	}
	return nil
}
