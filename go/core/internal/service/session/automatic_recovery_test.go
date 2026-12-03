package session

import (
	"context"
	"crypto/sha256"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	ateapipb "go.ate.dev/substrate/api/ateapi/v1"
	"go.opentelemetry.io/otel/metric/noop"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
	"github.com/kagent-dev/kagent/go/core/internal/database"
	"github.com/kagent-dev/kagent/go/core/internal/substrate"
)

// crashAwareActors refuses to suspend a crashed Actor, as Substrate does.
type crashAwareActors struct{ *lifecycleTestActors }

func (a crashAwareActors) SuspendActor(ctx context.Context, atespace, name string) (*ateapipb.Actor, error) {
	actor, err := a.GetActor(ctx, atespace, name)
	if err != nil {
		return nil, err
	}
	if actor.GetStatus().GetState() == ateapipb.ActorState_ACTOR_STATE_CRASHED {
		return nil, status.Error(codes.FailedPrecondition, "actor is crashed")
	}
	return a.lifecycleTestActors.SuspendActor(ctx, atespace, name)
}

func actorState(t *testing.T, actors *lifecycleTestActors, session *apiv1.Session) ateapipb.ActorState {
	t.Helper()
	actor, err := actors.GetActor(t.Context(), "team-a", substrate.ActorName(session.Id))
	require.NoError(t, err)
	return actor.GetStatus().GetState()
}

func TestIdleSuspensionOfCrashedRuntime(t *testing.T) {
	for _, scenario := range []struct {
		name      string
		automatic bool
		actor     ateapipb.ActorState
		reserve   error
	}{
		{"Given automatic recovery, when the idle suspension of a crashed runtime fails, assert that the runtime is reverted and the Session accepts input", true, ateapipb.ActorState_ACTOR_STATE_SUSPENDED, nil},
		{"Given automatic recovery is disabled, when the idle suspension of a crashed runtime fails, assert that the claim keeps the Session busy", false, ateapipb.ActorState_ACTOR_STATE_CRASHED, database.ErrDispatchBusy},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			store, actors, session, task, version := crashedTurnFixture(t)
			task.Status.State = a2a.TaskStateCompleted
			hash := sha256.Sum256([]byte("completed"))
			version, err := store.UpdateSessionTask(t.Context(), session.Id, version, hash[:], task, task, "")
			require.NoError(t, err)
			require.NoError(t, store.SettleSessionTask(t.Context(), session.Id, string(task.ID), version))
			work, err := store.ClaimSessionQuiescence(t.Context())
			require.NoError(t, err)

			workflow := NewActorWorkflow(store, crashAwareActors{actors}, make(chan struct{}, 1), time.Minute, noop.NewMeterProvider(), WithAutomaticRecovery(scenario.automatic))
			workflow.quiesceIdleSession(t.Context(), work)

			require.Equal(t, scenario.actor, actorState(t, actors, session))
			require.ErrorIs(t, store.ReserveSessionDispatch(t.Context(), session.Id, uuid.New(), ""), scenario.reserve)
			stored, err := store.GetSettledSessionTask(t.Context(), session.Id, string(task.ID), nil)
			require.NoError(t, err)
			require.Equal(t, a2a.TaskStateCompleted, stored.Status.State, "the settled reply survives the revert")
		})
	}
}

func TestDeadlineSuspendOfCrashedRuntime(t *testing.T) {
	t.Run("Given automatic recovery, when deadline cleanup suspends a Session whose runtime crashed mid-turn, assert that the turn fails and the runtime is suspended", func(t *testing.T) {
		store, actors, session, task, _ := crashedTurnFixture(t)
		workflow := NewActorWorkflow(store, crashAwareActors{actors}, make(chan struct{}, 1), time.Minute, noop.NewMeterProvider(), WithAutomaticRecovery(true))

		_, err := workflow.Suspend(t.Context(), session)

		require.NoError(t, err)
		require.Equal(t, ateapipb.ActorState_ACTOR_STATE_SUSPENDED, actorState(t, actors, session))
		stored, err := store.GetSessionTask(t.Context(), session.Id, string(task.ID), nil)
		require.NoError(t, err)
		require.Equal(t, a2a.TaskStateFailed, stored.Status.State)
	})
	t.Run("Given automatic recovery is disabled, when deadline cleanup suspends a Session whose runtime crashed mid-turn, assert that it fails and leaves the turn active", func(t *testing.T) {
		store, actors, session, task, _ := crashedTurnFixture(t)
		workflow := NewActorWorkflow(store, crashAwareActors{actors}, make(chan struct{}, 1), time.Minute, noop.NewMeterProvider())

		_, err := workflow.Suspend(t.Context(), session)

		require.Error(t, err)
		require.Equal(t, ateapipb.ActorState_ACTOR_STATE_CRASHED, actorState(t, actors, session))
		stored, err := store.GetSessionTask(t.Context(), session.Id, string(task.ID), nil)
		require.NoError(t, err)
		require.Equal(t, a2a.TaskStateWorking, stored.Status.State)
	})
}
