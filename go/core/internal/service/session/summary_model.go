package session

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/openai/openai-go/v3"
	adkmodel "google.golang.org/adk/v2/model"
	"google.golang.org/genai"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kagent-dev/kagent/go/adk/pkg/models"
	"github.com/kagent-dev/kagent/go/api/v1alpha3"
)

// summaryMaxOutputTokens fits a recapMaxChars recap; titles stop far sooner.
const summaryMaxOutputTokens = 600

// summaryErrorChars caps the provider error message added to a failure.
const summaryErrorChars = 300

// modelConfigSummaryModel calls the ModelConfig the admin chose for summaries.
// It reads the ModelConfig and its API key Secret on each call, so edits apply
// without a restart, and the key never leaves the control plane. The client is
// rebuilt only when either object's resource version changes.
type modelConfigSummaryModel struct {
	kube client.Reader
	ref  types.NamespacedName

	mu      sync.Mutex
	version string
	llm     adkmodel.LLM
}

func NewModelConfigSummaryModel(kube client.Reader, ref types.NamespacedName) SummaryModel {
	return &modelConfigSummaryModel{kube: kube, ref: ref}
}

func (m *modelConfigSummaryModel) Generate(ctx context.Context, prompt string) (string, error) {
	config := &v1alpha3.ModelConfig{}
	if err := m.kube.Get(ctx, m.ref, config); err != nil {
		return "", fmt.Errorf("read ModelConfig %s: %w", m.ref, err)
	}
	llm, err := m.client(ctx, config)
	if err != nil {
		return "", err
	}
	request := &adkmodel.LLMRequest{
		Contents: []*genai.Content{genai.NewContentFromText(prompt, genai.RoleUser)},
		Config:   &genai.GenerateContentConfig{MaxOutputTokens: summaryMaxOutputTokens},
	}
	var reply strings.Builder
	for response, err := range llm.GenerateContent(ctx, request, false) {
		// The OpenAI SDK's error text is only the status, so add the API's message.
		if apiErr := (*openai.Error)(nil); errors.As(err, &apiErr) && apiErr.Message != "" {
			message := []rune(apiErr.Message)
			return "", fmt.Errorf("%w: %s", err, string(message[:min(len(message), summaryErrorChars)]))
		}
		if err != nil {
			return "", err
		}
		if response == nil || response.Content == nil {
			continue
		}
		for _, part := range response.Content.Parts {
			if part != nil && !part.Thought {
				reply.WriteString(part.Text)
			}
		}
	}
	return reply.String(), nil
}

// client returns the cached client, or builds one when the ModelConfig or its Secret changed.
func (m *modelConfigSummaryModel) client(ctx context.Context, config *v1alpha3.ModelConfig) (adkmodel.LLM, error) {
	apiKey, secretVersion, err := m.apiKey(ctx, config)
	if err != nil {
		return nil, err
	}
	version := config.ResourceVersion + "/" + secretVersion
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.llm != nil && m.version == version {
		return m.llm, nil
	}
	// The client outlives this call, so it must not inherit the call's deadline.
	llm, err := summaryLLM(context.WithoutCancel(ctx), config, apiKey)
	if err != nil {
		return nil, err
	}
	m.llm, m.version = llm, version
	return llm, nil
}

// apiKey returns the key and its Secret's resource version.
func (m *modelConfigSummaryModel) apiKey(ctx context.Context, config *v1alpha3.ModelConfig) (string, string, error) {
	if config.Spec.APIKeySecret == "" {
		return "", "", nil
	}
	secret := &corev1.Secret{}
	key := types.NamespacedName{Namespace: config.Namespace, Name: config.Spec.APIKeySecret}
	if err := m.kube.Get(ctx, key, secret); err != nil {
		return "", "", fmt.Errorf("read API key Secret %s: %w", key, err)
	}
	value, ok := secret.Data[config.Spec.APIKeySecretKey]
	if !ok {
		return "", "", fmt.Errorf("secret %s does not contain key %q", key, config.Spec.APIKeySecretKey)
	}
	return string(value), secret.ResourceVersion, nil
}

// summaryLLM builds the ADK client for providers that take an explicit key.
// Custom CA files are not supported: they are mounted only in agent pods.
func summaryLLM(ctx context.Context, config *v1alpha3.ModelConfig, apiKey string) (adkmodel.LLM, error) {
	spec := config.Spec
	if ptr.Deref(spec.TokenPassthrough, false) {
		return nil, fmt.Errorf("ModelConfig %s/%s uses token passthrough, which session summaries cannot use", config.Namespace, config.Name)
	}
	timeout := summaryCallTimeout
	transport := models.TransportConfig{Headers: spec.DefaultHeaders, Timeout: &timeout}
	maxTokens := int64(summaryMaxOutputTokens)
	switch spec.Provider {
	case v1alpha3.ModelProviderOpenAI:
		// Current OpenAI models reject max_tokens; a ModelConfig that sets maxTokens keeps it.
		openAI := &models.OpenAIConfig{TransportConfig: transport, Model: spec.Model, APIKey: apiKey, MaxCompletionTokens: &maxTokens}
		if spec.OpenAI != nil {
			openAI.BaseUrl = spec.OpenAI.BaseURL
			openAI.APIFormat = string(ptr.Deref(spec.OpenAI.APIFormat, ""))
			if spec.OpenAI.MaxTokens > 0 {
				openAI.MaxTokens, openAI.MaxCompletionTokens = &maxTokens, nil
			}
		}
		return models.NewOpenAIModel(ctx, openAI)
	case v1alpha3.ModelProviderAnthropic:
		anthropic := &models.AnthropicConfig{TransportConfig: transport, Model: spec.Model, APIKey: apiKey, MaxTokens: &maxTokens}
		if spec.Anthropic != nil {
			anthropic.BaseUrl = spec.Anthropic.BaseURL
		}
		return models.NewAnthropicModel(ctx, anthropic)
	case v1alpha3.ModelProviderGemini:
		gemini := models.GeminiConfig{TransportConfig: transport, Model: spec.Model, APIKey: apiKey}
		if spec.Gemini != nil {
			gemini.BaseURL = ptr.Deref(spec.Gemini.BaseURL, "")
		}
		return models.NewGeminiModel(ctx, gemini)
	case v1alpha3.ModelProviderOllama:
		ollama := &models.OllamaConfig{TransportConfig: transport, Model: spec.Model, APIKey: apiKey,
			Options: map[string]string{"num_predict": fmt.Sprint(summaryMaxOutputTokens)}}
		if spec.Ollama != nil {
			ollama.Host = spec.Ollama.Host
		}
		return models.NewOllamaModel(ctx, ollama)
	default:
		return nil, fmt.Errorf("session summaries do not support the %s provider", spec.Provider)
	}
}
