package session

import (
	"context"
	"crypto/sha256"
	"sync"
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

type quiescenceRecoveryActors struct {
	*lifecycleTestActors
	mu           sync.Mutex
	getFn        func(ctx context.Context, atespace, name string) (*ateapipb.Actor, error)
	suspendFn    func(ctx context.Context, atespace, name string) (*ateapipb.Actor, error)
	suspendCalls int
}

func (a *quiescenceRecoveryActors) GetActor(ctx context.Context, atespace, name string) (*ateapipb.Actor, error) {
	a.mu.Lock()
	fn := a.getFn
	a.mu.Unlock()
	if fn != nil {
		return fn(ctx, atespace, name)
	}
	return a.lifecycleTestActors.GetActor(ctx, atespace, name)
}

func (a *quiescenceRecoveryActors) SuspendActor(ctx context.Context, atespace, name string) (*ateapipb.Actor, error) {
	a.mu.Lock()
	a.suspendCalls++
	fn := a.suspendFn
	a.mu.Unlock()
	if fn != nil {
		return fn(ctx, atespace, name)
	}
	return a.lifecycleTestActors.SuspendActor(ctx, atespace, name)
}

func settledRecoverySessionFixture(t *testing.T) (*lifecycleTestStore, *apiv1.Session, *quiescenceRecoveryActors, *ActorWorkflow) {
	t.Helper()
	store, session := lifecycleFixture(t)
	base := &lifecycleTestActors{actors: map[string]*ateapipb.Actor{}}
	actors := &quiescenceRecoveryActors{lifecycleTestActors: base}
	workflow := NewActorWorkflow(store, actors, make(chan struct{}, 1), time.Hour, noop.NewMeterProvider())

	created, err := workflow.Create(t.Context(), session)
	require.NoError(t, err)

	message := a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("hello"))
	message.ContextID = created.ContextId
	task := a2a.NewSubmittedTask(message, message)
	task.Status.State = a2a.TaskStateCompleted
	hash := sha256.Sum256([]byte("recovery-" + created.Id))
	version, err := store.CreateRuntimeTask(t.Context(), created.Id, hash[:], task, "")
	require.NoError(t, err)
	require.NoError(t, store.SettleSessionTask(t.Context(), created.Id, string(task.ID), version))

	return store, created, actors, workflow
}

func TestQuiescenceRecoveryOutcomes(t *testing.T) {
	t.Run("Given a missing actor, when quiescence runs, assert that the claim is retired immediately and Delete succeeds", func(t *testing.T) {
		store, session, actors, workflow := settledRecoverySessionFixture(t)
		actors.getFn = func(context.Context, string, string) (*ateapipb.Actor, error) {
			return nil, status.Error(codes.NotFound, "actor gone")
		}

		work, err := store.ClaimSessionQuiescence(t.Context())
		require.NoError(t, err)
		workflow.quiesceIdleSession(t.Context(), work)

		_, err = store.ClaimSessionQuiescence(t.Context())
		require.ErrorIs(t, err, database.ErrNotFound, "missing actor must retire the quiescence request")

		deleted, err := workflow.Delete(t.Context(), session, false)
		require.NoError(t, err)
		require.Equal(t, apiv1.RuntimeState_RUNTIME_STATE_DELETED, deleted.State)
	})

	t.Run("Given a suspension that returns Aborted while Substrate holds the lease, when retried on takeover, assert that it stays held until it succeeds", func(t *testing.T) {
		store, session, actors, workflow := settledRecoverySessionFixture(t)
		var calls int
		actors.suspendFn = func(ctx context.Context, atespace, name string) (*ateapipb.Actor, error) {
			calls++
			if calls == 1 {
				return nil, status.Error(codes.Aborted, "another workflow holds the actor lease")
			}
			return actors.lifecycleTestActors.SuspendActor(ctx, atespace, name)
		}

		work, err := store.ClaimSessionQuiescence(t.Context())
		require.NoError(t, err)
		require.Equal(t, 0, work.ReconcileAttempts)
		workflow.quiesceIdleSession(t.Context(), work)

		// Claim remains held while lease is active.
		_, err = store.ClaimSessionQuiescence(t.Context())
		require.ErrorIs(t, err, database.ErrNotFound)

		// Takeover after lease expiry retries SuspendActor and finishes cleanly.
		work.ReconcileAttempts = 1
		workflow.quiesceIdleSession(t.Context(), work)

		deleted, err := workflow.Delete(t.Context(), session, false)
		require.NoError(t, err)
		require.Equal(t, apiv1.RuntimeState_RUNTIME_STATE_DELETED, deleted.State)
	})

	t.Run("Given a stuck SUSPENDING actor that fails across three takeovers, when the limit is reached, assert that the claim is retired and Delete succeeds", func(t *testing.T) {
		store, session, actors, workflow := settledRecoverySessionFixture(t)
		key := actorKey("team-a", substrate.ActorName(session.Id))
		actors.actors[key].Status.State = ateapipb.ActorState_ACTOR_STATE_SUSPENDING
		actors.suspendFn = func(context.Context, string, string) (*ateapipb.Actor, error) {
			return nil, status.Error(codes.DeadlineExceeded, "suspend timed out")
		}

		work, err := store.ClaimSessionQuiescence(t.Context())
		require.NoError(t, err)

		// Below the limit: claim stays held.
		work.ReconcileAttempts = maxStrandedSuspendAttempts - 1
		workflow.quiesceIdleSession(t.Context(), work)
		_, err = workflow.Delete(t.Context(), session, false)
		require.Error(t, err, "claim must remain held below the takeover limit")

		// At the limit: claim is retired without snapshot, unblocking Delete.
		work.ReconcileAttempts = maxStrandedSuspendAttempts
		workflow.quiesceIdleSession(t.Context(), work)

		deleted, err := workflow.Delete(t.Context(), session, false)
		require.NoError(t, err)
		require.Equal(t, apiv1.RuntimeState_RUNTIME_STATE_DELETED, deleted.State)
	})

	t.Run("Given an actor that crashes during suspension, when the takeover limit is reached, assert that the claim is kept for crash recovery", func(t *testing.T) {
		store, session, actors, workflow := settledRecoverySessionFixture(t)
		key := actorKey("team-a", substrate.ActorName(session.Id))
		actors.suspendFn = func(context.Context, string, string) (*ateapipb.Actor, error) {
			actors.actors[key].Status.State = ateapipb.ActorState_ACTOR_STATE_CRASHED
			return nil, status.Error(codes.FailedPrecondition, "actor crashed")
		}

		work, err := store.ClaimSessionQuiescence(t.Context())
		require.NoError(t, err)
		work.ReconcileAttempts = maxStrandedSuspendAttempts
		workflow.quiesceIdleSession(t.Context(), work)

		// Claim must stay held so crash recovery owns the crashed runtime.
		_, err = workflow.Delete(t.Context(), session, false)
		require.Error(t, err)
	})

	t.Run("Given an actor that finished suspending with a completed VOLUMES snapshot while the call failed, when the takeover limit is reached, assert that the snapshot is recorded", func(t *testing.T) {
		store, session, actors, workflow := settledRecoverySessionFixture(t)
		key := actorKey("team-a", substrate.ActorName(session.Id))
		actors.suspendFn = func(context.Context, string, string) (*ateapipb.Actor, error) {
			actors.actors[key].Status.State = ateapipb.ActorState_ACTOR_STATE_SUSPENDED
			actors.actors[key].Status.Snapshots = []*ateapipb.Snapshot{{
				Generation:       2,
				Fidelity:         ateapipb.SnapshotFidelity_SNAPSHOT_FIDELITY_VOLUMES,
				ActorTemplateUid: "template-uid",
				DurableSnapshot: &ateapipb.SnapshotStorage{
					State:  ateapipb.SnapshotStorageState_SNAPSHOT_STORAGE_STATE_COMPLETED,
					Object: &ateapipb.ObjectSnapshot{SnapshotUri: "s3://snapshots/recovered-1"},
				},
			}}
			return nil, status.Error(codes.Unavailable, "response lost after commit")
		}

		work, err := store.ClaimSessionQuiescence(t.Context())
		require.NoError(t, err)
		work.ReconcileAttempts = maxStrandedSuspendAttempts
		workflow.quiesceIdleSession(t.Context(), work)

		checkpoint := &apiv1.Checkpoint{Id: uuid.NewString(), SessionId: session.Id, HeadTaskId: work.TaskID}
		_, snapshot, err := store.ReserveSessionCheckpoint(t.Context(), checkpoint, "alice", "checkpoint")
		require.NoError(t, err)
		require.Equal(t, "s3://snapshots/recovered-1", snapshot.URI)
	})

	t.Run("Given controller shutdown during a takeover at the limit, assert that the claim is not abandoned", func(t *testing.T) {
		store, session, actors, workflow := settledRecoverySessionFixture(t)
		shutdownCtx, cancel := context.WithCancel(t.Context())
		actors.suspendFn = func(context.Context, string, string) (*ateapipb.Actor, error) {
			cancel()
			return nil, context.Canceled
		}

		work, err := store.ClaimSessionQuiescence(t.Context())
		require.NoError(t, err)
		work.ReconcileAttempts = maxStrandedSuspendAttempts
		workflow.quiesceIdleSession(shutdownCtx, work)

		// Claim must stay held so another replica finishes the suspension.
		_, err = workflow.Delete(t.Context(), session, false)
		require.Error(t, err)
	})
}
