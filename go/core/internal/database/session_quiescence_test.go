package database

import (
	"context"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
)

const testVolumesFidelity = "SNAPSHOT_FIDELITY_VOLUMES"

func TestReportSessionIdle(t *testing.T) {
	t.Run("Given a ready session that never received a turn, when the runtime reports idle, assert that one task-free suspension is claimed and the session stays usable", func(t *testing.T) {
		client, session := readySessionFixture(t)

		require.NoError(t, client.ReportSessionIdle(t.Context(), session.Id))

		work, err := client.ClaimSessionQuiescence(t.Context(), 2*time.Minute)
		require.NoError(t, err)
		require.Equal(t, session.Id, work.Session.Id)
		require.Empty(t, work.TaskID, "no task boundary exists to receive the snapshot")
		require.ErrorIs(t, client.ReserveSessionDispatch(t.Context(), session.Id, uuid.New(), ""), ErrDispatchSuspending)
		require.NoError(t, client.FinishSessionQuiescence(t.Context(), work, nil), "an already suspended actor may have no snapshot")
		_, err = client.ClaimSessionQuiescence(t.Context(), 2*time.Minute)
		require.ErrorIs(t, err, ErrNotFound)
		require.Equal(t, quiescenceColumns{}, readQuiescenceColumns(t, client, session.Id))
		require.NoError(t, client.ReserveSessionDispatch(t.Context(), session.Id, uuid.New(), ""))
	})

	t.Run("Given a live dispatch, when the runtime reports idle, assert that it must retry until the dispatch is revoked", func(t *testing.T) {
		client, session := readySessionFixture(t)
		dispatchID := uuid.New()
		require.NoError(t, client.ReserveSessionDispatch(t.Context(), session.Id, dispatchID, ""))

		require.ErrorIs(t, client.ReportSessionIdle(t.Context(), session.Id), ErrFailedPrecondition)

		revoked, err := client.RevokeSessionDispatch(t.Context(), session.Id, dispatchID, "unused")
		require.NoError(t, err)
		require.True(t, revoked)
		require.NoError(t, client.ReportSessionIdle(t.Context(), session.Id))
	})

	t.Run("Given an active turn, when the runtime reports idle, assert that it must retry", func(t *testing.T) {
		client, session := readySessionFixture(t)
		task := newSessionTask(uuid.NewString(), "active")
		task.ContextID = session.ContextId
		_, err := client.CreateRuntimeTask(t.Context(), session.Id, taskMutationHash("active"), task, "")
		require.NoError(t, err)

		require.ErrorIs(t, client.ReportSessionIdle(t.Context(), session.Id), ErrFailedPrecondition)
	})

	t.Run("Given a turn whose saved result was never settled, when the runtime reports idle, assert that the result is published, suspension is claimable, and sends reopen", func(t *testing.T) {
		client, session := readySessionFixture(t)
		task := newSessionTask(uuid.NewString(), "unsettled")
		task.ContextID = session.ContextId
		version, err := client.CreateRuntimeTask(t.Context(), session.Id, taskMutationHash("unsettled"), task, "")
		require.NoError(t, err)
		task.Status = a2a.TaskStatus{State: a2a.TaskStateCompleted}
		_, err = client.UpdateSessionTask(t.Context(), session.Id, version, taskMutationHash("complete"), task, task, "")
		require.NoError(t, err)
		// SettleTask failed, so the saved result blocks sends and suspension.
		require.ErrorIs(t, client.ReserveSessionDispatch(t.Context(), session.Id, uuid.New(), ""), ErrConflict)

		require.NoError(t, client.ReportSessionIdle(t.Context(), session.Id))

		public, err := client.GetSessionTask(t.Context(), session.Id, string(task.ID), nil)
		require.NoError(t, err)
		require.Equal(t, a2a.TaskStateCompleted, public.Status.State, "the idle report publishes the saved result")
		work, err := client.ClaimSessionQuiescence(t.Context(), 2*time.Minute)
		require.NoError(t, err)
		require.Equal(t, session.Id, work.Session.Id)
		require.Equal(t, string(task.ID), work.TaskID)
		require.NoError(t, client.FinishSessionQuiescence(t.Context(), work, &SessionTaskSnapshot{Atespace: "team-a", URI: "s3://snapshots/idle", Fidelity: testVolumesFidelity}))
		require.NoError(t, client.ReserveSessionDispatch(t.Context(), session.Id, uuid.New(), ""))
	})

	t.Run("Given a turn that saved progress but no result, when the runtime reports idle, assert that it must retry and nothing is published", func(t *testing.T) {
		client, session := readySessionFixture(t)
		task := newSessionTask(uuid.NewString(), "progress")
		task.ContextID = session.ContextId
		version, err := client.CreateRuntimeTask(t.Context(), session.Id, taskMutationHash("progress"), task, "")
		require.NoError(t, err)
		task.Status = a2a.TaskStatus{State: a2a.TaskStateWorking}
		_, err = client.UpdateSessionTask(t.Context(), session.Id, version, taskMutationHash("working"), task, task, "")
		require.NoError(t, err)

		require.ErrorIs(t, client.ReportSessionIdle(t.Context(), session.Id), ErrFailedPrecondition)

		public, err := client.GetSessionTask(t.Context(), session.Id, string(task.ID), nil)
		require.NoError(t, err)
		require.Equal(t, a2a.TaskStateWorking, public.Status.State)
		require.Equal(t, quiescenceColumns{}, readQuiescenceColumns(t, client, session.Id))
	})

	t.Run("Given a pending request, when the runtime reports idle again, assert that it succeeds without moving the request time", func(t *testing.T) {
		client, session := readySessionFixture(t)
		require.NoError(t, client.ReportSessionIdle(t.Context(), session.Id))
		first := readQuiescenceColumns(t, client, session.Id)

		require.NoError(t, client.ReportSessionIdle(t.Context(), session.Id))

		require.Equal(t, first, readQuiescenceColumns(t, client, session.Id))
	})

	t.Run("Given a claimed suspension, when the runtime reports idle, assert that it succeeds idempotently", func(t *testing.T) {
		client, session := readySessionFixture(t)
		require.NoError(t, client.ReportSessionIdle(t.Context(), session.Id))
		_, err := client.ClaimSessionQuiescence(t.Context(), 2*time.Minute)
		require.NoError(t, err)

		require.NoError(t, client.ReportSessionIdle(t.Context(), session.Id))
	})

	t.Run("Given a lifecycle operation, when the runtime reports idle, assert that it yields", func(t *testing.T) {
		client, session := readySessionFixture(t)
		_, err := client.BeginSessionOperation(t.Context(), session.Id, apiv1.RuntimeOperation_RUNTIME_OPERATION_DELETE, false)
		require.NoError(t, err)

		require.ErrorIs(t, client.ReportSessionIdle(t.Context(), session.Id), ErrConflict)
	})

	t.Run("Given an unknown session, when a runtime reports idle, assert that it is not found", func(t *testing.T) {
		client, _ := readySessionFixture(t)

		require.ErrorIs(t, client.ReportSessionIdle(t.Context(), uuid.NewString()), ErrNotFound)
	})
}

func TestIdleSuspensionAndSendOrderings(t *testing.T) {
	t.Run("Given an unclaimed idle request, when a send is accepted, assert that the turn supersedes the request", func(t *testing.T) {
		client, session := readySessionFixture(t)
		require.NoError(t, client.ReportSessionIdle(t.Context(), session.Id))
		dispatchID := uuid.New()
		require.NoError(t, client.ReserveSessionDispatch(t.Context(), session.Id, dispatchID, ""), "an unclaimed request never blocks sends")
		_, err := client.ClaimSessionQuiescence(t.Context(), 2*time.Minute)
		require.ErrorIs(t, err, ErrNotFound, "a live dispatch defers suspension")

		task := newSessionTask(uuid.NewString(), "accepted")
		task.ContextID = session.ContextId
		_, err = client.CreateRuntimeTask(t.Context(), session.Id, taskMutationHash("accepted"), task, dispatchID.String())

		require.NoError(t, err)
		require.Nil(t, readQuiescenceColumns(t, client, session.Id).RequestedAt)
	})

	t.Run("Given an unclaimed idle request, when a send is revoked unused, assert that suspension proceeds", func(t *testing.T) {
		client, session := readySessionFixture(t)
		require.NoError(t, client.ReportSessionIdle(t.Context(), session.Id))
		dispatchID := uuid.New()
		require.NoError(t, client.ReserveSessionDispatch(t.Context(), session.Id, dispatchID, ""))

		_, err := client.RevokeSessionDispatch(t.Context(), session.Id, dispatchID, "unused")

		require.NoError(t, err)
		work, err := client.ClaimSessionQuiescence(t.Context(), 2*time.Minute)
		require.NoError(t, err)
		require.Equal(t, session.Id, work.Session.Id)
	})

	t.Run("Given a claimed suspension, when a send arrives, assert that admission waits for the suspension to finish", func(t *testing.T) {
		client, session := readySessionFixture(t)
		require.NoError(t, client.ReportSessionIdle(t.Context(), session.Id))
		work, err := client.ClaimSessionQuiescence(t.Context(), 2*time.Minute)
		require.NoError(t, err)

		require.ErrorIs(t, client.ReserveSessionDispatch(t.Context(), session.Id, uuid.New(), ""), ErrDispatchSuspending)

		require.NoError(t, client.FinishSessionQuiescence(t.Context(), work, nil))
		require.NoError(t, client.ReserveSessionDispatch(t.Context(), session.Id, uuid.New(), ""))
	})
}

func TestIdleSuspensionRefreshesLatestBoundarySnapshot(t *testing.T) {
	client := NewClient(setupTestDB(t), "public")
	sessionFixture(t, client, t.Context(), "team-a", "revision", "assistant", "kagent")
	session, task := completedTaskFixture(t, client)
	// The post-turn suspension recorded the first snapshot; a later wakeup woke the actor.
	require.NoError(t, client.ReportSessionIdle(t.Context(), session.Id))
	work, err := client.ClaimSessionQuiescence(t.Context(), 2*time.Minute)
	require.NoError(t, err)
	require.Equal(t, string(task.ID), work.TaskID)

	snapshot := &SessionTaskSnapshot{Atespace: "team-a", URI: "s3://snapshots/idle", Fidelity: testVolumesFidelity}
	require.NoError(t, client.FinishSessionQuiescence(t.Context(), work, snapshot))

	stored, err := readSessionTask(t.Context(), client.db, mustHistoryID(t, client, session.Id), string(task.ID))
	require.NoError(t, err)
	require.Equal(t, snapshot.URI, *stored.SnapshotURI)
	require.Equal(t, work.Version, *stored.HistorySequence)
	eventURI, err := queryOne(t.Context(), client.db, `SELECT snapshot_uri FROM session_task_event WHERE sequence = $1`, pgx.RowTo[string], work.Version)
	require.NoError(t, err)
	require.Equal(t, snapshot.URI, eventURI)
	checkpoint, reserved, err := client.ReserveSessionCheckpoint(t.Context(), &apiv1.Checkpoint{Id: uuid.NewString(), SessionId: session.Id, HeadTaskId: string(task.ID)}, "alice", uuid.NewString())
	require.NoError(t, err)
	require.NotNil(t, checkpoint)
	require.Equal(t, snapshot.URI, reserved.URI, "checkpoints capture the idle snapshot")

	t.Run("Given a freshly forked session, when the runtime reports idle and suspends, assert that the fork head task snapshot updates for checkpointing", func(t *testing.T) {
		published, err := client.FinalizeSessionCheckpoint(t.Context(), checkpoint.Id, "tag-uid", "s3://snapshots/tag", "")
		require.NoError(t, err)
		fork, created, err := client.ForkSession(t.Context(), published.Id, "alice", uuid.NewString(), uuid.NewString())
		require.NoError(t, err)
		require.True(t, created)
		fork, err = markSessionReady(t.Context(), client, fork.Id, "fork.example")
		require.NoError(t, err)

		require.NoError(t, client.ReportSessionIdle(t.Context(), fork.Id))
		forkWork, err := client.ClaimSessionQuiescence(t.Context(), 2*time.Minute)
		require.NoError(t, err)
		require.Equal(t, fork.Id, forkWork.Session.Id)
		require.NotEmpty(t, forkWork.TaskID, "forked boundary must be selected to refresh its snapshot")

		forkSnapshot := &SessionTaskSnapshot{Atespace: "team-a", URI: "s3://snapshots/fork-idle", Fidelity: testVolumesFidelity}
		require.NoError(t, client.FinishSessionQuiescence(t.Context(), forkWork, forkSnapshot))

		_, forkReserved, err := client.ReserveSessionCheckpoint(t.Context(), &apiv1.Checkpoint{Id: uuid.NewString(), SessionId: fork.Id, HeadTaskId: forkWork.TaskID}, "alice", uuid.NewString())
		require.NoError(t, err)
		require.Equal(t, forkSnapshot.URI, forkReserved.URI)
	})
}

func TestClaimSessionQuiescenceOrderingAndNonStarvation(t *testing.T) {
	t.Run("Given a lower-UUID session blocked by an unpublished event or an older controller claim, when a worker claims, assert that a higher-UUID eligible session is claimed", func(t *testing.T) {
		for _, blocker := range []string{"unpublished event", "foreign claim"} {
			t.Run("Given a lower-UUID session with a "+blocker+", when a worker claims, assert that the higher-UUID session is not starved", func(t *testing.T) {
				client := NewClient(setupTestDB(t), "public")
				sessionFixture(t, client, t.Context(), "team-a", "revision", "assistant", "kagent")
				low, _, err := client.CreateSession(t.Context(), newSessionRequest("00000000-0000-4000-8000-000000000001", "assistant", "kagent", ""), uuid.NewString())
				require.NoError(t, err)
				low, err = markSessionReady(t.Context(), client, low.Id, "low.example")
				require.NoError(t, err)
				high, _, err := client.CreateSession(t.Context(), newSessionRequest("ffffffff-ffff-4fff-8fff-ffffffffffff", "assistant", "kagent", ""), uuid.NewString())
				require.NoError(t, err)
				high, err = markSessionReady(t.Context(), client, high.Id, "high.example")
				require.NoError(t, err)

				task := newSessionTask(uuid.NewString(), "turn")
				task.ContextID = low.ContextId
				version, err := client.CreateRuntimeTask(t.Context(), low.Id, taskMutationHash("turn"), task, "")
				require.NoError(t, err)
				task.Status = a2a.TaskStatus{State: a2a.TaskStateCompleted}
				version, err = client.UpdateSessionTask(t.Context(), low.Id, version, taskMutationHash("complete"), task, task, "")
				require.NoError(t, err)
				if blocker == "foreign claim" {
					require.NoError(t, client.SettleSessionTask(t.Context(), low.Id, string(task.ID), version))
					_, err = client.db.Exec(t.Context(), `UPDATE session_task_event SET quiescence_executor_id = $2 WHERE sequence = $1`, version, uuid.New())
					require.NoError(t, err)
				} else {
					_, err = client.db.Exec(t.Context(), `UPDATE session SET quiescence_requested_at = clock_timestamp() - INTERVAL '1 minute' WHERE id = $1`, low.Id)
					require.NoError(t, err)
				}
				require.NoError(t, client.ReportSessionIdle(t.Context(), high.Id))

				work, err := client.ClaimSessionQuiescence(t.Context(), 2*time.Minute)

				require.NoError(t, err)
				require.Equal(t, high.Id, work.Session.Id)
			})
		}
	})

	t.Run("Given two eligible sessions requested at different times, when a worker claims, assert that the older request is claimed first", func(t *testing.T) {
		client := NewClient(setupTestDB(t), "public")
		sessionFixture(t, client, t.Context(), "team-a", "revision", "assistant", "kagent")
		newerLowUUID, _, err := client.CreateSession(t.Context(), newSessionRequest("00000000-0000-4000-8000-000000000001", "assistant", "kagent", ""), uuid.NewString())
		require.NoError(t, err)
		newerLowUUID, err = markSessionReady(t.Context(), client, newerLowUUID.Id, "newer.example")
		require.NoError(t, err)
		olderHighUUID, _, err := client.CreateSession(t.Context(), newSessionRequest("ffffffff-ffff-4fff-8fff-ffffffffffff", "assistant", "kagent", ""), uuid.NewString())
		require.NoError(t, err)
		olderHighUUID, err = markSessionReady(t.Context(), client, olderHighUUID.Id, "older.example")
		require.NoError(t, err)

		require.NoError(t, client.ReportSessionIdle(t.Context(), newerLowUUID.Id))
		require.NoError(t, client.ReportSessionIdle(t.Context(), olderHighUUID.Id))
		_, err = client.db.Exec(t.Context(), `UPDATE session SET quiescence_requested_at = clock_timestamp() - INTERVAL '1 minute' WHERE id = $1`, olderHighUUID.Id)
		require.NoError(t, err)

		work, err := client.ClaimSessionQuiescence(t.Context(), 2*time.Minute)

		require.NoError(t, err)
		require.Equal(t, olderHighUUID.Id, work.Session.Id)
	})
}

func TestIdleSuspensionLeaseTakeover(t *testing.T) {
	client, session := readySessionFixture(t)
	require.NoError(t, client.ReportSessionIdle(t.Context(), session.Id))
	first, err := client.ClaimSessionQuiescence(t.Context(), 2*time.Minute)
	require.NoError(t, err)
	pending, err := client.HasPendingSessionQuiescence(t.Context())
	require.NoError(t, err)
	require.False(t, pending, "workers do not poll an unexpired claim")

	t.Run("Given a controller that stopped after claiming, when its lease expires, assert that another worker takes the claim over", func(t *testing.T) {
		expireQuiescenceLease(t, client, session.Id)
		pending, err := client.HasPendingSessionQuiescence(t.Context())
		require.NoError(t, err)
		require.True(t, pending)

		second, err := client.ClaimSessionQuiescence(t.Context(), 2*time.Minute)

		require.NoError(t, err)
		require.NotEqual(t, first.ExecutorID, second.ExecutorID)
		require.ErrorIs(t, client.ReserveSessionDispatch(t.Context(), session.Id, uuid.New(), ""), ErrDispatchSuspending, "admission stays closed during takeover")
		require.NoError(t, client.FinishSessionQuiescence(t.Context(), first, nil), "the replaced worker's late finish is a no-op")
		require.ErrorIs(t, client.ReserveSessionDispatch(t.Context(), session.Id, uuid.New(), ""), ErrDispatchSuspending)
		require.NoError(t, client.FinishSessionQuiescence(t.Context(), second, nil))
		require.NoError(t, client.ReserveSessionDispatch(t.Context(), session.Id, uuid.New(), ""))
	})
}

func TestIdleSuspensionHonorsLegacyBoundaryMarkers(t *testing.T) {
	t.Run("Given a boundary settled by an older controller, when a worker claims it, assert that the claim is mirrored and finishing clears both markers", func(t *testing.T) {
		client := NewClient(setupTestDB(t), "public")
		sessionFixture(t, client, t.Context(), "team-a", "revision", "assistant", "kagent")
		session, version := settledCompletionFixture(t, client)
		_, err := client.db.Exec(t.Context(), `UPDATE session SET quiescence_requested_at = NULL WHERE id = $1`, session.Id)
		require.NoError(t, err)

		work, err := client.ClaimSessionQuiescence(t.Context(), 2*time.Minute)

		require.NoError(t, err)
		require.Equal(t, version, work.Version)
		mirrored, err := queryOne(t.Context(), client.db, `SELECT quiescence_executor_id::text FROM session_task_event WHERE sequence = $1`, pgx.RowTo[string], version)
		require.NoError(t, err)
		require.Equal(t, work.ExecutorID.String(), mirrored, "older controllers see the claim and keep admission closed")
		require.NotNil(t, readQuiescenceColumns(t, client, session.Id).RequestedAt)
		require.NoError(t, client.FinishSessionQuiescence(t.Context(), work, &SessionTaskSnapshot{Atespace: "team-a", URI: "s3://snapshots/legacy", Fidelity: testVolumesFidelity}))
		stillPending, err := queryOne(t.Context(), client.db, `SELECT quiescence_pending FROM session_task_event WHERE sequence = $1`, pgx.RowTo[bool], version)
		require.NoError(t, err)
		require.False(t, stillPending)
	})

	t.Run("Given a boundary claimed by an older controller, when a worker looks for work, assert that the claim is left alone and sends wait", func(t *testing.T) {
		client := NewClient(setupTestDB(t), "public")
		sessionFixture(t, client, t.Context(), "team-a", "revision", "assistant", "kagent")
		session, version := settledCompletionFixture(t, client)
		_, err := client.db.Exec(t.Context(), `UPDATE session SET quiescence_requested_at = NULL WHERE id = $1`, session.Id)
		require.NoError(t, err)
		_, err = client.db.Exec(t.Context(), `UPDATE session_task_event SET quiescence_executor_id = $2 WHERE sequence = $1`, version, uuid.New())
		require.NoError(t, err)

		_, err = client.ClaimSessionQuiescence(t.Context(), 2*time.Minute)

		require.ErrorIs(t, err, ErrNotFound)
		require.ErrorIs(t, client.ReserveSessionDispatch(t.Context(), session.Id, uuid.New(), ""), ErrDispatchSuspending)
		require.NoError(t, client.ReportSessionIdle(t.Context(), session.Id), "pending legacy suspension satisfies an idle report")
	})

	t.Run("Given a request left by a turn an older controller accepted, when a worker claims, assert that the stale request is cleared", func(t *testing.T) {
		client, session := readySessionFixture(t)
		task := newSessionTask(uuid.NewString(), "active")
		task.ContextID = session.ContextId
		_, err := client.CreateRuntimeTask(t.Context(), session.Id, taskMutationHash("active"), task, "")
		require.NoError(t, err)
		_, err = client.db.Exec(t.Context(), `UPDATE session SET quiescence_requested_at = clock_timestamp() WHERE id = $1`, session.Id)
		require.NoError(t, err)

		_, err = client.ClaimSessionQuiescence(t.Context(), 2*time.Minute)

		require.ErrorIs(t, err, ErrNotFound)
		require.Nil(t, readQuiescenceColumns(t, client, session.Id).RequestedAt)
	})
}

func TestSessionQuiescenceConstraints(t *testing.T) {
	client, session := readySessionFixture(t)
	for _, scenario := range []struct {
		name, sql string
	}{
		{name: "an executor without a lease", sql: `UPDATE session SET quiescence_requested_at = now(), quiescence_executor_id = gen_random_uuid() WHERE id = $1`},
		{name: "a lease without a request", sql: `UPDATE session SET quiescence_executor_id = gen_random_uuid(), quiescence_executor_expires_at = now() WHERE id = $1`},
	} {
		t.Run("Given a session, when storing "+scenario.name+", assert that PostgreSQL rejects it", func(t *testing.T) {
			_, err := client.db.Exec(t.Context(), scenario.sql, session.Id)
			require.ErrorContains(t, err, "violates check constraint")
		})
	}
}

type quiescenceColumns struct {
	RequestedAt *time.Time
	ExecutorID  *uuid.UUID
	ExpiresAt   *time.Time
}

func readQuiescenceColumns(t *testing.T, client *Client, sessionID string) quiescenceColumns {
	t.Helper()
	columns, err := queryOne(t.Context(), client.db, `
		SELECT quiescence_requested_at AS requested_at, quiescence_executor_id AS executor_id,
		    quiescence_executor_expires_at AS expires_at
		FROM session WHERE id = $1
	`, pgx.RowToStructByName[quiescenceColumns], sessionID)
	require.NoError(t, err)
	return columns
}

func expireQuiescenceLease(t *testing.T, client *Client, sessionID string) {
	t.Helper()
	_, err := client.db.Exec(t.Context(), `
		UPDATE session SET quiescence_executor_expires_at = clock_timestamp() - INTERVAL '1 second' WHERE id = $1
	`, sessionID)
	require.NoError(t, err)
}

func mustHistoryID(t *testing.T, client *Client, sessionID string) uuid.UUID {
	t.Helper()
	row, err := readSession(t.Context(), client.db, sessionID)
	require.NoError(t, err)
	return row.HistoryID
}

func readySessionFixture(t *testing.T) (*Client, *apiv1.Session) {
	t.Helper()
	client := NewClient(setupTestDB(t), "public")
	sessionFixture(t, client, t.Context(), "team-a", "revision", "assistant", "kagent")
	session, _, err := client.CreateSession(t.Context(), newSessionRequest(uuid.NewString(), "assistant", "kagent", ""), uuid.NewString())
	require.NoError(t, err)
	session, err = markSessionReady(t.Context(), client, session.Id, "agent.example")
	require.NoError(t, err)
	return client, session
}

// completedTaskFixture completes a turn and finishes its post-turn suspension.
func completedTaskFixture(t *testing.T, client *Client) (*apiv1.Session, *a2a.Task) {
	t.Helper()
	session, task := waitingTaskFixture(t, client)
	task.Status = a2a.TaskStatus{State: a2a.TaskStateCompleted}
	require.NoError(t, saveRuntimeTask(t, client, session.Id, task, task, &SessionTaskSnapshot{Atespace: "team-a", URI: "s3://snapshots/turn", Fidelity: testVolumesFidelity}))
	return session, task
}

// settledCompletionFixture completes a turn and leaves its suspension pending.
func settledCompletionFixture(t *testing.T, client *Client) (*apiv1.Session, int64) {
	t.Helper()
	session, task := waitingTaskFixture(t, client)
	_, version, err := client.GetVersionedSessionTask(t.Context(), session.Id, string(task.ID))
	require.NoError(t, err)
	task.Status = a2a.TaskStatus{State: a2a.TaskStateCompleted}
	version, err = client.UpdateSessionTask(t.Context(), session.Id, version, taskMutationHash("complete"), task, task, "")
	require.NoError(t, err)
	require.NoError(t, client.SettleSessionTask(t.Context(), session.Id, string(task.ID), version))
	return session, version
}

func TestClaimSessionQuiescenceRollingUpgrade(t *testing.T) {
	t.Run("Given an active turn and an unclaimed older boundary marker, when a worker claims, assert that it returns promptly and clears the marker", func(t *testing.T) {
		client := NewClient(setupTestDB(t), "public")
		sessionFixture(t, client, t.Context(), "team-a", "revision", "assistant", "kagent")
		session, version := settledCompletionFixture(t, client)
		active := newSessionTask(uuid.NewString(), "active")
		active.ContextID = session.ContextId
		_, err := client.CreateRuntimeTask(t.Context(), session.Id, taskMutationHash("active"), active, "")
		require.NoError(t, err)
		// A runtime-created task can settle while the active turn still runs.
		_, err = client.db.Exec(t.Context(), `UPDATE session_task_event SET quiescence_pending = TRUE WHERE sequence = $1`, version)
		require.NoError(t, err)
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()

		_, err = client.ClaimSessionQuiescence(ctx, 2*time.Minute)

		require.ErrorIs(t, err, ErrNotFound, "the claim must not spin until the turn ends")
		pending, err := queryOne(t.Context(), client.db, `SELECT quiescence_pending FROM session_task_event WHERE sequence = $1`, pgx.RowTo[bool], version)
		require.NoError(t, err)
		require.False(t, pending, "the active turn supersedes the unclaimed marker")
	})

	t.Run("Given an expired claim and a turn an older replica admitted, when a worker claims, assert that it clears the claim promptly and the turn can save", func(t *testing.T) {
		client, session := readySessionFixture(t)
		require.NoError(t, client.ReportSessionIdle(t.Context(), session.Id))
		work, err := client.ClaimSessionQuiescence(t.Context(), 2*time.Minute)
		require.NoError(t, err)
		// An older replica cannot see a session-only claim and admits a turn.
		// New controllers refuse that save, so stage it with the claim hidden.
		_, err = client.db.Exec(t.Context(), `UPDATE session SET quiescence_executor_id = NULL, quiescence_executor_expires_at = NULL WHERE id = $1`, session.Id)
		require.NoError(t, err)
		task := newSessionTask(uuid.NewString(), "admitted by an older replica")
		task.ContextID = session.ContextId
		version, err := client.CreateRuntimeTask(t.Context(), session.Id, taskMutationHash("older replica"), task, "")
		require.NoError(t, err)
		_, err = client.db.Exec(t.Context(), `
			UPDATE session SET quiescence_requested_at = clock_timestamp(), quiescence_executor_id = $2,
			    quiescence_executor_expires_at = clock_timestamp() - INTERVAL '1 second'
			WHERE id = $1
		`, session.Id, work.ExecutorID)
		require.NoError(t, err)
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()

		_, err = client.ClaimSessionQuiescence(ctx, 2*time.Minute)

		require.ErrorIs(t, err, ErrNotFound, "the claim must not spin on the active turn")
		require.Equal(t, quiescenceColumns{}, readQuiescenceColumns(t, client, session.Id))
		task.Status = a2a.TaskStatus{State: a2a.TaskStateCompleted}
		_, err = client.UpdateSessionTask(t.Context(), session.Id, version, taskMutationHash("complete"), task, task, "")
		require.NoError(t, err, "the cleared claim must not block the active turn")
	})

	t.Run("Given a leased session with an unclaimed older marker, when a worker claims, assert that another eligible session is claimed", func(t *testing.T) {
		client := NewClient(setupTestDB(t), "public")
		sessionFixture(t, client, t.Context(), "team-a", "revision", "assistant", "kagent")
		leased, version := settledCompletionFixture(t, client)
		_, err := client.ClaimSessionQuiescence(t.Context(), 2*time.Minute)
		require.NoError(t, err)
		// An older controller settled a boundary without seeing the session lease.
		_, err = client.db.Exec(t.Context(), `UPDATE session_task_event SET quiescence_executor_id = NULL WHERE sequence = $1`, version)
		require.NoError(t, err)
		_, err = client.db.Exec(t.Context(), `UPDATE session SET quiescence_requested_at = clock_timestamp() - INTERVAL '1 hour' WHERE id = $1`, leased.Id)
		require.NoError(t, err)
		waiting, _, err := client.CreateSession(t.Context(), newSessionRequest(uuid.NewString(), "assistant", "kagent", ""), uuid.NewString())
		require.NoError(t, err)
		waiting, err = markSessionReady(t.Context(), client, waiting.Id, "waiting.example")
		require.NoError(t, err)
		require.NoError(t, client.ReportSessionIdle(t.Context(), waiting.Id))

		work, err := client.ClaimSessionQuiescence(t.Context(), 2*time.Minute)

		require.NoError(t, err)
		require.Equal(t, waiting.Id, work.Session.Id)
	})

	t.Run("Given a session with a finished turn, when an idle report is claimed, assert that older controllers see the claim on the latest boundary", func(t *testing.T) {
		client := NewClient(setupTestDB(t), "public")
		sessionFixture(t, client, t.Context(), "team-a", "revision", "assistant", "kagent")
		session, _ := completedTaskFixture(t, client)
		require.NoError(t, client.ReportSessionIdle(t.Context(), session.Id))

		work, err := client.ClaimSessionQuiescence(t.Context(), 2*time.Minute)

		require.NoError(t, err)
		require.NotZero(t, work.Version)
		type marker struct {
			QuiescencePending    bool
			QuiescenceExecutorID *uuid.UUID
		}
		// Older controllers close admission on a pending, claimed task event.
		mirrored, err := queryOne(t.Context(), client.db, `
			SELECT quiescence_pending, quiescence_executor_id FROM session_task_event WHERE sequence = $1
		`, pgx.RowToStructByName[marker], work.Version)
		require.NoError(t, err)
		require.True(t, mirrored.QuiescencePending)
		require.Equal(t, work.ExecutorID, *mirrored.QuiescenceExecutorID)
		require.NoError(t, client.FinishSessionQuiescence(t.Context(), work, &SessionTaskSnapshot{Atespace: "team-a", URI: "s3://snapshots/idle", Fidelity: testVolumesFidelity}))
		pending, err := queryOne(t.Context(), client.db, `SELECT quiescence_pending FROM session_task_event WHERE sequence = $1`, pgx.RowTo[bool], work.Version)
		require.NoError(t, err)
		require.False(t, pending)
		require.NoError(t, client.ReserveSessionDispatch(t.Context(), session.Id, uuid.New(), ""))
	})
}

func TestClaimSessionQuiescenceFollowsLease(t *testing.T) {
	t.Run("Given a custom lease, when a worker claims quiescence, assert that the lease expiry follows the configured duration", func(t *testing.T) {
		client, session := readySessionFixture(t)
		require.NoError(t, client.ReportSessionIdle(t.Context(), session.Id))

		lease := 5*time.Minute + 30*time.Second
		before := time.Now()
		work, err := client.ClaimSessionQuiescence(t.Context(), lease)
		require.NoError(t, err)
		require.Equal(t, session.Id, work.Session.Id)

		cols := readQuiescenceColumns(t, client, session.Id)
		require.NotNil(t, cols.ExpiresAt)
		remaining := cols.ExpiresAt.Sub(before)
		require.Greater(t, remaining, lease-10*time.Second)
		require.Less(t, remaining, lease+10*time.Second)
	})

	t.Run("Given a non-positive lease, when claiming quiescence, assert that it is rejected", func(t *testing.T) {
		client, session := readySessionFixture(t)
		require.NoError(t, client.ReportSessionIdle(t.Context(), session.Id))

		_, err := client.ClaimSessionQuiescence(t.Context(), 0)
		require.Error(t, err)
		_, err = client.ClaimSessionQuiescence(t.Context(), -time.Second)
		require.Error(t, err)
	})
}
