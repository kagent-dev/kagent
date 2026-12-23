package a2a

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	a2atype "github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2asrv"
	sdktaskstore "github.com/a2aproject/a2a-go/v2/a2asrv/taskstore"
	"github.com/stretchr/testify/require"
	"google.golang.org/adk/v2/tool/toolconfirmation"

	apia2a "github.com/kagent-dev/kagent/go/api/a2a"
)

func TestNestedURLElicitationPreservesChildCorrelation(t *testing.T) {
	for _, action := range []string{apia2a.URLElicitationAccept, apia2a.URLElicitationDecline, apia2a.URLElicitationCancel} {
		t.Run("Given a child URL pause, when the parent answers "+action+", assert that the child receives its own request ID", func(t *testing.T) {
			child := &apia2a.URLElicitationRequest{Type: apia2a.HITLTypeURLElicitationRequest, ID: "child-request", Server: "connector", URL: "https://example.com/approve"}
			state := RemoteHitlState{TaskID: "child-task", SubagentName: "child-agent", URLElicitationRequest: child}
			roundTrip := ParseRemoteHitlState(state.ToMap())
			require.NotNil(t, roundTrip)
			require.Equal(t, child, roundTrip.URLElicitationRequest)
			require.NotContains(t, RemoteHitlHint(roundTrip), child.URL)
			pause := BuildHITLStatusMessage(a2atype.NewMessage(a2atype.MessageRoleAgent,
				confirmationPart("parent-call", "remote", "call", nil, state.ToMap())), true)
			request := GetURLElicitationRequest(pause)
			require.NotNil(t, request)
			require.NotNil(t, request.Nested)
			require.Equal(t, state.TaskID, request.Nested.TaskID)
			require.Equal(t, child.ID, request.Nested.RequestID)
			stored := &a2atype.Task{Status: a2atype.TaskStatus{State: a2atype.TaskStateInputRequired, Message: pause}}
			answer := hitlDecisionMessage(&apia2a.URLElicitationResponse{Type: apia2a.HITLTypeURLElicitationResponse, ID: request.ID, Action: action})
			resume, err := BuildResumeHITLMessage(stored, answer)
			require.NoError(t, err)
			require.Len(t, resume.Parts, 1)
			data := resume.Parts[0].Data().(map[string]any)
			response := data["response"].(map[string]any)
			var confirmation toolconfirmation.ToolConfirmation
			require.NoError(t, json.Unmarshal([]byte(stringValue(response["response"])), &confirmation))
			require.True(t, confirmation.Confirmed)
			forwarded := ParseRemoteHitlState(confirmation.Payload.(map[string]any))
			require.NotNil(t, forwarded)
			require.Equal(t, child.ID, forwarded.URLElicitationResponse.ID)
			require.Equal(t, action, forwarded.URLElicitationResponse.Action)
		})
	}
}

func TestNestedURLPlainReplyDeclinesChild(t *testing.T) {
	t.Run("Given a child URL pause, when the person replies with text, assert that the child receives a correlated decline", func(t *testing.T) {
		child := &apia2a.URLElicitationRequest{Type: apia2a.HITLTypeURLElicitationRequest, ID: "child-request", Server: "child-server", URL: "https://example.com/approve"}
		state := RemoteHitlState{TaskID: "child-task", SubagentName: "configured-child", URLElicitationRequest: child}
		pause := BuildHITLStatusMessage(a2atype.NewMessage(a2atype.MessageRoleAgent,
			confirmationPart("parent-call", "remote", "call", nil, state.ToMap())), true)
		stored := &a2atype.Task{Status: a2atype.TaskStatus{State: a2atype.TaskStateAuthRequired, Message: pause}}
		resume := BuildURLElicitationReplyMessage(stored, a2atype.NewMessage(a2atype.MessageRoleUser, a2atype.NewTextPart("Use another source")))
		require.NotNil(t, resume)
		require.Len(t, resume.Parts, 2)
		response := resume.Parts[0].Data().(map[string]any)["response"].(map[string]any)
		var confirmation toolconfirmation.ToolConfirmation
		require.NoError(t, json.Unmarshal([]byte(stringValue(response["response"])), &confirmation))
		require.True(t, confirmation.Confirmed)
		forwarded := ParseRemoteHitlState(confirmation.Payload.(map[string]any))
		require.NotNil(t, forwarded)
		require.Equal(t, "child-task", forwarded.TaskID)
		require.Equal(t, child.ID, forwarded.URLElicitationResponse.ID)
		require.Equal(t, apia2a.URLElicitationDecline, forwarded.URLElicitationResponse.Action)
		require.Contains(t, resume.Parts[1].Text(), "Use another source")
		require.Contains(t, resume.Parts[1].Text(), "configured-child")
		require.NotContains(t, resume.Parts[1].Text(), "child-server")
	})
}

func dataPart(data map[string]any, metadata map[string]any) *a2atype.Part {
	part := a2atype.NewDataPart(data)
	part.Metadata = metadata
	return part
}

func confirmationPart(id, toolName, toolID string, args, payload map[string]any) *a2atype.Part {
	return dataPart(map[string]any{
		"name": toolconfirmation.FunctionCallName,
		"id":   id,
		"args": map[string]any{
			"originalFunctionCall": map[string]any{"name": toolName, "id": toolID, "args": args},
			"toolConfirmation":     map[string]any{"hint": "Please confirm", "payload": payload},
		},
	}, map[string]any{"adk_type": "function_call", "adk_is_long_running": true})
}

func hintedConfirmationPart(id, toolName, toolID, hint string) *a2atype.Part {
	return dataPart(map[string]any{
		"name": toolconfirmation.FunctionCallName,
		"id":   id,
		"args": map[string]any{
			"originalFunctionCall": map[string]any{"name": toolName, "id": toolID},
			"toolConfirmation":     map[string]any{"hint": hint},
		},
	}, map[string]any{"adk_type": "function_call", "adk_is_long_running": true})
}

func hintlessConfirmationPart(id, toolName, toolID string) *a2atype.Part {
	return dataPart(map[string]any{
		"name": toolconfirmation.FunctionCallName,
		"id":   id,
		"args": map[string]any{
			"originalFunctionCall": map[string]any{"name": toolName, "id": toolID},
		},
	}, map[string]any{"adk_type": "function_call", "adk_is_long_running": true})
}

func askUserConfirmationPart(id, toolID string, questions []any, hint string) *a2atype.Part {
	return dataPart(map[string]any{
		"name": toolconfirmation.FunctionCallName,
		"id":   id,
		"args": map[string]any{
			"originalFunctionCall": map[string]any{
				"name": "ask_user", "id": toolID, "args": map[string]any{"questions": questions},
			},
			"toolConfirmation": map[string]any{"hint": hint},
		},
	}, map[string]any{"adk_type": "function_call", "adk_is_long_running": true})
}

func messageText(message *a2atype.Message) string {
	var text strings.Builder
	for _, part := range message.Parts {
		if content, ok := part.Content.(a2atype.Text); ok {
			text.WriteString(string(content))
		}
	}
	return text.String()
}

func hitlDecisionMessage(payload any) *a2atype.Message {
	message := a2atype.NewMessage(a2atype.MessageRoleUser, a2atype.NewTextPart("Decision"))
	return AttachHitlExtension(message, payload)
}

func TestHitlExtensionAttachAndParse(t *testing.T) {
	message := hitlDecisionMessage(&apia2a.ToolApprovalResponse{
		Type:      HITLTypeToolApprovalResponse,
		Approvals: []apia2a.ToolApproval{{ID: "confirm-1", Approved: true}},
	})
	payload := GetToolApprovalResponse(message)
	if payload == nil || len(payload.Approvals) != 1 || !payload.Approvals[0].Approved {
		t.Fatalf("unexpected HITL payload: %#v", payload)
	}
}

func TestHitlExtensionRejectsEmptyApprovals(t *testing.T) {
	message := AttachHitlExtension(
		a2atype.NewMessage(a2atype.MessageRoleUser, a2atype.NewTextPart("Decision")),
		map[string]any{"type": HITLTypeToolApprovalResponse, "approvals": []any{}},
	)
	if GetToolApprovalResponse(message) != nil {
		t.Fatal("empty approvals should not decode")
	}
}

func TestHitlExtensionDoesNotReadLegacyDataPart(t *testing.T) {
	legacy := a2atype.NewMessage(a2atype.MessageRoleUser, a2atype.NewDataPart(map[string]any{"decision_type": "approve"}))
	if IsHITLResponse(legacy) {
		t.Fatal("legacy DataPart was treated as a HITL response")
	}
}

// TestHITLActivationInterceptorSplitsJoinedHeader covers clients that send
// A2A-Extensions as one comma-separated value, as the UI does.
func TestHITLActivationInterceptorSplitsJoinedHeader(t *testing.T) {
	ctx, callCtx := a2asrv.NewCallContext(t.Context(), a2asrv.NewServiceParams(map[string][]string{
		a2atype.SvcParamExtensions: {HITLExtensionURI + "," + UsageExtensionURI},
	}))
	if _, _, err := HITLActivationInterceptor().Before(ctx, callCtx, &a2asrv.Request{}); err != nil {
		t.Fatalf("Before() error = %v", err)
	}
	if !apia2a.HITLActive(ctx) {
		t.Fatal("HITL was not activated from a joined header value")
	}
}

func TestHITLActivationInterceptor(t *testing.T) {
	ctx, callCtx := a2asrv.NewCallContext(context.Background(), a2asrv.NewServiceParams(map[string][]string{
		a2atype.SvcParamExtensions: {HITLExtensionURI},
	}))
	if _, _, err := HITLActivationInterceptor().Before(ctx, callCtx, &a2asrv.Request{}); err != nil {
		t.Fatalf("Before() error = %v", err)
	}
	if !apia2a.HITLActive(ctx) {
		t.Fatal("HITL was not activated")
	}
}

func TestBuildHITLStatusMessage(t *testing.T) {
	t.Run("tool approval", func(t *testing.T) {
		internal := a2atype.NewMessage(a2atype.MessageRoleAgent,
			confirmationPart("confirm-1", "delete_file", "call-1", map[string]any{"path": "/tmp/x"}, nil))
		payload := GetToolApprovalRequest(BuildHITLStatusMessage(internal, true))
		if payload == nil || payload.Tools[0].ID != "confirm-1" {
			t.Fatalf("payload = %#v", payload)
		}
	})

	t.Run("ask user", func(t *testing.T) {
		questions := []any{map[string]any{
			"question": "Which databases?", "choices": []any{"PostgreSQL", "MySQL"}, "multiple": true,
		}}
		internal := a2atype.NewMessage(a2atype.MessageRoleAgent,
			confirmationPart("confirm-2", "ask_user", "call-2", map[string]any{"questions": questions}, nil))
		payload := GetAskUserRequest(BuildHITLStatusMessage(internal, true))
		if payload == nil || len(payload.Questions) != 1 || payload.Questions[0].Question != "Which databases?" ||
			!slices.Equal(payload.Questions[0].Choices, []string{"PostgreSQL", "MySQL"}) || !payload.Questions[0].Multiple {
			t.Fatalf("payload = %#v", payload)
		}
	})

	t.Run("ask user without questions asks for approval", func(t *testing.T) {
		internal := a2atype.NewMessage(a2atype.MessageRoleAgent,
			hintlessConfirmationPart("confirm-2", "ask_user", "call-2"))
		public := BuildHITLStatusMessage(internal, true)
		if GetAskUserRequest(public) != nil {
			t.Fatal("an ask_user call without questions must not become an ask_user request")
		}
		payload := GetToolApprovalRequest(public)
		if payload == nil || payload.Tools[0].Name != "ask_user" {
			t.Fatalf("payload = %#v", payload)
		}
		if want := "Approval is required for tool(s): ask_user"; messageText(public) != want {
			t.Errorf("text = %q, want %q", messageText(public), want)
		}
	})

	t.Run("ask user drops questions without text", func(t *testing.T) {
		questions := []any{map[string]any{"question": ""}, map[string]any{"question": "Which cluster?"}}
		internal := a2atype.NewMessage(a2atype.MessageRoleAgent,
			confirmationPart("confirm-2", "ask_user", "call-2", map[string]any{"questions": questions}, nil))
		public := BuildHITLStatusMessage(internal, true)
		payload := GetAskUserRequest(public)
		if payload == nil || len(payload.Questions) != 1 || payload.Questions[0].Question != "Which cluster?" {
			t.Fatalf("payload = %#v", payload)
		}
		if want := "Which cluster?"; messageText(public) != want {
			t.Errorf("text = %q, want %q", messageText(public), want)
		}
	})

	t.Run("nested subagent", func(t *testing.T) {
		remote := RemoteHitlState{
			TaskID: "child-task", ContextID: "child-context", SubagentName: "k8s_agent",
			ToolApprovalRequest: &apia2a.ToolApprovalRequest{
				Type: HITLTypeToolApprovalRequest,
				Tools: []apia2a.HITLTool{{
					ID: "child-confirm", CallID: "child-call", Name: "delete_pod",
					Args: map[string]any{"name": "api"},
				}},
			},
		}
		payload := GetToolApprovalRequest(BuildHITLStatusMessage(
			a2atype.NewMessage(a2atype.MessageRoleAgent,
				confirmationPart("parent-confirm", "k8s_agent", "parent-call", nil, remote.ToMap())),
			true,
		))
		if payload == nil || payload.Nested == nil || payload.Nested.Tools[0].CallID != "child-call" {
			t.Fatalf("payload = %#v", payload)
		}
	})

	t.Run("not activated", func(t *testing.T) {
		public := BuildHITLStatusMessage(a2atype.NewMessage(a2atype.MessageRoleAgent,
			confirmationPart("confirm-1", "delete_file", "call-1", nil, nil)), false)
		if GetToolApprovalRequest(public) != nil {
			t.Fatalf("unexpected payload on inactive client")
		}
		if want := "Please confirm (delete_file)"; messageText(public) != want {
			t.Errorf("text = %q, want %q", messageText(public), want)
		}
	})

	t.Run("not activated without a tool hint names the tool", func(t *testing.T) {
		public := BuildHITLStatusMessage(a2atype.NewMessage(a2atype.MessageRoleAgent,
			hintlessConfirmationPart("confirm-1", "delete_file", "call-1")), false)
		if want := "Approval is required for tool(s): delete_file"; messageText(public) != want {
			t.Errorf("text = %q, want %q", messageText(public), want)
		}
	})

	t.Run("several tools keep every hint and every name", func(t *testing.T) {
		internal := a2atype.NewMessage(a2atype.MessageRoleAgent,
			confirmationPart("confirm-1", "delete_file", "call-1", nil, nil),
			hintlessConfirmationPart("confirm-2", "restart_pod", "call-2"))
		want := "Please confirm (delete_file, restart_pod)"
		if text := messageText(BuildHITLStatusMessage(internal, false)); text != want {
			t.Errorf("text = %q, want %q", text, want)
		}
	})

	t.Run("hints join in tool order", func(t *testing.T) {
		internal := a2atype.NewMessage(a2atype.MessageRoleAgent,
			hintedConfirmationPart("confirm-1", "delete_file", "call-1", "First hint"),
			hintedConfirmationPart("confirm-2", "restart_pod", "call-2", "Second hint"))
		want := "First hint; Second hint (delete_file, restart_pod)"
		if text := messageText(BuildHITLStatusMessage(internal, false)); text != want {
			t.Errorf("text = %q, want %q", text, want)
		}
	})

	t.Run("activated payload hint repeats the text", func(t *testing.T) {
		public := BuildHITLStatusMessage(a2atype.NewMessage(a2atype.MessageRoleAgent,
			hintlessConfirmationPart("confirm-1", "delete_file", "call-1")), true)
		payload := GetToolApprovalRequest(public)
		if payload == nil {
			t.Fatal("payload = nil, want a tool approval request")
		}
		if payload.Hint != messageText(public) {
			t.Errorf("hint = %q, text = %q, want them identical", payload.Hint, messageText(public))
		}
	})

	t.Run("not activated ask_user carries the question", func(t *testing.T) {
		questions := []any{map[string]any{"question": "Which database?"}}
		internal := a2atype.NewMessage(a2atype.MessageRoleAgent,
			askUserConfirmationPart("confirm-2", "call-2", questions, "Which database?"))
		public := BuildHITLStatusMessage(internal, false)
		if GetAskUserRequest(public) != nil {
			t.Fatal("unexpected payload on inactive client")
		}
		if want := "Which database?"; messageText(public) != want {
			t.Errorf("text = %q, want the question verbatim %q", messageText(public), want)
		}
	})

	t.Run("non-confirmation long-running call", func(t *testing.T) {
		public := BuildHITLStatusMessage(a2atype.NewMessage(a2atype.MessageRoleAgent,
			dataPart(map[string]any{"name": "auth_required"}, map[string]any{
				"adk_type": "function_call", "adk_is_long_running": true,
			})), true)
		if GetToolApprovalRequest(public) != nil {
			t.Fatal("non-confirmation long-running call produced HITL payload")
		}
	})
}

func TestBuildResumeHITLMessageAskUser(t *testing.T) {
	incoming := hitlDecisionMessage(&apia2a.AskUserResponse{
		Type: HITLTypeAskUserResponse, ID: "confirm-1",
		Answers: []apia2a.AskUserAnswer{{Answer: []string{"PostgreSQL"}}},
	})
	stored := &a2atype.Task{Status: a2atype.TaskStatus{
		State: a2atype.TaskStateInputRequired,
		Message: AttachHitlExtension(a2atype.NewMessage(a2atype.MessageRoleAgent, a2atype.NewTextPart("Answer required")), &apia2a.AskUserRequest{
			Type: HITLTypeAskUserRequest, ID: "confirm-1",
			Questions: []apia2a.HITLQuestion{{Question: "Which database?"}},
		}),
	}}
	resume, err := BuildResumeHITLMessage(stored, incoming)
	if err != nil || len(resume.Parts) != 1 {
		t.Fatalf("resume = %#v, err = %v", resume, err)
	}
}

func TestBuildResumeHITLMessageBatchFlattensApprovals(t *testing.T) {
	stored := &a2atype.Task{Status: a2atype.TaskStatus{
		State: a2atype.TaskStateInputRequired,
		Message: AttachHitlExtension(a2atype.NewMessage(a2atype.MessageRoleAgent, a2atype.NewTextPart("Approval required")), &apia2a.ToolApprovalRequest{
			Type: HITLTypeToolApprovalRequest,
			Tools: []apia2a.HITLTool{
				{ID: "confirm-1", CallID: "call-1", Name: "delete_file", Args: map[string]any{}},
				{ID: "confirm-2", CallID: "call-2", Name: "restart_pod", Args: map[string]any{}},
			},
		}),
	}}
	incoming := hitlDecisionMessage(&apia2a.ToolApprovalResponse{
		Type: HITLTypeToolApprovalResponse,
		Approvals: []apia2a.ToolApproval{
			{ID: "confirm-1", Approved: true},
			{ID: "confirm-2", Approved: false, RejectionReason: "not now"},
		},
	})
	resume, err := BuildResumeHITLMessage(stored, incoming)
	if err != nil || len(resume.Parts) != 2 {
		t.Fatalf("resume parts = %v, err = %v", len(resume.Parts), err)
	}
}

func TestBuildResumeHITLMessageNestedAskUser(t *testing.T) {
	stored := &a2atype.Task{Status: a2atype.TaskStatus{
		State: a2atype.TaskStateInputRequired,
		Message: AttachHitlExtension(a2atype.NewMessage(a2atype.MessageRoleAgent, a2atype.NewTextPart("Answer required")), &apia2a.AskUserRequest{
			Type: HITLTypeAskUserRequest, ID: "parent-confirm",
			Questions: []apia2a.HITLQuestion{{Question: "Which namespace?"}},
			Nested: &apia2a.NestedHITLRequest{
				TaskID: "child-task", ContextID: "child-context", SubagentName: "child",
				Tools: []apia2a.HITLTool{{ID: "child-confirm", CallID: "child-call", Name: "ask_user", Args: map[string]any{}}},
			},
		}),
	}}
	answer := func(id string) *a2atype.Message {
		return hitlDecisionMessage(&apia2a.AskUserResponse{
			Type: HITLTypeAskUserResponse, ID: id,
			Answers: []apia2a.AskUserAnswer{{Answer: []string{"default"}}},
		})
	}
	if err := apia2a.ValidateHITLDecision(stored, answer("child-confirm")); err == nil {
		t.Fatal("ValidateHITLDecision() accepted the child ID")
	}
	if _, err := BuildResumeHITLMessage(stored, answer("child-confirm")); err == nil {
		t.Fatal("BuildResumeHITLMessage() accepted the child ID")
	}
	incoming := answer("parent-confirm")
	if err := apia2a.ValidateHITLDecision(stored, incoming); err != nil {
		t.Fatalf("ValidateHITLDecision() error = %v", err)
	}
	resume, err := BuildResumeHITLMessage(stored, incoming)
	if err != nil {
		t.Fatalf("BuildResumeHITLMessage() error = %v", err)
	}
	response := asDataPart(resume.Parts[0])[PartKeyResponse].(map[string]any)["response"].(string)
	var confirmation toolconfirmation.ToolConfirmation
	if err := json.Unmarshal([]byte(response), &confirmation); err != nil {
		t.Fatalf("confirmation JSON: %v", err)
	}
	state := ParseRemoteHitlState(confirmation.Payload.(map[string]any))
	if state == nil || state.AskUserResponse == nil || len(state.AskUserResponse.Answers) != 1 {
		t.Fatalf("nested confirmation payload = %#v", confirmation.Payload)
	}
	if state.AskUserRequest.ID != "child-confirm" || state.AskUserResponse.ID != "child-confirm" {
		t.Fatalf("forwarded IDs = %q, %q, want child-confirm", state.AskUserRequest.ID, state.AskUserResponse.ID)
	}
}

func TestBuildResumeHITLMessageNestedApprovals(t *testing.T) {
	stored := &a2atype.Task{Status: a2atype.TaskStatus{
		State: a2atype.TaskStateInputRequired,
		Message: AttachHitlExtension(a2atype.NewMessage(a2atype.MessageRoleAgent, a2atype.NewTextPart("Approval required")), &apia2a.ToolApprovalRequest{
			Type:  HITLTypeToolApprovalRequest,
			Tools: []apia2a.HITLTool{{ID: "parent-confirm", CallID: "parent-call", Name: "child", Args: map[string]any{}}},
			Nested: &apia2a.NestedHITLRequest{
				TaskID: "child-task", ContextID: "child-context", SubagentName: "child",
				Tools: []apia2a.HITLTool{
					{ID: "child-confirm-1", CallID: "child-call-1", Name: "delete_pod", Args: map[string]any{}},
					{ID: "child-confirm-2", CallID: "child-call-2", Name: "restart_pod", Args: map[string]any{}},
				},
			},
		}),
	}}
	incoming := hitlDecisionMessage(&apia2a.ToolApprovalResponse{
		Type: HITLTypeToolApprovalResponse,
		Approvals: []apia2a.ToolApproval{
			{ID: "child-confirm-1", Approved: true},
			{ID: "child-confirm-2", Approved: false, RejectionReason: "not now"},
		},
	})
	resume, err := BuildResumeHITLMessage(stored, incoming)
	if err != nil {
		t.Fatalf("BuildResumeHITLMessage() error = %v", err)
	}
	response := asDataPart(resume.Parts[0])[PartKeyResponse].(map[string]any)["response"].(string)
	var confirmation toolconfirmation.ToolConfirmation
	_ = json.Unmarshal([]byte(response), &confirmation)
	state := ParseRemoteHitlState(confirmation.Payload.(map[string]any))
	if confirmation.Confirmed || state == nil || state.ToolApprovalResponse == nil ||
		state.ToolApprovalResponse.Approvals[1].RejectionReason != "not now" {
		t.Fatalf("nested confirmation = %#v", confirmation)
	}
}

func TestBuildRemoteHitlStateAndHint(t *testing.T) {
	task := &a2atype.Task{
		ID: "child-task", ContextID: "child-context",
		Status: a2atype.TaskStatus{
			Message: AttachHitlExtension(a2atype.NewMessage(a2atype.MessageRoleAgent, a2atype.NewTextPart("pause")), &apia2a.ToolApprovalRequest{
				Type: HITLTypeToolApprovalRequest,
				Tools: []apia2a.HITLTool{{
					ID: "child-confirm", CallID: "child-call", Name: "delete_pod", Args: map[string]any{},
				}},
			}),
		},
	}
	state := BuildRemoteHitlState(task, "k8s_agent")
	if state == nil || state.ToolApprovalRequest == nil {
		t.Fatalf("state = %#v", state)
	}
	if got := RemoteHitlHint(state); got != "Remote agent 'k8s_agent' requires approval for tool(s): delete_pod" {
		t.Fatalf("hint = %q", got)
	}
}

// A sub-agent's ask_user pause should surface the question, not just the tool name.
func TestBuildRemoteHitlStateAndHintAskUser(t *testing.T) {
	task := &a2atype.Task{
		ID: "child-task", ContextID: "child-context",
		Status: a2atype.TaskStatus{
			Message: AttachHitlExtension(a2atype.NewMessage(a2atype.MessageRoleAgent, a2atype.NewTextPart("pause")), &apia2a.AskUserRequest{
				Type: HITLTypeAskUserRequest,
				ID:   "confirm-1",
				Questions: []apia2a.HITLQuestion{
					{Question: "What is the GitHub owner/org for the repo?"},
				},
			}),
		},
	}
	state := BuildRemoteHitlState(task, "github_agent")
	if state == nil || state.AskUserRequest == nil {
		t.Fatalf("state = %#v", state)
	}
	want := "Remote agent 'github_agent' asks: What is the GitHub owner/org for the repo?"
	if got := RemoteHitlHint(state); got != want {
		t.Fatalf("hint = %q, want %q", got, want)
	}
}

// A two-level nested ask_user pause should also surface the question, since
// the nested apia2a.HITLTool's Args round-trip through JSON and lose their type.
func TestBuildRemoteHitlStateAndHintAskUserNested(t *testing.T) {
	question := "What is the GitHub owner/org for the repo?"
	task := &a2atype.Task{
		ID: "child-task", ContextID: "child-context",
		Status: a2atype.TaskStatus{
			Message: AttachHitlExtension(a2atype.NewMessage(a2atype.MessageRoleAgent, a2atype.NewTextPart("pause")), &apia2a.AskUserRequest{
				Type:      HITLTypeAskUserRequest,
				ID:        "confirm-1",
				Questions: []apia2a.HITLQuestion{{Question: question}},
				Nested: &apia2a.NestedHITLRequest{
					TaskID: "grandchild-task", ContextID: "grandchild-context", SubagentName: "grandchild_agent",
					Tools: []apia2a.HITLTool{{
						ID: "confirm-2", CallID: "confirm-2", Name: "ask_user",
						Args: map[string]any{"questions": []map[string]any{{"question": question}}},
					}},
				},
			}),
		},
	}
	state := BuildRemoteHitlState(task, "github_agent")
	if state == nil || state.AskUserRequest == nil || state.AskUserRequest.Nested == nil {
		t.Fatalf("state = %#v", state)
	}
	if _, ok := state.AskUserRequest.Nested.Tools[0].Args["questions"].([]map[string]any); ok {
		t.Fatalf("nested tool args decoded as []map[string]any; test no longer exercises the []any round-trip shape")
	}
	want := "Remote agent 'github_agent' asks: " + question
	if got := RemoteHitlHint(state); got != want {
		t.Fatalf("hint = %q, want %q", got, want)
	}
}

func urlElicitationPart(id, toolID string) *a2atype.Part {
	return confirmationPart(id, "whoami", toolID, nil, map[string]any{
		"type": apia2a.HITLTypeURLElicitationRequest, "server": "gateway", "message": "Sign in to github",
		"url": "https://gateway.example/oauth/proxy/start?s=1", "elicitation_id": "e1",
	})
}

func urlElicitationConfirmationMessage() *a2atype.Message {
	return a2atype.NewMessage(a2atype.MessageRoleAgent, urlElicitationPart("confirm-1", "call-1"))
}

func TestBuildHITLStatusMessageURLElicitation(t *testing.T) {
	message := BuildHITLStatusMessage(urlElicitationConfirmationMessage(), true)
	request := GetURLElicitationRequest(message)
	if request == nil {
		t.Fatalf("status message carries no URL elicitation request: %#v", message.Metadata)
	}
	want := apia2a.URLElicitationRequest{
		Type: apia2a.HITLTypeURLElicitationRequest, ID: "confirm-1", Server: "gateway",
		Message: "Sign in to github", URL: "https://gateway.example/oauth/proxy/start?s=1", ElicitationID: "e1",
	}
	if *request != want {
		t.Fatalf("request = %#v, want %#v", *request, want)
	}
	if GetToolApprovalRequest(message) != nil {
		t.Fatal("a URL elicitation is presented as a tool approval")
	}
	if text := messageText(message); text != "gateway asks you to open a link to continue. https://gateway.example/oauth/proxy/start?s=1" {
		t.Fatalf("URL elicitation status text = %q", text)
	}

	plain := BuildHITLStatusMessage(urlElicitationConfirmationMessage(), false)
	if text := messageText(plain); text != "gateway asks you to open a link to continue." {
		t.Fatalf("a client without the extension may hand the text to a model, so it names the server alone: %q", text)
	}
	if GetURLElicitationRequest(plain) != nil {
		t.Fatal("a client without the extension receives the typed request")
	}
}

func TestBuildHITLStatusMessageURLElicitationText(t *testing.T) {
	t.Run("Given two calls paused on URL elicitations, when the pause is built for a client without the HITL extension, assert that its text carries neither the URL nor the server's message", func(t *testing.T) {
		message := BuildHITLStatusMessage(a2atype.NewMessage(a2atype.MessageRoleAgent,
			urlElicitationPart("confirm-1", "call-1"),
			urlElicitationPart("confirm-2", "call-2"),
		), false)
		text := messageText(message)
		if !strings.Contains(text, "gateway asks you to open a link to continue.") || strings.Contains(text, "https://") || strings.Contains(text, "Sign in to github") {
			t.Fatalf("status text = %q", text)
		}
	})
}

// A URL elicitation that shares its pause with another call is presented as
// an approval, so the approval text carries the URL.
func TestBuildHITLStatusMessageURLElicitationWithAnotherCall(t *testing.T) {
	message := BuildHITLStatusMessage(a2atype.NewMessage(a2atype.MessageRoleAgent,
		urlElicitationPart("confirm-1", "call-1"),
		urlElicitationPart("confirm-2", "call-2"),
	), true)
	if GetURLElicitationRequest(message) != nil {
		t.Fatal("two pending calls are presented as one URL elicitation")
	}
	request := GetToolApprovalRequest(message)
	if request == nil || len(request.Tools) != 2 {
		t.Fatalf("approval request = %#v", request)
	}
	if !strings.Contains(request.Hint, "https://gateway.example/oauth/proxy/start?s=1") {
		t.Fatalf("approval hint carries no link: %q", request.Hint)
	}
	for _, tool := range request.Tools {
		elicitation := tool.URLElicitation
		if elicitation == nil || elicitation.URL != "https://gateway.example/oauth/proxy/start?s=1" || elicitation.ID != tool.ID || elicitation.Server == "" {
			t.Fatalf("tool %s carries URL elicitation %#v", tool.ID, elicitation)
		}
	}
}

// A call that waits on a URL elicitation carries it typed in an approval it
// shares with a plain approval, which carries none.
func TestBuildHITLStatusMessageURLElicitationWithAnApproval(t *testing.T) {
	message := BuildHITLStatusMessage(a2atype.NewMessage(a2atype.MessageRoleAgent,
		urlElicitationPart("confirm-1", "call-1"),
		confirmationPart("confirm-2", "delete_file", "call-2", map[string]any{"path": "a"}, nil),
	), true)
	request := GetToolApprovalRequest(message)
	if request == nil || len(request.Tools) != 2 {
		t.Fatalf("approval request = %#v", request)
	}
	if request.Tools[0].URLElicitation == nil || request.Tools[1].URLElicitation != nil {
		t.Fatalf("tools = %#v", request.Tools)
	}
}

func TestBuildHITLStatusMessageIgnoresAnUnsafeURL(t *testing.T) {
	message := BuildHITLStatusMessage(a2atype.NewMessage(a2atype.MessageRoleAgent, confirmationPart("confirm-1", "whoami", "call-1", nil, map[string]any{
		"type": apia2a.HITLTypeURLElicitationRequest, "server": "gateway", "url": "javascript:alert(1)",
	})), false)
	if strings.Contains(messageText(message), "javascript:") {
		t.Fatalf("an unsafe URL reaches the person: %q", messageText(message))
	}
}

func TestBuildResumeHITLMessageURLElicitation(t *testing.T) {
	stored := &a2atype.Task{Status: a2atype.TaskStatus{
		State:   a2atype.TaskStateInputRequired,
		Message: BuildHITLStatusMessage(urlElicitationConfirmationMessage(), true),
	}}
	authRequired := &a2atype.Task{Status: a2atype.TaskStatus{State: a2atype.TaskStateAuthRequired, Message: stored.Status.Message}}
	for _, test := range []struct {
		action    string
		confirmed bool
	}{
		{apia2a.URLElicitationAccept, true},
		{apia2a.URLElicitationDecline, false},
		{apia2a.URLElicitationCancel, false},
	} {
		if _, err := BuildResumeHITLMessage(authRequired, hitlDecisionMessage(&apia2a.URLElicitationResponse{Type: apia2a.HITLTypeURLElicitationResponse, ID: "confirm-1", Action: test.action})); err != nil {
			t.Fatalf("%s: an auth-required pause cannot be answered: %v", test.action, err)
		}
		incoming := hitlDecisionMessage(&apia2a.URLElicitationResponse{Type: apia2a.HITLTypeURLElicitationResponse, ID: "confirm-1", Action: test.action})
		if !IsHITLResponse(incoming) {
			t.Fatalf("%s: a URL elicitation response is not a HITL response", test.action)
		}
		resume, err := BuildResumeHITLMessage(stored, incoming)
		if err != nil || len(resume.Parts) != 1 {
			t.Fatalf("%s: resume = %#v, err = %v", test.action, resume, err)
		}
		data, _ := resume.Parts[0].Data().(map[string]any)
		response, _ := data["response"].(map[string]any)
		var confirmation toolconfirmation.ToolConfirmation
		if err := json.Unmarshal([]byte(stringValue(response["response"])), &confirmation); err != nil {
			t.Fatalf("%s: decode confirmation from %#v: %v", test.action, data, err)
		}
		if confirmation.Confirmed != test.confirmed {
			t.Fatalf("%s: confirmed = %v, want %v", test.action, confirmation.Confirmed, test.confirmed)
		}
	}

	other := hitlDecisionMessage(&apia2a.URLElicitationResponse{Type: apia2a.HITLTypeURLElicitationResponse, ID: "confirm-2", Action: apia2a.URLElicitationAccept})
	if _, err := BuildResumeHITLMessage(stored, other); err == nil {
		t.Fatal("BuildResumeHITLMessage() accepted a response to another URL elicitation")
	}
}

type storedTasks map[a2atype.TaskID]*a2atype.Task

func (s storedTasks) Get(_ context.Context, id a2atype.TaskID) (*sdktaskstore.StoredTask, error) {
	task, ok := s[id]
	if !ok {
		return nil, a2atype.ErrTaskNotFound
	}
	return &sdktaskstore.StoredTask{Task: task}, nil
}

// hitlCall is the context and call of an A2A send whose client activated the
// HITL extension, or did not.
func hitlCall(t *testing.T, activated bool) (context.Context, *a2asrv.CallContext) {
	t.Helper()
	params := map[string][]string{}
	if activated {
		params[a2atype.SvcParamExtensions] = []string{HITLExtensionURI}
	}
	ctx, callCtx := a2asrv.NewCallContext(t.Context(), a2asrv.NewServiceParams(params))
	_, _, err := HITLActivationInterceptor().Before(ctx, callCtx, &a2asrv.Request{})
	require.NoError(t, err)
	return ctx, callCtx
}

func TestHITLResponseInterceptor(t *testing.T) {
	tasks := storedTasks{"task-1": {
		ID: "task-1", ContextID: "ctx-1",
		Status: a2atype.TaskStatus{
			State:   a2atype.TaskStateInputRequired,
			Message: BuildHITLStatusMessage(urlElicitationConfirmationMessage(), true),
		},
	}}
	decision := func(payload map[string]any) *a2atype.Message {
		message := hitlDecisionMessage(payload)
		message.TaskID = "task-1"
		return message
	}
	for name, scenario := range map[string]struct {
		activated bool
		message   *a2atype.Message
		rejected  bool
	}{
		"a URL elicitation response without an action": {
			activated: true,
			message:   decision(map[string]any{"type": apia2a.HITLTypeURLElicitationResponse, "id": "confirm-1"}),
			rejected:  true,
		},
		"a URL elicitation response with an unknown action": {
			activated: true,
			message:   decision(map[string]any{"type": apia2a.HITLTypeURLElicitationResponse, "id": "confirm-1", "action": "approve"}),
			rejected:  true,
		},
		"a URL elicitation response to another pause": {
			activated: true,
			message:   decision(map[string]any{"type": apia2a.HITLTypeURLElicitationResponse, "id": "confirm-2", "action": "accept"}),
			rejected:  true,
		},
		"a tool approval response to a URL elicitation": {
			activated: true,
			message: decision(map[string]any{"type": HITLTypeToolApprovalResponse, "approvals": []any{
				map[string]any{"id": "confirm-1", "approved": true},
			}}),
			rejected: true,
		},
		"a HITL decision without a task": {
			activated: true,
			message:   hitlDecisionMessage(map[string]any{"type": apia2a.HITLTypeURLElicitationResponse, "id": "confirm-1", "action": "accept"}),
			rejected:  true,
		},
		"a valid URL elicitation response": {
			activated: true,
			message:   decision(map[string]any{"type": apia2a.HITLTypeURLElicitationResponse, "id": "confirm-1", "action": "accept"}),
		},
		"an invalid decision from a client without the HITL extension": {
			message: decision(map[string]any{"type": apia2a.HITLTypeURLElicitationResponse, "id": "confirm-1"}),
		},
		"ordinary input": {
			activated: true,
			message:   a2atype.NewMessageForTask(a2atype.MessageRoleUser, a2atype.TaskInfo{TaskID: "task-1"}, a2atype.NewTextPart("hello")),
		},
	} {
		t.Run("Given "+name+", when it is sent, assert that it is rejected before the task changes only when it cannot answer the pause", func(t *testing.T) {
			ctx, callCtx := hitlCall(t, scenario.activated)

			_, result, err := HITLResponseInterceptor(tasks).Before(ctx, callCtx, &a2asrv.Request{Payload: &a2atype.SendMessageRequest{Message: scenario.message}})

			require.Nil(t, result)
			if !scenario.rejected {
				require.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, a2atype.ErrInvalidParams)
			require.Equal(t, a2atype.TaskStateInputRequired, tasks["task-1"].Status.State)
		})
	}
}
