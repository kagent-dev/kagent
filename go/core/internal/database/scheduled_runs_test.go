package database

import (
	"crypto/sha256"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
	"github.com/kagent-dev/kagent/go/api/scheduledrun"
)

func createTestSchedule(t *testing.T, c *Client) (*apiv1.ScheduledRun, []byte) {
	t.Helper()
	sessionFixture(t, c, t.Context(), "team-a", "scheduled-revision", "report", "runtime")
	hash := sha256.Sum256([]byte("original request"))
	request := &apiv1.ScheduledRun{
		Creator: "alice",

		Agent:  &apiv1.ResourceReference{Namespace: "team-a", Name: "report"},
		Config: scheduledrun.Normalize(&apiv1.ScheduledRunConfig{Schedule: "* * * * *", Prompt: "original prompt"}),
	}
	result, err := c.CreateScheduledRun(t.Context(), request, "create", hash[:])
	require.NoError(t, err)
	return result, hash[:]
}

func listTestScheduleExecutions(t *testing.T, c *Client, schedule *apiv1.ScheduledRun) []*apiv1.ScheduledRunExecution {
	t.Helper()
	executions, err := c.ListScheduledRunExecutions(t.Context(), ScheduledRunExecutionQuery{
		ScheduledRunQuery: ScheduledRunQuery{Creator: schedule.Creator, Limit: 100},
		ScheduledRunID:    uuid.MustParse(schedule.Id),
	})
	require.NoError(t, err)
	return executions
}

func TestScheduledExecutionLeasesFenceExpiredWorkers(t *testing.T) {
	db := setupTestDB(t)
	c := NewClient(db, "public")
	schedule, _ := createTestSchedule(t, c)
	execution, err := c.TriggerScheduledRun(t.Context(), uuid.MustParse(schedule.Id), schedule.Creator, "lease")
	require.NoError(t, err)
	leases := make(chan LeasedScheduledRunExecution, 8)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			batch, err := c.LeaseScheduledRunExecutions(t.Context(), 1)
			if err != nil {
				t.Error(err)
				return
			}
			for _, lease := range batch {
				leases <- lease
			}
		})
	}
	wg.Wait()
	close(leases)
	require.Len(t, leases, 1, "only one controller can lease a firing")
	oldLease := <-leases
	require.Equal(t, execution.Id, oldLease.Execution.Id)
	// Move only the lease clock to simulate a controller dying. The firing was
	// created and all lifecycle transitions are exercised through store APIs.
	_, err = db.Exec(t.Context(), `UPDATE scheduled_run_execution SET next_attempt_at = clock_timestamp() - interval '1 second' WHERE id = $1`, execution.Id)
	require.NoError(t, err)
	oldLease.Execution.State = apiv1.ScheduledRunExecutionState_SCHEDULED_RUN_EXECUTION_STATE_FAILED
	require.ErrorIs(t, c.UpdateScheduledRunExecution(t.Context(), oldLease.Lease, ScheduledRunExecutionProgress{State: oldLease.Execution.State}), ErrConflict)
	batch, err := c.LeaseScheduledRunExecutions(t.Context(), 1)
	require.NoError(t, err)
	require.Len(t, batch, 1)
	require.NotEqual(t, oldLease.Lease.Token, batch[0].Lease.Token)
	require.ErrorIs(t, c.UpdateScheduledRunExecution(t.Context(), oldLease.Lease, ScheduledRunExecutionProgress{State: oldLease.Execution.State}), ErrConflict)
	batch[0].Execution.State = apiv1.ScheduledRunExecutionState_SCHEDULED_RUN_EXECUTION_STATE_FAILED
	batch[0].Execution.FailureReason = "Controller denied execution"
	// A worker snapshot is not a write model: only explicit progress is saved.
	batch[0].Execution.Id = "replaced"
	batch[0].Execution.Prompt = "changed"
	batch[0].Execution.Deadline = nil
	batch[0].Execution.Creator = "mallory"
	batch[0].Execution.SessionId = "replaced"
	require.NoError(t, c.UpdateScheduledRunExecution(t.Context(), batch[0].Lease, ScheduledRunExecutionProgress{State: batch[0].Execution.State, FailureReason: batch[0].Execution.FailureReason}))
	finished, err := c.GetScheduledRunExecution(t.Context(), uuid.MustParse(execution.Id), schedule.Creator)
	require.NoError(t, err)
	require.NotNil(t, finished.CompletedAt)
	require.Equal(t, execution.Id, finished.Id)
	require.Equal(t, execution.Prompt, finished.Prompt)
	require.True(t, proto.Equal(execution.Deadline, finished.Deadline))
	require.Equal(t, execution.Creator, finished.Creator)
	require.Empty(t, finished.SessionId)
	require.Equal(t, batch[0].Execution.FailureReason, finished.FailureReason)
	batch, err = c.LeaseScheduledRunExecutions(t.Context(), 1)
	require.NoError(t, err)
	require.Empty(t, batch, "completed work is never leased again")
}

func TestScheduledRunRequestsSurviveEditAndDeletion(t *testing.T) {
	c := NewClient(setupTestDB(t), "public")
	schedule, hash := createTestSchedule(t, c)
	execution, err := c.TriggerScheduledRun(t.Context(), uuid.MustParse(schedule.Id), "alice", "manual")
	require.NoError(t, err)
	require.Equal(t, 15*time.Minute, execution.Deadline.AsTime().Sub(execution.CreatedAt.AsTime()))
	config := proto.CloneOf(schedule.Config)
	config.Prompt, config.Paused = "new prompt", true
	updated, err := c.UpdateScheduledRun(t.Context(), uuid.MustParse(schedule.Id), "alice", schedule.Etag, config)
	require.NoError(t, err)
	require.Nil(t, updated.NextExecutionTime)
	require.NotEqual(t, schedule.Etag, updated.Etag)
	_, err = c.UpdateScheduledRun(t.Context(), uuid.MustParse(schedule.Id), "alice", schedule.Etag, config)
	require.ErrorIs(t, err, ErrConflict)
	require.ErrorContains(t, err, "changed; reload before updating")

	// Pausing stops cron, but does not forbid an explicit manual run.
	manual, err := c.TriggerScheduledRun(t.Context(), uuid.MustParse(schedule.Id), "alice", "while-paused")
	require.NoError(t, err)
	require.Equal(t, "new prompt", manual.Prompt)
	deleted, err := c.DeleteScheduledRun(t.Context(), uuid.MustParse(schedule.Id), "alice")
	require.NoError(t, err)
	require.NotNil(t, deleted.DeletedAt)
	again, err := c.DeleteScheduledRun(t.Context(), uuid.MustParse(schedule.Id), "alice")
	require.NoError(t, err)
	require.True(t, proto.Equal(deleted, again))

	replayed, err := c.TriggerScheduledRun(t.Context(), uuid.MustParse(schedule.Id), "alice", "manual")
	require.NoError(t, err)
	require.True(t, proto.Equal(execution, replayed))
	require.Equal(t, "original prompt", replayed.Prompt)
	_, err = c.TriggerScheduledRun(t.Context(), uuid.MustParse(schedule.Id), "alice", "new-request")
	require.ErrorIs(t, err, ErrFailedPrecondition)
	require.ErrorContains(t, err, "was deleted")
	_, err = c.UpdateScheduledRun(t.Context(), uuid.MustParse(schedule.Id), "alice", deleted.Etag, config)
	require.ErrorIs(t, err, ErrFailedPrecondition)

	found, err := c.FindScheduledRunRequest(t.Context(), "alice", "create", hash)
	require.NoError(t, err)
	require.True(t, proto.Equal(deleted, found))
	changedHash := sha256.Sum256([]byte("other input"))
	_, err = c.FindScheduledRunRequest(t.Context(), "alice", "create", changedHash[:])
	require.ErrorIs(t, err, ErrIdempotencyConflict)
	recreated, err := c.CreateScheduledRun(t.Context(), schedule, "create", hash)
	require.NoError(t, err)
	require.True(t, proto.Equal(deleted, recreated))

	history, err := c.ListScheduledRunExecutions(t.Context(), ScheduledRunExecutionQuery{ScheduledRunQuery: ScheduledRunQuery{Creator: "alice", Limit: 1}, ScheduledRunID: uuid.MustParse(schedule.Id)})
	require.NoError(t, err)
	require.Len(t, history, 1)
	require.Equal(t, manual.Id, history[0].Id)
	afterID := uuid.MustParse(manual.Id)
	page, err := c.ListScheduledRunExecutions(t.Context(), ScheduledRunExecutionQuery{ScheduledRunQuery: ScheduledRunQuery{Creator: "alice", AfterID: &afterID, Limit: 1}, ScheduledRunID: uuid.MustParse(schedule.Id)})
	require.NoError(t, err)
	require.Len(t, page, 1)
	require.Equal(t, execution.Id, page[0].Id)
	for _, creator := range []string{"alice", "bob"} {
		rows, err := c.ListScheduledRuns(t.Context(), ScheduledRunQuery{Creator: creator, Limit: 50})
		require.NoError(t, err)
		require.Empty(t, rows)
	}
	_, err = c.GetScheduledRunExecution(t.Context(), uuid.MustParse(execution.Id), "bob")
	require.ErrorIs(t, err, ErrNotFound)
	_, err = c.TriggerScheduledRun(t.Context(), uuid.MustParse(schedule.Id), "bob", "manual")
	require.ErrorIs(t, err, ErrNotFound)
}

func TestScheduledRunSQLTimestamps(t *testing.T) {
	db := setupTestDB(t)
	c := NewClient(db, "public")
	schedule, hash := createTestSchedule(t, c)
	require.True(t, proto.Equal(schedule.CreatedAt, schedule.UpdatedAt))
	next, err := scheduledrun.Next(schedule.Config, schedule.CreatedAt.AsTime())
	require.NoError(t, err)
	require.Equal(t, next, schedule.NextExecutionTime.AsTime())

	// SQL timestamps remain authoritative even if the payload carries stale values.
	stale := proto.CloneOf(schedule)
	stale.CreatedAt, stale.UpdatedAt = timestamppb.New(time.Unix(1, 0)), timestamppb.New(time.Unix(2, 0))
	data, err := proto.Marshal(stale)
	require.NoError(t, err)
	_, err = db.Exec(t.Context(), "UPDATE scheduled_run SET data = $1 WHERE id = $2", data, schedule.Id)
	require.NoError(t, err)
	loaded, err := c.GetScheduledRun(t.Context(), uuid.MustParse(schedule.Id), "alice")
	require.NoError(t, err)
	require.True(t, proto.Equal(schedule, loaded))
	config := proto.CloneOf(schedule.Config)
	config.ExecutionTimeout = durationpb.New(1500 * time.Nanosecond)
	config.Schedule = "*/5 * * * *"
	updated, err := c.UpdateScheduledRun(t.Context(), uuid.MustParse(schedule.Id), "alice", schedule.Etag, config)
	require.NoError(t, err)
	require.True(t, proto.Equal(schedule.CreatedAt, updated.CreatedAt))
	require.True(t, updated.UpdatedAt.AsTime().After(schedule.UpdatedAt.AsTime()))
	next, err = scheduledrun.Next(config, updated.UpdatedAt.AsTime())
	require.NoError(t, err)
	require.Equal(t, next, updated.NextExecutionTime.AsTime())
	invalidConfig := proto.CloneOf(config)
	invalidConfig.Schedule = "invalid cron"
	_, err = c.UpdateScheduledRun(t.Context(), uuid.MustParse(schedule.Id), "alice", updated.Etag, invalidConfig)
	require.Error(t, err)
	loaded, err = c.GetScheduledRun(t.Context(), uuid.MustParse(schedule.Id), "alice")
	require.NoError(t, err)
	require.True(t, proto.Equal(updated, loaded), "failed cron calculation must roll back the update")
	execution, err := c.TriggerScheduledRun(t.Context(), uuid.MustParse(schedule.Id), "alice", "fractional-microsecond")
	require.NoError(t, err)
	require.Equal(t, 2*time.Microsecond, execution.Deadline.AsTime().Sub(execution.CreatedAt.AsTime()))
	deleted, err := c.DeleteScheduledRun(t.Context(), uuid.MustParse(schedule.Id), "alice")
	require.NoError(t, err)
	require.True(t, proto.Equal(deleted.UpdatedAt, deleted.DeletedAt))

	// A failed cron calculation must also roll back the preceding insert.
	invalid := proto.CloneOf(schedule)
	invalid.Config.Schedule = "invalid cron"
	_, err = c.CreateScheduledRun(t.Context(), invalid, "invalid", hash)
	require.Error(t, err)
	_, err = c.FindScheduledRunRequest(t.Context(), "alice", "invalid", hash)
	require.ErrorIs(t, err, ErrNotFound)
}

func TestScheduledRunConcurrentReservation(t *testing.T) {
	db := setupTestDB(t)
	c := NewClient(db, "public")
	schedule, _ := createTestSchedule(t, c)
	var wg sync.WaitGroup
	ids := make(chan string, 12)
	for range 12 {
		wg.Go(func() {
			run, err := c.TriggerScheduledRun(t.Context(), uuid.MustParse(schedule.Id), "alice", "same-request")
			if err != nil {
				t.Error(err)
				return
			}
			ids <- run.Id
		})
	}
	wg.Wait()
	close(ids)
	unique := map[string]bool{}
	for id := range ids {
		unique[id] = true
	}
	require.Len(t, unique, 1)

	_, err := db.Exec(t.Context(), "UPDATE scheduled_run SET next_execution_time = clock_timestamp() - interval '1 second' WHERE id = $1", schedule.Id)
	require.NoError(t, err)
	for range 12 {
		wg.Go(func() {
			if err := c.ReserveDueScheduledRuns(t.Context(), 100); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	runs := listTestScheduleExecutions(t, c, schedule)
	require.Len(t, runs, 2, "one manual execution and one due occurrence")
	require.NotNil(t, runs[0].GetScheduledTime())
	require.False(t, unique[runs[0].Id])

	_, err = db.Exec(t.Context(), "UPDATE scheduled_run SET next_execution_time = clock_timestamp() - interval '2 minutes' WHERE id = $1", schedule.Id)
	require.NoError(t, err)
	require.NoError(t, c.ReserveDueScheduledRuns(t.Context(), 100))
	require.Len(t, listTestScheduleExecutions(t, c, schedule), 2, "late occurrence must not create an execution")
	advanced, err := c.GetScheduledRun(t.Context(), uuid.MustParse(schedule.Id), "alice")
	require.NoError(t, err)
	require.True(t, advanced.NextExecutionTime.AsTime().After(time.Now()))
}

func TestScheduledRunConcurrentUpdateAndDelete(t *testing.T) {
	c := NewClient(setupTestDB(t), "public")
	schedule, _ := createTestSchedule(t, c)
	results := make(chan error, 2)
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			_, err := c.UpdateScheduledRun(t.Context(), uuid.MustParse(schedule.Id), "alice", schedule.Etag, schedule.Config)
			results <- err
		})
	}
	wg.Wait()
	close(results)
	var successes, conflicts int
	for err := range results {
		if err == nil {
			successes++
		} else if errors.Is(err, ErrConflict) {
			conflicts++
		} else {
			t.Fatal(err)
		}
	}
	require.Equal(t, 1, successes)
	require.Equal(t, 1, conflicts)
	var accepted *apiv1.ScheduledRunExecution
	wg.Go(func() {
		var err error
		accepted, err = c.TriggerScheduledRun(t.Context(), uuid.MustParse(schedule.Id), "alice", "racing-delete")
		if err != nil && !errors.Is(err, ErrFailedPrecondition) {
			t.Error(err)
		}
	})
	wg.Go(func() {
		_, err := c.DeleteScheduledRun(t.Context(), uuid.MustParse(schedule.Id), "alice")
		if err != nil {
			t.Error(err)
		}
	})
	wg.Wait()
	if accepted != nil {
		replayed, err := c.TriggerScheduledRun(t.Context(), uuid.MustParse(schedule.Id), "alice", "racing-delete")
		require.NoError(t, err)
		require.Equal(t, accepted.Id, replayed.Id)
	}
}

func TestScheduledRunExecutionConstraints(t *testing.T) {
	db := setupTestDB(t)
	c := NewClient(db, "public")
	schedule, _ := createTestSchedule(t, c)
	execution, err := c.TriggerScheduledRun(t.Context(), uuid.MustParse(schedule.Id), "alice", "manual")
	require.NoError(t, err)
	for _, update := range []string{
		"manual_request_id = NULL",
		"scheduled_time = clock_timestamp()", "state = 'UNKNOWN'", "state = 'SCHEDULED_RUN_EXECUTION_STATE_RUNNING'",
	} {
		_, err := db.Exec(t.Context(), "UPDATE scheduled_run_execution SET "+update+" WHERE id = $1", execution.Id)
		require.Error(t, err, update)
	}
	loaded, err := c.GetScheduledRunExecution(t.Context(), uuid.MustParse(execution.Id), "alice")
	require.NoError(t, err)
	require.True(t, proto.Equal(execution, loaded))
}

func TestScheduledExecutionSurvivesSessionDeletion(t *testing.T) {
	db := setupTestDB(t)
	c := NewClient(db, "public")
	schedule, _ := createTestSchedule(t, c)
	execution, err := c.TriggerScheduledRun(t.Context(), uuid.MustParse(schedule.Id), "alice", "manual")
	require.NoError(t, err)
	require.Empty(t, execution.SessionId)
	require.Equal(t, apiv1.ScheduledRunExecutionState_SCHEDULED_RUN_EXECUTION_STATE_PENDING, execution.State)
	// Concurrent worker retries must atomically reserve one session and its link.
	ids := make(chan string, 12)
	var wg sync.WaitGroup
	for range 12 {
		wg.Go(func() {
			linked, err := c.ReserveScheduledRunExecutionSession(t.Context(), uuid.MustParse(execution.Id), "alice")
			if err != nil {
				t.Error(err)
				return
			}
			ids <- linked.SessionId
		})
	}
	wg.Wait()
	close(ids)
	unique := map[string]bool{}
	for id := range ids {
		unique[id] = true
	}
	require.Len(t, unique, 1)
	linked, err := c.GetScheduledRunExecution(t.Context(), uuid.MustParse(execution.Id), "alice")
	require.NoError(t, err)
	require.NotEmpty(t, linked.SessionId)
	require.NotEqual(t, execution.Id, linked.SessionId)
	session, err := c.GetSession(t.Context(), linked.SessionId, "alice")
	require.NoError(t, err)
	require.Equal(t, "scheduled-revision", session.PreparedRevision)
	require.NoError(t, deleteSession(t.Context(), c, session.Id))
	// Session deletion follows the ordinary hard-delete path.
	_, err = c.GetSession(t.Context(), session.Id, "alice")
	require.ErrorIs(t, err, ErrNotFound)
	replayed, err := c.TriggerScheduledRun(t.Context(), uuid.MustParse(schedule.Id), "alice", "manual")
	require.NoError(t, err)
	require.True(t, proto.Equal(linked, replayed))
	retried, err := c.ReserveScheduledRunExecutionSession(t.Context(), uuid.MustParse(execution.Id), "alice")
	require.NoError(t, err)
	require.True(t, proto.Equal(linked, retried))
	sessions, err := c.ListSessions(t.Context(), SessionQuery{UserID: "alice", Limit: 10})
	require.NoError(t, err)
	require.Empty(t, sessions)
	history, err := c.ListScheduledRunExecutions(t.Context(), ScheduledRunExecutionQuery{ScheduledRunQuery: ScheduledRunQuery{Creator: "alice", Limit: 10}, ScheduledRunID: uuid.MustParse(schedule.Id)})
	require.NoError(t, err)
	require.Len(t, history, 1)
	require.True(t, proto.Equal(linked, history[0]))
	_, err = c.ReserveScheduledRunExecutionSession(t.Context(), uuid.MustParse(execution.Id), "bob")
	require.ErrorIs(t, err, ErrNotFound)
}

func TestScheduledExecutionWaitsForPreparedRevision(t *testing.T) {
	db := setupTestDB(t)
	c := NewClient(db, "public")
	schedule, _ := createTestSchedule(t, c)
	require.NoError(t, c.RetireAgentIdentities(t.Context(), "team-a", "report"))
	execution, err := c.TriggerScheduledRun(t.Context(), uuid.MustParse(schedule.Id), "alice", "manual")
	require.NoError(t, err)
	_, err = c.ReserveScheduledRunExecutionSession(t.Context(), uuid.MustParse(execution.Id), "alice")
	require.ErrorIs(t, err, ErrFailedPrecondition)
	loaded, err := c.GetScheduledRunExecution(t.Context(), uuid.MustParse(execution.Id), "alice")
	require.NoError(t, err)
	require.True(t, proto.Equal(execution, loaded))
	sessions, err := c.ListSessions(t.Context(), SessionQuery{UserID: "alice", Limit: 10})
	require.NoError(t, err)
	require.Empty(t, sessions)
	// Unready targets no longer roll back due reservations or block other schedules.
	_, err = db.Exec(t.Context(), "UPDATE scheduled_run SET next_execution_time = clock_timestamp() - interval '1 second' WHERE id = $1", schedule.Id)
	require.NoError(t, err)
	require.NoError(t, c.ReserveDueScheduledRuns(t.Context(), 100))
	due := listTestScheduleExecutions(t, c, schedule)
	require.Len(t, due, 2, "manual and due executions survive unready targets")
	require.NotNil(t, due[0].GetScheduledTime())
	require.Empty(t, due[0].SessionId)
	sessionFixture(t, c, t.Context(), "team-a", "scheduled-revision-2", "report", "runtime")
	linked, err := c.ReserveScheduledRunExecutionSession(t.Context(), uuid.MustParse(execution.Id), "alice")
	require.NoError(t, err)
	session, err := c.GetSession(t.Context(), linked.SessionId, "alice")
	require.NoError(t, err)
	require.Equal(t, "scheduled-revision-2", session.PreparedRevision)
}

func TestScheduledExecutionExpiresBeforeSessionCreation(t *testing.T) {
	c := NewClient(setupTestDB(t), "public")
	schedule, _ := createTestSchedule(t, c)
	config := proto.CloneOf(schedule.Config)
	config.ExecutionTimeout = durationpb.New(time.Microsecond)
	_, err := c.UpdateScheduledRun(t.Context(), uuid.MustParse(schedule.Id), "alice", schedule.Etag, config)
	require.NoError(t, err)
	execution, err := c.TriggerScheduledRun(t.Context(), uuid.MustParse(schedule.Id), "alice", "expires")
	require.NoError(t, err)
	expired, err := c.ReserveScheduledRunExecutionSession(t.Context(), uuid.MustParse(execution.Id), "alice")
	require.NoError(t, err)
	require.Empty(t, expired.SessionId)
	require.Equal(t, apiv1.ScheduledRunExecutionState_SCHEDULED_RUN_EXECUTION_STATE_TIMED_OUT, expired.State)
	replayed, err := c.TriggerScheduledRun(t.Context(), uuid.MustParse(schedule.Id), "alice", "expires")
	require.NoError(t, err)
	require.True(t, proto.Equal(expired, replayed))
}

func TestScheduledRunRejectsCorruptPayloads(t *testing.T) {
	db := setupTestDB(t)
	c := NewClient(db, "public")
	schedule, _ := createTestSchedule(t, c)
	execution, err := c.TriggerScheduledRun(t.Context(), uuid.MustParse(schedule.Id), "alice", "manual")
	require.NoError(t, err)
	for _, data := range [][]byte{{0xff}, {}} {
		_, err := db.Exec(t.Context(), "UPDATE scheduled_run_execution SET data = $1 WHERE id = $2", data, execution.Id)
		require.NoError(t, err)
		_, err = c.GetScheduledRunExecution(t.Context(), uuid.MustParse(execution.Id), "alice")
		require.Error(t, err)
		_, err = db.Exec(t.Context(), "UPDATE scheduled_run SET data = $1 WHERE id = $2", data, schedule.Id)
		require.NoError(t, err)
		_, err = c.GetScheduledRun(t.Context(), uuid.MustParse(schedule.Id), "alice")
		require.Error(t, err)
	}
	// Valid protobuf bytes can still be missing required durable inputs.
	schedule.Config.Prompt = " "
	data, err := proto.Marshal(schedule)
	require.NoError(t, err)
	_, err = db.Exec(t.Context(), "UPDATE scheduled_run SET data = $1 WHERE id = $2", data, schedule.Id)
	require.NoError(t, err)
	_, err = c.GetScheduledRun(t.Context(), uuid.MustParse(schedule.Id), "alice")
	require.Error(t, err)
}

func TestScheduledExecutionTaskIdentityCannotChange(t *testing.T) {
	db := setupTestDB(t)
	c := NewClient(db, "public")
	schedule, _ := createTestSchedule(t, c)
	execution, err := c.TriggerScheduledRun(t.Context(), uuid.MustParse(schedule.Id), "alice", "manual")
	require.NoError(t, err)
	linked, err := c.ReserveScheduledRunExecutionSession(t.Context(), uuid.MustParse(execution.Id), "alice")
	require.NoError(t, err)
	leases, err := c.LeaseScheduledRunExecutions(t.Context(), 1)
	require.NoError(t, err)
	require.Len(t, leases, 1)
	progress := ScheduledRunExecutionProgress{State: apiv1.ScheduledRunExecutionState_SCHEDULED_RUN_EXECUTION_STATE_RUNNING, TaskID: execution.Id, LastModelCall: &apiv1.ModelCallUsage{TotalTokenCount: 35000, ContextWindowTokens: 100000}}
	require.NoError(t, c.UpdateScheduledRunExecution(t.Context(), leases[0].Lease, progress))
	require.ErrorIs(t, c.UpdateScheduledRunExecution(t.Context(), leases[0].Lease, progress), ErrConflict)
	_, err = db.Exec(t.Context(), "UPDATE scheduled_run_execution SET next_attempt_at = clock_timestamp() WHERE id = $1", execution.Id)
	require.NoError(t, err)
	leases, err = c.LeaseScheduledRunExecutions(t.Context(), 1)
	require.NoError(t, err)
	require.Len(t, leases, 1)
	progress.TaskID = "another-task"
	require.ErrorIs(t, c.UpdateScheduledRunExecution(t.Context(), leases[0].Lease, progress), ErrConflict)
	// Omitting the already persisted task preserves its identity.
	progress.TaskID = ""
	progress.LastModelCall = nil
	progress.State = apiv1.ScheduledRunExecutionState_SCHEDULED_RUN_EXECUTION_STATE_SUCCEEDED
	require.NoError(t, c.UpdateScheduledRunExecution(t.Context(), leases[0].Lease, progress))
	loaded, err := c.GetScheduledRunExecution(t.Context(), uuid.MustParse(execution.Id), "alice")
	require.NoError(t, err)
	require.EqualValues(t, 35000, loaded.LastModelCall.GetTotalTokenCount())
	require.Equal(t, execution.Id, loaded.TaskId)
	require.Equal(t, linked.SessionId, loaded.SessionId)
	require.Equal(t, progress.State, loaded.State)
}

func TestMalformedScheduledRunsDoNotBlockReservation(t *testing.T) {
	db := setupTestDB(t)
	c := NewClient(db, "public")
	schedule, hash := createTestSchedule(t, c)
	invalidCron := proto.CloneOf(schedule)
	invalidCron.Config.Schedule = "not a cron expression"
	cronData, err := proto.Marshal(invalidCron)
	require.NoError(t, err)
	badData := [][]byte{{0xff}, {}, cronData}
	badIDs := []string{schedule.Id}
	for range 2 {
		bad, err := c.CreateScheduledRun(t.Context(), schedule, uuid.NewString(), hash)
		require.NoError(t, err)
		badIDs = append(badIDs, bad.Id)
	}
	good, err := c.CreateScheduledRun(t.Context(), schedule, "healthy", hash)
	require.NoError(t, err)
	for i, id := range badIDs {
		_, err = db.Exec(t.Context(), `UPDATE scheduled_run SET data = $1 WHERE id = $2`, badData[i], id)
		require.NoError(t, err)
	}
	_, err = db.Exec(t.Context(), `UPDATE scheduled_run SET next_execution_time = created_at - interval '1 second'`)
	require.NoError(t, err)
	// A full batch of malformed rows must get out of the way of later rows.
	require.NoError(t, c.ReserveDueScheduledRuns(t.Context(), 2))
	require.Empty(t, listTestScheduleExecutions(t, c, good))
	// A malformed config must not roll back a healthy row in the same batch.
	require.NoError(t, c.ReserveDueScheduledRuns(t.Context(), 2))
	executions := listTestScheduleExecutions(t, c, good)
	require.Len(t, executions, 1)
	require.Equal(t, good.Id, executions[0].ScheduledRunId)
	for i, id := range badIDs {
		var data []byte
		var next *time.Time
		require.NoError(t, db.QueryRow(t.Context(), `SELECT data, next_execution_time FROM scheduled_run WHERE id = $1`, id).Scan(&data, &next))
		require.Equal(t, badData[i], data, "preserve malformed payloads for repair")
		require.Nil(t, next)
	}
	require.NoError(t, c.ReserveDueScheduledRuns(t.Context(), 2))
	require.Equal(t, executions, listTestScheduleExecutions(t, c, good), "healthy occurrences must not be duplicated")
}

func TestMalformedScheduledExecutionsDoNotDiscardHealthyLeases(t *testing.T) {
	db := setupTestDB(t)
	c := NewClient(db, "public")
	schedule, _ := createTestSchedule(t, c)
	var badIDs []string
	for _, data := range [][]byte{{0xff}, {}} {
		bad, err := c.TriggerScheduledRun(t.Context(), uuid.MustParse(schedule.Id), schedule.Creator, uuid.NewString())
		require.NoError(t, err)
		_, err = db.Exec(t.Context(), `UPDATE scheduled_run_execution SET data = $1 WHERE id = $2`, data, bad.Id)
		require.NoError(t, err)
		badIDs = append(badIDs, bad.Id)
	}
	good, err := c.TriggerScheduledRun(t.Context(), uuid.MustParse(schedule.Id), schedule.Creator, "healthy")
	require.NoError(t, err)
	leases, err := c.LeaseScheduledRunExecutions(t.Context(), 8)
	require.NoError(t, err)
	require.Len(t, leases, 1)
	require.Equal(t, good.Id, leases[0].Execution.Id)
	require.NoError(t, c.UpdateScheduledRunExecution(t.Context(), leases[0].Lease, ScheduledRunExecutionProgress{
		State: apiv1.ScheduledRunExecutionState_SCHEDULED_RUN_EXECUTION_STATE_FAILED, FailureReason: "test completion",
	}))
	leases, err = c.LeaseScheduledRunExecutions(t.Context(), 8)
	require.NoError(t, err)
	require.Empty(t, leases, "malformed rows retain their retry delay")
	// Repair a record and expire its lease; it must become eligible again.
	data, err := proto.Marshal(good)
	require.NoError(t, err)
	_, err = db.Exec(t.Context(), `UPDATE scheduled_run_execution SET data = $1, next_attempt_at = created_at WHERE id = $2`, data, badIDs[0])
	require.NoError(t, err)
	leases, err = c.LeaseScheduledRunExecutions(t.Context(), 8)
	require.NoError(t, err)
	require.Len(t, leases, 1)
	require.Equal(t, badIDs[0], leases[0].Execution.Id)
}

func TestDeleteMalformedScheduledRun(t *testing.T) {
	for _, tc := range []struct {
		name string
		data []byte
	}{{"invalid wire format", []byte{0xff}}, {"missing fields", []byte{}}} {
		t.Run(tc.name, func(t *testing.T) {
			data := tc.data
			db := setupTestDB(t)
			c := NewClient(db, "public")
			schedule, _ := createTestSchedule(t, c)
			_, err := db.Exec(t.Context(), `UPDATE scheduled_run SET data = $1 WHERE id = $2`, data, schedule.Id)
			require.NoError(t, err)
			_, err = c.DeleteScheduledRun(t.Context(), uuid.MustParse(schedule.Id), "bob")
			require.ErrorIs(t, err, ErrNotFound)
			deleted, err := c.DeleteScheduledRun(t.Context(), uuid.MustParse(schedule.Id), schedule.Creator)
			require.NoError(t, err)
			require.Equal(t, schedule.Id, deleted.Id)
			require.Equal(t, schedule.Creator, deleted.Creator)
			require.NotNil(t, deleted.DeletedAt)
			require.Nil(t, deleted.Config)
			require.Nil(t, deleted.NextExecutionTime)
			again, err := c.DeleteScheduledRun(t.Context(), uuid.MustParse(schedule.Id), schedule.Creator)
			require.NoError(t, err)
			require.True(t, proto.Equal(deleted, again))
			var persisted []byte
			require.NoError(t, db.QueryRow(t.Context(), `SELECT data FROM scheduled_run WHERE id = $1`, schedule.Id).Scan(&persisted))
			require.Equal(t, data, persisted)
			_, err = c.TriggerScheduledRun(t.Context(), uuid.MustParse(schedule.Id), schedule.Creator, "after-delete")
			require.ErrorIs(t, err, ErrFailedPrecondition)
		})
	}
}

func TestScheduledDispatchClaimSurvivesLeaseReplacement(t *testing.T) {
	db := setupTestDB(t)
	client := NewClient(db, "public")
	schedule, _ := createTestSchedule(t, client)
	execution, err := client.TriggerScheduledRun(t.Context(), uuid.MustParse(schedule.Id), "alice", "dispatch")
	require.NoError(t, err)
	_, err = client.ReserveScheduledRunExecutionSession(t.Context(), uuid.MustParse(execution.Id), "alice")
	require.NoError(t, err)
	leases, err := client.LeaseScheduledRunExecutions(t.Context(), 1)
	require.NoError(t, err)
	require.Len(t, leases, 1)
	lease := leases[0].Lease
	require.NoError(t, client.ClaimScheduledRunDispatch(t.Context(), lease))
	require.ErrorIs(t, client.ClaimScheduledRunDispatch(t.Context(), lease), ErrConflict)
	require.ErrorIs(t, client.UpdateScheduledRunExecution(t.Context(), lease, ScheduledRunExecutionProgress{State: apiv1.ScheduledRunExecutionState_SCHEDULED_RUN_EXECUTION_STATE_PENDING}), ErrConflict)
	require.NoError(t, client.UpdateScheduledRunExecution(t.Context(), lease, ScheduledRunExecutionProgress{State: apiv1.ScheduledRunExecutionState_SCHEDULED_RUN_EXECUTION_STATE_RUNNING}))
	_, err = db.Exec(t.Context(), "UPDATE scheduled_run_execution SET next_attempt_at = clock_timestamp() WHERE id = $1", execution.Id)
	require.NoError(t, err)
	leases, err = client.LeaseScheduledRunExecutions(t.Context(), 1)
	require.NoError(t, err)
	require.Len(t, leases, 1)
	require.ErrorIs(t, client.ClaimScheduledRunDispatch(t.Context(), leases[0].Lease), ErrConflict)
	require.Equal(t, apiv1.ScheduledRunExecutionState_SCHEDULED_RUN_EXECUTION_STATE_RUNNING, leases[0].Execution.State)
	require.Empty(t, leases[0].Execution.TaskId)
	require.ErrorIs(t, client.RetryUnacceptedScheduledRun(t.Context(), lease), ErrConflict)
	require.NoError(t, client.RetryUnacceptedScheduledRun(t.Context(), leases[0].Lease))
	require.NoError(t, client.ClaimScheduledRunDispatch(t.Context(), leases[0].Lease))
}

func TestScheduledConversationContinuity(t *testing.T) {
	c := NewClient(setupTestDB(t), "public")
	schedule, _ := createTestSchedule(t, c)
	id := uuid.MustParse(schedule.Id)
	ctx := t.Context()
	setContinuity := func(enabled bool) {
		t.Helper()
		config := proto.CloneOf(schedule.Config)
		config.ContinueConversation = enabled
		var err error
		schedule, err = c.UpdateScheduledRun(ctx, id, schedule.Creator, schedule.Etag, config)
		require.NoError(t, err)
	}
	trigger := func() uuid.UUID {
		t.Helper()
		e, err := c.TriggerScheduledRun(ctx, id, schedule.Creator, uuid.NewString())
		require.NoError(t, err)
		return uuid.MustParse(e.Id)
	}
	finish := func(executionID uuid.UUID) *apiv1.ScheduledRunExecution {
		t.Helper()
		leases, err := c.LeaseScheduledRunExecutions(ctx, 8)
		require.NoError(t, err)
		require.Len(t, leases, 1)
		require.Equal(t, executionID, leases[0].Lease.ExecutionID)
		e, err := c.ReserveScheduledRunExecutionSession(ctx, executionID, schedule.Creator)
		require.NoError(t, err)
		require.NoError(t, c.UpdateScheduledRunExecution(ctx, leases[0].Lease, ScheduledRunExecutionProgress{
			State: apiv1.ScheduledRunExecutionState_SCHEDULED_RUN_EXECUTION_STATE_SUCCEEDED, TaskID: uuid.NewString(),
		}))
		return e
	}

	setContinuity(true)
	first, second := trigger(), trigger()
	_, err := c.ReserveScheduledRunExecutionSession(ctx, second, schedule.Creator)
	require.ErrorIs(t, err, ErrConflict)
	a := finish(first)
	b := finish(second)
	require.NotEmpty(t, a.SessionId)
	require.Equal(t, a.SessionId, b.SessionId)
	require.False(t, b.PreviousConversationUnavailable)
	require.NoError(t, deleteSession(ctx, c, b.SessionId))
	replacement := finish(trigger())
	require.True(t, replacement.PreviousConversationUnavailable)
	require.NotEqual(t, b.SessionId, replacement.SessionId)

	_, err = markSessionReady(ctx, c, replacement.SessionId, "agent.example")
	require.NoError(t, err)
	generation := sessionGeneration(t, c, replacement.SessionId)
	_, err = c.RecordLostSessionRuntime(ctx, replacement.SessionId, generation.OperationID, "actor lost")
	require.NoError(t, err)
	afterLoss := finish(trigger())
	require.NotEqual(t, replacement.SessionId, afterLoss.SessionId)
	require.True(t, afterLoss.PreviousConversationUnavailable)

	queued := trigger()
	setContinuity(false)
	setContinuity(true)
	continued := finish(queued)
	require.Equal(t, afterLoss.SessionId, continued.SessionId)
	require.False(t, continued.PreviousConversationUnavailable)
	fresh := finish(trigger())
	require.NotEqual(t, afterLoss.SessionId, fresh.SessionId)
	require.False(t, fresh.PreviousConversationUnavailable)
}

func TestSharedConversationQueueDeadline(t *testing.T) {
	c := NewClient(setupTestDB(t), "public")
	ctx := t.Context()
	schedule, _ := createTestSchedule(t, c)
	id := uuid.MustParse(schedule.Id)
	config := proto.CloneOf(schedule.Config)
	config.ContinueConversation = true
	schedule, err := c.UpdateScheduledRun(ctx, id, schedule.Creator, schedule.Etag, config)
	require.NoError(t, err)
	first, err := c.TriggerScheduledRun(ctx, id, schedule.Creator, "first")
	require.NoError(t, err)
	leases, err := c.LeaseScheduledRunExecutions(ctx, 1)
	require.NoError(t, err)
	require.Len(t, leases, 1)
	linked, err := c.ReserveScheduledRunExecutionSession(ctx, uuid.MustParse(first.Id), schedule.Creator)
	require.NoError(t, err)
	require.NoError(t, c.ClaimScheduledRunDispatch(ctx, leases[0].Lease))

	config.ExecutionTimeout = durationpb.New(time.Microsecond)
	_, err = c.UpdateScheduledRun(ctx, id, schedule.Creator, schedule.Etag, config)
	require.NoError(t, err)
	queued, err := c.TriggerScheduledRun(ctx, id, schedule.Creator, "queued")
	require.NoError(t, err)
	expiring, err := c.LeaseScheduledRunExecutions(ctx, 8)
	require.NoError(t, err)
	require.Len(t, expiring, 1)
	require.Equal(t, queued.Id, expiring[0].Execution.Id)
	expired, err := c.ReserveScheduledRunExecutionSession(ctx, uuid.MustParse(queued.Id), schedule.Creator)
	require.NoError(t, err)
	require.Empty(t, expired.SessionId)
	require.Equal(t, apiv1.ScheduledRunExecutionState_SCHEDULED_RUN_EXECUTION_STATE_TIMED_OUT, expired.State)
	active, err := c.GetScheduledRunExecution(ctx, uuid.MustParse(first.Id), schedule.Creator)
	require.NoError(t, err)
	require.Equal(t, linked.SessionId, active.SessionId)
	require.Equal(t, apiv1.ScheduledRunExecutionState_SCHEDULED_RUN_EXECUTION_STATE_RUNNING, active.State)
}
