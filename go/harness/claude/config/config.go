// Package config defines the versioned, non-secret Claude Harness runtime
// configuration shared by its compiler and Actor entrypoint.
package config

import (
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"

	"github.com/kagent-dev/kagent/go/api/agentplugin"
	configv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/config/v1"
	"github.com/kagent-dev/kagent/go/core/pkg/env"
	"github.com/kagent-dev/kagent/go/pkg/tracing"
	"github.com/kagent-dev/kagent/go/pkg/workspace"
)

var agentNamePattern = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

const (
	Version = 5
	// PinnedClaudeVersion is the Claude Code release the image installs. A bump
	// must recheck the telemetry gate in the driver.
	PinnedClaudeVersion                 = "2.1.285"
	ClaudeConfigDirEnvName              = "CLAUDE_CONFIG_DIR"
	AdditionalInstructionsEnvName       = "CLAUDE_CODE_ADDITIONAL_DIRECTORIES_CLAUDE_MD"
	DisableUpdatesEnvName               = "DISABLE_UPDATES"
	MaxRetriesEnvName                   = "CLAUDE_CODE_MAX_RETRIES"
	GoogleApplicationCredentialsEnvName = "GOOGLE_APPLICATION_CREDENTIALS"
	GoogleCredentialsJSONEnvName        = "KAGENT_CLAUDE_GOOGLE_CREDENTIALS_JSON"
	UseBedrockEnvName                   = "CLAUDE_CODE_USE_BEDROCK"
	UseVertexEnvName                    = "CLAUDE_CODE_USE_VERTEX"
	AWSRegionEnvName                    = "AWS_REGION"
	AWSAccessKeyEnvName                 = "AWS_ACCESS_KEY_ID"
	AWSSecretKeyEnvName                 = "AWS_SECRET_ACCESS_KEY"
	AWSSessionTokenEnvName              = "AWS_SESSION_TOKEN"
	AWSBedrockTokenEnvName              = "AWS_BEARER_TOKEN_BEDROCK"
	AnthropicAPIKeyEnvName              = "ANTHROPIC_API_KEY"
	AnthropicBaseURLEnvName             = "ANTHROPIC_BASE_URL"
	VertexProjectEnvName                = "ANTHROPIC_VERTEX_PROJECT_ID"
	VertexRegionEnvName                 = "CLOUD_ML_REGION"
	SandboxEnvName                      = "IS_SANDBOX"
	MCPCredentialEnvPrefix              = "KAGENT_CLAUDE_MCP_CREDENTIAL_"
)

// OwnsEnvironment reports whether the compiler or adapter reserves name for
// Claude runtime configuration. Harness authors cannot override these values.
func OwnsEnvironment(name string) bool {
	if strings.HasPrefix(name, MCPCredentialEnvPrefix) {
		return true
	}
	switch name {
	case ClaudeConfigDirEnvName, AdditionalInstructionsEnvName, DisableUpdatesEnvName, MaxRetriesEnvName, GoogleApplicationCredentialsEnvName,
		GoogleCredentialsJSONEnvName, UseBedrockEnvName, UseVertexEnvName, AWSRegionEnvName,
		AWSAccessKeyEnvName, AWSSecretKeyEnvName, AWSSessionTokenEnvName, AWSBedrockTokenEnvName,
		AnthropicAPIKeyEnvName, AnthropicBaseURLEnvName, VertexProjectEnvName, VertexRegionEnvName,
		SandboxEnvName, "CLAUDE_CODE_ENABLE_TELEMETRY",
		"CLAUDE_CODE_ENHANCED_TELEMETRY_BETA", env.OTELTraces.Exporter.Name(), env.OTELMetrics.Exporter.Name(),
		env.OTELLogs.Exporter.Name(), env.OTELLogUserPrompts.Name(), env.OTELLogToolDetails.Name(), env.OTELLogToolContent.Name(),
		env.OTELLogAssistantResponses.Name(), env.OTELLogRawAPIBodies.Name(), "TRACEPARENT", "TRACESTATE",
		env.OTELExporterPrometheusHost.Name(), env.OTELExporterPrometheusPort.Name():
		return true
	default:
		return false
	}
}

type Config struct {
	Workspace             *configv1.GitWorkspaceConfig `json:"workspace,omitempty"`
	MaxContentLength      *int64                       `json:"max_content_length,omitempty"`
	ControlPlaneURL       string                       `json:"control_plane_url"`
	LogLevel              string                       `json:"log_level,omitempty"`
	Version               int                          `json:"version"`
	ClaudeExecutable      string                       `json:"claude_executable"`
	ExpectedClaudeVersion string                       `json:"expected_claude_version"`
	StrictVersion         bool                         `json:"strict_version"`
	Model                 string                       `json:"model,omitempty"`
	AppendSystemPrompt    string                       `json:"append_system_prompt,omitempty"`
	Agents                map[string]Agent             `json:"agents,omitempty"`
	SkillResources        *agentplugin.Resources       `json:"skill_resources,omitempty"`
	MCPServers            map[string]MCPServer         `json:"mcp_servers,omitempty"`
	// PropagateToken forwards the caller's credential of each A2A turn on
	// every MCP call, the runtime defaults' token propagation switch the Go
	// ADK also follows.
	PropagateToken bool `json:"propagate_token,omitempty"`
	// ModelTokenPassthrough sends the caller's bearer token of each A2A turn
	// as the Anthropic API key, the ModelConfig tokenPassthrough the Go ADK
	// also follows.
	ModelTokenPassthrough bool `json:"model_token_passthrough,omitempty"`
	// RuntimeTelemetry carries the compiler-owned span identity and content
	// capture policy. It is absent for standalone runs, which fall back to the
	// environment for service identity and leave capture disabled.
	RuntimeTelemetry     tracing.RuntimeTelemetry `json:"runtime_telemetry,omitzero"`
	MaxEventBytes        int                      `json:"max_event_bytes"`
	MaxStderrBytes       int                      `json:"max_stderr_bytes"`
	InterruptGraceMillis int                      `json:"interrupt_grace_millis"`
}

// MCPServer is one compiler-owned direct remote server. Claude's strict MCP
// file is generated by the adapter; no project or user MCP configuration is
// inherited.
type MCPServer struct {
	Type            string            `json:"type"`
	URL             string            `json:"url"`
	Headers         map[string]string `json:"headers,omitempty"`
	RequireApproval bool              `json:"require_approval,omitempty"`
	// TokenPassthrough sends the caller's credential of the turn, and nothing
	// else, as the server's Authorization; a turn without one cannot call it.
	TokenPassthrough bool `json:"token_passthrough,omitempty"`
}

// Agent is one compiler-owned local Claude subagent passed through --agents.
// Permission mode, hooks, memory, isolation, and inline MCP are deliberately
// omitted from the supported contract.
type Agent struct {
	Description string `json:"description"`
	Prompt      string `json:"prompt"`
	Model       string `json:"model,omitempty"`
}

// Bounds the memory one stream-json line can take. Tool results carrying
// images run to a few megabytes.
const maxEventBytes = 16 << 20

func Production(model, instruction string) Config {
	return Config{
		Version: Version, ClaudeExecutable: "claude",
		ExpectedClaudeVersion: PinnedClaudeVersion, StrictVersion: true,
		Model: model, AppendSystemPrompt: instruction,
		MaxEventBytes: maxEventBytes, MaxStderrBytes: 64 << 10,
		InterruptGraceMillis: 2000,
	}
}

// Parse ignores unknown fields so a newer controller can add configuration
// that this image predates; known fields are still validated.
func Parse(b []byte) (Config, error) {
	cfg, err := decode(b)
	if err != nil {
		return Config{}, err
	}
	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

func decode(b []byte) (Config, error) {
	var cfg Config
	dec := json.NewDecoder(strings.NewReader(string(b)))
	if err := dec.Decode(&cfg); err != nil {
		return Config{}, fmt.Errorf("decode config: %w", err)
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return Config{}, fmt.Errorf("decode config: trailing JSON value")
	}
	return cfg, nil
}

func (c Config) Validate() error {
	if err := workspace.Validate(c.Workspace); err != nil {
		return err
	}
	if c.MaxContentLength != nil && *c.MaxContentLength < 0 {
		return fmt.Errorf("max_content_length must be nonnegative")
	}
	switch c.LogLevel {
	case "", "debug", "info", "warn", "error":
	default:
		return fmt.Errorf("log_level must be debug, info, warn, or error")
	}
	if c.Version != Version {
		return fmt.Errorf("unsupported config version %d (want %d)", c.Version, Version)
	}
	if strings.TrimSpace(c.ClaudeExecutable) == "" {
		return fmt.Errorf("claude_executable is required")
	}
	if c.StrictVersion && strings.TrimSpace(c.ExpectedClaudeVersion) == "" {
		return fmt.Errorf("expected_claude_version is required when strict_version is enabled")
	}
	if c.MaxEventBytes <= 0 || c.MaxStderrBytes <= 0 || c.InterruptGraceMillis <= 0 {
		return fmt.Errorf("event, stderr, and interrupt grace limits must be positive")
	}
	if err := c.RuntimeTelemetry.Validate(); err != nil {
		return err
	}
	if runtime := c.RuntimeTelemetry.Runtime; runtime != "" && runtime != tracing.RuntimeClaude {
		return fmt.Errorf("claude runtime telemetry names runtime %q", runtime)
	}
	for name, agent := range c.Agents {
		if !agentNamePattern.MatchString(name) {
			return fmt.Errorf("claude agent name %q must contain only letters, numbers, underscores, or hyphens", name)
		}
		if strings.TrimSpace(agent.Description) == "" || strings.TrimSpace(agent.Prompt) == "" {
			return fmt.Errorf("claude agent %q requires a non-empty description and prompt", name)
		}
	}
	for name, server := range c.MCPServers {
		if !agentNamePattern.MatchString(name) {
			return fmt.Errorf("claude MCP server name %q must contain only letters, numbers, underscores, or hyphens", name)
		}
		if server.Type != "http" && server.Type != "sse" {
			return fmt.Errorf("claude MCP server %q has unsupported transport %q", name, server.Type)
		}
		// The harness forwards the caller's credential through a loopback
		// endpoint, and an SSE server announces its message endpoint from the
		// upstream host, which that endpoint does not rewrite.
		if server.Type == "sse" && (c.PropagateToken || server.TokenPassthrough) {
			return fmt.Errorf("claude MCP server %q uses SSE, which cannot carry the caller's credential; use streamable HTTP, or turn off token propagation and tokenPassthrough", name)
		}
		if strings.TrimSpace(server.URL) == "" {
			return fmt.Errorf("claude MCP server %q URL is required", name)
		}
		for header, value := range server.Headers {
			if strings.TrimSpace(header) == "" || strings.TrimSpace(value) == "" {
				return fmt.Errorf("claude MCP server %q headers require non-empty names and values", name)
			}
		}
	}
	return nil
}

func (c Config) AgentsJSON() (string, error) {
	if len(c.Agents) == 0 {
		return "", nil
	}
	raw, err := json.Marshal(c.Agents)
	if err != nil {
		return "", fmt.Errorf("encode Claude agents: %w", err)
	}
	return string(raw), nil
}

func (c Config) MCPConfigJSON() ([]byte, error) {
	if len(c.MCPServers) == 0 {
		return nil, nil
	}
	type nativeMCPServer struct {
		Type    string            `json:"type"`
		URL     string            `json:"url"`
		Headers map[string]string `json:"headers,omitempty"`
	}
	servers := make(map[string]nativeMCPServer, len(c.MCPServers))
	for name, server := range c.MCPServers {
		servers[name] = nativeMCPServer{Type: server.Type, URL: server.URL, Headers: server.Headers}
	}
	raw, err := json.Marshal(struct {
		Servers map[string]nativeMCPServer `json:"mcpServers"`
	}{Servers: servers})
	if err != nil {
		return nil, fmt.Errorf("encode Claude MCP configuration: %w", err)
	}
	return raw, nil
}

func (c Config) InterruptGrace() time.Duration {
	return time.Duration(c.InterruptGraceMillis) * time.Millisecond
}
