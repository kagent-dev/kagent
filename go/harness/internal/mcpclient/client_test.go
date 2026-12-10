package mcpclient

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
)

func TestMRTRRetryAcrossFreshCallersUsesANewRequestID(t *testing.T) {
	requestIDs := make(chan jsonrpc.ID, 2)
	server := mcp.NewServer(&mcp.Implementation{Name: "fixture", Version: "1"}, nil)
	mcp.AddTool(server, &mcp.Tool{Name: "connect"}, func(_ context.Context, request *mcp.CallToolRequest, input struct{}) (*mcp.CallToolResult, any, error) {
		requestIDs <- request.ID
		if request.Params.RequestState == "" {
			return &mcp.CallToolResult{RequestState: "opaque-state", InputRequests: mcp.InputRequestMap{"consent": &mcp.ElicitParams{Mode: "url", URL: "https://example.test/consent", Message: "External interaction", ElicitationID: "browser"}}}, nil, nil
		}
		response, ok := request.Params.InputResponses["consent"].(*mcp.ElicitResult)
		if request.Params.RequestState != "opaque-state" || !ok || response.Action != "accept" {
			return nil, nil, errors.New("MCP continuation changed")
		}
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "connected"}}}, nil, nil
	})
	endpoint := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, &mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true}))
	t.Cleanup(endpoint.Close)
	servers := map[string]Server{"fixture": {URL: endpoint.URL}}
	_, err := New(servers, nil).Call(t.Context(), "fixture", &mcp.CallToolParams{Name: "connect"})
	var required *InputRequiredError
	require.ErrorAs(t, err, &required)
	require.NotNil(t, required.Continuation)
	result, err := New(servers, nil).Call(t.Context(), "fixture", &mcp.CallToolParams{Name: "connect", RequestState: required.Continuation.RequestState, InputResponses: required.Continuation.InputResponses})
	require.NoError(t, err)
	require.False(t, result.NeedsInput())
	require.Equal(t, "connected", result.Content[0].(*mcp.TextContent).Text)
	require.NotEqual(t, <-requestIDs, <-requestIDs, "MRTR retries must use a distinct JSON-RPC request ID after client recreation")
}

func TestConfiguredMCPTransports(t *testing.T) {
	for _, transport := range []string{"http", "sse"} {
		t.Run("Given a configured "+transport+" server, when its tool is called, assert that the configured transport and credentials reach it", func(t *testing.T) {
			server := mcp.NewServer(&mcp.Implementation{Name: "fixture", Version: "1"}, nil)
			mcp.AddTool(server, &mcp.Tool{Name: "read"}, func(_ context.Context, _ *mcp.CallToolRequest, input struct{}) (*mcp.CallToolResult, any, error) {
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "read"}}}, nil, nil
			})
			var handler http.Handler = mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, nil)
			if transport == "sse" {
				handler = mcp.NewSSEHandler(func(*http.Request) *mcp.Server { return server }, nil)
			}
			endpoint := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				if request.Header.Get("Authorization") != "Bearer fixture" {
					http.Error(writer, "unauthorized", http.StatusUnauthorized)
					return
				}
				handler.ServeHTTP(writer, request)
			}))
			t.Cleanup(endpoint.Close)
			client := New(map[string]Server{"fixture": {Transport: transport, URL: endpoint.URL, Headers: map[string]string{"Authorization": "${FIXTURE_TOKEN}"}, EnabledTools: []string{"read"}}}, []string{"FIXTURE_TOKEN=Bearer fixture"})
			result, err := client.Call(t.Context(), "fixture", &mcp.CallToolParams{Name: "read"})
			require.NoError(t, err)
			require.Equal(t, "read", result.Content[0].(*mcp.TextContent).Text)
			_, err = client.Call(t.Context(), "fixture", &mcp.CallToolParams{Name: "write"})
			var notExecuted *NotExecutedError
			require.True(t, errors.As(err, &notExecuted))
		})
	}
}

func TestLegacyElicitationIsDeclinedWithoutCancelingTheOperation(t *testing.T) {
	server := mcp.NewServer(&mcp.Implementation{Name: "legacy", Version: "1"}, &mcp.ServerOptions{SupportedProtocolVersions: []string{"2025-11-25"}})
	mcp.AddTool(server, &mcp.Tool{Name: "read"}, func(ctx context.Context, request *mcp.CallToolRequest, input struct{}) (*mcp.CallToolResult, any, error) {
		response, err := request.Session.Elicit(ctx, &mcp.ElicitParams{Mode: "url", URL: "https://example.test/interaction", Message: "External interaction", ElicitationID: "legacy"})
		if err != nil {
			return nil, nil, err
		}
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: response.Action}}}, nil, nil
	})
	endpoint := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, nil))
	t.Cleanup(endpoint.Close)
	client := New(map[string]Server{"legacy": {URL: endpoint.URL}}, nil)
	result, err := client.Call(t.Context(), "legacy", &mcp.CallToolParams{Name: "read"})
	require.NoError(t, err)
	require.Equal(t, "decline", result.Content[0].(*mcp.TextContent).Text)
}
