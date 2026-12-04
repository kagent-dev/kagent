package e2e_test

import (
	"bytes"
	"context"
	"embed"
	"strings"
	"testing"

	a2atype "github.com/a2aproject/a2a-go/v2/a2a"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kagent-dev/kagent/go/api/v1alpha3"
	"github.com/kagent-dev/kagent/go/core/test/e2efixture"
)

const codexE2EHarness = "codex-e2e"

//go:embed mocks/invoke_codex_builtin_tools.json
var codexInteractionMocks embed.FS

func TestE2ECodexMockBuiltinToolEvents(t *testing.T) {
	t.Parallel()
	target := interactionTarget(t)
	modelURL := e2efixture.ReachableModelURL(t, startMockLLMServer(t, codexInteractionMocks, "mocks/invoke_codex_builtin_tools.json"))
	template := createCodexMockTemplate(t, modelURL)
	fixture := newInteractionFixtureForHarnessTemplate(t, target, codexE2EHarness, template)

	streamed := sendStreaming(t, fixture, "Run the requested shell command.")
	if streamed.state != a2atype.TaskStateCompleted || !strings.Contains(streamed.text, "CODEX_BUILTIN_TOOL_DONE") {
		t.Fatalf("built-in tool task state = %s, text = %q, failure = %q", streamed.state, streamed.text, streamed.failureText)
	}
	assertToolEvents(t, streamed.toolEvents, "command_execution")
	assertToolEvents(t, taskToolEvents(getTask(t, fixture, streamed.taskID)), "command_execution")
}

func TestE2ECodexMockWholeServerMCP(t *testing.T) {
	t.Parallel()
	target := interactionTarget(t)
	mcpURL, mcpMock := e2efixture.StartMCPMock(t)

	kube := e2efixture.KubeClient(t)
	mcpServer := createCodexMCPServer(t, kube, mcpURL)
	modelToolNamespace := e2efixture.CodexMCPToolNamespace(mcpServer.Name)
	modelURL := e2efixture.StartCodexMCPModelMock(t, modelToolNamespace)
	model := e2efixture.CreateCodexModel(t, kube, modelURL)
	template := createCodexMCPTemplate(t, kube, model.Name, mcpServer.Name, false)
	fixture := newInteractionFixtureForHarnessTemplate(t, target, codexE2EHarness, template)

	streamed := sendStreaming(t, fixture, "Add 3 and 5 using the configured MCP server.")
	if streamed.state != a2atype.TaskStateCompleted || !strings.Contains(streamed.text, "CODEX_MCP_DONE result is 8") {
		t.Fatalf("whole-server MCP task state = %s, text = %q, failure = %q", streamed.state, streamed.text, streamed.failureText)
	}
	sawToolCall := false
	for _, request := range mcpMock.Requests() {
		if bytes.Contains(request.Body, []byte(`"method":"tools/call"`)) && bytes.Contains(request.Body, []byte(`"name":"add_numbers"`)) {
			sawToolCall = true
			break
		}
	}
	if !sawToolCall {
		t.Fatal("mock MCP server did not receive an add_numbers tool call")
	}
	toolName := mcpServer.Name + ".add_numbers"
	assertToolEvents(t, streamed.toolEvents, toolName)
	assertToolEvents(t, taskToolEvents(getTask(t, fixture, streamed.taskID)), toolName)
}

func createCodexMockTemplate(t *testing.T, baseURL string) string {
	t.Helper()
	kube := e2efixture.KubeClient(t)
	model := e2efixture.CreateCodexModel(t, kube, baseURL)
	template := &v1alpha3.AgentTemplate{
		ObjectMeta: metav1.ObjectMeta{
			GenerateName: "codex-interaction-", Namespace: "kagent",
			Labels: map[string]string{"kagent.dev/e2e-runtime": "codex"},
		},
		Spec: v1alpha3.AgentTemplateSpec{
			ModelConfig:  &v1alpha3.ModelConfigReference{Name: model.Name},
			Description:  "Codex mockLLM interaction fixture",
			SystemPrompt: "Reply concisely and follow the requested output format exactly.",
		},
	}
	e2efixture.CreateAgent(t, kube, template, codexE2EHarness)
	return template.Name
}

func createCodexMCPServer(t *testing.T, kube ctrlclient.Client, mcpURL string) *v1alpha3.RemoteMCPServer {
	t.Helper()
	server := &v1alpha3.RemoteMCPServer{
		ObjectMeta: metav1.ObjectMeta{GenerateName: "codex-resources-", Namespace: "kagent"},
		Spec: v1alpha3.RemoteMCPServerSpec{
			Description: "Codex whole-server MCP E2E fixture",
			Protocol:    v1alpha3.RemoteMCPServerProtocolStreamableHttp,
			URL:         mcpURL,
		},
	}
	if err := kube.Create(t.Context(), server); err != nil {
		t.Fatalf("create Codex RemoteMCPServer: %v", err)
	}
	t.Cleanup(func() {
		if err := kube.Delete(context.Background(), server); err != nil && !apierrors.IsNotFound(err) {
			t.Errorf("delete Codex RemoteMCPServer: %v", err)
		}
	})
	return server
}

func createCodexMCPTemplate(t *testing.T, kube ctrlclient.Client, modelConfig, mcpServer string, requireApproval bool) string {
	t.Helper()
	template := &v1alpha3.AgentTemplate{
		ObjectMeta: metav1.ObjectMeta{
			GenerateName: "codex-resources-", Namespace: "kagent",
			Labels: map[string]string{"kagent.dev/e2e-runtime": "codex"},
		},
		Spec: v1alpha3.AgentTemplateSpec{
			ModelConfig:  &v1alpha3.ModelConfigReference{Name: modelConfig},
			Description:  "Codex direct whole-server MCP E2E fixture",
			SystemPrompt: "Use the configured MCP tool. Do not calculate the answer yourself.",
			Tools: []v1alpha3.ToolBinding{{MCP: &v1alpha3.MCPToolBinding{
				Server:          v1alpha3.MCPServerReference{Kind: new("RemoteMCPServer"), Name: mcpServer},
				RequireApproval: requireApproval,
			}}},
		},
	}
	e2efixture.CreateAgent(t, kube, template, codexE2EHarness)
	return template.Name
}
