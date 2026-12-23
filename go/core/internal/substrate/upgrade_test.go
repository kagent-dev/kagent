package substrate

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	ateapipb "go.ate.dev/substrate/api/ateapi/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
)

func TestActorUpgrade(t *testing.T) {
	for _, scenario := range []struct {
		name      string
		state     ateapipb.ActorState
		template  string
		wantCalls []string
	}{
		{name: "a running Actor on the source template", state: ateapipb.ActorState_ACTOR_STATE_RUNNING, template: "source",
			wantCalls: []string{"suspend", "update:target", "policy:target-revision", "resume", "suspend"}},
		{name: "a suspended Actor on the source template", state: ateapipb.ActorState_ACTOR_STATE_SUSPENDED, template: "source",
			wantCalls: []string{"update:target", "policy:target-revision", "resume", "suspend"}},
		{name: "an Actor an earlier attempt left suspended on the target template", state: ateapipb.ActorState_ACTOR_STATE_SUSPENDED, template: "target",
			wantCalls: []string{"policy:target-revision", "resume", "suspend"}},
		{name: "an Actor an earlier attempt left running on the target template", state: ateapipb.ActorState_ACTOR_STATE_RUNNING, template: "target",
			wantCalls: []string{"policy:target-revision", "suspend"}},
	} {
		t.Run("Given "+scenario.name+", when the upgrade is applied, assert that it ends suspended on the target with a snapshot from the upgraded runtime", func(t *testing.T) {
			fixture := newUpgradeFixture(t, scenario.template, scenario.state)

			actor, err := fixture.apply()

			require.NoError(t, err)
			require.Equal(t, scenario.wantCalls, fixture.actors.calls)
			require.Equal(t, "target", actor.GetActorTemplate().GetName())
			require.Equal(t, ateapipb.ActorState_ACTOR_STATE_SUSPENDED, actor.GetStatus().GetState())
			require.Equal(t, "s3://snapshots/2", SnapshotURI(LatestActorSnapshot(actor)))
		})
	}

	t.Run("Given a target template Substrate finds incompatible, when the upgrade is applied, assert that it reports a rollback and the Actor never starts", func(t *testing.T) {
		fixture := newUpgradeFixture(t, "source", ateapipb.ActorState_ACTOR_STATE_RUNNING)
		fixture.actors.updateErr = status.Error(codes.FailedPrecondition, "volumes changed")

		_, err := fixture.apply()

		require.ErrorIs(t, err, ErrActorUpgradeRolledBack)
		require.ErrorContains(t, err, "volumes changed")
		require.Equal(t, []string{"suspend", "update:target"}, fixture.actors.calls)
		fixture.assertSuspendedOn("source")
	})

	t.Run("Given a repoint whose outcome is unknown, when the upgrade is applied, assert that it stays pending rather than rolled back", func(t *testing.T) {
		fixture := newUpgradeFixture(t, "source", ateapipb.ActorState_ACTOR_STATE_SUSPENDED)
		fixture.actors.updateErr = status.Error(codes.Unavailable, "connection reset")

		_, err := fixture.apply()

		require.Error(t, err)
		require.NotErrorIs(t, err, ErrActorUpgradeRolledBack)
	})

	t.Run("Given a target runtime that crashes after starting, when the upgrade is applied, assert that the Actor is reverted to the source template and policy", func(t *testing.T) {
		fixture := newUpgradeFixture(t, "source", ateapipb.ActorState_ACTOR_STATE_RUNNING)
		fixture.actors.crashAfterResume = true

		_, err := fixture.apply()

		require.ErrorIs(t, err, ErrActorUpgradeRolledBack)
		require.Equal(t, []string{"suspend", "update:target", "policy:target-revision", "resume", "revert", "update:source", "policy:source-revision"}, fixture.actors.calls)
		fixture.assertSuspendedOn("source")
		require.Equal(t, "s3://snapshots/1", SnapshotURI(LatestActorSnapshot(fixture.actors.actor)), "the snapshot from before the upgrade is restored")
	})

	t.Run("Given a start whose response is lost while the runtime runs, when the upgrade is applied, assert that it stays pending on the target", func(t *testing.T) {
		fixture := newUpgradeFixture(t, "source", ateapipb.ActorState_ACTOR_STATE_SUSPENDED)
		fixture.actors.resumeErr = status.Error(codes.Unavailable, "connection reset")

		_, err := fixture.apply()

		require.Error(t, err)
		require.NotErrorIs(t, err, ErrActorUpgradeRolledBack)
		require.Equal(t, []string{"update:target", "policy:target-revision", "resume"}, fixture.actors.calls)
		require.Equal(t, "target", fixture.actors.actor.GetActorTemplate().GetName())

		fixture.actors.resumeErr = nil
		actor, err := fixture.apply()
		require.NoError(t, err, "a retry continues the same upgrade")
		require.Equal(t, "target", actor.GetActorTemplate().GetName())
	})

	t.Run("Given an attempt that ends while the target runtime settles, when the upgrade is applied, assert that the Actor is suspended on the target and the upgrade stays pending", func(t *testing.T) {
		fixture := newUpgradeFixture(t, "source", ateapipb.ActorState_ACTOR_STATE_SUSPENDED)
		fixture.upgrade.Settle = time.Hour
		ctx, cancel := context.WithCancel(t.Context())
		fixture.actors.onCall = func(call string) {
			if call == "resume" {
				cancel()
			}
		}

		_, err := fixture.applyWith(ctx)

		require.ErrorIs(t, err, context.Canceled)
		require.NotErrorIs(t, err, ErrActorUpgradeRolledBack)
		require.Equal(t, []string{"update:target", "policy:target-revision", "resume", "suspend"}, fixture.actors.calls)
		fixture.assertSuspendedOn("target")
	})

	t.Run("Given a caller that disconnects while a crashed target is rolled back, when the upgrade is applied, assert that the rollback still completes", func(t *testing.T) {
		fixture := newUpgradeFixture(t, "source", ateapipb.ActorState_ACTOR_STATE_SUSPENDED)
		fixture.actors.crashAfterResume = true
		ctx, cancel := context.WithCancel(t.Context())
		fixture.actors.onCall = func(call string) {
			if call == "revert" {
				cancel()
			}
		}

		_, err := fixture.applyWith(ctx)

		require.ErrorIs(t, err, ErrActorUpgradeRolledBack)
		require.Equal(t, []string{"update:target", "policy:target-revision", "resume", "revert", "update:source", "policy:source-revision"}, fixture.actors.calls)
		fixture.assertSuspendedOn("source")
	})

	t.Run("Given an Actor replaced after preparation, when the upgrade is applied, assert that the replacement is not touched", func(t *testing.T) {
		fixture := newUpgradeFixture(t, "source", ateapipb.ActorState_ACTOR_STATE_RUNNING)
		transition, err := PrepareActorUpgrade(t.Context(), fixture.actors, fixture.upgrade)
		require.NoError(t, err)
		fixture.actors.actor.Metadata.Uid = "replacement"

		_, err = ApplyActorUpgrade(t.Context(), fixture.actors, transition)

		require.ErrorContains(t, err, "replaced")
		require.NotErrorIs(t, err, ErrActorUpgradeRolledBack)
		require.Empty(t, fixture.actors.calls)
	})

	t.Run("Given an Actor on an unrelated template, when the upgrade is prepared, assert that it is refused", func(t *testing.T) {
		fixture := newUpgradeFixture(t, "other", ateapipb.ActorState_ACTOR_STATE_SUSPENDED)

		_, err := PrepareActorUpgrade(t.Context(), fixture.actors, fixture.upgrade)

		require.ErrorContains(t, err, "template changed")
	})
}

func TestRepointedActorLifecycle(t *testing.T) {
	t.Run("Given an Actor an upgrade moved off the Session's revision, when its owner prepares and applies deletion, assert that the Actor is deleted", func(t *testing.T) {
		fixture := newUpgradeFixture(t, "target", ateapipb.ActorState_ACTOR_STATE_RUNNING)

		transition, err := PrepareActorDeletion(t.Context(), fixture.actors, fixture.upgrade.Source)
		require.NoError(t, err)
		require.Equal(t, "actor-uid", transition.ActorUID())
		require.NoError(t, ApplyActorTransition(t.Context(), fixture.actors, transition))

		require.Nil(t, fixture.actors.actor)
	})

	for _, operation := range []apiv1.RuntimeOperation{apiv1.RuntimeOperation_RUNTIME_OPERATION_SUSPEND, apiv1.RuntimeOperation_RUNTIME_OPERATION_DELETE} {
		t.Run("Given an Actor an upgrade moved off the Session's revision, when an ordinary "+operation.String()+" is prepared, assert that it is refused", func(t *testing.T) {
			fixture := newUpgradeFixture(t, "target", ateapipb.ActorState_ACTOR_STATE_RUNNING)

			_, err := PrepareActorTransition(t.Context(), fixture.actors, fixture.upgrade.Source, operation, nil)

			require.ErrorContains(t, err, "template changed")
		})
	}
}

type upgradeFixture struct {
	t       *testing.T
	actors  *upgradeActors
	upgrade ActorUpgrade
}

// newUpgradeFixture starts from one Actor holding the snapshot of its last
// suspension on the source template.
func newUpgradeFixture(t *testing.T, template string, state ateapipb.ActorState) *upgradeFixture {
	t.Helper()
	binding := func(name string) ActorBinding {
		return ActorBinding{InstanceID: "session", Revision: name + "-revision", Atespace: "team-a", Name: "actor", TemplateAtespace: "team-a", TemplateName: name}
	}
	actors := &upgradeActors{actor: &ateapipb.Actor{
		Metadata:      &ateapipb.ResourceMetadata{Atespace: "team-a", Name: "actor", Uid: "actor-uid"},
		ActorTemplate: &ateapipb.ObjectRef{Atespace: "team-a", Name: template},
		Status:        &ateapipb.ActorStatus{State: state, Snapshots: []*ateapipb.Snapshot{upgradeSnapshot(1)}},
	}}
	return &upgradeFixture{t: t, actors: actors, upgrade: ActorUpgrade{Source: binding("source"), Target: binding("target")}}
}

func (f *upgradeFixture) apply() (*ateapipb.Actor, error) {
	f.t.Helper()
	return f.applyWith(f.t.Context())
}

func (f *upgradeFixture) applyWith(ctx context.Context) (*ateapipb.Actor, error) {
	f.t.Helper()
	transition, err := PrepareActorUpgrade(ctx, f.actors, f.upgrade)
	require.NoError(f.t, err)
	return ApplyActorUpgrade(ctx, f.actors, transition)
}

func (f *upgradeFixture) assertSuspendedOn(template string) {
	f.t.Helper()
	require.Equal(f.t, template, f.actors.actor.GetActorTemplate().GetName())
	require.Equal(f.t, ateapipb.ActorState_ACTOR_STATE_SUSPENDED, f.actors.actor.GetStatus().GetState())
}

func upgradeSnapshot(generation int32) *ateapipb.Snapshot {
	return &ateapipb.Snapshot{Generation: generation, Fidelity: ateapipb.SnapshotFidelity_SNAPSHOT_FIDELITY_VOLUMES,
		DurableSnapshot: &ateapipb.SnapshotStorage{State: ateapipb.SnapshotStorageState_SNAPSHOT_STORAGE_STATE_COMPLETED,
			Object: &ateapipb.ObjectSnapshot{SnapshotUri: "s3://snapshots/" + string(rune('0'+generation))}}}
}

// upgradeActors models the Substrate rules an upgrade depends on: a template
// changes only while SUSPENDED, a suspension adds a snapshot, and a revert
// restores the latest one. A call on an ended context fails, as an RPC would.
// Unexpected calls use the embedded nil interface.
type upgradeActors struct {
	LifecycleClient
	actor            *ateapipb.Actor
	calls            []string
	onCall           func(call string)
	updateErr        error
	resumeErr        error
	crashAfterResume bool
}

// record notes a mutating call unless its context already ended.
func (a *upgradeActors) record(ctx context.Context, call string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	a.calls = append(a.calls, call)
	if a.onCall != nil {
		a.onCall(call)
	}
	return nil
}

func (a *upgradeActors) GetActor(ctx context.Context, _, _ string) (*ateapipb.Actor, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if a.actor == nil {
		return nil, status.Error(codes.NotFound, "missing")
	}
	return proto.CloneOf(a.actor), nil
}

func (a *upgradeActors) EnsureActorEgressPolicy(ctx context.Context, _, _, instanceID, revision string) error {
	if instanceID != "session" {
		return fmt.Errorf("policy applied to instance %q", instanceID)
	}
	return a.record(ctx, "policy:"+revision)
}

func (a *upgradeActors) UpdateActorTemplate(ctx context.Context, observed *ateapipb.Actor, _, name string) (*ateapipb.Actor, error) {
	if err := a.record(ctx, "update:"+name); err != nil {
		return nil, err
	}
	if a.updateErr != nil {
		return nil, a.updateErr
	}
	if observed.GetMetadata().GetUid() != a.actor.GetMetadata().GetUid() {
		return nil, status.Error(codes.Aborted, "actor changed")
	}
	if a.actor.Status.State != ateapipb.ActorState_ACTOR_STATE_SUSPENDED {
		return nil, status.Error(codes.FailedPrecondition, "actor is not suspended")
	}
	a.actor.ActorTemplate.Name = name
	return proto.CloneOf(a.actor), nil
}

func (a *upgradeActors) ResumeActor(ctx context.Context, _, _ string) (*ateapipb.Actor, error) {
	if err := a.record(ctx, "resume"); err != nil {
		return nil, err
	}
	a.actor.Status.State = ateapipb.ActorState_ACTOR_STATE_RUNNING
	if a.resumeErr != nil {
		return nil, a.resumeErr
	}
	resumed := proto.CloneOf(a.actor)
	if a.crashAfterResume {
		a.actor.Status.State = ateapipb.ActorState_ACTOR_STATE_CRASHED
	}
	return resumed, nil
}

func (a *upgradeActors) SuspendActor(ctx context.Context, _, _ string) (*ateapipb.Actor, error) {
	if err := a.record(ctx, "suspend"); err != nil {
		return nil, err
	}
	a.actor.Status.State = ateapipb.ActorState_ACTOR_STATE_SUSPENDED
	next := LatestActorSnapshot(a.actor).GetGeneration() + 1
	if a.actor.GetActorTemplate().GetName() == "source" {
		next = 1 // Suspending the source runtime is not what the assertions distinguish.
	}
	a.actor.Status.Snapshots = []*ateapipb.Snapshot{upgradeSnapshot(next)}
	return proto.CloneOf(a.actor), nil
}

func (a *upgradeActors) RevertActor(ctx context.Context, _, _ string) (*ateapipb.Actor, error) {
	if err := a.record(ctx, "revert"); err != nil {
		return nil, err
	}
	if a.actor.Status.State != ateapipb.ActorState_ACTOR_STATE_CRASHED {
		return nil, status.Error(codes.FailedPrecondition, "actor is not crashed")
	}
	a.actor.Status.State = ateapipb.ActorState_ACTOR_STATE_SUSPENDED
	return proto.CloneOf(a.actor), nil
}

func (a *upgradeActors) DeleteActor(context.Context, string, string, string) error {
	a.calls = append(a.calls, "delete")
	a.actor = nil
	return nil
}
