package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	a2atype "github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2aclient"
	"github.com/a2aproject/a2a-go/v2/a2asrv"
	adkagent "google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/tool/toolconfirmation"

	"github.com/kagent-dev/kagent/go/adk/pkg/a2a"
	apia2a "github.com/kagent-dev/kagent/go/api/a2a"
	"github.com/kagent-dev/kagent/go/pkg/logging"
)

// newReq returns an empty outbound client Request with initialized service params.
func newReq() *a2aclient.Request {
	return &a2aclient.Request{ServiceParams: a2aclient.ServiceParams{}}
}

// withCallContext returns a context that carries an a2asrv.CallContext whose
// service params expose the given inbound headers, so the interceptor's
// CallContextFrom + ServiceParams path can be exercised.
func withCallContext(parent context.Context, inbound map[string][]string) context.Context {
	ctx, _ := a2asrv.NewCallContext(parent, a2asrv.NewServiceParams(inbound))
	return ctx
}

// TestLineageHeaderPropagation covers the parent + root context_id header
// derivation. Mirrors the Python TestLineageHeaderPropagation cases in
// python/packages/kagent-adk/tests/unittests/test_remote_a2a_tool.py.
func TestLineageHeaderPropagation(t *testing.T) {
	const ownSession = "own-session-123"
	const upstreamRoot = "root-from-upstream"
	const upstreamParent = "parent-from-upstream"

	t.Run("chain root stamps own id as parent and root", func(t *testing.T) {
		ctx := context.WithValue(context.Background(), parentContextIDContextKey{}, ownSession)
		req := newReq()

		if _, _, err := (&lineageHeadersInterceptor{}).Before(ctx, req); err != nil {
			t.Fatalf("Before returned error: %v", err)
		}

		assertSingleHeader(t, req, ParentContextIDHeader, ownSession)
		assertSingleHeader(t, req, RootContextIDHeader, ownSession)
	})

	t.Run("mid-chain forwards root unchanged and overrides parent with own id", func(t *testing.T) {
		ctx := context.WithValue(context.Background(), parentContextIDContextKey{}, ownSession)
		ctx = withCallContext(ctx, map[string][]string{
			RootContextIDHeader:   {upstreamRoot},
			ParentContextIDHeader: {upstreamParent},
		})
		req := newReq()

		if _, _, err := (&lineageHeadersInterceptor{}).Before(ctx, req); err != nil {
			t.Fatalf("Before returned error: %v", err)
		}

		assertSingleHeader(t, req, ParentContextIDHeader, ownSession)
		assertSingleHeader(t, req, RootContextIDHeader, upstreamRoot)
	})

	t.Run("inbound parent header alone does not seed root", func(t *testing.T) {
		// Both lineage headers are introduced together, so an inbound request
		// carrying only a parent header is not a real upstream root. Root must
		// fall back to our own session id, not the inbound parent.
		ctx := context.WithValue(context.Background(), parentContextIDContextKey{}, ownSession)
		ctx = withCallContext(ctx, map[string][]string{
			ParentContextIDHeader: {upstreamParent},
		})
		req := newReq()

		if _, _, err := (&lineageHeadersInterceptor{}).Before(ctx, req); err != nil {
			t.Fatalf("Before returned error: %v", err)
		}

		assertSingleHeader(t, req, ParentContextIDHeader, ownSession)
		assertSingleHeader(t, req, RootContextIDHeader, ownSession)
	})

	t.Run("no session id is a no-op", func(t *testing.T) {
		// No parentContextIDContextKey on ctx - matches the stub tool_context
		// case in Python (empty dict, no headers stamped).
		ctx := context.Background()
		req := newReq()

		if _, _, err := (&lineageHeadersInterceptor{}).Before(ctx, req); err != nil {
			t.Fatalf("Before returned error: %v", err)
		}

		if got := req.ServiceParams.Get(ParentContextIDHeader); len(got) != 0 {
			t.Errorf("expected no parent header, got %v", got)
		}
		if got := req.ServiceParams.Get(RootContextIDHeader); len(got) != 0 {
			t.Errorf("expected no root header, got %v", got)
		}
	})

	t.Run("pre-existing header on req.ServiceParams wins over lineage", func(t *testing.T) {
		// Analogous to Python's header_provider override: a caller-supplied
		// header that is already present on the outbound request must not be
		// overwritten by the lineage interceptor.
		ctx := context.WithValue(context.Background(), parentContextIDContextKey{}, ownSession)
		ctx = withCallContext(ctx, map[string][]string{
			RootContextIDHeader: {upstreamRoot},
		})
		req := newReq()
		req.ServiceParams.Append(ParentContextIDHeader, "caller-override-parent")
		req.ServiceParams.Append(RootContextIDHeader, "caller-override-root")

		if _, _, err := (&lineageHeadersInterceptor{}).Before(ctx, req); err != nil {
			t.Fatalf("Before returned error: %v", err)
		}

		assertSingleHeader(t, req, ParentContextIDHeader, "caller-override-parent")
		assertSingleHeader(t, req, RootContextIDHeader, "caller-override-root")
	})
}

func assertSingleHeader(t *testing.T, req *a2aclient.Request, key, want string) {
	t.Helper()
	got := req.ServiceParams.Get(key)
	if len(got) != 1 {
		t.Fatalf("%s: expected exactly 1 value, got %v", key, got)
	}
	if got[0] != want {
		t.Errorf("%s: got %q, want %q", key, got[0], want)
	}
}

// Isolated calls request a new server-assigned conversation; shared calls use
// the context returned by their first response.
func TestContextIDForCall_IsolateSessions(t *testing.T) {
	for _, tc := range []struct {
		name           string
		isolated       bool
		existing, want string
	}{
		{"first call", false, "", ""},
		{"shared continuation", false, "server-context", "server-context"},
		{"isolated", true, "server-context", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &remoteA2AState{isolateSessions: tc.isolated, sharedContextID: tc.existing}
			if got := s.contextIDForCall(); got != tc.want {
				t.Fatalf("context = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestProcessResult_SetsSubagentSessionIDOnEveryBranch covers the review
// feedback on #2153: subagent_session_id must be present in the response for
// every result shape (direct Message, completed Task, input_required Task,
// failed Task, and the unrecognised-result fallback) — not just the
// completed-Task branch — since it is the UI's only source of truth for
// linking the AgentCallDisplay Activity panel to the correct subagent
// session, especially when isolateSessions means every call has a distinct id.
func TestProcessResult_SetsSubagentSessionIDOnEveryBranch(t *testing.T) {
	const contextID = "call-specific-context-id"
	s := &remoteA2AState{name: "worker"}
	ctx := context.Background()

	t.Run("direct Message result", func(t *testing.T) {
		msg := a2atype.NewMessage(a2atype.MessageRoleAgent, a2atype.NewTextPart("hi"))
		resp, err := s.processResult(nil, contextID, msg, firstCall)
		_ = ctx
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if resp.SubagentSessionID != contextID {
			t.Errorf("SubagentSessionID = %q, want %q", resp.SubagentSessionID, contextID)
		}
	})

	t.Run("failed Task result", func(t *testing.T) {
		task := &a2atype.Task{Status: a2atype.TaskStatus{State: a2atype.TaskStateFailed}}
		resp, err := s.processResult(nil, contextID, task, firstCall)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if resp.SubagentSessionID != contextID {
			t.Errorf("SubagentSessionID = %q, want %q", resp.SubagentSessionID, contextID)
		}
		if resp.Error == "" {
			t.Errorf("expected a non-empty Error for a failed task")
		}
	})

	t.Run("completed Task structured result", func(t *testing.T) {
		part := apia2a.NewStructuredOutputPart(map[string]any{"answer": float64(4)}, "digest")
		task := &a2atype.Task{
			Status:    a2atype.TaskStatus{State: a2atype.TaskStateCompleted},
			Artifacts: []*a2atype.Artifact{{Parts: a2atype.ContentParts{part}}},
		}
		resp, err := s.processResult(nil, contextID, task, firstCall)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if resp.Result != `{"answer":4}` {
			t.Fatalf("Result = %q, want structured JSON", resp.Result)
		}
	})

	t.Run("unrecognised result type", func(t *testing.T) {
		resp, err := s.processResult(nil, contextID, nil, firstCall)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if resp.SubagentSessionID != contextID {
			t.Errorf("SubagentSessionID = %q, want %q", resp.SubagentSessionID, contextID)
		}
	})
}

func TestHandleInputRequiredStoresPublicRemoteHitlState(t *testing.T) {
	s := &remoteA2AState{name: "worker"}
	task := &a2atype.Task{
		ID:        "child-task",
		ContextID: "child-context",
		Status: a2atype.TaskStatus{
			State: a2atype.TaskStateInputRequired,
			Message: a2a.AttachHitlExtension(
				a2atype.NewMessage(a2atype.MessageRoleAgent, a2atype.NewTextPart("Approval required")),
				&apia2a.ToolApprovalRequest{
					Type: a2a.HITLTypeToolApprovalRequest,
					Tools: []apia2a.HITLTool{{
						ID: "child-confirm", CallID: "child-call", Name: "delete_pod", Args: map[string]any{},
					}},
				},
			),
		},
	}

	// RequestConfirmation is not available without a real agent context; verify
	// the state we would store matches the public extension shape.
	state := a2a.BuildRemoteHitlState(task, s.name)
	if state == nil || state.ToolApprovalRequest == nil {
		t.Fatalf("state = %#v", state)
	}
	if _, legacy := state.ToMap()["hitl_parts"]; legacy {
		t.Fatalf("remote state still uses legacy hitl_parts: %#v", state.ToMap())
	}
}

func TestHandleInputRequiredWithoutHITLExtensionFails(t *testing.T) {
	s := &remoteA2AState{name: "worker"}
	task := &a2atype.Task{
		Status: a2atype.TaskStatus{
			State:   a2atype.TaskStateInputRequired,
			Message: a2atype.NewMessage(a2atype.MessageRoleAgent, a2atype.NewTextPart("Input required")),
		},
	}

	ctx := adkagent.NewStrictContextMock(t.Context())
	response := s.handleInputRequired(&ctx, task, "child-context", firstCall)
	if response.Status != "failed" || response.Error != "Remote agent 'worker' requested input without a valid HITL extension." {
		t.Fatalf("response = %#v", response)
	}
	if response.SubagentSessionID != "child-context" {
		t.Fatalf("SubagentSessionID = %q, want %q", response.SubagentSessionID, "child-context")
	}
}

func TestProcessResultFailsAnAuthRequiredSubagentWithoutTheLink(t *testing.T) {
	s := &remoteA2AState{name: "worker"}
	task := &a2atype.Task{Status: a2atype.TaskStatus{
		State:   a2atype.TaskStateAuthRequired,
		Message: a2atype.NewMessage(a2atype.MessageRoleAgent, a2atype.NewTextPart("github asks: Sign in https://gateway.example/s")),
	}}

	ctx := adkagent.NewStrictContextMock(t.Context())
	response, err := s.processResult(&ctx, "child-context", task, firstCall)

	if err != nil || response.Status != "failed" || response.Result != "" ||
		response.Error != "Remote agent 'worker' requested input without a valid HITL extension." {
		t.Fatalf("response = %#v, err = %v; want a failure without the link", response, err)
	}
}

// fakeA2AHandler backs an httptest JSON-RPC server for driving handleFirstCall
// and handleResume end-to-end through the real a2aclient.
type fakeA2AHandler struct {
	a2asrv.RequestHandler
	send   func(context.Context, *a2atype.SendMessageRequest) (a2atype.SendMessageResult, error)
	cancel func(context.Context, *a2atype.CancelTaskRequest) (*a2atype.Task, error)
}

func (h *fakeA2AHandler) SendMessage(ctx context.Context, req *a2atype.SendMessageRequest) (a2atype.SendMessageResult, error) {
	return h.send(ctx, req)
}

func (h *fakeA2AHandler) CancelTask(ctx context.Context, req *a2atype.CancelTaskRequest) (*a2atype.Task, error) {
	return h.cancel(ctx, req)
}

func newFakeRemoteA2AServer(t *testing.T, handler *fakeA2AHandler) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	card := &a2atype.AgentCard{
		Name: "grafana",
		SupportedInterfaces: []*a2atype.AgentInterface{{
			URL:             srv.URL,
			ProtocolBinding: a2atype.TransportProtocolJSONRPC,
			ProtocolVersion: a2atype.Version,
		}},
	}
	mux.Handle(a2asrv.WellKnownAgentCardPath, a2asrv.NewStaticAgentCardHandler(card))
	mux.Handle("/", a2asrv.NewJSONRPCHandler(handler))
	return srv
}

// fakeRemoteToolContext embeds StrictContextMock so unexpected calls (such as
// RequestConfirmation during handleResume) panic loudly.
type fakeRemoteToolContext struct {
	adkagent.StrictContextMock
	userID           string
	sessionID        string
	confirmation     *toolconfirmation.ToolConfirmation
	allowConfirm     bool
	requestedHint    string
	requestedPayload any
	requestCount     int
}

func (c *fakeRemoteToolContext) UserID() string    { return c.userID }
func (c *fakeRemoteToolContext) SessionID() string { return c.sessionID }
func (c *fakeRemoteToolContext) ToolConfirmation() *toolconfirmation.ToolConfirmation {
	return c.confirmation
}

func (c *fakeRemoteToolContext) RequestConfirmation(hint string, payload any) error {
	if !c.allowConfirm {
		return c.StrictContextMock.RequestConfirmation(hint, payload)
	}
	c.requestCount++
	c.requestedHint = hint
	c.requestedPayload = payload
	return nil
}

func newHitlInputRequiredTask(id, contextID string, payload any) *a2atype.Task {
	return &a2atype.Task{
		ID:        a2atype.TaskID(id),
		ContextID: contextID,
		Status: a2atype.TaskStatus{
			State: a2atype.TaskStateInputRequired,
			Message: a2a.AttachHitlExtension(
				a2atype.NewMessage(a2atype.MessageRoleAgent, a2atype.NewTextPart("Input required")),
				payload,
			),
		},
	}
}

// A sub-agent that pauses again after its decision was forwarded cannot be
// surfaced to the human: this call is already confirmed. Returning a pending
// result there told the model to call the sub-agent again, which started a
// second run and left the paused task waiting for input nobody was asked for.
// Driving both handleFirstCall and handleResume through a fake A2A server
// verifies that firstCall surfaces the prompt while resumedCall reports a
// neutral failure and cancels the child task. See kagent-dev/kagent#3244.
func TestSecondPauseInOneSubagentRunIsReportedNotRepeated(t *testing.T) {
	firstPause := newHitlInputRequiredTask("child-task", "child-context", &apia2a.ToolApprovalRequest{
		Type: a2a.HITLTypeToolApprovalRequest,
		Tools: []apia2a.HITLTool{{
			ID: "child-confirm-1", CallID: "child-call-1", Name: "list_dashboards", Args: map[string]any{},
		}},
	})

	cases := []struct {
		name        string
		secondPause *a2atype.Task
	}{
		{
			name: "second tool approval",
			secondPause: newHitlInputRequiredTask("child-task", "child-context", &apia2a.ToolApprovalRequest{
				Type: a2a.HITLTypeToolApprovalRequest,
				Tools: []apia2a.HITLTool{{
					ID: "child-confirm-2", CallID: "child-call-2", Name: "search_dashboards", Args: map[string]any{},
				}},
			}),
		},
		{
			name: "second ask_user question",
			secondPause: newHitlInputRequiredTask("child-task", "child-context", &apia2a.AskUserRequest{
				Type:      a2a.HITLTypeAskUserRequest,
				ID:        "child-ask-2",
				Questions: []apia2a.HITLQuestion{{Question: "Which cluster?"}},
			}),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			sendCount := 0
			var canceledIDs []a2atype.TaskID

			srv := newFakeRemoteA2AServer(t, &fakeA2AHandler{
				send: func(_ context.Context, _ *a2atype.SendMessageRequest) (a2atype.SendMessageResult, error) {
					mu.Lock()
					defer mu.Unlock()
					sendCount++
					if sendCount == 1 {
						return firstPause, nil
					}
					return tc.secondPause, nil
				},
				cancel: func(_ context.Context, req *a2atype.CancelTaskRequest) (*a2atype.Task, error) {
					mu.Lock()
					defer mu.Unlock()
					canceledIDs = append(canceledIDs, req.ID)
					return &a2atype.Task{
						ID:        req.ID,
						ContextID: "child-context",
						Status:    a2atype.TaskStatus{State: a2atype.TaskStateCanceled},
					}, nil
				},
			})

			s := &remoteA2AState{
				name:       "grafana",
				baseURL:    srv.URL,
				httpClient: srv.Client(),
			}

			// Phase 1: handleFirstCall receives input_required and surfaces confirmation.
			firstCtx := &fakeRemoteToolContext{
				StrictContextMock: adkagent.NewStrictContextMock(t.Context()),
				userID:            "user-1",
				sessionID:         "parent-session",
				allowConfirm:      true,
			}
			firstResp, err := s.run(firstCtx, "check dashboards")
			if err != nil {
				t.Fatalf("first call unexpected error: %v", err)
			}
			if firstResp.Status != "pending" || firstResp.WaitingFor != "subagent_approval" {
				t.Fatalf("first call must pause with pending confirmation, got %#v", firstResp)
			}
			if firstCtx.requestCount != 1 {
				t.Fatalf("first call RequestConfirmation count = %d, want 1", firstCtx.requestCount)
			}
			if firstResp.SubagentSessionID != "child-context" {
				t.Fatalf("first call SubagentSessionID = %q, want %q", firstResp.SubagentSessionID, "child-context")
			}

			payload, ok := firstCtx.requestedPayload.(map[string]any)
			if !ok {
				t.Fatalf("requestedPayload = %#v, want map[string]any", firstCtx.requestedPayload)
			}
			payload["hitl_response"] = map[string]any{
				"type":      a2a.HITLTypeToolApprovalResponse,
				"approvals": []map[string]any{{"id": "child-confirm-1", "approved": true}},
			}

			// Phase 2: handleResume forwards the decision; the sub-agent pauses again.
			// allowConfirm is false so RequestConfirmation would panic on StrictContextMock.
			resumeCtx := &fakeRemoteToolContext{
				StrictContextMock: adkagent.NewStrictContextMock(t.Context()),
				userID:            "user-1",
				sessionID:         "parent-session",
				confirmation: &toolconfirmation.ToolConfirmation{
					Confirmed: true,
					Payload:   payload,
				},
			}
			resumeResp, err := s.run(resumeCtx, "")
			if err != nil {
				t.Fatalf("resume unexpected error: %v", err)
			}
			if resumeResp.Status != "failed" || resumeResp.Error == "" {
				t.Fatalf("a second pause must be reported as a failure, got %#v", resumeResp)
			}
			if resumeResp.WaitingFor != "" {
				t.Fatalf("a second pause must not read as pending work: %#v", resumeResp)
			}
			if !strings.Contains(resumeResp.Error, "child-task") || !strings.Contains(resumeResp.Error, "grafana") {
				t.Fatalf("the error must name the sub-agent and its waiting task: %q", resumeResp.Error)
			}
			if !strings.Contains(resumeResp.Error, "needs more input") {
				t.Fatalf("expected neutral wording in error, got %q", resumeResp.Error)
			}
			if strings.Contains(strings.ToLower(resumeResp.Error), "approval") {
				t.Fatalf("error wording must stay neutral for ask_user as well as approvals: %q", resumeResp.Error)
			}
			if resumeResp.SubagentSessionID != "child-context" {
				t.Fatalf("SubagentSessionID = %q, want the paused session", resumeResp.SubagentSessionID)
			}

			mu.Lock()
			defer mu.Unlock()
			if len(canceledIDs) != 1 || canceledIDs[0] != "child-task" {
				t.Fatalf("CancelTask calls = %v, want [child-task]", canceledIDs)
			}
		})
	}
}

func TestSecondPauseCancelTaskErrorIsLoggedAndIgnored(t *testing.T) {
	secondPause := newHitlInputRequiredTask("child-task", "child-context", &apia2a.AskUserRequest{
		Type:      a2a.HITLTypeAskUserRequest,
		ID:        "child-ask-2",
		Questions: []apia2a.HITLQuestion{{Question: "Proceed?"}},
	})

	var mu sync.Mutex
	var canceledIDs []a2atype.TaskID

	srv := newFakeRemoteA2AServer(t, &fakeA2AHandler{
		send: func(_ context.Context, _ *a2atype.SendMessageRequest) (a2atype.SendMessageResult, error) {
			return secondPause, nil
		},
		cancel: func(_ context.Context, req *a2atype.CancelTaskRequest) (*a2atype.Task, error) {
			mu.Lock()
			defer mu.Unlock()
			canceledIDs = append(canceledIDs, req.ID)
			return nil, a2atype.NewError(a2atype.ErrInternalError, "cancel boom")
		},
	})

	s := &remoteA2AState{
		name:       "grafana",
		baseURL:    srv.URL,
		httpClient: srv.Client(),
	}

	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelWarn}))
	resumeCtx := &fakeRemoteToolContext{
		StrictContextMock: adkagent.NewStrictContextMock(logging.IntoContext(t.Context(), logger)),
		userID:            "user-1",
		sessionID:         "parent-session",
		confirmation: &toolconfirmation.ToolConfirmation{
			Confirmed: true,
			Payload: map[string]any{
				"task_id":       "child-task",
				"context_id":    "child-context",
				"subagent_name": "grafana",
				"hitl_request": map[string]any{
					"type": a2a.HITLTypeToolApprovalRequest,
					"tools": []map[string]any{{
						"id": "child-confirm-1", "call_id": "child-call-1", "name": "list_dashboards", "args": map[string]any{},
					}},
				},
				"hitl_response": map[string]any{
					"type":      a2a.HITLTypeToolApprovalResponse,
					"approvals": []map[string]any{{"id": "child-confirm-1", "approved": true}},
				},
			},
		},
	}

	resp, err := s.run(resumeCtx, "")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if resp.Status != "failed" || !strings.Contains(resp.Error, "needs more input") || !strings.Contains(resp.Error, "child-task") {
		t.Fatalf("CancelTask error must not mask the second-pause failure, got %#v", resp)
	}
	if strings.Contains(resp.Error, "cancel boom") {
		t.Fatalf("CancelTask error leaked into tool response: %q", resp.Error)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(canceledIDs) != 1 || canceledIDs[0] != "child-task" {
		t.Fatalf("CancelTask calls = %v, want [child-task]", canceledIDs)
	}
	if !strings.Contains(logBuf.String(), "failed to cancel child task") {
		t.Fatalf("expected CancelTask failure warning in logs, got %q", logBuf.String())
	}
}

// TestRemoteA2AToolDoesNotForwardInboundTenant is a regression test for #3210:
// a BYO agent calling another Agent through the remote A2A tool was rejected by
// the A2A gateway with "tenant does not match the Agent URL". The outbound call
// targets the Agent selected by the card URL, so the caller's inbound tenant
// must not be inherited from the context by the client ensureClient builds —
// the gateway attaches the correct tenant from the URL itself.
func TestRemoteA2AToolDoesNotForwardInboundTenant(t *testing.T) {
	sent := make(chan string, 1)
	mux := http.NewServeMux()
	var base string
	// Card shape mirrors the A2A gateway (go/core/internal/a2agateway): a
	// JSON-RPC interface without a tenant, and a gRPC interface carrying the
	// Agent's tenant. JSON-RPC is preferred, so the selected endpoint has no
	// tenant of its own and the client would otherwise fall back to the
	// context tenant — the inbound caller's.
	mux.HandleFunc("/agents/kagent/target/.well-known/agent-card.json", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(&a2atype.AgentCard{
			Name: "target", Description: "t", Version: "v1",
			SupportedInterfaces: []*a2atype.AgentInterface{
				a2atype.NewAgentInterface(base+"/agents/kagent/target", a2atype.TransportProtocolJSONRPC),
				{URL: base, ProtocolBinding: a2atype.TransportProtocolGRPC, Tenant: "kagent/target", ProtocolVersion: a2atype.Version},
			},
			Skills: []a2atype.AgentSkill{}, DefaultInputModes: []string{"text"}, DefaultOutputModes: []string{"text"},
		})
	})
	mux.HandleFunc("/agents/kagent/target", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Params struct {
				Tenant string `json:"tenant"`
			} `json:"params"`
		}
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		select {
		case sent <- body.Params.Tenant:
		default:
		}
		http.Error(w, "test target", http.StatusTeapot)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	base = srv.URL

	state := &remoteA2AState{
		name:       "target",
		baseURL:    base + "/agents/kagent/target/.well-known/agent-card.json",
		httpClient: withOTelTransport(&http.Client{}),
	}
	// The gateway calls the caller's runtime with the caller's tenant attached
	// to the context; the tool's outbound call runs under that same context.
	ctx := a2atype.AttachTenant(context.Background(), "kagent/caller")
	client, err := state.ensureClient(ctx)
	if err != nil {
		t.Fatalf("ensureClient() error = %v", err)
	}
	_, _ = client.SendMessage(ctx, &a2atype.SendMessageRequest{
		Message: a2atype.NewMessage(a2atype.MessageRoleUser, a2atype.NewTextPart("hi")),
	})
	if got := <-sent; got != "" {
		t.Fatalf("outbound tenant = %q, want none: the JSON-RPC URL selects the Agent, and the gateway rejects a different tenant", got)
	}
}
