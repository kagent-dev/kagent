package session

import (
	"context"
	"sync/atomic"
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

// A client that waits on a task or its push notification sends nothing more, so
// only the sweep can tell it that the runtime crashed.
func TestCrashSweepSettlesTurnsNoClientIsWatching(t *testing.T) {
	t.Run("Given a turn whose runtime crashed, when the sweeper runs, assert that the turn fails and the runtime is restored without a client request", func(t *testing.T) {
		store, actors, session, task, _ := crashedTurnFixture(t)
		pushWake := make(chan struct{}, 1)
		workflow := NewActorWorkflow(store, actors, make(chan struct{}, 1), pushWake, time.Second, noop.NewMeterProvider())
		sweeper, err := NewCrashSweeper(store, workflow, time.Hour)
		require.NoError(t, err)
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)

		go func() { done <- sweeper.Start(ctx) }()
		t.Cleanup(func() { cancel(); require.NoError(t, <-done) })

		require.Eventually(t, func() bool {
			settled, _, err := store.GetVersionedSessionTask(t.Context(), session.Id, string(task.ID))
			return err == nil && settled.Status.State == a2a.TaskStateFailed
		}, 5*time.Second, 10*time.Millisecond, "the first sweep runs at startup")
		select {
		case <-pushWake:
		case <-time.After(5 * time.Second):
			t.Fatal("the push worker was not told about the failed turn")
		}
		require.Eventually(t, func() bool {
			recovered, err := store.GetSessionByID(t.Context(), session.Id)
			return err == nil && database.LifecycleIdle(recovered)
		}, 5*time.Second, 10*time.Millisecond)
		actor, err := actors.GetActor(t.Context(), "team-a", substrate.ActorName(session.Id))
		require.NoError(t, err)
		require.Equal(t, ateapipb.ActorState_ACTOR_STATE_SUSPENDED, actor.GetStatus().GetState())
	})

	t.Run("Given more crashed turns than the sweeper restores at once, when the sweeper runs, assert that every turn fails before any runtime is restored", func(t *testing.T) {
		store, base, session, task, _ := crashedTurnFixture(t)
		turns := map[string]a2a.TaskID{session.Id: task.ID}
		for range crashSweepConcurrency {
			another, _, err := store.CreateSession(t.Context(), &apiv1.Session{Id: uuid.NewString(), Creator: session.Creator, Agent: session.Agent}, uuid.NewString())
			require.NoError(t, err)
			another, task, _ := crashTurn(t, store, base, another)
			turns[another.Id] = task.ID
		}
		var open atomic.Int32
		actors := &recoveryTestActors{lifecycleTestActors: base, revert: func(ctx context.Context, atespace, name string) (*ateapipb.Actor, error) {
			for id, taskID := range turns {
				turn, _, err := store.GetVersionedSessionTask(ctx, id, string(taskID))
				if err != nil || turn.Status.State != a2a.TaskStateFailed {
					open.Add(1)
				}
			}
			return base.RevertActor(ctx, atespace, name)
		}}

		newTestCrashSweeper(t, store, actors).sweep(t.Context())

		require.Zero(t, open.Load(), "a restore started while a crashed turn was still open")
		for id := range turns {
			recovered, err := store.GetSessionByID(t.Context(), id)
			require.NoError(t, err)
			require.True(t, database.LifecycleIdle(recovered))
		}
	})

	t.Run("Given a turn on a healthy runtime, when the sweeper runs, assert that the turn keeps running", func(t *testing.T) {
		store, base, session, task, _ := crashedTurnFixture(t)
		base.actors[actorKey("team-a", substrate.ActorName(session.Id))].Status.State = ateapipb.ActorState_ACTOR_STATE_RUNNING
		actors := &recoveryTestActors{lifecycleTestActors: base, revert: func(context.Context, string, string) (*ateapipb.Actor, error) {
			t.Fatal("a healthy runtime was reverted")
			return nil, nil
		}}
		sweeper := newTestCrashSweeper(t, store, actors)

		sweeper.sweep(t.Context())

		running, _, err := store.GetVersionedSessionTask(t.Context(), session.Id, string(task.ID))
		require.NoError(t, err)
		require.Equal(t, a2a.TaskStateWorking, running.Status.State)
		current, err := store.GetSessionByID(t.Context(), session.Id)
		require.NoError(t, err)
		require.True(t, database.LifecycleIdle(current))
	})

	t.Run("Given a turn whose Actor is gone, when the sweeper runs, assert that the turn fails and the runtime is recorded as lost", func(t *testing.T) {
		store, actors, session, task, _ := crashedTurnFixture(t)
		delete(actors.actors, actorKey("team-a", substrate.ActorName(session.Id)))
		sweeper := newTestCrashSweeper(t, store, actors)

		sweeper.sweep(t.Context())

		failed, _, err := store.GetVersionedSessionTask(t.Context(), session.Id, string(task.ID))
		require.NoError(t, err)
		require.Equal(t, a2a.TaskStateFailed, failed.Status.State)
		lost, err := store.GetSessionByID(t.Context(), session.Id)
		require.NoError(t, err)
		require.True(t, database.RuntimeLost(lost))
	})

	t.Run("Given a recovery whose revert failed, when the sweeper runs again, assert that the recovery finishes", func(t *testing.T) {
		store, base, session, _, _ := crashedTurnFixture(t)
		unavailable := &recoveryTestActors{lifecycleTestActors: base, revert: func(context.Context, string, string) (*ateapipb.Actor, error) {
			return nil, status.Error(codes.Unavailable, "control plane unavailable")
		}}
		newTestCrashSweeper(t, store, unavailable).sweep(t.Context())
		pending, err := store.GetSessionByID(t.Context(), session.Id)
		require.NoError(t, err)
		require.Equal(t, apiv1.RuntimeOperation_RUNTIME_OPERATION_REVERT, pending.Operation, "the failed attempt keeps the recovery admitted")

		newTestCrashSweeper(t, store, base).sweep(t.Context())

		recovered, err := store.GetSessionByID(t.Context(), session.Id)
		require.NoError(t, err)
		require.True(t, database.LifecycleIdle(recovered))
	})
}

func TestCrashSweeperConfiguration(t *testing.T) {
	for _, interval := range []time.Duration{0, -time.Second} {
		_, err := NewCrashSweeper(nil, nil, interval)
		require.ErrorContains(t, err, "interval must be positive")
	}
	sweeper, err := NewCrashSweeper(nil, nil, time.Minute)
	require.NoError(t, err)
	require.True(t, sweeper.NeedLeaderElection())
}

func newTestCrashSweeper(t *testing.T, store *lifecycleTestStore, actors actorClient) *CrashSweeper {
	t.Helper()
	workflow := NewActorWorkflow(store, actors, make(chan struct{}, 1), nil, time.Second, noop.NewMeterProvider())
	sweeper, err := NewCrashSweeper(store, workflow, time.Hour)
	require.NoError(t, err)
	return sweeper
}
