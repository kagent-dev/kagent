package database

import (
	"context"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	apia2a "github.com/kagent-dev/kagent/go/api/a2a"
	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
)

func TestPublicTaskCreationTimeSurvivesUpdates(t *testing.T) {
	client := NewClient(setupTestDB(t), "public")
	ctx := t.Context()
	sessionFixture(t, client, ctx, "team-a", "revision", "assistant", "kagent")
	session, waiting := waitingTaskFixture(t, client)
	first, err := client.GetSessionTask(ctx, session.Id, string(waiting.ID), nil)
	require.NoError(t, err)
	created, ok := apia2a.TaskCreatedAt(first)
	require.True(t, ok)
	require.False(t, created.IsZero())

	// Runtime metadata and subsequent status timestamps cannot replace the
	// creation timestamp supplied by the store to public Get/List callers.
	task, version, err := client.GetVersionedSessionTask(ctx, session.Id, string(waiting.ID))
	require.NoError(t, err)
	later := created.Add(time.Hour)
	task.Status.Timestamp = &later
	apia2a.SetTaskCreatedAt(task, later)
	_, err = client.UpdateSessionTask(ctx, session.Id, version, taskMutationHash("later status"), task, task, "")
	require.NoError(t, err)
	got, err := client.GetSessionTask(ctx, session.Id, string(waiting.ID), nil)
	require.NoError(t, err)
	listed, _, err := client.ListSessionTasks(ctx, session.Id, "", a2a.TaskStateUnspecified, nil, 10, nil)
	require.NoError(t, err)
	require.Len(t, listed, 1)
	for _, task := range []*a2a.Task{got, listed[0]} {
		stamp, ok := apia2a.TaskCreatedAt(task)
		require.True(t, ok)
		require.Equal(t, created, stamp)
		require.True(t, later.Equal(*task.Status.Timestamp))
	}
}

func TestTaskHistoryLimitsAndSessionScope(t *testing.T) {
	client := NewClient(setupTestDB(t), "public")
	ctx := t.Context()
	sessionFixture(t, client, ctx, "team-a", "revision", "assistant", "kagent")
	session, _, err := client.CreateSession(ctx, newSessionRequest(uuid.NewString(), "assistant", "kagent", ""), uuid.NewString())
	require.NoError(t, err)
	other, _, err := client.CreateSession(ctx, newSessionRequest(uuid.NewString(), "assistant", "kagent", ""), uuid.NewString())
	require.NoError(t, err)

	_, err = markSessionReady(ctx, client, session.Id, "runtime.example")
	require.NoError(t, err)

	for _, id := range []string{"first", "second"} {
		task := newSessionTask(id, id+"-1")
		task.ContextID = session.ContextId
		task.Status.State = a2a.TaskStateCompleted
		for _, suffix := range []string{"-2", "-3"} {
			message := a2a.NewMessageForTask(a2a.MessageRoleAgent, task, a2a.NewTextPart(suffix))
			message.ID = id + suffix
			task.History = append(task.History, message)
		}
		require.NoError(t, saveRuntimeTask(t, client, session.Id, task, task, &SessionTaskSnapshot{Atespace: "team-a", URI: "snapshot-" + id, Fidelity: "SNAPSHOT_FIDELITY_VOLUMES"}))
	}
	for _, test := range []struct {
		name  string
		limit *int
		want  []string
	}{
		{name: "all", want: []string{"-1", "-2", "-3"}},
		{name: "none", limit: new(0)},
		{name: "latest two", limit: new(2), want: []string{"-2", "-3"}},
		{name: "larger than history", limit: new(10), want: []string{"-1", "-2", "-3"}},
		{name: "negative is unlimited", limit: new(-1), want: []string{"-1", "-2", "-3"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			task, err := client.GetSessionTask(ctx, session.Id, "first", test.limit)
			require.NoError(t, err)
			tasks, total, err := client.ListSessionTasks(ctx, session.Id, "", a2a.TaskStateUnspecified, nil, 10, test.limit)
			require.NoError(t, err)
			require.Equal(t, 2, total)
			require.Len(t, tasks, 2)
			for _, got := range append(tasks, task) {
				require.Len(t, got.History, len(test.want))
				for i, suffix := range test.want {
					require.Equal(t, string(got.ID)+suffix, got.History[i].ID)
					require.Equal(t, got.ID, got.History[i].TaskID)
					require.Equal(t, session.ContextId, got.History[i].ContextID)
				}
			}
		})
	}
	_, err = client.GetSessionTask(ctx, other.Id, "first", nil)
	require.ErrorIs(t, err, ErrNotFound)
	_, err = client.GetSessionTask(ctx, uuid.NewString(), "first", nil)
	require.ErrorIs(t, err, ErrNotFound)
	_, err = client.GetSessionTask(ctx, session.Id, "absent", nil)
	require.ErrorIs(t, err, ErrNotFound)
}

func TestArchivedMessageCreationTime(t *testing.T) {
	t.Run("Given a runtime creates a task with an opening message, when the task is read, assert that the message carries the time it was archived", func(t *testing.T) {
		client := NewClient(setupTestDB(t), "public")
		session := readyHistorySession(t, client)
		task := newSessionTask(uuid.NewString(), "opening")
		task.ContextID = session.ContextId
		require.NoError(t, saveRuntimeTask(t, client, session.Id, task, task, nil))

		got, err := client.GetSessionTask(t.Context(), session.Id, string(task.ID), nil)

		require.NoError(t, err)
		created, ok := apia2a.TaskCreatedAt(got)
		require.True(t, ok)
		// The opening message is archived in the transaction that creates the task.
		require.Equal(t, created, requireMessageCreatedAt(t, got.History[0]))
	})

	t.Run("Given an archived message, when a later update saves it again beside a new message, assert that it keeps its first archive time", func(t *testing.T) {
		client := NewClient(setupTestDB(t), "public")
		session := readyHistorySession(t, client)
		task := newSessionTask(uuid.NewString(), "opening")
		task.ContextID = session.ContextId
		require.NoError(t, saveRuntimeTask(t, client, session.Id, task, task, nil))
		before, err := client.GetSessionTask(t.Context(), session.Id, string(task.ID), nil)
		require.NoError(t, err)
		first := requireMessageCreatedAt(t, before.History[0])

		reply := a2a.NewMessageForTask(a2a.MessageRoleAgent, task, a2a.NewTextPart("reply"))
		reply.ID = "reply"
		task.History = append(task.History, reply)
		require.NoError(t, saveRuntimeTask(t, client, session.Id, task, task, nil))

		after, err := client.GetSessionTask(t.Context(), session.Id, string(task.ID), nil)
		require.NoError(t, err)
		require.Len(t, after.History, 2)
		require.Equal(t, first, requireMessageCreatedAt(t, after.History[0]))
		// The update committed later, so replacing the first time would have shown.
		require.True(t, requireMessageCreatedAt(t, after.History[1]).After(first))
	})

	t.Run("Given a runtime saves a message carrying its own creation time, when the task is read, assert that the archive time replaces it", func(t *testing.T) {
		client := NewClient(setupTestDB(t), "public")
		session := readyHistorySession(t, client)
		task := newSessionTask(uuid.NewString(), "opening")
		task.ContextID = session.ContextId
		apia2a.SetMessageCreatedAt(task.History[0], time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC))
		require.NoError(t, saveRuntimeTask(t, client, session.Id, task, task, nil))

		got, err := client.GetSessionTask(t.Context(), session.Id, string(task.ID), nil)

		require.NoError(t, err)
		created, ok := apia2a.TaskCreatedAt(got)
		require.True(t, ok)
		require.Equal(t, created, requireMessageCreatedAt(t, got.History[0]))
	})

	t.Run("Given a session forked from a checkpoint, when the fork's task is listed, assert that its messages keep their original archive times", func(t *testing.T) {
		client := NewClient(setupTestDB(t), "public")
		ctx := t.Context()
		source := readyHistorySession(t, client)
		task := newSessionTask(uuid.NewString(), "opening")
		task.ContextID = source.ContextId
		_, err := client.CreateRuntimeTask(ctx, source.Id, taskMutationHash("create"), task, "")
		require.NoError(t, err)
		task.Status.State = a2a.TaskStateCompleted
		require.NoError(t, saveRuntimeTask(t, client, source.Id, task, task,
			&SessionTaskSnapshot{Atespace: "team-a", URI: "snapshot", Fidelity: "SNAPSHOT_FIDELITY_VOLUMES"}))
		checkpoint, _, err := client.ReserveSessionCheckpoint(ctx, &apiv1.Checkpoint{
			Id: uuid.NewString(), SessionId: source.Id, HeadTaskId: string(task.ID),
		}, "alice", uuid.NewString())
		require.NoError(t, err)
		_, err = client.FinalizeSessionCheckpoint(ctx, checkpoint.Id, "tag", "tag-snapshot", "")
		require.NoError(t, err)
		original, err := client.GetSessionTask(ctx, source.Id, string(task.ID), nil)
		require.NoError(t, err)
		require.NotEmpty(t, original.History)

		fork, _, err := client.ForkSession(ctx, checkpoint.Id, "alice", uuid.NewString(), uuid.NewString())
		require.NoError(t, err)

		forked, _, err := client.ListSessionTasks(ctx, fork.Id, "", a2a.TaskStateUnspecified, nil, 10, nil)
		require.NoError(t, err)
		require.Len(t, forked, 1)
		require.Len(t, forked[0].History, len(original.History))
		for i, message := range original.History {
			require.Equal(t, requireMessageCreatedAt(t, message), requireMessageCreatedAt(t, forked[0].History[i]))
		}
	})
}

// readyHistorySession creates a ready session whose runtime may save tasks.
func readyHistorySession(t *testing.T, client *Client) *apiv1.Session {
	t.Helper()
	sessionFixture(t, client, t.Context(), "team-a", "revision", "assistant", "kagent")
	session, _, err := client.CreateSession(t.Context(), newSessionRequest(uuid.NewString(), "assistant", "kagent", ""), uuid.NewString())
	require.NoError(t, err)
	session, err = markSessionReady(t.Context(), client, session.Id, "runtime.example")
	require.NoError(t, err)
	return session
}

// requireMessageCreatedAt returns the archive time the store attached to a history message.
func requireMessageCreatedAt(t *testing.T, message *a2a.Message) time.Time {
	t.Helper()
	createdAt, ok := apia2a.MessageCreatedAt(message)
	require.True(t, ok, "history message %s has no archive time", message.ID)
	return createdAt
}

func TestZeroTaskHistoryDoesNotQueryMessages(t *testing.T) {
	task := &a2a.Task{ID: "task", History: []*a2a.Message{{ID: "inline"}}}
	// No executor is needed when the caller asks to omit history.
	require.NoError(t, loadSessionTaskHistories(context.Background(), nil, uuid.New(), []*a2a.Task{task}, new(0), false))
	require.Empty(t, task.History)
}

func TestTaskHistoryLimitWithInlineMessages(t *testing.T) {
	client := NewClient(setupTestDB(t), "public")
	task := &a2a.Task{ID: "task", History: []*a2a.Message{{ID: "first"}, {ID: "second"}, {ID: "third"}}}
	require.NoError(t, loadSessionTaskHistories(t.Context(), client.db, uuid.New(), []*a2a.Task{task}, new(2), false))
	require.Equal(t, []*a2a.Message{{ID: "second"}, {ID: "third"}}, task.History)
}
