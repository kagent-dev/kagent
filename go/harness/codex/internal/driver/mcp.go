package driver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"

	"github.com/kagent-dev/kagent/go/api/a2a"
	"github.com/kagent-dev/kagent/go/harness/codex/config"
	"github.com/kagent-dev/kagent/go/pkg/logging"
)

// ToolCaller executes the exact saved MCP operation once the person allowed
// it, by approving it or by completing the URL elicitation it asked for.
type ToolCaller interface {
	Call(context.Context, string, *mcp.CallToolParams) (*mcp.CallToolResult, error)
}

// toolNotExecutedError proves that no tools/call request was sent.
type toolNotExecutedError struct {
	err error
}

func (e *toolNotExecutedError) Error() string { return e.err.Error() }
func (e *toolNotExecutedError) Unwrap() error { return e.err }

// inputRequiredContinuation stays private because requestState is opaque server data.
type inputRequiredContinuation struct {
	RequestState   string               `json:"request_state,omitempty"`
	InputResponses mcp.InputResponseMap `json:"input_responses"`
}

type toolInputRequiredError struct {
	elicitation  *mcp.ElicitParams
	continuation *inputRequiredContinuation
}

func (*toolInputRequiredError) Error() string { return "MCP tool requires URL elicitation" }

type MCPCaller struct {
	servers     map[string]config.MCPServer
	environment map[string]string
}

func NewMCPCaller(servers map[string]config.MCPServer, environment []string) *MCPCaller {
	values := make(map[string]string, len(environment))
	for _, entry := range environment {
		if name, value, ok := strings.Cut(entry, "="); ok {
			values[name] = value
		}
	}
	return &MCPCaller{servers: servers, environment: values}
}

func (c *MCPCaller) Call(ctx context.Context, server string, params *mcp.CallToolParams) (result *mcp.CallToolResult, returnErr error) {
	called := false
	defer func() {
		if !called && returnErr != nil {
			returnErr = &toolNotExecutedError{err: returnErr}
		}
	}()
	serverConfig, ok := c.servers[server]
	if params == nil || !ok || len(serverConfig.EnabledTools) > 0 && !slices.Contains(serverConfig.EnabledTools, params.Name) {
		return nil, fmt.Errorf("deferred MCP tool is not configured for server %s", server)
	}
	headers := make(http.Header, len(serverConfig.Headers))
	for name, value := range serverConfig.Headers {
		if strings.HasPrefix(value, "${") && strings.HasSuffix(value, "}") {
			variable := strings.TrimSuffix(strings.TrimPrefix(value, "${"), "}")
			var present bool
			value, present = c.environment[variable]
			if !present || value == "" {
				return nil, fmt.Errorf("deferred MCP header environment %q is unavailable", variable)
			}
		}
		headers.Set(name, value)
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	client := mcp.NewClient(&mcp.Implementation{Name: "kagent-codex", Version: "1"}, &mcp.ClientOptions{
		Capabilities:   &mcp.ClientCapabilities{Elicitation: &mcp.ElicitationCapabilities{URL: &mcp.URLElicitationCapabilities{}}},
		MultiRoundTrip: &mcp.MultiRoundTripOptions{Disabled: true},
	})
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: serverConfig.URL,
		HTTPClient: &http.Client{Transport: otelhttp.NewTransport(&mcpHeaderTransport{headers: headers}),
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}}, nil)
	if err != nil {
		return nil, fmt.Errorf("connect deferred MCP server: %w", err)
	}
	defer func() {
		if err := session.Close(); err != nil {
			// Session termination is separate from the known tool outcome. In
			// particular, a failed DELETE must not discard a received result.
			logging.FromContext(ctx).ErrorContext(ctx, "failed to close deferred mcp session", "server", server, "error", err)
		}
	}()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	called = true
	result, err = session.CallTool(ctx, params)
	if elicitation, continuation, asked := requestedInput(result, err); asked {
		if elicitation == nil {
			return nil, fmt.Errorf("MCP tool requires unsupported input")
		}
		return nil, &toolInputRequiredError{elicitation: elicitation, continuation: continuation}
	}
	return result, err
}

// requestedInput retains the server's continuation and selects one URL elicitation.
// Other safe URLs remain unanswered; forms and unsafe URLs are declined on retry.
func requestedInput(result *mcp.CallToolResult, err error) (*mcp.ElicitParams, *inputRequiredContinuation, bool) {
	var rpcErr *jsonrpc.Error
	switch {
	case errors.As(err, &rpcErr):
		if rpcErr.Code != mcp.CodeURLElicitationRequired {
			return nil, nil, false
		}
		var data struct {
			Elicitations []*mcp.ElicitParams `json:"elicitations"`
		}
		if json.Unmarshal(rpcErr.Data, &data) == nil {
			for _, elicitation := range data.Elicitations {
				if elicitation != nil && elicitation.Mode == "url" && a2a.ValidateElicitationURL(elicitation.URL) == nil {
					return elicitation, nil, true
				}
			}
		}
	case err == nil && result != nil && result.NeedsInput():
		continuation := &inputRequiredContinuation{RequestState: result.RequestState, InputResponses: make(mcp.InputResponseMap)}
		var selected *mcp.ElicitParams
		for _, key := range slices.Sorted(maps.Keys(result.InputRequests)) {
			params, ok := result.InputRequests[key].(*mcp.ElicitParams)
			if !ok || params == nil {
				return nil, nil, true
			}
			if params.Mode == "url" && a2a.ValidateElicitationURL(params.URL) == nil {
				if selected == nil {
					selected = params
					continuation.InputResponses[key] = &mcp.ElicitResult{Action: a2a.URLElicitationAccept}
				}
			} else {
				continuation.InputResponses[key] = &mcp.ElicitResult{Action: a2a.URLElicitationDecline}
			}
		}
		return selected, continuation, true
	default:
		return nil, nil, false
	}
	return nil, nil, true
}

type mcpHeaderTransport struct{ headers http.Header }

func (t *mcpHeaderTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	request = request.Clone(request.Context())
	for name, values := range t.headers {
		request.Header[name] = slices.Clone(values)
	}
	return http.DefaultTransport.RoundTrip(request)
}

var _ ToolCaller = (*MCPCaller)(nil)
var _ http.RoundTripper = (*mcpHeaderTransport)(nil)
