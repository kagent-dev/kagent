package database

import (
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	apia2a "github.com/kagent-dev/kagent/go/api/a2a"
	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
)

func TestCrashedRecoverySettlesTasksAtomically(t *testing.T) {
	for _, test := range []struct {
		name                string
		state, want         a2a.TaskState
		published, captured bool
	}{
		{name: "submitted", state: a2a.TaskStateSubmitted, want: a2a.TaskStateFailed},
		{name: "working", state: a2a.TaskStateWorking, want: a2a.TaskStateFailed},
		{name: "completed before publication", state: a2a.TaskStateCompleted, want: a2a.TaskStateCompleted},
		{name: "unpublished input wait", state: a2a.TaskStateInputRequired, want: a2a.TaskStateFailed},
		{name: "unpublished auth wait", state: a2a.TaskStateAuthRequired, want: a2a.TaskStateFailed},
		{name: "published input wait", state: a2a.TaskStateInputRequired, want: a2a.TaskStateFailed, published: true},
		{name: "published auth wait", state: a2a.TaskStateAuthRequired, want: a2a.TaskStateFailed, published: true},
		{name: "captured input wait", state: a2a.TaskStateInputRequired, want: a2a.TaskStateInputRequired, published: true, captured: true},
		{name: "captured auth wait", state: a2a.TaskStateAuthRequired, want: a2a.TaskStateAuthRequired, published: true, captured: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			client := NewClient(setupTestDB(t), "public")
			sessionFixture(t, client, t.Context(), "team-a", "revision", "assistant", "kagent")
			session, _, err := client.CreateSession(t.Context(), newSessionRequest(uuid.NewString(), "assistant", "kagent", ""), uuid.NewString())
			require.NoError(t, err)
			session, err = markSessionReady(t.Context(), client, session.Id, "runtime.example")
			require.NoError(t, err)
			task := newSessionTask(uuid.NewString(), "original input")
			task.ContextID, task.Status.State = session.ContextId, test.state
			version, err := client.CreateRuntimeTask(t.Context(), session.Id, taskMutationHash("create"), task, "")
			require.NoError(t, err)
			if test.published {
				require.NoError(t, client.SettleSessionTask(t.Context(), session.Id, string(task.ID), version))
			}
			snapshot := SessionTaskSnapshot{}
			if test.captured {
				work, err := client.ClaimSessionQuiescence(t.Context())
				require.NoError(t, err)
				snapshot = SessionTaskSnapshot{Atespace: "team-a", URI: "s3://snapshots/captured", Fidelity: "SNAPSHOT_FIDELITY_VOLUMES"}
				require.NoError(t, client.FinishSessionQuiescence(t.Context(), work, &snapshot))
			}
			before, _, err := client.GetVersionedSessionTask(t.Context(), session.Id, string(task.ID))
			require.NoError(t, err)
			operation, err := client.BeginCrashedSessionRecovery(t.Context(), observedGeneration(t, client, session.Id, "actor-"+session.Id), snapshot)
			require.NoError(t, err)
			require.Equal(t, apiv1.RuntimeState_RUNTIME_STATE_FAILED, operation.Instance.State)
			require.Equal(t, apiv1.RuntimeOperation_RUNTIME_OPERATION_REVERT, operation.Instance.Operation)
			require.Equal(t, SessionRuntimeCrashed, operation.Instance.Failure.Reason)
			stored, err := client.GetSettledSessionTask(t.Context(), session.Id, string(task.ID), nil)
			require.NoError(t, err)
			require.Equal(t, test.want, stored.Status.State)
			require.Equal(t, before.History, stored.History)
			require.Equal(t, before.Artifacts, stored.Artifacts)
			if test.want == test.state {
				require.Equal(t, before.Status, stored.Status)
			}
			_, settledVersion, err := client.GetVersionedSessionTask(t.Context(), session.Id, string(task.ID))
			require.NoError(t, err)
			replayed, err := client.BeginCrashedSessionRecovery(t.Context(), observedGeneration(t, client, session.Id, "actor-"+session.Id), snapshot)
			require.NoError(t, err)
			require.Equal(t, operation.ID, replayed.ID)
			_, replayedVersion, err := client.GetVersionedSessionTask(t.Context(), session.Id, string(task.ID))
			require.NoError(t, err)
			require.Equal(t, settledVersion, replayedVersion)
			_, err = client.UpdateSessionTask(t.Context(), session.Id, version, taskMutationHash("late"), task, task, "")
			if test.state.Terminal() {
				require.ErrorIs(t, err, ErrFailedPrecondition)
			} else {
				require.ErrorIs(t, err, ErrConflict)
			}
			require.ErrorIs(t, client.ReserveSessionDispatch(t.Context(), session.Id, uuid.New(), "next"), ErrConflict)
			_, _, err = client.ReserveSessionCheckpoint(t.Context(), &apiv1.Checkpoint{Id: uuid.NewString(), SessionId: session.Id, HeadTaskId: string(task.ID)}, session.Creator, uuid.NewString())
			require.ErrorIs(t, err, ErrConflict)
		})
	}
}

func TestCrashedRecoveryAdmissionRespectsFences(t *testing.T) {
	for _, test := range []struct {
		name                              string
		checkpoint, superseded, lifecycle bool
	}{
		{name: "checkpoint", checkpoint: true},
		{name: "revert after the crash was observed", superseded: true},
		{name: "lifecycle", lifecycle: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			client := NewClient(setupTestDB(t), "public")
			sessionFixture(t, client, t.Context(), "team-a", "revision", "assistant", "kagent")
			session, task := waitingTaskFixture(t, client)
			uid := "actor-" + session.Id
			// Callers read the generation before they observe the crash.
			generation := sessionGeneration(t, client, session.Id)
			switch {
			case test.checkpoint:
				task.Status.State = a2a.TaskStateCompleted
				require.NoError(t, saveRuntimeTask(t, client, session.Id, task, task, &SessionTaskSnapshot{
					Atespace: "team-a", URI: "s3://snapshots/completed", Fidelity: "SNAPSHOT_FIDELITY_VOLUMES",
				}))
				_, _, err := client.ReserveSessionCheckpoint(t.Context(), &apiv1.Checkpoint{Id: uuid.NewString(), SessionId: session.Id, HeadTaskId: string(task.ID)}, session.Creator, uuid.NewString())
				require.NoError(t, err)
			case test.superseded:
				// Another revert finishes on the same Actor UID, and a new turn
				// starts once ingress wakes the restored Actor.
				completeCrashedRecovery(t, client, session.Id, uid)
				task = newSessionTask(uuid.NewString(), "next input")
				task.ContextID, task.Status.State = session.ContextId, a2a.TaskStateWorking
				_, err := client.CreateRuntimeTask(t.Context(), session.Id, taskMutationHash("next"), task, "")
				require.NoError(t, err)
			case test.lifecycle:
				_, err := client.BeginSessionOperation(t.Context(), session.Id, apiv1.RuntimeOperation_RUNTIME_OPERATION_SUSPEND, false)
				require.NoError(t, err)
			}
			before, err := client.GetSessionByID(t.Context(), session.Id)
			require.NoError(t, err)
			generation.ActorUID = uid
			_, err = client.BeginCrashedSessionRecovery(t.Context(), generation, SessionTaskSnapshot{})
			require.ErrorIs(t, err, ErrConflict)
			after, err := client.GetSessionByID(t.Context(), session.Id)
			require.NoError(t, err)
			require.True(t, proto.Equal(before, after))
			if test.superseded {
				running, _, err := client.GetVersionedSessionTask(t.Context(), session.Id, string(task.ID))
				require.NoError(t, err)
				require.Equal(t, a2a.TaskStateWorking, running.Status.State, "a stale observation must not fail the new turn")
			}
		})
	}
}

// A crash during post-turn suspension leaves the worker's claim issued, because
// the worker cannot tell whether its suspension took effect. The confirmed crash
// settles that: admission retires the claim instead of waiting for it.
// A suspension whose worker was lost keeps its claim. Reservation names that
// cause so a send can recover the Session; a crash recovery retires the claim.
func TestDispatchReportsUnsettledSuspension(t *testing.T) {
	client := NewClient(setupTestDB(t), "public")
	sessionFixture(t, client, t.Context(), "team-a", "revision", "assistant", "kagent")
	session, task := waitingTaskFixture(t, client)
	_, version, err := client.GetVersionedSessionTask(t.Context(), session.Id, string(task.ID))
	require.NoError(t, err)
	dispatch := uuid.New()
	require.NoError(t, client.ReserveSessionDispatch(t.Context(), session.Id, dispatch, ""))
	busy := client.ReserveSessionDispatch(t.Context(), session.Id, uuid.New(), "")
	require.ErrorIs(t, busy, ErrDispatchBusy)
	require.NotErrorIs(t, busy, ErrDispatchSuspending, "an ordinary dispatch in flight is not a suspension")
	revoked, err := client.RevokeSessionDispatch(t.Context(), session.Id, dispatch, "unused")
	require.NoError(t, err)
	require.True(t, revoked)

	for _, state := range []a2a.TaskState{a2a.TaskStateWorking, a2a.TaskStateInputRequired} {
		task.Status.State = state
		version, err = client.UpdateSessionTask(t.Context(), session.Id, version, taskMutationHash(string(state)), task, task, "")
		require.NoError(t, err)
	}
	require.NoError(t, client.SettleSessionTask(t.Context(), session.Id, string(task.ID), version))
	_, err = client.ClaimSessionQuiescence(t.Context())
	require.NoError(t, err)
	suspending := client.ReserveSessionDispatch(t.Context(), session.Id, uuid.New(), "")
	require.ErrorIs(t, suspending, ErrDispatchSuspending)
	require.ErrorIs(t, suspending, ErrDispatchBusy, "callers that only wait keep treating it as busy")

	uid := "actor-" + session.Id
	operation, err := client.BeginCrashedSessionRecovery(t.Context(), observedGeneration(t, client, session.Id, uid), SessionTaskSnapshot{})
	require.NoError(t, err)
	finishCrashedRecovery(t, client, session.Id, operation, uid)
	require.NoError(t, client.ReserveSessionDispatch(t.Context(), session.Id, uuid.New(), ""), "recovery retires the claim")
}

func TestCrashedRecoveryRetiresIssuedIdleSuspension(t *testing.T) {
	client := NewClient(setupTestDB(t), "public")
	sessionFixture(t, client, t.Context(), "team-a", "revision", "assistant", "kagent")
	session, task := waitingTaskFixture(t, client)
	_, version, err := client.GetVersionedSessionTask(t.Context(), session.Id, string(task.ID))
	require.NoError(t, err)
	for _, state := range []a2a.TaskState{a2a.TaskStateWorking, a2a.TaskStateInputRequired} {
		task.Status.State = state
		version, err = client.UpdateSessionTask(t.Context(), session.Id, version, taskMutationHash(string(state)), task, task, "")
		require.NoError(t, err)
	}
	require.NoError(t, client.SettleSessionTask(t.Context(), session.Id, string(task.ID), version))
	work, err := client.ClaimSessionQuiescence(t.Context())
	require.NoError(t, err)
	uid := "actor-" + session.Id

	operation, err := client.BeginCrashedSessionRecovery(t.Context(), observedGeneration(t, client, session.Id, uid), SessionTaskSnapshot{})
	require.NoError(t, err)
	require.Equal(t, apiv1.RuntimeOperation_RUNTIME_OPERATION_REVERT, operation.Instance.Operation)
	pending, err := queryOne(t.Context(), client.db, `SELECT quiescence_pending FROM session_task_event WHERE sequence = $1`, pgx.RowTo[bool], work.Version)
	require.NoError(t, err)
	require.False(t, pending, "admission retires the claim in its own transaction")
	finishCrashedRecovery(t, client, session.Id, operation, uid)

	late := SessionTaskSnapshot{Atespace: "team-a", URI: "s3://snapshots/late", Fidelity: "SNAPSHOT_FIDELITY_VOLUMES"}
	require.NoError(t, client.FinishSessionQuiescence(t.Context(), work, &late))
	row, err := readSession(t.Context(), client.db, session.Id)
	require.NoError(t, err)
	recorded, err := queryOne(t.Context(), client.db, `
		SELECT EXISTS (SELECT 1 FROM session_task WHERE history_id = $1 AND snapshot_uri = $2)
		    OR EXISTS (SELECT 1 FROM session_task_event WHERE history_id = $1 AND snapshot_uri = $2)
	`, pgx.RowTo[bool], row.HistoryID, late.URI)
	require.NoError(t, err)
	require.False(t, recorded, "a late finish of the retired claim records nothing")
	_, err = client.ClaimSessionQuiescence(t.Context())
	require.ErrorIs(t, err, ErrNotFound)
	next := newSessionTask(uuid.NewString(), "next input")
	next.ContextID, next.Status.State = session.ContextId, a2a.TaskStateWorking
	_, err = client.CreateRuntimeTask(t.Context(), session.Id, taskMutationHash("next"), next, "")
	require.NoError(t, err, "the retired claim no longer blocks a new turn")
}

func sessionGeneration(t *testing.T, client *Client, sessionID string) *SessionGeneration {
	t.Helper()
	generation, err := client.GetSessionGeneration(t.Context(), sessionID)
	require.NoError(t, err)
	return generation
}

func observedGeneration(t *testing.T, client *Client, sessionID, actorUID string) *SessionGeneration {
	t.Helper()
	generation := sessionGeneration(t, client, sessionID)
	generation.ActorUID = actorUID
	return generation
}

func completeCrashedRecovery(t *testing.T, client *Client, sessionID, actorUID string) {
	t.Helper()
	operation, err := client.BeginCrashedSessionRecovery(t.Context(), observedGeneration(t, client, sessionID, actorUID), SessionTaskSnapshot{})
	require.NoError(t, err)
	finishCrashedRecovery(t, client, sessionID, operation, actorUID)
}

func finishCrashedRecovery(t *testing.T, client *Client, sessionID string, operation *SessionOperation, actorUID string) {
	t.Helper()
	executor := uuid.New()
	claimed, err := client.ClaimSessionOperation(t.Context(), sessionID, operation.ID, executor)
	require.NoError(t, err)
	require.True(t, claimed)
	recovered, err := client.FinishSessionOperation(t.Context(), sessionID, operation.ID, executor, "", actorUID, "")
	require.NoError(t, err)
	require.Equal(t, apiv1.RuntimeState_RUNTIME_STATE_READY, recovered.State)
}

func TestCrashedRecoveryAdmissionRollsBackOnMalformedTask(t *testing.T) {
	client := NewClient(setupTestDB(t), "public")
	sessionFixture(t, client, t.Context(), "team-a", "revision", "assistant", "kagent")
	session, task := waitingTaskFixture(t, client)
	_, version, err := client.GetVersionedSessionTask(t.Context(), session.Id, string(task.ID))
	require.NoError(t, err)
	for _, state := range []a2a.TaskState{a2a.TaskStateWorking, a2a.TaskStateInputRequired} {
		task.Status.State = state
		version, err = client.UpdateSessionTask(t.Context(), session.Id, version, taskMutationHash(string(state)), task, task, "")
		require.NoError(t, err)
	}
	require.NoError(t, client.SettleSessionTask(t.Context(), session.Id, string(task.ID), version))
	row, err := readSession(t.Context(), client.db, session.Id)
	require.NoError(t, err)
	before, err := readSessionTask(t.Context(), client.db, row.HistoryID, string(task.ID))
	require.NoError(t, err)
	// A corrupt projection makes settlement fail after the lifecycle write.
	_, err = client.db.Exec(t.Context(), `UPDATE session_task SET data = $2 WHERE history_id = $1 AND id = $3`, row.HistoryID, []byte{0xff}, string(task.ID))
	require.NoError(t, err)
	_, err = client.BeginCrashedSessionRecovery(t.Context(), observedGeneration(t, client, session.Id, "actor-"+session.Id), SessionTaskSnapshot{})
	require.Error(t, err)
	current, err := client.GetSessionByID(t.Context(), session.Id)
	require.NoError(t, err)
	require.Equal(t, apiv1.RuntimeState_RUNTIME_STATE_READY, current.State)
	require.Equal(t, apiv1.RuntimeOperation_RUNTIME_OPERATION_NONE, current.Operation)
	require.Nil(t, current.Failure)
	_, err = client.db.Exec(t.Context(), `UPDATE session_task SET data = $2 WHERE history_id = $1 AND id = $3`, row.HistoryID, before.Data, string(task.ID))
	require.NoError(t, err)
	work, err := client.ClaimSessionQuiescence(t.Context())
	require.NoError(t, err)
	require.Equal(t, string(task.ID), work.TaskID)
}

// The crash note carries a timeline position. Without one, chat orders it by
// an older key and shows it above the partial reply it ends.
func TestCrashedRecoveryNotePinsItsTimelinePosition(t *testing.T) {
	client := NewClient(setupTestDB(t), "public")
	sessionFixture(t, client, t.Context(), "team-a", "revision", "assistant", "kagent")
	session, task := waitingTaskFixture(t, client)
	_, version, err := client.GetVersionedSessionTask(t.Context(), session.Id, string(task.ID))
	require.NoError(t, err)
	task.Status = a2a.TaskStatus{State: a2a.TaskStateWorking}
	_, err = client.UpdateSessionTask(t.Context(), session.Id, version, taskMutationHash("working"), task, task, "")
	require.NoError(t, err)
	completeCrashedRecovery(t, client, session.Id, "actor-"+session.Id)

	failed, err := client.GetSettledSessionTask(t.Context(), session.Id, string(task.ID), nil)
	require.NoError(t, err)
	require.Equal(t, a2a.TaskStateFailed, failed.Status.State)
	require.NotNil(t, failed.Status.Timestamp)
	require.Equal(t, failed.Status.Timestamp.UTC().Format(time.RFC3339Nano), failed.Status.Message.Metadata[apia2a.ProducedAtMetadataKey])
	position, ok := apia2a.TimelinePosition(failed.Status.Message)
	require.True(t, ok, "the crash note has a timeline position")
	require.True(t, position.Equal(*failed.Status.Timestamp), "position %s, status timestamp %s", position, failed.Status.Timestamp)
}

func TestSessionGenerationReadsRecordedActor(t *testing.T) {
	client := NewClient(setupTestDB(t), "public")
	sessionFixture(t, client, t.Context(), "team-a", "revision", "assistant", "kagent")
	session, _ := waitingTaskFixture(t, client)

	generation, err := client.GetSessionGeneration(t.Context(), session.Id)
	require.NoError(t, err)
	require.Equal(t, session.Id, generation.SessionID)
	require.Equal(t, "actor-"+session.Id, generation.ActorUID)
	require.Equal(t, "team-a", generation.TemplateAtespace)
	require.Equal(t, "revision-actor-template", generation.TemplateName)
	require.NotEqual(t, uuid.Nil, generation.OperationID, "creation recorded a lifecycle operation")

	operation, err := client.BeginCrashedSessionRecovery(t.Context(), generation, SessionTaskSnapshot{})
	require.NoError(t, err)
	admitted, err := client.GetSessionGeneration(t.Context(), session.Id)
	require.NoError(t, err)
	require.Equal(t, operation.ID, admitted.OperationID)
	require.Equal(t, generation.ActorUID, admitted.ActorUID)

	_, err = client.GetSessionGeneration(t.Context(), uuid.NewString())
	require.ErrorIs(t, err, ErrNotFound)
}

func TestDeleteSupersedesClaimedRecovery(t *testing.T) {
	client := NewClient(setupTestDB(t), "public")
	sessionFixture(t, client, t.Context(), "team-a", "revision", "assistant", "kagent")
	session, _ := waitingTaskFixture(t, client)
	uid := "actor-" + session.Id
	operation, err := client.BeginCrashedSessionRecovery(t.Context(), observedGeneration(t, client, session.Id, uid), SessionTaskSnapshot{})
	require.NoError(t, err)
	executor := uuid.New()
	claimed, err := client.ClaimSessionOperation(t.Context(), session.Id, operation.ID, executor)
	require.NoError(t, err)
	require.True(t, claimed)

	deletion, err := client.BeginSessionOperation(t.Context(), session.Id, apiv1.RuntimeOperation_RUNTIME_OPERATION_DELETE, false)
	require.NoError(t, err, "a revert creates nothing, so even an issued one cannot block Delete")
	require.Equal(t, apiv1.RuntimeOperation_RUNTIME_OPERATION_DELETE, deletion.Instance.Operation)
	require.Equal(t, uuid.Nil, deletion.ExecutorID)
	_, err = client.FinishSessionOperation(t.Context(), session.Id, operation.ID, executor, "", uid, "")
	require.ErrorIs(t, err, ErrConflict, "the superseded revert cannot finish")
}

func TestRevertCanOnlyJoinAnAdmittedRecovery(t *testing.T) {
	client := NewClient(setupTestDB(t), "public")
	sessionFixture(t, client, t.Context(), "team-a", "revision", "assistant", "kagent")
	session, _ := waitingTaskFixture(t, client)
	_, err := client.BeginSessionOperation(t.Context(), session.Id, apiv1.RuntimeOperation_RUNTIME_OPERATION_REVERT, false)
	require.ErrorIs(t, err, ErrConflict, "only a confirmed crash admits a revert")
	admitted, err := client.BeginCrashedSessionRecovery(t.Context(), observedGeneration(t, client, session.Id, "actor-"+session.Id), SessionTaskSnapshot{})
	require.NoError(t, err)
	joined, err := client.BeginSessionOperation(t.Context(), session.Id, apiv1.RuntimeOperation_RUNTIME_OPERATION_REVERT, false)
	require.NoError(t, err)
	require.Equal(t, admitted.ID, joined.ID)
}

func TestRecordLostSessionRuntime(t *testing.T) {
	for _, test := range []struct {
		name     string
		admitted bool
	}{
		{name: "observed by an idle revert"},
		{name: "observed by an admitted recovery's claimed attempt", admitted: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			client := NewClient(setupTestDB(t), "public")
			sessionFixture(t, client, t.Context(), "team-a", "revision", "assistant", "kagent")
			session, task := waitingTaskFixture(t, client)
			uid := "actor-" + session.Id
			generation := sessionGeneration(t, client, session.Id).OperationID
			var executor uuid.UUID
			if test.admitted {
				operation, err := client.BeginCrashedSessionRecovery(t.Context(), observedGeneration(t, client, session.Id, uid), SessionTaskSnapshot{})
				require.NoError(t, err)
				executor = uuid.New()
				claimed, err := client.ClaimSessionOperation(t.Context(), session.Id, operation.ID, executor)
				require.NoError(t, err)
				require.True(t, claimed)
				_, err = client.RecordLostSessionRuntime(t.Context(), session.Id, generation, "lost")
				require.ErrorIs(t, err, ErrConflict, "an observation older than the admitted recovery is stale")
				generation = operation.ID
			}
			_, err := client.RecordLostSessionRuntime(t.Context(), session.Id, uuid.New(), "lost")
			require.ErrorIs(t, err, ErrConflict, "a stale generation records nothing")

			lost, err := client.RecordLostSessionRuntime(t.Context(), session.Id, generation, "Runtime cannot be recovered")
			require.NoError(t, err)
			require.True(t, RuntimeLost(lost))
			require.Equal(t, "Runtime cannot be recovered", lost.Failure.Message)
			stored, err := client.GetSessionByID(t.Context(), session.Id)
			require.NoError(t, err)
			require.True(t, proto.Equal(lost, stored))
			settled, err := client.GetSettledSessionTask(t.Context(), session.Id, string(task.ID), nil)
			require.NoError(t, err)
			require.Equal(t, a2a.TaskStateFailed, settled.Status.State, "no runtime remains to answer the wait")

			replayed, err := client.RecordLostSessionRuntime(t.Context(), session.Id, uuid.New(), "again")
			require.NoError(t, err)
			require.True(t, proto.Equal(stored, replayed), "recording a loss twice changes nothing")
			if test.admitted {
				_, err = client.FinishSessionOperation(t.Context(), session.Id, generation, executor, "", uid, "")
				require.ErrorIs(t, err, ErrConflict, "the abandoned revert cannot finish")
			}
			require.ErrorIs(t, client.ReserveSessionDispatch(t.Context(), session.Id, uuid.New(), "next"), ErrConflict)
			deletion, err := client.BeginSessionOperation(t.Context(), session.Id, apiv1.RuntimeOperation_RUNTIME_OPERATION_DELETE, false)
			require.NoError(t, err, "a lost runtime can still be deleted")
			require.Equal(t, apiv1.RuntimeOperation_RUNTIME_OPERATION_DELETE, deletion.Instance.Operation)
		})
	}
}

func TestResumeRecoveryYields(t *testing.T) {
	for _, scenario := range []struct {
		name    string
		prepare func(t *testing.T, client *Client, session *apiv1.Session)
		actor   func(session *apiv1.Session) string
		want    bool
	}{
		{name: "an idle session with its recorded actor", want: false},
		{name: "a live send dispatch", want: true, prepare: func(t *testing.T, client *Client, session *apiv1.Session) {
			require.NoError(t, client.ReserveSessionDispatch(t.Context(), session.Id, uuid.New(), ""))
		}},
		{name: "a pending deletion", want: true, prepare: func(t *testing.T, client *Client, session *apiv1.Session) {
			_, err := client.BeginSessionOperation(t.Context(), session.Id, apiv1.RuntimeOperation_RUNTIME_OPERATION_DELETE, false)
			require.NoError(t, err)
		}},
		{name: "a deleted session", want: true, prepare: func(t *testing.T, client *Client, session *apiv1.Session) {
			require.NoError(t, deleteSession(t.Context(), client, session.Id))
		}},
		{name: "a replaced actor", want: true, actor: func(*apiv1.Session) string { return "replacement" }},
	} {
		t.Run("Given "+scenario.name+", when resume recovery checks the session, assert that it yields only when another owner acts", func(t *testing.T) {
			client, session := readySessionFixture(t)
			if scenario.prepare != nil {
				scenario.prepare(t, client, session)
			}
			actor := "actor-" + session.Id
			if scenario.actor != nil {
				actor = scenario.actor(session)
			}

			yields, err := client.ResumeRecoveryYields(t.Context(), session.Id, actor)

			require.NoError(t, err)
			require.Equal(t, scenario.want, yields)
		})
	}
}

// The crash sweep asks Substrate about every Session it lists, so the list must
// hold every Session a crashed runtime can leave stuck and no idle one.
func TestCrashSweepListsSessionsACrashCanLeaveStuck(t *testing.T) {
	scenarios := []struct {
		name    string
		arrange func(t *testing.T, client *Client, session *apiv1.Session)
		listed  bool
	}{
		{name: "Given a session with no turn, when the sweep lists candidates, assert that it is skipped",
			arrange: func(*testing.T, *Client, *apiv1.Session) {}},
		{name: "Given a session with a working turn, when the sweep lists candidates, assert that it is listed", listed: true,
			arrange: func(t *testing.T, client *Client, session *apiv1.Session) {
				sweepTask(t, client, session, a2a.TaskStateWorking, false)
			}},
		{name: "Given a session waiting for input, when the sweep lists candidates, assert that it is skipped",
			arrange: func(t *testing.T, client *Client, session *apiv1.Session) {
				sweepTask(t, client, session, a2a.TaskStateInputRequired, true)
			}},
		{name: "Given a session with a result saved but not published, when the sweep lists candidates, assert that it is listed", listed: true,
			arrange: func(t *testing.T, client *Client, session *apiv1.Session) {
				sweepTask(t, client, session, a2a.TaskStateCompleted, false)
			}},
		{name: "Given a session with a held suspension claim, when the sweep lists candidates, assert that it is listed", listed: true,
			arrange: func(t *testing.T, client *Client, session *apiv1.Session) {
				sweepTask(t, client, session, a2a.TaskStateCompleted, true)
				_, err := client.ClaimSessionQuiescence(t.Context())
				require.NoError(t, err)
			}},
		{name: "Given a session with an unfinished crash recovery, when the sweep lists candidates, assert that it is listed", listed: true,
			arrange: func(t *testing.T, client *Client, session *apiv1.Session) {
				sweepTask(t, client, session, a2a.TaskStateWorking, false)
				_, err := client.BeginCrashedSessionRecovery(t.Context(), observedGeneration(t, client, session.Id, "actor-"+session.Id), SessionTaskSnapshot{})
				require.NoError(t, err)
			}},
		{name: "Given a session being deleted during a turn, when the sweep lists candidates, assert that it is skipped",
			arrange: func(t *testing.T, client *Client, session *apiv1.Session) {
				sweepTask(t, client, session, a2a.TaskStateWorking, false)
				_, err := client.BeginSessionOperation(t.Context(), session.Id, apiv1.RuntimeOperation_RUNTIME_OPERATION_DELETE, true)
				require.NoError(t, err)
			}},
	}
	for _, scenario := range scenarios {
		t.Run(scenario.name, func(t *testing.T) {
			client := NewClient(setupTestDB(t), "public")
			session := sweepSession(t, client)
			scenario.arrange(t, client, session)

			listed, err := client.ListCrashSweepSessions(t.Context(), "", 10)

			require.NoError(t, err)
			if scenario.listed {
				require.Equal(t, []string{session.Id}, listed)
			} else {
				require.Empty(t, listed)
			}
		})
	}

	t.Run("Given more candidates than one page, when the sweep pages by the last ID, assert that each is listed once", func(t *testing.T) {
		client := NewClient(setupTestDB(t), "public")
		var want []string
		for range 3 {
			session := sweepSession(t, client)
			sweepTask(t, client, session, a2a.TaskStateWorking, false)
			want = append(want, session.Id)
		}

		first, err := client.ListCrashSweepSessions(t.Context(), "", 2)
		require.NoError(t, err)
		require.Len(t, first, 2)
		rest, err := client.ListCrashSweepSessions(t.Context(), first[1], 2)

		require.NoError(t, err)
		require.ElementsMatch(t, want, append(first, rest...))
	})
}

func sweepSession(t *testing.T, client *Client) *apiv1.Session {
	t.Helper()
	sessionFixture(t, client, t.Context(), "team-a", "revision", "assistant", "kagent")
	session, _, err := client.CreateSession(t.Context(), newSessionRequest(uuid.NewString(), "assistant", "kagent", ""), uuid.NewString())
	require.NoError(t, err)
	session, err = markSessionReady(t.Context(), client, session.Id, "runtime.example")
	require.NoError(t, err)
	return session
}

func sweepTask(t *testing.T, client *Client, session *apiv1.Session, state a2a.TaskState, published bool) {
	t.Helper()
	task := newSessionTask(uuid.NewString(), "original input")
	task.ContextID, task.Status.State = session.ContextId, state
	version, err := client.CreateRuntimeTask(t.Context(), session.Id, taskMutationHash("create"), task, "")
	require.NoError(t, err)
	if published {
		require.NoError(t, client.SettleSessionTask(t.Context(), session.Id, string(task.ID), version))
	}
}
