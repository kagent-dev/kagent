package a2a

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	a2atype "github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2asrv"
	sdktaskstore "github.com/a2aproject/a2a-go/v2/a2asrv/taskstore"
	"google.golang.org/adk/v2/server/adka2a/v2"
	"google.golang.org/adk/v2/tool/toolconfirmation"

	apia2a "github.com/kagent-dev/kagent/go/api/a2a"
)

const (
	// HITLExtensionURI is the versioned A2A Message extension used at the HITL edge.
	HITLExtensionURI             = apia2a.HITLExtensionURI
	HITLTypeToolApprovalRequest  = apia2a.HITLTypeToolApprovalRequest
	HITLTypeAskUserRequest       = apia2a.HITLTypeAskUserRequest
	HITLTypeToolApprovalResponse = apia2a.HITLTypeToolApprovalResponse
	HITLTypeAskUserResponse      = apia2a.HITLTypeAskUserResponse

	// genericHITLText is the status text for a pause that names no tool.
	genericHITLText = "Human input is required before the agent can continue."
)

var hitlAgentExtension = apia2a.HITLExtension()

// HITLActivationInterceptor activates HITL when the client requested the exact
// versioned extension URI. The A2A transports then echo activated URIs.
func HITLActivationInterceptor() a2asrv.CallInterceptor {
	return &hitlActivationInterceptor{}
}

type hitlActivationInterceptor struct {
	a2asrv.PassthroughCallInterceptor
}

func (*hitlActivationInterceptor) Before(ctx context.Context, callCtx *a2asrv.CallContext, _ *a2asrv.Request) (context.Context, any, error) {
	if extensionRequested(callCtx, HITLExtensionURI) {
		callCtx.Extensions().Activate(&hitlAgentExtension)
	}
	return ctx, nil, nil
}

// extensionRequested reports whether the client listed uri in A2A-Extensions.
// The header is a comma-separated list and the transports keep a joined value
// as one entry, which a2asrv's exact match would miss.
func extensionRequested(callCtx *a2asrv.CallContext, uri string) bool {
	if callCtx == nil {
		return false
	}
	for _, value := range callCtx.Extensions().RequestedURIs() {
		for requested := range strings.SplitSeq(value, ",") {
			if strings.TrimSpace(requested) == uri {
				return true
			}
		}
	}
	return false
}

// rawHitlMap reads the HITL extension metadata as a map[string]any.
func rawHitlMap(message *a2atype.Message) map[string]any {
	if message == nil || !slices.Contains(message.Extensions, HITLExtensionURI) || message.Metadata == nil {
		return nil
	}
	payload, _ := message.Metadata[HITLExtensionURI].(map[string]any)
	return payload
}

// decodeJSON maps a wire object into T. Returns nil if type mismatches or decode fails.
func decodeJSON[T any](raw map[string]any, wantType string) *T {
	if raw == nil || raw["type"] != wantType {
		return nil
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return nil
	}
	var v T
	if err := json.Unmarshal(b, &v); err != nil {
		return nil
	}
	return &v
}

func GetToolApprovalRequest(message *a2atype.Message) *apia2a.ToolApprovalRequest {
	v, _ := apia2a.ParseToolApprovalRequest(message)
	if v == nil {
		return nil
	}
	normalizeTools(v.Tools)
	return v
}

func GetAskUserRequest(message *a2atype.Message) *apia2a.AskUserRequest {
	v, _ := apia2a.ParseAskUserRequest(message)
	return v
}

func GetToolApprovalResponse(message *a2atype.Message) *apia2a.ToolApprovalResponse {
	v := decodeJSON[apia2a.ToolApprovalResponse](rawHitlMap(message), HITLTypeToolApprovalResponse)
	if v == nil || len(v.Approvals) == 0 {
		return nil
	}
	return v
}

func GetAskUserResponse(message *a2atype.Message) *apia2a.AskUserResponse {
	v, _ := apia2a.ParseAskUserResponse(message)
	return v
}

// GetURLElicitationRequest returns the URL elicitation request a Message carries, or nil.
func GetURLElicitationRequest(message *a2atype.Message) *apia2a.URLElicitationRequest {
	v, _ := apia2a.ParseURLElicitationRequest(message)
	return v
}

// GetURLElicitationResponse returns the URL elicitation response a Message carries, or nil.
func GetURLElicitationResponse(message *a2atype.Message) *apia2a.URLElicitationResponse {
	v, _ := apia2a.ParseURLElicitationResponse(message)
	return v
}

// IsHITLResponse reports whether a Message carries a valid HITL response.
func IsHITLResponse(message *a2atype.Message) bool {
	return GetToolApprovalResponse(message) != nil || GetAskUserResponse(message) != nil || GetURLElicitationResponse(message) != nil
}

// TaskGetter reads a stored task.
type TaskGetter interface {
	Get(ctx context.Context, taskID a2atype.TaskID) (*sdktaskstore.StoredTask, error)
}

// HITLResponseInterceptor rejects a HITL decision that does not answer the
// pause of its task, by apia2a.ValidateHITLDecision, before the task changes,
// so the pause stays answerable. It applies to a client that activated the
// HITL extension, and so runs after HITLActivationInterceptor.
func HITLResponseInterceptor(tasks TaskGetter) a2asrv.CallInterceptor {
	return &hitlResponseInterceptor{tasks: tasks}
}

type hitlResponseInterceptor struct {
	a2asrv.PassthroughCallInterceptor
	tasks TaskGetter
}

func (i *hitlResponseInterceptor) Before(ctx context.Context, callCtx *a2asrv.CallContext, request *a2asrv.Request) (context.Context, any, error) {
	send, ok := request.Payload.(*a2atype.SendMessageRequest)
	if !ok || send.Message == nil || !apia2a.DeclaresHITLResponse(send.Message) || !callCtx.Extensions().Active(&hitlAgentExtension) {
		return ctx, nil, nil
	}
	if send.Message.TaskID == "" {
		return ctx, nil, a2atype.NewError(a2atype.ErrInvalidParams, "a HITL decision must name the task it answers")
	}
	stored, err := i.tasks.Get(ctx, send.Message.TaskID)
	if err != nil {
		return ctx, nil, err
	}
	if err := apia2a.ValidateHITLDecision(stored.Task, send.Message); err != nil {
		return ctx, nil, a2atype.NewError(a2atype.ErrInvalidParams, err.Error())
	}
	return ctx, nil, nil
}

// AttachHitlExtension writes a typed payload (or map) into Message metadata + extensions.
func AttachHitlExtension(message *a2atype.Message, payload any) *a2atype.Message {
	if message == nil || payload == nil {
		return message
	}
	raw, err := toJSONMap(payload)
	if err != nil || raw == nil {
		return message
	}
	if message.Metadata == nil {
		message.Metadata = make(map[string]any)
	}
	message.Metadata[HITLExtensionURI] = raw
	if !slices.Contains(message.Extensions, HITLExtensionURI) {
		message.Extensions = append(message.Extensions, HITLExtensionURI)
	}
	return message
}

// toJSONMap converts a payload to a map[string]any.
func toJSONMap(payload any) (map[string]any, error) {
	if m, ok := payload.(map[string]any); ok {
		return m, nil
	}
	b, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	var out map[string]any
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// normalizeTools ensures that tools have non-nil Args.
func normalizeTools(tools []apia2a.HITLTool) {
	for i := range tools {
		if tools[i].Args == nil {
			tools[i].Args = map[string]any{}
		}
	}
}

// RemoteHitlState is stored in ToolConfirmation while a child A2A task is paused.
// Request/response are typed public payloads; JSON round-trips via standard encoding/json.
type RemoteHitlState struct {
	TaskID       string `json:"task_id"`
	ContextID    string `json:"context_id,omitempty"`
	SubagentName string `json:"subagent_name"`
	// Exactly one request / at most one response is set.
	ToolApprovalRequest  *apia2a.ToolApprovalRequest  `json:"tool_approval_request,omitempty"`
	AskUserRequest       *apia2a.AskUserRequest       `json:"ask_user_request,omitempty"`
	ToolApprovalResponse *apia2a.ToolApprovalResponse `json:"tool_approval_response,omitempty"`
	AskUserResponse      *apia2a.AskUserResponse      `json:"ask_user_response,omitempty"`
	// The child's URL elicitation, relayed to the person; the URL never
	// reaches this agent's model.
	URLElicitationRequest  *apia2a.URLElicitationRequest  `json:"url_elicitation_request,omitempty"`
	URLElicitationResponse *apia2a.URLElicitationResponse `json:"url_elicitation_response,omitempty"`
}

// ToMap serializes for ToolConfirmation.Payload. Also emits hitl_request/hitl_response
// so the wire shape matches Python RemoteHitlState.
func (s RemoteHitlState) ToMap() map[string]any {
	out := map[string]any{
		"task_id":       s.TaskID,
		"subagent_name": s.SubagentName,
	}
	if s.ContextID != "" {
		out["context_id"] = s.ContextID
	}
	if req := s.requestMap(); req != nil {
		out["hitl_request"] = req
	}
	if resp := s.responseMap(); resp != nil {
		out["hitl_response"] = resp
	}
	return out
}

func (s RemoteHitlState) requestMap() map[string]any {
	switch {
	case s.ToolApprovalRequest != nil:
		m, _ := toJSONMap(s.ToolApprovalRequest)
		return m
	case s.AskUserRequest != nil:
		m, _ := toJSONMap(s.AskUserRequest)
		return m
	case s.URLElicitationRequest != nil:
		m, _ := toJSONMap(s.URLElicitationRequest)
		return m
	default:
		return nil
	}
}

func (s RemoteHitlState) responseMap() map[string]any {
	switch {
	case s.ToolApprovalResponse != nil:
		m, _ := toJSONMap(s.ToolApprovalResponse)
		return m
	case s.AskUserResponse != nil:
		m, _ := toJSONMap(s.AskUserResponse)
		return m
	case s.URLElicitationResponse != nil:
		m, _ := toJSONMap(s.URLElicitationResponse)
		return m
	default:
		return nil
	}
}

// ParseRemoteHitlState decodes confirmation payload state (Python-compatible wire keys).
func ParseRemoteHitlState(raw map[string]any) *RemoteHitlState {
	if raw == nil {
		return nil
	}
	req, _ := raw["hitl_request"].(map[string]any)
	if req == nil {
		return nil
	}
	state := &RemoteHitlState{
		TaskID:       stringValue(raw["task_id"]),
		ContextID:    stringValue(raw["context_id"]),
		SubagentName: stringValue(raw["subagent_name"]),
	}
	switch req["type"] {
	case HITLTypeToolApprovalRequest:
		state.ToolApprovalRequest = GetToolApprovalRequest(AttachHitlExtension(a2atype.NewMessage(a2atype.MessageRoleAgent), req))
		if state.ToolApprovalRequest != nil {
			normalizeTools(state.ToolApprovalRequest.Tools)
		}
	case HITLTypeAskUserRequest:
		state.AskUserRequest = decodeJSON[apia2a.AskUserRequest](req, HITLTypeAskUserRequest)
	case apia2a.HITLTypeURLElicitationRequest:
		request := decodeJSON[apia2a.URLElicitationRequest](req, apia2a.HITLTypeURLElicitationRequest)
		if request != nil && request.ID != "" && apia2a.ValidateElicitationURL(request.URL) == nil {
			state.URLElicitationRequest = request
		}
	}
	if state.ToolApprovalRequest == nil && state.AskUserRequest == nil && state.URLElicitationRequest == nil {
		return nil
	}
	if resp, ok := raw["hitl_response"].(map[string]any); ok {
		switch {
		case state.ToolApprovalRequest != nil:
			state.ToolApprovalResponse = decodeJSON[apia2a.ToolApprovalResponse](resp, HITLTypeToolApprovalResponse)
		case state.AskUserRequest != nil:
			state.AskUserResponse = decodeJSON[apia2a.AskUserResponse](resp, HITLTypeAskUserResponse)
		default:
			state.URLElicitationResponse = decodeJSON[apia2a.URLElicitationResponse](resp, apia2a.HITLTypeURLElicitationResponse)
		}
	}
	return state
}

func BuildRemoteHitlState(task *a2atype.Task, subagentName string) *RemoteHitlState {
	if task == nil || task.Status.Message == nil {
		return nil
	}
	state := &RemoteHitlState{
		TaskID:       string(task.ID),
		ContextID:    task.ContextID,
		SubagentName: subagentName,
	}
	if req := GetToolApprovalRequest(task.Status.Message); req != nil {
		state.ToolApprovalRequest = req
		return state
	}
	if req := GetAskUserRequest(task.Status.Message); req != nil {
		state.AskUserRequest = req
		return state
	}
	if req := GetURLElicitationRequest(task.Status.Message); req != nil {
		state.URLElicitationRequest = req
		return state
	}
	return nil
}

func (s *RemoteHitlState) HasResponse() bool {
	return s != nil && (s.ToolApprovalResponse != nil || s.AskUserResponse != nil || s.URLElicitationResponse != nil)
}

func (s *RemoteHitlState) ResponsePayload() any {
	switch {
	case s.ToolApprovalResponse != nil:
		return s.ToolApprovalResponse
	case s.AskUserResponse != nil:
		return s.AskUserResponse
	default:
		return s.URLElicitationResponse
	}
}

func (s *RemoteHitlState) ResponseType() string {
	if s.ToolApprovalResponse != nil {
		return HITLTypeToolApprovalResponse
	}
	if s.AskUserResponse != nil {
		return HITLTypeAskUserResponse
	}
	if s.URLElicitationResponse != nil {
		return apia2a.HITLTypeURLElicitationResponse
	}
	return ""
}

// VisibleTools returns the tools the human should decide on.
func VisibleTools(approval *apia2a.ToolApprovalRequest, ask *apia2a.AskUserRequest) []apia2a.HITLTool {
	if approval != nil {
		if approval.Nested != nil {
			return approval.Nested.Tools
		}
		return approval.Tools
	}
	if ask != nil {
		if ask.Nested != nil {
			return ask.Nested.Tools
		}
		return []apia2a.HITLTool{{
			ID: ask.ID, CallID: ask.ID, Name: "ask_user",
			Args: map[string]any{"questions": ask.Questions},
		}}
	}
	return nil
}

// askUserQuestionText joins the question text from a typed Questions field, or "" if none carry text.
func askUserQuestionText(questions []apia2a.HITLQuestion) string {
	texts := make([]string, 0, len(questions))
	for _, q := range questions {
		if q.Question != "" {
			texts = append(texts, q.Question)
		}
	}
	return strings.Join(texts, " ")
}

func RemoteHitlHint(state *RemoteHitlState) string {
	if state != nil && state.URLElicitationRequest != nil {
		return fmt.Sprintf("Remote agent '%s' needs the person to open a link.", state.SubagentName)
	}
	if state == nil {
		return "Remote agent requires human input before continuing."
	}
	// Read Questions directly: VisibleTools()'s nested Args round-trip through
	// JSON to []any, silently losing the question text in the nested case.
	if state.AskUserRequest != nil {
		if q := askUserQuestionText(state.AskUserRequest.Questions); q != "" {
			return fmt.Sprintf("Remote agent '%s' asks: %s", state.SubagentName, q)
		}
	}
	tools := VisibleTools(state.ToolApprovalRequest, state.AskUserRequest)
	names := make([]string, 0, len(tools))
	for _, tool := range tools {
		if tool.Name != "" {
			names = append(names, tool.Name)
		}
	}
	if len(names) > 0 {
		return fmt.Sprintf("Remote agent '%s' requires approval for tool(s): %s",
			state.SubagentName, strings.Join(names, ", "))
	}
	return fmt.Sprintf("Remote agent '%s' requires human input before continuing.", state.SubagentName)
}

func asDataPart(part *a2atype.Part) map[string]any {
	if part == nil {
		return nil
	}
	data, ok := part.Data().(map[string]any)
	if !ok {
		return nil
	}
	return data
}

// confirmationTool is a parsed ADK adk_request_confirmation DataPart.
type confirmationTool struct {
	approvalID string
	callID     string
	name       string
	args       map[string]any
	hint       string
	payload    map[string]any
}

// Converts a ADK confirmation DataPart to a confirmationTool, which can be used to build a A2A HITL Message extension payload.
func parseConfirmationTool(data map[string]any) confirmationTool {
	tool := confirmationTool{approvalID: stringValue(data["id"])}
	args, _ := data[PartKeyArgs].(map[string]any)
	if original, ok := args["originalFunctionCall"].(map[string]any); ok {
		tool.callID = stringValue(original["id"])
		tool.name = stringValue(original["name"])
		tool.args, _ = original["args"].(map[string]any)
	}
	if confirmation, ok := args["toolConfirmation"].(map[string]any); ok {
		tool.hint = stringValue(confirmation["hint"])
		tool.payload, _ = confirmation["payload"].(map[string]any)
	}
	if tool.callID == "" {
		tool.callID = tool.approvalID
	}
	if tool.name == "" {
		tool.name = "tool"
	}
	if tool.args == nil {
		tool.args = map[string]any{}
	}
	return tool
}

func (tool confirmationTool) asHitlTool() apia2a.HITLTool {
	return apia2a.HITLTool{ID: tool.approvalID, CallID: tool.callID, Name: tool.name, Args: tool.args}
}

// askUserQuestions returns the answerable questions of an ask_user pause, or nil.
// A pause qualifies when it holds exactly one ask_user call, and that call carries
// at least one question with text. A question without text cannot be rendered, and
// an answer for it cannot be correlated, so it is dropped.
func askUserQuestions(tools []apia2a.HITLTool) []apia2a.HITLQuestion {
	if len(tools) != 1 || tools[0].Name != "ask_user" {
		return nil
	}
	questions := publicAskUserQuestions(tools[0].Args["questions"])
	answerable := make([]apia2a.HITLQuestion, 0, len(questions))
	for _, question := range questions {
		if question.Question != "" {
			answerable = append(answerable, question)
		}
	}
	if len(answerable) == 0 {
		return nil
	}
	return answerable
}

// pendingQuestionText joins the questions an ask_user call is waiting on.
func pendingQuestionText(questions []apia2a.HITLQuestion) string {
	texts := make([]string, 0, len(questions))
	for _, question := range questions {
		texts = append(texts, question.Question)
	}
	return strings.Join(texts, "; ")
}

// hitlStatusText renders a pause as one human-readable line. An ask_user pause speaks
// for itself; every other pause names its tools so no pending tool stays hidden.
func hitlStatusText(tools []apia2a.HITLTool, hints []string) string {
	if questions := pendingQuestionText(askUserQuestions(tools)); questions != "" {
		return questions
	}
	names := make([]string, 0, len(tools))
	for _, tool := range tools {
		if tool.Name != "" {
			names = append(names, tool.Name)
		}
	}
	switch {
	case len(hints) > 0 && len(names) > 0:
		return fmt.Sprintf("%s (%s)", strings.Join(hints, "; "), strings.Join(names, ", "))
	case len(hints) > 0:
		return strings.Join(hints, "; ")
	case len(names) > 0:
		return fmt.Sprintf("Approval is required for tool(s): %s", strings.Join(names, ", "))
	}
	return genericHITLText
}

// BuildHITLStatusMessage: ADK confirmation DataParts → public HITL Message extension.
func BuildHITLStatusMessage(message *a2atype.Message, activated bool) *a2atype.Message {
	if message == nil {
		return nil
	}
	var tools []apia2a.HITLTool
	var remote *RemoteHitlState
	var hints []string
	for _, part := range message.Parts {
		data := asDataPart(part)
		if data == nil || part.Metadata == nil {
			continue
		}
		partType := part.Metadata[adka2a.ToA2AMetaKey(A2ADataPartMetadataTypeKey)]
		isLongRunning := part.Metadata[adka2a.ToA2AMetaKey(A2ADataPartMetadataIsLongRunningKey)]
		if partType != A2ADataPartMetadataTypeFunctionCall || isLongRunning != true || data["name"] != toolconfirmation.FunctionCallName {
			continue
		}
		tool := parseConfirmationTool(data)
		hitlTool := tool.asHitlTool()
		hint := tool.hint
		if elicitation := parseURLElicitation(tool.payload); elicitation != nil {
			elicitation.ID = hitlTool.ID
			// When other calls share this pause, the URL elicitation is
			// presented as an approval: the tool carries it typed.
			hitlTool.URLElicitation = elicitation
			hint = urlElicitationText(elicitation, activated)
		}
		tools = append(tools, hitlTool)
		if hint != "" {
			hints = append(hints, hint)
		}
		if candidate := ParseRemoteHitlState(tool.payload); candidate != nil {
			remote = candidate
		}
	}
	if len(tools) == 0 {
		return message
	}
	if remote != nil && remote.URLElicitationRequest != nil && len(tools) == 1 {
		child := remote.URLElicitationRequest
		return urlElicitationStatusMessage(message, &apia2a.URLElicitationRequest{
			Type: apia2a.HITLTypeURLElicitationRequest, ID: tools[0].ID, Server: child.Server, Message: child.Message,
			URL: child.URL, ElicitationID: child.ElicitationID,
			Nested: &apia2a.NestedHITLRequest{
				SubagentName: remote.SubagentName, TaskID: remote.TaskID, ContextID: remote.ContextID,
				Tools: []apia2a.HITLTool{{ID: child.ID, CallID: child.ID, Name: urlElicitationToolName, Args: map[string]any{}}},
			},
		}, activated)
	}

	if len(tools) == 1 && tools[0].URLElicitation != nil {
		return urlElicitationStatusMessage(message, tools[0].URLElicitation, activated)
	}

	// The text part carries the same information as the typed payload, so a client
	// that did not activate the extension still learns what it is being asked.
	text := hitlStatusText(tools, hints)

	public := a2atype.NewMessage(a2atype.MessageRoleAgent, a2atype.NewTextPart(text))
	public.TaskID, public.ContextID = message.TaskID, message.ContextID
	if !activated {
		return public
	}

	var nested *apia2a.NestedHITLRequest
	if remote != nil {
		nested = &apia2a.NestedHITLRequest{
			SubagentName: remote.SubagentName,
			TaskID:       remote.TaskID,
			ContextID:    remote.ContextID,
			Tools:        VisibleTools(remote.ToolApprovalRequest, remote.AskUserRequest),
		}
	}

	if remote != nil && remote.AskUserRequest != nil {
		return AttachHitlExtension(public, &apia2a.AskUserRequest{
			Type: HITLTypeAskUserRequest, ID: tools[0].ID,
			Questions: remote.AskUserRequest.Questions, Nested: nested,
		})
	}
	// An ask_user call with no answerable question becomes an approval: an empty
	// question list gives a request that no response can satisfy, because resume
	// requires answers.
	if questions := askUserQuestions(tools); questions != nil {
		return AttachHitlExtension(public, &apia2a.AskUserRequest{
			Type: HITLTypeAskUserRequest, ID: tools[0].ID,
			Questions: questions,
		})
	}
	return AttachHitlExtension(public, &apia2a.ToolApprovalRequest{
		Type: HITLTypeToolApprovalRequest, Hint: text, Tools: tools, Nested: nested,
	})
}

// parseURLElicitation decodes the URL elicitation request a confirmation
// payload carries, or returns nil.
func parseURLElicitation(payload map[string]any) *apia2a.URLElicitationRequest {
	request := decodeJSON[apia2a.URLElicitationRequest](payload, apia2a.HITLTypeURLElicitationRequest)
	if request == nil || apia2a.ValidateElicitationURL(request.URL) != nil {
		return nil
	}
	return request
}

func urlElicitationText(request *apia2a.URLElicitationRequest, activated bool) string {
	return apia2a.URLElicitationText(*request, activated)
}

// urlElicitationStatusMessage is the public message of a pause on an MCP
// server's URL elicitation: a url_elicitation_request, carried by
// input-required. The URL goes to the person and never reaches the model.
func urlElicitationStatusMessage(message *a2atype.Message, request *apia2a.URLElicitationRequest, activated bool) *a2atype.Message {
	public := a2atype.NewMessage(a2atype.MessageRoleAgent, a2atype.NewTextPart(urlElicitationText(request, activated)))
	public.TaskID, public.ContextID = message.TaskID, message.ContextID
	if !activated {
		return public
	}
	return AttachHitlExtension(public, request)
}

func publicAskUserQuestions(value any) []apia2a.HITLQuestion {
	items, ok := value.([]any)
	if !ok {
		if maps, typed := value.([]map[string]any); typed {
			items = make([]any, len(maps))
			for index := range maps {
				items[index] = maps[index]
			}
		}
	}
	questions := make([]apia2a.HITLQuestion, 0, len(items))
	for _, item := range items {
		raw, ok := item.(map[string]any)
		if !ok {
			continue
		}
		question, _ := raw["question"].(string)
		multiple, _ := raw["multiple"].(bool)
		questions = append(questions, apia2a.HITLQuestion{
			Question: question, Choices: stringSlice(raw["choices"]), Multiple: multiple,
		})
	}
	return questions
}

func stringSlice(value any) []string {
	if values, ok := value.([]string); ok {
		return append([]string(nil), values...)
	}
	values, _ := value.([]any)
	result := make([]string, 0, len(values))
	for _, value := range values {
		if text, ok := value.(string); ok {
			result = append(result, text)
		}
	}
	return result
}

// BuildResumeHITLMessage: client HITL response + stored request → ADK FunctionResponse parts.
func BuildResumeHITLMessage(storedTask *a2atype.Task, incoming *a2atype.Message) (*a2atype.Message, error) {
	if !apia2a.DeclaresHITLResponse(incoming) {
		return nil, fmt.Errorf("message does not contain a HITL response")
	}
	if storedTask == nil || storedTask.Status.State != a2atype.TaskStateInputRequired {
		return nil, fmt.Errorf("HITL decision requires a stored input-required task")
	}
	if request := GetURLElicitationRequest(storedTask.Status.Message); request != nil {
		return resumeURLElicitation(request, incoming)
	}
	approvalReq := GetToolApprovalRequest(storedTask.Status.Message)
	askReq := GetAskUserRequest(storedTask.Status.Message)
	if approvalReq == nil && askReq == nil {
		return nil, fmt.Errorf("stored input-required task has no HITL request")
	}

	var parts []*a2atype.Part
	var err error
	switch {
	case askReq != nil && askReq.Nested != nil:
		parts, err = processNestedAskUser(askReq, incoming)
	case approvalReq != nil && approvalReq.Nested != nil:
		parts, err = processNestedApproval(approvalReq, incoming)
	case askReq != nil:
		parts, err = processDirectAskUser(askReq, incoming)
	default:
		parts, err = processDirectApproval(approvalReq, incoming)
	}
	if err != nil {
		return nil, err
	}
	if len(parts) == 0 {
		return nil, fmt.Errorf("stored HITL request contains no approvals")
	}
	return a2atype.NewMessage(a2atype.MessageRoleUser, parts...), nil
}

// resumeURLElicitation answers the URL elicitation confirmation of an
// input-required task, given the request it is paused on: accept confirms the tool call, which then runs again;
// decline and cancel reject it.
func resumeURLElicitation(request *apia2a.URLElicitationRequest, incoming *a2atype.Message) (*a2atype.Message, error) {
	response, err := apia2a.ParseURLElicitationResponse(incoming)
	if err != nil {
		return nil, err
	}
	if err := apia2a.ValidateURLElicitationResponse(request, response); err != nil {
		return nil, err
	}
	if request.Nested != nil {
		return resumeNestedSignIn(request, response)
	}
	if response.Action == apia2a.URLElicitationAccept {
		return a2atype.NewMessage(a2atype.MessageRoleUser, buildConfirmationResponsePart(request.ID, true, nil)), nil
	}
	return a2atype.NewMessage(a2atype.MessageRoleUser, buildConfirmationResponsePart(request.ID, false, map[string]any{
		apia2a.ToolConfirmationRejectionReasonKey: fmt.Sprintf("The person did not complete the request from %s.", request.Server),
	})), nil
}

func processDirectAskUser(req *apia2a.AskUserRequest, message *a2atype.Message) ([]*a2atype.Part, error) {
	resp := GetAskUserResponse(message)
	if resp == nil || resp.ID != req.ID || len(resp.Answers) == 0 {
		return nil, fmt.Errorf("ask_user decision is missing approval correlation or answers")
	}
	return []*a2atype.Part{buildConfirmationResponsePart(req.ID, true, map[string]any{
		"answers": resp.Answers,
	})}, nil
}

func processDirectApproval(req *apia2a.ToolApprovalRequest, message *a2atype.Message) ([]*a2atype.Part, error) {
	resp := GetToolApprovalResponse(message)
	if resp == nil {
		return nil, fmt.Errorf("tool approval request requires a tool approval response")
	}
	approvals := map[string]apia2a.ToolApproval{}
	for _, a := range resp.Approvals {
		if _, dup := approvals[a.ID]; dup {
			return nil, fmt.Errorf("tool approval response contains duplicate id %s", a.ID)
		}
		approvals[a.ID] = a
	}
	var parts []*a2atype.Part
	for _, tool := range req.Tools {
		approval, ok := approvals[tool.ID]
		if !ok {
			return nil, fmt.Errorf("tool approval response is missing id %s", tool.ID)
		}
		var payload map[string]any
		if !approval.Approved && approval.RejectionReason != "" {
			payload = map[string]any{apia2a.ToolConfirmationRejectionReasonKey: approval.RejectionReason}
		}
		parts = append(parts, buildConfirmationResponsePart(tool.ID, approval.Approved, payload))
		delete(approvals, tool.ID)
	}
	if len(approvals) > 0 {
		return nil, fmt.Errorf("tool approval response contains unknown approval ids")
	}
	return parts, nil
}

// processNestedAskUser: client answers request.id, as for a direct ask_user;
// the child gets its answer under nested.tools[0].id.
func processNestedAskUser(req *apia2a.AskUserRequest, message *a2atype.Message) ([]*a2atype.Part, error) {
	nested := req.Nested
	if nested.TaskID == "" || nested.SubagentName == "" {
		return nil, fmt.Errorf("nested HITL request is missing subagent task correlation")
	}
	if len(nested.Tools) != 1 || nested.Tools[0].Name != "ask_user" {
		return nil, fmt.Errorf("nested ask_user request must contain exactly one ask_user tool")
	}
	resp := GetAskUserResponse(message)
	childID := nested.Tools[0].ID
	if resp == nil || resp.ID != req.ID || len(resp.Answers) == 0 {
		return nil, fmt.Errorf("nested ask_user response has invalid correlation")
	}
	if req.ID == "" {
		return nil, fmt.Errorf("nested HITL request is missing parent approval correlation")
	}
	state := RemoteHitlState{
		TaskID: nested.TaskID, ContextID: nested.ContextID, SubagentName: nested.SubagentName,
		AskUserRequest:  &apia2a.AskUserRequest{Type: HITLTypeAskUserRequest, ID: childID, Questions: req.Questions},
		AskUserResponse: &apia2a.AskUserResponse{Type: HITLTypeAskUserResponse, ID: childID, Answers: resp.Answers},
	}
	return []*a2atype.Part{buildConfirmationResponsePart(req.ID, true, state.ToMap())}, nil
}

// processNestedApproval: client returns nested.tools IDs; parent FunctionResponse uses tools[0].id.
func processNestedApproval(req *apia2a.ToolApprovalRequest, message *a2atype.Message) ([]*a2atype.Part, error) {
	nested := req.Nested
	if nested.TaskID == "" || nested.SubagentName == "" {
		return nil, fmt.Errorf("nested HITL request is missing subagent task correlation")
	}
	if len(req.Tools) != 1 {
		return nil, fmt.Errorf("nested HITL request must contain exactly one parent tool")
	}
	resp := GetToolApprovalResponse(message)
	if resp == nil {
		return nil, fmt.Errorf("nested tool approval request requires a tool approval response")
	}
	approvals := map[string]apia2a.ToolApproval{}
	for _, a := range resp.Approvals {
		if _, dup := approvals[a.ID]; dup {
			return nil, fmt.Errorf("tool approval response contains duplicate id %s", a.ID)
		}
		approvals[a.ID] = a
	}
	confirmed := true
	nestedApprovals := make([]apia2a.ToolApproval, 0, len(nested.Tools))
	for _, tool := range nested.Tools {
		approval, ok := approvals[tool.ID]
		if !ok {
			return nil, fmt.Errorf("nested tool approval response is missing id %s", tool.ID)
		}
		if !approval.Approved {
			confirmed = false
		}
		nestedApprovals = append(nestedApprovals, approval)
		delete(approvals, tool.ID)
	}
	if len(approvals) > 0 {
		return nil, fmt.Errorf("nested tool approval response contains unknown approval ids")
	}
	state := RemoteHitlState{
		TaskID: nested.TaskID, ContextID: nested.ContextID, SubagentName: nested.SubagentName,
		ToolApprovalRequest:  &apia2a.ToolApprovalRequest{Type: HITLTypeToolApprovalRequest, Hint: req.Hint, Tools: nested.Tools},
		ToolApprovalResponse: &apia2a.ToolApprovalResponse{Type: HITLTypeToolApprovalResponse, Approvals: nestedApprovals},
	}
	return []*a2atype.Part{buildConfirmationResponsePart(req.Tools[0].ID, confirmed, state.ToMap())}, nil
}

func buildConfirmationResponsePart(fcID string, confirmed bool, payload map[string]any) *a2atype.Part {
	tc := toolconfirmation.ToolConfirmation{Confirmed: confirmed, Payload: payload}
	serialized, _ := json.Marshal(tc)
	return apia2a.NewToolResultPart(fcID, toolconfirmation.FunctionCallName, map[string]any{"response": string(serialized)})
}

func stringValue(value any) string {
	s, _ := value.(string)
	return s
}

func resumeNestedSignIn(request *apia2a.URLElicitationRequest, response *apia2a.URLElicitationResponse) (*a2atype.Message, error) {
	nested := request.Nested
	if nested.TaskID == "" || nested.SubagentName == "" {
		return nil, fmt.Errorf("nested HITL request is missing subagent task correlation")
	}
	if len(nested.Tools) != 1 || nested.Tools[0].Name != urlElicitationToolName || nested.Tools[0].ID == "" {
		return nil, fmt.Errorf("nested URL elicitation request must name the child's request")
	}
	childID := nested.Tools[0].ID
	state := RemoteHitlState{
		TaskID: nested.TaskID, ContextID: nested.ContextID, SubagentName: nested.SubagentName,
		URLElicitationRequest: &apia2a.URLElicitationRequest{
			Type: apia2a.HITLTypeURLElicitationRequest, ID: childID, Server: request.Server,
			Message: request.Message, URL: request.URL, ElicitationID: request.ElicitationID,
		},
		URLElicitationResponse: &apia2a.URLElicitationResponse{
			Type: apia2a.HITLTypeURLElicitationResponse, ID: childID, Action: response.Action,
		},
	}
	return a2atype.NewMessage(a2atype.MessageRoleUser, buildConfirmationResponsePart(request.ID, true, state.ToMap())), nil
}

const urlElicitationToolName = "url_elicitation"
