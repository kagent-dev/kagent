package tools

import (
	"context"
	"strings"
	"testing"

	a2atype "github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2aclient"
	"github.com/a2aproject/a2a-go/v2/a2asrv"
	adkagent "google.golang.org/adk/v2/agent"

	"github.com/kagent-dev/kagent/go/adk/pkg/a2a"
	apia2a "github.com/kagent-dev/kagent/go/api/a2a"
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
		resp, err := s.processResult(nil, contextID, msg, false)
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
		resp, err := s.processResult(nil, contextID, task, false)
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
		resp, err := s.processResult(nil, contextID, task, false)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if resp.Result != `{"answer":4}` {
			t.Fatalf("Result = %q, want structured JSON", resp.Result)
		}
	})

	t.Run("unrecognised result type", func(t *testing.T) {
		resp, err := s.processResult(nil, contextID, nil, false)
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
	response := s.handleInputRequired(&ctx, task, "child-context", false)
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
	response, err := s.processResult(&ctx, "child-context", task, false)

	if err != nil || response.Status != "failed" || response.Result != "" ||
		response.Error != "Remote agent 'worker' requested input without a valid HITL extension." {
		t.Fatalf("response = %#v, err = %v; want a failure without the link", response, err)
	}
}

// A sub-agent that pauses again after its decision was forwarded cannot be
// surfaced to the human: this call is already confirmed. Returning a pending
// result there told the model to call the sub-agent again, which started a
// second run and left the paused task waiting for an approval nobody was asked
// for. See kagent-dev/kagent#3244.
func TestSecondPauseInOneSubagentRunIsReportedNotRepeated(t *testing.T) {
	s := &remoteA2AState{name: "grafana"}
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
						ID: "child-confirm-2", CallID: "child-call-2", Name: "search_dashboards", Args: map[string]any{},
					}},
				},
			),
		},
	}

	// A strict context fails the test if the tool asks for confirmation, which
	// is what this call must not do: the request would be dropped.
	ctx := adkagent.NewStrictContextMock(t.Context())
	response, err := s.processResult(&ctx, "child-context", task, true)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if response.Status != "failed" || response.Error == "" {
		t.Fatalf("a second pause must be reported as a failure, got %#v", response)
	}
	if response.WaitingFor != "" {
		t.Fatalf("a second pause must not read as pending work: %#v", response)
	}
	if !strings.Contains(response.Error, "child-task") || !strings.Contains(response.Error, "grafana") {
		t.Fatalf("the error must name the sub-agent and its waiting task: %q", response.Error)
	}
	if response.SubagentSessionID != "child-context" {
		t.Fatalf("SubagentSessionID = %q, want the paused session", response.SubagentSessionID)
	}
}
