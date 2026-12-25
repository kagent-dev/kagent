package translator_test

import (
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"istio.io/istio/pkg/kube/krt"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	runtimeconfig "github.com/kagent-dev/kagent/go/adk/pkg/config"
	configv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/config/v1"
	"github.com/kagent-dev/kagent/go/api/v1alpha3"
	"github.com/kagent-dev/kagent/go/core/internal/translator"
	claudeconfig "github.com/kagent-dev/kagent/go/harness/claude/config"
	codexconfig "github.com/kagent-dev/kagent/go/harness/codex/config"
)

func TestCompileAgentWithCatalogMCPServer(t *testing.T) {
	for _, kind := range []string{"kagent", "claude", "codex"} {
		t.Run("Given a "+kind+" Harness and no RemoteMCPServer, when an Agent that names catalog MCP server github is compiled, assert that the runtime calls the gateway's address for that server with no credential and the sandbox may reach the gateway's MCP host", func(t *testing.T) {
			harness := modeHarness(kind)
			result, err := compiler(t, harness).CompileAgent(t.Context(), inlineAgent(harness, catalogMCPTemplate(v1alpha3.MCPToolBinding{
				Server: v1alpha3.MCPServerReference{Kind: new("MCPServer"), Name: "github"},
			})))
			require.NoError(t, err)

			server := compiledMCPServer(t, kind, result, "github")
			require.Equal(t, "http://mcp.internal/github/mcp", server.url)
			require.Empty(t, server.headers, "the gateway holds whatever credential the server behind it needs")
			require.Contains(t, result.EgressDestinations, "http://mcp.internal:80")
			require.Empty(t, result.Credentials)
			require.Empty(t, result.TokenPassthroughTargets)
			for _, variable := range result.Environment {
				require.NotContains(t, variable.Name, "MCP_CREDENTIAL", "no header credential is delivered to the sandbox")
			}
		})

		t.Run("Given a "+kind+" Harness and a RemoteMCPServer, when an Agent that binds it is compiled, assert that the runtime calls the server's own address and the sandbox may not reach the gateway's MCP host", func(t *testing.T) {
			harness := modeHarness(kind)
			result, err := compiler(t, harness, remoteMCPServer("github", "https://mcp.example.com/mcp")).CompileAgent(t.Context(), inlineAgent(harness, catalogMCPTemplate(v1alpha3.MCPToolBinding{
				Server: v1alpha3.MCPServerReference{Name: "github"},
			})))
			require.NoError(t, err)

			require.Equal(t, "https://mcp.example.com/mcp", compiledMCPServer(t, kind, result, "github").url)
			require.Contains(t, result.EgressDestinations, "https://mcp.example.com:443")
			require.NotContains(t, result.EgressDestinations, "http://mcp.internal:80")
		})
	}

	t.Run("Given a Claude Harness, when an Agent selects one tool of a catalog MCP server, assert that it compiles against the whole server with a warning that the selection cannot be verified", func(t *testing.T) {
		// Claude Code cannot narrow a server, and a gateway server has no discovered tools to compare.
		harness := modeHarness("claude")
		result, err := compiler(t, harness).CompileAgent(t.Context(), inlineAgent(harness, catalogMCPTemplate(v1alpha3.MCPToolBinding{
			Server: v1alpha3.MCPServerReference{Kind: new("MCPServer"), Name: "github"}, Tools: []string{"search_issues"},
		})))
		require.NoError(t, err)

		require.Equal(t, "http://mcp.internal/github/mcp", compiledMCPServer(t, "claude", result, "github").url)
		require.Len(t, result.Warnings, 1)
		require.Contains(t, result.Warnings[0], "cannot verify selected tools [search_issues]")
	})

	t.Run("Given a Codex Harness, when an Agent selects one tool of a catalog MCP server, assert that Codex is told to enable only that tool and nothing is warned", func(t *testing.T) {
		harness := modeHarness("codex")
		result, err := compiler(t, harness).CompileAgent(t.Context(), inlineAgent(harness, catalogMCPTemplate(v1alpha3.MCPToolBinding{
			Server: v1alpha3.MCPServerReference{Kind: new("MCPServer"), Name: "github"}, Tools: []string{"search_issues"},
		})))
		require.NoError(t, err)

		config, err := codexconfig.Parse(result.ConfigJSON)
		require.NoError(t, err)
		require.Equal(t, []string{"search_issues"}, config.MCPServers["github"].EnabledTools)
		require.Empty(t, result.Warnings)
	})

	t.Run("Given a catalog MCP server reference, when it names a namespace, assert that compilation is refused", func(t *testing.T) {
		harness := modeHarness("kagent")
		_, err := compiler(t, harness).CompileAgent(t.Context(), inlineAgent(harness, catalogMCPTemplate(v1alpha3.MCPToolBinding{
			Server: v1alpha3.MCPServerReference{Kind: new("MCPServer"), Name: "github", Namespace: "shared"},
		})))
		require.ErrorContains(t, err, "a catalog MCP server has no namespace")
	})

	for _, name := range []string{"team/github", ".."} {
		t.Run("Given a catalog MCP server reference, when its name "+strings.ReplaceAll(name, "/", " slash ")+" would change the path of the gateway's address, assert that compilation is refused", func(t *testing.T) {
			harness := modeHarness("kagent")
			_, err := compiler(t, harness).CompileAgent(t.Context(), inlineAgent(harness, catalogMCPTemplate(v1alpha3.MCPToolBinding{
				Server: v1alpha3.MCPServerReference{Kind: new("MCPServer"), Name: name},
			})))
			require.ErrorContains(t, err, "a catalog MCP server name must be a single path segment")
		})
	}
}

func TestCatalogReferencesNeedNoNamespaceLabels(t *testing.T) {
	t.Run("Given an Agent that names only catalog entries, when its reference policies are checked, assert that it needs no source namespace labels", func(t *testing.T) {
		harness := modeHarness("kagent")
		agent := inlineAgent(harness, catalogMCPTemplate(v1alpha3.MCPToolBinding{Server: v1alpha3.MCPServerReference{Kind: new("MCPServer"), Name: "github"}}))

		require.False(t, translator.AgentNeedsNamespace(krt.TestingDummyContext{}, mockCollections(t, harness), agent))
	})

	t.Run("Given an Agent that binds a RemoteMCPServer shared by namespace selector, when its reference policies are checked, assert that it needs source namespace labels", func(t *testing.T) {
		harness := modeHarness("kagent")
		server := remoteMCPServer("github", "https://mcp.example.com/mcp")
		server.Spec.AllowedNamespaces = &v1alpha3.AllowedNamespaces{From: v1alpha3.NamespacesFromSelector, Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"team": "a"}}}
		agent := inlineAgent(harness, catalogMCPTemplate(v1alpha3.MCPToolBinding{Server: v1alpha3.MCPServerReference{Name: "github"}}))

		require.True(t, translator.AgentNeedsNamespace(krt.TestingDummyContext{}, mockCollections(t, harness, server), agent))
	})
}

func TestGatewayMCPServerURL(t *testing.T) {
	t.Run("Given a server name with characters that URLs treat specially, when its gateway address is built, assert that the name stays one path segment", func(t *testing.T) {
		address, err := url.Parse(translator.GatewayMCPServerURL("team tools?v=1#top"))
		require.NoError(t, err)

		require.Equal(t, "mcp.internal", address.Host)
		require.Equal(t, "/team tools?v=1#top/mcp", address.Path)
		require.Empty(t, address.RawQuery)
		require.Empty(t, address.Fragment)
	})
}

type mcpServerConfig struct {
	url     string
	headers map[string]string
}

// compiledMCPServer reads one MCP server from the configuration a harness runtime receives.
func compiledMCPServer(t *testing.T, kind string, result *translator.CompileResult, name string) mcpServerConfig {
	t.Helper()
	switch kind {
	case "claude":
		config, err := claudeconfig.Parse(result.ConfigJSON)
		require.NoError(t, err)
		require.Contains(t, config.MCPServers, name)
		require.Equal(t, "http", config.MCPServers[name].Type)
		return mcpServerConfig{url: config.MCPServers[name].URL, headers: config.MCPServers[name].Headers}
	case "codex":
		config, err := codexconfig.Parse(result.ConfigJSON)
		require.NoError(t, err)
		require.Contains(t, config.MCPServers, name)
		return mcpServerConfig{url: config.MCPServers[name].URL, headers: config.MCPServers[name].Headers}
	default:
		var config configv1.ADKConfig
		require.NoError(t, runtimeconfig.Unmarshal(result.ConfigJSON, &config))
		require.Empty(t, config.GetAgent().GetSseTools())
		require.Len(t, config.GetAgent().GetHttpTools(), 1)
		tool := config.GetAgent().GetHttpTools()[0]
		require.Equal(t, name, tool.GetName())
		return mcpServerConfig{url: tool.GetParams().GetUrl(), headers: tool.GetParams().GetHeaders()}
	}
}

// catalogMCPTemplate names a catalog model, so the only credential or host a
// compile result can carry for the gateway comes from the reference under test.
func catalogMCPTemplate(binding v1alpha3.MCPToolBinding) *v1alpha3.AgentTemplate {
	template := catalogModelTemplate(v1alpha3.ModelConfigReference{Kind: new("Model"), Name: "gpt-5"})
	template.Spec.Tools = []v1alpha3.ToolBinding{{MCP: &binding}}
	return template
}
