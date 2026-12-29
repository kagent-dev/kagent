package e2e_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	a2atype "github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/structpb"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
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
			applyCatalogEntry(t, target, "MCPServer", name, map[string]any{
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
			applyCatalogEntry(t, target, "Model", modelName, map[string]any{
				"provider": provider, "params": map[string]any{"baseUrl": modelURL, "apiKey": "e2e"},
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
				"servers": []any{map[string]any{"name": "calculator", "spec": map[string]any{"mcp": map[string]any{"host": mcpURL}}}},
				"policies": map[string]any{"authorization": map[string]any{"rules": []any{
					`source.spiffeId.startsWith("spiffe://substrate-actor.local/worker-for-actor/` + namespace + `/")`,
				}}},
			}
		}
		applyCatalogEntry(t, target, "MCPServer", name, admit("another-namespace"))
		applyCatalogEntry(t, target, "Model", name, map[string]any{
			"provider": "openAI", "params": map[string]any{"baseUrl": modelURL, "apiKey": "e2e"},
		})
		virtualModel := name + "-virtual"
		// Applied after the model, so its cleanup runs first: it routes to the model.
		applyCatalogEntry(t, target, "VirtualModel", virtualModel, map[string]any{
			"routing": map[string]any{"weighted": map[string]any{"targets": []any{map[string]any{"model": name, "weight": 1}}}},
		})
		template := gatewayCatalogTemplate(harness, virtualModel, name)
		createAndWaitInteractionTemplate(t, harness, e2efixture.KubeClient(t), template)

		_, _, refused := newInteractionFixtureForTemplate(t, harness, target, template.Name).send(t, e2efixture.MCPPrompt)

		require.NotContains(t, e2efixture.TaskText(refused), e2efixture.MCPResult)
		require.Empty(t, mcpServer.Requests(), "the gateway must refuse a sandbox of another namespace")

		applyCatalogFile(t, target, "MCPServer", name, admit("kagent"))
		_, _, admitted := newInteractionFixtureForTemplate(t, harness, target, template.Name).send(t, e2efixture.MCPPrompt)

		require.Equal(t, a2atype.TaskStateCompleted, admitted.Status.State, e2efixture.TaskText(admitted))
		require.Contains(t, e2efixture.TaskText(admitted), e2efixture.MCPResult)
		require.NotEmpty(t, mcpServer.Requests())
	})
}

// TestGatewayCatalogRevisions covers two people editing one entry: only the installed
// gateway says when a revision changes.
func TestGatewayCatalogRevisions(t *testing.T) {
	t.Parallel()
	target := interactionTarget(t)
	client := apiv1.NewCatalogServiceClient(e2efixture.Conn(t, target))
	ctx := metadata.AppendToOutgoingContext(t.Context(), "x-user-id", "e2e")
	for _, scenario := range []struct {
		kind string
		spec func(host string) map[string]any
	}{
		{kind: "Model", spec: func(host string) map[string]any {
			return map[string]any{"provider": "openAI", "params": map[string]any{"baseUrl": "http://" + host, "apiKey": "e2e"}}
		}},
		{kind: "MCPServer", spec: func(host string) map[string]any {
			return map[string]any{"servers": []any{map[string]any{"name": "docs", "spec": map[string]any{"mcp": map[string]any{"host": "http://" + host + "/mcp"}}}}}
		}},
	} {
		t.Run("Given a "+scenario.kind+" that two people read, when both change it and one deletes it, assert that only the changes made to the entry as it was read are kept", func(t *testing.T) {
			name := "e2e-" + uuid.NewString()[:8]
			apply := func(host, revision string) error {
				spec, err := structpb.NewValue(scenario.spec(host))
				require.NoError(t, err)
				_, err = client.ApplyCatalogResource(ctx, &apiv1.ApplyCatalogResourceRequest{
					Resource:         &apiv1.CatalogResource{Kind: scenario.kind, Name: name, Spec: spec},
					ExpectedRevision: &revision,
				})
				return err
			}
			read := func() *apiv1.CatalogResource {
				listed, err := client.ListCatalogResources(ctx, &apiv1.ListCatalogResourcesRequest{Kind: scenario.kind})
				require.NoError(t, err)
				for _, resource := range listed.GetResources() {
					if resource.GetName() == name {
						return resource
					}
				}
				return nil
			}
			remove := func(revision string) error {
				_, err := client.DeleteCatalogResource(ctx, &apiv1.DeleteCatalogResourceRequest{Kind: scenario.kind, Name: name, ExpectedRevision: &revision})
				return err
			}
			require.NoError(t, apply("first.example", ""))
			t.Cleanup(func() {
				_, _ = client.DeleteCatalogResource(metadata.AppendToOutgoingContext(context.Background(), "x-user-id", "e2e"),
					&apiv1.DeleteCatalogResourceRequest{Kind: scenario.kind, Name: name})
			})
			both := read().GetRevision()

			require.NoError(t, apply("second.example", both))
			require.Equal(t, codes.Aborted, status.Code(apply("third.example", both)))
			require.Equal(t, codes.AlreadyExists, status.Code(apply("third.example", "")))
			require.Equal(t, codes.Aborted, status.Code(remove(both)))

			latest := read()
			require.Contains(t, latest.GetSpec().String(), "second.example")
			require.NoError(t, remove(latest.GetRevision()))
			require.Nil(t, read())
			require.Equal(t, codes.Aborted, status.Code(apply("third.example", latest.GetRevision())))
			require.Nil(t, read())
		})
	}
}

// TestGatewayCatalogModelID covers a model stored as the gateway's own UI stores one,
// under an id that is not its name: only the installed gateway says what a write does to it.
func TestGatewayCatalogModelID(t *testing.T) {
	t.Parallel()
	target := interactionTarget(t)
	client := apiv1.NewCatalogServiceClient(e2efixture.Conn(t, target))
	ctx := metadata.AppendToOutgoingContext(t.Context(), "x-user-id", "e2e")
	t.Run("Given a model whose gateway id is not its name, when it is applied without the id and deleted by name, assert that it is replaced under its id and then gone", func(t *testing.T) {
		name, id := "e2e-"+uuid.NewString()[:8], uuid.NewString()
		apply := func(fields map[string]any) {
			spec, err := structpb.NewValue(fields)
			require.NoError(t, err)
			_, err = client.ApplyCatalogResource(ctx, &apiv1.ApplyCatalogResourceRequest{Resource: &apiv1.CatalogResource{Kind: "Model", Name: name, Spec: spec}})
			require.NoError(t, err)
		}
		read := func() []*apiv1.CatalogResource {
			listed, err := client.ListCatalogResources(ctx, &apiv1.ListCatalogResourcesRequest{Kind: "Model"})
			require.NoError(t, err)
			return slices.DeleteFunc(listed.GetResources(), func(resource *apiv1.CatalogResource) bool { return resource.GetName() != name })
		}
		remove := func(ctx context.Context) error {
			_, err := client.DeleteCatalogResource(ctx, &apiv1.DeleteCatalogResourceRequest{Kind: "Model", Name: name})
			return err
		}
		t.Cleanup(func() {
			_ = remove(metadata.AppendToOutgoingContext(context.Background(), "x-user-id", "e2e"))
		})
		apply(map[string]any{"id": id, "provider": "openAI", "params": map[string]any{"apiKey": "e2e"}})

		apply(map[string]any{"provider": "anthropic", "params": map[string]any{"apiKey": "e2e"}})

		models := read()
		require.Len(t, models, 1)
		fields := models[0].GetSpec().GetStructValue().GetFields()
		require.Equal(t, id, fields["id"].GetStringValue())
		require.Equal(t, "anthropic", fields["provider"].GetStringValue())
		require.NoError(t, remove(ctx))
		require.Empty(t, read())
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

// applyCatalogEntry writes an entry with the CLI and deletes it after the test.
func applyCatalogEntry(t *testing.T, target, kind, name string, spec map[string]any) {
	t.Helper()
	applyCatalogFile(t, target, kind, name, spec)
	t.Cleanup(func() { runCatalogCLI(t, context.Background(), target, "delete", kind, name) })
}

func applyCatalogFile(t *testing.T, target, kind, name string, spec map[string]any) {
	t.Helper()
	data, err := json.Marshal(map[string]any{"kind": kind, "name": name, "spec": spec})
	require.NoError(t, err)
	file := filepath.Join(t.TempDir(), "entry.json")
	require.NoError(t, os.WriteFile(file, data, 0o600))
	runCatalogCLI(t, t.Context(), target, "apply", "-f", file)
}

func runCatalogCLI(t *testing.T, ctx context.Context, target string, args ...string) {
	t.Helper()
	runKagentCLI(t, ctx, kagentCLI(t), append([]string{"--api-url", "http://" + target, "--user-id", "e2e", "catalog"}, args...)...)
}
