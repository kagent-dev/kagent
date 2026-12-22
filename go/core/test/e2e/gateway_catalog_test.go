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
			template := &v1alpha3.AgentTemplate{
				ObjectMeta: metav1.ObjectMeta{GenerateName: "gateway-catalog-", Namespace: "kagent", Labels: harness.labels()},
				Spec: v1alpha3.AgentTemplateSpec{
					ModelConfig:  &v1alpha3.ModelConfigReference{Kind: new(v1alpha3.ModelGroupKind.Kind), Name: modelName},
					Description:  "Gateway catalog E2E fixture",
					SystemPrompt: "Use the configured MCP tool. Do not calculate the answer yourself.",
					Tools: []v1alpha3.ToolBinding{{MCP: &v1alpha3.MCPToolBinding{
						Server: v1alpha3.MCPServerReference{Kind: new(v1alpha3.MCPServerGroupKind.Kind), Name: name},
					}}},
				},
			}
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

// applyCatalogEntry writes an entry with the CLI and deletes it after the test.
func applyCatalogEntry(t *testing.T, target, kind, name string, entry map[string]any) {
	t.Helper()
	binary := kagentCLI(t)
	run := func(ctx context.Context, args ...string) {
		runKagentCLI(t, ctx, binary, append([]string{"--api-url", "http://" + target, "--user-id", "e2e", kind}, args...)...)
	}
	entry["name"] = name
	data, err := json.Marshal(entry)
	require.NoError(t, err)
	file := filepath.Join(t.TempDir(), kind+".json")
	require.NoError(t, os.WriteFile(file, data, 0o600))
	run(t.Context(), "apply", "-f", file)
	t.Cleanup(func() { run(context.Background(), "delete", name) })
}
