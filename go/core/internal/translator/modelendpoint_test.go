package translator_test

import (
	"testing"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"

	"github.com/kagent-dev/kagent/go/api/v1alpha3"
	"github.com/kagent-dev/kagent/go/core/internal/translator"
)

func TestModelEndpointWithoutAResolvedConfig(t *testing.T) {
	for _, resolved := range []*translator.ResolvedModelConfig{nil, {}} {
		address, port := translator.ModelEndpoint(resolved)
		require.Empty(t, address)
		require.Zero(t, port)
	}
}

func TestModelEndpoint(t *testing.T) {
	for _, tc := range []struct {
		name        string
		spec        v1alpha3.ModelConfigSpec
		foundry     string // the endpoint the resolver read, inline or from a ConfigMap
		wantAddress string
		wantPort    int
	}{
		{name: "openai default", spec: v1alpha3.ModelConfigSpec{Provider: v1alpha3.ModelProviderOpenAI}, wantAddress: "api.openai.com", wantPort: 443},
		{
			name:        "openai default with an empty config",
			spec:        v1alpha3.ModelConfigSpec{Provider: v1alpha3.ModelProviderOpenAI, OpenAI: &v1alpha3.OpenAIConfig{}},
			wantAddress: "api.openai.com", wantPort: 443,
		},
		{
			name:        "openai https base url",
			spec:        v1alpha3.ModelConfigSpec{Provider: v1alpha3.ModelProviderOpenAI, OpenAI: &v1alpha3.OpenAIConfig{BaseURL: "https://llm.example.com/v1"}},
			wantAddress: "llm.example.com", wantPort: 443,
		},
		{
			name:        "openai in-cluster base url with a port",
			spec:        v1alpha3.ModelConfigSpec{Provider: v1alpha3.ModelProviderOpenAI, OpenAI: &v1alpha3.OpenAIConfig{BaseURL: "http://vllm.models.svc:8000/v1"}},
			wantAddress: "vllm.models.svc", wantPort: 8000,
		},
		{
			name:        "openai plain http base url",
			spec:        v1alpha3.ModelConfigSpec{Provider: v1alpha3.ModelProviderOpenAI, OpenAI: &v1alpha3.OpenAIConfig{BaseURL: "http://gateway.internal/v1"}},
			wantAddress: "gateway.internal", wantPort: 80,
		},
		{
			name: "unparsable base url gives no endpoint",
			spec: v1alpha3.ModelConfigSpec{Provider: v1alpha3.ModelProviderOpenAI, OpenAI: &v1alpha3.OpenAIConfig{BaseURL: "http://[::1"}},
		},
		{name: "anthropic default", spec: v1alpha3.ModelConfigSpec{Provider: v1alpha3.ModelProviderAnthropic}, wantAddress: "api.anthropic.com", wantPort: 443},
		{
			name:        "anthropic base url",
			spec:        v1alpha3.ModelConfigSpec{Provider: v1alpha3.ModelProviderAnthropic, Anthropic: &v1alpha3.AnthropicConfig{BaseURL: "https://proxy.example.com"}},
			wantAddress: "proxy.example.com", wantPort: 443,
		},
		{name: "mistral default", spec: v1alpha3.ModelConfigSpec{Provider: v1alpha3.ModelProviderMistral}, wantAddress: "api.mistral.ai", wantPort: 443},
		{
			name:        "mistral base url",
			spec:        v1alpha3.ModelConfigSpec{Provider: v1alpha3.ModelProviderMistral, Mistral: &v1alpha3.MistralConfig{BaseURL: new("https://mistral.example.com/v1")}},
			wantAddress: "mistral.example.com", wantPort: 443,
		},
		{name: "gemini default", spec: v1alpha3.ModelConfigSpec{Provider: v1alpha3.ModelProviderGemini}, wantAddress: "generativelanguage.googleapis.com", wantPort: 443},
		{
			name:        "gemini base url",
			spec:        v1alpha3.ModelConfigSpec{Provider: v1alpha3.ModelProviderGemini, Gemini: &v1alpha3.GeminiConfig{BaseURL: new("https://gemini.example.com/v1beta")}},
			wantAddress: "gemini.example.com", wantPort: 443,
		},
		{
			name:        "azure openai endpoint",
			spec:        v1alpha3.ModelConfigSpec{Provider: v1alpha3.ModelProviderAzureOpenAI, AzureOpenAI: &v1alpha3.AzureOpenAIConfig{Endpoint: "https://acme.openai.azure.com"}},
			wantAddress: "acme.openai.azure.com", wantPort: 443,
		},
		{
			// Each compiled Ollama model carries its own host.
			name:        "ollama host from the spec",
			spec:        v1alpha3.ModelConfigSpec{Provider: v1alpha3.ModelProviderOllama, Ollama: &v1alpha3.OllamaConfig{Host: "ollama.models.svc:11434"}},
			wantAddress: "ollama.models.svc", wantPort: 11434,
		},
		{
			// Without a host the runtime falls back to OLLAMA_API_BASE, which the
			// spec alone does not name.
			name: "ollama without a host is not known from the spec",
			spec: v1alpha3.ModelConfigSpec{Provider: v1alpha3.ModelProviderOllama, Ollama: &v1alpha3.OllamaConfig{}},
		},
		{
			name:        "sap ai core base url",
			spec:        v1alpha3.ModelConfigSpec{Provider: v1alpha3.ModelProviderSAPAICore, SAPAICore: &v1alpha3.SAPAICoreConfig{BaseURL: "https://api.ai.example.sap", AuthURL: "https://auth.example.sap"}},
			wantAddress: "api.ai.example.sap", wantPort: 443,
		},
		{
			name: "foundry endpoint read from a ConfigMap",
			spec: v1alpha3.ModelConfigSpec{Provider: v1alpha3.ModelProviderFoundry, Foundry: &v1alpha3.FoundryConfig{
				EndpointFrom: &corev1.ConfigMapKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: "endpoints"}, Key: "foundry"},
			}},
			foundry:     "https://acme.services.ai.azure.com",
			wantAddress: "acme.services.ai.azure.com", wantPort: 443,
		},
		{
			name: "foundry endpoint not resolved",
			spec: v1alpha3.ModelConfigSpec{Provider: v1alpha3.ModelProviderFoundry, Foundry: &v1alpha3.FoundryConfig{}},
		},
		{
			name:        "bedrock region",
			spec:        v1alpha3.ModelConfigSpec{Provider: v1alpha3.ModelProviderBedrock, Bedrock: &v1alpha3.BedrockConfig{Region: "us-east-1"}},
			wantAddress: "bedrock-runtime.us-east-1.amazonaws.com", wantPort: 443,
		},
		{
			name: "vertex region",
			spec: v1alpha3.ModelConfigSpec{Provider: v1alpha3.ModelProviderGeminiVertexAI, GeminiVertexAI: &v1alpha3.GeminiVertexAIConfig{
				BaseVertexAIConfig: v1alpha3.BaseVertexAIConfig{ProjectID: "p", Location: "europe-west4"},
			}},
			wantAddress: "europe-west4-aiplatform.googleapis.com", wantPort: 443,
		},
		{
			name: "vertex multi-region location",
			spec: v1alpha3.ModelConfigSpec{Provider: v1alpha3.ModelProviderGeminiVertexAI, GeminiVertexAI: &v1alpha3.GeminiVertexAIConfig{
				BaseVertexAIConfig: v1alpha3.BaseVertexAIConfig{ProjectID: "p", Location: "us"},
			}},
			wantAddress: "aiplatform.us.rep.googleapis.com", wantPort: 443,
		},
		{
			name: "anthropic on vertex global location",
			spec: v1alpha3.ModelConfigSpec{Provider: v1alpha3.ModelProviderAnthropicVertexAI, AnthropicVertexAI: &v1alpha3.AnthropicVertexAIConfig{
				BaseVertexAIConfig: v1alpha3.BaseVertexAIConfig{ProjectID: "p", Location: "global"},
			}},
			wantAddress: "aiplatform.googleapis.com", wantPort: 443,
		},
		{name: "unknown provider", spec: v1alpha3.ModelConfigSpec{Provider: "Custom"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			address, port := translator.ModelEndpoint(&translator.ResolvedModelConfig{
				Config: &v1alpha3.ModelConfig{Spec: tc.spec}, FoundryEndpoint: tc.foundry,
			})
			require.Equal(t, tc.wantAddress, address)
			require.Equal(t, tc.wantPort, port)
		})
	}
}
