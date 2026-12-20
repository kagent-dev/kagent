package translator_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kagent-dev/kagent/go/api/v1alpha3"
	"github.com/kagent-dev/kagent/go/core/internal/translator"
)

func TestCatalogReferencesOf(t *testing.T) {
	catalogModel := func(name string) *translator.ResolvedModelConfig {
		return &translator.ResolvedModelConfig{CatalogModel: name, Config: &v1alpha3.ModelConfig{}}
	}
	gatewayServer := func(name string) translator.ResolvedMCPTool {
		return translator.ResolvedMCPTool{Binding: v1alpha3.MCPToolBinding{Server: v1alpha3.MCPServerReference{Kind: new("MCPServer"), Name: name}}}
	}

	t.Run("Given an agent tree and outside models that repeat gateway names out of order, when its gateway references are collected, assert that each name is listed once in sorted order", func(t *testing.T) {
		root := &translator.AgentInput{
			ResolvedModelConfig: catalogModel("gpt-5"),
			MCPTools:            []translator.ResolvedMCPTool{gatewayServer("jira"), gatewayServer("github")},
			Shared: []translator.AgentInputBinding{{Name: "reviewer", Agent: &translator.AgentInput{
				ResolvedModelConfig: catalogModel("gpt-5-mini"),
				MCPTools:            []translator.ResolvedMCPTool{gatewayServer("github")},
			}}},
		}

		references := translator.CatalogReferencesOf(root, catalogModel("text-embedding-3-small"), catalogModel("gpt-5"))

		require.Equal(t, translator.CatalogReferences{
			Models:     []string{"gpt-5", "gpt-5-mini", "text-embedding-3-small"},
			MCPServers: []string{"github", "jira"},
		}, references)
	})

	t.Run("Given an agent tree that uses only a ModelConfig and a RemoteMCPServer, when its gateway references are collected, assert that both lists are nil", func(t *testing.T) {
		model := &translator.ResolvedModelConfig{Config: modelConfig()}
		root := &translator.AgentInput{
			ResolvedModelConfig: model,
			MCPTools: []translator.ResolvedMCPTool{{
				Binding: v1alpha3.MCPToolBinding{Server: v1alpha3.MCPServerReference{Name: "github"}},
				Server:  remoteMCPServer("github", "https://mcp.example.com/mcp"),
			}},
		}

		references := translator.CatalogReferencesOf(root, model)

		require.Nil(t, references.Models)
		require.Nil(t, references.MCPServers)
	})
}

func TestCompileAgentReportsCatalogReferences(t *testing.T) {
	for _, kind := range []string{"kagent", "claude", "codex"} {
		t.Run("Given a "+kind+" Harness, when an Agent whose root and subagent name catalog models and a catalog MCP server is compiled, assert that the result names each gateway entry once", func(t *testing.T) {
			harness := modeHarness(kind)
			root, reviewer := catalogSubAgentTemplates("gpt-5", "gpt-5-mini")
			root.Spec.Tools = append(root.Spec.Tools, v1alpha3.ToolBinding{MCP: &v1alpha3.MCPToolBinding{
				Server: v1alpha3.MCPServerReference{Kind: new("MCPServer"), Name: "github"},
			}})

			result, err := compiler(t, harness, reviewer).CompileAgent(t.Context(), inlineAgent(harness, root))
			require.NoError(t, err)

			require.Equal(t, translator.CatalogReferences{Models: []string{"gpt-5", "gpt-5-mini"}, MCPServers: []string{"github"}}, result.CatalogReferences)
		})
	}

	t.Run("Given a kagent Harness whose summarizer and memory name catalog models, when an Agent is compiled, assert that the result names them with the Agent's own model and the sandbox may reach no model host but the gateway", func(t *testing.T) {
		harness := modeHarness("kagent")
		harness.Spec.Kagent.Compaction = &v1alpha3.KagentHarnessCompaction{CompactionInterval: new(5), Summarizer: &v1alpha3.KagentHarnessSummarizer{
			ModelConfigRef: &v1alpha3.ModelConfigReference{Kind: new("Model"), Name: "gpt-5-nano"},
		}}
		harness.Spec.Kagent.Memory = &v1alpha3.KagentHarnessMemory{ModelConfigRef: v1alpha3.ModelConfigReference{Kind: new("Model"), Name: "text-embedding-3-small"}}

		result, err := compiler(t, harness).CompileAgent(t.Context(), inlineAgent(harness, catalogModelTemplate(v1alpha3.ModelConfigReference{Kind: new("Model"), Name: "gpt-5"})))
		require.NoError(t, err)

		require.Equal(t, translator.CatalogReferences{Models: []string{"gpt-5", "gpt-5-nano", "text-embedding-3-small"}}, result.CatalogReferences)
		require.Equal(t, []string{"http://kagent-controller.kagent:8083", "http://llm.internal:80"}, result.EgressDestinations)
	})

	t.Run("Given an Agent that uses a ModelConfig and a RemoteMCPServer, when it is compiled, assert that the result names no gateway entry", func(t *testing.T) {
		harness := modeHarness("kagent")
		template := catalogModelTemplate(v1alpha3.ModelConfigReference{Name: "default-model"})
		template.Spec.Tools = []v1alpha3.ToolBinding{{MCP: &v1alpha3.MCPToolBinding{Server: v1alpha3.MCPServerReference{Name: "github"}}}}

		result, err := compiler(t, modelConfig(), remoteMCPServer("github", "https://mcp.example.com/mcp"), harness).CompileAgent(t.Context(), inlineAgent(harness, template))
		require.NoError(t, err)

		require.Equal(t, translator.CatalogReferences{}, result.CatalogReferences)
	})

	t.Run("Given two Agents that differ only in the catalog MCP server they name, when both are compiled, assert that their revisions differ", func(t *testing.T) {
		harness := modeHarness("kagent")
		compile := func(server string) translator.RevisionID {
			result, err := compiler(t, harness).CompileAgent(t.Context(), inlineAgent(harness, catalogMCPTemplate(v1alpha3.MCPToolBinding{
				Server: v1alpha3.MCPServerReference{Kind: new("MCPServer"), Name: server},
			})))
			require.NoError(t, err)
			id, err := result.Digest()
			require.NoError(t, err)
			return id
		}

		require.NotEqual(t, compile("github"), compile("jira"))
	})
}
