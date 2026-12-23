package e2efixture

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/kagent-dev/mockllm"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kagent-dev/kagent/go/api/v1alpha3"
	"github.com/kagent-dev/kagent/go/core/internal/translator"
)

// Runtime is the model client a Harness runs, which selects the model fixture.
type Runtime string

const (
	// RuntimeKagent is the Go ADK, which calls OpenAI chat completions.
	RuntimeKagent Runtime = "kagent"
	// RuntimeClaude calls the Anthropic Messages API.
	RuntimeClaude Runtime = "claude"
	// RuntimeCodex calls the OpenAI Responses API.
	RuntimeCodex Runtime = "codex"
)

// MCPPrompt makes each MCP mock call add_numbers with 3 and 5.
const MCPPrompt = "Add 3 and 5 using the configured MCP server."

// MCPResult is in the final answer of each MCP mock.
const MCPResult = "result is 8"

// CreateModel creates a ModelConfig that runtime can call at modelURL, a mock
// URL that ends in /v1.
func CreateModel(t *testing.T, kube ctrlclient.Client, runtime Runtime, modelURL string, headers map[string]string) *v1alpha3.ModelConfig {
	t.Helper()
	if runtime != RuntimeKagent && len(headers) != 0 {
		t.Fatalf("%s does not support ModelConfig defaultHeaders", runtime)
	}
	switch runtime {
	case RuntimeKagent:
		return CreateOpenAIModel(t, kube, modelURL, headers)
	case RuntimeCodex:
		return CreateCodexModel(t, kube, modelURL)
	case RuntimeClaude:
		// Anthropic clients append /v1 themselves.
		return CreateClaudeModel(t, kube, strings.TrimSuffix(modelURL, "/v1"))
	default:
		t.Fatalf("no model fixture for runtime %q", runtime)
		return nil
	}
}

// CreateOpenAIModel creates a chat completions ModelConfig with the installed
// OpenAI key.
func CreateOpenAIModel(t *testing.T, kube ctrlclient.Client, modelURL string, headers map[string]string) *v1alpha3.ModelConfig {
	t.Helper()
	return createModel(t, kube, &v1alpha3.ModelConfig{
		ObjectMeta: metav1.ObjectMeta{GenerateName: "interaction-", Namespace: Namespace},
		Spec: v1alpha3.ModelConfigSpec{
			Provider: v1alpha3.ModelProviderOpenAI, Model: "gpt-4.1-mini",
			APIKeySecret: "kagent-openai", APIKeySecretKey: "OPENAI_API_KEY",
			OpenAI: &v1alpha3.OpenAIConfig{BaseURL: modelURL}, DefaultHeaders: headers,
		},
	})
}

// CreateClaudeModel creates an Anthropic ModelConfig with a mock key.
func CreateClaudeModel(t *testing.T, kube ctrlclient.Client, baseURL string) *v1alpha3.ModelConfig {
	t.Helper()
	secret := createKeySecret(t, kube, "claude-mock-", "ANTHROPIC_API_KEY")
	return createModel(t, kube, &v1alpha3.ModelConfig{
		ObjectMeta: metav1.ObjectMeta{GenerateName: "claude-mock-", Namespace: Namespace},
		Spec: v1alpha3.ModelConfigSpec{
			Provider:     v1alpha3.ModelProviderAnthropic,
			Model:        "claude-sonnet-4-5",
			APIKeySecret: secret, APIKeySecretKey: "ANTHROPIC_API_KEY",
			Anthropic: &v1alpha3.AnthropicConfig{BaseURL: baseURL},
		},
	})
}

// CreateCodexModel creates an OpenAI Responses ModelConfig with a mock key.
func CreateCodexModel(t *testing.T, kube ctrlclient.Client, baseURL string) *v1alpha3.ModelConfig {
	t.Helper()
	return CreateCodexResponsesModel(t, kube, baseURL, "gpt-5.2-codex", nil)
}

// CreateCodexResponsesModel creates an OpenAI Responses ModelConfig with a
// mock key, the given model, and an optional reasoning effort.
func CreateCodexResponsesModel(t *testing.T, kube ctrlclient.Client, baseURL, modelName string, effort *v1alpha3.OpenAIReasoningEffort) *v1alpha3.ModelConfig {
	t.Helper()
	secret := createKeySecret(t, kube, "codex-mock-", "OPENAI_API_KEY")
	responses := v1alpha3.OpenAIAPIFormatResponses
	return createModel(t, kube, &v1alpha3.ModelConfig{
		ObjectMeta: metav1.ObjectMeta{GenerateName: "codex-mock-", Namespace: Namespace},
		Spec: v1alpha3.ModelConfigSpec{
			Provider:     v1alpha3.ModelProviderOpenAI,
			Model:        modelName,
			APIKeySecret: secret, APIKeySecretKey: "OPENAI_API_KEY",
			OpenAI: &v1alpha3.OpenAIConfig{BaseURL: baseURL, APIFormat: &responses, ReasoningEffort: effort},
		},
	})
}

func createKeySecret(t *testing.T, kube ctrlclient.Client, prefix, key string) string {
	t.Helper()
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{GenerateName: prefix, Namespace: Namespace},
		Data:       map[string][]byte{key: []byte("mock-key")},
	}
	require.NoError(t, kube.Create(t.Context(), secret), "create mock key Secret")
	deleteOnCleanup(t, kube, secret)
	return secret.Name
}

func createModel(t *testing.T, kube ctrlclient.Client, model *v1alpha3.ModelConfig) *v1alpha3.ModelConfig {
	t.Helper()
	require.NoError(t, kube.Create(t.Context(), model), "create ModelConfig")
	deleteOnCleanup(t, kube, model)
	return model
}

func deleteOnCleanup(t *testing.T, kube ctrlclient.Client, object ctrlclient.Object) {
	t.Cleanup(func() {
		if err := kube.Delete(context.Background(), object); err != nil && !apierrors.IsNotFound(err) {
			t.Errorf("delete %T %s: %v", object, object.GetName(), err)
		}
	})
}

// StartMCPModelMock serves a mock LLM that answers MCPPrompt with one
// add_numbers call on the MCP server whose runtime name is serverName. It
// returns the model URL and the tool name that runtime reports. With
// repeatTurns, each turn of a Session gets its own response IDs, and the last
// result returns the turn of each model request so far. Without it, the last
// result is nil.
func StartMCPModelMock(t *testing.T, runtime Runtime, serverName string, repeatTurns bool) (string, string, func() []int) {
	t.Helper()
	var cfg mockllm.Config
	tool := "add_numbers"
	switch runtime {
	case RuntimeCodex:
		cfg, tool = codexMCPMock(t, CodexMCPToolNamespace(serverName)), serverName+".add_numbers"
	case RuntimeClaude:
		tool = "mcp__" + serverName + "__add_numbers"
		cfg = claudeMCPMock(t, tool)
	case RuntimeKagent:
		cfg = loadMock(t, "mocks/invoke_mcp_agent.json")
		// The shared fixture matches a lowercase prompt; match MCPPrompt exactly.
		require.NoError(t, json.Unmarshal([]byte(fmt.Sprintf(`{"role":"user","content":%q}`, MCPPrompt)), &cfg.OpenAI[0].Match.Message))
	default:
		t.Fatalf("no MCP model fixture for runtime %q", runtime)
	}
	baseURL := StartMockLLM(t, cfg)
	var turns func() []int
	if repeatTurns {
		baseURL, turns = startTurnProxy(t, baseURL, cfg, MCPPrompt)
	}
	if runtime == RuntimeClaude {
		// Anthropic clients append /v1 themselves.
		return ReachableServerURL(t, baseURL, ""), tool, turns
	}
	return ReachableModelURL(t, baseURL), tool, turns
}

// StartCodexMCPModelMock serves a Responses mock that searches toolNamespace
// for add_numbers and calls it.
func StartCodexMCPModelMock(t *testing.T, toolNamespace string) string {
	t.Helper()
	return ReachableModelURL(t, StartMockLLM(t, codexMCPMock(t, toolNamespace)))
}

// StartClaudeMCPModelMock serves a Messages mock that calls tool.
func StartClaudeMCPModelMock(t *testing.T, tool string) string {
	t.Helper()
	return ReachableServerURL(t, StartMockLLM(t, claudeMCPMock(t, tool)), "")
}

func codexMCPMock(t *testing.T, toolNamespace string) mockllm.Config {
	t.Helper()
	return loadMock(t, "mocks/invoke_codex_resources.json",
		"MCP_TOOL_NAMESPACE", toolNamespace, "MCP_TOOL_SEARCH_QUERY", toolNamespace+" add_numbers")
}

func claudeMCPMock(t *testing.T, tool string) mockllm.Config {
	t.Helper()
	return loadMock(t, "mocks/invoke_claude_resources.json", "MCP_TOOL_NAME", tool)
}

// loadMock reads a fixture from Mocks after replacing each old, new pair.
func loadMock(t *testing.T, fixture string, oldNew ...string) mockllm.Config {
	t.Helper()
	raw, err := Mocks.ReadFile(fixture)
	require.NoError(t, err)
	for i := 0; i+1 < len(oldNew); i += 2 {
		raw = bytes.ReplaceAll(raw, []byte(oldNew[i]), []byte(oldNew[i+1]))
	}
	var cfg mockllm.Config
	require.NoError(t, json.Unmarshal(raw, &cfg), "decode %s", fixture)
	return cfg
}

// CodexMCPToolNamespace returns the namespace Codex gives an MCP server's tools.
func CodexMCPToolNamespace(serverName string) string {
	return "mcp__" + strings.ReplaceAll(serverName, "-", "_")
}

// MCPAgent describes an Agent that calls add_numbers on one RemoteMCPServer.
type MCPAgent struct {
	Runtime Runtime
	// Harness names the Harness that runs the Agent.
	Harness string
	// Server is created by CreateMCPAgent.
	Server          *v1alpha3.RemoteMCPServer
	RequireApproval bool
	Labels          map[string]string
	// RepeatTurns gives each turn of a Session its own mock response IDs, for
	// Sessions with more than one turn.
	RepeatTurns bool
}

// CreatedMCPAgent is an Agent that CreateMCPAgent created.
type CreatedMCPAgent struct {
	// Name names the Agent and its AgentTemplate.
	Name string
	// Tool is the tool name the runtime reports.
	Tool string
	// Turns returns the turn of each model request so far: the number of times
	// MCPPrompt appears in the request. It is nil unless RepeatTurns is set.
	Turns func() []int
}

// CreateMCPAgent creates the RemoteMCPServer, a mock model, an AgentTemplate
// and a ready Agent of the same name.
func CreateMCPAgent(t *testing.T, kube ctrlclient.Client, agent MCPAgent) CreatedMCPAgent {
	t.Helper()
	require.NoError(t, kube.Create(t.Context(), agent.Server), "create RemoteMCPServer")
	deleteOnCleanup(t, kube, agent.Server)
	modelURL, tool, turns := StartMCPModelMock(t, agent.Runtime, translator.MCPRuntimeName(Namespace, agent.Server), agent.RepeatTurns)
	model := CreateModel(t, kube, agent.Runtime, modelURL, nil)
	template := &v1alpha3.AgentTemplate{
		ObjectMeta: metav1.ObjectMeta{GenerateName: "mcp-interaction-", Namespace: Namespace, Labels: agent.Labels},
		Spec: v1alpha3.AgentTemplateSpec{
			ModelConfig:  &v1alpha3.ModelConfigReference{Name: model.Name},
			Description:  "MCP interaction E2E fixture",
			SystemPrompt: "Use the configured MCP tool. Do not calculate the answer yourself.",
			Tools: []v1alpha3.ToolBinding{{MCP: &v1alpha3.MCPToolBinding{
				Server:          v1alpha3.MCPServerReference{Kind: new("RemoteMCPServer"), Name: agent.Server.Name, Namespace: agent.Server.Namespace},
				RequireApproval: agent.RequireApproval,
			}}},
		},
	}
	CreateAgent(t, kube, template, agent.Harness)
	return CreatedMCPAgent{Name: template.Name, Tool: tool, Turns: turns}
}

// CreateAgent creates template and an Agent of the same name on harness, then
// waits until the Agent is ready. Cleanup deletes both and waits for the template.
func CreateAgent(t *testing.T, kube ctrlclient.Client, template *v1alpha3.AgentTemplate, harness string) {
	t.Helper()
	require.NoError(t, kube.Create(t.Context(), template), "create AgentTemplate")
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cleanupCancel()
		if err := kube.Delete(cleanupCtx, template); err != nil && !apierrors.IsNotFound(err) {
			t.Errorf("delete AgentTemplate: %v", err)
			return
		}
		if err := wait.PollUntilContextTimeout(cleanupCtx, time.Second, 2*time.Minute, true, func(ctx context.Context) (bool, error) {
			err := kube.Get(ctx, ctrlclient.ObjectKeyFromObject(template), &v1alpha3.AgentTemplate{})
			if err == nil {
				return false, nil
			}
			return apierrors.IsNotFound(err), ctrlclient.IgnoreNotFound(err)
		}); err != nil {
			t.Errorf("wait for AgentTemplate %s/%s to be deleted: %v", template.Namespace, template.Name, err)
		}
	})

	agent := &v1alpha3.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: template.Name, Namespace: template.Namespace},
		Spec: v1alpha3.AgentSpec{
			Template:   v1alpha3.AgentTemplateSource{Ref: &corev1.LocalObjectReference{Name: template.Name}},
			HarnessRef: corev1.LocalObjectReference{Name: harness},
		},
	}
	require.NoError(t, kube.Create(t.Context(), agent), "create Agent")
	deleteOnCleanup(t, kube, agent)
	WaitForAgentReady(t, kube, agent)
}

// WaitForAgentReady waits up to two minutes for the Agent's current generation
// to become ready.
func WaitForAgentReady(t *testing.T, kube ctrlclient.Client, agent *v1alpha3.Agent) {
	t.Helper()
	// Independent informers can observe the Agent before its references. False
	// conditions are intermediate observations; wait for the current generation
	// to become ready and retain all conditions for timeout diagnostics.
	err := wait.PollUntilContextTimeout(t.Context(), time.Second, 2*time.Minute, true, func(ctx context.Context) (bool, error) {
		if err := kube.Get(ctx, ctrlclient.ObjectKeyFromObject(agent), agent); err != nil {
			return false, err
		}
		for _, condition := range agent.Status.Conditions {
			if condition.Type == v1alpha3.AgentConditionReady && condition.ObservedGeneration == agent.Generation {
				return condition.Status == metav1.ConditionTrue, nil
			}
		}
		return false, nil
	})
	require.NoError(t, err, "wait for Agent %s/%s; last conditions: %+v", agent.Namespace, agent.Name, agent.Status.Conditions)
}
