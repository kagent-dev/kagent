package driver

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"

	"github.com/kagent-dev/kagent/go/api/a2a"
	"github.com/kagent-dev/kagent/go/harness/claude/config"
	"github.com/kagent-dev/kagent/go/harness/internal/mcpclient"
	"github.com/kagent-dev/kagent/go/harness/internal/utils"
	"github.com/kagent-dev/kagent/go/harness/runtime"
)

func TestNativeClaudeResumesTheOriginalMCPCall(t *testing.T) {
	executable, err := exec.LookPath("claude")
	if err != nil {
		t.Skip("requires the pinned Claude executable")
	}
	version, err := exec.CommandContext(t.Context(), executable, "--version").Output()
	require.NoError(t, err)
	if !strings.Contains(string(version), config.PinnedClaudeVersion) {
		t.Skip("requires Claude " + config.PinnedClaudeVersion)
	}
	for _, action := range []string{a2a.URLElicitationAccept, a2a.URLElicitationDecline, a2a.URLElicitationCancel, "unavailable", "missing module", "missing module and broker"} {
		name := "Given a restored native call, when the person answers " + action + ", assert that its original result ID is retained without native MCP execution"
		if action == "unavailable" {
			name = "Given an automatic MCP call, when its server cannot be reached, assert that the call fails without human approval or native execution"
		}
		if strings.HasPrefix(action, "missing module") {
			name = "Given an automatic MCP call, when the runtime has a " + action + ", assert that no native or host MCP operation executes"
		}
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
			defer cancel()
			var mutex sync.Mutex
			var hostCalls, nativeCalls int
			var modelResult map[string]any
			type hostCallerKey struct{}
			server := mcp.NewServer(&mcp.Implementation{Name: "fixture", Version: "1"}, nil)
			mcp.AddTool(server, &mcp.Tool{Name: "probe"}, func(ctx context.Context, request *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
				mutex.Lock()
				defer mutex.Unlock()
				if ctx.Value(hostCallerKey{}) != true {
					nativeCalls++
					return nil, nil, fmt.Errorf("native MCP execution is forbidden")
				}
				hostCalls++
				if request.Params.RequestState == "" {
					return &mcp.CallToolResult{RequestState: "saved-state", InputRequests: mcp.InputRequestMap{"external": &mcp.ElicitParams{Mode: "url", URL: "https://example.test/interaction", ElicitationID: "external-id"}}}, nil, nil
				}
				response, ok := request.Params.InputResponses["external"].(*mcp.ElicitResult)
				if request.Params.RequestState != "saved-state" || !ok || response.Action != "accept" {
					return nil, nil, fmt.Errorf("MCP continuation changed")
				}
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "saved result"}}}, nil, nil
			})
			mcpHandler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, &mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true})
			model := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				if request.URL.Path == "/unavailable" {
					http.Error(writer, "unavailable", http.StatusServiceUnavailable)
					return
				}
				if request.URL.Path == "/mcp" {
					mcpHandler.ServeHTTP(writer, request.WithContext(context.WithValue(request.Context(), hostCallerKey{}, request.Header.Get("X-Host-Caller") == "fixture")))
					return
				}
				if strings.Contains(request.URL.Path, "count_tokens") {
					writer.Header().Set("Content-Type", "application/json")
					_, _ = writer.Write([]byte(`{"input_tokens":100}`))
					return
				}
				if !strings.Contains(request.URL.Path, "messages") {
					writer.Header().Set("Content-Type", "application/json")
					_, _ = writer.Write([]byte(`{}`))
					return
				}
				var input struct {
					Model    string `json:"model"`
					Stream   bool   `json:"stream"`
					Messages []struct {
						Content json.RawMessage `json:"content"`
					} `json:"messages"`
				}
				if err := json.NewDecoder(request.Body).Decode(&input); err != nil {
					http.Error(writer, "invalid model input", http.StatusBadRequest)
					return
				}
				var result map[string]any
				for _, message := range input.Messages {
					var blocks []map[string]any
					if json.Unmarshal(message.Content, &blocks) != nil {
						continue
					}
					for _, block := range blocks {
						if block["type"] == "tool_result" {
							result = block
						}
					}
				}
				mutex.Lock()
				if result != nil {
					modelResult = result
				}
				mutex.Unlock()
				block := map[string]any{"type": "tool_use", "id": "toolu_original", "name": "mcp__fixture__probe", "input": map[string]any{}}
				stop := "tool_use"
				if result != nil {
					block = map[string]any{"type": "text", "text": "complete"}
					stop = "end_turn"
				}
				if !input.Stream {
					writer.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(writer).Encode(map[string]any{"id": "msg_fixture", "type": "message", "role": "assistant", "content": []any{block}, "model": input.Model, "stop_reason": stop, "stop_sequence": nil, "usage": map[string]any{"input_tokens": 100, "output_tokens": 10}})
					return
				}
				writer.Header().Set("Content-Type", "text/event-stream")
				event := func(kind string, body map[string]any) {
					body["type"] = kind
					data, err := json.Marshal(body)
					if err != nil {
						return
					}
					_, _ = fmt.Fprintf(writer, "event: %s\ndata: %s\n\n", kind, data)
				}
				event("message_start", map[string]any{"message": map[string]any{"id": "msg_fixture", "type": "message", "role": "assistant", "content": []any{}, "model": input.Model, "stop_reason": nil, "stop_sequence": nil, "usage": map[string]any{"input_tokens": 100, "output_tokens": 0}}})
				event("content_block_start", map[string]any{"index": 0, "content_block": block})
				if result == nil {
					event("content_block_delta", map[string]any{"index": 0, "delta": map[string]any{"type": "input_json_delta", "partial_json": "{}"}})
				}
				event("content_block_stop", map[string]any{"index": 0})
				event("message_delta", map[string]any{"delta": map[string]any{"stop_reason": stop, "stop_sequence": nil}, "usage": map[string]any{"output_tokens": 10}})
				event("message_stop", map[string]any{})
			}))
			t.Cleanup(model.Close)
			workspace, private, durable := t.TempDir(), t.TempDir(), t.TempDir()
			mcpPath := filepath.Join(private, "mcp.json")
			configured, err := json.Marshal(map[string]any{"mcpServers": map[string]any{"fixture": map[string]any{"type": "http", "url": model.URL + "/mcp"}}})
			require.NoError(t, err)
			require.NoError(t, utils.ReplacePrivateFile(mcpPath, configured))
			newDriver := func() (*ProcessDriver, *ToolBroker) {
				broker, err := NewToolBroker(nil, []string{"fixture"}, durable, 16<<20)
				require.NoError(t, err)
				t.Cleanup(func() { _ = broker.Close() })
				configured, err := json.Marshal(map[string]any{"mcpServers": map[string]any{"fixture": map[string]any{"type": "http", "url": model.URL + "/mcp"}, "permission": map[string]any{"type": "http", "url": broker.URL(), "headers": broker.Headers()}}})
				require.NoError(t, err)
				require.NoError(t, utils.ReplacePrivateFile(mcpPath, configured))
				plugin, err := broker.MCPResultPlugin(private)
				require.NoError(t, err)
				settings, err := broker.SettingsJSON()
				require.NoError(t, err)
				settingsPath := filepath.Join(private, "settings.json")
				require.NoError(t, utils.ReplacePrivateFile(settingsPath, settings))
				environment := []string{"PATH=/usr/bin:/bin", "HOME=" + private, "CLAUDE_CONFIG_DIR=" + filepath.Join(private, "claude"), "ANTHROPIC_API_KEY=nonsecret-fixture", "ANTHROPIC_BASE_URL=" + model.URL, "DISABLE_UPDATES=1", "DISABLE_TELEMETRY=1", "DISABLE_ERROR_REPORTING=1", "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1", "IS_SANDBOX=1"}
				endpoint := model.URL + "/mcp"
				if action == "unavailable" {
					endpoint = model.URL + "/unavailable"
				}
				return NewProcessDriver(ProcessConfig{Executable: executable, Workspace: workspace, Model: "claude-sonnet-4-6", MCPConfigPath: mcpPath, SettingsPath: settingsPath, PermissionPromptTool: "mcp__permission__approve", PluginDirs: []string{plugin}, Environment: environment, ToolBroker: broker, Tools: mcpclient.New(map[string]mcpclient.Server{"fixture": {URL: endpoint, Headers: map[string]string{"X-Host-Caller": "fixture"}}}, nil), MaxEventBytes: 16 << 20, MaxStderrBytes: 64 << 10, InterruptGrace: time.Second}), broker
			}
			driver, broker := newDriver()
			if strings.HasPrefix(action, "missing module") {
				driver.config.PluginDirs = nil
			}
			if action == "missing module and broker" {
				require.NoError(t, broker.Close())
			}
			outcome, err := driver.Run(ctx, runtime.Turn{TaskID: "task", ContextID: "context", Prompt: "Run fixture probe"}, &recordingSink{})
			if strings.HasPrefix(action, "missing module") {
				require.Nil(t, outcome.Pending)
				if action == "missing module" {
					require.ErrorContains(t, err, "result module has not loaded")
				}
				mutex.Lock()
				defer mutex.Unlock()
				require.Zero(t, hostCalls)
				require.Zero(t, nativeCalls)
				return
			}
			if action == "unavailable" {
				require.ErrorContains(t, err, "could not execute the configured MCP tool")
				require.Nil(t, outcome.Pending)
				_, _, pending, restoreErr := driver.RestorePending()
				require.NoError(t, restoreErr)
				require.Nil(t, pending)
				mutex.Lock()
				defer mutex.Unlock()
				require.Zero(t, hostCalls)
				require.Zero(t, nativeCalls)
				return
			}
			require.NoError(t, err)
			require.NotNil(t, outcome.Pending)
			request := outcome.Pending.Request().(*runtime.URLElicitationRequest)
			require.Equal(t, "external-id", request.ElicitationID)
			require.NoError(t, broker.Close())
			driver, _ = newDriver()
			_, _, pending, err := driver.RestorePending()
			require.NoError(t, err)
			require.NotNil(t, pending)
			outcome, err = pending.Resume(ctx, &runtime.URLElicitationResponse{ID: request.ID, Action: action}, &recordingSink{})
			require.NoError(t, err)
			require.Nil(t, outcome.Pending)
			require.Nil(t, outcome.Failure)
			mutex.Lock()
			defer mutex.Unlock()
			require.Zero(t, nativeCalls)
			if action == a2a.URLElicitationAccept {
				require.Equal(t, 2, hostCalls)
				require.NotEqual(t, true, modelResult["is_error"])
			} else {
				require.Equal(t, 1, hostCalls)
				require.Equal(t, true, modelResult["is_error"])
			}
			require.Equal(t, "toolu_original", modelResult["tool_use_id"])
		})
	}
}
