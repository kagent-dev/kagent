package database

import (
	"fmt"
	"testing"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2aevent"
	a2apb "github.com/a2aproject/a2a-go/v2/a2apb/v1"
	"github.com/a2aproject/a2a-go/v2/a2apb/v1/pbconv"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	"github.com/kagent-dev/kagent/go/adk/pkg/taskstore"
)

// A runtime combines streamed appends to one artifact into one update. Each
// combined update must pass the controller's transition check and lead to the
// task the original updates give one by one, and its stored events must replay
// to that task, as forks rebuild it.
func TestCoalescedArtifactUpdatesTransitionLikeTheirParts(t *testing.T) {
	base := &a2a.Task{ID: "task", ContextID: uuid.NewString(), Status: a2a.TaskStatus{State: a2a.TaskStateWorking}}
	events := streamedArtifactUpdates(base)

	sequential := base
	for _, event := range events {
		var err error
		sequential, err = a2aevent.ApplyUpdate(sequential, event)
		require.NoError(t, err)
	}

	stored, err := pbconv.ToProtoTask(base)
	require.NoError(t, err)
	initial := proto.Clone(stored).(*a2apb.Task)
	task := base
	var durable []*a2apb.StreamResponse
	combined := taskstore.CoalesceArtifactUpdates(events)
	require.Len(t, combined, 3)
	for _, event := range combined {
		task, err = a2aevent.ApplyUpdate(task, event)
		require.NoError(t, err)
		var stream *a2apb.StreamResponse
		stored, stream, err = taskTransition(stored, task, event)
		require.NoError(t, err, "the controller must accept a combined update")
		durable = append(durable, stream)
	}
	want, err := pbconv.ToProtoTask(sequential)
	require.NoError(t, err)
	want.History = nil
	require.True(t, proto.Equal(want, stored), "combined updates must store the same task")

	replayed := initial
	for _, event := range durable {
		replayed, err = applyTaskEvent(replayed, event)
		require.NoError(t, err)
	}
	require.True(t, proto.Equal(stored, replayed), "stored events must replay to the stored task")
}

// The same through UpdateSessionTask on PostgreSQL: each combined update
// commits against the version it read, and the session's events replay to the
// live task.
func TestCoalescedArtifactUpdatesPersistAndReplay(t *testing.T) {
	pool := setupTestDB(t)
	client, q, ctx := NewClient(pool, "public"), pool, t.Context()
	sessionFixture(t, client, ctx, "team-a", "revision", "assistant", "kagent")
	session, _, err := client.CreateSession(ctx, newSessionRequest(uuid.NewString(), "assistant", "kagent", "Source"), uuid.NewString())
	require.NoError(t, err)
	_, err = markSessionReady(ctx, client, session.Id, "source.example")
	require.NoError(t, err)
	sessionRow, err := readSession(ctx, q, session.Id)
	require.NoError(t, err)
	task := newSessionTask("task", "initial-message")
	task.ContextID = session.ContextId
	version, err := client.CreateRuntimeTask(ctx, session.Id, taskMutationHash("create"), task, "")
	require.NoError(t, err)
	working := &a2a.TaskStatusUpdateEvent{TaskID: task.ID, ContextID: task.ContextID, Status: a2a.TaskStatus{State: a2a.TaskStateWorking}}
	task, err = a2aevent.ApplyUpdate(task, working)
	require.NoError(t, err)
	version, err = client.UpdateSessionTask(ctx, session.Id, version, taskMutationHash("working"), task, working, "")
	require.NoError(t, err)

	events := streamedArtifactUpdates(task)
	sequential := task
	for _, event := range events {
		sequential, err = a2aevent.ApplyUpdate(sequential, event)
		require.NoError(t, err)
	}
	for i, event := range taskstore.CoalesceArtifactUpdates(events) {
		task, err = a2aevent.ApplyUpdate(task, event)
		require.NoError(t, err)
		next, err := client.UpdateSessionTask(ctx, session.Id, version, taskMutationHash(fmt.Sprint("window ", i)), task, event, "")
		require.NoError(t, err, "combined update %d", i)
		require.Greater(t, next, version)
		version = next
	}
	stored, storedVersion, err := client.GetVersionedSessionTask(ctx, session.Id, string(task.ID))
	require.NoError(t, err)
	require.Equal(t, version, storedVersion)
	want, err := pbconv.ToProtoTask(sequential)
	require.NoError(t, err)
	got, err := pbconv.ToProtoTask(stored)
	require.NoError(t, err)
	want.History, got.History = nil, nil
	require.True(t, proto.Equal(want, got), "the stored task must hold every delta in order")

	rows, err := queryMany(ctx, q, `
		SELECT sequence, history_id, task_id, data, created_at, message_id, task_position, snapshot_atespace, snapshot_uri, snapshot_fidelity FROM session_task_event WHERE
		    history_id = $1 ORDER BY sequence
	`, pgx.RowToStructByName[sessionTaskEventRow], sessionRow.HistoryID)
	require.NoError(t, err)
	require.Len(t, rows, 2+1+3, "creation (task and message), working and one event per combined update")
	rebuilt, err := replayTaskEvents(rows, session.ContextId)
	require.NoError(t, err)
	require.Len(t, rebuilt, 1)
	live, err := readSessionTask(ctx, q, sessionRow.HistoryID, string(task.ID))
	require.NoError(t, err)
	wantRow, gotRow := &a2apb.Task{}, &a2apb.Task{}
	require.NoError(t, proto.Unmarshal(live.Data, wantRow))
	require.NoError(t, proto.Unmarshal(rebuilt[0].Data, gotRow))
	require.True(t, proto.Equal(wantRow, gotRow), "replay differs from live task")
}

// streamedArtifactUpdates is what the Claude harness emits for a streamed
// answer with one tool call: text deltas into one artifact, the tool call as
// its own artifact, more text into a new one.
func streamedArtifactUpdates(base *a2a.Task) []*a2a.TaskArtifactUpdateEvent {
	var events []*a2a.TaskArtifactUpdateEvent
	run := func(count int) {
		first := a2a.NewArtifactEvent(base, a2a.NewTextPart("delta 0 "))
		first.Artifact.Metadata = map[string]any{"kagent_timeline_position": "2026-11-03T00:00:00Z"}
		events = append(events, first)
		for i := 1; i < count; i++ {
			next := a2a.NewArtifactUpdateEvent(base, first.Artifact.ID, a2a.NewTextPart(fmt.Sprintf("delta %d ", i)))
			if i%7 == 0 {
				next.Artifact.Metadata = map[string]any{"chunk": fmt.Sprint(i)}
			}
			events = append(events, next)
		}
	}
	run(40)
	tool := a2a.NewArtifactEvent(base, a2a.NewDataPart(map[string]any{"name": "Read", "input": map[string]any{"path": "/data"}}))
	tool.LastChunk = true
	events = append(events, tool)
	run(25)
	return events
}
