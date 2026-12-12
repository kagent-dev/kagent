// Copyright 2026 The kagent Authors
// SPDX-License-Identifier: Apache-2.0

package adapter

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kagent-dev/kagent/go/harness/codex/config"
	"github.com/kagent-dev/kagent/go/harness/runtime"
)

// Run explicitly with KAGENT_TEST_CODEX_EXECUTABLE pointing to the pinned CLI.
// This tests native discovery in the real first model request, not model self-report.
func TestNativeWorkspaceInstructions(t *testing.T) {
	executable := os.Getenv("KAGENT_TEST_CODEX_EXECUTABLE")
	if executable == "" {
		t.Skip("set KAGENT_TEST_CODEX_EXECUTABLE to run pinned native instruction discovery")
	}
	for _, scenario := range []struct {
		directory          string
		included, excluded []string
	}{
		{".", nil, []string{"FRONTEND_INSTRUCTION", "API_INSTRUCTION", "NESTED_OVERRIDE"}},
		{"frontend", []string{"FRONTEND_INSTRUCTION"}, []string{"API_INSTRUCTION", "NESTED_OVERRIDE"}},
		{"frontend/src", []string{"FRONTEND_INSTRUCTION", "NESTED_OVERRIDE"}, []string{"API_INSTRUCTION", "IGNORED_NESTED_GUIDANCE"}},
	} {
		t.Run("Given sibling repositories, when Codex starts in "+strings.ReplaceAll(scenario.directory, "/", "_")+", assert that only its native instruction chain reaches the model", func(t *testing.T) {
			root := t.TempDir()
			for name, text := range map[string]string{
				"frontend/AGENTS.md":              "FRONTEND_INSTRUCTION: use frontend-check for frontend changes.",
				"api/AGENTS.md":                   "API_INSTRUCTION: use api-check for API changes.",
				"api/.codex/config.toml":          "invalid TOML in an inactive checkout",
				"frontend/src/AGENTS.override.md": "NESTED_OVERRIDE: preserve the nested marker.",
				"frontend/src/AGENTS.md":          "IGNORED_NESTED_GUIDANCE",
			} {
				path := filepath.Join(root, name)
				require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
				require.NoError(t, os.WriteFile(path, []byte(text), 0o644))
			}
			for _, name := range []string{"frontend", "api"} {
				command := exec.CommandContext(t.Context(), "git", "init", "--quiet", filepath.Join(root, name))
				output, err := command.CombinedOutput()
				require.NoError(t, err, "%s", output)
			}
			requests := make(chan string, 8)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != "/v1/responses" {
					http.NotFound(w, r)
					return
				}
				body, err := io.ReadAll(r.Body)
				if err != nil {
					http.Error(w, err.Error(), 400)
					return
				}
				select {
				case requests <- string(body):
				default:
				}
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, `event: response.created
data: {"type":"response.created","response":{"id":"response_workspace","object":"response","status":"in_progress","output":[]}}

event: response.output_item.added
data: {"type":"response.output_item.added","output_index":0,"item":{"id":"message_workspace","type":"message","role":"assistant","status":"in_progress","content":[]}}

event: response.output_text.delta
data: {"type":"response.output_text.delta","item_id":"message_workspace","output_index":0,"content_index":0,"delta":"WORKSPACE_OK"}

event: response.output_item.done
data: {"type":"response.output_item.done","output_index":0,"item":{"id":"message_workspace","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"WORKSPACE_OK","annotations":[]}]}}

event: response.completed
data: {"type":"response.completed","response":{"id":"response_workspace","object":"response","status":"completed","output":[{"id":"message_workspace","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"WORKSPACE_OK","annotations":[]}]}],"usage":{"input_tokens":10,"output_tokens":2,"total_tokens":12}}}

`)
			}))
			defer server.Close()
			cfg := config.Production("workspace-instruction-probe", "Perform the requested task.")
			cfg.CodexExecutable = executable
			cfg.Provider = config.Provider{Name: "openai", BaseURL: server.URL + "/v1"}
			raw, err := json.Marshal(cfg)
			require.NoError(t, err)
			driver, err := New(t.Context(), Input{ConfigJSON: raw, Workspace: filepath.Join(root, scenario.directory), DurableDir: filepath.Join(root, "data"), Environment: []string{"PATH=" + os.Getenv("PATH"), "HOME=" + root, "OPENAI_API_KEY=synthetic"}})
			require.NoError(t, err)
			ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
			defer cancel()
			require.NoError(t, driver.Validate(ctx))
			sink := &instructionSink{}
			outcome, err := driver.Run(ctx, runtime.Turn{TaskID: "instruction-probe", ContextID: "synthetic", Prompt: "Reply WORKSPACE_OK without calling tools."}, sink)
			require.NoError(t, err)
			require.Nil(t, outcome.Failure)
			require.Equal(t, "WORKSPACE_OK", sink.reply.String())
			select {
			case body := <-requests:
				for _, marker := range scenario.included {
					require.Contains(t, body, marker)
				}
				for _, marker := range scenario.excluded {
					require.NotContains(t, body, marker)
				}
				t.Logf("native startup directory %s: instruction chain verified", scenario.directory)
			default:
				t.Fatal("no Responses request observed")
			}
		})
	}
}

type instructionSink struct{ reply strings.Builder }

func (*instructionSink) SessionStarted(runtime.SessionStarted) error { return nil }
func (*instructionSink) ToolCall(runtime.ToolCall) error {
	return fmt.Errorf("instruction probe must not call tools")
}
func (*instructionSink) ToolResult(runtime.ToolResult) error { return nil }
func (*instructionSink) ModelCall(runtime.ModelCall)         {}
func (s *instructionSink) TextDelta(delta runtime.TextDelta) error {
	s.reply.WriteString(delta.Text)
	return nil
}
