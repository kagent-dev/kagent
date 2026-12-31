package mcp

import (
	"context"
	"net/http"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	apia2a "github.com/kagent-dev/kagent/go/api/a2a"
	"github.com/kagent-dev/kagent/go/core/internal/service/accessrequest"
	"github.com/kagent-dev/kagent/go/core/internal/version"
)

const reportBlockerDescription = `Report what blocked your task when access is denied and you cannot grant it yourself.
Access is deny-by-default, and a denial often looks like an ordinary failure:
- network: a host does not resolve ("bad address", "Could not resolve host") or a connection is refused
- permissions: permission denied, forbidden, 401, or 403
- credentials: a token or key that your task needs is missing or rejected
- tools and models: a tool or model that your task needs is not available
Call report_blocker as soon as you see one, before you troubleshoot or debug it.
If more than one target is blocked, report each one.
Do not report failing tests or bugs in your own code. Fix those yourself.
Examples:
- target "https://api.github.com/repos/x/pulls", action "wget -qO- https://api.github.com/repos/x/pulls", error "wget: bad address 'api.github.com'"
- target "pods/team-a", action "kubectl get pods -n team-a", error "forbidden: cannot list pods"`

// ActorHandler serves report_blocker at translator.ActorMCPPath, behind the actor
// authenticator. A separate server keeps the user tools out of the agent's view.
type ActorHandler struct {
	accessRequests *accessrequest.Service
	http           http.Handler
}

type reportBlockerInput struct {
	Target string `json:"target" jsonschema:"The one thing your task needs that failed, by name: a URL, host, Kubernetes resource, credential, MCP tool, or model. Not a command."`
	// Action and Error stay in the transcript; kagent does not store them.
	Action string `json:"action,omitempty" jsonschema:"The exact command you ran or tool you called."`
	Error  string `json:"error" jsonschema:"The error text you saw, copied as is."`
	Reason string `json:"reason" jsonschema:"Why your task needs it, in one sentence."`
}

type reportBlockerOutput struct {
	ID      string `json:"id,omitempty"`
	Kind    string `json:"kind,omitempty"`
	Key     string `json:"key,omitempty"`
	Status  string `json:"status"`
	Message string `json:"message"`
}

func NewActorHandler(accessRequests *accessrequest.Service) *ActorHandler {
	h := &ActorHandler{accessRequests: accessRequests}
	server := mcp.NewServer(&mcp.Implementation{Name: "kagent-actor", Version: version.Version}, nil)
	mcp.AddTool(server, &mcp.Tool{Name: apia2a.ReportBlockerTool, Description: reportBlockerDescription}, h.reportBlocker)
	h.http = mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, &mcp.StreamableHTTPOptions{Stateless: true})
	return h
}

func (h *ActorHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.http.ServeHTTP(w, r)
}

func (h *ActorHandler) reportBlocker(ctx context.Context, _ *mcp.CallToolRequest, input reportBlockerInput) (*mcp.CallToolResult, reportBlockerOutput, error) {
	result, err := h.accessRequests.Report(ctx, accessrequest.Input{Target: input.Target, Reason: input.Reason})
	if err != nil {
		return sessionToolError(err), reportBlockerOutput{}, nil
	}
	return nil, reportBlockerResult(result), nil
}

// reportBlockerResult writes the agent's answer from controller state only, never from report text.
func reportBlockerResult(r accessrequest.Result) reportBlockerOutput {
	const endTurn = " Tell the user what you need and end your turn."
	switch {
	case r.Request != nil:
		return reportBlockerOutput{ID: r.Request.ID, Kind: r.Request.Kind, Key: r.Request.Key, Status: apia2a.ReportBlockerPending,
			Message: r.Request.Key + " is not granted to this agent." + endTurn + " The user will tell you when to try again."}
	case r.Finding == nil:
		return reportBlockerOutput{Status: string(accessrequest.NotGrantable),
			Message: "kagent can only grant network access, so the user has to fix this another way." + endTurn}
	case r.Finding.Verdict == accessrequest.NoBlockFound:
		return reportBlockerOutput{Kind: accessrequest.KindEgress, Key: r.Finding.Key, Status: string(accessrequest.NoBlockFound),
			Message: "Policy allows " + r.Finding.Key + ". If you called a different scheme, host, or port, report the exact URL you called. Otherwise the failure is not access; treat it as an outage."}
	default:
		return reportBlockerOutput{Kind: accessrequest.KindEgress, Key: r.Finding.Key, Status: string(r.Finding.Verdict), Message: "No grant can allow this target." + endTurn}
	}
}
