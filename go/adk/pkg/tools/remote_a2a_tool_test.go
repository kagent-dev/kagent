package tools

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"iter"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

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

// A delegation the caller gives up on must not leave the remote task running.
// This drives the tool built by NewKAgentRemoteA2ATool against a streaming A2A
// server over HTTP, so it covers moving the HTTP client's Timeout onto the
// call and the real a2a-go client sending tasks/cancel.
func TestRemoteA2AToolCancelsAnAbandonedRemoteTask(t *testing.T) {
	t.Run("Given a streaming remote agent whose task keeps running, when the delegation's HTTP client timeout expires, assert that the remote agent receives tasks/cancel for that task", func(t *testing.T) {
		remote := newHangingStreamingRemote(t, "remote-task-1")
		runnable := newRemoteA2ATool(t, remote.URL, &http.Client{Timeout: 200 * time.Millisecond})

		result, err := runnable.Run(newRemoteToolContext(t, t.Context()), map[string]any{"request": "check the link"})

		if err != nil {
			t.Fatalf("Run returned error: %v", err)
		}
		message, _ := result["error"].(string)
		for _, want := range []string{"no result within 200ms", "remote task remote-task-1 cancelled"} {
			if !strings.Contains(message, want) {
				t.Errorf("tool error %q does not contain %q", message, want)
			}
		}
		remote.assertCancelled(t, "remote-task-1")
	})

	t.Run("Given a streaming remote agent whose task keeps running, when the calling agent's context is cancelled, assert that the remote agent receives tasks/cancel for that task", func(t *testing.T) {
		remote := newHangingStreamingRemote(t, "remote-task-2")
		runnable := newRemoteA2ATool(t, remote.URL, nil)
		ctx, cancel := context.WithCancel(t.Context())
		go func() {
			// The server has written the task event; give the client time to
			// read it, so the tool knows which task to cancel.
			<-remote.streaming
			time.Sleep(200 * time.Millisecond)
			cancel()
		}()

		result, err := runnable.Run(newRemoteToolContext(t, ctx), map[string]any{"request": "check the link"})

		if err != nil {
			t.Fatalf("Run returned error: %v", err)
		}
		if message, _ := result["error"].(string); !strings.Contains(message, "cancelled by its caller") {
			t.Errorf("tool error %q does not report the caller's cancellation", message)
		}
		remote.assertCancelled(t, "remote-task-2")
	})
}

func TestSendAndWaitResult(t *testing.T) {
	reply := a2atype.NewMessage(a2atype.MessageRoleAgent, a2atype.NewTextPart("hi"))
	completed := remoteTaskIn(a2atype.TaskStateCompleted)
	statusUpdate := a2atype.NewStatusUpdateEvent(remoteTaskIn(a2atype.TaskStateWorking), a2atype.TaskStateCompleted, nil)

	scenarios := []struct {
		name      string
		remote    *fakeRemote
		wantState a2atype.TaskState
		wantReply bool
	}{
		{
			name:      "Given a remote agent that answers with a message, when the delegation runs, assert that the message is returned",
			remote:    &fakeRemote{stream: streamOf(reply)},
			wantReply: true,
		},
		{
			name:      "Given a remote task that completes, when the delegation runs, assert that the completed task is returned",
			remote:    &fakeRemote{stream: streamOf(remoteTaskIn(a2atype.TaskStateWorking), completed)},
			wantState: a2atype.TaskStateCompleted,
		},
		{
			name:      "Given a remote task that pauses for input, when the delegation runs, assert that the input-required task is returned",
			remote:    &fakeRemote{stream: streamOf(remoteTaskIn(a2atype.TaskStateInputRequired))},
			wantState: a2atype.TaskStateInputRequired,
		},
		{
			name:      "Given a remote task that pauses for a URL elicitation, when the delegation runs, assert that the auth-required task is returned",
			remote:    &fakeRemote{stream: streamOf(remoteTaskIn(a2atype.TaskStateAuthRequired))},
			wantState: a2atype.TaskStateAuthRequired,
		},
		{
			name:      "Given a stream that ends on an auth-required status update, when the delegation runs, assert that the fetched auth-required task is returned",
			remote:    &fakeRemote{stream: streamOf(remoteTaskIn(a2atype.TaskStateWorking), a2atype.NewStatusUpdateEvent(remoteTaskIn(a2atype.TaskStateWorking), a2atype.TaskStateAuthRequired, nil)), getTask: remoteTaskIn(a2atype.TaskStateAuthRequired)},
			wantState: a2atype.TaskStateAuthRequired,
		},
		{
			name:      "Given a stream that ends on a completed status update, when the delegation runs, assert that the fetched completed task is returned",
			remote:    &fakeRemote{stream: streamOf(remoteTaskIn(a2atype.TaskStateWorking), statusUpdate), getTask: completed},
			wantState: a2atype.TaskStateCompleted,
		},
	}
	for _, sc := range scenarios {
		t.Run(sc.name, func(t *testing.T) {
			got, err := (&remoteA2AState{name: "worker"}).sendAndWait(t.Context(), sc.remote, newSendRequest())

			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			switch r := got.(type) {
			case *a2atype.Message:
				if !sc.wantReply {
					t.Fatalf("got a message, want a task in %s", sc.wantState)
				}
			case *a2atype.Task:
				if r.Status.State != sc.wantState {
					t.Fatalf("state = %s, want %s", r.Status.State, sc.wantState)
				}
			default:
				t.Fatalf("got %T, want a message or task", got)
			}
			if len(sc.remote.cancelled) != 0 {
				t.Fatalf("cancelled %v, want no cancel for a delegation that finished", sc.remote.cancelled)
			}
		})
	}

	t.Run("Given a stream that ends while the remote task is still working, when the delegation runs, assert that it fails without a result", func(t *testing.T) {
		remote := &fakeRemote{stream: streamOf(remoteTaskIn(a2atype.TaskStateWorking)), getTask: remoteTaskIn(a2atype.TaskStateWorking)}

		got, err := (&remoteA2AState{name: "worker"}).sendAndWait(t.Context(), remote, newSendRequest())

		if got != nil || err == nil || !strings.Contains(err.Error(), "still") {
			t.Fatalf("got (%v, %v), want no result and a still-running error", got, err)
		}
	})

	t.Run("Given a remote agent that sends no events, when the delegation runs, assert that no result and no error are returned", func(t *testing.T) {
		got, err := (&remoteA2AState{name: "worker"}).sendAndWait(t.Context(), &fakeRemote{stream: streamOf()}, newSendRequest())

		if got != nil || err != nil {
			t.Fatalf("got (%v, %v), want (nil, nil)", got, err)
		}
	})
}

func TestSendAndWaitAbandoned(t *testing.T) {
	const callTimeout = 20 * time.Millisecond
	// ownTimeout bounds the call by the delegation's own timeout.
	ownTimeout := func(t *testing.T, s *remoteA2AState) (context.Context, context.CancelFunc) {
		return s.withCallTimeout(t.Context())
	}
	// callerDeadline gives the caller a deadline shorter than the delegation's own.
	callerDeadline := func(t *testing.T, s *remoteA2AState) (context.Context, context.CancelFunc) {
		s.callTimeout = time.Hour
		parent, cancelParent := context.WithTimeout(t.Context(), callTimeout)
		ctx, cancel := s.withCallTimeout(parent)
		return ctx, func() { cancel(); cancelParent() }
	}
	callerCancels := func(t *testing.T, s *remoteA2AState) (context.Context, context.CancelFunc) {
		ctx, cancel := context.WithCancel(t.Context())
		time.AfterFunc(callTimeout, cancel)
		return ctx, cancel
	}

	scenarios := []struct {
		name       string
		call       func(*testing.T, *remoteA2AState) (context.Context, context.CancelFunc)
		stream     func(context.Context) iter.Seq2[a2atype.Event, error]
		cancelErr  error
		wantCancel []a2atype.TaskID
		wantInErr  []string
	}{
		{
			name:       "Given a running remote task, when the delegation's own timeout expires, assert that the task is cancelled and the timeout is reported",
			call:       ownTimeout,
			stream:     hangAfter(remoteTaskIn(a2atype.TaskStateWorking)),
			wantCancel: []a2atype.TaskID{"task-1"},
			wantInErr:  []string{"no result within 20ms", "remote task task-1 cancelled"},
		},
		{
			name:       "Given a running remote task, when the caller's shorter deadline expires, assert that the task is cancelled and the caller's deadline is reported",
			call:       callerDeadline,
			stream:     hangAfter(remoteTaskIn(a2atype.TaskStateWorking)),
			wantCancel: []a2atype.TaskID{"task-1"},
			wantInErr:  []string{"caller's deadline exceeded", "remote task task-1 cancelled"},
		},
		{
			name:       "Given a running remote task, when the caller cancels the delegation, assert that the task is cancelled and the cancellation is reported",
			call:       callerCancels,
			stream:     hangAfter(remoteTaskIn(a2atype.TaskStateWorking)),
			wantCancel: []a2atype.TaskID{"task-1"},
			wantInErr:  []string{"cancelled by its caller", "remote task task-1 cancelled"},
		},
		{
			name:      "Given a remote agent that has not reported a task yet, when the delegation's own timeout expires, assert that nothing is cancelled and the timeout is reported",
			call:      ownTimeout,
			stream:    hangAfter(),
			wantInErr: []string{"no result within 20ms"},
		},
		{
			name:       "Given a running remote task whose cancel fails, when the delegation's own timeout expires, assert that the timeout and the failed cancel are both reported",
			call:       ownTimeout,
			stream:     hangAfter(remoteTaskIn(a2atype.TaskStateWorking)),
			cancelErr:  errors.New("boom"),
			wantCancel: []a2atype.TaskID{"task-1"},
			wantInErr:  []string{"no result within 20ms", "cancelling remote task task-1 failed", "boom"},
		},
	}
	for _, sc := range scenarios {
		t.Run(sc.name, func(t *testing.T) {
			s := &remoteA2AState{name: "worker", callTimeout: callTimeout}
			ctx, cancel := sc.call(t, s)
			defer cancel()
			remote := &fakeRemote{stream: sc.stream, cancelErr: sc.cancelErr}

			got, err := s.sendAndWait(ctx, remote, newSendRequest())

			if got != nil || err == nil {
				t.Fatalf("got (%v, %v), want an error and no result", got, err)
			}
			for _, want := range sc.wantInErr {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q does not contain %q", err, want)
				}
			}
			if !slices.Equal(remote.cancelled, sc.wantCancel) {
				t.Errorf("cancelled = %v, want %v", remote.cancelled, sc.wantCancel)
			}
			if len(sc.wantCancel) > 0 && !remote.cancelCtxLive {
				t.Error("tasks/cancel was sent on the already-ended call context")
			}
		})
	}

	t.Run("Given a HITL resume that names its task, when the delegation's own timeout expires before any event, assert that the named task is cancelled", func(t *testing.T) {
		req := newSendRequest()
		req.Message.TaskID = "task-9"
		remote := &fakeRemote{stream: hangAfter()}
		s := &remoteA2AState{name: "worker", callTimeout: callTimeout}
		ctx, cancel := s.withCallTimeout(t.Context())
		defer cancel()

		if _, err := s.sendAndWait(ctx, remote, req); err == nil {
			t.Fatal("want an error")
		}

		if !slices.Equal(remote.cancelled, []a2atype.TaskID{"task-9"}) {
			t.Fatalf("cancelled = %v, want [task-9]", remote.cancelled)
		}
	})
}

// fakeRemote stands in for the remote agent's A2A client.
type fakeRemote struct {
	stream    func(ctx context.Context) iter.Seq2[a2atype.Event, error]
	getTask   *a2atype.Task
	cancelErr error

	cancelled     []a2atype.TaskID
	cancelCtxLive bool
}

func (f *fakeRemote) SendStreamingMessage(ctx context.Context, _ *a2atype.SendMessageRequest) iter.Seq2[a2atype.Event, error] {
	return f.stream(ctx)
}

func (f *fakeRemote) GetTask(_ context.Context, req *a2atype.GetTaskRequest) (*a2atype.Task, error) {
	if f.getTask == nil {
		return nil, fmt.Errorf("task %s not found", req.ID)
	}
	return f.getTask, nil
}

func (f *fakeRemote) CancelTask(ctx context.Context, req *a2atype.CancelTaskRequest) (*a2atype.Task, error) {
	f.cancelled = append(f.cancelled, req.ID)
	f.cancelCtxLive = ctx.Err() == nil
	return nil, f.cancelErr
}

func streamOf(evs ...a2atype.Event) func(context.Context) iter.Seq2[a2atype.Event, error] {
	return func(context.Context) iter.Seq2[a2atype.Event, error] {
		return func(yield func(a2atype.Event, error) bool) {
			for _, e := range evs {
				if !yield(e, nil) {
					return
				}
			}
		}
	}
}

// hangAfter yields evs, then blocks until ctx ends and reports its error, like
// a stream whose remote task keeps running.
func hangAfter(evs ...a2atype.Event) func(context.Context) iter.Seq2[a2atype.Event, error] {
	return func(ctx context.Context) iter.Seq2[a2atype.Event, error] {
		return func(yield func(a2atype.Event, error) bool) {
			for _, e := range evs {
				if !yield(e, nil) {
					return
				}
			}
			<-ctx.Done()
			yield(nil, ctx.Err())
		}
	}
}

func remoteTaskIn(state a2atype.TaskState) *a2atype.Task {
	return &a2atype.Task{ID: "task-1", ContextID: "ctx-1", Status: a2atype.TaskStatus{State: state}}
}

func newSendRequest() *a2atype.SendMessageRequest {
	return &a2atype.SendMessageRequest{Message: a2atype.NewMessage(a2atype.MessageRoleUser, a2atype.NewTextPart("go"))}
}

// hangingStreamingRemote is an A2A server that advertises streaming, streams
// one working task, then holds the stream open until the client goes away.
type hangingStreamingRemote struct {
	*httptest.Server
	streaming chan struct{}
	cancelled chan a2atype.TaskID
}

type streamingA2AHandler struct {
	a2asrv.RequestHandler
	remote *hangingStreamingRemote
	taskID a2atype.TaskID
}

func (h *streamingA2AHandler) SendStreamingMessage(ctx context.Context, _ *a2atype.SendMessageRequest) iter.Seq2[a2atype.Event, error] {
	return func(yield func(a2atype.Event, error) bool) {
		task := &a2atype.Task{ID: h.taskID, ContextID: "remote-context", Status: a2atype.TaskStatus{State: a2atype.TaskStateWorking}}
		if !yield(task, nil) {
			return
		}
		close(h.remote.streaming)
		<-ctx.Done()
	}
}

func (h *streamingA2AHandler) CancelTask(_ context.Context, req *a2atype.CancelTaskRequest) (*a2atype.Task, error) {
	h.remote.cancelled <- req.ID
	return &a2atype.Task{ID: req.ID, ContextID: "remote-context", Status: a2atype.TaskStatus{State: a2atype.TaskStateCanceled}}, nil
}

func newHangingStreamingRemote(t *testing.T, taskID a2atype.TaskID) *hangingStreamingRemote {
	t.Helper()
	mux := http.NewServeMux()
	remote := &hangingStreamingRemote{
		Server:    httptest.NewServer(mux),
		streaming: make(chan struct{}),
		cancelled: make(chan a2atype.TaskID, 1),
	}
	t.Cleanup(remote.Close)
	card := &a2atype.AgentCard{
		Name:         "worker",
		Capabilities: a2atype.AgentCapabilities{Streaming: true},
		SupportedInterfaces: []*a2atype.AgentInterface{{
			URL:             remote.URL,
			ProtocolBinding: a2atype.TransportProtocolJSONRPC,
			ProtocolVersion: a2atype.Version,
		}},
	}
	mux.Handle(a2asrv.WellKnownAgentCardPath, a2asrv.NewStaticAgentCardHandler(card))
	mux.Handle("/", a2asrv.NewJSONRPCHandler(&streamingA2AHandler{remote: remote, taskID: taskID}))
	return remote
}

func (r *hangingStreamingRemote) assertCancelled(t *testing.T, want a2atype.TaskID) {
	t.Helper()
	select {
	case got := <-r.cancelled:
		if got != want {
			t.Fatalf("tasks/cancel for %q, want %q", got, want)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("remote agent never received tasks/cancel for %q", want)
	}
}

func newRemoteA2ATool(t *testing.T, url string, client *http.Client) interface {
	Run(adkagent.Context, any) (map[string]any, error)
} {
	t.Helper()
	built, err := NewKAgentRemoteA2ATool("worker", "Does the work.", url, client, nil, false, false)
	if err != nil {
		t.Fatalf("NewKAgentRemoteA2ATool: %v", err)
	}
	runnable, ok := built.(interface {
		Run(adkagent.Context, any) (map[string]any, error)
	})
	if !ok {
		t.Fatalf("tool %T cannot be run", built)
	}
	return runnable
}

func newRemoteToolContext(t *testing.T, ctx context.Context) *fakeRemoteToolContext {
	t.Helper()
	return &fakeRemoteToolContext{
		StrictContextMock: adkagent.NewStrictContextMock(ctx),
		userID:            "user-1",
		sessionID:         "parent-session",
	}
}
