package config

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/kagent-dev/kagent/go/pkg/tracing"
)

func TestProductionRoundTrip(t *testing.T) {
	cfg := Production("gpt-5.2-codex", "work carefully")
	cfg.Provider = Provider{Name: "openai", BaseURL: "https://gateway.example.com/v1"}
	cfg.Agents = map[string]Agent{"reviewer": {Description: "Reviews", Instruction: "Review", Model: "gpt-5.2-codex"}}
	cfg.MCPServers = map[string]MCPServer{"tools": {URL: "https://mcp.example.com/mcp", EnabledTools: []string{"read"}}}
	cfg.Telemetry = &Telemetry{
		CaptureContent: true,
		Traces:         &OTLPExporter{Endpoint: "http://collector:4317", Protocol: "grpc"},
		Logs:           &OTLPExporter{Endpoint: "http://logs:4318/v1/logs", Protocol: "http/protobuf"},
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.ExpectedCodexVersion != PinnedCodexVersion || parsed.Provider.Name != "openai" || parsed.Telemetry == nil || parsed.Telemetry.Traces.Protocol != "grpc" || parsed.Telemetry.Logs.Protocol != "http/protobuf" {
		t.Fatalf("parsed config = %#v", parsed)
	}
}

func TestParseRejectsUnsafeConfiguration(t *testing.T) {
	base := Production("model", "instruction")
	base.Provider = Provider{Name: "openai"}
	tests := []struct {
		name   string
		mutate func(*Config)
		want   string
	}{
		{"version", func(c *Config) { c.Version++ }, "unsupported config version"},
		{"provider", func(c *Config) { c.Provider.Name = "other" }, "unsupported Codex provider"},
		{"URL", func(c *Config) { c.Provider.BaseURL = "https://user:pass@example.com" }, "invalid provider base URL"},
		{"agent name", func(c *Config) {
			c.Agents = map[string]Agent{"../bad": {Description: "x", Instruction: "x", Model: "x"}}
		}, "agent name"},
		{"duplicate tool", func(c *Config) {
			c.MCPServers = map[string]MCPServer{"mcp": {URL: "https://example.com", EnabledTools: []string{"x", "x"}}}
		}, "duplicate enabled tool"},
		{"empty telemetry", func(c *Config) { c.Telemetry = &Telemetry{} }, "telemetry requires at least one exporter"},
		{"telemetry endpoint", func(c *Config) {
			c.Telemetry = &Telemetry{Traces: &OTLPExporter{Endpoint: "collector:4317", Protocol: "grpc"}}
		}, "invalid telemetry trace endpoint"},
		{"telemetry protocol", func(c *Config) {
			c.Telemetry = &Telemetry{Logs: &OTLPExporter{Endpoint: "http://collector:4317", Protocol: "zipkin"}}
		}, "unsupported telemetry log protocol"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			cfg := base
			test.mutate(&cfg)
			raw, err := json.Marshal(cfg)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := Parse(raw); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("Parse() error = %v, want %q", err, test.want)
			}
		})
	}
	if _, err := Parse([]byte(`{"version":1,"unknown":true}`)); err == nil {
		t.Fatal("Parse() accepted an unknown field")
	}
}

func TestConfigValidatesRuntimeTelemetry(t *testing.T) {
	base := Production("gpt-5.2-codex", "help")
	base.Provider = Provider{Name: "openai"}
	for _, test := range []struct {
		name      string
		telemetry tracing.RuntimeTelemetry
		wantError bool
	}{
		{name: "absent"},
		{name: "codex identity", telemetry: tracing.RuntimeTelemetry{
			Runtime: tracing.RuntimeCodex, AgentName: "assistant-codex", AgentNamespace: "kagent",
		}},
		{name: "another runtime", telemetry: tracing.RuntimeTelemetry{Runtime: tracing.RuntimeClaude}, wantError: true},
		{name: "capture above the ceiling", telemetry: tracing.RuntimeTelemetry{
			Runtime: tracing.RuntimeCodex, CaptureContent: true, MaxCaptureBytes: tracing.MaxCaptureBytes + 1,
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

func TestConfigIdleTimeout(t *testing.T) {
	base := Production("gpt-5.2-codex", "help")
	base.Provider = Provider{Name: "openai"}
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
