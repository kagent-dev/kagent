package a2a

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"slices"

	a2atype "github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2asrv"
)

const (
	// HITLExtensionURI identifies the versioned kagent HITL A2A extension.
	HITLExtensionURI             = "https://kagent.dev/extensions/hitl/v1"
	HITLTypeToolApprovalRequest  = "tool_approval_request"
	HITLTypeAskUserRequest       = "ask_user_request"
	HITLTypeToolApprovalResponse = "tool_approval_response"
	HITLTypeAskUserResponse      = "ask_user_response"
	// HITLTypeURLElicitationRequest asks the person to open a URL out of band,
	// such as an MCP server's sign-in link (MCP URL mode elicitation). It is
	// carried by the input-required task state, like the other requests.
	HITLTypeURLElicitationRequest  = "url_elicitation_request"
	HITLTypeURLElicitationResponse = "url_elicitation_response"
)

// URL elicitation actions, as defined by MCP elicitation.
const (
	URLElicitationAccept  = "accept"
	URLElicitationDecline = "decline"
	URLElicitationCancel  = "cancel"
)

// HITLExtension returns the optional Agent Card capability implemented by
// managed kagent harnesses.
func HITLExtension() a2atype.AgentExtension {
	return a2atype.AgentExtension{
		URI: HITLExtensionURI, Description: "Human approval and user input", Required: false,
	}
}

// HITLActive reports whether the client of the A2A server call that ctx
// serves activated the HITL extension. Only such a client receives a typed
// request; any other reads a pause as its text alone.
func HITLActive(ctx context.Context) bool {
	extensions, ok := a2asrv.ExtensionsFrom(ctx)
	extension := HITLExtension()
	return ok && extensions.Active(&extension)
}

// HITLTool describes one tool invocation awaiting a human decision.
type HITLTool struct {
	ID     string         `json:"id"`
	CallID string         `json:"call_id"`
	Name   string         `json:"name"`
	Args   map[string]any `json:"args"`
	// URLElicitation is set when the call waits on an MCP server's URL
	// elicitation: the person opens its URL, and approving the call means they
	// completed the interaction there, as a URL elicitation response's accept.
	URLElicitation *URLElicitationRequest `json:"url_elicitation,omitempty"`
}

// NestedHITLRequest identifies tool approvals propagated from a child agent.
type NestedHITLRequest struct {
	SubagentName string     `json:"subagent_name,omitempty"`
	TaskID       string     `json:"task_id,omitempty"`
	ContextID    string     `json:"context_id,omitempty"`
	Tools        []HITLTool `json:"tools"`
}

// ToolApprovalRequest is the public request payload carried by input-required.
type ToolApprovalRequest struct {
	Type   string             `json:"type"`
	Hint   string             `json:"hint,omitempty"`
	Tools  []HITLTool         `json:"tools"`
	Nested *NestedHITLRequest `json:"nested,omitempty"`
}

// ToolApproval is one human decision for a requested tool invocation.
type ToolApproval struct {
	ID              string `json:"id"`
	Approved        bool   `json:"approved"`
	RejectionReason string `json:"rejection_reason,omitempty"`
}

// ToolConfirmationRejectionReasonKey is the key a harness adapter carries a
// rejected decision's reason under in the native confirmation payload, so that
// the runtime resuming the turn can tell the model why the person said no.
const ToolConfirmationRejectionReasonKey = "rejection_reason"

// ToolApprovalResponse is the public response payload for tool approvals.
type ToolApprovalResponse struct {
	Type      string         `json:"type"`
	Approvals []ToolApproval `json:"approvals"`
}

// HITLQuestion is one question supported by the public HITL extension.
type HITLQuestion struct {
	Question string   `json:"question"`
	Choices  []string `json:"choices"`
	Multiple bool     `json:"multiple"`
}

// AskUserRequest is the public request payload for one or more questions.
type AskUserRequest struct {
	Type      string             `json:"type"`
	ID        string             `json:"id"`
	Questions []HITLQuestion     `json:"questions"`
	Nested    *NestedHITLRequest `json:"nested,omitempty"`
}

// AskUserAnswer contains the selections for one question, in request order.
type AskUserAnswer struct {
	Answer []string `json:"answer"`
}

// AskUserResponse answers the questions from one correlated request.
type AskUserResponse struct {
	Type    string          `json:"type"`
	ID      string          `json:"id"`
	Answers []AskUserAnswer `json:"answers,omitempty"`
}

// URLElicitationRequest asks the person to open URL outside the conversation.
// Server names the MCP server that asked. ElicitationID is the server's own
// correlation, when it sent one.
type URLElicitationRequest struct {
	Type          string `json:"type"`
	ID            string `json:"id"`
	Server        string `json:"server"`
	Message       string `json:"message,omitempty"`
	URL           string `json:"url"`
	ElicitationID string `json:"elicitation_id,omitempty"`
}

// URLElicitationResponse answers one URL elicitation. Accept means the person
// completed the interaction at the URL, so the call that needed it can run
// again. This differs from MCP, where accept means only that the person agreed
// to open the URL and the server reports completion separately.
type URLElicitationResponse struct {
	Type   string `json:"type"`
	ID     string `json:"id"`
	Action string `json:"action"`
}

// AttachHITL adds a typed HITL payload and extension declaration to a message.
func AttachHITL(message *a2atype.Message, payload any) error {
	encoded, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	var raw map[string]any
	if err := json.Unmarshal(encoded, &raw); err != nil {
		return err
	}
	if message.Metadata == nil {
		message.Metadata = map[string]any{}
	}
	message.Metadata[HITLExtensionURI] = raw
	if !slices.Contains(message.Extensions, HITLExtensionURI) {
		message.Extensions = append(message.Extensions, HITLExtensionURI)
	}
	return nil
}

// ParseToolApprovalResponse decodes a non-empty set of tool decisions. The
// caller validates that it decides the pending request exactly once per tool.
func ParseToolApprovalResponse(message *a2atype.Message) (*ToolApprovalResponse, error) {
	if message == nil || !slices.Contains(message.Extensions, HITLExtensionURI) {
		return nil, fmt.Errorf("tool approval response must declare %s", HITLExtensionURI)
	}
	raw, ok := message.Metadata[HITLExtensionURI].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("tool approval response payload is required")
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		return nil, err
	}
	var response ToolApprovalResponse
	if err := json.Unmarshal(encoded, &response); err != nil {
		return nil, fmt.Errorf("decode tool approval response: %w", err)
	}
	if response.Type != HITLTypeToolApprovalResponse || len(response.Approvals) == 0 {
		return nil, fmt.Errorf("at least one tool approval decision is required")
	}
	for _, approval := range response.Approvals {
		if approval.ID == "" {
			return nil, fmt.Errorf("tool approval decision ID is required")
		}
	}
	return &response, nil
}

// ParseAskUserResponse decodes an ask-user response. Cross-message correlation
// and answer completeness are checked by ValidateAskUserResponse.
func ParseAskUserResponse(message *a2atype.Message) (*AskUserResponse, error) {
	raw, ok := hitlPayload(message)
	if !ok {
		return nil, fmt.Errorf("ask-user response must declare %s", HITLExtensionURI)
	}
	if raw["type"] != HITLTypeAskUserResponse {
		return nil, fmt.Errorf("ask-user response payload is required")
	}
	var response AskUserResponse
	if err := decodeHITLPayload(raw, &response); err != nil {
		return nil, fmt.Errorf("decode ask-user response: %w", err)
	}
	if response.ID == "" {
		return nil, fmt.Errorf("ask-user response ID is required")
	}
	return &response, nil
}

// ParseToolApprovalRequest decodes a tool approval request when one is present.
func ParseToolApprovalRequest(message *a2atype.Message) (*ToolApprovalRequest, error) {
	raw, ok := hitlPayload(message)
	if !ok || raw["type"] != HITLTypeToolApprovalRequest {
		return nil, nil
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		return nil, err
	}
	var request ToolApprovalRequest
	if err := json.Unmarshal(encoded, &request); err != nil {
		return nil, fmt.Errorf("decode tool approval request: %w", err)
	}
	if len(request.Tools) == 0 {
		return nil, fmt.Errorf("tool approval request has no tools")
	}
	if err := validateToolURLElicitations(request.Tools); err != nil {
		return nil, err
	}
	if request.Nested != nil {
		if err := validateToolURLElicitations(request.Nested.Tools); err != nil {
			return nil, err
		}
	}
	return &request, nil
}

func validateToolURLElicitations(tools []HITLTool) error {
	for _, tool := range tools {
		if tool.URLElicitation == nil {
			continue
		}
		if err := ValidateElicitationURL(tool.URLElicitation.URL); err != nil {
			return fmt.Errorf("tool %q: %w", tool.ID, err)
		}
	}
	return nil
}

// ParseAskUserRequest decodes an ask-user request when one is present.
func ParseAskUserRequest(message *a2atype.Message) (*AskUserRequest, error) {
	raw, ok := hitlPayload(message)
	if !ok || raw["type"] != HITLTypeAskUserRequest {
		return nil, nil
	}
	var request AskUserRequest
	if err := decodeHITLPayload(raw, &request); err != nil {
		return nil, fmt.Errorf("decode ask-user request: %w", err)
	}
	if request.ID == "" {
		return nil, fmt.Errorf("ask-user request ID is required")
	}
	return &request, nil
}

// ParseURLElicitationRequest decodes a URL elicitation request when one is present.
func ParseURLElicitationRequest(message *a2atype.Message) (*URLElicitationRequest, error) {
	raw, ok := hitlPayload(message)
	if !ok || raw["type"] != HITLTypeURLElicitationRequest {
		return nil, nil
	}
	var request URLElicitationRequest
	if err := decodeHITLPayload(raw, &request); err != nil {
		return nil, fmt.Errorf("decode URL elicitation request: %w", err)
	}
	if request.ID == "" {
		return nil, fmt.Errorf("URL elicitation request needs an ID")
	}
	if err := ValidateElicitationURL(request.URL); err != nil {
		return nil, err
	}
	return &request, nil
}

// ValidateElicitationURL accepts a URL that is safe to show the person as a
// link: https, or http on a loopback host, with no user info, which would let
// the link read as another host.
func ValidateElicitationURL(raw string) error {
	parsed, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("URL elicitation URL is invalid: %w", err)
	}
	if parsed.Hostname() == "" || parsed.User != nil {
		return fmt.Errorf("URL elicitation URL needs a host and no user info")
	}
	switch parsed.Scheme {
	case "https":
		return nil
	case "http":
		if host := parsed.Hostname(); host == "localhost" || net.ParseIP(host).IsLoopback() {
			return nil
		}
	}
	return fmt.Errorf("URL elicitation URL must use https, or http on a loopback host")
}

// ParseURLElicitationResponse decodes a URL elicitation response.
// ValidateURLElicitationResponse checks its correlation.
func ParseURLElicitationResponse(message *a2atype.Message) (*URLElicitationResponse, error) {
	raw, ok := hitlPayload(message)
	if !ok || raw["type"] != HITLTypeURLElicitationResponse {
		return nil, fmt.Errorf("URL elicitation response payload is required")
	}
	var response URLElicitationResponse
	if err := decodeHITLPayload(raw, &response); err != nil {
		return nil, fmt.Errorf("decode URL elicitation response: %w", err)
	}
	switch response.Action {
	case URLElicitationAccept, URLElicitationDecline, URLElicitationCancel:
	default:
		return nil, fmt.Errorf("URL elicitation action %q is not accept, decline or cancel", response.Action)
	}
	return &response, nil
}

// ValidateURLElicitationResponse verifies that response answers request.
func ValidateURLElicitationResponse(request *URLElicitationRequest, response *URLElicitationResponse) error {
	if request == nil || response == nil || request.ID != response.ID {
		return fmt.Errorf("URL elicitation response has invalid correlation")
	}
	return nil
}

// DeclaresHITLResponse reports whether a Message declares a HITL response
// type, valid or not. Such a message is a decision, never ordinary input.
func DeclaresHITLResponse(message *a2atype.Message) bool {
	raw, ok := hitlPayload(message)
	if !ok {
		return false
	}
	switch raw["type"] {
	case HITLTypeToolApprovalResponse, HITLTypeAskUserResponse, HITLTypeURLElicitationResponse:
		return true
	}
	return false
}

// ValidateHITLDecision verifies that decision answers the pause of task: the
// task waits for input, and decision parses as the response to the request
// its status carries and correlates with it.
func ValidateHITLDecision(task *a2atype.Task, decision *a2atype.Message) error {
	if task == nil || (task.Status.State != a2atype.TaskStateInputRequired && task.Status.State != a2atype.TaskStateAuthRequired) {
		return fmt.Errorf("HITL decision requires a task that waits for input")
	}
	pause := task.Status.Message
	if request, err := ParseURLElicitationRequest(pause); err != nil || request != nil {
		if err != nil {
			return err
		}
		response, err := ParseURLElicitationResponse(decision)
		if err != nil {
			return err
		}
		return ValidateURLElicitationResponse(request, response)
	}
	if request, err := ParseToolApprovalRequest(pause); err != nil || request != nil {
		if err != nil {
			return err
		}
		response, err := ParseToolApprovalResponse(decision)
		if err != nil {
			return err
		}
		return ValidateToolApprovalResponse(request, response)
	}
	if request, err := ParseAskUserRequest(pause); err != nil || request != nil {
		if err != nil {
			return err
		}
		response, err := ParseAskUserResponse(decision)
		if err != nil {
			return err
		}
		return ValidateAskUserResponse(request, response)
	}
	return fmt.Errorf("task waits for input without a HITL request")
}

// ValidateToolApprovalResponse verifies that every request ID is decided exactly once.
func ValidateToolApprovalResponse(request *ToolApprovalRequest, response *ToolApprovalResponse) error {
	if request == nil || response == nil {
		return fmt.Errorf("tool approval response must decide every requested tool")
	}
	tools := request.Tools
	if request.Nested != nil {
		tools = request.Nested.Tools
	}
	if len(tools) != len(response.Approvals) {
		return fmt.Errorf("tool approval response must decide every requested tool")
	}
	want := make(map[string]struct{}, len(tools))
	for _, tool := range tools {
		if tool.ID == "" {
			return fmt.Errorf("tool approval request contains an empty ID")
		}
		want[tool.ID] = struct{}{}
	}
	for _, approval := range response.Approvals {
		if _, ok := want[approval.ID]; !ok {
			return fmt.Errorf("tool approval response contains unknown or duplicate ID %q", approval.ID)
		}
		if approval.Approved && approval.RejectionReason != "" {
			return fmt.Errorf("approved tool %q cannot have a rejection reason", approval.ID)
		}
		delete(want, approval.ID)
	}
	if len(want) != 0 {
		return fmt.Errorf("tool approval response omits a requested tool")
	}
	return nil
}

// ValidateAskUserResponse verifies correlation and positional completeness.
func ValidateAskUserResponse(request *AskUserRequest, response *AskUserResponse) error {
	if request == nil || response == nil || request.ID != response.ID {
		return fmt.Errorf("ask-user response has invalid correlation")
	}
	if len(response.Answers) == 0 {
		return fmt.Errorf("ask-user response contains no answers")
	}
	if len(response.Answers) != len(request.Questions) {
		return fmt.Errorf("ask-user response must answer every question")
	}
	for i, answer := range response.Answers {
		if len(answer.Answer) == 0 || !request.Questions[i].Multiple && len(answer.Answer) != 1 {
			return fmt.Errorf("ask-user response has invalid selection for question %d", i)
		}
	}
	return nil
}

func decodeHITLPayload(raw map[string]any, target any) error {
	encoded, err := json.Marshal(raw)
	if err != nil {
		return err
	}
	return json.Unmarshal(encoded, target)
}

func hitlPayload(message *a2atype.Message) (map[string]any, bool) {
	if message == nil || !slices.Contains(message.Extensions, HITLExtensionURI) || message.Metadata == nil {
		return nil, false
	}
	raw, ok := message.Metadata[HITLExtensionURI].(map[string]any)
	return raw, ok
}
