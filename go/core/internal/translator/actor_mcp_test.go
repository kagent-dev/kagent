package translator_test

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	runtimeconfig "github.com/kagent-dev/kagent/go/adk/pkg/config"
	configv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/config/v1"
	"github.com/kagent-dev/kagent/go/api/v1alpha3"
	"github.com/kagent-dev/kagent/go/core/internal/translator"
	claudeconfig "github.com/kagent-dev/kagent/go/harness/claude/config"
	codexconfig "github.com/kagent-dev/kagent/go/harness/codex/config"
)

func TestActorMCPServer(t *testing.T) {
	const (
		actorURL      = "http://kagent-controller.kagent:8083/actor/mcp"
		authorization = "Bearer kagent-credential-injected"
	)
	for _, kind := range []translator.HarnessType{translator.HarnessTypeKagent, translator.HarnessTypeBYO, translator.HarnessTypeCodex, translator.HarnessTypeClaude} {
		t.Run("Given a "+string(kind)+" agent without MCP bindings, when it compiles, assert that it gets the actor MCP server with the Actor JWT placeholder", func(t *testing.T) {
			harness, template, objects := actorMCPAgent(kind)
			result, err := compiler(t, objects...).CompileAgent(t.Context(), inlineAgent(harness, template))
			require.NoError(t, err)
			require.Contains(t, result.EgressDestinations, "http://kagent-controller.kagent:8083")
			switch kind {
			case translator.HarnessTypeCodex:
				var cfg codexconfig.Config
				require.NoError(t, json.Unmarshal(result.ConfigJSON, &cfg))
				require.Equal(t, codexconfig.MCPServer{URL: actorURL, Headers: map[string]string{"Authorization": authorization}}, cfg.MCPServers["kagent_actor"])
			case translator.HarnessTypeClaude:
				var cfg claudeconfig.Config
				require.NoError(t, json.Unmarshal(result.ConfigJSON, &cfg))
				require.Equal(t, claudeconfig.MCPServer{Type: "http", URL: actorURL, Headers: map[string]string{"Authorization": authorization}}, cfg.MCPServers["kagent_actor"])
			default:
				var cfg configv1.ADKConfig
				require.NoError(t, runtimeconfig.Unmarshal(result.ConfigJSON, &cfg))
				require.Len(t, cfg.Agent.HttpTools, 1)
				require.Equal(t, actorURL, cfg.Agent.HttpTools[0].Params.Url)
				require.Equal(t, map[string]string{"Authorization": authorization}, cfg.Agent.HttpTools[0].Params.Headers)
			}
		})
	}
	for _, kind := range []translator.HarnessType{translator.HarnessTypeCodex, translator.HarnessTypeClaude} {
		t.Run("Given a "+string(kind)+" agent bound to a server named kagent.actor, when it compiles, assert that the reserved name is rejected", func(t *testing.T) {
			harness, template, objects := actorMCPAgent(kind)
			server := remoteMCPServer("kagent.actor", "https://tools.example.com/mcp")
			template.Spec.Tools = []v1alpha3.ToolBinding{{MCP: &v1alpha3.MCPToolBinding{Server: v1alpha3.MCPServerReference{Kind: new("RemoteMCPServer"), Name: server.Name}}}}
			_, err := compiler(t, append(objects, server)...).CompileAgent(t.Context(), inlineAgent(harness, template))
			require.ErrorContains(t, err, `MCP server name "kagent_actor" is reserved`)
		})
	}
}

func actorMCPAgent(kind translator.HarnessType) (*v1alpha3.Harness, *v1alpha3.AgentTemplate, []any) {
	harness := &v1alpha3.Harness{ObjectMeta: metav1.ObjectMeta{Name: "runtime", Namespace: "test"}, Spec: v1alpha3.HarnessSpec{
		Substrate: v1alpha3.RuntimeSubstratePolicy{WorkerPoolRef: v1alpha3.WorkerPoolReference{Name: "default"}, SnapshotPolicy: v1alpha3.RuntimeSnapshotPolicy{Location: "snapshots"}},
	}}
	model := modelConfig()
	model.Spec.APIKeySecret, model.Spec.APIKeySecretKey = "model-auth", "api-key"
	switch kind {
	case translator.HarnessTypeKagent:
		harness.Spec.Kagent = &v1alpha3.KagentHarness{}
	case translator.HarnessTypeBYO:
		harness.Spec.BYO = &v1alpha3.BYOHarness{}
		harness.Spec.Workload.Image = new("example.com/byo@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
	case translator.HarnessTypeCodex:
		harness.Spec.Codex = &v1alpha3.CodexHarness{}
		model.Spec.OpenAI = &v1alpha3.OpenAIConfig{APIFormat: new(v1alpha3.OpenAIAPIFormatResponses)}
	case translator.HarnessTypeClaude:
		harness.Spec.Claude = &v1alpha3.ClaudeHarness{}
		model.Spec.Provider = v1alpha3.ModelProviderAnthropic
	}
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "model-auth", Namespace: "test"}, Data: map[string][]byte{"api-key": []byte("test")}}
	template := &v1alpha3.AgentTemplate{Spec: v1alpha3.AgentTemplateSpec{ModelConfig: &v1alpha3.ModelConfigReference{Name: model.Name}, SystemPrompt: "help"}}
	return harness, template, []any{harness, model, secret}
}
