package translator_test

import (
	"crypto/sha256"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-api/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	runtimeconfig "github.com/kagent-dev/kagent/go/adk/pkg/config"
	configv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/config/v1"
	"github.com/kagent-dev/kagent/go/api/v1alpha3"
	"github.com/kagent-dev/kagent/go/core/internal/translator"
)

const reviewSchema = `{"type":"object","properties":{"verdict":{"type":"string"}},"required":["verdict"],"additionalProperties":false}`

func TestAsToolOutputSchemaScope(t *testing.T) {
	t.Run("Given a strict inline schema, when compiling the parent, assert that only its AsTool reviewer gains a contract", func(t *testing.T) {
		harness := modeHarness("kagent")
		root, reviewer, drafter := modeTemplates(v1alpha3.SubAgentModeAsTool, false)
		reviewer.Spec.OutputSchema = &apiextensionsv1.JSON{Raw: []byte(reviewSchema)}
		reviewer.Spec.OutputSchemaStrict = true
		baseline, _ := compileMode(t, harness, v1alpha3.SubAgentModeAsTool)
		result, err := compiler(t, modelConfig(), reviewer, drafter, harness, remoteMCPServer("search", "https://search.example.com/mcp")).
			CompileAgent(t.Context(), inlineAgent(harness, root))
		require.NoError(t, err)
		var config configv1.ADKConfig
		require.NoError(t, runtimeconfig.Unmarshal(result.ConfigJSON, &config))
		require.Equal(t, baseline.AgentCard.DefaultOutputModes, result.AgentCard.DefaultOutputModes)
		require.Len(t, config.Agent.SubAgents, 2)
		child, sibling := config.Agent.SubAgents[0], config.Agent.SubAgents[1]
		for _, other := range []*configv1.ADKAgentConfig{config.Agent, sibling} {
			require.Nil(t, other.Output)
			require.False(t, other.Model.GetOpenai().GetStrictOutputSchema())
		}
		require.Equal(t, "reviewer", child.Name)
		require.Equal(t, configv1.ADKAgentMode_ADK_AGENT_MODE_AS_TOOL, child.Mode)
		require.NotNil(t, child.Output)
		require.JSONEq(t, reviewSchema, string(child.Output.JsonSchema))
		require.Equal(t, fmt.Sprintf("%x", sha256.Sum256(child.Output.JsonSchema)), child.Output.Sha256)
		require.True(t, child.Model.GetOpenai().GetStrictOutputSchema())
		require.NotEqual(t, digest(t, baseline), digest(t, result))
	})

	t.Run("Given separate parent and child contracts, when editing the child's ConfigMap, assert that only a semantic change revises the runtime", func(t *testing.T) {
		harness := modeHarness("kagent")
		root, reviewer, drafter := modeTemplates(v1alpha3.SubAgentModeAsTool, false)
		root.Spec.OutputSchema = &apiextensionsv1.JSON{Raw: []byte(`{"type":"object"}`)}
		reviewer.Spec.OutputSchemaFrom = &v1alpha3.ConfigMapKeyReference{Name: "schemas", Key: "review.json"}
		model := modelConfig()
		model.Spec.OpenAI = &v1alpha3.OpenAIConfig{APIFormat: new(v1alpha3.OpenAIAPIFormatChatCompletions), N: new(1)}
		compile := func(schema string) *translator.CompileResult {
			t.Helper()
			schemas := &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{Name: "schemas", Namespace: reviewer.Namespace, UID: "schemas-uid"},
				Data:       map[string]string{"review.json": schema},
			}
			result, err := compiler(t, model, reviewer, drafter, harness, schemas, remoteMCPServer("search", "https://search.example.com/mcp")).
				CompileAgent(t.Context(), inlineAgent(harness, root))
			require.NoError(t, err)
			return result
		}
		result := compile(reviewSchema)
		var config configv1.ADKConfig
		require.NoError(t, runtimeconfig.Unmarshal(result.ConfigJSON, &config))
		require.Equal(t, []string{"application/json"}, result.AgentCard.DefaultOutputModes)
		require.JSONEq(t, string(root.Spec.OutputSchema.Raw), string(config.Agent.GetOutput().GetJsonSchema()))
		require.JSONEq(t, reviewSchema, string(config.Agent.SubAgents[0].GetOutput().GetJsonSchema()))
		require.False(t, config.Agent.SubAgents[0].Model.GetOpenai().GetStrictOutputSchema())
		reformatted := compile("  " + reviewSchema)
		require.NotEqual(t, result.Provenance, reformatted.Provenance)
		require.Equal(t, digest(t, result), digest(t, reformatted))
		require.NotEqual(t, digest(t, result), digest(t, compile(`{"type":"object"}`)))
	})
}

func TestAsToolOutputSchemaValidation(t *testing.T) {
	scenarios := []struct {
		given   string
		harness string
		change  func(*v1alpha3.AgentTemplateSpec, *v1alpha3.ModelConfigSpec)
		want    string
	}{
		{"a BYO Harness", "byo", nil, "does not support structured output"},
		{"an Anthropic child", "kagent", func(_ *v1alpha3.AgentTemplateSpec, m *v1alpha3.ModelConfigSpec) {
			m.Provider = v1alpha3.ModelProviderAnthropic
		}, "OpenAI Chat Completions"},
		{"a Responses API child", "kagent", func(_ *v1alpha3.AgentTemplateSpec, m *v1alpha3.ModelConfigSpec) {
			m.OpenAI = &v1alpha3.OpenAIConfig{APIFormat: new(v1alpha3.OpenAIAPIFormatResponses)}
		}, "OpenAI Chat Completions"},
		{"multiple completions", "kagent", func(_ *v1alpha3.AgentTemplateSpec, m *v1alpha3.ModelConfigSpec) {
			m.OpenAI = &v1alpha3.OpenAIConfig{N: new(2)}
		}, "n=1"},
		{"no child model", "kagent", func(child *v1alpha3.AgentTemplateSpec, _ *v1alpha3.ModelConfigSpec) {
			child.ModelConfig = nil
		}, "ModelConfig is required"},
		{"an unsupported schema", "kagent", func(child *v1alpha3.AgentTemplateSpec, _ *v1alpha3.ModelConfigSpec) {
			child.OutputSchema.Raw = []byte(`{"type":"object","oneOf":[]}`)
		}, "invalid output schema"},
		{"an open strict object", "kagent", func(child *v1alpha3.AgentTemplateSpec, _ *v1alpha3.ModelConfigSpec) {
			child.OutputSchema.Raw = []byte(`{"type":"object"}`)
			child.OutputSchemaStrict = true
		}, "outputSchemaStrict"},
	}
	for _, s := range scenarios {
		t.Run("Given "+s.given+", when compiling a structured AsTool reviewer, assert that the controller reports incompatibility", func(t *testing.T) {
			harness := modeHarness(s.harness)
			root, reviewer, drafter := modeTemplates(v1alpha3.SubAgentModeAsTool, false)
			childModel := modelConfig()
			childModel.Name = "review-model"
			reviewer.Spec.ModelConfig = &v1alpha3.ModelConfigReference{Name: childModel.Name}
			reviewer.Spec.OutputSchema = &apiextensionsv1.JSON{Raw: []byte(reviewSchema)}
			if s.change != nil {
				s.change(&reviewer.Spec, &childModel.Spec)
			}
			_, err := compiler(t, modelConfig(), childModel, reviewer, drafter, harness, remoteMCPServer("search", "https://search.example.com/mcp")).
				CompileAgent(t.Context(), inlineAgent(harness, root))
			var validation *translator.ValidationError
			require.ErrorAs(t, err, &validation)
			require.ErrorContains(t, err, s.want)
		})
	}
	t.Run("Given a missing schema key, when compiling an AsTool reviewer, assert that reference resolution fails", func(t *testing.T) {
		harness := modeHarness("kagent")
		root, reviewer, drafter := modeTemplates(v1alpha3.SubAgentModeAsTool, false)
		reviewer.Spec.OutputSchemaFrom = &v1alpha3.ConfigMapKeyReference{Name: "schemas", Key: "missing"}
		schemas := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "schemas", Namespace: reviewer.Namespace}}
		_, err := compiler(t, modelConfig(), reviewer, drafter, harness, schemas, remoteMCPServer("search", "https://search.example.com/mcp")).
			CompileAgent(t.Context(), inlineAgent(harness, root))
		var validation *translator.ValidationError
		require.NotErrorAs(t, err, &validation)
		require.ErrorContains(t, err, `key "missing" not found`)
	})
}
