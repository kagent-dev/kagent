package taskstore

import (
	"context"
	"strings"
	"testing"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2apb/v1/pbconv"
	sdktaskstore "github.com/a2aproject/a2a-go/v2/a2asrv/taskstore"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"

	runtimev1 "github.com/kagent-dev/kagent/go/api/gen/kagent/runtime/v1"
)

func TestUpdateSendsOnlyWhatTheControllerCannotDerive(t *testing.T) {
	t.Run("Given a controller that reports incremental artifact saves, when the SDK saves a streamed chunk, assert that the request carries the chunk and not the task", func(t *testing.T) {
		fixture := newUpdateFixture(t)
		task := fixture.GivenTaskCreatedOnController(true)

		request := fixture.WhenSDKSaves(task, chunkOf(task))

		require.Nil(t, request.Task)
		require.Equal(t, "next words", request.Event.GetArtifactUpdate().GetArtifact().GetParts()[0].GetText())
		require.Less(t, proto.Size(request), 1<<10, "a chunk must not cost the size of the task")
	})

	t.Run("Given a controller that does not report incremental artifact saves, when the SDK saves a streamed chunk, assert that the request carries the task", func(t *testing.T) {
		fixture := newUpdateFixture(t)
		task := fixture.GivenTaskCreatedOnController(false)

		request := fixture.WhenSDKSaves(task, chunkOf(task))

		require.Len(t, request.Task.GetArtifacts(), 2)
		require.NotNil(t, request.Event.GetArtifactUpdate())
	})

	t.Run("Given a controller that stops reporting incremental artifact saves, when the SDK saves the chunk after its response, assert that the request carries the task", func(t *testing.T) {
		fixture := newUpdateFixture(t)
		task := fixture.GivenTaskCreatedOnController(true)
		fixture.controller.incrementalArtifactSaves = false
		fixture.WhenSDKSaves(task, chunkOf(task))

		request := fixture.WhenSDKSaves(task, chunkOf(task))

		require.Len(t, request.Task.GetArtifacts(), 2)
	})

	t.Run("Given a controller that starts reporting incremental artifact saves, when the SDK saves the chunk after its response, assert that the request carries the chunk and not the task", func(t *testing.T) {
		fixture := newUpdateFixture(t)
		task := fixture.GivenTaskCreatedOnController(false)
		fixture.controller.incrementalArtifactSaves = true
		_, err := fixture.store.Get(t.Context(), task.ID)
		require.NoError(t, err)

		request := fixture.WhenSDKSaves(task, chunkOf(task))

		require.Nil(t, request.Task)
	})

	t.Run("Given a controller that reports incremental artifact saves, when the SDK saves a status change, assert that the request carries the task", func(t *testing.T) {
		fixture := newUpdateFixture(t)
		task := fixture.GivenTaskCreatedOnController(true)
		task.Status = a2a.TaskStatus{State: a2a.TaskStateCompleted}

		request := fixture.WhenSDKSaves(task, a2a.NewStatusUpdateEvent(task, a2a.TaskStateCompleted, nil))

		require.Equal(t, string(task.ID), request.Task.GetId())
		require.Len(t, request.Task.GetArtifacts(), 2)
		require.NotNil(t, request.Event.GetStatusUpdate())
	})
}

type updateFixture struct {
	t          *testing.T
	controller *readinessServer
	store      *Store
	updates    []*runtimev1.TaskStoreServiceUpdateTaskRequest
}

func newUpdateFixture(t *testing.T) *updateFixture {
	t.Helper()
	fixture := &updateFixture{t: t, controller: &readinessServer{}}
	fixture.store = newReadinessStore(t, fixture.controller, nil, func(ctx context.Context, method string, request, reply any, conn *grpc.ClientConn, invoker grpc.UnaryInvoker, options ...grpc.CallOption) error {
		if update, ok := request.(*runtimev1.TaskStoreServiceUpdateTaskRequest); ok {
			fixture.updates = append(fixture.updates, update)
		}
		return invoker(ctx, method, request, reply, conn, options...)
	})
	return fixture
}

// GivenTaskCreatedOnController creates a working task on a controller that
// reports incremental artifact saves or not. The task's first artifact holds a
// large result and its second is the answer being streamed.
func (f *updateFixture) GivenTaskCreatedOnController(incrementalArtifactSaves bool) *a2a.Task {
	f.t.Helper()
	f.controller.incrementalArtifactSaves = incrementalArtifactSaves
	task := &a2a.Task{
		ID: "task", ContextID: "conversation", Status: a2a.TaskStatus{State: a2a.TaskStateWorking},
		Artifacts: []*a2a.Artifact{
			{ID: "tool-result", Parts: a2a.ContentParts{a2a.NewTextPart(strings.Repeat("x", 1<<20))}},
			{ID: "answer", Parts: a2a.ContentParts{a2a.NewTextPart("first words")}},
		},
	}
	_, err := f.store.Create(f.t.Context(), task)
	require.NoError(f.t, err)
	f.controller.task, err = pbconv.ToProtoTask(task)
	require.NoError(f.t, err)
	return task
}

// chunkOf returns the next streamed chunk of the task's answer.
func chunkOf(task *a2a.Task) *a2a.TaskArtifactUpdateEvent {
	return &a2a.TaskArtifactUpdateEvent{
		TaskID: task.ID, ContextID: task.ContextID, Append: true,
		Artifact: &a2a.Artifact{ID: "answer", Parts: a2a.ContentParts{a2a.NewTextPart("next words")}},
	}
}

// WhenSDKSaves saves one update the way the SDK does and returns the request
// the controller received.
func (f *updateFixture) WhenSDKSaves(task *a2a.Task, event a2a.Event) *runtimev1.TaskStoreServiceUpdateTaskRequest {
	f.t.Helper()
	version, err := f.store.Update(f.t.Context(), &sdktaskstore.UpdateRequest{Task: task, Event: event, PrevVersion: 1})
	require.NoError(f.t, err)
	require.Equal(f.t, sdktaskstore.TaskVersion(2), version)
	return f.updates[len(f.updates)-1]
}
