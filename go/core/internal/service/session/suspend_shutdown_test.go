package session

import (
	"context"
	"crypto/sha256"
	"sync/atomic"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	ateapipb "go.ate.dev/substrate/api/ateapi/v1"
	"go.opentelemetry.io/otel/metric/noop"

	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
	"github.com/kagent-dev/kagent/go/core/internal/database"
)

func testDigest(value string) []byte {
	digest := sha256.Sum256([]byte(value))
	return digest[:]
}

// activeTurnFixture returns a ready session whose RUNNING runtime has saved a
// WORKING task, as at the moment its worker disappears or the controller stops.
func activeTurnFixture(t *testing.T) (*lifecycleTestStore, *lifecycleTestActors, *ActorWorkflow, *apiv1.Session, *a2a.Task, int64) {
	t.Helper()
	store, session := lifecycleFixture(t)
	actors := &lifecycleTestActors{actors: map[string]*ateapipb.Actor{}}
	workflow := NewActorWorkflow(store, actors, make(chan struct{}, 1), time.Second, noop.NewMeterProvider())
	session, err := workflow.Create(t.Context(), session)
	require.NoError(t, err)
	actors.setState(session, ateapipb.ActorState_ACTOR_STATE_RUNNING)
	message := a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("hello"))
	message.ContextID = session.ContextId
	task := a2a.NewSubmittedTask(message, message)
	version, err := store.CreateRuntimeTask(t.Context(), session.Id, testDigest("create"), task, "")
	require.NoError(t, err)
	task.Status = a2a.TaskStatus{State: a2a.TaskStateWorking}
	version, err = store.UpdateSessionTask(t.Context(), session.Id, version, testDigest("working"), task, task, "")
	require.NoError(t, err)
	return store, actors, workflow, session, task, version
}

// idleTurnFixture returns a session whose finished turn waits for idle
// suspension: its quiescence is pending and unclaimed.
func idleTurnFixture(t *testing.T) (*lifecycleTestStore, *lifecycleTestActors, *ActorWorkflow, *apiv1.Session) {
	t.Helper()
	store, actors, workflow, session, task, version := activeTurnFixture(t)
	task.Status = a2a.TaskStatus{State: a2a.TaskStateCompleted}
	version, err := store.UpdateSessionTask(t.Context(), session.Id, version, testDigest("completed"), task, task, "")
	require.NoError(t, err)
	require.NoError(t, store.SettleSessionTask(t.Context(), session.Id, string(task.ID), version))
	return store, actors, workflow, session
}

// shutdownSuspendActors holds SuspendActor until released and reports
// whether the call's context was still alive then.
type shutdownSuspendActors struct {
	*lifecycleTestActors
	entered chan struct{}
	release chan struct{}
	alive   chan bool
}

func (a *shutdownSuspendActors) SuspendActor(ctx context.Context, atespace, name string) (*ateapipb.Actor, error) {
	close(a.entered)
	select {
	case <-a.release:
		a.alive <- true
		return a.lifecycleTestActors.SuspendActor(ctx, atespace, name)
	case <-ctx.Done():
		a.alive <- false
		return nil, ctx.Err()
	}
}

// A controller stopped right after a turn must finish the idle suspension it
// claimed instead of leaving the Actor SUSPENDING with its worker.
func TestIdleSuspendSurvivesControllerShutdown(t *testing.T) {
	store, base, _, session := idleTurnFixture(t)
	actors := &shutdownSuspendActors{lifecycleTestActors: base, entered: make(chan struct{}), release: make(chan struct{}), alive: make(chan bool, 1)}
	workflow := NewActorWorkflow(store, actors, make(chan struct{}, 1), time.Hour, noop.NewMeterProvider())
	ctx, cancel := context.WithCancel(t.Context())
	stopped := make(chan error, 1)
	go func() { stopped <- workflow.Start(ctx) }()

	select {
	case <-actors.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("idle work was not claimed")
	}
	cancel() // SIGTERM
	select {
	case <-stopped:
		t.Fatal("shutdown did not wait for the claimed suspension")
	case <-time.After(200 * time.Millisecond):
	}
	close(actors.release)
	require.True(t, <-actors.alive, "shutdown cancelled the claimed suspension")
	select {
	case err := <-stopped:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("shutdown did not finish after the suspension")
	}
	require.Equal(t, ateapipb.ActorState_ACTOR_STATE_SUSPENDED, base.state(session))
	_, err := store.ClaimSessionQuiescence(t.Context())
	require.ErrorIs(t, err, database.ErrNotFound, "the suspension's outcome must be recorded")
	require.NoError(t, store.ReserveSessionDispatch(t.Context(), session.Id, uuid.New(), ""))
}

// hangingFinishStore never records an idle outcome before its context ends,
// like a database that is slow during a rollout. budgets reports the time
// each attempt had left when it started.
type hangingFinishStore struct {
	*lifecycleTestStore
	finishes atomic.Int32
	budgets  chan time.Duration
}

func (s *hangingFinishStore) FinishSessionQuiescence(ctx context.Context, _ *database.SessionQuiescence, _ *database.SessionTaskSnapshot) error {
	s.finishes.Add(1)
	if deadline, ok := ctx.Deadline(); ok {
		select {
		case s.budgets <- time.Until(deadline):
		default:
		}
	}
	<-ctx.Done()
	return ctx.Err()
}

// On SIGTERM the manager waits ManagerShutdownTimeout, the period app.go gives
// it, for runnables. Idle work's worst case is a suspension that ends just
// within its shutdown grace followed by one record attempt that takes its
// whole bound; that sum must fit strictly inside the manager's period, with
// margin, or the kubelet's SIGKILL can cut the record. Shutdown gives the
// record exactly one attempt of that bound and waits for nothing else.
func TestIdleShutdownBudgetFitsTheManager(t *testing.T) {
	const margin = 5 * time.Second
	require.LessOrEqual(t, idleSuspendShutdownGrace+idleFinishTimeout+margin, ManagerShutdownTimeout,
		"idle shutdown budget %s + %s leaves less than %s of the manager's %s", idleSuspendShutdownGrace, idleFinishTimeout, margin, ManagerShutdownTimeout)

	store, base, _, _ := idleTurnFixture(t)
	slow := &hangingFinishStore{lifecycleTestStore: store, budgets: make(chan time.Duration, 4)}
	actors := &shutdownSuspendActors{lifecycleTestActors: base, entered: make(chan struct{}), release: make(chan struct{}), alive: make(chan bool, 1)}
	workflow := NewActorWorkflow(slow, actors, make(chan struct{}, 1), time.Hour, noop.NewMeterProvider())
	// The grace only has to outlast the release below; the record's bound is
	// what this test measures.
	workflow.shutdownGrace, workflow.finishTimeout = time.Minute, 300*time.Millisecond
	ctx, cancel := context.WithCancel(t.Context())
	stopped := make(chan error, 1)
	go func() { stopped <- workflow.Start(ctx) }()
	select {
	case <-actors.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("idle work was not claimed")
	}

	cancel()              // SIGTERM
	close(actors.release) // the suspension ends within the grace
	require.True(t, <-actors.alive)
	select {
	case err := <-stopped:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("shutdown did not return")
	}
	require.EqualValues(t, 1, slow.finishes.Load(), "shutdown gives the record one attempt")
	budget := <-slow.budgets
	require.Greater(t, budget, time.Duration(0))
	require.LessOrEqual(t, budget, workflow.finishTimeout, "the record attempt is bounded by finishTimeout")
}
