package adkconfig

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"istio.io/istio/pkg/kube/krt"
	"istio.io/istio/pkg/kube/krt/krttest"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	runtimeconfig "github.com/kagent-dev/kagent/go/adk/pkg/config"
	configv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/config/v1"
	"github.com/kagent-dev/kagent/go/api/v1alpha3"
	"github.com/kagent-dev/kagent/go/core/internal/translator"
	"github.com/kagent-dev/kagent/go/core/pkg/env"
)

func TestBuildModelStreaming(t *testing.T) {
	for _, tc := range []struct {
		name   string
		stream *bool
		want   bool
	}{
		{name: "default", want: true},
		{name: "enabled", stream: new(true), want: true},
		{name: "disabled", stream: new(false), want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			model := openAIModel("agent", "https://agent.example.com/v1")
			model.Spec.Stream = tc.stream
			collections := contextTestCollections(t, model)
			result, err := NewBuilder(krt.TestingDummyContext{}, collections).Build(t.Context(), &translator.HarnessInput{
				Harness: &translator.HarnessConfiguration{Spec: v1alpha3.HarnessSpec{Kagent: &v1alpha3.KagentHarness{}}},
				Root: &translator.AgentInput{
					Template: &translator.TemplateConfiguration{}, ResolvedModelConfig: resolvedModel(t, collections, "agent"),
				},
			})
			require.NoError(t, err)
			// The runtime consumes serialized configuration. In particular, false
			// must survive omitempty rather than reverting to the runtime default.
			payload, err := runtimeconfig.Marshal(&configv1.ADKConfig{Agent: result.Config})
			require.NoError(t, err)
			var config configv1.ADKConfig
			require.NoError(t, runtimeconfig.Unmarshal(payload, &config))
			require.NotNil(t, config.Agent.Stream)
			require.Equal(t, tc.want, config.Agent.GetStream())
		})
	}
}

func TestBuildUsesDurableSessionStore(t *testing.T) {
	result, err := NewBuilder(krt.TestingDummyContext{}, translator.Collections{}).Build(context.Background(),
		&translator.HarnessInput{
			Harness: &translator.HarnessConfiguration{Spec: v1alpha3.HarnessSpec{BYO: &v1alpha3.BYOHarness{}}},
			Root: &translator.AgentInput{Template: &translator.TemplateConfiguration{}, Shared: []translator.AgentInputBinding{{
				Name: "child", Agent: &translator.AgentInput{Template: &translator.TemplateConfiguration{}},
			}}},
		})
	require.NoError(t, err)
	require.True(t, result.Config.GetStream())
	require.Equal(t, "sqlite+aiosqlite:////data/sessions.db", result.Config.SessionDbUrl)
	require.Len(t, result.Config.SubAgents, 1)
	require.Empty(t, result.Config.SubAgents[0].SessionDbUrl)
}

func TestBuildCompaction(t *testing.T) {
	collections := contextTestCollections(t,
		openAIModel("agent", "https://agent.example.com/v1"),
		openAIModel("summarizer", "https://summarizer.example.com/v1"),
	)
	agentModel := resolvedModel(t, collections, "agent")
	template := &translator.TemplateConfiguration{
		Name: "assistant", Namespace: "test", Source: &metav1.ObjectMeta{Name: "assistant", Namespace: "test"},
		Spec: v1alpha3.AgentTemplateSpec{ModelConfig: &v1alpha3.ModelConfigReference{Name: "agent"}},
	}
	harness := func(compaction *v1alpha3.KagentHarnessCompaction) *translator.HarnessConfiguration {
		return &translator.HarnessConfiguration{
			Name: "kagent", Namespace: "test", Source: metav1.ObjectMeta{Name: "kagent", Namespace: "test"},
			Spec: v1alpha3.HarnessSpec{Kagent: &v1alpha3.KagentHarness{Compaction: compaction}},
		}
	}
	apply := func(harness *translator.HarnessConfiguration) (*Result, error) {
		builder := NewBuilder(krt.TestingDummyContext{}, collections)
		return builder.Build(context.Background(), &translator.HarnessInput{
			Harness: harness, Root: &translator.AgentInput{Template: template, ResolvedModelConfig: agentModel},
		})
	}

	t.Run("not configured", func(t *testing.T) {
		result, err := apply(harness(nil))
		require.NoError(t, err)
		require.Nil(t, result.Config.ContextConfig)
	})

	t.Run("strategies and a prompt on the agent model", func(t *testing.T) {
		result, err := apply(harness(&v1alpha3.KagentHarnessCompaction{
			CompactionInterval: new(5), OverlapSize: new(2), TokenThreshold: new(50000), EventRetentionSize: new(10),
			Summarizer: &v1alpha3.KagentHarnessSummarizer{
				ModelConfigRef: &v1alpha3.ModelConfigReference{Name: "agent"}, PromptTemplate: "Summarize.\n\n{conversation_history}",
			},
		}))
		require.NoError(t, err)
		// The agent's own model is the runtime's default summarizer, so it is
		// not repeated in the configuration.
		require.Equal(t, &configv1.ADKContextConfig{Compaction: &configv1.ADKCompressionConfig{
			CompactionInterval: new(int64(5)), OverlapSize: new(int64(2)), TokenThreshold: new(int64(50000)), EventRetentionSize: new(int64(10)),
			PromptTemplate: "Summarize.\n\n{conversation_history}",
		}}, result.Config.ContextConfig)
		require.Len(t, result.Models, 1)
	})

	t.Run("interval without overlap defaults overlap to zero", func(t *testing.T) {
		// The Harness CRD lets overlapSize be omitted, but the Python runtime's
		// ADK requires compaction_interval and overlap_size together. Go ADK
		// already treats an unset overlap as 0, so both runtimes agree.
		result, err := apply(harness(&v1alpha3.KagentHarnessCompaction{CompactionInterval: new(5)}))
		require.NoError(t, err)
		require.Equal(t, &configv1.ADKContextConfig{Compaction: &configv1.ADKCompressionConfig{
			CompactionInterval: new(int64(5)), OverlapSize: new(int64(0)),
		}}, result.Config.ContextConfig)
	})

	t.Run("token threshold alone leaves overlap unset", func(t *testing.T) {
		result, err := apply(harness(&v1alpha3.KagentHarnessCompaction{TokenThreshold: new(50000), EventRetentionSize: new(10)}))
		require.NoError(t, err)
		require.Equal(t, &configv1.ADKContextConfig{Compaction: &configv1.ADKCompressionConfig{
			TokenThreshold: new(int64(50000)), EventRetentionSize: new(int64(10)),
		}}, result.Config.ContextConfig)
	})

	t.Run("dedicated summarizer model", func(t *testing.T) {
		result, err := apply(harness(&v1alpha3.KagentHarnessCompaction{
			CompactionInterval: new(2),
			Summarizer:         &v1alpha3.KagentHarnessSummarizer{ModelConfigRef: &v1alpha3.ModelConfigReference{Name: "summarizer"}},
		}))
		require.NoError(t, err)
		summarizer := result.Config.ContextConfig.Compaction.SummarizerModel.GetOpenai()
		ok := summarizer != nil
		require.True(t, ok, "summarizer model = %T", result.Config.ContextConfig.Compaction.SummarizerModel)
		require.Equal(t, "https://summarizer.example.com/v1", summarizer.BaseUrl)
		require.Len(t, result.Models, 2)
		require.Equal(t, "summarizer", result.Models[1].Config.Name)
		require.Contains(t, result.Egress, "https://summarizer.example.com:443")
		var credentials []string
		for _, variable := range result.Environment {
			if variable.ValueFrom != nil && variable.ValueFrom.SecretKeyRef != nil {
				credentials = append(credentials, variable.ValueFrom.SecretKeyRef.Name)
			}
		}
		require.Equal(t, []string{"agent-auth", "summarizer-auth"}, credentials)
	})

	t.Run("missing summarizer model", func(t *testing.T) {
		_, err := apply(harness(&v1alpha3.KagentHarnessCompaction{
			CompactionInterval: new(2),
			Summarizer:         &v1alpha3.KagentHarnessSummarizer{ModelConfigRef: &v1alpha3.ModelConfigReference{Name: "missing"}},
		}))
		require.ErrorContains(t, err, `summarizer ModelConfig "missing"`)
	})
}

func openAIModel(name, baseURL string) *v1alpha3.ModelConfig {
	return &v1alpha3.ModelConfig{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "test"},
		Spec: v1alpha3.ModelConfigSpec{
			Provider: v1alpha3.ModelProviderOpenAI, Model: "gpt-4.1-mini",
			APIKeySecret: name + "-auth", APIKeySecretKey: env.OpenAIAPIKey.Name(),
			OpenAI: &v1alpha3.OpenAIConfig{BaseURL: baseURL},
		},
	}
}

func TestMistralEgressDestination(t *testing.T) {
	for _, test := range []struct {
		name    string
		mistral *v1alpha3.MistralConfig
		want    string
	}{
		{name: "default endpoint", want: "https://api.mistral.ai:443"},
		{name: "base URL override", mistral: &v1alpha3.MistralConfig{BaseURL: new("https://mistral.example.com/v1")}, want: "https://mistral.example.com:443"},
	} {
		t.Run(test.name, func(t *testing.T) {
			model := &v1alpha3.ModelConfig{
				ObjectMeta: metav1.ObjectMeta{Name: "mistral", Namespace: "test"},
				Spec: v1alpha3.ModelConfigSpec{
					Provider: v1alpha3.ModelProviderMistral, Model: "mistral-large-latest", Mistral: test.mistral,
				},
			}
			collections := contextTestCollections(t, model)
			result, err := NewBuilder(krt.TestingDummyContext{}, collections).Build(context.Background(),
				&translator.HarnessInput{
					Harness: &translator.HarnessConfiguration{Spec: v1alpha3.HarnessSpec{Kagent: &v1alpha3.KagentHarness{}}},
					Root: &translator.AgentInput{
						Template:            &translator.TemplateConfiguration{Name: "pi", Namespace: "test"},
						ResolvedModelConfig: resolvedModel(t, collections, "mistral"),
					}})
			require.NoError(t, err)
			require.Equal(t, []string{test.want}, result.Egress)
		})
	}
}

// TestOllamaEgressDestination covers the one provider whose endpoint is not
// reachable through the serialized model: it lives on the ModelConfig's own
// Ollama field, so the generic walk over the model never sees it. Without an
// explicit case the allowlist came back empty, which compiles into a deny-all
// Actor egress policy and fails the model call with a 403.
func TestOllamaEgressDestination(t *testing.T) {
	for _, host := range []string{"http://host.docker.internal:11434", "host.docker.internal:11434"} {
		t.Run(host, func(t *testing.T) {
			model := &v1alpha3.ModelConfig{
				ObjectMeta: metav1.ObjectMeta{Name: "ollama", Namespace: "test"},
				Spec: v1alpha3.ModelConfigSpec{
					Provider: v1alpha3.ModelProviderOllama, Model: "llama3.2",
					Ollama: &v1alpha3.OllamaConfig{Host: host},
				},
			}
			collections := contextTestCollections(t, model)
			result, err := NewBuilder(krt.TestingDummyContext{}, collections).Build(context.Background(),
				&translator.HarnessInput{
					Harness: &translator.HarnessConfiguration{Spec: v1alpha3.HarnessSpec{Kagent: &v1alpha3.KagentHarness{}}},
					Root: &translator.AgentInput{
						Template:            &translator.TemplateConfiguration{Name: "pi", Namespace: "test"},
						ResolvedModelConfig: resolvedModel(t, collections, "ollama"),
					}})
			require.NoError(t, err)
			require.Equal(t, []string{"http://host.docker.internal:11434"}, result.Egress)
		})
	}

	t.Run("no host configured", func(t *testing.T) {
		model := &v1alpha3.ModelConfig{
			ObjectMeta: metav1.ObjectMeta{Name: "ollama", Namespace: "test"},
			Spec: v1alpha3.ModelConfigSpec{
				Provider: v1alpha3.ModelProviderOllama, Model: "llama3.2",
				Ollama: &v1alpha3.OllamaConfig{},
			},
		}
		collections := contextTestCollections(t, model)
		result, err := NewBuilder(krt.TestingDummyContext{}, collections).Build(context.Background(),
			&translator.HarnessInput{
				Harness: &translator.HarnessConfiguration{Spec: v1alpha3.HarnessSpec{Kagent: &v1alpha3.KagentHarness{}}},
				Root: &translator.AgentInput{
					Template:            &translator.TemplateConfiguration{Name: "pi", Namespace: "test"},
					ResolvedModelConfig: resolvedModel(t, collections, "ollama"),
				}})
		require.NoError(t, err)
		require.Empty(t, result.Egress)
	})

	// A cloud-tagged model with a key bypasses the operator's host, so the cloud
	// host has to be allowed as well or egress policy denies the call.
	t.Run("cloud model with a secret allows api.ollama.com", func(t *testing.T) {
		model := &v1alpha3.ModelConfig{
			ObjectMeta: metav1.ObjectMeta{Name: "ollama", Namespace: "test"},
			Spec: v1alpha3.ModelConfigSpec{
				Provider: v1alpha3.ModelProviderOllama, Model: "deepseek-v4-flash:0731-cloud",
				APIKeySecret: "ollama-cloud", APIKeySecretKey: "OLLAMA_API_KEY",
				Ollama: &v1alpha3.OllamaConfig{},
			},
		}
		collections := contextTestCollections(t, model)
		result, err := NewBuilder(krt.TestingDummyContext{}, collections).Build(context.Background(),
			&translator.HarnessInput{
				Harness: &translator.HarnessConfiguration{Spec: v1alpha3.HarnessSpec{Kagent: &v1alpha3.KagentHarness{}}},
				Root: &translator.AgentInput{
					Template:            &translator.TemplateConfiguration{Name: "pi", Namespace: "test"},
					ResolvedModelConfig: resolvedModel(t, collections, "ollama"),
				}})
		require.NoError(t, err)
		require.Contains(t, result.Egress, "https://api.ollama.com:443")
	})

	// A local model must never pick up the cloud host, even with a key present:
	// that is the rerouting regression the routing rules exist to prevent.
	t.Run("local model with a key does not allow the cloud host", func(t *testing.T) {
		model := &v1alpha3.ModelConfig{
			ObjectMeta: metav1.ObjectMeta{Name: "ollama", Namespace: "test"},
			Spec: v1alpha3.ModelConfigSpec{
				Provider: v1alpha3.ModelProviderOllama, Model: "llama3.2",
				APIKeySecret: "ollama-cloud", APIKeySecretKey: "OLLAMA_API_KEY",
				Ollama: &v1alpha3.OllamaConfig{Host: "host.docker.internal:11434"},
			},
		}
		collections := contextTestCollections(t, model)
		result, err := NewBuilder(krt.TestingDummyContext{}, collections).Build(context.Background(),
			&translator.HarnessInput{
				Harness: &translator.HarnessConfiguration{Spec: v1alpha3.HarnessSpec{Kagent: &v1alpha3.KagentHarness{}}},
				Root: &translator.AgentInput{
					Template:            &translator.TemplateConfiguration{Name: "pi", Namespace: "test"},
					ResolvedModelConfig: resolvedModel(t, collections, "ollama"),
				}})
		require.NoError(t, err)
		require.Equal(t, []string{"http://host.docker.internal:11434"}, result.Egress)
	})
}

// TestBedrockEgressDestination covers the provider whose endpoint is derived
// from the region on the ModelConfig's own Bedrock field rather than from the
// serialized model. CompileCredentials binds the bearer token to that regional
// runtime origin, so the origin has to be in the allowlist or CanonicalAccess
// rejects the credential and the revision cannot be admitted.
func TestBedrockEgressDestination(t *testing.T) {
	model := &v1alpha3.ModelConfig{
		ObjectMeta: metav1.ObjectMeta{Name: "bedrock", Namespace: "test"},
		Spec: v1alpha3.ModelConfigSpec{
			Provider: v1alpha3.ModelProviderBedrock, Model: "anthropic.claude-sonnet-4-5-20250929-v1:0",
			APIKeySecret: "bedrock-auth", APIKeySecretKey: env.AWSBearerTokenBedrock.Name(),
			Bedrock: &v1alpha3.BedrockConfig{Region: "us-east-1"},
		},
	}
	collections := contextTestCollections(t, model)
	result, err := NewBuilder(krt.TestingDummyContext{}, collections).Build(context.Background(),
		&translator.HarnessInput{
			Harness: &translator.HarnessConfiguration{Spec: v1alpha3.HarnessSpec{Kagent: &v1alpha3.KagentHarness{}}},
			Root: &translator.AgentInput{
				Template:            &translator.TemplateConfiguration{Name: "pi", Namespace: "test"},
				ResolvedModelConfig: resolvedModel(t, collections, "bedrock"),
			}})
	require.NoError(t, err)
	require.Contains(t, result.Egress, "https://bedrock-runtime.us-east-1.amazonaws.com:443")
}

func contextTestCollections(t *testing.T, models ...*v1alpha3.ModelConfig) translator.Collections {
	t.Helper()
	objects := make([]any, 0, 2*len(models))
	for _, model := range models {
		objects = append(objects, model, &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: model.Spec.APIKeySecret, Namespace: model.Namespace},
			Data:       map[string][]byte{model.Spec.APIKeySecretKey: []byte("secret")},
		})
	}
	mock := krttest.NewMock(t, objects)
	collections := translator.Collections{
		ConfigMaps: krttest.GetMockCollection[*corev1.ConfigMap](mock),
		Secrets:    krttest.GetMockCollection[*corev1.Secret](mock),
	}
	// Every object given to the mock has to be consumed through a typed collection.
	modelConfigs := krttest.GetMockCollection[*v1alpha3.ModelConfig](mock)
	resolved := make([]any, 0, len(models))
	for _, model := range modelConfigs.List() {
		value, err := translator.ResolveModelConfig(krt.TestingDummyContext{}, collections, model)
		require.NoError(t, err)
		resolved = append(resolved, *value)
	}
	collections.ResolvedModelConfigs = krttest.GetMockCollection[translator.ResolvedModelConfig](krttest.NewMock(t, resolved))
	return collections
}

func resolvedModel(t *testing.T, collections translator.Collections, name string) *translator.ResolvedModelConfig {
	t.Helper()
	for _, resolved := range collections.ResolvedModelConfigs.List() {
		if resolved.Config.Name == name {
			return &resolved
		}
	}
	t.Fatalf("model %q not resolved", name)
	return nil
}

func TestBuildMemory(t *testing.T) {
	collections := contextTestCollections(t,
		openAIModel("agent", "https://agent.example.com/v1"),
		openAIModel("embedding", "https://embedding.example.com/v1"),
	)
	root := &translator.AgentInput{
		Template:            &translator.TemplateConfiguration{Name: "assistant", Namespace: "test"},
		ResolvedModelConfig: resolvedModel(t, collections, "agent"),
	}
	for _, tc := range []struct {
		name      string
		modelName string
		wantErr   string
	}{
		{name: "configured", modelName: "embedding"},
		{name: "missing model", modelName: "missing", wantErr: `resolve memory ModelConfig "missing"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			harness := &translator.HarnessConfiguration{
				Namespace: "test",
				Spec: v1alpha3.HarnessSpec{Kagent: &v1alpha3.KagentHarness{Memory: &v1alpha3.KagentHarnessMemory{
					ModelConfigRef: v1alpha3.ModelConfigReference{Name: tc.modelName}, TTLDays: 7,
				}}},
			}
			result, err := NewBuilder(krt.TestingDummyContext{}, collections).Build(t.Context(), &translator.HarnessInput{Harness: harness, Root: root})
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				require.Nil(t, result)
				return
			}
			require.NoError(t, err)
			require.Equal(t, int64(7), result.Config.Memory.TtlDays)
			require.Equal(t, "https://embedding.example.com/v1", result.Config.Memory.Embedding.BaseUrl)
			require.Len(t, result.Models, 2)
			require.Equal(t, "embedding", result.Models[1].Config.Name)
			require.Contains(t, result.Egress, "https://embedding.example.com:443")
			require.Len(t, result.Environment, 2)
			require.Equal(t, "embedding-auth", result.Environment[1].ValueFrom.SecretKeyRef.Name)
		})
	}
}

func TestBuildModelRequirements(t *testing.T) {
	collections := contextTestCollections(t, openAIModel("agent", "https://agent.example.com/v1"))
	for _, tc := range []struct {
		name       string
		byo        bool
		rootModel  bool
		childModel bool
		wantErr    bool
	}{
		{name: "kagent missing root model", childModel: true, wantErr: true},
		{name: "kagent missing child model", rootModel: true, wantErr: true},
		{name: "kagent all models", rootModel: true, childModel: true},
		{name: "BYO without models", byo: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			harness := &translator.HarnessConfiguration{Spec: v1alpha3.HarnessSpec{Kagent: &v1alpha3.KagentHarness{}}}
			if tc.byo {
				harness.Spec.Kagent, harness.Spec.BYO = nil, &v1alpha3.BYOHarness{}
			}
			child := &translator.AgentInput{Template: &translator.TemplateConfiguration{}}
			root := &translator.AgentInput{Template: &translator.TemplateConfiguration{}, Shared: []translator.AgentInputBinding{{Name: "child", Agent: child}}}
			if tc.rootModel {
				root.ResolvedModelConfig = resolvedModel(t, collections, "agent")
			}
			if tc.childModel {
				child.ResolvedModelConfig = resolvedModel(t, collections, "agent")
			}
			result, err := NewBuilder(krt.TestingDummyContext{}, collections).Build(t.Context(), &translator.HarnessInput{Harness: harness, Root: root})
			if tc.wantErr {
				require.ErrorContains(t, err, "kagent ModelConfig is required")
				require.Nil(t, result)
				return
			}
			require.NoError(t, err)
			require.Len(t, result.Config.SubAgents, 1)
		})
	}
}

// Each Ollama ModelConfig in an agent keeps its own host. The host used to be
// written to the shared OLLAMA_API_BASE variable, so the last model compiled
// (the summarizer, the memory embedder, or a shared subagent) silently moved
// every other Ollama model in the revision to its endpoint.
func TestBuildOllamaHostPerModel(t *testing.T) {
	ollamaModel := func(name, host string) *v1alpha3.ModelConfig {
		return &v1alpha3.ModelConfig{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "test"},
			Spec: v1alpha3.ModelConfigSpec{Provider: v1alpha3.ModelProviderOllama, Model: "llama3.2",
				Ollama: &v1alpha3.OllamaConfig{Host: host}},
		}
	}
	collections := contextTestCollections(t,
		ollamaModel("agent", "127.0.0.1:11434"),
		ollamaModel("summarizer", "http://127.0.0.1:11435"),
		ollamaModel("embedding", "http://127.0.0.1:11436"),
		ollamaModel("child", "http://127.0.0.1:11437"),
	)
	template := &translator.TemplateConfiguration{Name: "assistant", Namespace: "test",
		Spec: v1alpha3.AgentTemplateSpec{ModelConfig: &v1alpha3.ModelConfigReference{Name: "agent"}}}
	harness := &translator.HarnessConfiguration{Name: "kagent", Namespace: "test",
		Spec: v1alpha3.HarnessSpec{Kagent: &v1alpha3.KagentHarness{
			Compaction: &v1alpha3.KagentHarnessCompaction{
				CompactionInterval: new(2),
				Summarizer:         &v1alpha3.KagentHarnessSummarizer{ModelConfigRef: &v1alpha3.ModelConfigReference{Name: "summarizer"}},
			},
			Memory: &v1alpha3.KagentHarnessMemory{ModelConfigRef: v1alpha3.ModelConfigReference{Name: "embedding"}},
		}}}
	child := &translator.AgentInput{Template: &translator.TemplateConfiguration{Name: "child", Namespace: "test"},
		ResolvedModelConfig: resolvedModel(t, collections, "child")}

	t.Run("Given an agent, summarizer, embedder and subagent on four Ollama hosts, when the agent is built, assert that each compiled model keeps its own host and none is written to OLLAMA_API_BASE", func(t *testing.T) {
		result, err := NewBuilder(krt.TestingDummyContext{}, collections).Build(t.Context(), &translator.HarnessInput{
			Harness: harness,
			Root: &translator.AgentInput{Template: template, ResolvedModelConfig: resolvedModel(t, collections, "agent"),
				Shared: []translator.AgentInputBinding{{Name: "child", Agent: child}}},
		})
		require.NoError(t, err)

		require.Equal(t, "http://127.0.0.1:11434", result.Config.Model.GetOllama().GetHost(), "a bare host:port is normalized to http")
		require.Equal(t, "http://127.0.0.1:11435", result.Config.ContextConfig.Compaction.SummarizerModel.GetOllama().GetHost())
		require.Equal(t, "http://127.0.0.1:11436", result.Config.Memory.Embedding.BaseUrl)
		require.Len(t, result.Config.SubAgents, 1)
		require.Equal(t, "http://127.0.0.1:11437", result.Config.SubAgents[0].Model.GetOllama().GetHost())
		for _, variable := range result.Environment {
			require.NotEqual(t, env.OllamaAPIBase.Name(), variable.Name, "per-model hosts must not collapse into one shared variable")
		}
		for _, origin := range []string{"http://127.0.0.1:11434", "http://127.0.0.1:11435", "http://127.0.0.1:11436", "http://127.0.0.1:11437"} {
			require.Contains(t, result.Egress, origin)
		}
	})

	t.Run("Given an Ollama host written with an uppercase scheme, when the agent is built, assert that the compiled host and the egress origin keep the real hostname", func(t *testing.T) {
		upper := contextTestCollections(t, ollamaModel("agent", "HTTP://gpu:11434"))
		result, err := NewBuilder(krt.TestingDummyContext{}, upper).Build(t.Context(), &translator.HarnessInput{
			Harness: &translator.HarnessConfiguration{Spec: v1alpha3.HarnessSpec{Kagent: &v1alpha3.KagentHarness{}}},
			Root:    &translator.AgentInput{Template: &translator.TemplateConfiguration{}, ResolvedModelConfig: resolvedModel(t, upper, "agent")},
		})
		require.NoError(t, err)
		require.Equal(t, "http://gpu:11434", result.Config.Model.GetOllama().GetHost())
		require.Equal(t, []string{"http://gpu:11434"}, result.Egress)
	})

	t.Run("Given an Ollama model without a host, when the agent is built, assert that the compiled model has no host so the runtime keeps its cloud and local routing", func(t *testing.T) {
		local := contextTestCollections(t, ollamaModel("agent", ""))
		result, err := NewBuilder(krt.TestingDummyContext{}, local).Build(t.Context(), &translator.HarnessInput{
			Harness: &translator.HarnessConfiguration{Spec: v1alpha3.HarnessSpec{Kagent: &v1alpha3.KagentHarness{}}},
			Root:    &translator.AgentInput{Template: &translator.TemplateConfiguration{}, ResolvedModelConfig: resolvedModel(t, local, "agent")},
		})
		require.NoError(t, err)
		require.NotNil(t, result.Config.Model.GetOllama())
		require.Empty(t, result.Config.Model.GetOllama().GetHost())
		require.Empty(t, result.Environment)
	})
}

func TestProviderBaseURLEgress(t *testing.T) {
	scenarios := []struct {
		name string
		spec v1alpha3.ModelConfigSpec
		want string
	}{
		{
			name: "Given an OpenAI model without a baseUrl, when the agent is built, assert that only the public OpenAI host is allowed",
			spec: v1alpha3.ModelConfigSpec{Provider: v1alpha3.ModelProviderOpenAI, Model: "gpt-4"},
			want: "https://api.openai.com:443",
		},
		{
			name: "Given an OpenAI model with a baseUrl, when the agent is built, assert that only the baseUrl origin is allowed",
			spec: v1alpha3.ModelConfigSpec{
				Provider: v1alpha3.ModelProviderOpenAI, Model: "gpt-4",
				OpenAI: &v1alpha3.OpenAIConfig{BaseURL: "https://litellm.internal:8000/v1"},
			},
			want: "https://litellm.internal:8000",
		},
		{
			name: "Given an Anthropic model without a baseUrl, when the agent is built, assert that only the public Anthropic host is allowed",
			spec: v1alpha3.ModelConfigSpec{Provider: v1alpha3.ModelProviderAnthropic, Model: "claude-3-7-sonnet"},
			want: "https://api.anthropic.com:443",
		},
		{
			name: "Given an Anthropic model with a baseUrl, when the agent is built, assert that only the baseUrl origin is allowed",
			spec: v1alpha3.ModelConfigSpec{
				Provider: v1alpha3.ModelProviderAnthropic, Model: "claude-3-7-sonnet",
				Anthropic: &v1alpha3.AnthropicConfig{BaseURL: "https://proxy.internal:8080"},
			},
			want: "https://proxy.internal:8080",
		},
	}
	for _, scenario := range scenarios {
		t.Run(scenario.name, func(t *testing.T) {
			model := &v1alpha3.ModelConfig{
				ObjectMeta: metav1.ObjectMeta{Name: "model", Namespace: "test"},
				Spec:       scenario.spec,
			}
			collections := contextTestCollections(t, model)

			result, err := NewBuilder(krt.TestingDummyContext{}, collections).Build(context.Background(),
				&translator.HarnessInput{
					Harness: &translator.HarnessConfiguration{Spec: v1alpha3.HarnessSpec{Kagent: &v1alpha3.KagentHarness{}}},
					Root: &translator.AgentInput{
						Template:            &translator.TemplateConfiguration{Name: "agent", Namespace: "test"},
						ResolvedModelConfig: resolvedModel(t, collections, "model"),
					}})

			require.NoError(t, err)
			require.Equal(t, []string{scenario.want}, result.Egress)
		})
	}
}
