package database

import (
	"crypto/sha256"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
	"github.com/kagent-dev/kagent/go/api/scheduledrun"
)

// sessionScheduleFixture creates a ready Session and a schedule that targets it.
func sessionScheduleFixture(t *testing.T) (*Client, *apiv1.Session, *apiv1.ScheduledRun) {
	t.Helper()
	client, session := readySessionFixture(t)
	return client, session, createSessionSchedule(t, client, session, "create")
}

func createSessionSchedule(t *testing.T, client *Client, session *apiv1.Session, requestID string) *apiv1.ScheduledRun {
	t.Helper()
	hash := sha256.Sum256([]byte(requestID))
	schedule, err := client.CreateScheduledRun(t.Context(), &apiv1.ScheduledRun{
		Creator: session.Creator, SessionId: session.Id,
		Agent:  session.GetAgent().GetRef(),
		Config: scheduledrun.Normalize(&apiv1.ScheduledRunConfig{Schedule: "* * * * *", Prompt: "check in"}),
	}, requestID, hash[:])
	require.NoError(t, err)
	return schedule
}

func leasedIDs(t *testing.T, client *Client) []string {
	t.Helper()
	leases, err := client.LeaseScheduledRunExecutions(t.Context(), 8)
	require.NoError(t, err)
	ids := []string{}
	for _, lease := range leases {
		require.True(t, lease.SharedSession)
		ids = append(ids, lease.Execution.Id)
	}
	return ids
}

func TestScheduleTargetsSession(t *testing.T) {
	t.Run("Given a ready session, when its owner creates a schedule for it, assert that the schedule and its executions are linked to that session", func(t *testing.T) {
		client, session, schedule := sessionScheduleFixture(t)
		require.Equal(t, session.Id, schedule.SessionId)
		stored, err := client.GetScheduledRun(t.Context(), uuid.MustParse(schedule.Id), session.Creator)
		require.NoError(t, err)
		require.Equal(t, session.Id, stored.SessionId)

		execution, err := client.TriggerScheduledRun(t.Context(), uuid.MustParse(schedule.Id), session.Creator, "manual")
		require.NoError(t, err)
		require.Equal(t, session.Id, execution.SessionId)
		// Reserving a session must reuse the target rather than create another.
		linked, err := client.ReserveScheduledRunExecutionSession(t.Context(), uuid.MustParse(execution.Id), session.Creator)
		require.NoError(t, err)
		require.Equal(t, session.Id, linked.SessionId)
	})
	for name, target := range map[string]func(*apiv1.Session) (creator, id string){
		"Given another user's session, when a schedule is created for it, assert that creation is refused": func(session *apiv1.Session) (string, string) {
			return "mallory", session.Id
		},
		"Given no such session, when a schedule is created for it, assert that creation is refused": func(session *apiv1.Session) (string, string) {
			return session.Creator, uuid.NewString()
		},
	} {
		t.Run(name, func(t *testing.T) {
			client, session := readySessionFixture(t)
			creator, id := target(session)
			hash := sha256.Sum256([]byte("create"))
			_, err := client.CreateScheduledRun(t.Context(), &apiv1.ScheduledRun{
				Creator: creator, SessionId: id, Agent: session.GetAgent().GetRef(),
				Config: scheduledrun.Normalize(&apiv1.ScheduledRunConfig{Schedule: "* * * * *", Prompt: "check in"}),
			}, "create", hash[:])
			require.ErrorIs(t, err, ErrFailedPrecondition)
		})
	}
}

func TestSessionExecutionsRunInAcceptedOrder(t *testing.T) {
	trigger := func(t *testing.T, client *Client, schedule *apiv1.ScheduledRun, requestID string) *apiv1.ScheduledRunExecution {
		t.Helper()
		execution, err := client.TriggerScheduledRun(t.Context(), uuid.MustParse(schedule.Id), schedule.Creator, requestID)
		require.NoError(t, err)
		return execution
	}
	t.Run("Given two schedules with unfinished executions of one session, when a worker leases, assert that only the oldest is claimed until it finishes", func(t *testing.T) {
		client, session, first := sessionScheduleFixture(t)
		second := createSessionSchedule(t, client, session, "second")
		older := trigger(t, client, first, "older")
		newer := trigger(t, client, second, "newer")

		leases, err := client.LeaseScheduledRunExecutions(t.Context(), 8)
		require.NoError(t, err)
		require.Len(t, leases, 1)
		require.Equal(t, older.Id, leases[0].Execution.Id)
		require.True(t, leases[0].SharedSession)
		require.Empty(t, leasedIDs(t, client))

		require.NoError(t, client.UpdateScheduledRunExecution(t.Context(), leases[0].Lease, ScheduledRunExecutionProgress{
			State: apiv1.ScheduledRunExecutionState_SCHEDULED_RUN_EXECUTION_STATE_FAILED, FailureReason: "done",
		}))
		require.Equal(t, []string{newer.Id}, leasedIDs(t, client))
	})
	t.Run("Given a queued execution behind an unfinished one, when its own deadline passes, assert that it is claimed so it can time out", func(t *testing.T) {
		client, _, schedule := sessionScheduleFixture(t)
		older := trigger(t, client, schedule, "older")
		newer := trigger(t, client, schedule, "newer")
		require.Equal(t, []string{older.Id}, leasedIDs(t, client))
		_, err := client.db.Exec(t.Context(), `UPDATE scheduled_run_execution SET deadline = statement_timestamp() WHERE id = $1`, newer.Id)
		require.NoError(t, err)
		require.Equal(t, []string{newer.Id}, leasedIDs(t, client))
	})
}

func TestRefusedScheduledSendReturnsToPending(t *testing.T) {
	client, _, schedule := sessionScheduleFixture(t)
	_, err := client.TriggerScheduledRun(t.Context(), uuid.MustParse(schedule.Id), schedule.Creator, "manual")
	require.NoError(t, err)
	leases, err := client.LeaseScheduledRunExecutions(t.Context(), 8)
	require.NoError(t, err)
	require.Len(t, leases, 1)
	lease := leases[0].Lease

	t.Run("Given an execution that was never claimed, when its send is requeued, assert that the requeue is refused", func(t *testing.T) {
		require.ErrorIs(t, client.RetryUnacceptedScheduledRun(t.Context(), lease), ErrConflict)
	})
	t.Run("Given a claimed send without a task, when it is requeued, assert that it can be claimed and sent again", func(t *testing.T) {
		require.NoError(t, client.ClaimScheduledRunDispatch(t.Context(), lease))
		require.ErrorIs(t, client.ClaimScheduledRunDispatch(t.Context(), lease), ErrConflict)
		require.NoError(t, client.RetryUnacceptedScheduledRun(t.Context(), lease))
		require.NoError(t, client.ClaimScheduledRunDispatch(t.Context(), lease))
	})
	t.Run("Given a claimed send that produced a task, when it is requeued, assert that the requeue is refused", func(t *testing.T) {
		_, err := client.db.Exec(t.Context(), `UPDATE scheduled_run_execution SET task_id = 'task' WHERE id = $1`, lease.ExecutionID)
		require.NoError(t, err)
		require.ErrorIs(t, client.RetryUnacceptedScheduledRun(t.Context(), lease), ErrConflict)
	})
}

func TestScheduledSessionIsExemptFromIdleExpiration(t *testing.T) {
	client, session, schedule := sessionScheduleFixture(t)
	other, _, err := client.CreateSession(t.Context(), newSessionRequest(uuid.NewString(), "assistant", "kagent", ""), uuid.NewString())
	require.NoError(t, err)
	other, err = markSessionReady(t.Context(), client, other.Id, "agent.example")
	require.NoError(t, err)
	before := time.Now().Add(time.Hour)

	t.Run("Given an idle session a schedule targets, when idle sessions are swept, assert that it is neither listed nor admitted for deletion", func(t *testing.T) {
		ids, err := client.ListIdleSessions(t.Context(), before, "", 100)
		require.NoError(t, err)
		// The untargeted session proves the sweep sees idle sessions at all.
		require.Contains(t, ids, other.Id)
		require.NotContains(t, ids, session.Id)
		_, err = client.BeginIdleSessionDeletion(t.Context(), session.Id, before)
		require.ErrorIs(t, err, ErrConflict)
	})
	t.Run("Given the schedule was deleted, when idle sessions are swept, assert that its session is listed again", func(t *testing.T) {
		_, err := client.DeleteScheduledRun(t.Context(), uuid.MustParse(schedule.Id), schedule.Creator)
		require.NoError(t, err)
		ids, err := client.ListIdleSessions(t.Context(), before, "", 100)
		require.NoError(t, err)
		require.Contains(t, ids, session.Id)
	})
}

func TestScheduledMessageMayRun(t *testing.T) {
	client, session := readySessionFixture(t)
	t.Run("Given a session with no dispatch and no such message, when a claimed send is checked, assert that it cannot run", func(t *testing.T) {
		mayRun, err := client.ScheduledMessageMayRun(t.Context(), session.Id, "scheduled-run/execution")
		require.NoError(t, err)
		require.False(t, mayRun)
	})
	t.Run("Given a session holding an open dispatch, when a claimed send is checked, assert that it may still run", func(t *testing.T) {
		require.NoError(t, client.ReserveSessionDispatch(t.Context(), session.Id, uuid.New(), ""))
		mayRun, err := client.ScheduledMessageMayRun(t.Context(), session.Id, "scheduled-run/execution")
		require.NoError(t, err)
		require.True(t, mayRun)
	})
	t.Run("Given no such session, when a claimed send is checked, assert that it cannot run", func(t *testing.T) {
		mayRun, err := client.ScheduledMessageMayRun(t.Context(), uuid.NewString(), "scheduled-run/execution")
		require.NoError(t, err)
		require.False(t, mayRun)
	})
}
