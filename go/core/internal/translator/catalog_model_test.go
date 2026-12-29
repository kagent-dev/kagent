package translator_test

import (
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

func TestCompileAgentWithCatalogModel(t *testing.T) {
	t.Run("Given no ModelConfig exists, when an Agent that names catalog model gpt-5 is compiled, assert that the runtime calls the gateway with a placeholder key and the sandbox may reach the gateway's host", func(t *testing.T) {
		result, err := compiler(t, catalogModelHarness()).CompileAgent(t.Context(), inlineAgent(catalogModelHarness(), catalogModelTemplate(v1alpha3.ModelConfigReference{Kind: new("Model"), Name: "gpt-5"})))
		require.NoError(t, err)

		var config configv1.ADKConfig
		require.NoError(t, runtimeconfig.Unmarshal(result.ConfigJSON, &config))
		require.Equal(t, "gpt-5", config.GetAgent().GetModel().GetModel())
		require.Equal(t, translator.GatewayModelBaseURL, config.GetAgent().GetModel().GetOpenai().GetBaseUrl())
		require.Contains(t, result.Environment, corev1.EnvVar{Name: "OPENAI_API_KEY", Value: translator.CredentialPlaceholder})
		require.Contains(t, result.EgressDestinations, "http://llm.internal:80")
		require.NotContains(t, result.EgressDestinations, "https://api.openai.com:443", "the gateway speaks OpenAI's format; the sandbox never calls OpenAI itself")
		require.Empty(t, result.Credentials, "the gateway holds the provider key; the sandbox's policy binds none")
	})

	t.Run("Given an Agent that uses a ModelConfig, when it is compiled, assert that the sandbox may reach the provider and not the gateway's host", func(t *testing.T) {
		result, err := compiler(t, modelConfig(), catalogModelHarness()).CompileAgent(t.Context(), inlineAgent(catalogModelHarness(), catalogModelTemplate(v1alpha3.ModelConfigReference{Name: "default-model"})))
		require.NoError(t, err)
		require.Contains(t, result.EgressDestinations, "https://api.openai.com:443")
		require.NotContains(t, result.EgressDestinations, "http://llm.internal:80")
	})

	t.Run("Given two Agents that differ only in the catalog model they name, when both are compiled, assert that their revisions differ", func(t *testing.T) {
		first, err := compiler(t, catalogModelHarness()).CompileAgent(t.Context(), inlineAgent(catalogModelHarness(), catalogModelTemplate(v1alpha3.ModelConfigReference{Kind: new("Model"), Name: "gpt-5"})))
		require.NoError(t, err)
		second, err := compiler(t, catalogModelHarness()).CompileAgent(t.Context(), inlineAgent(catalogModelHarness(), catalogModelTemplate(v1alpha3.ModelConfigReference{Kind: new("Model"), Name: "gpt-5-mini"})))
		require.NoError(t, err)
		firstID, err := first.Digest()
		require.NoError(t, err)
		secondID, err := second.Digest()
		require.NoError(t, err)
		require.NotEqual(t, firstID, secondID)
	})

	t.Run("Given a catalog model reference, when it names a namespace, assert that compilation is refused", func(t *testing.T) {
		_, err := compiler(t, catalogModelHarness()).CompileAgent(t.Context(), inlineAgent(catalogModelHarness(), catalogModelTemplate(v1alpha3.ModelConfigReference{Kind: new("Model"), Name: "gpt-5", Namespace: "shared"})))
		require.ErrorContains(t, err, "a catalog model has no namespace")
	})
}

func TestCompileClaudeAgentWithCatalogModel(t *testing.T) {
	t.Run("Given a Claude Harness and no ModelConfig, when an Agent that names catalog model claude-sonnet is compiled, assert that Claude Code calls the gateway under that name with a placeholder key and the sandbox may reach no model host but the gateway", func(t *testing.T) {
		harness := modeHarness("claude")
		result, err := compiler(t, harness).CompileAgent(t.Context(), inlineAgent(harness, catalogModelTemplate(v1alpha3.ModelConfigReference{Kind: new("Model"), Name: "claude-sonnet"})))
		require.NoError(t, err)

		config, err := claudeconfig.Parse(result.ConfigJSON)
		require.NoError(t, err)
		require.Equal(t, "claude-sonnet", config.Model)
		require.Contains(t, result.Environment, corev1.EnvVar{Name: "ANTHROPIC_API_KEY", Value: translator.CredentialPlaceholder})
		require.Contains(t, result.Environment, corev1.EnvVar{Name: "ANTHROPIC_BASE_URL", Value: "http://llm.internal"}, "Claude Code appends /v1/messages itself")
		require.Equal(t, []string{"http://kagent-controller.kagent:8083", "http://llm.internal:80"}, result.EgressDestinations)
		require.Empty(t, result.Credentials, "the gateway holds the provider key; the sandbox's policy binds none")
	})

	t.Run("Given a Claude Harness and an Anthropic ModelConfig with a key, when an Agent that uses it is compiled, assert that the sandbox reaches Anthropic with a bound key and not the gateway", func(t *testing.T) {
		harness := modeHarness("claude")
		model := modelConfig()
		model.Spec.Provider, model.Spec.Model = v1alpha3.ModelProviderAnthropic, "claude-sonnet-4-5"
		model.Spec.APIKeySecret, model.Spec.APIKeySecretKey = "model-auth", "api-key"
		result, err := compiler(t, model, modelAuthSecret(), harness).CompileAgent(t.Context(), inlineAgent(harness, catalogModelTemplate(v1alpha3.ModelConfigReference{Name: model.Name})))
		require.NoError(t, err)

		require.Equal(t, []string{"http://kagent-controller.kagent:8083", "https://api.anthropic.com:443"}, result.EgressDestinations)
		require.Len(t, result.Credentials, 1)
		require.Equal(t, "https://api.anthropic.com:443", result.Credentials[0].Origin)
		for _, variable := range result.Environment {
			require.NotEqual(t, "ANTHROPIC_BASE_URL", variable.Name)
		}
	})

	t.Run("Given a Claude Harness whose root and subagent name different catalog models, when the Agent is compiled, assert that each is passed to Claude Code under its gateway name", func(t *testing.T) {
		harness := modeHarness("claude")
		root, reviewer := catalogSubAgentTemplates("claude-sonnet", "claude-haiku")
		result, err := compiler(t, harness, reviewer).CompileAgent(t.Context(), inlineAgent(harness, root))
		require.NoError(t, err)

		config, err := claudeconfig.Parse(result.ConfigJSON)
		require.NoError(t, err)
		require.Equal(t, "claude-sonnet", config.Model)
		require.Equal(t, "claude-haiku", config.Agents["reviewer"].Model)
	})
}

func TestCompileCodexAgentWithCatalogModel(t *testing.T) {
	t.Run("Given a Codex Harness and no ModelConfig, when an Agent that names catalog model gpt-5 is compiled, assert that Codex calls the gateway under that name with a placeholder key and the sandbox may reach no model host but the gateway", func(t *testing.T) {
		harness := modeHarness("codex")
		result, err := compiler(t, harness).CompileAgent(t.Context(), inlineAgent(harness, catalogModelTemplate(v1alpha3.ModelConfigReference{Kind: new("Model"), Name: "gpt-5"})))
		require.NoError(t, err)

		config, err := codexconfig.Parse(result.ConfigJSON)
		require.NoError(t, err)
		require.Equal(t, "gpt-5", config.Model)
		require.Equal(t, codexconfig.Provider{Name: "openai", BaseURL: "http://llm.internal/v1"}, config.Provider, "Codex appends /responses itself")
		require.Contains(t, result.Environment, corev1.EnvVar{Name: "OPENAI_API_KEY", Value: translator.CredentialPlaceholder})
		require.Equal(t, []string{"http://kagent-controller.kagent:8083", "http://llm.internal:80"}, result.EgressDestinations)
		require.Empty(t, result.Credentials, "the gateway holds the provider key; the sandbox's policy binds none")
	})

	t.Run("Given a Codex Harness and an OpenAI ModelConfig with a key, when an Agent that uses it is compiled, assert that the sandbox reaches OpenAI with a bound key and not the gateway", func(t *testing.T) {
		harness := modeHarness("codex")
		model := modelConfig()
		model.Spec.APIKeySecret, model.Spec.APIKeySecretKey = "model-auth", "api-key"
		model.Spec.OpenAI = &v1alpha3.OpenAIConfig{APIFormat: new(v1alpha3.OpenAIAPIFormatResponses)}
		result, err := compiler(t, model, modelAuthSecret(), harness).CompileAgent(t.Context(), inlineAgent(harness, catalogModelTemplate(v1alpha3.ModelConfigReference{Name: model.Name})))
		require.NoError(t, err)

		config, err := codexconfig.Parse(result.ConfigJSON)
		require.NoError(t, err)
		require.Equal(t, codexconfig.Provider{Name: "openai"}, config.Provider)
		require.Equal(t, []string{"http://kagent-controller.kagent:8083", "https://api.openai.com:443"}, result.EgressDestinations)
		require.Len(t, result.Credentials, 1)
		require.Equal(t, "https://api.openai.com:443", result.Credentials[0].Origin)
	})
}

func modelAuthSecret() *corev1.Secret {
	return &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "model-auth", Namespace: "test"}, Data: map[string][]byte{"api-key": []byte("key")}}
}

// catalogSubAgentTemplates returns a root that names one catalog model and hands
// off to a reviewer AgentTemplate that names another.
func catalogSubAgentTemplates(rootModel, reviewerModel string) (root, reviewer *v1alpha3.AgentTemplate) {
	reviewer = &v1alpha3.AgentTemplate{
		ObjectMeta: metav1.ObjectMeta{Name: "reviewer", Namespace: "test"},
		Spec:       v1alpha3.AgentTemplateSpec{ModelConfig: &v1alpha3.ModelConfigReference{Kind: new("Model"), Name: reviewerModel}, SystemPrompt: "review"},
	}
	root = catalogModelTemplate(v1alpha3.ModelConfigReference{Kind: new("Model"), Name: rootModel})
	root.Spec.Tools = []v1alpha3.ToolBinding{{SubAgent: &v1alpha3.SubAgentToolBinding{
		Name: "reviewer", Description: "reviews", TemplateRef: &corev1.LocalObjectReference{Name: reviewer.Name},
	}}}
	return root, reviewer
}

func catalogModelHarness() *v1alpha3.Harness {
	return &v1alpha3.Harness{
		ObjectMeta: metav1.ObjectMeta{Name: "kagent", Namespace: "test"},
		Spec: v1alpha3.HarnessSpec{
			Kagent: &v1alpha3.KagentHarness{},
			Substrate: v1alpha3.RuntimeSubstratePolicy{
				WorkerPoolRef: v1alpha3.WorkerPoolReference{Name: "default"}, SnapshotPolicy: v1alpha3.RuntimeSnapshotPolicy{Location: "snapshots"},
			},
		},
	}
}

func catalogModelTemplate(ref v1alpha3.ModelConfigReference) *v1alpha3.AgentTemplate {
	return &v1alpha3.AgentTemplate{
		ObjectMeta: metav1.ObjectMeta{Name: "agent", Namespace: "test"},
		Spec:       v1alpha3.AgentTemplateSpec{ModelConfig: &ref, SystemPrompt: "help"},
	}
}
