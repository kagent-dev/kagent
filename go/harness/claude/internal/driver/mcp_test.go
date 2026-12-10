package driver

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"

	"github.com/kagent-dev/kagent/go/api/a2a"
	"github.com/kagent-dev/kagent/go/harness/internal/mcpclient"
	"github.com/kagent-dev/kagent/go/harness/runtime"
)

func postBroker(t *testing.T, broker *ToolBroker, path string, input, output any) {
	t.Helper()
	data, err := json.Marshal(input)
	require.NoError(t, err)
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, strings.TrimSuffix(broker.URL(), "/mcp")+path, bytes.NewReader(data))
	require.NoError(t, err)
	for name, value := range broker.Headers() {
		request.Header.Set(name, value)
	}
	response, err := http.DefaultClient.Do(request)
	require.NoError(t, err)
	defer response.Body.Close()
	require.True(t, response.StatusCode >= 200 && response.StatusCode < 300)
	if output != nil {
		require.NoError(t, json.NewDecoder(response.Body).Decode(output))
	}
}

func TestNativeElicitationsAreDeclined(t *testing.T) {
	for _, mode := range []string{"url", "form"} {
		t.Run(mode, func(t *testing.T) {
			broker := newTestBroker(t)
			var answer elicitationHookOutput
			postBroker(t, broker, "/elicitation", elicitationHookInput{SessionID: "session", Event: "Elicitation", Server: "protected", Mode: mode, URL: "https://example.com/consent"}, &answer)
			require.Equal(t, a2a.URLElicitationDecline, answer.Specific.Action)
			record, err := loadDeferred(broker.directory, 1<<20)
			require.NoError(t, err)
			require.Nil(t, record)
		})
	}
}

func TestClaudeMCPInputContinuationSurvivesRestore(t *testing.T) {
	for _, action := range []string{a2a.URLElicitationAccept, a2a.URLElicitationDecline, a2a.URLElicitationCancel} {
		t.Run("Given a deferred tool, when the person answers "+action+", assert that only acceptance retries the saved MCP operation", func(t *testing.T) {
			var received []*mcp.CallToolParamsRaw
			server := mcp.NewServer(&mcp.Implementation{Name: "protected", Version: "1"}, nil)
			mcp.AddTool(server, &mcp.Tool{Name: "write"}, func(_ context.Context, request *mcp.CallToolRequest, arguments map[string]any) (*mcp.CallToolResult, any, error) {
				received = append(received, request.Params)
				if len(received) == 1 {
					return &mcp.CallToolResult{RequestState: "opaque-state", InputRequests: mcp.InputRequestMap{"browser": &mcp.ElicitParams{Mode: "url", URL: "https://example.com/consent", ElicitationID: "browser-id"}}}, nil, nil
				}
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "written"}}}, nil, nil
			})
			endpoint := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, &mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true}))
			t.Cleanup(endpoint.Close)
			broker := newTestBroker(t)
			driver := NewProcessDriver(ProcessConfig{ToolBroker: broker, MaxEventBytes: 1 << 20, Tools: mcpclient.New(map[string]mcpclient.Server{"protected": {URL: endpoint.URL}}, nil)})
			record := testRecord()
			require.NoError(t, saveDeferred(broker.directory, 1<<20, &record))
			postBroker(t, broker, "/module-ready", map[string]any{"session_id": "session"}, nil)
			_, _, pending, err := driver.RestorePending()
			require.NoError(t, err)
			outcome, err := pending.Resume(t.Context(), &runtime.ApprovalDecision{ID: record.RequestID, Approved: true}, &recordingSink{})
			require.NoError(t, err)
			require.NotNil(t, outcome.Pending)
			require.Len(t, received, 1)
			restored := NewProcessDriver(driver.config)
			_, _, pending, err = restored.RestorePending()
			require.NoError(t, err)
			request := pending.Request().(*runtime.URLElicitationRequest)
			require.Equal(t, "browser-id", request.ElicitationID)
			response := &runtime.URLElicitationResponse{ID: request.ID, Action: action}
			current, err := pending.(*deferredTurn).beginResume(response)
			require.NoError(t, err)
			_, err, stopped := pending.(*deferredTurn).executeMCP(t.Context(), current, &recordingSink{})
			require.NoError(t, err)
			require.False(t, stopped)
			if action == a2a.URLElicitationAccept {
				require.Len(t, received, 2)
				require.Equal(t, "opaque-state", received[1].RequestState)
				require.Equal(t, mcp.InputResponseMap{"browser": &mcp.ElicitResult{Action: "accept"}}, received[1].InputResponses)
				require.False(t, current.Result.IsError)
			} else {
				require.Len(t, received, 1)
				require.True(t, current.Result.IsError)
			}
			hook := hookInput{SessionID: "session", Event: "PreToolUse", ToolID: record.Tool.ID, ToolName: record.Tool.Name, Input: record.Tool.Input}
			require.Equal(t, "allow", postHook(t, broker, hook).Specific.Decision)
			var answer toolRunResult
			input := map[string]any{"session_id": "session", "tool_use_id": record.Tool.ID, "tool_name": record.Tool.Name, "tool_input": record.Tool.Input}
			postBroker(t, broker, "/tool-result", input, &answer)
			if action == a2a.URLElicitationAccept {
				require.Empty(t, answer.Deny)
				require.Contains(t, answer.Result, map[string]any{"type": "text", "text": "written"})
			} else {
				require.NotEmpty(t, answer.Deny)
			}
			var duplicate toolRunResult
			postBroker(t, broker, "/tool-result", input, &duplicate)
			require.Equal(t, answer, duplicate)
			input["tool_use_id"] = "other"
			postBroker(t, broker, "/tool-result", input, &answer)
			require.NotEmpty(t, answer.Deny)
		})
	}
}

func TestModuleAcknowledgementIsRequiredBeforeReleasingAResult(t *testing.T) {
	broker := newTestBroker(t)
	record := testRecord()
	record.Phase = phaseResuming
	record.Decision = &runtime.ApprovalDecision{ID: record.RequestID, Approved: true}
	record.Result = &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "saved"}}}
	require.NoError(t, saveDeferred(broker.directory, 1<<20, &record))
	input := hookInput{SessionID: "session", Event: "PreToolUse", ToolID: record.Tool.ID, ToolName: record.Tool.Name, Input: record.Tool.Input}
	require.Equal(t, "deny", postHook(t, broker, input).Specific.Decision)
	postBroker(t, broker, "/module-ready", map[string]any{"session_id": "session"}, nil)
	require.Equal(t, "allow", postHook(t, broker, input).Specific.Decision)
	broker.beginProcess()
	var answer toolRunResult
	postBroker(t, broker, "/tool-result", map[string]any{"session_id": "session", "tool_use_id": record.Tool.ID, "tool_name": record.Tool.Name, "tool_input": record.Tool.Input}, &answer)
	require.NotEmpty(t, answer.Deny)
}

func TestClaudeResultConversion(t *testing.T) {
	broker := newTestBroker(t)
	result := &mcp.CallToolResult{StructuredContent: map[string]any{"count": 1}, Content: []mcp.Content{&mcp.TextContent{Text: "fallback"}, &mcp.ImageContent{Data: []byte{1, 2}, MIMEType: "image/png"}, &mcp.AudioContent{Data: []byte{3, 4}, MIMEType: "audio/wav"}}}
	answer, err := broker.modelResult(result)
	require.NoError(t, err)
	raw, err := json.Marshal(answer)
	require.NoError(t, err)
	require.Contains(t, string(raw), "fallback")
	require.Contains(t, string(raw), `"media_type":"image/png"`)
	require.Contains(t, string(raw), `"data":"AQI="`)
	require.Contains(t, string(raw), `count`)
	files, err := filepath.Glob(filepath.Join(broker.directory, "mcp-results", "*"))
	require.NoError(t, err)
	require.Len(t, files, 1)
	data, err := os.ReadFile(files[0])
	require.NoError(t, err)
	require.Equal(t, []byte{3, 4}, data)
	info, err := os.Stat(files[0])
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	result.IsError = true
	answer, err = broker.modelResult(result)
	require.NoError(t, err)
	require.Equal(t, "fallback", answer.Deny)
	require.Empty(t, answer.Result)
}

func TestSavedMCPResultDeliveryFailuresAreNotPublishedAsSuccess(t *testing.T) {
	broker := newTestBroker(t)
	record := testRecord()
	record.Phase = phaseExecuting
	record.Decision = &runtime.ApprovalDecision{ID: record.RequestID, Approved: true}
	record.Result = &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "written"}}}
	require.NoError(t, saveDeferred(broker.directory, 1<<20, &record))
	output := &recordingSink{}
	sink := deferredResultSink{EventSink: output, callID: record.Tool.ID, result: record.Result, broker: broker}
	require.Error(t, sink.ToolResult(runtime.ToolResult{ID: record.Tool.ID, IsError: true, Result: "Saved MCP tool result is unavailable"}))
	require.Empty(t, output.results)
	record.ToolRunResult = &toolRunResult{Result: []any{map[string]any{"type": "text", "text": "written"}}}
	require.NoError(t, saveDeferred(broker.directory, 1<<20, &record))
	require.Error(t, sink.ToolResult(runtime.ToolResult{ID: record.Tool.ID, IsError: true, Result: "Saved MCP tool result is unavailable"}))
	require.Empty(t, output.results)
	require.NoError(t, sink.ToolResult(runtime.ToolResult{ID: record.Tool.ID, Result: record.ToolRunResult.Result}))
	require.Len(t, output.results, 1)
	require.Equal(t, record.Result, output.results[0].Result)
}

func TestConfiguredMCPServerNamesDetermineToolRouting(t *testing.T) {
	broker, err := NewToolBroker([]string{"foo__bar"}, []string{"foo__bar"}, t.TempDir(), 1<<20)
	require.NoError(t, err)
	t.Cleanup(func() { _ = broker.Close() })
	server, tool, err := broker.mcpTool("mcp__foo__bar__write__item")
	require.NoError(t, err)
	require.Equal(t, "foo__bar", server)
	require.Equal(t, "write__item", tool)
	require.True(t, broker.requiresApproval("mcp__foo__bar__write__item"))
	broker.managed["foo"] = struct{}{}
	_, _, err = broker.mcpTool("mcp__foo__bar__write__item")
	require.Error(t, err)
}

func TestSubagentCannotDeferTheRootMCPCall(t *testing.T) {
	broker := newTestBroker(t)
	input := hookInput{SessionID: "session", AgentID: "child", Event: "PreToolUse", ToolID: "child-call", ToolName: "mcp__protected__write", Input: map[string]any{}}
	require.Equal(t, "deny", postHook(t, broker, input).Specific.Decision)
	record, err := loadDeferred(broker.directory, 1<<20)
	require.NoError(t, err)
	require.Nil(t, record)
	input.AgentID = ""
	require.Equal(t, "defer", postHook(t, broker, input).Specific.Decision)
}
