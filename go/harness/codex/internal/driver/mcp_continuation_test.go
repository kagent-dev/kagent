package driver

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"

	"github.com/kagent-dev/kagent/go/api/a2a"
	"github.com/kagent-dev/kagent/go/harness/codex/config"
	"github.com/kagent-dev/kagent/go/harness/internal/mcpclient"
	"github.com/kagent-dev/kagent/go/harness/runtime"
)

func TestMCPInputContinuationSurvivesSuspension(t *testing.T) {
	t.Run("Given a stateless MCP server, when URL interactions finish across restores, assert that each retry echoes its state and input IDs", func(t *testing.T) {
		var received []*mcp.CallToolParamsRaw
		var receivedMu sync.Mutex
		server := mcp.NewServer(&mcp.Implementation{Name: "protected", Version: "1"}, nil)
		mcp.AddTool(server, &mcp.Tool{Name: "write"}, func(_ context.Context, request *mcp.CallToolRequest, arguments map[string]any) (*mcp.CallToolResult, any, error) {
			capabilities := request.ClientCapabilities()
			if request.Params.GetMeta()[mcp.MetaKeyClientCapabilities] == nil || capabilities == nil || capabilities.Elicitation == nil || capabilities.Elicitation.URL == nil || capabilities.Elicitation.Form != nil {
				return nil, nil, errors.New("URL-only elicitation capability is required on every call")
			}
			if arguments["value"] != float64(7) {
				return nil, nil, errors.New("saved arguments changed")
			}
			receivedMu.Lock()
			defer receivedMu.Unlock()
			received = append(received, request.Params)
			switch len(received) {
			case 1:
				return &mcp.CallToolResult{RequestState: "opaque-state-1", InputRequests: mcp.InputRequestMap{
					"":       &mcp.ElicitParams{Mode: "url", URL: signInURL, Message: "Sign in", ElicitationID: "browser-1"},
					"second": &mcp.ElicitParams{Mode: "url", URL: "https://tickets.example.com/consent", Message: "Consent", ElicitationID: "browser-2"},
					"form":   &mcp.ElicitParams{Mode: "form", Message: "Name?", RequestedSchema: map[string]any{"type": "object"}},
				}}, nil, nil
			case 2:
				return &mcp.CallToolResult{RequestState: "opaque-state-2", InputRequests: mcp.InputRequestMap{
					"remaining": &mcp.ElicitParams{Mode: "url", URL: "https://tickets.example.com/consent", Message: "Consent", ElicitationID: "browser-2"},
				}}, nil, nil
			default:
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "written"}}}, nil, nil
			}
		})
		endpoint := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, &mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true}))
		t.Cleanup(endpoint.Close)
		directory := t.TempDir()
		executable, capture := filepath.Join(directory, "codex"), filepath.Join(directory, "requests")
		writeInputAppServer(t, executable, "", "")
		processConfig := ProcessConfig{Executable: executable, Workspace: directory, PendingDir: directory,
			Environment: []string{"CAPTURE=" + capture}, MaxFrameBytes: 16384, MaxStderrBytes: 4096, InterruptGrace: time.Second,
			Tools: newTestMCPCaller(map[string]config.MCPServer{"protected": {URL: endpoint.URL}}, nil)}
		driver := NewProcessDriver(processConfig)
		record := waitingRecord()
		require.NoError(t, driver.savePending(&record))
		_, _, pending, err := driver.RestorePending()
		require.NoError(t, err)
		outcome, err := pending.Resume(t.Context(), &runtime.ApprovalDecision{ID: record.Approval.ID, Approved: true}, &recordingSink{})
		require.NoError(t, err)
		require.NotNil(t, outcome.Pending)
		receivedMu.Lock()
		require.Len(t, received, 1)
		require.Empty(t, received[0].RequestState)
		require.Empty(t, received[0].InputResponses)
		receivedMu.Unlock()

		for round := range 2 {
			driver = NewProcessDriver(processConfig)
			_, _, pending, err = driver.RestorePending()
			require.NoError(t, err)
			request := pending.Request().(*runtime.URLElicitationRequest)
			require.Equal(t, []string{"browser-1", "browser-2"}[round], request.ElicitationID)
			outcome, err = pending.Resume(t.Context(), &runtime.URLElicitationResponse{ID: request.ID, Action: a2a.URLElicitationAccept}, &recordingSink{})
			require.NoError(t, err)
		}
		require.Nil(t, outcome.Pending)
		receivedMu.Lock()
		defer receivedMu.Unlock()
		require.Len(t, received, 3)
		require.Equal(t, "opaque-state-1", received[1].RequestState)
		require.Equal(t, mcp.InputResponseMap{
			"":     &mcp.ElicitResult{Action: "accept"},
			"form": &mcp.ElicitResult{Action: "decline"},
		}, received[1].InputResponses)
		require.Equal(t, "opaque-state-2", received[2].RequestState)
		require.Equal(t, mcp.InputResponseMap{"remaining": &mcp.ElicitResult{Action: "accept"}}, received[2].InputResponses)
		saved, err := driver.loadPending()
		require.NoError(t, err)
		require.Equal(t, phaseComplete, saved.Phase)
		requests, err := os.ReadFile(capture)
		require.NoError(t, err)
		require.Contains(t, string(requests), "written")
		require.NotContains(t, string(requests), "opaque-state-")
		require.NotContains(t, string(requests), signInURL)
	})
}

func TestPendingRecordRejectsInvalidMCPInputContinuation(t *testing.T) {
	for name, continuation := range map[string]*mcpclient.Continuation{
		"no response":            {},
		"no accepted URL":        {InputResponses: mcp.InputResponseMap{"url": &mcp.ElicitResult{Action: "decline"}}},
		"multiple accepted URLs": {InputResponses: mcp.InputResponseMap{"": &mcp.ElicitResult{Action: "accept"}, "second": &mcp.ElicitResult{Action: "accept"}}},
		"form content":           {InputResponses: mcp.InputResponseMap{"url": &mcp.ElicitResult{Action: "accept", Content: map[string]any{"name": "person"}}}},
		"missing response":       {InputResponses: mcp.InputResponseMap{"url": nil}},
		"unknown action":         {InputResponses: mcp.InputResponseMap{"url": &mcp.ElicitResult{Action: "unknown"}}},
	} {
		t.Run("Given a saved URL request, when its MCP continuation has "+name+", assert that it cannot be persisted", func(t *testing.T) {
			record := waitingElicitation()
			record.InputContinuation = continuation
			driver := NewProcessDriver(ProcessConfig{PendingDir: t.TempDir(), MaxFrameBytes: 4096})
			require.Error(t, driver.savePending(&record))
		})
	}
}
