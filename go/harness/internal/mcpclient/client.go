package mcpclient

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
	"github.com/kagent-dev/kagent/go/pkg/logging"
)

// NotExecutedError proves that no tools/call request was sent.
type NotExecutedError struct {
	Err error
}

func (e *NotExecutedError) Error() string { return e.Err.Error() }
func (e *NotExecutedError) Unwrap() error { return e.Err }

// Continuation stays private because requestState is opaque server data.
type Continuation struct {
	RequestState   string               `json:"request_state,omitempty"`
	InputResponses mcp.InputResponseMap `json:"input_responses"`
}

type InputRequiredError struct {
	Elicitation  *mcp.ElicitParams
	Continuation *Continuation
}

func (c *Continuation) Validate() error {
	accepted := 0
	for _, response := range c.InputResponses {
		elicitation, ok := response.(*mcp.ElicitResult)
		if !ok || elicitation == nil || elicitation.Content != nil {
			return fmt.Errorf("invalid MCP elicitation input response")
		}
		switch elicitation.Action {
		case a2a.URLElicitationAccept:
			accepted++
		case a2a.URLElicitationDecline:
		default:
			return fmt.Errorf("invalid MCP elicitation input response action")
		}
	}
	if accepted != 1 {
		return fmt.Errorf("MCP input continuation must answer one URL elicitation")
	}
	return nil
}

func (*InputRequiredError) Error() string { return "MCP tool requires URL elicitation" }

type Server struct {
	Transport    string
	URL          string
	Headers      map[string]string
	EnabledTools []string
}

type Client struct {
	servers     map[string]Server
	environment map[string]string
}

func New(servers map[string]Server, environment []string) *Client {
	values := make(map[string]string, len(environment))
	for _, entry := range environment {
		if name, value, ok := strings.Cut(entry, "="); ok {
			values[name] = value
		}
	}
	return &Client{servers: servers, environment: values}
}

func (c *Client) Call(ctx context.Context, server string, params *mcp.CallToolParams) (result *mcp.CallToolResult, returnErr error) {
	called := false
	defer func() {
		if !called && returnErr != nil {
			returnErr = &NotExecutedError{Err: returnErr}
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
	client := mcp.NewClient(&mcp.Implementation{Name: "kagent-harness", Version: "1"}, &mcp.ClientOptions{
		Capabilities:   &mcp.ClientCapabilities{Elicitation: &mcp.ElicitationCapabilities{URL: &mcp.URLElicitationCapabilities{}}},
		MultiRoundTrip: &mcp.MultiRoundTripOptions{Disabled: true},
		ElicitationHandler: func(context.Context, *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
			return &mcp.ElicitResult{Action: a2a.URLElicitationDecline}, nil
		},
	})
	httpClient := &http.Client{Transport: otelhttp.NewTransport(&mcpHeaderTransport{headers: headers}), CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}
	var transport mcp.Transport
	switch serverConfig.Transport {
	case "", "http":
		transport = &mcp.StreamableClientTransport{Endpoint: serverConfig.URL, HTTPClient: httpClient}
	case "sse":
		transport = &mcp.SSEClientTransport{Endpoint: serverConfig.URL, HTTPClient: httpClient}
	default:
		return nil, fmt.Errorf("unsupported MCP transport %q", serverConfig.Transport)
	}
	session, err := client.Connect(ctx, transport, nil)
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
		return nil, &InputRequiredError{Elicitation: elicitation, Continuation: continuation}
	}
	return result, err
}

// requestedInput retains the server's continuation and selects one URL elicitation.
// Other safe URLs remain unanswered; forms and unsafe URLs are declined on retry.
func requestedInput(result *mcp.CallToolResult, err error) (*mcp.ElicitParams, *Continuation, bool) {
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
		continuation := &Continuation{RequestState: result.RequestState, InputResponses: make(mcp.InputResponseMap)}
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

var _ http.RoundTripper = (*mcpHeaderTransport)(nil)
