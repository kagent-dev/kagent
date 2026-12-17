// Package config defines the versioned, non-secret Codex Harness runtime
// configuration shared by its compiler and Actor entrypoint.
package config

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/kagent-dev/kagent/go/api/agentplugin"
	configv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/config/v1"
	"github.com/kagent-dev/kagent/go/pkg/tracing"
	"github.com/kagent-dev/kagent/go/pkg/workspace"
)

const (
	Version            = 3
	PinnedCodexVersion = "0.161.0"
)

var nativeNamePattern = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// Config is compiler-owned input to the native adapter. Credential values are
// supplied only through the process environment.
type Config struct {
	Workspace            *configv1.GitWorkspaceConfig `json:"workspace,omitempty"`
	MaxContentLength     *int64                       `json:"max_content_length,omitempty"`
	ControlPlaneURL      string                       `json:"control_plane_url"`
	LogLevel             string                       `json:"log_level,omitempty"`
	Version              int                          `json:"version"`
	CodexExecutable      string                       `json:"codex_executable"`
	ExpectedCodexVersion string                       `json:"expected_codex_version"`
	StrictVersion        bool                         `json:"strict_version"`
	Model                string                       `json:"model"`
	Provider             Provider                     `json:"provider"`
	DeveloperInstruction string                       `json:"developer_instruction,omitempty"`
	Agents               map[string]Agent             `json:"agents,omitempty"`
	SkillResources       *agentplugin.Resources       `json:"skill_resources,omitempty"`
	MCPServers           map[string]MCPServer         `json:"mcp_servers,omitempty"`
	// PropagateToken forwards the caller's credential of each A2A turn on
	// every MCP call, the runtime defaults' token propagation switch the Go
	// ADK also follows.
	PropagateToken bool       `json:"propagate_token,omitempty"`
	Telemetry      *Telemetry `json:"telemetry,omitempty"`
	// RuntimeTelemetry carries the compiler-owned span identity and content
	// capture policy for the Go wrapper. Telemetry above configures the native
	// Codex exporters, which are a separate producer.
	RuntimeTelemetry     tracing.RuntimeTelemetry `json:"runtime_telemetry,omitzero"`
	MaxFrameBytes        int                      `json:"max_frame_bytes"`
	MaxStderrBytes       int                      `json:"max_stderr_bytes"`
	InterruptGraceMillis int                      `json:"interrupt_grace_millis"`
}

// Telemetry contains the compiler-owned native signal exporter settings.
type Telemetry struct {
	CaptureContent bool          `json:"capture_content"`
	Traces         *OTLPExporter `json:"traces,omitempty"`
	Logs           *OTLPExporter `json:"logs,omitempty"`
}

// OTLPExporter identifies one native OTLP signal destination.
type OTLPExporter struct {
	Endpoint string `json:"endpoint"`
	Protocol string `json:"protocol"`
}

type Provider struct {
	Name    string `json:"name"`
	BaseURL string `json:"base_url,omitempty"`
	// TokenPassthrough sends the caller's bearer token of each A2A turn as
	// the API key, the ModelConfig tokenPassthrough the Go ADK also follows.
	TokenPassthrough bool `json:"token_passthrough,omitempty"`
}

type Agent struct {
	Description string `json:"description"`
	Instruction string `json:"instruction"`
	Model       string `json:"model"`
}

type MCPServer struct {
	URL             string            `json:"url"`
	Headers         map[string]string `json:"headers,omitempty"`
	EnabledTools    []string          `json:"enabled_tools,omitempty"`
	RequireApproval bool              `json:"require_approval,omitempty"`
	// TokenPassthrough sends the caller's credential of the turn, and nothing
	// else, as the server's Authorization; a turn without one cannot call it.
	TokenPassthrough bool `json:"token_passthrough,omitempty"`
}

// Bounds the memory one JSON-RPC frame can take. Frames carry a tool
// result's images as base64.
const maxFrameBytes = 16 << 20

func Production(model, instruction string) Config {
	return Config{
		Version: Version, CodexExecutable: "codex", ExpectedCodexVersion: PinnedCodexVersion,
		StrictVersion: true, Model: model, DeveloperInstruction: instruction,
		MaxFrameBytes: maxFrameBytes, MaxStderrBytes: 64 << 10, InterruptGraceMillis: 2000,
	}
}

// Parse ignores unknown fields so a newer controller can add configuration
// that this image predates; known fields are still validated.
func Parse(data []byte) (Config, error) {
	cfg, err := decode(data)
	if err != nil {
		return Config{}, err
	}
	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

func decode(data []byte) (Config, error) {
	var cfg Config
	decoder := json.NewDecoder(bytes.NewReader(data))
	if err := decoder.Decode(&cfg); err != nil {
		return Config{}, fmt.Errorf("decode config: %w", err)
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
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
	if strings.TrimSpace(c.CodexExecutable) == "" || strings.TrimSpace(c.Model) == "" || strings.TrimSpace(c.Provider.Name) == "" {
		return fmt.Errorf("codex executable, model, and provider are required")
	}
	if c.StrictVersion && strings.TrimSpace(c.ExpectedCodexVersion) == "" {
		return fmt.Errorf("expected_codex_version is required when strict_version is enabled")
	}
	if c.MaxFrameBytes <= 0 || c.MaxStderrBytes <= 0 || c.InterruptGraceMillis <= 0 {
		return fmt.Errorf("frame, stderr, and interrupt grace limits must be positive")
	}
	if c.Provider.Name != "openai" && c.Provider.Name != "amazon-bedrock" {
		return fmt.Errorf("unsupported Codex provider %q", c.Provider.Name)
	}
	if err := c.RuntimeTelemetry.Validate(); err != nil {
		return err
	}
	if runtime := c.RuntimeTelemetry.Runtime; runtime != "" && runtime != tracing.RuntimeCodex {
		return fmt.Errorf("codex runtime telemetry names runtime %q", runtime)
	}
	if c.Telemetry != nil {
		if c.Telemetry.Traces == nil && c.Telemetry.Logs == nil {
			return fmt.Errorf("telemetry requires at least one exporter")
		}
		if err := validateExporter("trace", c.Telemetry.Traces); err != nil {
			return err
		}
		if err := validateExporter("log", c.Telemetry.Logs); err != nil {
			return err
		}
	}
	if c.Provider.TokenPassthrough && c.Provider.Name != "openai" {
		return fmt.Errorf("token passthrough is supported only for the OpenAI provider")
	}
	if c.Provider.BaseURL != "" {
		if c.Provider.Name != "openai" {
			return fmt.Errorf("base URL is supported only for the OpenAI provider")
		}
		if err := validateURL(c.Provider.BaseURL); err != nil {
			return fmt.Errorf("invalid provider base URL: %w", err)
		}
	}
	for name, agent := range c.Agents {
		if !nativeNamePattern.MatchString(name) {
			return fmt.Errorf("codex agent name %q must contain only letters, numbers, underscores, or hyphens", name)
		}
		if strings.TrimSpace(agent.Description) == "" || strings.TrimSpace(agent.Instruction) == "" || strings.TrimSpace(agent.Model) == "" {
			return fmt.Errorf("codex agent %q requires description, instruction, and model", name)
		}
	}
	for name, server := range c.MCPServers {
		if !nativeNamePattern.MatchString(name) {
			return fmt.Errorf("codex MCP server name %q must contain only letters, numbers, underscores, or hyphens", name)
		}
		if err := validateURL(server.URL); err != nil {
			return fmt.Errorf("invalid Codex MCP server %q URL: %w", name, err)
		}
		seen := map[string]struct{}{}
		for _, tool := range server.EnabledTools {
			if strings.TrimSpace(tool) == "" {
				return fmt.Errorf("codex MCP server %q has an empty enabled tool", name)
			}
			if _, ok := seen[tool]; ok {
				return fmt.Errorf("codex MCP server %q has duplicate enabled tool %q", name, tool)
			}
			seen[tool] = struct{}{}
		}
	}
	return nil
}

func validateExporter(signal string, exporter *OTLPExporter) error {
	if exporter == nil {
		return nil
	}
	if err := validateURL(exporter.Endpoint); err != nil {
		return fmt.Errorf("invalid telemetry %s endpoint: %w", signal, err)
	}
	switch exporter.Protocol {
	case "grpc", "http/protobuf":
		return nil
	default:
		return fmt.Errorf("unsupported telemetry %s protocol %q", signal, exporter.Protocol)
	}
}

func validateURL(raw string) error {
	parsed, err := url.Parse(raw)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Hostname() == "" || parsed.User != nil || parsed.Fragment != "" {
		return fmt.Errorf("must be an absolute HTTP(S) URL without credentials or fragment")
	}
	return nil
}

func (c Config) InterruptGrace() time.Duration {
	return time.Duration(c.InterruptGraceMillis) * time.Millisecond
}
