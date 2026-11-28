package taskstore

import (
	"context"
	"fmt"
	"iter"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2aevent"
	a2apb "github.com/a2aproject/a2a-go/v2/a2apb/v1"
	"github.com/a2aproject/a2a-go/v2/a2apb/v1/pbconv"
	"github.com/a2aproject/a2a-go/v2/a2asrv"
	sdktaskstore "github.com/a2aproject/a2a-go/v2/a2asrv/taskstore"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/proto"

	"github.com/kagent-dev/kagent/go/adk/pkg/controllerclient"
	runtimev1 "github.com/kagent-dev/kagent/go/api/gen/kagent/runtime/v1"
)

// controllerTasks stands in for the controller's TaskStore. Like
// database.UpdateSessionTask it fences every write on the version the runtime
// read, and accepts an update only if its event, applied to the stored task,
// gives exactly the task it carries. Versions advance by more than one, as the
// controller's shared event sequence does.
type controllerTasks struct {
	runtimev1.UnimplementedTaskStoreServiceServer

	mu       sync.Mutex
	sequence int64
	tasks    map[string]*runtimev1.StoredTask
	updates  []*runtimev1.TaskStoreServiceUpdateTaskRequest
	// reject returns an error for the update with this index, if set.
	reject func(index int, update *runtimev1.TaskStoreServiceUpdateTaskRequest) error
	wrote  chan struct{}
}

func newControllerTasks() *controllerTasks {
	return &controllerTasks{tasks: map[string]*runtimev1.StoredTask{}, wrote: make(chan struct{}, 1024)}
}

func (c *controllerTasks) commit(task *a2apb.Task) int64 {
	c.sequence += 3
	stored := proto.Clone(task).(*a2apb.Task)
	c.tasks[task.Id] = &runtimev1.StoredTask{Task: stored, Version: c.sequence}
	return c.sequence
}

func (c *controllerTasks) CreateTask(_ context.Context, request *runtimev1.TaskStoreServiceCreateTaskRequest) (*runtimev1.TaskStoreServiceCreateTaskResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.tasks[request.Task.Id]; ok {
		return nil, status.Error(codes.AlreadyExists, "task exists")
	}
	return &runtimev1.TaskStoreServiceCreateTaskResponse{Version: c.commit(request.Task)}, nil
}

func (c *controllerTasks) UpdateTask(_ context.Context, request *runtimev1.TaskStoreServiceUpdateTaskRequest) (*runtimev1.TaskStoreServiceUpdateTaskResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	index := len(c.updates)
	c.updates = append(c.updates, proto.Clone(request).(*runtimev1.TaskStoreServiceUpdateTaskRequest))
	defer func() { c.wrote <- struct{}{} }()
	if c.reject != nil {
		if err := c.reject(index, request); err != nil {
			return nil, err
		}
	}
	stored, ok := c.tasks[request.Task.Id]
	if !ok {
		return nil, status.Error(codes.NotFound, "no task")
	}
	if request.ExpectedVersion != stored.Version {
		return nil, status.Errorf(codes.Aborted, "expected version %d, stored %d", request.ExpectedVersion, stored.Version)
	}
	if err := sameEffect(stored.Task, request.Task, request.Event); err != nil {
		return nil, status.Error(codes.FailedPrecondition, err.Error())
	}
	return &runtimev1.TaskStoreServiceUpdateTaskResponse{Version: c.commit(request.Task)}, nil
}

func (c *controllerTasks) GetTask(_ context.Context, request *runtimev1.TaskStoreServiceGetTaskRequest) (*runtimev1.TaskStoreServiceGetTaskResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	stored, ok := c.tasks[request.TaskId]
	if !ok {
		return nil, status.Error(codes.NotFound, "no task")
	}
	return &runtimev1.TaskStoreServiceGetTaskResponse{Stored: proto.Clone(stored).(*runtimev1.StoredTask)}, nil
}

func (c *controllerTasks) ListTasks(context.Context, *runtimev1.TaskStoreServiceListTasksRequest) (*runtimev1.TaskStoreServiceListTasksResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	result := &a2apb.ListTasksResponse{}
	for _, stored := range c.tasks {
		result.Tasks = append(result.Tasks, proto.Clone(stored.Task).(*a2apb.Task))
	}
	return &runtimev1.TaskStoreServiceListTasksResponse{Result: result}, nil
}

func (c *controllerTasks) SettleTask(context.Context, *runtimev1.TaskStoreServiceSettleTaskRequest) (*runtimev1.TaskStoreServiceSettleTaskResponse, error) {
	return &runtimev1.TaskStoreServiceSettleTaskResponse{}, nil
}

// bump writes the task as another writer would, without the runtime.
func (c *controllerTasks) bump(id string) int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.commit(c.tasks[id].Task)
}

func (c *controllerTasks) stored(t *testing.T, id a2a.TaskID) (*a2a.Task, int64) {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	stored := c.tasks[string(id)]
	require.NotNil(t, stored)
	task, err := pbconv.FromProtoTask(stored.Task)
	require.NoError(t, err)
	return task, stored.Version
}

func (c *controllerTasks) writes() []*runtimev1.TaskStoreServiceUpdateTaskRequest {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]*runtimev1.TaskStoreServiceUpdateTaskRequest(nil), c.updates...)
}

// sameEffect applies the update's event to the stored task with the SDK's own
// rules and compares the result with the task the update carries.
func sameEffect(stored, next *a2apb.Task, wire *a2apb.StreamResponse) error {
	base, err := pbconv.FromProtoTask(stored)
	if err != nil {
		return err
	}
	event, err := pbconv.FromProtoStreamResponse(wire)
	if err != nil {
		return err
	}
	var applied *a2a.Task
	switch event := event.(type) {
	case *a2a.TaskArtifactUpdateEvent:
		applied, err = a2aevent.ApplyArtifactUpdate(base, event)
	case *a2a.TaskStatusUpdateEvent:
		applied, err = a2aevent.ApplyStatusUpdate(base, event)
	case *a2a.Task:
		applied = event
	case *a2a.Message:
		applied = base
	default:
		return fmt.Errorf("unexpected event %T", event)
	}
	if err != nil {
		return err
	}
	want, err := pbconv.ToProtoTask(applied)
	if err != nil {
		return err
	}
	got := proto.Clone(next).(*a2apb.Task)
	want.History, got.History = nil, nil
	if !proto.Equal(want, got) {
		return fmt.Errorf("task projection does not match event")
	}
	return nil
}

func newCoalescingStore(t *testing.T, api *controllerTasks, interval time.Duration, events int) *Store {
	t.Helper()
	listener := bufconn.Listen(1 << 20)
	server := grpc.NewServer()
	runtimev1.RegisterTaskStoreServiceServer(server, api)
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
	client, err := controllerclient.New(controllerclient.Config{
		APIURL: "http://api.test", DialOptions: []grpc.DialOption{
			grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return listener.DialContext(ctx) }),
		},
	})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, client.Close()) })
	identity := filepath.Join(t.TempDir(), "name")
	require.NoError(t, os.WriteFile(identity, []byte("session-"+uuid.NewString()), 0o600))
	return NewWithFlush(client, identity, interval, events)
}

// streamingTurn emits what the Claude harness emits for a streamed answer with
// one tool call between two text runs: a working status, text deltas into one
// artifact, a tool artifact, more text, then completion. pause, if set, stops
// the turn after the given number of deltas until it is closed.
type streamingTurn struct {
	first, second int
	pauseAfter    int
	pause         chan struct{}
	paused        chan struct{}
}

func delta(i int) string { return fmt.Sprintf("d%03d ", i) }

func (s streamingTurn) execute(_ context.Context, input *a2asrv.ExecutorContext) iter.Seq2[a2a.Event, error] {
	return func(yield func(a2a.Event, error) bool) {
		if !yield(a2a.NewStatusUpdateEvent(input, a2a.TaskStateWorking, nil), nil) {
			return
		}
		emitted := 0
		run := func(count int) bool {
			var artifact a2a.ArtifactID
			for range count {
				var event *a2a.TaskArtifactUpdateEvent
				if artifact == "" {
					event = a2a.NewArtifactEvent(input, a2a.NewTextPart(delta(emitted)))
					event.Artifact.Metadata = map[string]any{"position": fmt.Sprint(emitted)}
					artifact = event.Artifact.ID
				} else {
					event = a2a.NewArtifactUpdateEvent(input, artifact, a2a.NewTextPart(delta(emitted)))
				}
				if !yield(event, nil) {
					return false
				}
				emitted++
				if s.pause != nil && emitted == s.pauseAfter {
					close(s.paused)
					<-s.pause
				}
			}
			return true
		}
		if !run(s.first) {
			return
		}
		tool := a2a.NewArtifactEvent(input, a2a.NewDataPart(map[string]any{"tool": "Read"}))
		tool.LastChunk = true
		if !yield(tool, nil) || !run(s.second) {
			return
		}
		yield(a2a.NewStatusUpdateEvent(input, a2a.TaskStateCompleted, nil), nil)
	}
}

func newStreamingHandler(store *Store, turn streamingTurn) a2asrv.RequestHandler {
	wrapper := store.WrapExecutor(a2asrv.AgentExecutorFunc(turn.execute), "", nil)
	return a2asrv.NewHandler(wrapper, a2asrv.WithTaskStore(store), a2asrv.WithCallInterceptors(wrapper))
}

// artifactText folds artifact events into the text of each artifact, in the
// order a client renders them.
func artifactText(task *a2a.Task, events []a2a.Event) map[a2a.ArtifactID]string {
	text := map[a2a.ArtifactID]string{}
	if task != nil {
		for _, artifact := range task.Artifacts {
			for _, part := range artifact.Parts {
				if value, ok := part.Content.(a2a.Text); ok {
					text[artifact.ID] += string(value)
				}
			}
		}
	}
	for _, event := range events {
		update, ok := event.(*a2a.TaskArtifactUpdateEvent)
		if !ok {
			continue
		}
		if !update.Append {
			text[update.Artifact.ID] = ""
		}
		for _, part := range update.Artifact.Parts {
			if value, ok := part.Content.(a2a.Text); ok {
				text[update.Artifact.ID] += string(value)
			}
		}
	}
	return text
}

func storedText(task *a2a.Task) string {
	var text strings.Builder
	for _, artifact := range task.Artifacts {
		for _, part := range artifact.Parts {
			if value, ok := part.Content.(a2a.Text); ok {
				text.WriteString(string(value))
			}
		}
	}
	return text.String()
}

func expectedText(count int) string {
	var text strings.Builder
	for i := range count {
		text.WriteString(delta(i))
	}
	return text.String()
}

// A streamed turn reaches its caller event by event while the controller
// receives a few combined writes, each accepted by the controller's own
// consistency check, and ends with the same task the caller saw.
func TestStreamedTurnWritesCombinedUpdates(t *testing.T) {
	api := newControllerTasks()
	// The interval never ends here, so the write count is deterministic.
	store := newCoalescingStore(t, api, time.Hour, 64)
	turn := streamingTurn{first: 200, second: 100}
	handler := newStreamingHandler(store, turn)

	var events []a2a.Event
	var final *a2a.Task
	for event, err := range handler.SendStreamingMessage(t.Context(), &a2a.SendMessageRequest{
		Message: a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("stream")),
	}) {
		require.NoError(t, err)
		events = append(events, event)
		if task, ok := event.(*a2a.Task); ok {
			final = task
		}
	}
	artifacts := 0
	for _, event := range events {
		if _, ok := event.(*a2a.TaskArtifactUpdateEvent); ok {
			artifacts++
		}
	}
	require.Equal(t, turn.first+1+turn.second, artifacts, "the caller must see every streamed update")
	last, ok := events[len(events)-1].(*a2a.TaskStatusUpdateEvent)
	require.True(t, ok)
	require.Equal(t, a2a.TaskStateCompleted, last.Status.State)

	stored, _ := api.stored(t, last.TaskID)
	require.Equal(t, a2a.TaskStateCompleted, stored.Status.State)
	require.Equal(t, expectedText(turn.first+turn.second), storedText(stored), "the controller must hold every delta in order")
	require.Len(t, stored.Artifacts, 3)
	require.Equal(t, map[string]any{"position": "0"}, stored.Artifacts[0].Metadata)
	text := artifactText(final, events)
	for _, artifact := range stored.Artifacts {
		if _, ok := artifact.Parts[0].Content.(a2a.Text); ok {
			require.Equal(t, text[artifact.ID], storedText(&a2a.Task{Artifacts: []*a2a.Artifact{artifact}}))
		}
	}

	// working; 200 deltas: three full windows of 64 and 8 written when the
	// tool artifact starts; the tool artifact when the next text starts; 100
	// deltas: one full window and 36 written before completion; completion.
	writes := api.writes()
	require.Len(t, writes, 9, "a write per window, not per delta (%d deltas)", artifacts)
	for _, write := range writes[1:8] {
		require.NotNil(t, write.Event.GetArtifactUpdate())
	}
	require.Equal(t, a2apb.TaskState_TASK_STATE_COMPLETED, writes[8].Task.Status.State)
}

// A window is written when its interval ends, though no further update comes.
func TestStalledStreamIsWrittenWhenItsIntervalEnds(t *testing.T) {
	api := newControllerTasks()
	interval := 50 * time.Millisecond
	store := newCoalescingStore(t, api, interval, 64)
	turn := streamingTurn{first: 5, second: 0, pauseAfter: 5, pause: make(chan struct{}), paused: make(chan struct{})}
	handler := newStreamingHandler(store, turn)
	done := make(chan error, 1)
	go func() {
		for _, err := range handler.SendStreamingMessage(t.Context(), &a2a.SendMessageRequest{
			Message: a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("stall")),
		}) {
			if err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	receive(t, turn.paused)
	paused := time.Now()
	require.Eventually(t, func() bool { return len(api.writes()) == 2 }, 5*time.Second, 5*time.Millisecond,
		"the working status and one window")
	require.Less(t, time.Since(paused), interval+time.Second)
	window := api.writes()[1]
	require.Len(t, window.Task.Artifacts[0].Parts, 5)
	require.Len(t, window.Event.GetArtifactUpdate().Artifact.Parts, 5)
	close(turn.pause)
	require.NoError(t, receive(t, done))
}

// A subscriber that attaches mid-stream gets a snapshot with every update
// acknowledged so far and then exactly the updates after it.
func TestSubscriptionSnapshotIncludesBufferedUpdates(t *testing.T) {
	api := newControllerTasks()
	store := newCoalescingStore(t, api, time.Hour, 64)
	turn := streamingTurn{first: 30, second: 20, pauseAfter: 10, pause: make(chan struct{}), paused: make(chan struct{})}
	handler := newStreamingHandler(store, turn)

	stream := make(chan a2a.Event, 128)
	go func() {
		defer close(stream)
		for event, err := range handler.SendStreamingMessage(t.Context(), &a2a.SendMessageRequest{
			Message: a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("subscribe")),
		}) {
			if err != nil {
				t.Errorf("stream: %v", err)
				return
			}
			stream <- event
		}
	}()
	// The SDK emits an event only after the store acknowledged it, so once
	// the caller has ten deltas the store holds all of them.
	var events []a2a.Event
	for deltas := 0; deltas < turn.pauseAfter; {
		event := receive(t, stream)
		events = append(events, event)
		if _, ok := event.(*a2a.TaskArtifactUpdateEvent); ok {
			deltas++
		}
	}
	id := events[0].TaskInfo().TaskID
	receive(t, turn.paused)
	require.Len(t, api.writes(), 1, "only the working status is written; ten deltas are buffered")

	var snapshot *a2a.Task
	var later []a2a.Event
	subscribed := make(chan struct{})
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		for event, err := range handler.SubscribeToTask(t.Context(), &a2a.SubscribeToTaskRequest{ID: id}) {
			if err != nil {
				t.Errorf("subscription: %v", err)
				return
			}
			if snapshot == nil {
				snapshot = event.(*a2a.Task)
				close(subscribed)
				continue
			}
			later = append(later, event)
		}
	}()
	receive(t, subscribed)
	require.Equal(t, expectedText(10), storedText(snapshot), "the snapshot must include the buffered deltas")
	close(turn.pause)
	for event := range stream {
		events = append(events, event)
	}
	receive(t, finished)

	total := turn.first + turn.second
	text := artifactText(snapshot, later)
	var got strings.Builder
	for _, artifact := range events {
		if update, ok := artifact.(*a2a.TaskArtifactUpdateEvent); ok && !update.Append {
			got.WriteString(text[update.Artifact.ID])
		}
	}
	require.Equal(t, expectedText(total), got.String(), "snapshot and later events must give every delta once")
	stored, _ := api.stored(t, id)
	require.Equal(t, expectedText(total), storedText(stored))
}

func testExecution(t *testing.T) (context.Context, *execution) {
	state := &execution{ready: make(chan struct{})}
	return context.WithValue(t.Context(), executionKey{}, state), state
}

func textUpdate(task *a2a.Task, event *a2a.TaskArtifactUpdateEvent) *a2a.Task {
	next, err := a2aevent.ApplyArtifactUpdate(task, event)
	if err != nil {
		panic(err)
	}
	return next
}

// Versions the SDK sees increase with every acknowledged update, and a read
// returns the version of the last update it includes.
func TestLocalVersionsIncreaseAcrossWritesAndReads(t *testing.T) {
	api := newControllerTasks()
	store := newCoalescingStore(t, api, time.Hour, 3)
	ctx, _ := testExecution(t)
	task := &a2a.Task{ID: "task", ContextID: "conversation", Status: a2a.TaskStatus{State: a2a.TaskStateWorking}}
	version, err := store.Create(ctx, task)
	require.NoError(t, err)
	seen := []sdktaskstore.TaskVersion{version}
	first := a2a.NewArtifactEvent(task, a2a.NewTextPart("a"))
	for i := range 7 {
		event := first
		if i > 0 {
			event = a2a.NewArtifactUpdateEvent(task, first.Artifact.ID, a2a.NewTextPart("a"))
		}
		task = textUpdate(task, event)
		version, err = store.Update(ctx, &sdktaskstore.UpdateRequest{Task: task, Event: event, PrevVersion: version})
		require.NoError(t, err)
		seen = append(seen, version)
	}
	// Seven deltas with three per window: two full windows were written.
	require.Len(t, api.writes(), 2)
	stored, err := store.Get(ctx, task.ID)
	require.NoError(t, err)
	require.Len(t, api.writes(), 3, "a read writes the open window first")
	require.Equal(t, version, stored.Version, "a read after the last update returns its version")
	require.Len(t, stored.Task.Artifacts[0].Parts, 7)
	for i := 1; i < len(seen); i++ {
		require.Greater(t, seen[i], seen[i-1])
	}

	// Another writer changes the task: an update based on the older read is a
	// conflict, and a new read continues after both.
	api.bump(string(task.ID))
	reread, err := store.Get(ctx, task.ID)
	require.NoError(t, err)
	require.Greater(t, reread.Version, version)
	_, err = store.Update(ctx, &sdktaskstore.UpdateRequest{Task: task, PrevVersion: version,
		Event: a2a.NewArtifactUpdateEvent(task, first.Artifact.ID, a2a.NewTextPart("b"))})
	require.ErrorIs(t, err, sdktaskstore.ErrConcurrentModification)
	completed := a2a.NewStatusUpdateEvent(reread.Task, a2a.TaskStateCompleted, nil)
	done, err := a2aevent.ApplyStatusUpdate(reread.Task, completed)
	require.NoError(t, err)
	finished, err := store.Update(ctx, &sdktaskstore.UpdateRequest{Task: done, PrevVersion: reread.Version, Event: completed})
	require.NoError(t, err)
	require.Greater(t, finished, reread.Version)
	_, committed := api.stored(t, task.ID)
	require.Equal(t, committed, int64(finished)>>versionShift)
}

// A window the controller rejects fails the execution that buffered it, as a
// rejected save of each update would.
func TestRejectedWindowFailsTheExecution(t *testing.T) {
	api := newControllerTasks()
	api.reject = func(index int, _ *runtimev1.TaskStoreServiceUpdateTaskRequest) error {
		return status.Error(codes.Aborted, "task changed")
	}
	store := newCoalescingStore(t, api, time.Hour, 2)
	ctx, state := testExecution(t)
	task := &a2a.Task{ID: "task", ContextID: "conversation", Status: a2a.TaskStatus{State: a2a.TaskStateWorking}}
	version, err := store.Create(ctx, task)
	require.NoError(t, err)
	first := a2a.NewArtifactEvent(task, a2a.NewTextPart("a"))
	task = textUpdate(task, first)
	version, err = store.Update(ctx, &sdktaskstore.UpdateRequest{Task: task, Event: first, PrevVersion: version})
	require.NoError(t, err, "the first delta is buffered")
	second := a2a.NewArtifactUpdateEvent(task, first.Artifact.ID, a2a.NewTextPart("b"))
	_, err = store.Update(ctx, &sdktaskstore.UpdateRequest{Task: textUpdate(task, second), Event: second, PrevVersion: version})
	require.ErrorIs(t, err, sdktaskstore.ErrConcurrentModification, "the full window is written and rejected")
	require.True(t, state.failed.Load())
	require.True(t, executionFailed(ctx))
}

// Cleanup writes what an execution that stopped without a boundary buffered.
func TestCleanupWritesBufferedUpdates(t *testing.T) {
	api := newControllerTasks()
	store := newCoalescingStore(t, api, time.Hour, 64)
	wrapper := store.WrapExecutor(a2asrv.AgentExecutorFunc(nil), "", nil)
	ctx, _ := testExecution(t)
	task := &a2a.Task{ID: "task", ContextID: "conversation", Status: a2a.TaskStatus{State: a2a.TaskStateWorking}}
	version, err := store.Create(ctx, task)
	require.NoError(t, err)
	wrapper.track(ctx, task.ID)
	event := a2a.NewArtifactEvent(task, a2a.NewTextPart("partial"))
	task = textUpdate(task, event)
	_, err = store.Update(ctx, &sdktaskstore.UpdateRequest{Task: task, Event: event, PrevVersion: version})
	require.NoError(t, err)
	require.Empty(t, api.writes())
	wrapper.Cleanup(ctx, &a2asrv.ExecutorContext{TaskID: task.ID}, nil, context.Canceled)
	require.Len(t, api.writes(), 1)
	stored, _ := api.stored(t, task.ID)
	require.Equal(t, "partial", storedText(stored))
	store.mu.Lock()
	defer store.mu.Unlock()
	require.Empty(t, store.tasks, "cleanup forgets the task's versions")
}

// Combined updates have the effect of the updates applied one by one.
func TestCoalesceArtifactUpdatesKeepsTheirEffect(t *testing.T) {
	base := &a2a.Task{ID: "task", ContextID: "conversation", Status: a2a.TaskStatus{State: a2a.TaskStateWorking},
		Artifacts: []*a2a.Artifact{{ID: "old", Parts: a2a.ContentParts{a2a.NewTextPart("x")}}}}
	text := a2a.NewArtifactEvent(base, a2a.NewTextPart("a"))
	text.Artifact.Metadata = map[string]any{"position": "1"}
	appendText := func(value string, metadata map[string]any) *a2a.TaskArtifactUpdateEvent {
		event := a2a.NewArtifactUpdateEvent(base, text.Artifact.ID, a2a.NewTextPart(value))
		event.Artifact.Metadata = metadata
		return event
	}
	tool := a2a.NewArtifactEvent(base, a2a.NewDataPart(map[string]any{"tool": "Read"}))
	tool.LastChunk = true
	replace := &a2a.TaskArtifactUpdateEvent{TaskID: base.ID, ContextID: base.ContextID,
		Artifact: &a2a.Artifact{ID: "old", Name: "replaced", Parts: a2a.ContentParts{a2a.NewTextPart("y")}}}
	oldAppend := &a2a.TaskArtifactUpdateEvent{TaskID: base.ID, ContextID: base.ContextID, Append: true,
		Artifact: &a2a.Artifact{ID: "old", Parts: a2a.ContentParts{a2a.NewTextPart("z")}, Metadata: map[string]any{}}}
	events := []*a2a.TaskArtifactUpdateEvent{
		text, appendText("b", nil), appendText("c", map[string]any{"position": "2", "k": "v"}), appendText("d", nil),
		tool, replace, oldAppend, appendText("e", nil),
	}
	original := proto.Clone(mustProtoEvent(t, text)).(*a2apb.StreamResponse)

	sequential := base
	for _, event := range events {
		sequential = textUpdate(sequential, event)
	}
	merged := CoalesceArtifactUpdates(events)
	require.Len(t, merged, 4, "text run, tool, replacement with its append, text append")
	combined := base
	for _, event := range merged {
		combined = textUpdate(combined, event)
	}
	want, err := pbconv.ToProtoTask(sequential)
	require.NoError(t, err)
	got, err := pbconv.ToProtoTask(combined)
	require.NoError(t, err)
	require.True(t, proto.Equal(want, got), "combined updates must give the same task")
	require.Len(t, merged[0].Artifact.Parts, 4)
	require.True(t, proto.Equal(original, mustProtoEvent(t, text)), "the emitted event must not change")
}

func mustProtoEvent(t *testing.T, event a2a.Event) *a2apb.StreamResponse {
	t.Helper()
	wire, err := pbconv.ToProtoStreamResponse(event)
	require.NoError(t, err)
	return wire
}

// Without an interval the store writes every update before acknowledging it,
// with controller versions, as before buffering existed.
func TestZeroIntervalWritesEveryUpdate(t *testing.T) {
	api := newControllerTasks()
	store := newCoalescingStore(t, api, 0, 64)
	ctx, _ := testExecution(t)
	task := &a2a.Task{ID: "task", ContextID: "conversation", Status: a2a.TaskStatus{State: a2a.TaskStateWorking}}
	version, err := store.Create(ctx, task)
	require.NoError(t, err)
	require.Equal(t, sdktaskstore.TaskVersion(3), version)
	first := a2a.NewArtifactEvent(task, a2a.NewTextPart("a"))
	for i := range 3 {
		event := first
		if i > 0 {
			event = a2a.NewArtifactUpdateEvent(task, first.Artifact.ID, a2a.NewTextPart("a"))
		}
		task = textUpdate(task, event)
		version, err = store.Update(ctx, &sdktaskstore.UpdateRequest{Task: task, Event: event, PrevVersion: version})
		require.NoError(t, err)
	}
	require.Len(t, api.writes(), 3)
	require.Equal(t, sdktaskstore.TaskVersion(12), version)
}
