package a2a

import (
	"encoding/json"
	"fmt"
	"strings"

	a2atype "github.com/a2aproject/a2a-go/v2/a2a"
)

// HITLTypeAccessRequest is a pause on access the agent reported as blocked. It
// rides on auth-required and takes no response: the person grants access out
// of band, then any message to the task continues it.
const HITLTypeAccessRequest = "access_request"

const (
	// ReportBlockerTool is the controller's actor MCP tool.
	ReportBlockerTool = "report_blocker"
	// ActorMCPServer names the actor MCP server in Claude and Codex configs, which prefix the tool with it.
	ActorMCPServer = "kagent_actor"
	// ReportBlockerPending is the status of a report_blocker result that joined an access request.
	ReportBlockerPending = "pending"
)

// AccessRequest identifies one access request a turn waits on.
type AccessRequest struct {
	ID   string `json:"id"`
	Kind string `json:"kind"`
	Key  string `json:"key"`
}

// AccessRequestWait is the HITL payload of a turn that waits on access requests.
type AccessRequestWait struct {
	Type     string          `json:"type"`
	Requests []AccessRequest `json:"requests"`
}

// PendingAccessRequest returns the access request a report_blocker tool result
// joined. Only a pending result counts; any other part or status returns false.
func PendingAccessRequest(part *a2atype.Part) (AccessRequest, bool) {
	activity, ok := ParseToolActivity(part)
	if !ok || activity.Kind != ToolResultKind || !isReportBlocker(activity.Name) {
		return AccessRequest{}, false
	}
	var request AccessRequest
	result := pendingReportBlockerResult(activity.Response)
	if result == nil || decodeHITLPayload(result, &request) != nil || request.ID == "" {
		return AccessRequest{}, false
	}
	return request, true
}

// isReportBlocker matches the tool as kagent, Claude and Codex name it.
func isReportBlocker(name string) bool {
	switch name {
	case ReportBlockerTool, "mcp__" + ActorMCPServer + "__" + ReportBlockerTool, ActorMCPServer + "." + ReportBlockerTool:
		return true
	}
	return false
}

// pendingReportBlockerResult finds a pending result in the forms harnesses wrap
// it in: a JSON string, MCP content or structuredContent, or a result or output field.
func pendingReportBlockerResult(value any) map[string]any {
	switch value := value.(type) {
	case string:
		var decoded any
		if json.Unmarshal([]byte(value), &decoded) != nil {
			return nil
		}
		return pendingReportBlockerResult(decoded)
	case []any:
		for _, item := range value {
			if found := pendingReportBlockerResult(item); found != nil {
				return found
			}
		}
	case map[string]any:
		if value["isError"] == true {
			return nil
		}
		if value["status"] == ReportBlockerPending {
			return value
		}
		for _, key := range []string{"structuredContent", "result", "output", "content", "text"} {
			if found := pendingReportBlockerResult(value[key]); found != nil {
				return found
			}
		}
	}
	return nil
}

// NewAccessRequestMessage is the status message of a turn that waits on
// requests: a text part for any client and the typed payload, deduplicated by ID.
func NewAccessRequestMessage(requests []AccessRequest) *a2atype.Message {
	wait := AccessRequestWait{Type: HITLTypeAccessRequest}
	seen := map[string]bool{}
	for _, request := range requests {
		if !seen[request.ID] {
			seen[request.ID] = true
			wait.Requests = append(wait.Requests, request)
		}
	}
	message := a2atype.NewMessage(a2atype.MessageRoleAgent,
		a2atype.NewTextPart(wait.Summary("This task")+" Grant access, then send a message to this task to continue."))
	_ = AttachHITL(message, wait) // a struct of strings always marshals
	return message
}

// ParseAccessRequestWait returns the access requests a status message waits
// on, or nil when it carries none or names a request without an ID.
func ParseAccessRequestWait(message *a2atype.Message) *AccessRequestWait {
	raw, ok := hitlPayload(message)
	if !ok || raw["type"] != HITLTypeAccessRequest {
		return nil
	}
	var wait AccessRequestWait
	if decodeHITLPayload(raw, &wait) != nil || len(wait.Requests) == 0 {
		return nil
	}
	for _, request := range wait.Requests {
		if request.ID == "" {
			return nil
		}
	}
	return &wait
}

// Summary tells a caller who reads only text what agent waits on, such as
// "child is waiting on access to https://api.github.com:443 (request ID)."
func (w *AccessRequestWait) Summary(agent string) string {
	items := make([]string, 0, len(w.Requests))
	for _, request := range w.Requests {
		items = append(items, fmt.Sprintf("%s (request %s)", request.target(), request.ID))
	}
	return fmt.Sprintf("%s is waiting on access to %s.", agent, strings.Join(items, ", "))
}

func (r AccessRequest) target() string {
	if r.Key != "" {
		return r.Key
	}
	return "request " + r.ID
}
