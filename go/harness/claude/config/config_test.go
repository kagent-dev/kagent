package config

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/kagent-dev/kagent/go/api/agentplugin"
	"github.com/kagent-dev/kagent/go/pkg/tracing"
)

func TestOwnsEnvironment(t *testing.T) {
	for _, name := range []string{
		AnthropicAPIKeyEnvName,
		ClaudeConfigDirEnvName,
		AdditionalInstructionsEnvName,
		MaxRetriesEnvName,
		"CLAUDE_CODE_ENHANCED_TELEMETRY_BETA",
		"OTEL_TRACES_EXPORTER",
		"OTEL_LOG_RAW_API_BODIES",
		"TRACEPARENT",
		MCPCredentialEnvPrefix + "ABC123",
	} {
		if !OwnsEnvironment(name) {
			t.Errorf("OwnsEnvironment(%q) = false", name)
		}
	}
	if OwnsEnvironment("USER_DEFINED") {
		t.Fatal("OwnsEnvironment accepted a user-defined name")
	}
	for _, name := range []string{"OTEL_TRACES_EXPORT_INTERVAL", "OTEL_RESOURCE_ATTRIBUTES"} {
		if OwnsEnvironment(name) {
			t.Errorf("OwnsEnvironment(%q) = true", name)
		}
	}
}

func TestProductionRoundTrip(t *testing.T) {
	cfg := Production("claude-test", "help")
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	if cfg.ExpectedClaudeVersion != PinnedClaudeVersion || cfg.Model != "claude-test" || cfg.AppendSystemPrompt != "help" {
		t.Errorf("production config = %#v", cfg)
	}
}

func TestMCPConfigJSONAndSkillsRoundTrip(t *testing.T) {
	cfg := Production("claude-test", "help")
	cfg.SkillResources = &agentplugin.Resources{Skills: []agentplugin.Skill{{
		Name: "review", Source: agentplugin.Source{Git: &agentplugin.GitSource{URL: "https://example.com/repo", Commit: strings.Repeat("a", 40)}},
	}}}
	cfg.MCPServers = map[string]MCPServer{"tools": {
		Type: "http", URL: "https://mcp.example.com/mcp", Headers: map[string]string{"Authorization": "Bearer ${TOKEN}"}, RequireApproval: true,
	}}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	raw, err := cfg.MCPConfigJSON()
	if err != nil {
		t.Fatal(err)
	}
	want := `{"mcpServers":{"tools":{"type":"http","url":"https://mcp.example.com/mcp","headers":{"Authorization":"Bearer ${TOKEN}"}}}}`
	if string(raw) != want {
		t.Fatalf("MCPConfigJSON() = %s, want %s", raw, want)
	}
}

func TestAgentsJSON(t *testing.T) {
	cfg := Production("claude-test", "help")
	cfg.Agents = map[string]Agent{
		"reviewer": {
			Description: "Reviews changes", Prompt: "Review carefully", Model: "claude-child",
		},
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	raw, err := cfg.AgentsJSON()
	if err != nil {
		t.Fatal(err)
	}
	want := `{"reviewer":{"description":"Reviews changes","prompt":"Review carefully","model":"claude-child"}}`
	if raw != want {
		t.Fatalf("AgentsJSON() = %s, want %s", raw, want)
	}
	parsed, err := Parse([]byte(`{"version":5,"claude_executable":"claude","expected_claude_version":"2.1.285","strict_version":true,"agents":` + raw + `,"max_event_bytes":100,"max_stderr_bytes":100,"interrupt_grace_millis":100}`))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(parsed.Agents, cfg.Agents) {
		t.Fatalf("parsed agents = %#v, want %#v", parsed.Agents, cfg.Agents)
	}
}

func TestConfigRejectsInvalidAgents(t *testing.T) {
	tests := []map[string]Agent{
		{"": {Description: "description", Prompt: "prompt"}},
		{"not valid": {Description: "description", Prompt: "prompt"}},
		{"reviewer": {Prompt: "prompt"}},
	}
	for _, agents := range tests {
		cfg := Production("claude-test", "help")
		cfg.Agents = agents
		if err := cfg.Validate(); err == nil {
			t.Fatalf("Validate() accepted agents %#v", agents)
		}
	}
}

func TestParseValidates(t *testing.T) {
	contents := `{"version":5,"claude_executable":"claude","expected_claude_version":"2.1.285","strict_version":true,"model":"claude-test","append_system_prompt":"help","max_event_bytes":100,"max_stderr_bytes":100,"interrupt_grace_millis":100}`
	cfg, err := Parse([]byte(contents))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Model != "claude-test" || cfg.AppendSystemPrompt != "help" {
		t.Errorf("parsed config = %#v", cfg)
	}
}

func TestConfigRejectsUnknownFields(t *testing.T) {
	if _, err := Parse([]byte(`{"version":5,"surprise":true}`)); err == nil {
		t.Fatal("Parse() accepted an unknown field")
	}
}

func TestConfigRejectsTrailingValue(t *testing.T) {
	if _, err := Parse([]byte(`{} {}`)); err == nil {
		t.Fatal("Parse() accepted a trailing JSON value")
	}
}

func TestConfigRejectsMissingLimits(t *testing.T) {
	_, err := Parse([]byte(`{"version":5,"claude_executable":"claude"}`))
	if err == nil || !strings.Contains(err.Error(), "limits must be positive") {
		t.Fatalf("Parse() error = %v", err)
	}
}

func TestConfigValidatesRuntimeTelemetry(t *testing.T) {
	base := Production("claude-sonnet-4-5", "help")
	for _, test := range []struct {
		name      string
		telemetry tracing.RuntimeTelemetry
		wantError bool
	}{
		{name: "absent"},
		{name: "claude identity", telemetry: tracing.RuntimeTelemetry{
			Runtime: tracing.RuntimeClaude, AgentName: "assistant-claude", AgentNamespace: "kagent",
		}},
		{name: "another runtime", telemetry: tracing.RuntimeTelemetry{Runtime: tracing.RuntimeCodex}, wantError: true},
		{name: "capture above the ceiling", telemetry: tracing.RuntimeTelemetry{
			Runtime: tracing.RuntimeClaude, CaptureContent: true, MaxCaptureBytes: tracing.MaxCaptureBytes + 1,
		}, wantError: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			config := base
			config.RuntimeTelemetry = test.telemetry
			if err := config.Validate(); (err != nil) != test.wantError {
				t.Fatalf("Validate() error = %v, wantError = %v", err, test.wantError)
			}
		})
	}
}

// A configuration without the telemetry section stays readable, which keeps
// standalone harness validation working.
func TestParseAcceptsConfigWithoutRuntimeTelemetry(t *testing.T) {
	config, err := Parse([]byte(`{"version":5,"claude_executable":"claude","expected_claude_version":"2.1.285","strict_version":true,"max_event_bytes":100,"max_stderr_bytes":100,"interrupt_grace_millis":100}`))
	if err != nil {
		t.Fatal(err)
	}
	if config.RuntimeTelemetry != (tracing.RuntimeTelemetry{}) {
		t.Fatalf("runtime telemetry = %#v, want the zero value", config.RuntimeTelemetry)
	}
	if config.RuntimeTelemetry.CaptureLimit() != 0 {
		t.Fatal("capture is enabled without a telemetry section")
	}
}

func TestConfigIdleTimeout(t *testing.T) {
	base := Production("claude-test", "help")
	for _, scenario := range []struct {
		name   string
		millis int64
		want   time.Duration
	}{
		{name: "Given a disabled idle timeout, when the config is parsed, assert that it is omitted and disabled", millis: 0, want: 0},
		{name: "Given the minimum idle timeout, when the config is parsed, assert that it is accepted", millis: 1000, want: time.Second},
		{name: "Given a five minute idle timeout, when the config is parsed, assert that it is accepted", millis: 300000, want: 5 * time.Minute},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			cfg := base
			cfg.IdleTimeoutMillis = scenario.millis
			raw, err := json.Marshal(cfg)
			if err != nil {
				t.Fatal(err)
			}
			if serialized := strings.Contains(string(raw), "idle_timeout_millis"); serialized != (scenario.want > 0) {
				t.Fatalf("idle timeout serialized = %v, want %v: %s", serialized, scenario.want > 0, raw)
			}
			parsed, err := Parse(raw)
			if err != nil {
				t.Fatal(err)
			}
			if got := parsed.IdleTimeout(); got != scenario.want {
				t.Fatalf("IdleTimeout() = %v, want %v", got, scenario.want)
			}
		})
	}
	for _, scenario := range []struct {
		name   string
		millis int64
	}{
		{name: "Given a negative idle timeout, when the config is parsed, assert that it is rejected", millis: -1},
		{name: "Given an idle timeout under one second, when the config is parsed, assert that it is rejected", millis: 999},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			cfg := base
			cfg.IdleTimeoutMillis = scenario.millis
			raw, err := json.Marshal(cfg)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := Parse(raw); err == nil || !strings.Contains(err.Error(), "idle_timeout_millis") {
				t.Fatalf("Parse() error = %v, want idle_timeout_millis rejection", err)
			}
		})
	}
}
