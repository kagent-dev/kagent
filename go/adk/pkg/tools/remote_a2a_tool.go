package tools

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"net/http"
	"strings"
	"sync"
	"time"

	a2atype "github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2aclient"
	"github.com/a2aproject/a2a-go/v2/a2aclient/agentcard"
	"github.com/a2aproject/a2a-go/v2/a2aext"
	"github.com/a2aproject/a2a-go/v2/a2asrv"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	adkagent "google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/tool"
	"google.golang.org/adk/v2/tool/functiontool"

	"github.com/kagent-dev/kagent/go/adk/pkg/a2a"
	"github.com/kagent-dev/kagent/go/adk/pkg/auth"
	"github.com/kagent-dev/kagent/go/adk/pkg/constants"
	kagenta2a "github.com/kagent-dev/kagent/go/api/a2a"
	"github.com/kagent-dev/kagent/go/pkg/logging"
)

// userIDContextKey is the context key for passing the session user_id to the subagent.
type userIDContextKey struct{}

// parentContextIDContextKey is the context key carrying this agent's own
// public A2A context_id into the outbound interceptor so it can
// be stamped as the parent_context_id header on every outbound A2A call.
type parentContextIDContextKey struct{}

// Conversation-lineage headers stamped on outbound A2A calls so a remote
// agent can correlate this turn with the originating chat conversation -
// useful when downstream code keys per-conversation state (sessions, sandbox
// pods, cache entries) on a stable identifier across A2A hops.
//
// ParentContextIDHeader is the immediate caller's A2A context_id (the
// session id of the agent that ran this tool). It changes with every hop in
// a chain of A2A calls.
//
// RootContextIDHeader is the top-of-chain context_id - the agent at the
// start of the chain (typically the user-facing chat agent). It stays
// stable across every hop and across every turn of the same conversation,
// so downstream agents can key state that should outlive a single A2A call
// (e.g. claim a per-conversation worker pod that survives between turns).
//
// Mirrors the Python ADK constants in
// python/packages/kagent-adk/src/kagent/adk/_remote_a2a_tool.py.
const (
	ParentContextIDHeader = "x-kagent-parent-context-id"
	RootContextIDHeader   = "x-kagent-root-context-id"
)

// userIDForwardingInterceptor forwards the session user_id as an x-user-id header.
type userIDForwardingInterceptor struct {
	a2aclient.PassthroughInterceptor
}

func (u *userIDForwardingInterceptor) Before(ctx context.Context, req *a2aclient.Request) (context.Context, any, error) {
	if uid, ok := ctx.Value(userIDContextKey{}).(string); ok && uid != "" {
		req.ServiceParams.Append("x-user-id", uid)
	}
	return ctx, nil, nil
}

// lineageHeadersInterceptor stamps the parent + root context_id headers on
// every outbound A2A call. Parent comes from a context value populated by the
// caller (the tool's own ADK session id). Root is forwarded unchanged from the
// inbound A2A request when present (so the value set by the agent at the start
// of the chain survives every hop), with a fallback to our own session id when
// this agent is the chain root.
//
// Pre-existing headers on req.ServiceParams win (analogous to Python's header_provider
// override), so a caller that sets extraHeaders for either header keeps full
// control.
type lineageHeadersInterceptor struct {
	a2aclient.PassthroughInterceptor
}

func (l *lineageHeadersInterceptor) Before(ctx context.Context, req *a2aclient.Request) (context.Context, any, error) {
	parent, _ := ctx.Value(parentContextIDContextKey{}).(string)
	if parent == "" {
		return ctx, nil, nil
	}

	var inboundRoot string
	if callCtx, ok := a2asrv.CallContextFrom(ctx); ok {
		if meta := callCtx.ServiceParams(); meta != nil {
			if vals, ok := meta.Get(RootContextIDHeader); ok && len(vals) > 0 {
				inboundRoot = vals[0]
			}
		}
	}

	root := inboundRoot
	if root == "" {
		root = parent
	}

	if len(req.ServiceParams.Get(ParentContextIDHeader)) == 0 {
		req.ServiceParams.Append(ParentContextIDHeader, parent)
	}
	if len(req.ServiceParams.Get(RootContextIDHeader)) == 0 {
		req.ServiceParams.Append(RootContextIDHeader, root)
	}
	return ctx, nil, nil
}

// authzForwardingInterceptor forwards the Authorization header from the
// incoming A2A request context to outbound sub-agent A2A calls.
type authzForwardingInterceptor struct {
	a2aclient.PassthroughInterceptor
}

func (a *authzForwardingInterceptor) Before(ctx context.Context, req *a2aclient.Request) (context.Context, any, error) {
	callCtx, ok := a2asrv.CallContextFrom(ctx)
	if !ok {
		return ctx, nil, nil
	}
	meta := callCtx.ServiceParams()
	if meta == nil {
		return ctx, nil, nil
	}
	if len(req.ServiceParams.Get(constants.AuthorizationHeader)) > 0 {
		return ctx, nil, nil
	}
	if vals, ok := meta.Get(constants.AuthorizationHeader); ok && len(vals) > 0 && vals[0] != "" {
		req.ServiceParams.Append(constants.AuthorizationHeader, vals[0])
	}
	return ctx, nil, nil
}

// staticHeadersInterceptor appends static request headers to every call.
type staticHeadersInterceptor struct {
	a2aclient.PassthroughInterceptor
	headers map[string]string
}

func (s *staticHeadersInterceptor) Before(ctx context.Context, req *a2aclient.Request) (context.Context, any, error) {
	for k, v := range s.headers {
		if v != "" {
			req.ServiceParams.Append(k, v)
		}
	}
	return ctx, nil, nil
}

// remoteCallPhase distinguishes an initial sub-agent invocation from a resumed
// one that forwarded a human decision, determining whether another
// input_required pause can be surfaced to the parent.
type remoteCallPhase uint8

const (
	firstCall remoteCallPhase = iota
	resumedCall
)

// cancelRemoteTimeout bounds the best-effort tasks/cancel sent to a remote
// agent when its caller gives up on a delegation.
const cancelRemoteTimeout = 10 * time.Second

// errCallTimeout is the cause attached to the delegation's own deadline, so an
// abandoned call can tell its timeout apart from the caller's deadline.
var errCallTimeout = errors.New("remote agent call timed out")

// remoteClient is the part of *a2aclient.Client a delegation uses. It is an
// interface so tests can stand in for the remote agent.
type remoteClient interface {
	SendStreamingMessage(ctx context.Context, req *a2atype.SendMessageRequest) iter.Seq2[a2atype.Event, error]
	GetTask(ctx context.Context, req *a2atype.GetTaskRequest) (*a2atype.Task, error)
	CancelTask(ctx context.Context, req *a2atype.CancelTaskRequest) (*a2atype.Task, error)
}

// remoteA2AInput is the typed argument for the remote A2A function tool.
type remoteA2AInput struct {
	Request string `json:"request"`
}

// remoteA2AState holds the mutable state for one remote A2A agent connection.
// All external interaction goes through the tool.Tool returned by NewKAgentRemoteA2ATool.
type remoteA2AState struct {
	name           string
	description    string
	baseURL        string
	httpClient     *http.Client
	extraHeaders   map[string]string
	propagateToken bool

	// callTimeout bounds one delegation (send and wait for the result) and the
	// agent card request. Zero means no bound. It is the timeout of the
	// httpClient passed to NewKAgentRemoteA2ATool, moved off the client so that
	// the tool, not the transport, ends the call and can cancel the remote task.
	callTimeout time.Duration

	a2aClient remoteClient
	agentCard *a2atype.AgentCard
	initOnce  sync.Once
	initErr   error

	// sharedContextID is the stable A2A context_id used for every call to this
	// sub-agent when isolateSessions is false (the default): all calls land
	// in one shared sub-agent session, giving stateful sub-agents session
	// continuity across calls. Unused when isolateSessions is true — each
	// call requests a new conversation instead (see contextIDForCall).
	sharedContextID string
	callMu          sync.Mutex

	// isolateSessions requests a fresh conversation per call (see contextIDForCall)
	// instead of reusing sharedContextID, so each call runs in its own isolated
	// sub-agent session. Required for parallel fan-out: without it, N
	// parallel calls in one turn collapse into a single shared sub-agent
	// session. See go/api/v1alpha3.Tool.IsolateSessions.
	isolateSessions bool
}

// remoteA2AResponse is the typed return value for every remote A2A tool
// invocation. Using one shared struct (instead of ad-hoc map[string]any
// literals per branch) means every response path — success, input_required,
// and failure — carries the same fields, so a field like SubagentSessionID
// can't be silently forgotten in one branch while present in another.
// functiontool.New infers the tool's output schema from this type.
type remoteA2AResponse struct {
	Result            string         `json:"result,omitempty"`
	Error             string         `json:"error,omitempty"`
	Status            string         `json:"status,omitempty"`
	WaitingFor        string         `json:"waiting_for,omitempty"`
	Subagent          string         `json:"subagent,omitempty"`
	SubagentSessionID string         `json:"subagent_session_id,omitempty"`
	Usage             map[string]any `json:"usage,omitempty"`
}

// NewKAgentRemoteA2ATool creates a function tool that calls a remote A2A agent
// and propagates HITL state.
//
// It intentionally does not return a session id: the constructor-time
// context_id used to be pre-stamped onto outbound function_call events so
// the UI could link the Activity panel before a response arrived, but that
// model only works when a tool has exactly one session for its whole
// lifetime — it breaks down for isolateSessions, where the real session is
// per invocation, not per tool instance. Every call now reports its own
// actual context_id back as SubagentSessionID in the tool's response (see
// remoteA2AResponse), which is the single source of truth the UI reads from
// for both isolated and non-isolated tools alike.
//
// The agent card is fetched lazily from baseURL/.well-known/agent.json.
// If httpClient is nil, a default client is created. The client's transport is
// wrapped with otelhttp to propagate W3C trace context to subagents.
//
// The httpClient's Timeout bounds the whole delegation. When it, or the
// calling agent's context, ends a delegation before the remote agent has
// answered, the remote task is cancelled (tasks/cancel) so it does not keep
// running with nobody waiting for it.
func NewKAgentRemoteA2ATool(name, description, baseURL string, httpClient *http.Client, extraHeaders map[string]string, propagateToken, isolateSessions bool) (tool.Tool, error) {
	if httpClient == nil {
		httpClient = &http.Client{}
	}
	callTimeout := httpClient.Timeout
	httpClient = withOTelTransport(httpClient)
	httpClient.Timeout = 0
	state := &remoteA2AState{
		name:            name,
		description:     description,
		baseURL:         baseURL,
		httpClient:      httpClient,
		callTimeout:     callTimeout,
		extraHeaders:    extraHeaders,
		propagateToken:  propagateToken,
		isolateSessions: isolateSessions,
	}
	ft, err := functiontool.New(functiontool.Config{
		Name:        name,
		Description: description,
	}, func(ctx adkagent.Context, in remoteA2AInput) (remoteA2AResponse, error) {
		return state.run(ctx, in.Request)
	})
	if err != nil {
		return nil, fmt.Errorf("failed to create remote A2A function tool for %s: %w", name, err)
	}
	return ft, nil
}

// contextIDForCall returns the A2A context_id to stamp on the next outbound
// call: empty when isolateSessions is enabled (a new per-call
// session), or the tool's stable sharedContextID otherwise (shared session
// for the lifetime of the tool).
func (s *remoteA2AState) contextIDForCall() string {
	if s.isolateSessions {
		return ""
	}
	return s.sharedContextID
}

// ensureClient lazily resolves the agent card and initialises the A2A client.
// Initialization is protected by sync.Once to avoid races under concurrent use.
func (s *remoteA2AState) ensureClient(ctx context.Context) (remoteClient, error) {
	s.initOnce.Do(func() {
		resolver := agentcard.NewResolver(s.httpClient)

		var resolveOpts []agentcard.ResolveOption
		for k, v := range s.extraHeaders {
			resolveOpts = append(resolveOpts, agentcard.WithRequestHeader(k, v))
		}

		resolveCtx, cancelResolve := s.withCallTimeout(ctx)
		defer cancelResolve()
		card, err := resolver.Resolve(resolveCtx, s.baseURL, resolveOpts...)
		if err != nil {
			s.initErr = fmt.Errorf("failed to resolve agent card for %s: %w", s.name, err)
			return
		}
		s.agentCard = card

		// Auto-populate description from agent card when not explicitly set.
		if s.description == "" && card.Description != "" {
			s.description = card.Description
		}

		opts := []a2aclient.FactoryOption{
			a2aclient.WithJSONRPCTransport(s.httpClient),
		}
		interceptors := []a2aclient.CallInterceptor{
			a2aext.NewActivator(a2a.HITLExtensionURI),
			&staticHeadersInterceptor{headers: map[string]string{"x-kagent-source": "agent"}},
			&userIDForwardingInterceptor{},
			&lineageHeadersInterceptor{},
		}
		if len(s.extraHeaders) > 0 {
			interceptors = append(interceptors, &staticHeadersInterceptor{headers: s.extraHeaders})
		}
		if s.propagateToken {
			interceptors = append(interceptors, &authzForwardingInterceptor{})
		}
		opts = append(opts, a2aclient.WithCallInterceptors(interceptors...))

		client, err := a2aclient.NewFromCard(ctx, card, opts...)
		if err != nil {
			s.initErr = fmt.Errorf("failed to create A2A client for %s: %w", s.name, err)
			return
		}
		s.a2aClient = client
	})
	return s.a2aClient, s.initErr
}

// run dispatches to handleResume or handleFirstCall based on ToolConfirmation presence.
func (s *remoteA2AState) run(ctx adkagent.Context, requestText string) (remoteA2AResponse, error) {
	if ctx.ToolConfirmation() != nil {
		return s.handleResume(ctx)
	}
	return s.handleFirstCall(ctx, requestText)
}

// handleFirstCall is Phase 1: send the request to the remote agent.
func (s *remoteA2AState) handleFirstCall(ctx adkagent.Context, requestText string) (remoteA2AResponse, error) {
	if !s.isolateSessions {
		s.callMu.Lock()
		defer s.callMu.Unlock()
	}
	if requestText == "" {
		return remoteA2AResponse{Error: "missing or empty 'request' argument"}, nil
	}

	client, err := s.ensureClient(ctx)
	if err != nil {
		return remoteA2AResponse{Error: err.Error()}, nil
	}

	contextID := s.contextIDForCall()
	message := a2atype.NewMessage(
		a2atype.MessageRoleUser,
		a2atype.NewTextPart(requestText),
	)
	message.ContextID = contextID

	sendCtx, cancelSend := s.withCallTimeout(remoteCallContext(ctx))
	defer cancelSend()
	result, err := s.sendAndWait(sendCtx, client, &a2atype.SendMessageRequest{Message: message})
	if err != nil {
		logging.FromContext(ctx).ErrorContext(ctx, "remote agent request failed", "tool", s.name, "error", err)
		return remoteA2AResponse{Error: fmt.Sprintf("Remote agent '%s' request failed: %v", s.name, err)}, nil
	}

	switch r := result.(type) {
	case *a2atype.Task:
		contextID = r.ContextID
	case *a2atype.Message:
		contextID = r.ContextID
	}
	if !s.isolateSessions {
		s.sharedContextID = contextID
	}
	return s.processResult(ctx, contextID, result, firstCall)
}

// handleResume is Phase 2: forward the user's decision to the remote agent's pending task.
func (s *remoteA2AState) handleResume(ctx adkagent.Context) (remoteA2AResponse, error) {
	confirmation := ctx.ToolConfirmation()
	payload, _ := confirmation.Payload.(map[string]any)
	remoteState := a2a.ParseRemoteHitlState(payload)
	if remoteState == nil {
		logging.FromContext(ctx).ErrorContext(ctx, "resume for remote agent without valid remote HITL state", "tool", s.name)
		return remoteA2AResponse{Error: fmt.Sprintf("Cannot resume remote agent '%s': missing task context.", s.name)}, nil
	}
	if !remoteState.HasResponse() {
		logging.FromContext(ctx).ErrorContext(ctx, "resume for remote agent without a HITL response",
			"tool", remoteState.SubagentName, "task_id", remoteState.TaskID)
		return remoteA2AResponse{Error: fmt.Sprintf("Cannot resume remote agent '%s': missing HITL response.", remoteState.SubagentName)}, nil
	}

	subagentName := remoteState.SubagentName
	if subagentName == "" {
		subagentName = s.name
	}
	taskID := remoteState.TaskID
	contextID := remoteState.ContextID

	message := &a2atype.Message{
		ID:        a2atype.NewMessageID(),
		TaskID:    a2atype.TaskID(taskID),
		ContextID: contextID,
		Role:      a2atype.MessageRoleUser,
		Parts:     a2atype.ContentParts{a2atype.NewTextPart("Human input supplied")},
	}
	a2a.AttachHitlExtension(message, remoteState.ResponsePayload())

	logging.FromContext(ctx).InfoContext(ctx, "forwarding HITL response to subagent",
		"response_type", remoteState.ResponseType(),
		"subagent", subagentName,
		"task_id", taskID,
	)

	client, err := s.ensureClient(ctx)
	if err != nil {
		return remoteA2AResponse{Error: err.Error()}, nil
	}

	sendCtx, cancelSend := s.withCallTimeout(remoteCallContext(ctx))
	defer cancelSend()
	result, err := s.sendAndWait(sendCtx, client, &a2atype.SendMessageRequest{Message: message})
	if err != nil {
		logging.FromContext(ctx).ErrorContext(ctx, "remote agent resume failed", "tool", subagentName, "error", err)
		return remoteA2AResponse{Error: fmt.Sprintf("Remote agent '%s' resume failed: %v", subagentName, err)}, nil
	}

	// contextID here is whatever the confirmation payload carried (the
	// original subagent session from the paused task). It is always the
	// correct id to report — unlike before, there is no fallback to a
	// construction-time id: for an isolated tool, sharedContextID was never
	// actually used in any A2A call, so falling back to it would report a
	// session id that doesn't correspond to any real subagent activity.
	return s.processResult(ctx, contextID, result, resumedCall)
}

// withCallTimeout derives a context bounded by callTimeout, or ctx itself
// (with a no-op cancel) when no bound is configured. The deadline carries
// errCallTimeout as its cause.
func (s *remoteA2AState) withCallTimeout(ctx context.Context) (context.Context, context.CancelFunc) {
	if s.callTimeout <= 0 {
		return ctx, func() {}
	}
	return context.WithTimeoutCause(ctx, s.callTimeout, errCallTimeout)
}

// endsCall reports whether a remote task in state ends a delegation call: a
// terminal state, or a pause (input-required, auth-required) that the caller
// surfaces. It matches endsTurn in adk/pkg/a2a/executor.go.
func endsCall(state a2atype.TaskState) bool {
	return state.Terminal() || state == a2atype.TaskStateInputRequired || state == a2atype.TaskStateAuthRequired
}

// sendAndWait sends req and waits until the remote agent answers with a message
// or its task reaches a terminal or paused (endsCall) state, like a blocking
// SendMessage. It streams so that the remote task ID is known while the task
// runs (a blocking call only returns it at the end). If ctx ends first (the
// delegation timeout, or the calling agent being cancelled), the remote task is
// cancelled and an error is returned, so an abandoned delegation does not keep
// running. A remote agent that does not stream is called without streaming,
// and cannot be cancelled early.
func (s *remoteA2AState) sendAndWait(ctx context.Context, client remoteClient, req *a2atype.SendMessageRequest) (a2atype.SendMessageResult, error) {
	taskID := req.Message.TaskID
	var last a2atype.Event
	for event, err := range client.SendStreamingMessage(ctx, req) {
		if err != nil {
			return nil, s.abandoned(ctx, client, taskID, err)
		}
		if id := event.TaskInfo().TaskID; id != "" {
			taskID = id
		}
		switch event.(type) {
		case *a2atype.Task, *a2atype.Message:
			last = event
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, s.abandoned(ctx, client, taskID, err)
	}
	switch r := last.(type) {
	case *a2atype.Message:
		return r, nil
	case *a2atype.Task:
		if endsCall(r.Status.State) {
			return r, nil
		}
	}
	if taskID == "" {
		return nil, nil
	}
	// The stream ended on a status update: fetch the settled task.
	task, err := client.GetTask(ctx, &a2atype.GetTaskRequest{ID: taskID})
	if err != nil {
		return nil, s.abandoned(ctx, client, taskID, err)
	}
	if !endsCall(task.Status.State) {
		return nil, fmt.Errorf("remote task %s is still %s after its stream ended", taskID, task.Status.State)
	}
	return task, nil
}

// abandoned returns the error for a delegation that failed with err. When
// the failure is the context ending (timeout or cancellation) and the remote
// task is known, it first asks the remote agent to cancel that task, on a
// context that survives ctx so the request still goes out.
func (s *remoteA2AState) abandoned(ctx context.Context, client remoteClient, taskID a2atype.TaskID, err error) error {
	ctxErr := ctx.Err()
	if ctxErr == nil {
		return err
	}
	cause := "cancelled by its caller"
	switch c := context.Cause(ctx); {
	case errors.Is(c, errCallTimeout):
		cause = fmt.Sprintf("no result within %s", s.callTimeout)
	case errors.Is(c, context.DeadlineExceeded):
		cause = "caller's deadline exceeded"
	}
	if taskID == "" {
		return fmt.Errorf("%s: %w", cause, err)
	}
	cancelCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cancelRemoteTimeout)
	defer cancel()
	if _, cancelErr := client.CancelTask(cancelCtx, &a2atype.CancelTaskRequest{ID: taskID}); cancelErr != nil {
		logging.FromContext(ctx).WarnContext(ctx, "cancel of abandoned remote task failed", "tool", s.name, "task_id", taskID, "error", cancelErr)
		return fmt.Errorf("%s (cancelling remote task %s failed: %v): %w", cause, taskID, cancelErr, err)
	}
	logging.FromContext(ctx).InfoContext(ctx, "cancelled abandoned remote task", "tool", s.name, "task_id", taskID, "cause", cause)
	return fmt.Errorf("%s (remote task %s cancelled): %w", cause, taskID, err)
}

// processResult converts a SendMessageResult into a tool return value.
// contextID is the A2A context_id this call was sent under (from
// contextIDForCall, or the confirmation payload on resume) and is reported
// back as SubagentSessionID on every branch — success, input_required, and
// failure alike — so the UI's AgentCallDisplay can always link the card to
// the session that actually ran the call. This is the single source of
// truth the UI reads from; there is no separate constructor-time id to fall
// back on (see NewKAgentRemoteA2ATool).
// phase says whether this result came back from an initial call or from
// forwarding a human decision, which decides what a second input_required from
// the same sub-agent run can do.
func (s *remoteA2AState) processResult(ctx adkagent.Context, contextID string, result a2atype.SendMessageResult, phase remoteCallPhase) (remoteA2AResponse, error) {
	switch r := result.(type) {
	case *a2atype.Message:
		text, err := extractTextFromMessage(r)
		if err != nil {
			return remoteA2AResponse{}, fmt.Errorf("extract remote agent message result: %w", err)
		}
		return remoteA2AResponse{
			Result:            text,
			SubagentSessionID: contextID,
		}, nil
	case *a2atype.Task:
		switch r.Status.State {
		case a2atype.TaskStateInputRequired, a2atype.TaskStateAuthRequired:
			return s.handleInputRequired(ctx, r, contextID, phase), nil
		case a2atype.TaskStateFailed:
			text, err := extractTextFromTask(r)
			if err != nil {
				return remoteA2AResponse{}, fmt.Errorf("extract remote agent failure: %w", err)
			}
			if text == "" {
				text = fmt.Sprintf("Remote agent '%s' failed.", s.name)
			}
			return remoteA2AResponse{
				Error:             text,
				SubagentSessionID: contextID,
			}, nil
		default:
			// completed — include sub-agent's final LLM usage from task.metadata
			// so the parent can display it on the AgentCall card in the UI.
			// Mirrors Python's _extract_usage_from_task(task).
			text, err := extractTextFromTask(r)
			if err != nil {
				return remoteA2AResponse{}, fmt.Errorf("extract remote agent task result: %w", err)
			}
			ret := remoteA2AResponse{
				Result:            text,
				SubagentSessionID: contextID,
			}
			if usage := extractUsageFromTask(r); usage != nil {
				ret.Usage = usage
			}
			return ret, nil
		}
	default:
		return remoteA2AResponse{
			Error:             fmt.Sprintf("Remote agent '%s' returned no result.", s.name),
			SubagentSessionID: contextID,
		}, nil
	}
}

// handleInputRequired pauses parent agent execution via RequestConfirmation.
// contextID is reported back as SubagentSessionID so the UI can link the
// pending Activity panel to the paused subagent session before the human
// decision is forwarded and a final result comes back.
func (s *remoteA2AState) handleInputRequired(ctx adkagent.Context, task *a2atype.Task, contextID string, phase remoteCallPhase) remoteA2AResponse {
	if task == nil {
		logging.FromContext(ctx).ErrorContext(ctx, "subagent returned input_required without task", "tool", s.name)
		return remoteA2AResponse{
			Error:             fmt.Sprintf("Remote agent '%s' returned input_required without task context.", s.name),
			SubagentSessionID: contextID,
		}
	}

	state := a2a.BuildRemoteHitlState(task, s.name)
	if state == nil {
		logging.FromContext(ctx).ErrorContext(ctx, "subagent returned input_required without a valid HITL extension", "tool", s.name)
		return remoteA2AResponse{
			Error:             fmt.Sprintf("Remote agent '%s' requested input without a valid HITL extension.", s.name),
			Status:            "failed",
			SubagentSessionID: contextID,
		}
	}

	if phase == resumedCall {
		// A second pause inside one sub-agent run cannot be surfaced from here.
		// This call is already confirmed, so another RequestConfirmation raises
		// no new confirmation request, and the model would read a pending
		// result as an invitation to call the sub-agent again: that starts a
		// second run and leaves this task waiting for input nobody is ever
		// asked for. Cancel the child task best-effort so it reaches a terminal
		// state, and report the failure.
		logging.FromContext(ctx).ErrorContext(ctx, "subagent needs more input after its decision was forwarded, which cannot be surfaced on a confirmed call",
			"tool", s.name, "task_id", task.ID, "subagent_session_id", contextID)
		s.cancelChildTask(ctx, task.ID)
		return remoteA2AResponse{
			Error: fmt.Sprintf("Remote agent '%s' needs more input while continuing task %s, which cannot be requested during this call. "+
				"Do not call '%s' again for this work: that would start a separate run. Report that the task needed additional input that could not be surfaced.",
				s.name, task.ID, s.name),
			Status:            "failed",
			SubagentSessionID: contextID,
		}
	}

	hint := a2a.RemoteHitlHint(state)
	logging.FromContext(ctx).InfoContext(ctx, "subagent returned input_required, requesting confirmation from parent",
		"tool", s.name, "task_id", task.ID)

	if err := ctx.RequestConfirmation(hint, state.ToMap()); err != nil {
		logging.FromContext(ctx).ErrorContext(ctx, "failed to request confirmation", "tool", s.name, "error", err)
	}
	return remoteA2AResponse{
		Status:            "pending",
		WaitingFor:        "subagent_approval",
		Subagent:          s.name,
		SubagentSessionID: contextID,
	}
}

// cancelChildTask makes a best-effort CancelTask call so a child task that
// paused again on resume does not stay stranded in input_required.
func (s *remoteA2AState) cancelChildTask(ctx adkagent.Context, taskID a2atype.TaskID) {
	if taskID == "" || s.a2aClient == nil {
		return
	}
	if _, err := s.a2aClient.CancelTask(remoteCallContext(ctx), &a2atype.CancelTaskRequest{ID: taskID}); err != nil {
		logging.FromContext(ctx).WarnContext(ctx, "failed to cancel child task after second input_required",
			"tool", s.name, "task_id", taskID, "error", err)
	}
}

// withOTelTransport returns a shallow copy of the client whose transport is
// wrapped with otelhttp. This injects W3C traceparent/tracestate headers on
// outbound requests so subagent spans are linked to the parent trace.
func withOTelTransport(c *http.Client) *http.Client {
	cp := *c
	transport := cp.Transport
	if transport == nil {
		transport = http.DefaultTransport
	}
	cp.Transport = otelhttp.NewTransport(transport)
	return &cp
}

// extractUsageFromTask extracts public usage metadata from a completed task.
// Port of _remote_a2a_tool.py:_extract_usage_from_task().
func extractUsageFromTask(task *a2atype.Task) map[string]any {
	if task == nil || task.Metadata == nil {
		return nil
	}
	usage, ok := task.Metadata[kagenta2a.UsageMetadataKey].(map[string]any)
	if ok && len(usage) > 0 {
		return usage
	}
	return nil
}

// extractTextFromTask extracts text or a structured terminal result from a completed Task.
func extractTextFromTask(task *a2atype.Task) (string, error) {
	if task == nil {
		return "", nil
	}
	// Prefer artifacts (canonical result).
	if len(task.Artifacts) > 0 {
		var texts []string
		for _, artifact := range task.Artifacts {
			for _, part := range artifact.Parts {
				if part == nil {
					continue
				}
				if text := part.Text(); text != "" {
					texts = append(texts, text)
					continue
				}
				if !kagenta2a.IsStructuredOutputPart(part) {
					continue
				}
				text, err := kagenta2a.StructuredOutputJSON(part)
				if err != nil {
					return "", err
				}
				texts = append(texts, text)
			}
		}
		if len(texts) > 0 {
			return strings.Join(texts, "\n"), nil
		}
	}
	// Fall back to status message.
	if task.Status.Message != nil {
		return extractTextFromMessage(task.Status.Message)
	}
	return "", nil
}

// extractTextFromMessage extracts text or a structured result from a direct A2A Message response.
func extractTextFromMessage(message *a2atype.Message) (string, error) {
	if message == nil {
		return "", nil
	}
	var texts []string
	for _, part := range message.Parts {
		if part == nil {
			continue
		}
		if text := part.Text(); text != "" {
			texts = append(texts, text)
			continue
		}
		if !kagenta2a.IsStructuredOutputPart(part) {
			continue
		}
		text, err := kagenta2a.StructuredOutputJSON(part)
		if err != nil {
			return "", err
		}
		texts = append(texts, text)
	}
	return strings.Join(texts, "\n"), nil
}

func remoteCallContext(ctx adkagent.Context) context.Context {
	userID := auth.UserIDFromContext(ctx)
	if userID == "" {
		userID = ctx.UserID()
	}
	contextID := a2a.ContextIDFromContext(ctx)
	if contextID == "" {
		contextID = ctx.SessionID()
	}
	sendCtx := context.WithValue(ctx, userIDContextKey{}, userID)
	return context.WithValue(sendCtx, parentContextIDContextKey{}, contextID)
}
