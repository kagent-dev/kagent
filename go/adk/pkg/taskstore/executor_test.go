package taskstore

import (
	"context"
	"errors"
	"iter"
	"net"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2apb/v1/pbconv"
	"github.com/a2aproject/a2a-go/v2/a2asrv"
	sdktaskstore "github.com/a2aproject/a2a-go/v2/a2asrv/taskstore"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	"github.com/kagent-dev/kagent/go/adk/pkg/controllerclient"
	apia2a "github.com/kagent-dev/kagent/go/api/a2a"
	runtimev1 "github.com/kagent-dev/kagent/go/api/gen/kagent/runtime/v1"
	"github.com/kagent-dev/kagent/go/pkg/tracing"
)

func TestNativeInvocationOutlivesDisconnectDuringInitialSave(t *testing.T) {
	for _, runtime := range []tracing.Runtime{tracing.RuntimeCodex, tracing.RuntimeClaude} {
		t.Run(string(runtime), func(t *testing.T) {
			exporter := tracetest.NewInMemoryExporter()
			provider := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
			t.Cleanup(func() { require.NoError(t, provider.Shutdown(context.Background())) })
			observer, disconnect := context.WithCancel(t.Context())
			defer disconnect()
			ctx, invocation := tracing.StartInvocation(observer, provider.Tracer("test"), "invoke_agent", nil)
			// The SDK retains request values while detaching execution cancellation.
			ctx = context.WithoutCancel(ctx)
			state := &execution{ready: make(chan struct{})}
			ctx = context.WithValue(ctx, executionKey{}, state)
			input := &a2asrv.ExecutorContext{TaskID: "task", ContextID: "conversation"}
			native := a2asrv.AgentExecutorFunc(func(ctx context.Context, input *a2asrv.ExecutorContext) iter.Seq2[a2a.Event, error] {
				return func(yield func(a2a.Event, error) bool) {
					require.Empty(t, exporter.GetSpans(), "native execution must inherit the unfinished invocation")
					require.True(t, tracing.InvocationFromContext(ctx).Adopt())
					ended, err := invocation.End(ctx, tracing.Result{TaskState: string(a2a.TaskStateCompleted)})
					require.NoError(t, err)
					require.True(t, ended)
					yield(a2a.NewStatusUpdateEvent(input, a2a.TaskStateCompleted, nil), nil)
				}
			})
			wrapper := (&Store{}).WrapExecutor(native, runtime, nil)
			initial := true
			for _, err := range wrapper.Execute(ctx, input) {
				require.NoError(t, err)
				if initial {
					initial = false
					// Disconnect before the initial yield even returns, then complete
					// the delayed save. The transport must no longer own this span.
					disconnect()
					ended, err := invocation.EndTransport(ctx, tracing.Result{Disposition: tracing.DispositionAbandoned})
					require.NoError(t, err)
					require.False(t, ended)
					require.Empty(t, exporter.GetSpans())
					recordSave(ctx, &a2a.Task{Status: a2a.TaskStatus{State: a2a.TaskStateSubmitted}}, 1)
				}
			}
			spans := exporter.GetSpans()
			require.Len(t, spans, 1)
			require.Contains(t, spans[0].Attributes, attribute.String(tracing.AttributeTaskID, "task"))
			require.Contains(t, spans[0].Attributes, attribute.String(tracing.AttributeTaskState, string(a2a.TaskStateCompleted)))
		})
	}
}

func TestInvocationOwnershipWhenNativeNeverStarts(t *testing.T) {
	for _, test := range []struct {
		name        string
		runtime     tracing.Runtime
		failed      bool
		canceled    bool
		stopContext bool
		stopYield   bool
		want        tracing.Result
	}{
		{name: "failed initial save", runtime: tracing.RuntimeCodex, failed: true, stopContext: true, want: tracing.Result{Error: "persistence_failure"}},
		{name: "save conflict", runtime: tracing.RuntimeCodex, failed: true, want: tracing.Result{Error: "persistence_failure"}},
		{name: "canceled before native start", runtime: tracing.RuntimeClaude, canceled: true, want: tracing.Result{Disposition: tracing.DispositionCanceled, TaskState: string(a2a.TaskStateCanceled)}},
		{name: "execution context ended", runtime: tracing.RuntimeCodex, stopContext: true, want: tracing.Result{Disposition: tracing.DispositionInterrupted}},
		{name: "initial yield refused", runtime: tracing.RuntimeClaude, stopYield: true, want: tracing.Result{Disposition: tracing.DispositionAbandoned}},
		{name: "ADK retains transport ownership", runtime: tracing.RuntimeADKGo, stopYield: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			exporter := tracetest.NewInMemoryExporter()
			provider := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
			t.Cleanup(func() { require.NoError(t, provider.Shutdown(context.Background())) })
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			ctx, invocation := tracing.StartInvocation(ctx, provider.Tracer("test"), "request", nil)
			state := &execution{ready: make(chan struct{})}
			ctx = context.WithValue(ctx, executionKey{}, state)
			input := &a2asrv.ExecutorContext{TaskID: "task", ContextID: "conversation"}
			native := a2asrv.AgentExecutorFunc(func(context.Context, *a2asrv.ExecutorContext) iter.Seq2[a2a.Event, error] {
				t.Fatal("native execution must not start")
				return nil
			})
			wrapper := (&Store{}).WrapExecutor(native, test.runtime, nil)
			var canceledBoundary bool
			wrapper.Execute(ctx, input)(func(event a2a.Event, err error) bool {
				if update, ok := event.(*a2a.TaskStatusUpdateEvent); ok && update.Status.State == a2a.TaskStateCanceled {
					canceledBoundary = true
					return true
				}
				if err != nil {
					require.ErrorIs(t, err, sdktaskstore.ErrConcurrentModification)
					return false
				}
				if test.failed {
					recordSaveFailure(ctx)
				}
				state.canceled.Store(test.canceled)
				if test.stopContext {
					cancel()
				} else {
					recordSave(ctx, &a2a.Task{Status: a2a.TaskStatus{State: a2a.TaskStateSubmitted}}, 1)
				}
				return !test.stopYield
			})
			require.Equal(t, test.canceled, canceledBoundary)
			if test.runtime == tracing.RuntimeADKGo {
				require.Empty(t, exporter.GetSpans(), "the wrapper must not finish ADK's transport span")
				ended, err := invocation.EndTransport(ctx, tracing.Result{})
				require.NoError(t, err)
				require.True(t, ended, "the wrapper must not adopt ADK's transport span")
			} else {
				ended, err := invocation.EndTransport(ctx, tracing.Result{Disposition: tracing.DispositionAbandoned})
				require.NoError(t, err)
				require.False(t, ended)
			}
			spans := exporter.GetSpans()
			require.Len(t, spans, 1)
			if test.runtime.NativeHarness() {
				require.Contains(t, spans[0].Attributes, attribute.String(tracing.AttributeTaskID, "task"))
				require.Contains(t, spans[0].Attributes, attribute.String(tracing.AttributeConversationID, "conversation"))
			}
			if test.want.Disposition != "" {
				require.Contains(t, spans[0].Attributes, attribute.String(tracing.AttributeDisposition, test.want.Disposition))
			}
			if test.want.Error != "" {
				require.Contains(t, spans[0].Attributes, attribute.String(tracing.AttributeErrorType, test.want.Error))
			}
			if test.want.TaskState != "" {
				require.Contains(t, spans[0].Attributes, attribute.String(tracing.AttributeTaskState, test.want.TaskState))
			}
		})
	}
}

type settlementServer struct {
	runtimev1.UnimplementedTaskStoreServiceServer
	exporter *tracetest.InMemoryExporter
	fail     bool
	settled  atomic.Bool
}

func (*settlementServer) UpdateTask(context.Context, *runtimev1.TaskStoreServiceUpdateTaskRequest) (*runtimev1.TaskStoreServiceUpdateTaskResponse, error) {
	return &runtimev1.TaskStoreServiceUpdateTaskResponse{Version: 2}, nil
}

func (s *settlementServer) SettleTask(context.Context, *runtimev1.TaskStoreServiceSettleTaskRequest) (*runtimev1.TaskStoreServiceSettleTaskResponse, error) {
	// The final UpdateTask client span must already be exported when settlement
	// can first make the actor eligible for suspension.
	spans := s.exporter.GetSpans()
	if len(spans) != 1 || spans[0].Name != "kagent.runtime.v1.TaskStoreService/UpdateTask" {
		return nil, status.Error(codes.Internal, "final save span was not flushed before settlement")
	}
	s.settled.Store(true)
	if s.fail {
		return nil, status.Error(codes.FailedPrecondition, "settlement rejected")
	}
	return &runtimev1.TaskStoreServiceSettleTaskResponse{}, nil
}

func TestSettlementFlushesFinalSaveAndSettlement(t *testing.T) {
	for _, test := range []struct {
		name       string
		failFlush  bool
		failSettle bool
	}{
		{name: "success"},
		{name: "flush error does not prevent settlement", failFlush: true},
		{name: "failed settlement is still flushed", failSettle: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			exporter := tracetest.NewInMemoryExporter()
			provider := sdktrace.NewTracerProvider(sdktrace.WithBatcher(exporter, sdktrace.WithBatchTimeout(time.Hour)))
			previous := otel.GetTracerProvider()
			otel.SetTracerProvider(provider)
			t.Cleanup(func() {
				otel.SetTracerProvider(previous)
				require.NoError(t, provider.Shutdown(context.Background()))
			})
			api := &settlementServer{exporter: exporter, fail: test.failSettle}
			listener := bufconn.Listen(1 << 20)
			server := grpc.NewServer()
			runtimev1.RegisterTaskStoreServiceServer(server, api)
			go func() { _ = server.Serve(listener) }()
			t.Cleanup(server.Stop)
			client, err := controllerclient.New(controllerclient.Config{
				APIURL: "http://api.test", DialOptions: []grpc.DialOption{
					grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return listener.Dial() }),
				},
			})
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, client.Close()) })
			dir := t.TempDir()
			for field, value := range map[string]string{"name": "session-" + uuid.NewString(), "atespace": "team-a", "uid": "actor-uid"} {
				require.NoError(t, os.WriteFile(filepath.Join(dir, field), []byte(value), 0o600))
			}
			store := New(client, filepath.Join(dir, "name"))
			flushes := 0
			wrapper := store.WrapExecutor(a2asrv.AgentExecutorFunc(nil), "", func(ctx context.Context) error {
				flushes++
				require.NoError(t, ctx.Err(), "cleanup must survive observer cancellation")
				require.NoError(t, provider.ForceFlush(ctx))
				if test.failFlush {
					return errors.New("export failed")
				}
				return nil
			})
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			ctx = context.WithValue(ctx, executionKey{}, &execution{ready: make(chan struct{})})
			task := &a2a.Task{ID: "task", ContextID: "conversation", Status: a2a.TaskStatus{State: a2a.TaskStateCompleted}}
			input := &a2asrv.ExecutorContext{TaskID: task.ID, ContextID: task.ContextID}
			wrapper.track(ctx, task.ID)
			_, err = store.Update(ctx, &sdktaskstore.UpdateRequest{
				Task: task, PrevVersion: 1, Event: a2a.NewStatusUpdateEvent(input, a2a.TaskStateCompleted, nil),
			})
			require.NoError(t, err)
			require.Empty(t, exporter.GetSpans())
			cancel()
			wrapper.Cleanup(ctx, input, task, nil)
			require.True(t, api.settled.Load())
			require.Equal(t, 2, flushes)
			spans := exporter.GetSpans()
			require.Len(t, spans, 2)
			require.Equal(t, "kagent.runtime.v1.TaskStoreService/SettleTask", spans[1].Name)
		})
	}
}

// recordingStore reports SDK saves to the executor, as Store does over gRPC,
// and keeps each task's saved states by its first message.
type recordingStore struct {
	*sdktaskstore.InMemory
	mu     *sync.Mutex
	states map[a2a.Text][]a2a.TaskState
}

func (s recordingStore) Create(ctx context.Context, task *a2a.Task) (sdktaskstore.TaskVersion, error) {
	version, err := s.InMemory.Create(ctx, task)
	s.record(ctx, task, version, err)
	return version, err
}

func (s recordingStore) Update(ctx context.Context, update *sdktaskstore.UpdateRequest) (sdktaskstore.TaskVersion, error) {
	version, err := s.InMemory.Update(ctx, update)
	s.record(ctx, update.Task, version, err)
	return version, err
}

func (s recordingStore) record(ctx context.Context, task *a2a.Task, version sdktaskstore.TaskVersion, err error) {
	if err == nil {
		recordSave(ctx, task, int64(version))
		s.mu.Lock()
		key := task.History[0].Parts[0].Content.(a2a.Text)
		s.states[key] = append(s.states[key], task.Status.State)
		s.mu.Unlock()
	}
}

func (s recordingStore) saved(key a2a.Text) []a2a.TaskState {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.states[key])
}

type beforeHook struct {
	a2asrv.PassthroughCallInterceptor
	run func(context.Context, *a2asrv.Request)
}

func (h beforeHook) Before(ctx context.Context, _ *a2asrv.CallContext, request *a2asrv.Request) (context.Context, any, error) {
	h.run(ctx, request)
	return ctx, nil, nil
}

func receive[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case value := <-ch:
		return value
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for the runtime")
		panic("unreachable")
	}
}

func TestSendAdmissionReleasesWhenCallEndsBeforeExecution(t *testing.T) {
	ended := (&Store{}).WrapExecutor(a2asrv.AgentExecutorFunc(nil), "", nil)
	call, end := context.WithCancel(t.Context())
	call, callCtx := a2asrv.NewCallContext(call, nil)
	_, _, err := ended.Before(call, callCtx, &a2asrv.Request{Payload: &a2a.SendMessageRequest{Message: a2a.NewMessage(a2a.MessageRoleUser)}})
	require.NoError(t, err)
	end()
	require.Eventually(t, func() bool {
		ended.mu.Lock()
		defer ended.mu.Unlock()
		return ended.admitted == nil
	}, 5*time.Second, time.Millisecond, "a call that ends before execution must free the slot")

	for _, test := range []struct {
		name string
		// park first leaves a task waiting for input; A then replies to it.
		park bool
		key  a2a.Text
		want []a2a.TaskState
	}{
		{name: "new task is canceled", key: "A", want: []a2a.TaskState{a2a.TaskStateSubmitted, a2a.TaskStateCanceled}},
		// The SDK saves the reply into history before the runtime's working event.
		{name: "reply returns its task to waiting", park: true, key: "park", want: []a2a.TaskState{a2a.TaskStateSubmitted,
			a2a.TaskStateInputRequired, a2a.TaskStateInputRequired, a2a.TaskStateWorking, a2a.TaskStateInputRequired}},
	} {
		t.Run(test.name, func(t *testing.T) {
			text := func(message *a2a.Message) a2a.Text { return message.Parts[0].Content.(a2a.Text) }
			started, release := make(chan a2a.Text, 4), make(chan struct{})
			releaseB := sync.OnceFunc(func() { close(release) })
			t.Cleanup(releaseB)
			wrapper := (&Store{}).WrapExecutor(a2asrv.AgentExecutorFunc(func(_ context.Context, input *a2asrv.ExecutorContext) iter.Seq2[a2a.Event, error] {
				return func(yield func(a2a.Event, error) bool) {
					started <- text(input.Message)
					switch text(input.Message) {
					case "park":
						yield(a2a.NewStatusUpdateEvent(input, a2a.TaskStateInputRequired, nil), nil)
						return
					case "B":
						<-release
					}
					yield(a2a.NewStatusUpdateEvent(input, a2a.TaskStateCompleted, nil), nil)
				}
			}), "", nil)
			tasks := recordingStore{sdktaskstore.NewInMemory(nil), &sync.Mutex{}, map[a2a.Text][]a2a.TaskState{}}
			var handler a2asrv.RequestHandler
			send := func(ctx context.Context, message *a2a.Message) (a2a.SendMessageResult, error) {
				return handler.SendMessage(ctx, &a2a.SendMessageRequest{Message: message})
			}
			newMessage := func(body a2a.Text) *a2a.Message {
				return a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart(string(body)))
			}
			doneB := make(chan error, 1)
			// Free A's slot after admission, as its call ending would, then let B take
			// and hold it while the SDK starts A. Calling release directly avoids
			// AfterFunc's goroutine and the SDK aborting a canceled reply.
			hook := beforeHook{run: func(ctx context.Context, request *a2asrv.Request) {
				if send, ok := request.Payload.(*a2a.SendMessageRequest); !ok || text(send.Message) != "A" {
					return
				}
				wrapper.release(ctx.Value(executionKey{}).(*execution))
				go func() {
					_, err := send(t.Context(), newMessage("B"))
					doneB <- err
				}()
				require.Equal(t, a2a.Text("B"), receive(t, started))
			}}
			handler = a2asrv.NewHandler(wrapper, a2asrv.WithTaskStore(tasks), a2asrv.WithCallInterceptors(wrapper, hook))

			reply := newMessage("A")
			if test.park {
				parked, err := send(t.Context(), newMessage("park"))
				require.NoError(t, err)
				require.Equal(t, a2a.Text("park"), receive(t, started))
				reply.TaskID, reply.ContextID = parked.TaskInfo().TaskID, parked.TaskInfo().ContextID
				// The in-memory store exposes the waiting event before SDK cleanup.
				// Production replies wait for settlement, which releases this slot first.
				require.Eventually(t, func() bool {
					wrapper.mu.Lock()
					defer wrapper.mu.Unlock()
					return len(wrapper.pending) == 0 && wrapper.admitted == nil
				}, 5*time.Second, time.Millisecond, "parked execution must release its slot before the reply")
			}
			_, err := send(t.Context(), reply)
			require.NoError(t, err)
			_, err = send(t.Context(), newMessage("busy"))
			require.ErrorIs(t, err, a2a.ErrUnsupportedOperation, "simultaneous sends must not both run")
			require.Eventually(t, func() bool { return slices.Equal(tasks.saved(test.key), test.want) },
				5*time.Second, 10*time.Millisecond, "the superseded send must reach a boundary without native work")
			releaseB()
			require.NoError(t, receive(t, doneB))
			require.Eventually(t, func() bool {
				_, err := send(t.Context(), newMessage("C"))
				return err == nil
			}, 5*time.Second, 10*time.Millisecond)
			require.Equal(t, a2a.Text("C"), receive(t, started))
			require.Empty(t, started, "the superseded send must never start native work")
		})
	}
}

type unavailableExecutor struct {
	a2asrv.AgentExecutor
}

func (unavailableExecutor) ReservedTaskID() (a2a.TaskID, error) {
	return "", errors.New("native session cannot continue; start a new session")
}

func TestSendAdmissionReportsUnusableSessionBeforeAcceptingInput(t *testing.T) {
	wrapper := (&Store{}).WrapExecutor(unavailableExecutor{}, "", nil)
	ctx, call := a2asrv.NewCallContext(t.Context(), nil)
	_, _, err := wrapper.Before(ctx, call, &a2asrv.Request{Payload: &a2a.SendMessageRequest{Message: a2a.NewMessage(a2a.MessageRoleUser)}})
	require.ErrorContains(t, err, "start a new session")
	require.Nil(t, wrapper.admitted)
	require.Empty(t, wrapper.pending)
}

// blockingCanceler holds Cancel open until finish closes.
type blockingCanceler struct {
	a2asrv.AgentExecutor
	started, finish chan struct{}
}

func (c blockingCanceler) Cancel(_ context.Context, input *a2asrv.ExecutorContext) iter.Seq2[a2a.Event, error] {
	return func(yield func(a2a.Event, error) bool) {
		close(c.started)
		<-c.finish
		yield(a2a.NewStatusUpdateEvent(input, a2a.TaskStateCanceled, nil), nil)
	}
}

func TestIdleMonitorFollowsExecutorActivity(t *testing.T) {
	sendRequest := func(message *a2a.Message) *a2asrv.Request {
		return &a2asrv.Request{Payload: &a2a.SendMessageRequest{Message: message}}
	}
	for _, rejected := range []struct {
		name     string
		executor a2asrv.AgentExecutor
		request  *a2asrv.Request
	}{
		{name: "fails validation", executor: a2asrv.AgentExecutorFunc(nil), request: sendRequest(nil)},
		{name: "cannot use the native session", executor: unavailableExecutor{}, request: sendRequest(a2a.NewMessage(a2a.MessageRoleUser))},
	} {
		t.Run("Given a woken runtime, when a send "+rejected.name+" before admission, assert that the idle timer keeps running", func(t *testing.T) {
			idle := newIdleFixture(t, testIdleTimeout)
			wrapper := (&Store{}).WrapExecutor(rejected.executor, "", nil, WithIdleMonitor(idle.monitor))
			idle.monitor.OnReady()
			ctx, call := a2asrv.NewCallContext(t.Context(), nil)
			_, _, err := wrapper.Before(ctx, call, rejected.request)
			require.Error(t, err)
			idle.clock.Advance(testIdleTimeout)
			require.Len(t, idle.reports(), 1)
		})
	}

	t.Run("Given an admitted send, when its call ends before execution, assert that a fresh timeout starts", func(t *testing.T) {
		idle := newIdleFixture(t, testIdleTimeout)
		wrapper := (&Store{}).WrapExecutor(a2asrv.AgentExecutorFunc(nil), "", nil, WithIdleMonitor(idle.monitor))
		idle.monitor.OnReady()
		ctx, end := context.WithCancel(t.Context())
		ctx, call := a2asrv.NewCallContext(ctx, nil)
		_, _, err := wrapper.Before(ctx, call, sendRequest(a2a.NewMessage(a2a.MessageRoleUser)))
		require.NoError(t, err)
		idle.clock.Advance(testIdleTimeout)
		require.Empty(t, idle.reports(), "admission must pause the timer")
		end()
		require.Eventually(t, func() bool { return idle.clock.pending() == 1 }, 5*time.Second, time.Millisecond)
		idle.clock.Advance(testIdleTimeout)
		require.Len(t, idle.reports(), 1)
	})

	t.Run("Given a send whose call ended before execution, when the SDK executes it later, assert that the timer pauses until cleanup", func(t *testing.T) {
		idle := newIdleFixture(t, testIdleTimeout)
		wrapper := (&Store{}).WrapExecutor(a2asrv.AgentExecutorFunc(nil), "", nil, WithIdleMonitor(idle.monitor))
		ctx, call := a2asrv.NewCallContext(t.Context(), nil)
		ctx, _, err := wrapper.Before(ctx, call, sendRequest(a2a.NewMessage(a2a.MessageRoleUser)))
		require.NoError(t, err)
		state := ctx.Value(executionKey{}).(*execution)
		wrapper.release(state)
		require.Equal(t, 1, idle.clock.pending())
		wrapper.track(ctx, "task")
		idle.clock.Advance(time.Hour)
		require.Empty(t, idle.reports(), "detached execution is local activity")
		wrapper.Cleanup(ctx, &a2asrv.ExecutorContext{TaskID: "task"}, nil, nil)
		idle.clock.Advance(testIdleTimeout)
		require.Len(t, idle.reports(), 1)
	})

	t.Run("Given an executed send, when cleanup settles its boundary, assert that the timer stays disarmed", func(t *testing.T) {
		store := newReadinessStore(t, &readinessServer{}, nil, nil)
		idle := newIdleFixture(t, testIdleTimeout).withStore(store)
		wrapper := store.WrapExecutor(a2asrv.AgentExecutorFunc(nil), "", nil, WithIdleMonitor(idle.monitor))
		idle.monitor.OnReady()
		ctx, call := a2asrv.NewCallContext(t.Context(), nil)
		ctx, _, err := wrapper.Before(ctx, call, sendRequest(a2a.NewMessage(a2a.MessageRoleUser)))
		require.NoError(t, err)
		wrapper.track(ctx, "task")
		recordSave(ctx, &a2a.Task{Status: a2a.TaskStatus{State: a2a.TaskStateCompleted}}, 2)
		wrapper.Cleanup(ctx, &a2asrv.ExecutorContext{TaskID: "task"}, nil, nil)
		idle.clock.Advance(time.Hour)
		require.Empty(t, idle.reports())
		require.Zero(t, idle.clock.pending())
	})

	t.Run("Given an executed send, when cleanup has no boundary to settle, assert that a fresh timeout starts", func(t *testing.T) {
		idle := newIdleFixture(t, testIdleTimeout)
		wrapper := (&Store{}).WrapExecutor(a2asrv.AgentExecutorFunc(nil), "", nil, WithIdleMonitor(idle.monitor))
		ctx, call := a2asrv.NewCallContext(t.Context(), nil)
		ctx, _, err := wrapper.Before(ctx, call, sendRequest(a2a.NewMessage(a2a.MessageRoleUser)))
		require.NoError(t, err)
		wrapper.track(ctx, "task")
		recordSave(ctx, &a2a.Task{Status: a2a.TaskStatus{State: a2a.TaskStateWorking}}, 2)
		wrapper.Cleanup(ctx, &a2asrv.ExecutorContext{TaskID: "task"}, nil, nil)
		idle.clock.Advance(testIdleTimeout)
		require.Len(t, idle.reports(), 1)
	})

	t.Run("Given a woken runtime, when a CancelTask call runs and ends without executor work, assert that the timer pauses and then restarts", func(t *testing.T) {
		idle := newIdleFixture(t, testIdleTimeout)
		wrapper := (&Store{}).WrapExecutor(a2asrv.AgentExecutorFunc(nil), "", nil, WithIdleMonitor(idle.monitor))
		idle.monitor.OnReady()
		ctx, end := context.WithCancel(t.Context())
		ctx, call := a2asrv.NewCallContext(ctx, nil)
		_, _, err := wrapper.Before(ctx, call, &a2asrv.Request{Payload: &a2a.CancelTaskRequest{ID: "task"}})
		require.NoError(t, err)
		idle.clock.Advance(time.Hour)
		require.Empty(t, idle.reports(), "CancelTask admission must pause the timer")
		end()
		require.Eventually(t, func() bool { return idle.clock.pending() == 1 }, 5*time.Second, time.Millisecond)
		idle.clock.Advance(testIdleTimeout)
		require.Len(t, idle.reports(), 1)
	})

	t.Run("Given a waiting task, when the caller disconnects while CancelTask runs, assert that the timer stays paused through settlement", func(t *testing.T) {
		waiting := &a2a.Task{ID: "task", ContextID: "conversation", Status: a2a.TaskStatus{State: a2a.TaskStateInputRequired}}
		wire, err := pbconv.ToProtoTask(waiting)
		require.NoError(t, err)
		settled := make(chan struct{})
		store := newReadinessStore(t, &readinessServer{task: wire, settle: func(context.Context) { close(settled) }}, nil, nil)
		idle := newIdleFixture(t, testIdleTimeout).withStore(store)
		executor := blockingCanceler{started: make(chan struct{}), finish: make(chan struct{})}
		finishCancel := sync.OnceFunc(func() { close(executor.finish) })
		t.Cleanup(finishCancel)
		wrapper := store.WrapExecutor(executor, "", nil, WithIdleMonitor(idle.monitor))
		handler := a2asrv.NewHandler(wrapper, a2asrv.WithTaskStore(store), a2asrv.WithCallInterceptors(wrapper))
		idle.monitor.OnReady()
		caller, disconnect := context.WithCancel(t.Context())
		defer disconnect()
		returned := make(chan error, 1)
		go func() {
			_, err := handler.CancelTask(caller, &a2a.CancelTaskRequest{ID: waiting.ID})
			returned <- err
		}()
		receive(t, executor.started)

		disconnect()

		require.Error(t, receive(t, returned))
		// The call's end runs its callback on another goroutine.
		require.Never(t, func() bool { return idle.clock.pending() != 0 }, 200*time.Millisecond, time.Millisecond,
			"a running cancellation is local activity after its caller leaves")
		idle.clock.Advance(time.Hour)
		require.Empty(t, idle.reports())
		finishCancel()
		receive(t, settled)
		require.Eventually(t, func() bool {
			idle.monitor.mu.Lock()
			defer idle.monitor.mu.Unlock()
			return idle.monitor.active == 0
		}, 5*time.Second, time.Millisecond, "cleanup must end the cancellation's activity")
		require.Zero(t, idle.clock.pending(), "post-turn suspension follows the settled cancellation")
		idle.clock.Advance(time.Hour)
		require.Empty(t, idle.reports())
	})

	t.Run("Given overlapping send and cancel cleanups, when both end without a boundary, assert that the timer restarts only after the last", func(t *testing.T) {
		idle := newIdleFixture(t, testIdleTimeout)
		wrapper := (&Store{}).WrapExecutor(a2asrv.AgentExecutorFunc(nil), "", nil, WithIdleMonitor(idle.monitor))
		sendCtx, sendCall := a2asrv.NewCallContext(t.Context(), nil)
		sendCtx, _, err := wrapper.Before(sendCtx, sendCall, sendRequest(a2a.NewMessage(a2a.MessageRoleUser)))
		require.NoError(t, err)
		cancelCtx, cancelCall := a2asrv.NewCallContext(t.Context(), nil)
		cancelCtx, _, err = wrapper.Before(cancelCtx, cancelCall, &a2asrv.Request{Payload: &a2a.CancelTaskRequest{ID: "task"}})
		require.NoError(t, err)
		wrapper.track(sendCtx, "task")
		wrapper.track(cancelCtx, "task")
		input := &a2asrv.ExecutorContext{TaskID: "task"}
		wrapper.Cleanup(sendCtx, input, nil, nil)
		require.Zero(t, idle.clock.pending(), "the cancellation is still running")
		wrapper.Cleanup(cancelCtx, input, nil, nil)
		idle.clock.Advance(testIdleTimeout)
		require.Len(t, idle.reports(), 1, "the earlier cleanup must end its own activity")
	})
}

func TestDrain(t *testing.T) {
	t.Run("Given a running turn, when the runtime drains, assert that new sends are refused and the turn finishes before the runtime reports idle", func(t *testing.T) {
		drain := newDrainFixture(t, drainCompletes)
		turn := drain.send("turn")
		receive(t, drain.started)

		drained := drain.drain(time.Hour)

		_, err := drain.handler.SendMessage(t.Context(), &a2a.SendMessageRequest{Message: a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("late"))})
		require.ErrorIs(t, err, a2a.ErrUnsupportedOperation)
		refusal, ok := errors.AsType[*a2a.Error](err)
		require.True(t, ok)
		require.Equal(t, apia2a.RuntimeDrainingReason, refusal.Message, "the gateway recognizes a draining refusal by its message")
		require.Empty(t, drain.idle.reports(), "the runtime must not ask for suspension while its turn runs")
		close(drain.release)
		require.Equal(t, a2a.TaskStateCompleted, receive(t, turn).Status.State)
		require.Eventually(t, func() bool { return len(drain.idle.reports()) == 1 }, 5*time.Second, time.Millisecond)
		require.Never(t, func() bool { return len(drained) != 0 }, 50*time.Millisecond, time.Millisecond,
			"an accepted report leaves the runtime serving until it is suspended")
	})

	t.Run("Given a turn that outlasts the drain timeout, when the runtime drains, assert that the turn fails with the drain message and the runtime reports idle", func(t *testing.T) {
		drain := newDrainFixture(t, drainRunsUntilCanceled)
		turn := drain.send("turn")
		receive(t, drain.started)

		drain.drain(10 * time.Millisecond)

		task := receive(t, turn)
		require.Equal(t, a2a.TaskStateFailed, task.Status.State)
		require.Equal(t, a2a.Text(apia2a.RuntimeDrainAbortedMessage), task.Status.Message.Parts[0].Content)
		require.Eventually(t, func() bool { return len(drain.idle.reports()) == 1 }, 5*time.Second, time.Millisecond)
	})

	t.Run("Given a turn that reaches its boundary before the drain timeout, when its teardown outlasts the timeout, assert that the turn keeps its result", func(t *testing.T) {
		drain := newDrainFixture(t, drainFinishesThenTearsDown)
		turn := drain.send("turn")
		receive(t, drain.started)

		drain.drain(10 * time.Millisecond)

		task := receive(t, turn)
		require.Equal(t, a2a.TaskStateCompleted, task.Status.State)
		require.Eventually(t, func() bool { return len(drain.idle.reports()) == 1 }, 5*time.Second, time.Millisecond)
	})

	for _, code := range []codes.Code{codes.NotFound, codes.PermissionDenied, codes.InvalidArgument} {
		t.Run("Given an idle runtime, when it drains and ReportIdle returns "+code.String()+", assert that nothing will suspend it and the runtime may exit", func(t *testing.T) {
			drain := newDrainFixture(t, drainCompletes)
			drain.idle.respond(func(int, time.Duration) error { return status.Error(code, "gone") })

			drained := drain.drain(time.Hour)

			receive(t, drained)
			require.Len(t, drain.idle.reports(), 1)
		})
	}

	t.Run("Given a runtime without a session identity, when it drains, assert that it exits at once and keeps admitting sends", func(t *testing.T) {
		drain := newDrainFixture(t, drainCompletes)
		drain.idle.writeIdentity(nil)

		// Drain returns at once, or this test times out.
		drain.wrapper.drainTimeout = time.Hour
		drain.wrapper.Drain(t.Context())

		ctx, call := a2asrv.NewCallContext(t.Context(), nil)
		_, _, err := drain.wrapper.Before(ctx, call, &a2asrv.Request{Payload: &a2a.SendMessageRequest{Message: a2a.NewMessage(a2a.MessageRoleUser)}})
		require.NoError(t, err)
		require.Empty(t, drain.idle.reports())
	})

	t.Run("Given a draining runtime, when a CancelTask call arrives, assert that it is admitted", func(t *testing.T) {
		drain := newDrainFixture(t, drainCompletes)
		drain.drain(time.Hour)
		require.Eventually(t, func() bool { return len(drain.idle.reports()) == 1 }, 5*time.Second, time.Millisecond)

		ctx, call := a2asrv.NewCallContext(t.Context(), nil)
		_, _, err := drain.wrapper.Before(ctx, call, &a2asrv.Request{Payload: &a2a.CancelTaskRequest{ID: "task"}})

		require.NoError(t, err)
	})
}

// drainBehavior is how a drain fixture's native turn ends.
type drainBehavior int

const (
	// drainCompletes completes the turn once the fixture releases it.
	drainCompletes drainBehavior = iota
	// drainRunsUntilCanceled ends the turn only when its context ends, with
	// its own failure, as a native executor would.
	drainRunsUntilCanceled
	// drainFinishesThenTearsDown completes the turn at once, then returns only
	// when its context ends, as a native executor still cleaning up would.
	drainFinishesThenTearsDown
)

type drainFixture struct {
	t        *testing.T
	idle     *idleFixture
	wrapper  *settledExecutor
	handler  a2asrv.RequestHandler
	started  chan struct{}
	release  chan struct{}
	stopping context.CancelFunc
	ctx      context.Context
}

func newDrainFixture(t *testing.T, behavior drainBehavior) *drainFixture {
	t.Helper()
	store := newReadinessStore(t, &readinessServer{}, nil, nil)
	f := &drainFixture{t: t, idle: newIdleFixture(t, 0).withStore(store), started: make(chan struct{}, 1), release: make(chan struct{})}
	f.ctx, f.stopping = context.WithCancel(t.Context())
	t.Cleanup(f.stopping)
	f.wrapper = store.WrapExecutor(a2asrv.AgentExecutorFunc(func(ctx context.Context, input *a2asrv.ExecutorContext) iter.Seq2[a2a.Event, error] {
		return func(yield func(a2a.Event, error) bool) {
			if behavior == drainFinishesThenTearsDown {
				// The boundary precedes started, so the drain begins after it.
				yield(a2a.NewStatusUpdateEvent(input, a2a.TaskStateCompleted, nil), nil)
				f.started <- struct{}{}
				<-ctx.Done()
				return
			}
			f.started <- struct{}{}
			switch behavior {
			case drainCompletes:
				<-f.release
				yield(a2a.NewStatusUpdateEvent(input, a2a.TaskStateCompleted, nil), nil)
			case drainRunsUntilCanceled:
				<-ctx.Done()
				yield(a2a.NewStatusUpdateEvent(input, a2a.TaskStateFailed, nil), nil)
			}
		}
	}), "", nil, WithIdleMonitor(f.idle.monitor))
	tasks := recordingStore{sdktaskstore.NewInMemory(nil), &sync.Mutex{}, map[a2a.Text][]a2a.TaskState{}}
	f.handler = a2asrv.NewHandler(f.wrapper, a2asrv.WithTaskStore(tasks), a2asrv.WithCallInterceptors(f.wrapper))
	return f
}

// send starts a blocking send and returns its final task.
func (f *drainFixture) send(body string) <-chan *a2a.Task {
	result := make(chan *a2a.Task, 1)
	go func() {
		sent, err := f.handler.SendMessage(f.t.Context(), &a2a.SendMessageRequest{Message: a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart(body))})
		if err != nil {
			f.t.Errorf("send %q: %v", body, err)
			close(result)
			return
		}
		task, _ := sent.(*a2a.Task)
		result <- task
	}()
	return result
}

// drain starts Drain and returns a channel that closes when it returns. Drain
// is stopped when the test ends.
func (f *drainFixture) drain(timeout time.Duration) <-chan struct{} {
	f.wrapper.drainTimeout = timeout
	done := make(chan struct{})
	go func() {
		defer close(done)
		f.wrapper.Drain(f.ctx)
	}()
	f.t.Cleanup(func() {
		f.stopping()
		<-done
	})
	// Drain refuses sends before anything else, so wait for that.
	require.Eventually(f.t, func() bool {
		f.wrapper.mu.Lock()
		defer f.wrapper.mu.Unlock()
		return f.wrapper.draining
	}, 5*time.Second, time.Millisecond)
	return done
}
