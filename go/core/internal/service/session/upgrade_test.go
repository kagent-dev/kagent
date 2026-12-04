package session

import (
	"context"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2apb/v1"
	"github.com/stretchr/testify/require"
	ateapipb "go.ate.dev/substrate/api/ateapi/v1"
	"go.opentelemetry.io/otel/metric/noop"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
	"github.com/kagent-dev/kagent/go/core/internal/database"
	"github.com/kagent-dev/kagent/go/core/internal/substrate"
)

func TestSessionUpgrade(t *testing.T) {
	t.Run("Given a Session behind its Agent, when it is upgraded without a target, assert that it runs the latest revision on the same Actor", func(t *testing.T) {
		fixture := newUpgradeWorkflowFixture(t)

		upgraded, err := fixture.workflow.Upgrade(t.Context(), fixture.session)

		require.NoError(t, err)
		require.Equal(t, "revision-2", upgraded.PreparedRevision)
		require.Equal(t, apiv1.RuntimeOperation_RUNTIME_OPERATION_NONE, upgraded.Operation)
		require.Equal(t, apiv1.RuntimeState_RUNTIME_STATE_READY, upgraded.State)
		actor := fixture.actor()
		require.Equal(t, "assistant-kagent-revision-2", actor.GetActorTemplate().GetName())
		require.Equal(t, "actor-uid", actor.GetMetadata().GetUid())
		require.Equal(t, ateapipb.ActorState_ACTOR_STATE_SUSPENDED, actor.GetStatus().GetState())
		require.Equal(t, "revision-2", fixture.actors.policyRevision, "egress follows the upgraded revision")
		require.Equal(t, fixture.session.Id, fixture.actors.policyInstance, "egress is keyed by the Session's instance")
	})

	t.Run("Given a Session on its Agent's latest revision, when it is upgraded again, assert that the Actor is not touched", func(t *testing.T) {
		fixture := newUpgradeWorkflowFixture(t)
		upgraded, err := fixture.workflow.Upgrade(t.Context(), fixture.session)
		require.NoError(t, err)
		fixture.actors.resumes = 0

		again, err := fixture.workflow.Upgrade(t.Context(), upgraded)

		require.NoError(t, err)
		require.Equal(t, "revision-2", again.PreparedRevision)
		require.Zero(t, fixture.actors.resumes)
	})

	t.Run("Given a target Substrate finds incompatible, when the Session is upgraded, assert that it is refused and the Session keeps working on its revision", func(t *testing.T) {
		fixture := newUpgradeWorkflowFixture(t)
		fixture.actors.updateErr = status.Error(codes.FailedPrecondition, "volumes changed")

		_, err := fixture.workflow.Upgrade(t.Context(), fixture.session)

		require.ErrorIs(t, err, database.ErrFailedPrecondition)
		require.ErrorContains(t, err, "volumes changed")
		fixture.assertIdleOn("revision-1")
		require.Equal(t, "assistant-kagent-revision", fixture.actor().GetActorTemplate().GetName())
	})

	t.Run("Given a target runtime that crashes on the conversation, when the Session is upgraded, assert that the previous runtime is restored and a later upgrade can succeed", func(t *testing.T) {
		fixture := newUpgradeWorkflowFixture(t)
		fixture.actors.crashAfterResume = true

		_, err := fixture.workflow.Upgrade(t.Context(), fixture.session)

		require.ErrorIs(t, err, database.ErrFailedPrecondition)
		fixture.assertIdleOn("revision-1")
		actor := fixture.actor()
		require.Equal(t, "assistant-kagent-revision", actor.GetActorTemplate().GetName())
		require.Equal(t, ateapipb.ActorState_ACTOR_STATE_SUSPENDED, actor.GetStatus().GetState())
		require.Equal(t, "revision-1", fixture.actors.policyRevision)

		fixture.actors.crashAfterResume = false
		upgraded, err := fixture.workflow.Upgrade(t.Context(), fixture.session)
		require.NoError(t, err)
		require.Equal(t, "revision-2", upgraded.PreparedRevision)
	})

	t.Run("Given a start whose response is lost, when the Session is upgraded, assert that the upgrade stays pending and a repeated call completes it", func(t *testing.T) {
		fixture := newUpgradeWorkflowFixture(t)
		fixture.actors.resumeErr = status.Error(codes.Unavailable, "connection reset")

		_, err := fixture.workflow.Upgrade(t.Context(), fixture.session)

		require.Error(t, err)
		require.NotErrorIs(t, err, database.ErrFailedPrecondition)
		pending, err := fixture.store.GetSessionByID(t.Context(), fixture.session.Id)
		require.NoError(t, err)
		require.Equal(t, apiv1.RuntimeOperation_RUNTIME_OPERATION_UPGRADE, pending.Operation)
		require.Equal(t, "revision-1", pending.PreparedRevision)

		fixture.actors.resumeErr = nil
		upgraded, err := fixture.workflow.Upgrade(t.Context(), fixture.session)
		require.NoError(t, err)
		require.Equal(t, "revision-2", upgraded.PreparedRevision)
	})

	t.Run("Given an upgrade left pending with its Actor running on the target, when the runtime reports idle, assert that the Actor is suspended and a repeated call completes the upgrade", func(t *testing.T) {
		fixture := newUpgradeWorkflowFixture(t)
		fixture.actors.resumeErr = status.Error(codes.Unavailable, "connection reset")
		_, err := fixture.workflow.Upgrade(t.Context(), fixture.session)
		require.Error(t, err)
		require.Equal(t, ateapipb.ActorState_ACTOR_STATE_RUNNING, fixture.actor().GetStatus().GetState())
		fixture.actors.resumeErr = nil

		require.NoError(t, fixture.store.ReportSessionIdle(t.Context(), fixture.session.Id))
		work, err := fixture.store.ClaimSessionQuiescence(t.Context())
		require.NoError(t, err)
		fixture.workflow.quiesceIdleSession(t.Context(), work)

		require.Equal(t, ateapipb.ActorState_ACTOR_STATE_SUSPENDED, fixture.actor().GetStatus().GetState())
		require.Equal(t, "assistant-kagent-revision-2", fixture.actor().GetActorTemplate().GetName())
		pending, err := fixture.store.GetSessionByID(t.Context(), fixture.session.Id)
		require.NoError(t, err)
		require.Equal(t, apiv1.RuntimeOperation_RUNTIME_OPERATION_UPGRADE, pending.Operation)
		require.Equal(t, "revision-1", pending.PreparedRevision)
		_, err = fixture.store.ClaimSessionQuiescence(t.Context())
		require.ErrorIs(t, err, database.ErrNotFound, "the suspension must be recorded, not left to repeat")
		upgraded, err := fixture.workflow.Upgrade(t.Context(), fixture.session)
		require.NoError(t, err)
		require.Equal(t, "revision-2", upgraded.PreparedRevision)
	})

	t.Run("Given an upgrade left pending on the target template, when the Session is deleted, assert that its Actor is removed", func(t *testing.T) {
		fixture := newUpgradeWorkflowFixture(t)
		fixture.actors.resumeErr = status.Error(codes.Unavailable, "connection reset")
		_, err := fixture.workflow.Upgrade(t.Context(), fixture.session)
		require.Error(t, err)
		require.Equal(t, "assistant-kagent-revision-2", fixture.actor().GetActorTemplate().GetName())

		_, err = fixture.workflow.Delete(t.Context(), fixture.session, true)

		require.NoError(t, err)
		require.Empty(t, fixture.actors.actors)
		_, err = fixture.store.GetSessionByID(t.Context(), fixture.session.Id)
		require.ErrorIs(t, err, database.ErrNotFound)
	})

	t.Run("Given Substrate cannot be read, when the Session is upgraded, assert that no upgrade is left behind", func(t *testing.T) {
		fixture := newUpgradeWorkflowFixture(t)
		fixture.actors.readErr = status.Error(codes.Unavailable, "substrate down")

		_, err := fixture.workflow.Upgrade(t.Context(), fixture.session)

		require.Error(t, err)
		require.NotErrorIs(t, err, database.ErrFailedPrecondition)
		fixture.assertIdleOn("revision-1")
	})
}

type upgradeWorkflowFixture struct {
	t        *testing.T
	store    *database.Client
	actors   *upgradeTestActors
	workflow *ActorWorkflow
	session  *apiv1.Session
}

// newUpgradeWorkflowFixture creates a Session on revision-1 and then records
// revision-2 as its Agent's latest revision. PostgreSQL is real; Actors are faked.
func newUpgradeWorkflowFixture(t *testing.T) *upgradeWorkflowFixture {
	t.Helper()
	store, session := lifecycleFixture(t)
	actors := &upgradeTestActors{lifecycleTestActors: &lifecycleTestActors{actors: map[string]*ateapipb.Actor{}}}
	workflow := NewActorWorkflow(store.Client, actors, make(chan struct{}, 1), nil, time.Second, noop.NewMeterProvider())
	workflow.upgradeSettle = 0
	session, err := workflow.Create(t.Context(), session)
	require.NoError(t, err)
	require.NoError(t, store.UpsertAgentDefinition(t.Context(), database.AgentDefinition{Namespace: "team-a", AgentName: "assistant", AgentUID: "template-uid", DesiredRevision: "revision-2"}))
	_, err = store.RecordRuntimeRevision(t.Context(), database.RuntimeRevision{
		Revision: "revision-2", Namespace: "team-a", AgentName: "assistant", AgentUID: "template-uid",
		SourceSnapshot: []byte("{}"), AgentCard: &a2apb.AgentCard{Name: "assistant"}, EgressDestinations: []string{},
		ActorTemplateAtespace: "team-a", ActorTemplateName: "assistant-kagent-revision-2", ActorTemplateUID: "actor-template-uid-2",
	}, database.RecordRevisionOptions{Ready: true})
	require.NoError(t, err)
	return &upgradeWorkflowFixture{t: t, store: store.Client, actors: actors, workflow: workflow, session: session}
}

func (f *upgradeWorkflowFixture) actor() *ateapipb.Actor {
	f.t.Helper()
	actor := f.actors.actors[actorKey("team-a", substrate.ActorName(f.session.Id))]
	require.NotNil(f.t, actor)
	return actor
}

func (f *upgradeWorkflowFixture) assertIdleOn(revision string) {
	f.t.Helper()
	session, err := f.store.GetSessionByID(f.t.Context(), f.session.Id)
	require.NoError(f.t, err)
	require.True(f.t, database.LifecycleIdle(session))
	require.Equal(f.t, revision, session.PreparedRevision)
}

// UpdateActorTemplate follows Substrate: only a SUSPENDED Actor changes template.
func (a *lifecycleTestActors) UpdateActorTemplate(_ context.Context, observed *ateapipb.Actor, atespace, name string) (*ateapipb.Actor, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	metadata := observed.GetMetadata()
	actor := a.actors[actorKey(metadata.GetAtespace(), metadata.GetName())]
	if actor == nil {
		return nil, status.Error(codes.NotFound, "missing")
	}
	if actor.GetMetadata().GetUid() != metadata.GetUid() {
		return nil, status.Error(codes.Aborted, "actor changed")
	}
	if actor.Status.State != ateapipb.ActorState_ACTOR_STATE_SUSPENDED {
		return nil, status.Error(codes.FailedPrecondition, "actor is not suspended")
	}
	actor.ActorTemplate = &ateapipb.ObjectRef{Atespace: atespace, Name: name}
	return proto.CloneOf(actor), nil
}

// upgradeTestActors injects the Substrate outcomes an upgrade must survive.
type upgradeTestActors struct {
	*lifecycleTestActors
	readErr          error
	updateErr        error
	resumeErr        error
	crashAfterResume bool
	resumes          int
}

func (a *upgradeTestActors) GetActor(ctx context.Context, atespace, name string) (*ateapipb.Actor, error) {
	if a.readErr != nil {
		return nil, a.readErr
	}
	return a.lifecycleTestActors.GetActor(ctx, atespace, name)
}

func (a *upgradeTestActors) UpdateActorTemplate(ctx context.Context, observed *ateapipb.Actor, atespace, name string) (*ateapipb.Actor, error) {
	if a.updateErr != nil {
		return nil, a.updateErr
	}
	return a.lifecycleTestActors.UpdateActorTemplate(ctx, observed, atespace, name)
}

// ResumeActor always starts the runtime; resumeErr loses only the response.
func (a *upgradeTestActors) ResumeActor(ctx context.Context, atespace, name string) (*ateapipb.Actor, error) {
	a.resumes++
	actor, err := a.lifecycleTestActors.ResumeActor(ctx, atespace, name)
	if err != nil || a.resumeErr != nil {
		return nil, a.resumeErr
	}
	if a.crashAfterResume {
		a.mu.Lock()
		a.actors[actorKey(atespace, name)].Status.State = ateapipb.ActorState_ACTOR_STATE_CRASHED
		a.mu.Unlock()
	}
	return actor, nil
}
