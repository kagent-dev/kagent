package taskstore

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"sync"
	"sync/atomic"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2asrv"
	sdktaskstore "github.com/a2aproject/a2a-go/v2/a2asrv/taskstore"
	"google.golang.org/grpc"

	apia2a "github.com/kagent-dev/kagent/go/api/a2a"
	runtimev1 "github.com/kagent-dev/kagent/go/api/gen/kagent/runtime/v1"
	"github.com/kagent-dev/kagent/go/pkg/logging"
	"github.com/kagent-dev/kagent/go/pkg/telemetry"
	"github.com/kagent-dev/kagent/go/pkg/tracing"
)

// WrapExecutor emits a terminal/waiting event only after the native executor
// returns. Cleanup acknowledges the saved version so the API can publish it.
// The independent lifecycle worker may then pause or suspend an idle actor.
func (s *Store) WrapExecutor(executor a2asrv.AgentExecutor, runtime tracing.Runtime, flush func(context.Context) error, options ...ExecutorOption) *settledExecutor {
	wrapper := &settledExecutor{AgentExecutor: executor, store: s, runtime: runtime, flush: flush, pending: make(map[a2a.TaskID][]*execution)}
	for _, option := range options {
		option(wrapper)
	}
	return wrapper
}

// ExecutorOption configures the executor returned by WrapExecutor.
type ExecutorOption func(*settledExecutor)

// WithIdleMonitor pauses idle reporting while sends and cancellations run.
func WithIdleMonitor(monitor *IdleMonitor) ExecutorOption {
	return func(e *settledExecutor) { e.idle = monitor }
}

// WithDrainTimeout bounds how long Drain lets an in-flight turn run before it
// fails the turn.
func WithDrainTimeout(timeout time.Duration) ExecutorOption {
	return func(e *settledExecutor) { e.drainTimeout = timeout }
}

type settledExecutor struct {
	a2asrv.PassthroughCallInterceptor
	a2asrv.AgentExecutor
	store   *Store
	runtime tracing.Runtime
	flush   func(context.Context) error
	idle    *IdleMonitor
	mu      sync.Mutex
	pending map[a2a.TaskID][]*execution
	// admitted is a send that passed Before but has not reached Execute yet.
	admitted *execution
	// draining refuses new sends; aborted fails any native run that has not
	// returned. Both only ever become true. See Drain.
	draining, aborted bool
	// drainTimeout is how long Drain lets an in-flight turn run.
	drainTimeout time.Duration
}

// Before allocates per-call persistence coordination without creating tasks or
// modifying the SDK's reads. Native sessions may reserve one parked task.
func (e *settledExecutor) Before(ctx context.Context, call *a2asrv.CallContext, request *a2asrv.Request) (context.Context, any, error) {
	state := &execution{ready: make(chan struct{})}
	if send, ok := request.Payload.(*a2a.SendMessageRequest); ok {
		if values, ok := call.ServiceParams().Get(apia2a.DispatchHeader); ok && len(values) == 1 {
			state.dispatchID = &values[0]
		}
		if send.Message == nil {
			return ctx, nil, a2a.ErrInvalidParams
		}
		if reservation, ok := e.AgentExecutor.(interface{ ReservedTaskID() (a2a.TaskID, error) }); ok {
			id, err := reservation.ReservedTaskID()
			if err != nil {
				return ctx, nil, a2a.NewError(a2a.ErrUnsupportedOperation, err.Error())
			}
			if id != "" && send.Message.TaskID != id {
				return ctx, nil, a2a.NewError(a2a.ErrUnsupportedOperation, "native session is waiting for another task")
			}
		}
		// This is the only execution slot: it frees before settlement publishes the
		// boundary, so a client that saw the task finish can send immediately.
		e.mu.Lock()
		draining := e.draining
		busy := len(e.pending) != 0 || e.admitted != nil
		if !draining && !busy {
			e.admitted = state
			state.idle = e.idle.Begin()
		}
		e.mu.Unlock()
		if draining {
			// Nothing is persisted yet, so the gateway can prove this send was not
			// accepted and the client can retry it on the runtime's next worker.
			return ctx, nil, a2a.NewError(a2a.ErrUnsupportedOperation, apia2a.RuntimeDrainingReason)
		}
		if busy {
			return ctx, nil, a2a.NewError(a2a.ErrUnsupportedOperation, "session already has active work")
		}
		// Release the slot if the call ends before the SDK starts execution.
		context.AfterFunc(ctx, func() { e.release(state) })
	}
	if _, ok := request.Payload.(*a2a.CancelTaskRequest); ok {
		// The SDK may answer a cancellation without running the executor, so the
		// call's end ends its activity unless Cancel has started.
		e.mu.Lock()
		state.idle = e.idle.Begin()
		e.mu.Unlock()
		context.AfterFunc(ctx, func() { e.endUnstarted(state) })
	}
	return context.WithValue(ctx, executionKey{}, state), nil, nil
}

func (e *settledExecutor) release(state *execution) {
	e.mu.Lock()
	var activity *IdleActivity
	if e.admitted == state {
		e.admitted = nil
		state.abandoned = true
		activity, state.idle = state.idle, nil
	}
	e.mu.Unlock()
	activity.End()
}

// endUnstarted ends the activity of a call that ended before its execution
// started. The SDK detaches execution from the call, so once it starts only
// Cleanup may end its activity.
func (e *settledExecutor) endUnstarted(state *execution) {
	e.mu.Lock()
	var activity *IdleActivity
	if !state.started {
		activity, state.idle = state.idle, nil
	}
	e.mu.Unlock()
	activity.End()
}

// detachIdle takes state's idle activity, so only the caller ends it.
func (e *settledExecutor) detachIdle(state *execution) *IdleActivity {
	e.mu.Lock()
	defer e.mu.Unlock()
	activity := state.idle
	state.idle = nil
	return activity
}

type executionKey struct{}
type execution struct {
	dispatchID *string
	ready      chan struct{}
	failed     atomic.Bool
	canceled   atomic.Bool
	superseded atomic.Bool // abandoned before Execute while another send held the slot
	boundary   atomic.Int64
	cleaned    bool // guarded by settledExecutor.mu
	abandoned  bool // guarded by settledExecutor.mu; its call ended before Execute
	started    bool // guarded by settledExecutor.mu; Execute or Cancel began
	// idle is this call's idle-monitor activity; guarded by settledExecutor.mu.
	idle *IdleActivity
	// abort cancels the native run when the drain deadline passes; guarded by
	// settledExecutor.mu. It is nil until native execution starts.
	abort context.CancelCauseFunc
}

// errDrainDeadline is the cause of a native run canceled by Drain.
var errDrainDeadline = errors.New("runtime drain deadline passed")

func executionFailed(ctx context.Context) bool {
	state, ok := ctx.Value(executionKey{}).(*execution)
	return ok && state.failed.Load()
}

func recordSaveFailure(ctx context.Context) {
	if state, ok := ctx.Value(executionKey{}).(*execution); ok {
		state.failed.Store(true)
	}
}

func recordSave(ctx context.Context, task *a2a.Task, version int64) {
	if state, ok := ctx.Value(executionKey{}).(*execution); ok {
		if task.Status.State.Terminal() || task.Status.State == a2a.TaskStateInputRequired || task.Status.State == a2a.TaskStateAuthRequired {
			state.boundary.Store(version)
		} else {
			state.boundary.Store(0)
			select {
			case <-state.ready:
			default:
				close(state.ready)
			}
		}
	}
}

func (e *settledExecutor) Execute(ctx context.Context, input *a2asrv.ExecutorContext) iter.Seq2[a2a.Event, error] {
	e.track(ctx, input.TaskID)
	return func(yield func(a2a.Event, error) bool) {
		state, ok := ctx.Value(executionKey{}).(*execution)
		// The SDK's update manager mutates StoredTask, so copy the waiting status first.
		var waiting *a2a.TaskStatus
		if stored := input.StoredTask; stored != nil && (stored.Status.State == a2a.TaskStateInputRequired || stored.Status.State == a2a.TaskStateAuthRequired) {
			status := stored.Status
			waiting = &status
		}
		var invocation *tracing.Invocation
		if e.runtime.NativeHarness() {
			invocation = tracing.InvocationFromContext(ctx)
			if !invocation.Adopt() {
				invocation = nil
			}
			resuming := waiting != nil
			invocation.SetAttributes(tracing.RequestIdentity(input.ContextID, string(input.TaskID), resuming)...)
		}
		// The caller may disconnect while the SDK saves the initial event. Own
		// the native invocation now, and finish it if native execution never starts.
		// ADK request spans stay transport-owned; ADK traces execution separately.
		nativeStarted := false
		defer func() {
			if nativeStarted || invocation == nil {
				return
			}
			result := tracing.Result{}
			switch {
			case !ok:
				result.Error = "runtime_failure"
			case state.failed.Load():
				result.Error = "persistence_failure"
			case state.canceled.Load():
				result = tracing.Result{TaskState: string(a2a.TaskStateCanceled), Disposition: tracing.DispositionCanceled}
			case ctx.Err() != nil:
				result.Disposition = tracing.DispositionInterrupted
			default:
				result.Disposition = tracing.DispositionAbandoned
			}
			if _, err := invocation.End(ctx, result); err != nil {
				logging.FromContext(ctx).ErrorContext(ctx, "export runtime invocation traces", "task_id", input.TaskID, "error", err)
			}
		}()
		// The SDK persists events asynchronously. Establish an active task before
		// native side effects, so lifecycle operations cannot race an invisible run.
		if !ok {
			yield(nil, fmt.Errorf("runtime execution interceptor is required"))
			return
		}
		var initial a2a.Event = a2a.NewStatusUpdateEvent(input, a2a.TaskStateWorking, nil)
		if input.StoredTask == nil {
			initial = &a2a.Task{ID: input.TaskID, ContextID: input.ContextID,
				Status: a2a.TaskStatus{State: a2a.TaskStateSubmitted}, History: []*a2a.Message{input.Message}}
		}
		if !yield(initial, nil) {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-state.ready:
		}
		if state.canceled.Load() {
			// A new task has no native turn to cancel. A resumed turn still
			// owns its parked handle until native cancellation finishes.
			if input.StoredTask == nil && !state.failed.Load() {
				yield(a2a.NewStatusUpdateEvent(input, a2a.TaskStateCanceled, nil), nil)
			}
			return
		}
		if state.superseded.Load() {
			// No CancelTask supplies a boundary here: cancel a new task, or return a
			// reply's task to its waiting state rather than cancel work the user parked.
			if waiting != nil {
				yield(a2a.NewStatusUpdateEvent(input, waiting.State, waiting.Message), nil)
			} else {
				yield(a2a.NewStatusUpdateEvent(input, a2a.TaskStateCanceled, nil), nil)
			}
			return
		}
		if state.failed.Load() {
			yield(nil, sdktaskstore.ErrConcurrentModification)
			return
		}
		if ctx.Err() != nil {
			return
		}
		nativeCtx, abort := context.WithCancelCause(ctx)
		defer abort(nil)
		e.mu.Lock()
		aborted := e.aborted
		state.abort = abort
		e.mu.Unlock()
		if aborted {
			yield(drainAbortedEvent(input), nil)
			return
		}
		nativeStarted = true
		drained := func() bool { return errors.Is(context.Cause(nativeCtx), errDrainDeadline) }
		// finished records whether the native run reached its boundary before the
		// drain deadline. settledEvents holds the boundary until the run returns,
		// so the deadline may pass while a finished run tears down.
		finished := false
		native := func(yield func(a2a.Event, error) bool) {
			for event, err := range e.AgentExecutor.Execute(nativeCtx, input) {
				if err == nil && boundaryEvent(event) {
					finished = !drained()
				}
				if !yield(event, err) {
					return
				}
			}
		}
		for event, err := range settledEvents(native) {
			// After the deadline, only a boundary reached before it gets through.
			early := finished && err == nil && boundaryEvent(event)
			if drained() && !early {
				break
			}
			if !yield(event, err) {
				return
			}
		}
		// The native run may end with its own error or status for the canceled
		// context. Replace that with the drain's failure, which tells the user to
		// resend, unless the run reached its boundary first.
		if drained() && !finished {
			yield(drainAbortedEvent(input), nil)
		}
	}
}

// drainAbortedEvent fails a turn the drain deadline interrupted.
func drainAbortedEvent(input *a2asrv.ExecutorContext) *a2a.TaskStatusUpdateEvent {
	event := a2a.NewStatusUpdateEvent(input, a2a.TaskStateFailed, nil)
	event.Status.Message = a2a.NewMessageForTask(a2a.MessageRoleAgent, event, a2a.NewTextPart(apia2a.RuntimeDrainAbortedMessage))
	return event
}

func (e *settledExecutor) Cancel(ctx context.Context, input *a2asrv.ExecutorContext) iter.Seq2[a2a.Event, error] {
	// A cancellation event may wait behind the first save. Stop native startup
	// immediately, before the SDK consumes that event.
	e.mu.Lock()
	for _, call := range e.pending[input.TaskID] {
		call.canceled.Store(true)
	}
	e.mu.Unlock()
	e.track(ctx, input.TaskID)
	return settledEvents(e.AgentExecutor.Cancel(ctx, input))
}

// Execute and Cancel can overlap. The SDK runs their cleanup callbacks in
// sequence, so neither callback can wait for the other; the last one settles.
func (e *settledExecutor) track(ctx context.Context, taskID a2a.TaskID) {
	if state, ok := ctx.Value(executionKey{}).(*execution); ok {
		e.mu.Lock()
		if e.admitted == state {
			e.admitted = nil
		} else if state.abandoned && (e.admitted != nil || len(e.pending) != 0) {
			// The SDK detaches execution, so a disconnected send can arrive after its
			// slot went to another send. Cancel it before native work starts.
			state.superseded.Store(true)
		}
		state.started = true
		if state.idle == nil {
			// A detached execution whose call already ended is still local
			// activity until Cleanup.
			state.idle = e.idle.Begin()
		}
		e.pending[taskID] = append(e.pending[taskID], state)
		e.mu.Unlock()
	}
}

func (e *settledExecutor) Cleanup(ctx context.Context, input *a2asrv.ExecutorContext, result a2a.SendMessageResult, err error) {
	if cleaner, ok := e.AgentExecutor.(a2asrv.AgentExecutionCleaner); ok {
		cleaner.Cleanup(ctx, input, result, err)
	}
	state, ok := ctx.Value(executionKey{}).(*execution)
	if !ok {
		return
	}
	// End this call's activity on every path, after settlement when it settles.
	activity := e.detachIdle(state)
	defer activity.End()
	e.mu.Lock()
	state.cleaned = true
	version := state.boundary.Load()
	for _, call := range e.pending[input.TaskID] {
		if !call.cleaned {
			e.mu.Unlock()
			return
		}
		version = max(version, call.boundary.Load())
	}
	delete(e.pending, input.TaskID)
	e.mu.Unlock()
	if version == 0 {
		return
	}
	// Settlement retries within the store's retry budget instead of a shared
	// cleanup deadline, so it can outlast a controller restart.
	finish := context.WithoutCancel(ctx)
	// Export the final save before settlement permits suspension. The settlement
	// RPC's own span is flushed afterwards, but suspension can race that flush.
	if e.flush != nil {
		if err := e.flushWithin(finish); err != nil {
			logging.FromContext(finish).ErrorContext(finish, "flush telemetry before task settlement", "task_id", input.TaskID, "error", err)
		}
		defer func() {
			if err := e.flushWithin(finish); err != nil {
				logging.FromContext(finish).ErrorContext(finish, "flush telemetry after task settlement", "task_id", input.TaskID, "error", err)
			}
		}()
	}
	id, settleErr := e.store.sessionID()
	if settleErr == nil {
		request := &runtimev1.TaskStoreServiceSettleTaskRequest{SessionId: id, TaskId: string(input.TaskID), Version: version}
		settleErr = e.store.retry(finish, func(ctx context.Context) error {
			_, err := e.store.client.TaskStoreService().SettleTask(ctx, request, grpc.WaitForReady(true))
			return err
		})
	}
	if settleErr != nil {
		logging.FromContext(finish).ErrorContext(finish, "settle runtime task boundary", "task_id", input.TaskID, "error", settleErr)
		return
	}
	activity.Settled()
}

// OnReady runs before each readiness probe succeeds; see IdleMonitor.OnReady.
func (e *settledExecutor) OnReady() {
	e.idle.OnReady()
}

// Drain runs after SIGTERM while the servers keep serving, and returns when the
// process may exit. A runtime without a session identity is never suspended, so
// Drain returns at once. Otherwise it:
//   - refuses new sends,
//   - lets the in-flight turn finish, failing it once the drain timeout passes,
//   - reports the runtime idle, so the control plane suspends it.
//
// The idle monitor's activity decides when work has ended, as it does for idle
// suspension: each send and CancelTask stays active until Cleanup settles it.
// Exiting before that suspension would crash the Actor and lose the turn, so
// Drain then waits for ctx. It returns early when nothing will suspend the
// runtime.
func (e *settledExecutor) Drain(ctx context.Context) {
	if _, err := e.store.sessionID(); err != nil {
		return
	}
	e.mu.Lock()
	e.draining = true
	e.mu.Unlock()
	// Read after refusing sends, so no admission can follow it.
	quiet := e.idle.Inactive()
	deadline := time.NewTimer(e.drainTimeout)
	defer deadline.Stop()
	select {
	case <-quiet:
	case <-ctx.Done():
		return
	case <-deadline.C:
		e.cancelRunningTurns()
		select {
		case <-e.idle.Inactive():
		case <-ctx.Done():
			return
		}
	}
	// Ask the control plane to suspend this runtime. If it will not, because
	// the session is gone or the report failed for good, nothing will suspend
	// the runtime, so the process may exit now.
	if !e.idle.ReportNow(ctx) {
		return
	}
	// Otherwise keep serving: exiting before the suspension would crash the
	// Actor. The suspension stops this process, and Substrate kills it at the
	// end of the worker's drain budget if it never comes. ctx ends earlier only
	// on a second signal or a listener failure.
	<-ctx.Done()
}

// cancelRunningTurns cancels each running turn's agent run, the native
// executor this wrapper delegates to, and fails any turn whose agent run has
// yet to start.
func (e *settledExecutor) cancelRunningTurns() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.aborted = true
	for _, calls := range e.pending {
		for _, call := range calls {
			if call.abort != nil {
				call.abort(errDrainDeadline)
			}
		}
	}
}

// flushWithin bounds one flush: settlement's context has no deadline, and a
// flush callback may block until its context ends.
func (e *settledExecutor) flushWithin(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, telemetry.FlushTimeout)
	defer cancel()
	return e.flush(ctx)
}

func settledEvents(events iter.Seq2[a2a.Event, error]) iter.Seq2[a2a.Event, error] {
	return func(yield func(a2a.Event, error) bool) {
		var boundary a2a.Event
		for event, err := range events {
			if err != nil {
				yield(nil, err)
				return
			}
			if boundary != nil {
				yield(nil, fmt.Errorf("runtime emitted an event after its final boundary"))
				return
			}
			if boundaryEvent(event) {
				boundary = event
			} else if !yield(event, nil) {
				return
			}
		}
		if boundary != nil {
			yield(boundary, nil)
		}
	}
}

// boundaryEvent reports whether event ends a run: a terminal or waiting status.
func boundaryEvent(event a2a.Event) bool {
	var state a2a.TaskState
	switch value := event.(type) {
	case *a2a.Task:
		state = value.Status.State
	case *a2a.TaskStatusUpdateEvent:
		state = value.Status.State
	}
	return state.Terminal() || state == a2a.TaskStateInputRequired || state == a2a.TaskStateAuthRequired
}
