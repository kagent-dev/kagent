package a2agateway

import (
	"context"
	"errors"
	"iter"
	"sync"
	"time"

	a2atype "github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2aclient"
	"github.com/a2aproject/a2a-go/v2/a2asrv"
	"github.com/google/uuid"
	"k8s.io/apimachinery/pkg/types"

	apia2a "github.com/kagent-dev/kagent/go/api/a2a"
	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
	sessionsvc "github.com/kagent-dev/kagent/go/core/internal/service/session"
	"github.com/kagent-dev/kagent/go/pkg/logging"
)

// runtimeDrainTimeout bounds the wait for a terminal stream to finish exporting
// its request telemetry before the gateway closes the observation connection.
const runtimeDrainTimeout = 2 * time.Second

const blockingReplayWait = 30 * time.Second

func (g *Gateway) cancelTask(ctx context.Context, agent types.NamespacedName, req *a2atype.CancelTaskRequest) (*a2atype.Task, error) {
	if req == nil {
		return nil, a2atype.ErrInvalidParams
	}
	session, task, err := g.interactions.PrepareCancelTask(ctx, agent, req)
	if err != nil {
		return nil, err
	}
	if task.Status.State.Terminal() {
		return task, nil
	}
	client, err := g.dial(ctx, session)
	if err != nil {
		return nil, err
	}
	closeRuntime := sync.OnceValue(client.Destroy)
	defer closeRuntime()
	result, err := client.CancelTask(ctx, req)
	if err != nil {
		_ = closeRuntime()
		// Cancellation can wake an actor that waits for input. Finish an
		// interrupted resume so the runtime can report its idle wakeup.
		g.interactions.QueueResumeRecovery(ctx, session)
		if ctx.Err() == nil {
			if recovered, recoverErr := recoverBoundary(g.interactions.GetCancelResult(ctx, agent, req.ID)); recoverErr != nil || (recovered != nil && recovered.Status.State.Terminal()) {
				return recovered, recoverErr
			}
		}
		return nil, err
	}
	// Release this observation connection before waiting for native cleanup.
	if err := closeRuntime(); err != nil {
		return nil, err
	}
	if result != nil && isQuiescent(result.Status.State) {
		return g.interactions.GetCancelResult(ctx, agent, req.ID)
	}
	return result, nil
}

func (g *Gateway) sendMessage(ctx context.Context, agent types.NamespacedName, req *a2atype.SendMessageRequest) (result a2atype.SendMessageResult, err error) {
	var immediate bool
	var historyLength *int
	if req != nil && req.Config != nil {
		historyLength = req.Config.HistoryLength
		immediate = req.Config.ReturnImmediately
	}
	prepared, err := g.interactions.PrepareSend(ctx, agent, req)
	if err != nil {
		return nil, err
	}
	session, dispatchID := prepared.Session, prepared.DispatchID
	if task := prepared.AcceptedTask; task != nil {
		if immediate {
			return task, nil
		}
		waitCtx, cancel := context.WithTimeoutCause(ctx, blockingReplayWait, errReplayWaitExpired)
		defer cancel()
		stored, err := g.awaitTaskCompletion(waitCtx, agent, req.Message, task.ID, historyLength)
		if err != nil {
			if errors.Is(err, context.DeadlineExceeded) && context.Cause(waitCtx) == errReplayWaitExpired {
				return nil, a2atype.NewError(a2atype.ErrInternalError, "message was accepted but the blocking replay wait expired; check the task for its result").
					WithErrorInfoMeta(map[string]string{
						"reason": "KAGENT_REPLAY_WAIT_EXPIRED",
						"taskId": string(task.ID),
					})
			}
			return nil, err
		}
		return stored, nil
	}
	ctx = a2aclient.AttachServiceParams(ctx, dispatchParams(ctx, prepared))
	// A local dial failure starts no RPC, so it cannot interrupt a resume.
	dialed := false
	finish := sync.OnceValue(func() error { return g.finishSend(ctx, agent, req.Message, dispatchID, err, dialed && err != nil) })
	defer finish()
	client, err := g.dial(ctx, session)
	if err != nil {
		return nil, err
	}
	dialed = true
	closeRuntime := sync.OnceValue(client.Destroy)
	defer closeRuntime()
	result, err = client.SendMessage(ctx, req)
	if err != nil {
		_ = closeRuntime()
		err = finish()
		// Native settlement can pause the runtime before its unary response is
		// delivered. Recover only this accepted input's durable boundary.
		// The gRPC SDK maps proxy connection failures to A2A InternalError.
		// Preserve explicit protocol rejections, including unwrapped sentinels.
		if ctx.Err() == nil && a2atype.ErrorReason(err) == a2atype.ErrorReason(a2atype.ErrInternalError) {
			if task, readErr := g.interactions.GetTaskByMessage(ctx, agent, req.Message); readErr == nil {
				if recovered, recoverErr := recoverBoundary(g.interactions.GetSendResult(ctx, agent, req.Message, task.ID, historyLength)); recovered != nil || recoverErr != nil {
					return recovered, recoverErr
				}
			}
		}
		return nil, err
	}
	if task, ok := result.(*a2atype.Task); ok && isQuiescent(task.Status.State) {
		if err := closeRuntime(); err != nil {
			return nil, err
		}
		stored, err := g.interactions.GetSendResult(ctx, agent, req.Message, task.ID, historyLength)
		if err != nil {
			return nil, err
		}
		return stored, nil
	}
	return result, nil
}

func (g *Gateway) subscribeToTask(ctx context.Context, agent types.NamespacedName, req *a2atype.SubscribeToTaskRequest) iter.Seq2[a2atype.Event, error] {
	if req == nil {
		return errorEvents(a2atype.ErrInvalidParams)
	}
	session, task, err := g.interactions.PrepareTaskSubscription(ctx, agent, req)
	if err != nil {
		return errorEvents(err)
	}
	if isQuiescent(task.Status.State) {
		return func(yield func(a2atype.Event, error) bool) { yield(task, nil) }
	}
	client, err := g.dial(ctx, session)
	if err != nil {
		return errorEvents(err)
	}
	// The SDK subscription supplies its own initial task and later events.
	// Do not concatenate an unrelated stored snapshot with that live stream.
	return g.observe(ctx, agent, session, req.ID, nil, nil, sync.OnceValue(client.Destroy), client.SubscribeToTask(ctx, req))
}

func (g *Gateway) sendStreamingMessage(ctx context.Context, agent types.NamespacedName, req *a2atype.SendMessageRequest) iter.Seq2[a2atype.Event, error] {
	return func(yield func(a2atype.Event, error) bool) {
		// Reserve only when the caller starts consuming: an unused iterator must
		// not block lifecycle work with an undispatched reservation.
		prepared, err := g.interactions.PrepareSend(ctx, agent, req)
		if err != nil {
			yield(nil, err)
			return
		}
		session, dispatchID := prepared.Session, prepared.DispatchID
		var historyLength *int
		if req.Config != nil {
			historyLength = req.Config.HistoryLength
		}
		if task := prepared.AcceptedTask; task != nil {
			if isQuiescent(task.Status.State) {
				yield(task, nil)
				return
			}
			g.subscribeToTask(ctx, agent, &a2atype.SubscribeToTaskRequest{ID: task.ID})(yield)
			return
		}
		ctx := a2aclient.AttachServiceParams(ctx, dispatchParams(ctx, prepared))
		// Stopping observation before a boundary is cancellation, even when the
		// caller stops iterating without canceling its context.
		sendErr, dialed := error(context.Canceled), false
		finish := sync.OnceValue(func() error {
			return g.finishSend(ctx, agent, req.Message, dispatchID, sendErr, dialed && sendErr != nil)
		})
		defer finish()
		client, err := g.dial(ctx, session)
		if err != nil {
			sendErr = err
			yield(nil, err)
			return
		}
		dialed = true
		// observe closes the router connection before finish revokes the dispatch.
		closeRuntime := sync.OnceValue(client.Destroy)
		for event, err := range g.observe(ctx, agent, session, req.Message.TaskID, req.Message, historyLength, closeRuntime, client.SendStreamingMessage(ctx, req)) {
			sendErr = err
			if err != nil {
				_ = closeRuntime()
				err = finish()
			}
			if !yield(event, err) {
				if err == nil && !isQuiescent(eventTaskState(event)) {
					sendErr = context.Canceled
				}
				return
			}
		}
	}
}

// finishSend revokes the attempt even after the caller disconnects. Callers
// close the router connection first, so the router stops a pending resume
// before recovery inspects the actor. A failed actor call is retryable only if
// persistence proves the input was not accepted.
func (g *Gateway) finishSend(ctx context.Context, agent types.NamespacedName, message *a2atype.Message, id uuid.UUID, sendErr error, deliveryFailed bool) error {
	callerGone := ctx.Err() != nil
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	revoked, err := g.interactions.RevokeSend(ctx, agent, message, id, deliveryFailed)
	if err != nil {
		logging.FromContext(ctx).ErrorContext(ctx, "release runtime dispatch", "session_id", message.ContextID, "error", err)
	} else if revoked && sendErr != nil {
		switch {
		case runtimeDraining(sendErr):
			// The runtime is healthy and will be suspended, so the retry resumes
			// it on another worker. Recovery would revert a healthy session.
			return sessionsvc.ErrSendNotAccepted
		case a2atype.ErrorReason(sendErr) == a2atype.ErrorReason(a2atype.ErrInternalError):
			return g.interactions.RecoverRejectedSend(ctx, agent, message)
		}
	} else if !callerGone && runtimeConnectionLost(sendErr) {
		// The runtime may have accepted the input, so the turn is not retryable;
		// say whether it crashed instead of passing on the router's failure.
		return g.lostRuntimeError(ctx, agent, message, sendErr)
	}
	return sendErr
}

// lostRuntimeError names the failure of a send that got no result from the
// runtime: ErrRuntimeCrashed once Substrate confirms the crash, and otherwise
// sendErr, because the turn may still be running. A timeout already says that and
// keeps its status; an internal failure gains ReasonRuntimeUnavailable. A crash
// that cannot be read counts as unconfirmed.
func (g *Gateway) lostRuntimeError(ctx context.Context, agent types.NamespacedName, message *a2atype.Message, sendErr error) error {
	crashed, err := g.interactions.RuntimeCrashed(ctx, agent, message)
	switch {
	case err != nil:
		logging.FromContext(ctx).WarnContext(ctx, "observe runtime after a lost send", "session_id", message.ContextID, "error", err)
	case crashed:
		return sessionsvc.ErrRuntimeCrashed
	}
	if errors.Is(sendErr, context.DeadlineExceeded) {
		return sendErr
	}
	return a2atype.NewError(a2atype.ErrInternalError, sendErr.Error()).
		WithErrorInfoMeta(map[string]string{"reason": sessionsvc.ReasonRuntimeUnavailable})
}

// runtimeConnectionLost reports whether err shows that a send the runtime may
// have accepted got no result: an internal failure or a deadline that carries no
// A2A reason. That is a broken connection or the router's own timeout, and also a
// failure the runtime returned as a bare gRPC status, such as an unhandled
// exception; the gateway cannot tell these apart, and none of them reports the
// turn's outcome. A failure the runtime's A2A server reported carries a reason and
// so no transport code. A status with its own meaning, such as invalid arguments,
// keeps it. The caller checks separately that the deadline was not the caller's own.
func runtimeConnectionLost(err error) bool {
	failure, ok := errors.AsType[*a2atype.Error](err)
	if !ok || failure.TransportCode == "" {
		return false
	}
	return errors.Is(err, a2atype.ErrInternalError) || errors.Is(err, context.DeadlineExceeded)
}

// runtimeDraining reports whether err is a runtime's refusal of a send that
// arrived while it drained for shutdown.
func runtimeDraining(err error) bool {
	refusal, ok := errors.AsType[*a2atype.Error](err)
	return ok && errors.Is(err, a2atype.ErrUnsupportedOperation) && refusal.Message == apia2a.RuntimeDrainingReason
}

// observe owns only this observer's actor connection. Disconnecting cannot
// cancel execution. Final results come from the service after native cleanup
// acknowledges their saved version, independently of actor pause or suspend.
func (g *Gateway) observe(ctx context.Context, agent types.NamespacedName, session *apiv1.Session, taskID a2atype.TaskID, message *a2atype.Message, historyLength *int, closeRuntime func() error, events iter.Seq2[a2atype.Event, error]) iter.Seq2[a2atype.Event, error] {
	// Keep the original operation's permissions when reading its result. The
	// actor may assign a task ID, but that does not turn a send into an update.
	readResult := func() (*a2atype.Task, error) {
		if message != nil {
			return g.interactions.GetSendResult(ctx, agent, message, taskID, historyLength)
		}
		return g.interactions.GetSettledTask(ctx, agent, session.Id, taskID, historyLength)
	}
	return func(yield func(a2atype.Event, error) bool) {
		next, stop := iter.Pull2(events)
		defer stop()
		defer closeRuntime()
		var streamErr error
		for {
			event, err, ok := next()
			if !ok {
				break
			}
			if err != nil {
				streamErr = err
				break
			}
			if event == nil || event.TaskInfo().TaskID == "" || event.TaskInfo().ContextID != session.ContextId || (taskID != "" && event.TaskInfo().TaskID != taskID) {
				yield(nil, a2atype.NewError(a2atype.ErrInternalError, "runtime returned an unexpected task"))
				return
			}
			taskID = event.TaskInfo().TaskID
			state := eventTaskState(event)
			if isQuiescent(state) {
				if state.Terminal() {
					// Let the runtime finish its response naturally. A stuck stream
					// must not prevent delivery of the persisted task result.
					timer := time.AfterFunc(runtimeDrainTimeout, func() { _ = closeRuntime() })
					for {
						if _, _, ok := next(); !ok {
							break
						}
					}
					timer.Stop()
				}
				if err := closeRuntime(); err != nil {
					yield(nil, err)
					return
				}
				task, err := readResult()
				yield(task, err)
				return
			}
			if !yield(event, nil) {
				return
			}
		}
		// Finish can race a subscription attach or stop the runtime stream.
		// Recover only durable public state; an incomplete stream is an error.
		if message != nil && ctx.Err() == nil {
			// A continuation's previous waiting boundary is not its response.
			task, err := g.interactions.GetTaskByMessage(ctx, agent, message)
			if err == nil {
				taskID = task.ID
			} else {
				taskID = ""
			}
		}
		if taskID != "" && ctx.Err() == nil && (streamErr == nil || a2atype.ErrorReason(streamErr) == a2atype.ErrorReason(a2atype.ErrInternalError) || (message == nil && errors.Is(streamErr, a2atype.ErrTaskNotFound))) {
			_ = closeRuntime()
			if task, err := recoverBoundary(readResult()); task != nil || err != nil {
				yield(task, err)
				return
			}
		}
		if streamErr == nil {
			streamErr = a2atype.NewError(a2atype.ErrInternalError, "runtime stream ended before a task boundary")
		}
		yield(nil, streamErr)
	}
}

// recoverBoundary recovers only a published waiting or terminal result after
// losing an actor connection. A running task must not look completed.
func recoverBoundary(task *a2atype.Task, err error) (*a2atype.Task, error) {
	if err == nil && isQuiescent(task.Status.State) {
		return task, nil
	}
	if err != nil && !errors.Is(err, a2atype.ErrTaskNotFound) {
		return nil, err
	}
	return nil, nil
}

// dispatchParams carries the dispatch fence and the caller's values for the
// headers the Session's revision forwards. Every other caller header stays at
// the gateway; ForwardableHeader keeps a caller from replacing one the gateway
// or its authenticator sets.
func dispatchParams(ctx context.Context, prepared *sessionsvc.PreparedSend) a2aclient.ServiceParams {
	params := a2aclient.ServiceParams{apia2a.DispatchHeader: {prepared.DispatchID.String()}}
	callCtx, ok := a2asrv.CallContextFrom(ctx)
	if !ok {
		return params
	}
	for _, name := range prepared.ForwardedHeaders {
		if !apia2a.ForwardableHeader(name) {
			continue
		}
		if values, ok := callCtx.ServiceParams().Get(name); ok {
			params.Append(name, values...)
		}
	}
	return params
}

func (g *Gateway) dial(ctx context.Context, session *apiv1.Session) (*a2aclient.Client, error) {
	client, err := g.dialer.Dial(ctx, session)
	if err != nil {
		logging.FromContext(ctx).ErrorContext(ctx, "connect to runtime", "session_id", session.Id, "error", err)
		return nil, a2atype.NewError(a2atype.ErrInternalError, "failed to connect to Session runtime")
	}
	return client, nil
}

var errReplayWaitExpired = errors.New("blocking replay wait expired")

func (g *Gateway) awaitTaskCompletion(ctx context.Context, agent types.NamespacedName, message *a2atype.Message, taskID a2atype.TaskID, historyLength *int) (*a2atype.Task, error) {
	timer := time.NewTicker(50 * time.Millisecond)
	defer timer.Stop()
	for {
		task, err := g.interactions.GetSendResult(ctx, agent, message, taskID, historyLength)
		if err != nil {
			return nil, err
		}
		if isQuiescent(task.Status.State) {
			return task, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
}

func requiresInput(state a2atype.TaskState) bool {
	return state == a2atype.TaskStateInputRequired || state == a2atype.TaskStateAuthRequired
}

func isQuiescent(state a2atype.TaskState) bool {
	return state.Terminal() || requiresInput(state)
}

// eventTaskState returns unspecified for events without task status.
func eventTaskState(event a2atype.Event) a2atype.TaskState {
	switch value := event.(type) {
	case *a2atype.Task:
		return value.Status.State
	case *a2atype.TaskStatusUpdateEvent:
		return value.Status.State
	default:
		return a2atype.TaskStateUnspecified
	}
}

func errorEvents(err error) iter.Seq2[a2atype.Event, error] {
	return func(yield func(a2atype.Event, error) bool) {
		var zero a2atype.Event
		yield(zero, err)
	}
}
