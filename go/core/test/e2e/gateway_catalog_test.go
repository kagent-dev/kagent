package e2e_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	a2atype "github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/kagent-dev/kagent/go/api/v1alpha3"
	"github.com/kagent-dev/kagent/go/core/test/e2efixture"
)

// TestGatewayCatalogInteraction covers the whole path of a catalog entry: the
// CLI writes it to the egress gateway, an Agent names it, and its sandbox calls
// it at the gateway's own address.
func TestGatewayCatalogInteraction(t *testing.T) {
	t.Parallel()
	forEachHarness(t, func(t *testing.T, harness testHarness) {
		t.Parallel()
		t.Run("Given a model and an MCP server in the gateway's catalog, when an Agent that names both is sent a message, assert that it answers with the tool's result", func(t *testing.T) {
			target := interactionTarget(t)
			// Entries have no namespace, so concurrent runs need their own names.
			name := "e2e-" + uuid.NewString()[:8]
			mcpURL, mcpServer := e2efixture.StartMCPMock(t)
			modelURL, _, _ := e2efixture.StartMCPModelMock(t, harness.runtime(), name, false)
			applyCatalogEntry(t, target, "mcpserver", name, map[string]any{
				"servers": []any{map[string]any{"name": "calculator", "spec": map[string]any{"mcp": map[string]any{"host": mcpURL}}}},
			})
			provider, modelName := "openAI", name
			if harness.name == claudeE2EHarness {
				provider = "anthropic"
				modelURL += "/v1"
				// Claude Code picks its request format by model name, and the mock
				// matches the format of this model.
				modelName = "claude-sonnet-4-5-" + name
			}
			applyCatalogEntry(t, target, "model", modelName, map[string]any{
				"spec": map[string]any{"provider": provider, "params": map[string]any{"baseUrl": modelURL, "apiKey": "e2e"}},
			})
			template := gatewayCatalogTemplate(harness, modelName, name)
			createAndWaitInteractionTemplate(t, harness, e2efixture.KubeClient(t), template)

			_, _, task := newInteractionFixtureForTemplate(t, harness, target, template.Name).send(t, e2efixture.MCPPrompt)

			require.Equal(t, a2atype.TaskStateCompleted, task.Status.State, e2efixture.TaskText(task))
			require.Contains(t, e2efixture.TaskText(task), e2efixture.MCPResult)
			called := false
			for _, request := range mcpServer.Requests() {
				called = called || bytes.Contains(request.Body, []byte(`"method":"tools/call"`)) && bytes.Contains(request.Body, []byte(`"name":"add_numbers"`))
			}
			require.True(t, called, "the MCP server behind the gateway must receive the tool call")
		})
	})
}

// TestGatewayCatalogPolicies covers catalog configuration beyond a model and an
// upstream server: a virtual model an Agent names, and an MCP entry's policy that
// admits sandboxes by namespace.
func TestGatewayCatalogPolicies(t *testing.T) {
	t.Parallel()
	t.Run("Given an Agent that names a virtual model and an MCP server limited to another namespace, when it is sent a message before and after its own namespace is admitted, assert that only the second reaches the server", func(t *testing.T) {
		target := interactionTarget(t)
		harness := testHarness{name: "kagent", runtimeLabel: "kagent"}
		name := "e2e-" + uuid.NewString()[:8]
		mcpURL, mcpServer := e2efixture.StartMCPMock(t)
		modelURL, _, _ := e2efixture.StartMCPModelMock(t, harness.runtime(), name, false)
		admit := func(namespace string) map[string]any {
			return map[string]any{
				"name":    name,
				"servers": []any{map[string]any{"name": "calculator", "spec": map[string]any{"mcp": map[string]any{"host": mcpURL}}}},
				"policies": map[string]any{"authorization": map[string]any{"rules": []any{
					`source.spiffeId.startsWith("spiffe://substrate-actor.local/worker-for-actor/` + namespace + `/")`,
				}}},
			}
		}
		applyCatalogEntry(t, target, "mcpserver", name, admit("another-namespace"))
		applyCatalogEntry(t, target, "model", name, map[string]any{
			"spec": map[string]any{"provider": "openAI", "params": map[string]any{"baseUrl": modelURL, "apiKey": "e2e"}},
		})
		virtualModel := name + "-virtual"
		applyCatalogFile(t, target, "catalog", map[string]any{"kind": "llm.virtualModel", "value": map[string]any{
			"name": virtualModel, "routing": map[string]any{"weighted": map[string]any{"targets": []any{map[string]any{"model": name, "weight": 1}}}},
		}})
		// Registered after the model's own cleanup, so it runs first: the gateway
		// refuses to delete a model that a virtual model routes to.
		t.Cleanup(func() {
			runCatalogCLI(t, context.Background(), target, "catalog", "delete", "llm.virtualModel", virtualModel)
		})
		template := gatewayCatalogTemplate(harness, virtualModel, name)
		createAndWaitInteractionTemplate(t, harness, e2efixture.KubeClient(t), template)

		_, _, refused := newInteractionFixtureForTemplate(t, harness, target, template.Name).send(t, e2efixture.MCPPrompt)

		require.NotContains(t, e2efixture.TaskText(refused), e2efixture.MCPResult)
		require.Empty(t, mcpServer.Requests(), "the gateway must refuse a sandbox of another namespace")

		applyCatalogFile(t, target, "mcpserver", admit("kagent"))
		_, _, admitted := newInteractionFixtureForTemplate(t, harness, target, template.Name).send(t, e2efixture.MCPPrompt)

		require.Equal(t, a2atype.TaskStateCompleted, admitted.Status.State, e2efixture.TaskText(admitted))
		require.Contains(t, e2efixture.TaskText(admitted), e2efixture.MCPResult)
		require.NotEmpty(t, mcpServer.Requests())
	})
}

// gatewayCatalogTemplate describes an Agent that names a catalog model and a
// catalog MCP server.
func gatewayCatalogTemplate(harness testHarness, model, mcpServer string) *v1alpha3.AgentTemplate {
	return &v1alpha3.AgentTemplate{
		ObjectMeta: metav1.ObjectMeta{GenerateName: "gateway-catalog-", Namespace: "kagent", Labels: harness.labels()},
		Spec: v1alpha3.AgentTemplateSpec{
			ModelConfig:  &v1alpha3.ModelConfigReference{Kind: new(v1alpha3.ModelGroupKind.Kind), Name: model},
			Description:  "Gateway catalog E2E fixture",
			SystemPrompt: "Use the configured MCP tool. Do not calculate the answer yourself.",
			Tools: []v1alpha3.ToolBinding{{MCP: &v1alpha3.MCPToolBinding{
				Server: v1alpha3.MCPServerReference{Kind: new(v1alpha3.MCPServerGroupKind.Kind), Name: mcpServer},
			}}},
		},
	}
}

// applyCatalogEntry writes a model or MCP server with the CLI and deletes it after the test.
func applyCatalogEntry(t *testing.T, target, command, name string, entry map[string]any) {
	t.Helper()
	entry["name"] = name
	applyCatalogFile(t, target, command, entry)
	t.Cleanup(func() { runCatalogCLI(t, context.Background(), target, command, "delete", name) })
}

func applyCatalogFile(t *testing.T, target, command string, entry map[string]any) {
	t.Helper()
	data, err := json.Marshal(entry)
	require.NoError(t, err)
	file := filepath.Join(t.TempDir(), command+".json")
	require.NoError(t, os.WriteFile(file, data, 0o600))
	runCatalogCLI(t, t.Context(), target, command, "apply", "-f", file)
}

func runCatalogCLI(t *testing.T, ctx context.Context, target string, args ...string) {
	t.Helper()
	runKagentCLI(t, ctx, kagentCLI(t), append([]string{"--api-url", "http://" + target, "--user-id", "e2e"}, args...)...)
}
