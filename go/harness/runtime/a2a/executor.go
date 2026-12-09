// Package a2a supervises Harness runtime turns behind kagent's private A2A
// service. Public Task persistence remains owned by the controller gateway.
package a2a

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"sync"
	"time"

	a2atype "github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2asrv"
	a2alog "github.com/a2aproject/a2a-go/v2/log"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	apia2a "github.com/kagent-dev/kagent/go/api/a2a"
	"github.com/kagent-dev/kagent/go/harness/runtime"
	"github.com/kagent-dev/kagent/go/pkg/tracing"
)

// Runner is the execution capability consumed by the A2A supervisor.
type Runner interface {
	Run(context.Context, runtime.Turn, runtime.EventSink) (runtime.Outcome, error)
}

// PendingRestorer recovers the Actor's private continuation after a DATA restore.
// It performs local reads only; runtime-specific recovery belongs to the runner.
type PendingRestorer interface {
	RestorePending() (taskID, contextID string, pending runtime.PendingTurn, err error)
}

// pendingTraceOrigin supplies optional correlation metadata from the same
// durable record as task ownership. Records written without tracing need none.
type pendingTraceOrigin interface {
	TraceOrigin() runtime.TraceOrigin
}

// ContinuationStore persists the one native conversation owned by an Actor.
// A2A contexts identify controller history; they do not select native sessions.
type ContinuationStore interface {
	Load() (string, bool, error)
	Bind(continuationID string) error
}

// Executor maps one native Harness conversation onto private A2A execution.
// Each Actor accepts only one active task so ordered native continuation and
// cancellation semantics remain unambiguous.
type Executor struct {
	runner       Runner
	continuation ContinuationStore
	telemetry    tracing.RuntimeTelemetry
	metrics      genAIMetrics

	mu sync.Mutex
	// state serializes access to the Actor's one native conversation. It also
	// identifies the component that currently owns native process cleanup:
	// nil -> active -> parked -> active, or parked -> canceling -> nil.
	state executorState
}

type executorState interface{ isExecutorState() }

type taskRef struct {
	taskID    a2atype.TaskID
	contextID string
}

type activeTask struct {
	taskRef
	// Execute closes done after Run or Resume has relinquished the native turn.
	// Cancel sets cancelRequested before interrupting the execution context.
	cancel          context.CancelFunc
	done            chan struct{}
	cancelRequested bool
	cancelErr       error // published to Cancel by closing done
}

// parkedTask owns the PendingTurn while its A2A task is waiting for input.
// origin is the invocation that started the task, so every later
// segment can record where the work it continues began.
type parkedTask struct {
	taskRef
	pending runtime.PendingTurn
	origin  trace.SpanContext
}

// abandonedTask owns a restored turn that cannot be resumed. It holds the
// Actor the same way a parked task does, so the one native conversation stays
// serialized, but admission refuses it and only Cancel consumes it.
type abandonedTask struct {
	taskRef
	pending runtime.PendingTurn
	origin  trace.SpanContext
}

// continuedTurn is the parked turn handed to the request that continues it.
type continuedTurn struct {
	pending runtime.PendingTurn
	origin  trace.SpanContext
}

// cancelingTask keeps the Actor occupied while PendingTurn.Cancel performs
// native RPC and process cleanup outside the executor mutex.
type cancelingTask struct {
	taskRef
	done chan struct{}
	err  error
}

func (*activeTask) isExecutorState()    {}
func (*parkedTask) isExecutorState()    {}
func (*abandonedTask) isExecutorState() {}
func (*cancelingTask) isExecutorState() {}

type executionSink struct {
	reqCtx         *a2asrv.ExecutorContext
	yield          func(a2atype.Event, error) bool
	continuation   ContinuationStore
	capture        *tracing.TextCapture
	captureLimit   int
	textArtifactID a2atype.ArtifactID
	lastPosition   time.Time
	owner          spanOwner
	tools          map[string]pendingTool
	ended          *endedTools
	// compiled names the model when the driver reports none.
	compiled tracing.RuntimeTelemetry
	// inferenceCalls and toolCalls count the agent's own calls in this segment.
	inferenceCalls, toolCalls int64
}

var (
	errBusy         = errors.New("runtime actor already has an active task")
	errYieldStopped = errors.New("A2A event consumer stopped")
)

// New constructs the shared executor used by native Harness implementations.
// The telemetry contract supplies the content-capture policy this executor
// enforces; its zero value leaves capture disabled.
func New(runner Runner, continuation ContinuationStore, telemetry tracing.RuntimeTelemetry) (*Executor, error) {
	if runner == nil || continuation == nil {
		return nil, fmt.Errorf("runner and continuation store are required")
	}
	if err := telemetry.Validate(); err != nil {
		return nil, fmt.Errorf("invalid runtime telemetry: %w", err)
	}
	metrics, err := newGenAIMetrics(tracing.Meter(runtimeScope), telemetry.AgentName)
	if err != nil {
		// Missing metrics must not stop the runtime, so the error is only reported.
		otel.Handle(fmt.Errorf("create GenAI metrics: %w", err))
	}
	return &Executor{runner: runner, continuation: continuation, telemetry: telemetry, metrics: metrics}, nil
}

// Execute validates and serializes one A2A request onto the native Runner.
func (e *Executor) Execute(ctx context.Context, reqCtx *a2asrv.ExecutorContext) iter.Seq2[a2atype.Event, error] {
	return func(yield func(a2atype.Event, error) bool) {
		// Execution owns invocation completion from here: a2a-go runs this
		// detached from the caller, so a unary response can be delivered while
		// the turn is still working.
		invocation := tracing.InvocationFromContext(ctx)
		if !invocation.Adopt() {
			// Nothing to record against: either tracing is not installed or the
			// caller disconnected before this execution started and the transport
			// already completed the invocation.
			invocation = nil
		}
		// The native process reports producer=runtime either way, so its spans are written even untraced.
		sink := &executionSink{reqCtx: reqCtx, yield: yield, continuation: e.continuation, owner: newSpanOwner(ctx, reqCtx, e.metrics), ended: newEndedTools(), compiled: e.telemetry}
		result := tracing.Result{}
		flushed, counted, ran := false, false, false
		endInvocation := func() {
			sink.endOpenTools()
			// A request the agent never ran, such as one rejected as busy, has no calls to count.
			if ran && !counted {
				counted = true
				e.metrics.recordInvocation(ctx, sink.inferenceCalls, sink.toolCalls)
			}
			invocation.SetAttributes(sink.captureAttributes(result)...)
			if _, err := invocation.End(ctx, result); err != nil {
				a2alog.Error(ctx, "failed to export A2A invocation traces", err)
			}
			// An invocation the transport already ended flushed before these spans existed.
			if invocation == nil && !flushed {
				flushed = true
				if err := tracing.InvocationFromContext(ctx).Flush(ctx); err != nil {
					a2alog.Error(ctx, "failed to flush runtime spans", err)
				}
			}
		}
		// Quiescent paths complete the invocation before yielding their event, so
		// the export happens while the Actor still runs. This covers the paths
		// that yield no quiescent event at all, such as cancellation and an
		// abandoned stream.
		defer endInvocation()
		// A panic in the runner is a defect, not an outcome. Record a fixed
		// category before the span is exported, never the recovered value, which
		// could carry provider content, then let the panic continue.
		defer func() {
			if recovered := recover(); recovered != nil {
				result = tracing.Result{Error: "runtime_panic"}
				endInvocation()
				panic(recovered)
			}
		}()
		// Failures that never publish a task event still export before the error
		// leaves the process, for the same reason the quiescent paths do.
		fail := func(category string, err error) {
			result.Error = category
			endInvocation()
			yield(nil, err)
		}
		// Identity is recorded before validation, so a rejected request still
		// says which conversation and task it belonged to.
		resuming := reqCtx != nil && reqCtx.StoredTask != nil && requiresInput(reqCtx.StoredTask.Status.State)
		if reqCtx != nil {
			invocation.SetAttributes(tracing.RequestIdentity(reqCtx.ContextID, string(reqCtx.TaskID), resuming)...)
		}

		turn, err := validateRequest(reqCtx)
		if err != nil {
			fail("invalid_request", err)
			return
		}
		// Capture the current turn's prompt only. A segment that answers an
		// approval or question carries a structured decision, not prompt text,
		// so it records no input messages at all.
		if limit := e.captureLimit(invocation); limit > 0 {
			sink.capture, sink.captureLimit = tracing.NewTextCapture(limit), limit
			if turn.Prompt != "" {
				text, truncated := tracing.BoundedText(turn.Prompt, limit)
				invocation.SetAttributes(
					attribute.String(tracing.AttributeInputMessages, tracing.InputMessages(text)),
					attribute.Bool(tracing.AttributeInputTruncated, truncated),
				)
			}
		}

		continuationID, _, err := e.continuation.Load()
		if err != nil {
			fail("continuation_unavailable", err)
			return
		}
		runCtx, cancel := context.WithCancel(ctx)
		active := &activeTask{
			taskRef: taskRef{taskID: reqCtx.TaskID, contextID: reqCtx.ContextID},
			cancel:  cancel,
			done:    make(chan struct{}),
		}
		continued, err := e.activate(active, resuming)
		if err != nil {
			cancel()
			fail("actor_unavailable", err)
			return
		}
		if continued != nil && continued.origin.IsValid() {
			// A link states that this segment continues work another invocation
			// started. It does not reparent spans or transfer ownership of the
			// token usage recorded under the originating segment.
			invocation.AddLink(trace.Link{
				SpanContext: continued.origin,
				Attributes:  []attribute.KeyValue{attribute.String(tracing.AttributeLinkRelationship, tracing.RelationshipResumeOrigin)},
			})
		}
		// Keep the task's initial invocation as the origin across repeated pauses.
		// New native turns retain the current invocation's execution context.
		origin := invocation.SpanContext()
		if continued != nil && continued.origin.IsValid() {
			origin = continued.origin
		}
		var finishOnce sync.Once
		finishedCanceled := false
		// Finish tracing before releasing a caller waiting for cancellation.
		releaseCanceled := func() {
			result = tracing.Result{
				TaskState: string(a2atype.TaskStateCanceled), Disposition: tracing.DispositionCanceled,
			}
			if active.cancelErr != nil {
				result = tracing.Result{Error: "cancellation_cleanup_failed", Disposition: tracing.DispositionInterrupted}
			}
			endInvocation()
		}
		// Exactly one exit path either releases the Actor or parks the native
		// handle. The deferred release covers every early return.
		release := func() bool {
			finishOnce.Do(func() {
				cancel()
				finishedCanceled = e.deactivate(active)
				if finishedCanceled {
					releaseCanceled()
				}
				close(active.done)
			})
			return finishedCanceled
		}
		park := func(pending runtime.PendingTurn) bool {
			parked := false
			finishOnce.Do(func() {
				cancel()
				parked = e.park(active, pending, origin)
				if !parked {
					active.cancelErr = pending.Cancel(context.Background(), sink)
					if e.deactivate(active) {
						releaseCanceled()
					}
				}
				close(active.done)
			})
			return parked
		}
		defer release()
		// The SDK closes the active event pipe when Execute returns. Publish
		// a cancellation claimed by Cancel on this stream before it closes.
		finish := func() bool {
			if !release() {
				return false
			}
			yieldCancellation(ctx, reqCtx, active.cancelErr, yield)
			return true
		}

		if !yield(a2atype.NewStatusUpdateEvent(reqCtx, a2atype.TaskStateWorking, nil), nil) {
			result.Disposition = tracing.DispositionAbandoned
			return
		}
		turn.ContinuationID = continuationID
		turn.TaskID, turn.ContextID = string(reqCtx.TaskID), reqCtx.ContextID
		turn.Origin = runtime.NewTraceOrigin(origin)
		var outcome runtime.Outcome
		var runErr error
		// activate returns a handle only when this request continues the task
		// currently waiting for input. New turns enter through Runner.Run.
		ran = true
		if continued == nil {
			outcome, runErr = e.runner.Run(runCtx, turn, sink)
		} else {
			outcome, runErr = continued.pending.Resume(runCtx, turn.InputResponse, sink)
		}
		var cancellationErr *runtime.CancellationError
		if errors.As(runErr, &cancellationErr) {
			active.cancelErr = cancellationErr
		}
		if errors.Is(runErr, errYieldStopped) {
			// The A2A event consumer stopped accepting events before execution
			// finished. That is not a cancellation the client requested, so it is
			// not reported as one.
			result.Disposition = tracing.DispositionAbandoned
			return
		}
		if runCtx.Err() != nil && (errors.Is(runErr, context.Canceled) || errors.Is(runErr, context.DeadlineExceeded)) && !errors.Is(runErr, runtime.ErrSessionAbandoned) {
			// A dependency timeout alone is a runtime failure.
			if !finish() {
				result.Disposition = tracing.DispositionInterrupted
			}
			endInvocation()
			return
		}
		if runErr != nil {
			a2alog.Error(ctx, "Harness runtime execution failed", runErr)
			if finish() {
				return
			}
			result = tracing.Result{TaskState: string(a2atype.TaskStateFailed), Error: "runtime_error"}
			endInvocation()
			failureMessage := "Harness runtime execution failed"
			if errors.Is(runErr, runtime.ErrSessionAbandoned) {
				failureMessage = runtime.ErrSessionAbandoned.Error()
			}
			message := taskMessage(reqCtx, failureMessage)
			apia2a.SetTimelinePosition(message, sink.nextTimelinePosition())
			yield(a2atype.NewStatusUpdateEvent(reqCtx, a2atype.TaskStateFailed, message), nil)
			return
		}
		if outcome.Failure != nil && outcome.Pending != nil {
			if err := outcome.Pending.Cancel(context.Background(), sink); err != nil {
				a2alog.Error(ctx, "failed to cancel the runtime turn", err)
			}
			if finish() {
				return
			}
			fail("invalid_runtime_outcome", fmt.Errorf("runtime returned both a failure and a pending turn"))
			return
		}

		if outcome.Pending != nil {
			message, err := inputRequiredMessage(reqCtx, outcome.Pending.Request())
			if err != nil {
				if err := outcome.Pending.Cancel(context.Background(), sink); err != nil {
					a2alog.Error(ctx, "failed to cancel the runtime turn", err)
				}
				fail("invalid_input_request", err)
				return
			}
			// Reserve the durable continuation in executor state before telling the
			// caller that it can submit a response or cancellation.
			// The gated call has not executed. Other open spans end at this boundary.
			if approval, ok := outcome.Pending.Request().(*runtime.ApprovalRequest); ok {
				delete(sink.tools, approval.CallID)
			}
			if !park(outcome.Pending) {
				yieldCancellation(ctx, reqCtx, active.cancelErr, yield)
				return
			}
			result = tracing.Result{TaskState: string(a2atype.TaskStateInputRequired)}
			endInvocation()
			apia2a.SetTimelinePosition(message, sink.nextTimelinePosition())
			yield(a2atype.NewStatusUpdateEvent(reqCtx, a2atype.TaskStateInputRequired, message), nil)
			return
		}
		if finish() {
			return
		}
		// Reap the runtime process and release the Actor's active-task slot before
		// publishing a terminal state. A client may submit its next turn as soon
		// as it observes this event.
		if outcome.Failure == nil {
			result = tracing.Result{TaskState: string(a2atype.TaskStateCompleted)}
			endInvocation()
			yield(a2atype.NewStatusUpdateEvent(reqCtx, a2atype.TaskStateCompleted, nil), nil)
			return
		}
		result = tracing.Result{TaskState: string(a2atype.TaskStateFailed), Error: "runtime_failure"}
		endInvocation()
		message := taskMessage(reqCtx, safeFailure(outcome.Failure.Message))
		apia2a.SetTimelinePosition(message, sink.nextTimelinePosition())
		yield(a2atype.NewStatusUpdateEvent(reqCtx, a2atype.TaskStateFailed, message), nil)
	}
}

// captureLimit is the byte budget for this segment's content. It is zero unless
// the compiler enabled capture and the invocation retains what it is given, so
// a disabled or unsampled request allocates no collector at all.
func (e *Executor) captureLimit(invocation *tracing.Invocation) int {
	if !invocation.IsRecording() {
		return 0
	}
	return e.telemetry.CaptureLimit()
}

// captureAttributes reports the text this segment produced, with the finish
// reason the conventions require on an output message. Absent attributes mean
// capture is disabled; a message with empty text means the segment produced
// none.
func (s *executionSink) captureAttributes(result tracing.Result) []attribute.KeyValue {
	if s.capture == nil {
		return nil
	}
	return []attribute.KeyValue{
		attribute.String(tracing.AttributeOutputMessages, tracing.OutputMessages(s.capture.Text(), finishReason(result))),
		attribute.Bool(tracing.AttributeOutputTruncated, s.capture.Truncated()),
	}
}

// finishReason maps a segment outcome onto the GenAI conventions' finish
// reason. Both harnesses park only at a tool call that needs a decision or an
// answer, so a segment waiting for input finished at a tool call. A
// disposition the conventions do not enumerate is recorded under its own name.
func finishReason(result tracing.Result) string {
	switch {
	case result.Error != "":
		return tracing.FinishReasonError
	case result.Disposition != "":
		return result.Disposition
	case result.TaskState == string(a2atype.TaskStateInputRequired):
		return tracing.FinishReasonToolCall
	default:
		return tracing.FinishReasonStop
	}
}

func (s *executionSink) SessionStarted(event runtime.SessionStarted) error {
	if event.ContinuationID == "" {
		return fmt.Errorf("runtime continuation ID is required")
	}
	if err := s.continuation.Bind(event.ContinuationID); err != nil {
		return fmt.Errorf("persist runtime continuation: %w", err)
	}
	return nil
}

func (s *executionSink) TextDelta(event runtime.TextDelta) error {
	if event.Text == "" {
		return nil
	}
	// Capture keeps only the first bounded slice of this segment's text. Every
	// delta still reaches the caller in full.
	s.capture.Append(event.Text)
	var update *a2atype.TaskArtifactUpdateEvent
	if s.textArtifactID == "" {
		update = a2atype.NewArtifactEvent(s.reqCtx, a2atype.NewTextPart(event.Text))
		s.textArtifactID = update.Artifact.ID
		apia2a.SetTimelinePosition(update.Artifact, s.nextTimelinePosition())
	} else {
		update = a2atype.NewArtifactUpdateEvent(s.reqCtx, s.textArtifactID, a2atype.NewTextPart(event.Text))
	}
	if !s.yield(update, nil) {
		return errYieldStopped
	}
	return nil
}

func (s *executionSink) ToolCall(event runtime.ToolCall) error {
	part, err := toolCallPart(event)
	if err != nil {
		return err
	}
	if event.ParentToolID == "" || event.ParentToolID == event.ID {
		s.toolCalls++
	}
	s.startToolSpan(event)
	return s.emitToolArtifact(part)
}

func (s *executionSink) ToolResult(event runtime.ToolResult) error {
	part, err := toolResultPart(event)
	if err != nil {
		return err
	}
	s.endToolSpan(event)
	return s.emitToolArtifact(part)
}

func (s *executionSink) emitToolArtifact(part *a2atype.Part) error {
	// Append relates deltas within one contiguous text run. Tool activity closes
	// that run and is an agent-produced artifact of its own, matching the Go ADK's
	// OutputArtifactPerEvent representation.
	s.textArtifactID = ""
	update := a2atype.NewArtifactEvent(s.reqCtx, part)
	update.LastChunk = true
	apia2a.SetTimelinePosition(update.Artifact, s.nextTimelinePosition())
	if !s.yield(update, nil) {
		return errYieldStopped
	}
	return nil
}

func (s *executionSink) nextTimelinePosition() time.Time {
	position := time.Now().UTC()
	if !position.After(s.lastPosition) {
		position = s.lastPosition.Add(time.Nanosecond)
	}
	s.lastPosition = position
	return position
}

func toolCallPart(event runtime.ToolCall) (*a2atype.Part, error) {
	if event.ID == "" || event.Name == "" {
		return nil, fmt.Errorf("runtime tool call requires an ID and name")
	}
	args := event.Arguments
	if args == nil {
		args = map[string]any{}
	}
	return apia2a.NewToolCallPart(event.ID, event.Name, args), nil
}

func toolResultPart(event runtime.ToolResult) (*a2atype.Part, error) {
	if event.ID == "" || event.Name == "" {
		return nil, fmt.Errorf("runtime tool result requires an ID and name")
	}
	// Runtime results may be SDK structs. A2A persistence and artifact copies
	// require JSON values rather than concrete Go types inside interface fields.
	data, err := json.Marshal(event.Result)
	if err != nil {
		return nil, fmt.Errorf("encode runtime tool result: %w", err)
	}
	var result any
	if err := json.Unmarshal(data, &result); err != nil {
		return nil, fmt.Errorf("decode runtime tool result: %w", err)
	}
	response := map[string]any{"result": result}
	if event.IsError {
		response["isError"] = true
	}
	return apia2a.NewToolResultPart(event.ID, event.Name, response), nil
}

func taskMessage(reqCtx *a2asrv.ExecutorContext, text string) *a2atype.Message {
	message := a2atype.NewMessage(a2atype.MessageRoleAgent, a2atype.NewTextPart(text))
	message.TaskID, message.ContextID = reqCtx.TaskID, reqCtx.ContextID
	return message
}

func inputRequiredMessage(reqCtx *a2asrv.ExecutorContext, request runtime.InputRequest) (*a2atype.Message, error) {
	switch request := request.(type) {
	case *runtime.ApprovalRequest:
		if request.ID == "" || request.CallID == "" || request.Name == "" {
			return nil, fmt.Errorf("runtime tool approval request is incomplete")
		}
		message := taskMessage(reqCtx, request.Hint)
		if err := apia2a.AttachHITL(message, apia2a.ToolApprovalRequest{
			Type:  apia2a.HITLTypeToolApprovalRequest,
			Tools: []apia2a.HITLTool{{ID: request.ID, CallID: request.CallID, Name: request.Name, Args: request.Args}},
		}); err != nil {
			return nil, err
		}
		return message, nil
	case *runtime.AskUserRequest:
		if request.ID == "" || len(request.Questions) == 0 {
			return nil, fmt.Errorf("runtime ask-user request is incomplete")
		}
		questions := make([]apia2a.HITLQuestion, 0, len(request.Questions))
		for _, question := range request.Questions {
			if question.Question == "" {
				return nil, fmt.Errorf("runtime ask-user request contains an empty question")
			}
			questions = append(questions, apia2a.HITLQuestion{
				Question: question.Question,
				Choices:  append([]string(nil), question.Choices...),
				Multiple: question.Multiple,
			})
		}
		message := taskMessage(reqCtx, request.Hint)
		if err := apia2a.AttachHITL(message, apia2a.AskUserRequest{
			Type: apia2a.HITLTypeAskUserRequest, ID: request.ID, Questions: questions,
		}); err != nil {
			return nil, err
		}
		return message, nil
	default:
		return nil, fmt.Errorf("runtime returned unsupported input request %T", request)
	}
}

// Cancel stops the matching active or parked task and waits for its Runner to exit.
func (e *Executor) Cancel(ctx context.Context, reqCtx *a2asrv.ExecutorContext) iter.Seq2[a2atype.Event, error] {
	return func(yield func(a2atype.Event, error) bool) {
		if reqCtx == nil || reqCtx.TaskID == "" || reqCtx.ContextID == "" {
			yield(nil, fmt.Errorf("task ID and context ID are required for cancellation"))
			return
		}
		ref := taskRef{taskID: reqCtx.TaskID, contextID: reqCtx.ContextID}
		e.mu.Lock()
		if err := e.restorePending(); err != nil {
			e.mu.Unlock()
			yield(nil, err)
			return
		}
		switch state := e.state.(type) {
		case *activeTask:
			if !state.matches(ref) {
				e.mu.Unlock()
				yield(nil, fmt.Errorf("cancellation does not match the active task"))
				return
			}
			state.cancelRequested = true
			state.cancel()
			done := state.done
			e.mu.Unlock()
			select {
			case <-done:
				if state.cancelErr != nil {
					yield(nil, state.cancelErr)
				}
			case <-ctx.Done():
				yield(nil, ctx.Err())
			}
			return
		case *parkedTask:
			if !state.matches(ref) {
				e.mu.Unlock()
				yield(nil, fmt.Errorf("cancellation does not match the parked task"))
				return
			}
			e.cancelPending(ctx, reqCtx, ref, state.pending, yield)
			return
		case *abandonedTask:
			// Cancel is the one operation left on a turn that cannot be
			// replayed. Without it the task stays active for as long as the
			// Actor does, and its session cannot be deleted.
			if !state.matches(ref) {
				e.mu.Unlock()
				yield(nil, fmt.Errorf("cancellation does not match the abandoned task"))
				return
			}
			e.cancelPending(ctx, reqCtx, ref, state.pending, yield)
			return
		case *cancelingTask:
			if !state.matches(ref) {
				e.mu.Unlock()
				yield(nil, fmt.Errorf("cancellation does not match the task being canceled"))
				return
			}
			done := state.done
			e.mu.Unlock()
			select {
			case <-done:
				yieldCancellation(ctx, reqCtx, state.err, yield)
			case <-ctx.Done():
				yield(nil, ctx.Err())
			}
			return
		case nil:
			e.mu.Unlock()
			return
		default:
			e.mu.Unlock()
			yield(nil, fmt.Errorf("runtime actor has an invalid task state"))
		}
	}
}

func yieldCancellation(ctx context.Context, reqCtx *a2asrv.ExecutorContext, knownErr error, yield func(a2atype.Event, error) bool) {
	if err := ctx.Err(); err != nil {
		yield(nil, err)
		return
	}
	if knownErr != nil {
		yield(nil, knownErr)
		return
	}
	yield(a2atype.NewStatusUpdateEvent(reqCtx, a2atype.TaskStateCanceled, nil), nil)
}

// cancelPending ends a turn the executor holds but is not running. It is
// called with the executor mutex held and releases it: the native cleanup
// behind Cancel performs RPC and process work that must not hold the lock.
func (e *Executor) cancelPending(ctx context.Context, reqCtx *a2asrv.ExecutorContext, ref taskRef, pending runtime.PendingTurn, yield func(a2atype.Event, error) bool) {
	canceling := &cancelingTask{taskRef: ref, done: make(chan struct{})}
	e.state = canceling
	e.mu.Unlock()

	sink := &executionSink{owner: newSpanOwner(ctx, reqCtx, e.metrics), ended: newEndedTools(), compiled: e.telemetry}
	err := pending.Cancel(ctx, sink)
	if flushErr := tracing.InvocationFromContext(ctx).Flush(ctx); flushErr != nil {
		a2alog.Error(ctx, "failed to flush cancellation traces", flushErr)
	}
	e.mu.Lock()
	canceling.err = err
	if e.state == canceling {
		e.state = nil
	}
	close(canceling.done)
	e.mu.Unlock()
	yieldCancellation(ctx, reqCtx, err, yield)
}

func (r taskRef) matches(other taskRef) bool {
	return r.taskID == other.taskID && r.contextID == other.contextID
}

// ReservedTaskID identifies the approval that holds this native session. The
// runtime TaskStore uses it to reject unrelated input before committing history.
// Active work is independently serialized by durable admission and activate.
func (e *Executor) ReservedTaskID() (a2atype.TaskID, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.restorePending(); err != nil {
		return "", err
	}
	switch task := e.state.(type) {
	case *parkedTask:
		return task.taskID, nil
	case *abandonedTask:
		// No input can be committed against this task, not even its own answer,
		// so the store is told the same thing admission tells the caller.
		return "", runtime.ErrSessionAbandoned
	}
	return "", nil
}

// activate claims the Actor for task. It returns a continued turn only when
// this request continues the task currently waiting for input.
func (e *Executor) activate(task *activeTask, resuming bool) (*continuedTurn, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.restorePending(); err != nil {
		return nil, err
	}
	switch state := e.state.(type) {
	case nil:
		if resuming {
			return nil, fmt.Errorf("runtime has no parked turn to continue")
		}
		e.state = task
		return nil, nil
	case *parkedTask:
		if !resuming {
			return nil, errBusy
		}
		if !state.matches(task.taskRef) {
			return nil, fmt.Errorf("continuation does not match the parked task")
		}
		e.state = task
		return &continuedTurn{pending: state.pending, origin: state.origin}, nil
	case *abandonedTask:
		// A restored turn the runtime refuses to replay. It reads the same to a
		// caller as it did before the handle was kept: the work cannot continue
		// here, whether this request answers it or starts something new.
		return nil, runtime.ErrSessionAbandoned
	default:
		return nil, errBusy
	}
}

// restorePending runs under mu before admission. Reloading an idle executor is
// intentional: Substrate may replace its data directory after construction.
func (e *Executor) restorePending() error {
	if e.state != nil {
		return nil
	}
	restorer, ok := e.runner.(PendingRestorer)
	if !ok {
		return nil
	}
	taskID, contextID, pending, err := restorer.RestorePending()
	if err != nil {
		return fmt.Errorf("restore runtime pending turn: %w", err)
	}
	if pending == nil {
		if taskID != "" || contextID != "" {
			return fmt.Errorf("restored runtime task has no pending turn")
		}
		return nil
	}
	if taskID == "" || contextID == "" {
		return fmt.Errorf("restored runtime pending turn has no task identity")
	}
	var origin trace.SpanContext
	if traced, ok := pending.(pendingTraceOrigin); ok {
		origin = traced.TraceOrigin().SpanContext()
	}
	ref := taskRef{taskID: a2atype.TaskID(taskID), contextID: contextID}
	if _, abandoned := pending.(runtime.AbandonedTurn); abandoned {
		// The runtime cannot replay this turn, so the task it belongs to is over
		// in every way but being told so. Admission still refuses it; only
		// cancellation can end it.
		e.state = &abandonedTask{taskRef: ref, pending: pending, origin: origin}
		return nil
	}
	e.state = &parkedTask{taskRef: ref, pending: pending, origin: origin}
	return nil
}

func (e *Executor) park(task *activeTask, pending runtime.PendingTurn, origin trace.SpanContext) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.state != task {
		return false
	}
	if task.cancelRequested {
		// Cancellation won while the runtime was producing its input request.
		// Keep the task active until the caller cancels the newly returned handle.
		return false
	}
	e.state = &parkedTask{taskRef: task.taskRef, pending: pending, origin: origin}
	return true
}

func (e *Executor) deactivate(task *activeTask) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.state == task {
		e.state = nil
	}
	return task.cancelRequested
}

func validateRequest(reqCtx *a2asrv.ExecutorContext) (runtime.Turn, error) {
	if reqCtx == nil || reqCtx.Message == nil {
		return runtime.Turn{}, fmt.Errorf("A2A request message is required")
	}
	if reqCtx.TaskID == "" || reqCtx.ContextID == "" {
		return runtime.Turn{}, fmt.Errorf("task ID and context ID are required")
	}
	if reqCtx.Message.Role != a2atype.MessageRoleUser {
		return runtime.Turn{}, fmt.Errorf("harness runtime accepts only user messages")
	}
	if reqCtx.StoredTask != nil && requiresInput(reqCtx.StoredTask.Status.State) {
		approvalRequest, err := apia2a.ParseToolApprovalRequest(reqCtx.StoredTask.Status.Message)
		if err != nil {
			return runtime.Turn{}, err
		}
		if approvalRequest != nil {
			response, err := apia2a.ParseToolApprovalResponse(reqCtx.Message)
			if err != nil {
				return runtime.Turn{}, err
			}
			if err := apia2a.ValidateToolApprovalResponse(approvalRequest, response); err != nil {
				return runtime.Turn{}, err
			}
			if len(response.Approvals) != 1 {
				return runtime.Turn{}, fmt.Errorf("runtime requires a single tool approval decision")
			}
			decision := response.Approvals[0]
			return runtime.Turn{InputResponse: &runtime.ApprovalDecision{
				ID: decision.ID, Approved: decision.Approved, RejectionReason: decision.RejectionReason,
			}}, nil
		}
		askRequest, err := apia2a.ParseAskUserRequest(reqCtx.StoredTask.Status.Message)
		if err != nil {
			return runtime.Turn{}, err
		}
		if askRequest == nil {
			return runtime.Turn{}, fmt.Errorf("stored input-required task has no supported request")
		}
		response, err := apia2a.ParseAskUserResponse(reqCtx.Message)
		if err != nil {
			return runtime.Turn{}, err
		}
		if err := apia2a.ValidateAskUserResponse(askRequest, response); err != nil {
			return runtime.Turn{}, err
		}
		answers := make([][]string, len(response.Answers))
		for index, answer := range response.Answers {
			answers[index] = append([]string(nil), answer.Answer...)
		}
		return runtime.Turn{InputResponse: &runtime.AskUserResponse{ID: response.ID, Answers: answers}}, nil
	}
	if len(reqCtx.Message.Parts) != 1 || reqCtx.Message.Parts[0] == nil {
		return runtime.Turn{}, fmt.Errorf("harness runtime accepts exactly one user text part")
	}
	text := reqCtx.Message.Parts[0].Text()
	if text == "" {
		return runtime.Turn{}, fmt.Errorf("harness runtime accepts a non-empty text part")
	}
	return runtime.Turn{Prompt: text}, nil
}

func requiresInput(state a2atype.TaskState) bool {
	return state == a2atype.TaskStateInputRequired || state == a2atype.TaskStateAuthRequired
}

func safeFailure(message string) string {
	if message == "" || len(message) > 512 {
		return "Harness runtime execution failed"
	}
	return message
}

var _ runtime.EventSink = (*executionSink)(nil)
var _ a2asrv.AgentExecutor = (*Executor)(nil)
