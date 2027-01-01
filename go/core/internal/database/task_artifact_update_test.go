package database

import (
	"testing"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2apb/v1/pbconv"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
)

func TestArtifactUpdateWithoutTask(t *testing.T) {
	t.Run("Given a working task, when the runtime saves a new artifact and then appends to it without sending the task, assert that the stored task holds both and is otherwise unchanged", func(t *testing.T) {
		fixture := newArtifactUpdateFixture(t)
		before := fixture.storedTask()

		first := fixture.WhenRuntimeSaves(fixture.version, fixture.artifact("answer", false, "Hello"))
		second := fixture.WhenRuntimeSaves(first, fixture.artifact("answer", true, ", world"))

		require.Greater(t, first, fixture.version)
		require.Greater(t, second, first)
		stored, version := fixture.storedTaskAndVersion()
		require.Equal(t, second, version)
		require.Equal(t, a2a.TaskStateWorking, stored.Status.State)
		require.Equal(t, before.History, stored.History)
		require.Len(t, stored.Artifacts, 1)
		require.Equal(t, a2a.ContentParts{a2a.NewTextPart("Hello"), a2a.NewTextPart(", world")}, stored.Artifacts[0].Parts)
	})

	t.Run("Given a streamed artifact, when the runtime replaces it without appending, assert that the stored artifact holds only the replacement", func(t *testing.T) {
		fixture := newArtifactUpdateFixture(t)
		streamed := fixture.WhenRuntimeSaves(fixture.version, fixture.artifact("answer", false, "Hel"))

		fixture.WhenRuntimeSaves(streamed, fixture.artifact("answer", false, "Hello, world"))

		stored := fixture.storedTask()
		require.Len(t, stored.Artifacts, 1)
		require.Equal(t, a2a.ContentParts{a2a.NewTextPart("Hello, world")}, stored.Artifacts[0].Parts)
	})

	t.Run("Given a saved artifact update, when the runtime retries it after later updates, assert that it receives the original version and the artifact is not applied twice", func(t *testing.T) {
		fixture := newArtifactUpdateFixture(t)
		created := fixture.artifact("answer", false, "Hello")
		first, err := fixture.client.UpdateSessionTaskArtifact(t.Context(), fixture.session.Id, fixture.version, taskMutationHash("create"), created, "")
		require.NoError(t, err)
		fixture.WhenRuntimeSaves(first, fixture.artifact("answer", true, ", world"))

		replayed, err := fixture.client.UpdateSessionTaskArtifact(t.Context(), fixture.session.Id, fixture.version, taskMutationHash("create"), created, "")

		require.NoError(t, err)
		require.Equal(t, first, replayed)
		require.Len(t, fixture.storedTask().Artifacts[0].Parts, 2)
	})

	t.Run("Given a saved artifact update, when the runtime saves a different update at the same version, assert that it conflicts", func(t *testing.T) {
		fixture := newArtifactUpdateFixture(t)
		fixture.WhenRuntimeSaves(fixture.version, fixture.artifact("answer", false, "Hello"))

		_, err := fixture.client.UpdateSessionTaskArtifact(t.Context(), fixture.session.Id, fixture.version, taskMutationHash("other"), fixture.artifact("answer", false, "Goodbye"), "")

		require.ErrorIs(t, err, ErrConflict)
	})

	t.Run("Given a working task, when the runtime appends to an artifact that was never stored, assert that the update is rejected and nothing is stored", func(t *testing.T) {
		fixture := newArtifactUpdateFixture(t)

		_, err := fixture.client.UpdateSessionTaskArtifact(t.Context(), fixture.session.Id, fixture.version, taskMutationHash("append"), fixture.artifact("missing", true, "words"), "")

		require.ErrorIs(t, err, ErrFailedPrecondition)
		stored, version := fixture.storedTaskAndVersion()
		require.Equal(t, fixture.version, version)
		require.Empty(t, stored.Artifacts)
	})

	t.Run("Given a working task, when the runtime saves an artifact update addressed to another context, assert that the update is rejected", func(t *testing.T) {
		fixture := newArtifactUpdateFixture(t)
		update := fixture.artifact("answer", false, "Hello")
		update.ContextID = uuid.NewString()

		_, err := fixture.client.UpdateSessionTaskArtifact(t.Context(), fixture.session.Id, fixture.version, taskMutationHash("scope"), update, "")

		require.ErrorIs(t, err, ErrFailedPrecondition)
		require.Empty(t, fixture.storedTask().Artifacts)
	})

	t.Run("Given a completed task, when the runtime saves an artifact update, assert that the update is rejected", func(t *testing.T) {
		fixture := newArtifactUpdateFixture(t)
		completed := fixture.storedTask()
		completed.Status = a2a.TaskStatus{State: a2a.TaskStateCompleted}
		version, err := fixture.client.UpdateSessionTask(t.Context(), fixture.session.Id, fixture.version, taskMutationHash("done"), completed, completed, "")
		require.NoError(t, err)

		_, err = fixture.client.UpdateSessionTaskArtifact(t.Context(), fixture.session.Id, version, taskMutationHash("late"), fixture.artifact("answer", false, "Hello"), "")

		require.ErrorIs(t, err, ErrFailedPrecondition)
		require.Empty(t, fixture.storedTask().Artifacts)
	})

	t.Run("Given artifacts saved without the task, when the runtime then completes the task with its own copy, assert that the store accepts it as the same task", func(t *testing.T) {
		fixture := newArtifactUpdateFixture(t)
		created := fixture.WhenRuntimeSaves(fixture.version, fixture.artifact("answer", false, "Hello"))
		appended := fixture.WhenRuntimeSaves(created, fixture.artifact("answer", true, ", world"))
		completed := fixture.storedTask()
		done := a2a.NewStatusUpdateEvent(completed, a2a.TaskStateCompleted, nil)
		completed.Status = done.Status

		_, err := fixture.client.UpdateSessionTask(t.Context(), fixture.session.Id, appended, taskMutationHash("done"), completed, done, "")

		require.NoError(t, err)
	})
}

// A streamed chunk is stored as its event alone. These cover what the store
// owes callers while the stored task is behind its events.
func TestStreamedArtifactsAreAppliedWhenTheTaskIsReadOrSaved(t *testing.T) {
	hello := a2a.ContentParts{a2a.NewTextPart("Hello"), a2a.NewTextPart(", world")}

	t.Run("Given a streamed artifact, when callers read the task, assert that every read returns the artifact although the stored task was not rewritten", func(t *testing.T) {
		fixture := newArtifactUpdateFixture(t)
		before := fixture.storedRow()

		fixture.GivenStreamedArtifact()

		after := fixture.storedRow()
		require.Equal(t, before.Data, after.Data, "a chunk must not rewrite the task")
		require.Len(t, after.Pending, 2)
		public, err := fixture.client.GetSessionTask(t.Context(), fixture.session.Id, string(fixture.taskID), nil)
		require.NoError(t, err)
		require.Equal(t, hello, public.Artifacts[0].Parts)
		listed, _, err := fixture.client.ListSessionTasks(t.Context(), fixture.session.Id, "", "", nil, 10, nil)
		require.NoError(t, err)
		require.Equal(t, hello, listed[0].Artifacts[0].Parts)
		agentTasks, _, err := fixture.client.ListAgentTasks(t.Context(), []string{fixture.session.Id}, "", "", nil, 10, nil)
		require.NoError(t, err)
		require.Equal(t, hello, agentTasks[0].Artifacts[0].Parts)
		require.Equal(t, hello, fixture.storedTask().Artifacts[0].Parts)
	})

	t.Run("Given a streamed artifact, when the runtime saves a status update and streams again, assert that the stored task holds the artifact and later chunks extend it", func(t *testing.T) {
		fixture := newArtifactUpdateFixture(t)
		streamed := fixture.GivenStreamedArtifact()
		task := fixture.storedTask()
		progress := a2a.NewStatusUpdateEvent(task, a2a.TaskStateWorking, a2a.NewMessage(a2a.MessageRoleAgent, a2a.NewTextPart("Still working")))
		task.Status = progress.Status

		version, err := fixture.client.UpdateSessionTask(t.Context(), fixture.session.Id, streamed, taskMutationHash("progress"), task, progress, "")
		require.NoError(t, err)

		row := fixture.storedRow()
		require.Empty(t, row.Pending)
		saved, err := unmarshalSessionTask(row.Data)
		require.NoError(t, err)
		require.Equal(t, hello, saved.Artifacts[0].Parts)
		fixture.WhenRuntimeSaves(version, fixture.artifact("answer", true, "!"))
		require.Equal(t, append(hello, a2a.NewTextPart("!")), fixture.storedTask().Artifacts[0].Parts)
	})

	t.Run("Given a streamed artifact, when the runtime appends to an artifact the task does not have, assert that the update is rejected", func(t *testing.T) {
		fixture := newArtifactUpdateFixture(t)
		streamed := fixture.GivenStreamedArtifact()

		_, err := fixture.client.UpdateSessionTaskArtifact(t.Context(), fixture.session.Id, streamed, taskMutationHash("append"), fixture.artifact("missing", true, "words"), "")

		require.ErrorIs(t, err, ErrFailedPrecondition)
		require.Len(t, fixture.storedTask().Artifacts, 1)
	})

	t.Run("Given a streamed artifact, when the runtime completes and settles the task, assert that the published task is completed and holds the artifact", func(t *testing.T) {
		fixture := newArtifactUpdateFixture(t)
		streamed := fixture.GivenStreamedArtifact()
		task := fixture.storedTask()
		done := a2a.NewStatusUpdateEvent(task, a2a.TaskStateCompleted, nil)
		task.Status = done.Status
		version, err := fixture.client.UpdateSessionTask(t.Context(), fixture.session.Id, streamed, taskMutationHash("done"), task, done, "")
		require.NoError(t, err)
		require.Equal(t, hello, fixture.storedTask().Artifacts[0].Parts, "the runtime reads its own unsettled result")

		_, err = fixture.client.SettleSessionTask(t.Context(), fixture.session.Id, string(fixture.taskID), version)
		require.NoError(t, err)

		published, err := fixture.client.GetSettledSessionTask(t.Context(), fixture.session.Id, string(fixture.taskID), nil)
		require.NoError(t, err)
		require.Equal(t, a2a.TaskStateCompleted, published.Status.State)
		require.Equal(t, hello, published.Artifacts[0].Parts)
		require.Empty(t, fixture.storedRow().Pending)
	})

	t.Run("Given a streamed artifact, when the session is deleted during the turn, assert that the canceled task keeps the artifact", func(t *testing.T) {
		fixture := newArtifactUpdateFixture(t)
		fixture.GivenStreamedArtifact()
		historyID := mustHistoryID(t, fixture.client, fixture.session.Id)

		operation, err := fixture.client.BeginSessionOperation(t.Context(), fixture.session.Id, apiv1.RuntimeOperation_RUNTIME_OPERATION_DELETE, true)
		require.NoError(t, err)
		finishAdmittedDeletion(t, fixture.client, operation)

		row, err := readSessionTask(t.Context(), fixture.client.db, historyID, string(fixture.taskID))
		require.NoError(t, err)
		canceled, err := currentSessionTask(row.Data, row.Pending)
		require.NoError(t, err)
		require.Equal(t, a2a.TaskStateCanceled, canceled.Status.State)
		require.Equal(t, hello, canceled.Artifacts[0].Parts)
	})

	t.Run("Given a streamed artifact, when the runtime crashes during the turn, assert that the failed task keeps the artifact", func(t *testing.T) {
		fixture := newArtifactUpdateFixture(t)
		fixture.GivenStreamedArtifact()

		_, err := fixture.client.BeginCrashedSessionRecovery(t.Context(), observedGeneration(t, fixture.client, fixture.session.Id, "actor-"+fixture.session.Id), SessionTaskSnapshot{})
		require.NoError(t, err)

		failed, err := fixture.client.GetSessionTask(t.Context(), fixture.session.Id, string(fixture.taskID), nil)
		require.NoError(t, err)
		require.Equal(t, a2a.TaskStateFailed, failed.Status.State)
		require.Equal(t, hello, failed.Artifacts[0].Parts)
	})
}

type artifactUpdateFixture struct {
	t       *testing.T
	client  *Client
	session *apiv1.Session
	taskID  a2a.TaskID
	// version is the task's version once it is working.
	version int64
}

// newArtifactUpdateFixture stores a task that has resumed work, which is when a
// runtime streams artifacts.
func newArtifactUpdateFixture(t *testing.T) *artifactUpdateFixture {
	t.Helper()
	client := NewClient(setupTestDB(t), "public")
	sessionFixture(t, client, t.Context(), "team-a", "revision", "assistant", "kagent")
	session, waiting := waitingTaskFixture(t, client)
	reply := a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("PostgreSQL"))
	reply.TaskID, reply.ContextID = waiting.ID, waiting.ContextID
	_, version := resumeRuntimeTask(t, client, session.Id, reply)
	return &artifactUpdateFixture{t: t, client: client, session: session, taskID: waiting.ID, version: version}
}

func (f *artifactUpdateFixture) artifact(id a2a.ArtifactID, appendParts bool, text string) *a2a.TaskArtifactUpdateEvent {
	return &a2a.TaskArtifactUpdateEvent{
		TaskID: f.taskID, ContextID: f.session.ContextId, Append: appendParts,
		Artifact: &a2a.Artifact{ID: id, Parts: a2a.ContentParts{a2a.NewTextPart(text)}},
	}
}

// WhenRuntimeSaves saves an artifact update at the given version without the
// task and returns the new version.
func (f *artifactUpdateFixture) WhenRuntimeSaves(version int64, update *a2a.TaskArtifactUpdateEvent) int64 {
	f.t.Helper()
	next, err := f.client.UpdateSessionTaskArtifact(f.t.Context(), f.session.Id, version, taskMutationHash(uuid.NewString()), update, "")
	require.NoError(f.t, err)
	return next
}

// GivenStreamedArtifact streams "Hello" and ", world" into one artifact without
// the task and returns the version after the last chunk.
func (f *artifactUpdateFixture) GivenStreamedArtifact() int64 {
	f.t.Helper()
	created := f.WhenRuntimeSaves(f.version, f.artifact("answer", false, "Hello"))
	return f.WhenRuntimeSaves(created, f.artifact("answer", true, ", world"))
}

// storedRow returns the task as stored, before pending artifact updates are applied.
func (f *artifactUpdateFixture) storedRow() sessionTaskRow {
	f.t.Helper()
	row, err := readSessionTask(f.t.Context(), f.client.db, mustHistoryID(f.t, f.client, f.session.Id), string(f.taskID))
	require.NoError(f.t, err)
	return row
}

func (f *artifactUpdateFixture) storedTask() *a2a.Task {
	f.t.Helper()
	task, _ := f.storedTaskAndVersion()
	return task
}

func (f *artifactUpdateFixture) storedTaskAndVersion() (*a2a.Task, int64) {
	f.t.Helper()
	task, version, err := f.client.GetVersionedSessionTask(f.t.Context(), f.session.Id, string(f.taskID))
	require.NoError(f.t, err)
	return task, version
}

func TestCurrentTaskRejectsEventsThatSaveTheTask(t *testing.T) {
	t.Run("Given a stored task followed by a status update, when the current task is computed, assert that it is rejected rather than applied without its status", func(t *testing.T) {
		task := newSessionTask(uuid.NewString(), "initial")
		wire, err := pbconv.ToProtoTask(task)
		require.NoError(t, err)
		data, err := proto.Marshal(wire)
		require.NoError(t, err)
		status, err := pbconv.ToProtoStreamResponse(a2a.NewStatusUpdateEvent(task, a2a.TaskStateCompleted, nil))
		require.NoError(t, err)
		event, err := proto.Marshal(status)
		require.NoError(t, err)

		_, err = currentTask(data, [][]byte{event})

		require.ErrorContains(t, err, "not its artifact update")
	})
}
