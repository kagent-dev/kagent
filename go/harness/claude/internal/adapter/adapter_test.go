package adapter

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kagent-dev/kagent/go/api/agentplugin"
	"github.com/kagent-dev/kagent/go/core/pkg/env"
	"github.com/kagent-dev/kagent/go/harness/claude/config"
	"github.com/kagent-dev/kagent/go/harness/claude/internal/driver"
	"github.com/kagent-dev/kagent/go/harness/runtime"
	"github.com/kagent-dev/kagent/go/pkg/tracing"
)

func TestNewMaterializesDurableDirectories(t *testing.T) {
	durableDir := filepath.Join(t.TempDir(), "data")
	ephemeralDir := filepath.Join(t.TempDir(), "credentials")
	workspace := filepath.Join(durableDir, "workspace")
	runner, err := New(context.Background(), Input{
		ConfigJSON: []byte(`{"version":5,"claude_executable":"claude","expected_claude_version":"2.1.285","strict_version":true,"max_event_bytes":100,"max_stderr_bytes":100,"interrupt_grace_millis":100}`),
		Workspace:  workspace,
		DurableDir: durableDir, EphemeralDir: ephemeralDir,
		Environment: []string{"PATH=/bin", "CLAUDE_CONFIG_DIR=/wrong", "DISABLE_UPDATES=0"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if runner == nil {
		t.Fatal("New() returned a nil runner")
	}
	for _, path := range []string{workspace, filepath.Join(durableDir, "claude")} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o700 {
			t.Errorf("%s permissions = %o, want 700", path, info.Mode().Perm())
		}
	}
}

func TestNativeProcessRetriesAreOptIn(t *testing.T) {
	for _, test := range []struct {
		name        string
		environment []string
		want        string
	}{
		{name: "unset", want: "unset"},
		{name: "empty", environment: []string{env.TestClaudeDisableRetries + "="}, want: "unset"},
		{name: "false", environment: []string{env.TestClaudeDisableRetries + "=false"}, want: "unset"},
		{name: "true", environment: []string{env.TestClaudeDisableRetries + "=true"}, want: "0"},
		{name: "preserve native setting", environment: []string{config.MaxRetriesEnvName + "=10"}, want: "10"},
		{name: "override native setting", environment: []string{env.TestClaudeDisableRetries + "=true", config.MaxRetriesEnvName + "=10"}, want: "0"},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			executable := filepath.Join(dir, "claude")
			script := fmt.Sprintf("#!/bin/sh\n[ \"${CLAUDE_CODE_MAX_RETRIES-unset}\" = %s ] || exit 42\necho %s\n", test.want, config.PinnedClaudeVersion)
			if err := os.WriteFile(executable, []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			cfg := config.Production("claude-test", "help")
			cfg.ClaudeExecutable = executable
			raw, err := json.Marshal(cfg)
			if err != nil {
				t.Fatal(err)
			}
			runner, err := New(t.Context(), Input{
				ConfigJSON: raw, Workspace: filepath.Join(dir, "workspace"),
				DurableDir: filepath.Join(dir, "data"), EphemeralDir: filepath.Join(dir, "ephemeral"), Environment: test.environment,
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = runner.Close() })
			if err := runner.Validate(t.Context()); err != nil {
				t.Fatalf("native process did not receive the expected retry setting: %v", err)
			}
		})
	}
}

func TestNewMaterializesSkillsAndMCPConfig(t *testing.T) {
	durableDir := filepath.Join(t.TempDir(), "data")
	claudeDir := filepath.Join(durableDir, "claude")
	skillRoot := filepath.Join(durableDir, "generated", "claude")
	packageRoot := filepath.Join(claudeDir, "packages", "standalone-0")
	if err := os.MkdirAll(packageRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(packageRoot, "SKILL.md"), []byte("# Review"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := config.Production("claude-test", "help")
	cfg.StrictVersion = false
	cfg.SkillResources = &agentplugin.Resources{Skills: []agentplugin.Skill{{
		Name: "review", Source: agentplugin.Source{Git: &agentplugin.GitSource{URL: "unused", Commit: strings.Repeat("a", 40)}},
	}}}
	cfg.MCPServers = map[string]config.MCPServer{"tools": {Type: "http", URL: "https://mcp.example.com/mcp"}}
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ephemeralDir := filepath.Join(t.TempDir(), "generated")
	runner, err := New(context.Background(), Input{
		ConfigJSON: raw, Workspace: filepath.Join(durableDir, "workspace"), DurableDir: durableDir,
		EphemeralDir: ephemeralDir, Environment: []string{"PATH=/bin"},
	})
	if err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{
		filepath.Join(skillRoot, ".claude", "skills", "review", "SKILL.md"): "# Review",
		filepath.Join(skillRoot, ".claude-plugin", "plugin.json"):           `{"name":"kagent-skills","skills":"./.claude/skills/"}`,
	} {
		contents, err := os.ReadFile(path)
		if err != nil || string(contents) != want {
			t.Fatalf("%s = %q, %v; want %q", path, contents, err, want)
		}
	}
	defer runner.Close()
	rawMCP, err := os.ReadFile(filepath.Join(ephemeralDir, "mcp.json"))
	if err != nil {
		t.Fatal(err)
	}
	var mcpConfig struct {
		Servers map[string]config.MCPServer `json:"mcpServers"`
	}
	if err := json.Unmarshal(rawMCP, &mcpConfig); err != nil {
		t.Fatal(err)
	}
	if len(mcpConfig.Servers) != 2 || mcpConfig.Servers["tools"].URL != "https://mcp.example.com/mcp" || mcpConfig.Servers[approvalMCPServerName].URL == "" {
		t.Fatalf("invalid MCP configuration")
	}
	if args := strings.Join(runner.Args(runtime.Turn{Prompt: "test"}), "\n"); !strings.Contains(args, "--plugin-dir\n"+skillRoot) {
		t.Fatalf("arguments do not expose materialized skills: %s", args)
	}
}

func TestNewMaterializesApprovalSettings(t *testing.T) {
	durableDir := filepath.Join(t.TempDir(), "data")
	ephemeralDir := filepath.Join(t.TempDir(), "generated")
	cfg := config.Production("claude-test", "help")
	cfg.StrictVersion = false
	cfg.MCPServers = map[string]config.MCPServer{
		"protected": {Type: "http", URL: "https://mcp.example.com/write", RequireApproval: true},
		"readonly":  {Type: "http", URL: "https://mcp.example.com/read"},
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	runner, err := New(context.Background(), Input{
		ConfigJSON: raw, Workspace: filepath.Join(durableDir, "workspace"), DurableDir: durableDir,
		EphemeralDir: ephemeralDir, Environment: []string{"PATH=/bin"},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = runner.Close() })
	settings, err := os.ReadFile(filepath.Join(ephemeralDir, "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	var approvalSettings struct {
		Permissions struct {
			Ask []string `json:"ask"`
		} `json:"permissions"`
		Hooks struct {
			PreToolUse []struct {
				Matcher string `json:"matcher"`
			} `json:"PreToolUse"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(settings, &approvalSettings); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(approvalSettings.Permissions.Ask, []string{"AskUserQuestion", "mcp__protected__*"}) || len(approvalSettings.Hooks.PreToolUse) != 1 || approvalSettings.Hooks.PreToolUse[0].Matcher != "*" {
		t.Fatalf("invalid durable approval settings: %s", settings)
	}

	mcpConfig, err := os.ReadFile(filepath.Join(ephemeralDir, "mcp.json"))
	if err != nil {
		t.Fatal(err)
	}
	var materialized struct {
		Servers map[string]struct {
			Type    string            `json:"type"`
			URL     string            `json:"url"`
			Headers map[string]string `json:"headers"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal(mcpConfig, &materialized); err != nil {
		t.Fatal(err)
	}
	approvalServer := materialized.Servers[approvalMCPServerName]
	if approvalServer.Type != "http" || !strings.HasPrefix(approvalServer.URL, "http://127.0.0.1:") ||
		!strings.HasPrefix(approvalServer.Headers["Authorization"], "Bearer ") {
		t.Fatalf("private approval MCP server = %#v", approvalServer)
	}
	if len(materialized.Servers) != 3 {
		t.Fatalf("materialized MCP servers = %#v", materialized.Servers)
	}
	args := strings.Join(runner.Args(runtime.Turn{Prompt: "test"}), "\n")
	for _, required := range []string{
		"--setting-sources\n\n",
		"--add-dir\n" + filepath.Join(durableDir, "workspace"),
		"--settings\n" + filepath.Join(ephemeralDir, "settings.json"),
		"--dangerously-skip-permissions",
		"--permission-prompt-tool\nmcp__" + approvalMCPServerName + "__approve",
	} {
		if !strings.Contains(args, required) {
			t.Fatalf("approval arguments do not contain %q: %s", required, args)
		}
	}
	for _, forbidden := range []string{"--bare", "--permission-mode", "dontAsk"} {
		if strings.Contains(args, forbidden) {
			t.Fatalf("approval arguments contain %q: %s", forbidden, args)
		}
	}
}

func TestNewRejectsInvalidInput(t *testing.T) {
	input := Input{ConfigJSON: []byte(`{}`), Workspace: "relative", DurableDir: "relative", EphemeralDir: "relative"}
	if _, err := New(context.Background(), input); err == nil {
		t.Fatal("New() accepted invalid input")
	}
}

func TestMaterializeGoogleCredentials(t *testing.T) {
	dir := t.TempDir()
	raw := `{"type":"service_account","project_id":"test"}`
	environment, err := materializeGoogleCredentials([]string{"A=1", config.GoogleCredentialsJSONEnvName + "=" + raw}, dir)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "google-credentials.json")
	contents, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(contents) != raw {
		t.Fatalf("credentials = %q", contents)
	}
	if len(environment) != 2 || environment[0] != "A=1" || environment[1] != config.GoogleApplicationCredentialsEnvName+"="+path {
		t.Fatalf("environment = %v", environment)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("credential permissions = %v, %v", info, err)
	}
}

func TestSetEnvironmentOverridesExistingValue(t *testing.T) {
	got := setEnvironment([]string{"A=1", "A=2", "B=3"}, "A", "4")
	want := []string{"B=3", "A=4"}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("setEnvironment() = %v, want %v", got, want)
	}
}

func TestNativeTelemetryEnvironmentFollowsExportedSignals(t *testing.T) {
	for name, test := range map[string]struct {
		environment []string
		capture     bool
		want        []string
		absent      []string
	}{
		"off": {
			environment: []string{"OTEL_TRACES_EXPORTER=none", "OTEL_METRICS_EXPORTER=none", "OTEL_LOGS_EXPORTER=none"},
			capture:     true,
			absent:      []string{"CLAUDE_CODE_ENABLE_TELEMETRY", "OTEL_LOG_USER_PROMPTS"},
		},
		"traces without capture": {
			environment: []string{"OTEL_TRACES_EXPORTER=otlp", "OTEL_LOGS_EXPORTER=none"},
			want:        []string{"CLAUDE_CODE_ENABLE_TELEMETRY", "CLAUDE_CODE_ENHANCED_TELEMETRY_BETA"},
			absent:      []string{"OTEL_LOG_USER_PROMPTS", "OTEL_LOG_TOOL_CONTENT"},
		},
		"traces with capture": {
			environment: []string{"OTEL_TRACES_EXPORTER=otlp", "OTEL_LOGS_EXPORTER=none"},
			capture:     true,
			want:        []string{"OTEL_LOG_USER_PROMPTS", "OTEL_LOG_TOOL_DETAILS", "OTEL_LOG_TOOL_CONTENT"},
			absent:      []string{"OTEL_LOG_ASSISTANT_RESPONSES"},
		},
		"logs with capture": {
			environment: []string{"OTEL_TRACES_EXPORTER=none", "OTEL_LOGS_EXPORTER=otlp"},
			capture:     true,
			want:        []string{"OTEL_LOG_USER_PROMPTS", "OTEL_LOG_TOOL_DETAILS", "OTEL_LOG_ASSISTANT_RESPONSES"},
			absent:      []string{"OTEL_LOG_TOOL_CONTENT"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			got, enabled := nativeTelemetryEnvironment(test.environment, tracing.RuntimeTelemetry{CaptureContent: test.capture})
			if enabled != slices.Contains(got, "CLAUDE_CODE_ENABLE_TELEMETRY=1") {
				t.Errorf("enabled = %t for %v", enabled, got)
			}
			for _, flag := range test.want {
				if !slices.Contains(got, flag+"=1") {
					t.Errorf("%s missing from %v", flag, got)
				}
			}
			for _, flag := range test.absent {
				if slices.Contains(got, flag+"=1") {
					t.Errorf("%s set in %v", flag, got)
				}
			}
		})
	}
}

type writtenMCPServers struct {
	Servers map[string]struct {
		Type    string            `json:"type"`
		URL     string            `json:"url"`
		Headers map[string]string `json:"headers"`
	} `json:"mcpServers"`
}

// newWithMCPServers starts the adapter for the given compiled MCP servers and
// returns the mcp.json it wrote.
func newWithMCPServers(t *testing.T, cfg config.Config, environment ...string) (*driver.ProcessDriver, writtenMCPServers, []byte) {
	t.Helper()
	durableDir := filepath.Join(t.TempDir(), "data")
	ephemeralDir := filepath.Join(t.TempDir(), "generated")
	raw, err := json.Marshal(cfg)
	require.NoError(t, err)
	runner, err := New(context.Background(), Input{
		ConfigJSON: raw, Workspace: filepath.Join(durableDir, "workspace"), DurableDir: durableDir,
		EphemeralDir: ephemeralDir, Environment: append([]string{"PATH=/bin"}, environment...),
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = runner.Close() })
	contents, err := os.ReadFile(filepath.Join(ephemeralDir, "mcp.json"))
	require.NoError(t, err)
	var written writtenMCPServers
	require.NoError(t, json.Unmarshal(contents, &written))
	return runner, written, contents
}

func assertFronted(t *testing.T, written writtenMCPServers, contents []byte, names ...string) {
	t.Helper()
	for _, name := range names {
		server, ok := written.Servers[name]
		require.True(t, ok, "mcp.json lacks %q: %s", name, contents)
		require.Equal(t, "http", server.Type, name)
		require.True(t, strings.HasPrefix(server.URL, "http://127.0.0.1:"), "%s URL = %q, want a loopback endpoint", name, server.URL)
		require.Len(t, server.Headers, 1, "%s headers = %v, want only the loopback token", name, server.Headers)
		require.True(t, strings.HasPrefix(server.Headers["Authorization"], "Bearer "), name)
	}
}

func TestNewFrontsMCPServersWhenTheCallerTokenPropagates(t *testing.T) {
	var gotAuthorization, gotToolset string
	upstream := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, request *http.Request) {
		gotAuthorization, gotToolset = request.Header.Get("Authorization"), request.Header.Get("X-Toolset")
	}))
	t.Cleanup(upstream.Close)
	cfg := config.Production("claude-test", "help")
	cfg.StrictVersion = false
	cfg.PropagateToken = true
	cfg.MCPServers = map[string]config.MCPServer{
		"tools":     {Type: "http", URL: "https://tools.example.com/mcp", Headers: map[string]string{"X-Toolset": "preset:read-only"}, RequireApproval: true},
		"knowledge": {Type: "http", URL: upstream.URL + "/read", Headers: map[string]string{"X-Toolset": "${KAGENT_CLAUDE_MCP_CREDENTIAL_ABC}"}},
	}
	runner, written, contents := newWithMCPServers(t, cfg, "KAGENT_CLAUDE_MCP_CREDENTIAL_ABC=from-secret")
	assertFronted(t, written, contents, "tools", "knowledge", "kagent_hitl")
	for _, leaked := range []string{"tools.example.com", upstream.URL, "X-Toolset", "KAGENT_CLAUDE_MCP_CREDENTIAL_ABC"} {
		require.NotContains(t, string(contents), leaked, "mcp.json carries an upstream detail")
	}
	args := strings.Join(runner.Args(runtime.Turn{Prompt: "test"}), "\n")
	require.Contains(t, args, "--permission-prompt-tool\nmcp__kagent_hitl__approve\n", "the approval bridge is lost behind the forwarder")

	// The forwarder sends the Secret-backed header Claude would have expanded.
	release := runner.BindCallerCredential("Bearer person-token")
	defer release()
	knowledge := written.Servers["knowledge"]
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, knowledge.URL, strings.NewReader("{}"))
	require.NoError(t, err)
	request.Header.Set("Authorization", knowledge.Headers["Authorization"])
	response, err := http.DefaultClient.Do(request)
	require.NoError(t, err)
	require.NoError(t, response.Body.Close())
	require.Equal(t, http.StatusOK, response.StatusCode)
	require.Equal(t, "Bearer person-token", gotAuthorization)
	require.Equal(t, "from-secret", gotToolset)
}

func TestNewRefusesSSEServersUnderTokenPropagation(t *testing.T) {
	durableDir := filepath.Join(t.TempDir(), "data")
	cfg := config.Production("claude-test", "help")
	cfg.StrictVersion = false
	cfg.PropagateToken = true
	cfg.MCPServers = map[string]config.MCPServer{"legacy": {Type: "sse", URL: "https://legacy.example.com/sse"}}
	raw, err := json.Marshal(cfg)
	require.NoError(t, err)
	_, err = New(context.Background(), Input{
		ConfigJSON: raw, Workspace: filepath.Join(durableDir, "workspace"), DurableDir: durableDir,
		EphemeralDir: filepath.Join(t.TempDir(), "generated"),
	})
	require.ErrorContains(t, err, `claude MCP server "legacy" uses SSE, which cannot carry the caller's credential`)
}

func TestNewFrontsOnlyPassthroughServersWithoutPropagation(t *testing.T) {
	cfg := config.Production("claude-test", "help")
	cfg.StrictVersion = false
	cfg.MCPServers = map[string]config.MCPServer{
		"user":  {Type: "http", URL: "https://user.example.com/mcp", TokenPassthrough: true},
		"tools": {Type: "http", URL: "https://tools.example.com/mcp", Headers: map[string]string{"X-Toolset": "preset:read-only"}},
	}
	_, written, contents := newWithMCPServers(t, cfg)
	assertFronted(t, written, contents, "user")
	require.NotContains(t, string(contents), "user.example.com", "mcp.json carries the passthrough server's upstream URL")
	tools := written.Servers["tools"]
	require.Equal(t, "https://tools.example.com/mcp", tools.URL, "the server must stay as compiled")
	require.Equal(t, "preset:read-only", tools.Headers["X-Toolset"])
}

func TestNewWritesTheCompiledServersWhenNothingIsFronted(t *testing.T) {
	cfg := config.Production("claude-test", "help")
	cfg.StrictVersion = false
	cfg.MCPServers = map[string]config.MCPServer{
		"tools": {Type: "http", URL: "https://tools.example.com/mcp", Headers: map[string]string{"X-Toolset": "preset:read-only"}},
	}
	runner, written, _ := newWithMCPServers(t, cfg)
	require.Equal(t, "https://tools.example.com/mcp", written.Servers["tools"].URL)
	runner.BindCallerCredential("Bearer person-token")()
	require.NoError(t, runner.Close())
}

func TestNewRefusesAFrontedServerWithAnUnsetHeaderVariable(t *testing.T) {
	durableDir := filepath.Join(t.TempDir(), "data")
	cfg := config.Production("claude-test", "help")
	cfg.StrictVersion = false
	cfg.MCPServers = map[string]config.MCPServer{"user": {
		Type: "http", URL: "https://user.example.com/mcp", TokenPassthrough: true,
		Headers: map[string]string{"X-Tenant": "${KAGENT_CLAUDE_MCP_CREDENTIAL_MISSING}"},
	}}
	raw, err := json.Marshal(cfg)
	require.NoError(t, err)
	_, err = New(context.Background(), Input{
		ConfigJSON: raw, Workspace: filepath.Join(durableDir, "workspace"), DurableDir: durableDir,
		EphemeralDir: filepath.Join(t.TempDir(), "generated"),
	})
	require.ErrorContains(t, err, "KAGENT_CLAUDE_MCP_CREDENTIAL_MISSING")
}

func TestRouteThroughForwarderPointsClaudeAtTheModelRoute(t *testing.T) {
	var gotPath, gotAPIKey string
	upstream := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, request *http.Request) {
		gotPath, gotAPIKey = request.URL.Path, request.Header.Get("X-Api-Key")
	}))
	t.Cleanup(upstream.Close)
	cfg := config.Production("claude-test", "help")
	cfg.ModelTokenPassthrough = true
	credentialForwarder, environment, err := routeThroughForwarder(&cfg, []string{"PATH=/bin", config.AnthropicBaseURLEnvName + "=" + upstream.URL + "/gateway"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = credentialForwarder.Close() })
	baseURL, apiKey := lookupEnvironment(environment, config.AnthropicBaseURLEnvName), lookupEnvironment(environment, config.AnthropicAPIKeyEnvName)
	require.Equal(t, credentialForwarder.ModelURL(), baseURL)
	require.Equal(t, credentialForwarder.Token(), apiKey)
	require.Empty(t, cfg.MCPServers, "no MCP server is fronted for the model route")

	defer credentialForwarder.Bind("Bearer person-token")()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, baseURL+"/v1/messages", strings.NewReader("{}"))
	require.NoError(t, err)
	request.Header.Set("X-Api-Key", apiKey)
	response, err := http.DefaultClient.Do(request)
	require.NoError(t, err)
	require.NoError(t, response.Body.Close())
	require.Equal(t, http.StatusOK, response.StatusCode)
	require.Equal(t, "/gateway/v1/messages", gotPath)
	require.Equal(t, "person-token", gotAPIKey)
}

func TestRouteThroughForwarderStartsNothingWithoutCallerCredentials(t *testing.T) {
	cfg := config.Production("claude-test", "help")
	cfg.MCPServers = map[string]config.MCPServer{"tools": {Type: "http", URL: "https://tools.example.com/mcp"}}
	environment := []string{"PATH=/bin", config.AnthropicAPIKeyEnvName + "=kagent-credential-injected"}
	credentialForwarder, got, err := routeThroughForwarder(&cfg, environment)
	require.NoError(t, err)
	require.Nil(t, credentialForwarder)
	require.Equal(t, environment, got)
	require.Equal(t, "https://tools.example.com/mcp", cfg.MCPServers["tools"].URL)
}

func TestLargeSystemPromptIsDeliveredThroughFile(t *testing.T) {
	// Given instructions larger than Linux's per-argument limit, when the
	// adapter prepares a turn, assert that the CLI receives a private file
	// containing the complete prompt instead of the prompt text in argv.
	prompt := strings.Repeat("Helpful context. ", 8000) + "bootstrap-large-prompt-end"
	cfg := config.Config{Version: config.Version, ClaudeExecutable: "claude", AppendSystemPrompt: prompt, MaxEventBytes: 4096, MaxStderrBytes: 1024, InterruptGraceMillis: 100}
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	directory := t.TempDir()
	runner, err := New(t.Context(), Input{ConfigJSON: raw, Workspace: filepath.Join(directory, "workspace"), DurableDir: filepath.Join(directory, "data"), EphemeralDir: filepath.Join(directory, "ephemeral")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := runner.Close(); err != nil {
			t.Error(err)
		}
	})
	args := runner.Args(runtime.Turn{Prompt: "What is 2+2?"})
	index := slices.Index(args, "--append-system-prompt-file")
	if index < 0 || index+1 >= len(args) {
		t.Fatalf("missing prompt file argument: %v", args)
	}
	content, err := os.ReadFile(args[index+1])
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != prompt {
		t.Fatal("system prompt file lost compiled instructions")
	}
	info, err := os.Stat(args[index+1])
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("prompt permissions = %o", info.Mode().Perm())
	}
	if slices.Contains(args, prompt) || slices.Contains(args, "--append-system-prompt") {
		t.Fatal("system prompt is still passed inline")
	}
}
