package translator_test

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	atev1 "go.ate.dev/substrate/api/infra/k8s/ate/v1"
	"istio.io/istio/pkg/kube/krt"
	"istio.io/istio/pkg/kube/krt/krttest"
	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-api/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	runtimeconfig "github.com/kagent-dev/kagent/go/adk/pkg/config"
	configv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/config/v1"
	"github.com/kagent-dev/kagent/go/api/v1alpha3"
	"github.com/kagent-dev/kagent/go/core/internal/egress"
	"github.com/kagent-dev/kagent/go/core/internal/substrate"
	"github.com/kagent-dev/kagent/go/core/internal/translator"
	byotranslator "github.com/kagent-dev/kagent/go/core/internal/translator/byo"
	claudetranslator "github.com/kagent-dev/kagent/go/core/internal/translator/claude"
	codextranslator "github.com/kagent-dev/kagent/go/core/internal/translator/codex"
	kagenttranslator "github.com/kagent-dev/kagent/go/core/internal/translator/kagent"
	"github.com/kagent-dev/kagent/go/core/pkg/egresspolicy"
	"github.com/kagent-dev/kagent/go/pkg/tracing"
)

func modelConfig() *v1alpha3.ModelConfig {
	return &v1alpha3.ModelConfig{
		ObjectMeta: metav1.ObjectMeta{Name: "default-model", Namespace: "test"},
		Spec:       v1alpha3.ModelConfigSpec{Provider: v1alpha3.ModelProviderOpenAI, Model: "gpt-4o"},
	}
}

func TestCompileAgentPreservesWorkloadOverrides(t *testing.T) {
	for _, tt := range []struct {
		name    string
		command []string
		args    []string
	}{
		{name: "image defaults"},
		{name: "command", command: []string{"/runtime"}},
		{name: "args", args: []string{"--verbose"}},
		{name: "go args", args: []string{"--log-level", "debug"}},
		{name: "go command and args", command: []string{"/app"}, args: []string{"--log-level", "debug", "--host", "0.0.0.0"}},
		{name: "python static", command: []string{"kagent-adk"}, args: []string{"static", "--host", "0.0.0.0", "--port", "8080"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			harness := &v1alpha3.Harness{
				ObjectMeta: metav1.ObjectMeta{Name: "kagent", Namespace: "test"},
				Spec: v1alpha3.HarnessSpec{
					Kagent: &v1alpha3.KagentHarness{},

					Workload: v1alpha3.HarnessWorkload{
						Image:   new("example.com/runtime@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"),
						Command: slices.Clone(tt.command), Args: slices.Clone(tt.args),
					},
					Substrate: v1alpha3.RuntimeSubstratePolicy{
						WorkerPoolRef: v1alpha3.WorkerPoolReference{Name: "default"}, SnapshotPolicy: v1alpha3.RuntimeSnapshotPolicy{Location: "snapshots"},
					},
				},
			}
			template := &v1alpha3.AgentTemplate{
				ObjectMeta: metav1.ObjectMeta{Name: "agent", Namespace: "test"},
				Spec:       v1alpha3.AgentTemplateSpec{ModelConfig: &v1alpha3.ModelConfigReference{Name: "default-model"}, SystemPrompt: "help"},
			}
			original := harness.DeepCopy()
			result, err := compiler(t, modelConfig(), harness).CompileAgent(t.Context(), inlineAgent(harness, template))
			require.NoError(t, err)
			require.Equal(t, tt.command, result.Command)
			require.Equal(t, tt.args, result.Args)
			var process configv1.ADKConfig
			require.NoError(t, runtimeconfig.Unmarshal(result.ConfigJSON, &process))
			require.Equal(t, uint32(80), process.Runtime.GetPort())
			for _, variable := range result.Environment {
				require.NotEqual(t, "KAGENT_A2A_GRPC_ADDRESS", variable.Name)
			}

			revisionID, err := result.Digest()
			require.NoError(t, err)
			if len(tt.command) > 0 || len(tt.args) > 0 {
				withoutOverrides := result.Revision
				withoutOverrides.Command = nil
				withoutOverrides.Args = nil
				defaultID, err := withoutOverrides.Digest()
				require.NoError(t, err)
				require.NotEqual(t, defaultID, revisionID, "workload overrides must affect revision identity")
			}
			bundle, err := result.BootstrapBundle(revisionID)
			require.NoError(t, err)
			actorTemplate, err := substrate.ActorTemplateForRevision(&result.Revision, revisionID, bundle, "")
			require.NoError(t, err)
			require.Len(t, actorTemplate.Containers, 1)
			container := actorTemplate.Containers[0]
			require.Equal(t, tt.command, container.Command)
			require.Equal(t, tt.args, container.Args)

			if len(result.Command) > 0 {
				result.Command[0] = "changed"
			}
			if len(result.Args) > 0 {
				result.Args[0] = "changed"
			}
			require.Equal(t, original, harness, "compiled overrides must not alias the source Harness")
			require.Equal(t, tt.command, container.Command, "container command must not alias the compiled revision")
			require.Equal(t, tt.args, container.Args, "container args must not alias the compiled revision")
		})
	}
}

func TestCompileAgentActorCapabilities(t *testing.T) {
	compile := func(t *testing.T, securityContext *v1alpha3.HarnessSecurityContext) (*translator.CompileResult, translator.RevisionID) {
		t.Helper()
		harness := &v1alpha3.Harness{
			ObjectMeta: metav1.ObjectMeta{Namespace: "test", Name: "kagent"},
			Spec: v1alpha3.HarnessSpec{
				Kagent:          &v1alpha3.KagentHarness{},
				Workload:        v1alpha3.HarnessWorkload{Image: new("example.com/agent@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")},
				SecurityContext: securityContext,
				Substrate: v1alpha3.RuntimeSubstratePolicy{
					WorkerPoolRef: v1alpha3.WorkerPoolReference{Name: "default"}, SnapshotPolicy: v1alpha3.RuntimeSnapshotPolicy{Location: "snapshots"},
				},
			},
		}
		template := &v1alpha3.AgentTemplate{
			ObjectMeta: metav1.ObjectMeta{Namespace: "test", Name: "assistant"},
			Spec:       v1alpha3.AgentTemplateSpec{ModelConfig: &v1alpha3.ModelConfigReference{Name: "default-model"}, SystemPrompt: "help"},
		}
		model := modelConfig()
		model.Spec.APIKeySecret, model.Spec.APIKeySecretKey = "model-auth", "api-key"
		secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "test", Name: "model-auth"}, Data: map[string][]byte{"api-key": []byte("secret")}}
		original := harness.DeepCopy()

		result, err := compiler(t, model, harness, secret).CompileAgent(t.Context(), inlineAgent(harness, template))
		require.NoError(t, err)
		require.Equal(t, original, harness, "compiling must not change the Harness it reads")
		digest, err := result.Digest()
		require.NoError(t, err)
		return result, digest
	}
	capabilities := func(add, drop []corev1.Capability) *v1alpha3.HarnessSecurityContext {
		return &v1alpha3.HarnessSecurityContext{Capabilities: &v1alpha3.HarnessCapabilities{Add: add, Drop: drop}}
	}
	_, defaultDigest := compile(t, nil)

	for _, scenario := range []struct {
		name            string
		securityContext *v1alpha3.HarnessSecurityContext
	}{
		{name: "without a security context"},
		{name: "with an empty security context", securityContext: &v1alpha3.HarnessSecurityContext{}},
		{name: "with empty capabilities", securityContext: capabilities(nil, nil)},
	} {
		t.Run("Given a Harness "+scenario.name+", when its agent is compiled, assert that the revision is the one compiled before the field existed", func(t *testing.T) {
			result, digest := compile(t, scenario.securityContext)

			require.Empty(t, result.AddCapabilities)
			require.Empty(t, result.DropCapabilities)
			require.Equal(t, defaultDigest, digest)
		})
	}

	t.Run("Given a Harness that adds and drops capabilities out of order and twice, when its agent is compiled, assert that the revision carries each name once and sorted", func(t *testing.T) {
		result, digest := compile(t, capabilities(
			[]corev1.Capability{"SETUID", "SETGID", "SETUID"},
			[]corev1.Capability{"NET_BIND_SERVICE", "KILL", "KILL"},
		))

		require.Equal(t, []string{"SETGID", "SETUID"}, result.AddCapabilities)
		require.Equal(t, []string{"KILL", "NET_BIND_SERVICE"}, result.DropCapabilities)
		require.NotEqual(t, defaultDigest, digest, "capabilities must make a different revision")
	})

	t.Run("Given two Harnesses that list the same capabilities in a different order, when their agents are compiled, assert that the revisions are the same", func(t *testing.T) {
		_, first := compile(t, capabilities([]corev1.Capability{"SETUID", "SETGID"}, []corev1.Capability{"ALL"}))

		_, second := compile(t, capabilities([]corev1.Capability{"SETGID", "SETUID"}, []corev1.Capability{"ALL"}))

		require.Equal(t, first, second)
	})
}

func TestCompileAgentPinsAgentPluginSources(t *testing.T) {
	embeddingModel := modelConfig()
	embeddingModel.Name = "embedding-model"
	embeddingModel.Spec.Model = "text-embedding-3-small"
	embeddingModel.Spec.TLS = &v1alpha3.TLSConfig{DisableVerify: true}
	harness := &v1alpha3.Harness{
		ObjectMeta: metav1.ObjectMeta{Name: "kagent", Namespace: "test"},
		Spec: v1alpha3.HarnessSpec{
			Kagent: &v1alpha3.KagentHarness{Memory: &v1alpha3.KagentHarnessMemory{
				ModelConfigRef: v1alpha3.ModelConfigReference{Name: embeddingModel.Name}, TTLDays: 7,
			}},

			Workload: v1alpha3.HarnessWorkload{
				Image:   new("example.com/kagent@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"),
				Command: []string{"kagent-adk", "static"}, Args: []string{"--host", "0.0.0.0"},
			},
			Substrate: v1alpha3.RuntimeSubstratePolicy{
				WorkerPoolRef: v1alpha3.WorkerPoolReference{Name: "default"}, SnapshotPolicy: v1alpha3.RuntimeSnapshotPolicy{Location: "snapshots"},
			},
		},
	}
	template := &v1alpha3.AgentTemplate{
		ObjectMeta: metav1.ObjectMeta{Name: "helper", Namespace: "test"},
		Spec: v1alpha3.AgentTemplateSpec{
			ModelConfig: &v1alpha3.ModelConfigReference{Name: "default-model"},
			Skills: []v1alpha3.AgentTemplateSkill{
				{Name: "review", Source: v1alpha3.ArtifactSource{
					OCI: "ghcr.io/acme/review@sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
				}},
				{Name: "summary", Source: v1alpha3.ArtifactSource{
					OCI: "acme/summary@sha256:dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd",
				}},
			},
			Plugins: []v1alpha3.PluginBundle{
				{
					Source: v1alpha3.ArtifactSource{Git: &v1alpha3.GitArtifact{
						URL: "https://github.com/acme/plugin", Commit: "cccccccccccccccccccccccccccccccccccccccc",
					}},
					Skills: []string{"deploy"},
				},
				{Source: v1alpha3.ArtifactSource{Bucket: &v1alpha3.BucketArtifact{S3: v1alpha3.S3Object{
					Endpoint: "https://objects.example.com", Bucket: "plugins", Key: "plugin.zip", VersionID: "version-1",
				}}}},
			},
		},
	}
	spec, err := compiler(t, modelConfig(), embeddingModel, harness).CompileAgent(context.Background(), inlineAgent(harness, template))
	if err != nil {
		t.Fatal(err)
	}
	require.Equal(t, harness.Spec.Workload.Command, spec.Command)
	require.Equal(t, harness.Spec.Workload.Args, spec.Args)
	var config configv1.ADKConfig
	if err := runtimeconfig.Unmarshal(spec.ConfigJSON, &config); err != nil {
		t.Fatal(err)
	}
	// The driver is part of the assertion, not incidental. The Python runtime opens
	// this URL with an asyncio engine and refuses a bare `sqlite:` one, so dropping
	// the driver leaves an actor that never serves /readyz — which surfaces as a
	// harness stuck in ResumeGoldenActor rather than as anything naming this line.
	if config.Agent.SessionDbUrl != "sqlite+aiosqlite:////data/sessions.db" {
		t.Fatalf("session DB URL = %q", config.Agent.SessionDbUrl)
	}
	if config.Agent.Memory == nil || config.Agent.Memory.TtlDays != 7 || config.Agent.Memory.Embedding == nil || config.Agent.Memory.Embedding.TlsInsecureSkipVerify == nil || !*config.Agent.Memory.Embedding.TlsInsecureSkipVerify {
		t.Fatalf("compiled memory config = %#v", config.Agent.Memory)
	}
	plugins := config.Agent.AgentPlugins
	if plugins == nil || len(plugins.Skills) != 2 || len(plugins.Plugins) != 2 || plugins.Plugins[0].Source.GetGit().Commit != "cccccccccccccccccccccccccccccccccccccccc" {
		t.Fatalf("compiled Agent Plugins config = %#v", plugins)
	}
	for _, host := range []string{"https://github.com:443", "https://objects.example.com:443"} {
		if !slices.Contains(spec.EgressDestinations, host) {
			t.Fatalf("egress destinations %v do not contain %q", spec.EgressDestinations, host)
		}
	}
	require.NotContains(t, spec.EgressDestinations, "https://ghcr.io:443")
	require.NotContains(t, spec.EgressDestinations, "https://registry-1.docker.io:443")
	require.Len(t, spec.SkillImages, 2)
}

func remoteMCPServer(name, url string) *v1alpha3.RemoteMCPServer {
	return &v1alpha3.RemoteMCPServer{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "test"}, Spec: v1alpha3.RemoteMCPServerSpec{
		URL: url, Protocol: v1alpha3.RemoteMCPServerProtocolStreamableHttp,
	}}
}

var testHarnessImages = &configv1.HarnessImagesConfig{
	Kagent: "example.com/kagent@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
	Codex:  "example.com/codex@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
	Claude: "example.com/claude@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
}

func compiler(t *testing.T, objects ...any) *translator.Compiler {
	t.Helper()
	return compilerWithImages(t, testHarnessImages, objects...)
}

func compilerWithImages(t *testing.T, images *configv1.HarnessImagesConfig, objects ...any) *translator.Compiler {
	t.Helper()
	return compilerWithImagesAndSettings(t, images, testRuntimeDefaults(), objects...)
}

func compilerWithImagesAndSettings(t *testing.T, images *configv1.HarnessImagesConfig, settings *configv1.RuntimeDefaultsConfig, objects ...any) *translator.Compiler {
	t.Helper()
	collections := mockCollections(t, append(objects, defaultWorkerPool())...)
	ctx := krt.TestingDummyContext{}
	return translator.NewCompiler(ctx, collections, map[translator.HarnessType]translator.HarnessCompiler{
		translator.HarnessTypeKagent: kagenttranslator.NewCompiler(ctx, collections, settings),
		translator.HarnessTypeCodex:  codextranslator.NewCompiler(ctx, collections, settings),
		translator.HarnessTypeClaude: claudetranslator.NewCompiler(ctx, collections, settings),
		translator.HarnessTypeBYO:    byotranslator.NewCompiler(ctx, collections, settings),
	}, images, settings)
}

func defaultWorkerPool() *atev1.WorkerPool {
	return &atev1.WorkerPool{ObjectMeta: metav1.ObjectMeta{Namespace: "test", Name: "default"}}
}

func mockCollections(t *testing.T, objects ...any) translator.Collections {
	t.Helper()
	mock := krttest.NewMock(t, objects)
	collections := translator.Collections{
		Namespaces:       krttest.GetMockCollection[translator.NamespaceObservation](mock),
		EgressPolicies:   krttest.GetMockCollection[*v1alpha3.EgressPolicy](mock),
		AgentTemplates:   krttest.GetMockCollection[*v1alpha3.AgentTemplate](mock),
		Harnesses:        krttest.GetMockCollection[*v1alpha3.Harness](mock),
		RemoteMCPServers: krttest.GetMockCollection[*v1alpha3.RemoteMCPServer](mock),
		ConfigMaps:       krttest.GetMockCollection[*corev1.ConfigMap](mock),
		Secrets:          krttest.GetMockCollection[*corev1.Secret](mock),
		WorkerPools:      krttest.GetMockCollection[*atev1.WorkerPool](mock),
	}
	models := krttest.GetMockCollection[*v1alpha3.ModelConfig](mock)
	resolved := make([]any, 0, len(models.List()))
	for _, model := range models.List() {
		value, err := translator.ResolveModelConfig(krt.TestingDummyContext{}, collections, model)
		require.NoError(t, err)
		resolved = append(resolved, *value)
	}
	resolvedMock := krttest.NewMock(t, resolved)
	collections.ResolvedModelConfigs = krttest.GetMockCollection[translator.ResolvedModelConfig](resolvedMock)
	return collections
}

func TestCompileAgentResolvesWorkerPoolSandboxClass(t *testing.T) {
	for _, harnessType := range []translator.HarnessType{
		translator.HarnessTypeKagent, translator.HarnessTypeCodex, translator.HarnessTypeClaude, translator.HarnessTypeBYO,
	} {
		t.Run(string(harnessType), func(t *testing.T) {
			harness := &v1alpha3.Harness{
				ObjectMeta: metav1.ObjectMeta{Namespace: "test", Name: string(harnessType)},
				Spec: v1alpha3.HarnessSpec{

					Workload: v1alpha3.HarnessWorkload{Image: new("example.com/agent@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")},
					Substrate: v1alpha3.RuntimeSubstratePolicy{
						WorkerPoolRef: v1alpha3.WorkerPoolReference{Name: "selected"}, SnapshotPolicy: v1alpha3.RuntimeSnapshotPolicy{Location: "snapshots"},
					},
				},
			}
			template := &v1alpha3.AgentTemplate{
				ObjectMeta: metav1.ObjectMeta{Namespace: "test", Name: "assistant"},
				Spec:       v1alpha3.AgentTemplateSpec{ModelConfig: &v1alpha3.ModelConfigReference{Name: "default-model"}, SystemPrompt: "help"},
			}
			model := modelConfig()
			model.Spec.APIKeySecret, model.Spec.APIKeySecretKey = "model-auth", "api-key"
			switch harnessType {
			case translator.HarnessTypeKagent:
				harness.Spec.Kagent = &v1alpha3.KagentHarness{}
			case translator.HarnessTypeCodex:
				harness.Spec.Codex = &v1alpha3.CodexHarness{}
				model.Spec.OpenAI = &v1alpha3.OpenAIConfig{APIFormat: new(v1alpha3.OpenAIAPIFormatResponses)}
				responses := v1alpha3.OpenAIAPIFormatResponses
				model.Spec.OpenAI = &v1alpha3.OpenAIConfig{APIFormat: &responses}
			case translator.HarnessTypeClaude:
				harness.Spec.Claude = &v1alpha3.ClaudeHarness{}
				model.Spec.Provider, model.Spec.Model = v1alpha3.ModelProviderAnthropic, "claude-sonnet-4-5"
			case translator.HarnessTypeBYO:
				harness.Spec.BYO = &v1alpha3.BYOHarness{}
				harness.Spec.Workload.Command = []string{"/agent"}
				template.Spec.ModelConfig = nil
			}
			originalHarness, originalTemplate := harness.DeepCopy(), template.DeepCopy()
			var baseline *translator.CompileResult
			var defaultDigest translator.RevisionID
			for _, tt := range []struct {
				name    string
				class   atev1.SandboxClass
				missing bool
			}{
				{name: "default"},
				{name: "explicit gvisor", class: atev1.SandboxClassGvisor},
				{name: "microvm", class: atev1.SandboxClassMicroVM},
				{name: "back to gvisor", class: atev1.SandboxClassGvisor},
				{name: "unsupported", class: "unsupported"},
				{name: "missing", missing: true},
			} {
				t.Run(tt.name, func(t *testing.T) {
					pool := &atev1.WorkerPool{
						ObjectMeta: metav1.ObjectMeta{Namespace: "test", Name: "selected"},
						Spec:       atev1.WorkerPoolSpec{SandboxClasses: []atev1.WorkerPoolSandboxClass{{Name: tt.class}}},
					}
					originalPool := pool.DeepCopy()
					objects := []any{
						model,
						harness,
						&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "test", Name: "model-auth"}, Data: map[string][]byte{"api-key": []byte("secret")}},
						&atev1.WorkerPool{ObjectMeta: metav1.ObjectMeta{Namespace: "other", Name: "selected"}, Spec: atev1.WorkerPoolSpec{SandboxClasses: []atev1.WorkerPoolSandboxClass{{Name: atev1.SandboxClassMicroVM}}}},
						&atev1.WorkerPool{ObjectMeta: metav1.ObjectMeta{Namespace: "test", Name: "unselected"}, Spec: atev1.WorkerPoolSpec{SandboxClasses: []atev1.WorkerPoolSandboxClass{{Name: atev1.SandboxClassMicroVM}}}},
					}
					if !tt.missing {
						objects = append(objects, pool)
					}
					result, err := compiler(t, objects...).CompileAgent(t.Context(), inlineAgent(harness, template))
					require.Equal(t, originalHarness, harness)
					require.Equal(t, originalTemplate, template)
					require.Equal(t, originalPool, pool)
					if tt.missing {
						var missing *translator.WorkerPoolNotFoundError
						require.ErrorAs(t, err, &missing)
						require.Equal(t, types.NamespacedName{Namespace: "test", Name: "selected"}, missing.WorkerPool)
						require.EqualError(t, err, `WorkerPool "test/selected" not found`)
						require.Nil(t, result, "unresolved capacity must not return a partial revision")
						return
					}
					require.NoError(t, err)
					require.Equal(t, "1", result.CPU)
					require.Equal(t, "1Gi", result.Memory)
					require.Equal(t, tt.class, result.SandboxClass)
					require.Equal(t, "selected", result.WorkerPoolName)
					require.Equal(t, "test", result.WorkerPoolNamespace, "a reference without a namespace keeps hashing the Agent's namespace")
					require.Equal(t, "test", result.Namespace)
					require.Equal(t, harnessType, result.HarnessType)
					digest, err := result.Digest()
					if tt.class == "unsupported" {
						require.EqualError(t, err, `unsupported sandbox class "unsupported"`)
						require.True(t, digest.IsZero())
						return
					}
					require.NoError(t, err)
					if baseline == nil {
						baseline, defaultDigest = result, digest
					}
					if tt.class == atev1.SandboxClassMicroVM {
						require.NotEqual(t, defaultDigest, digest)
					} else {
						require.Equal(t, defaultDigest, digest)
					}
					expected := *baseline
					expected.SandboxClass = tt.class
					require.Equal(t, expected, *result, "sandbox selection must not change other compiled inputs or warnings")
				})
			}
		})
	}
}

func TestCompileAgentStructuredOutput(t *testing.T) {
	harness := &v1alpha3.Harness{
		ObjectMeta: metav1.ObjectMeta{Name: "kagent", Namespace: "test"},
		Spec: v1alpha3.HarnessSpec{
			Kagent: &v1alpha3.KagentHarness{
				Memory:     &v1alpha3.KagentHarnessMemory{ModelConfigRef: v1alpha3.ModelConfigReference{Name: "default-model"}, TTLDays: 7},
				Compaction: &v1alpha3.KagentHarnessCompaction{CompactionInterval: new(5)},
			},
			Substrate: v1alpha3.RuntimeSubstratePolicy{WorkerPoolRef: v1alpha3.WorkerPoolReference{Name: "default"}},
		},
	}
	schema := `{"type":"object","properties":{"answer":{"type":"integer"}},"required":["answer"],"additionalProperties":false}`
	configMap := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: "schemas", Namespace: "test", UID: "schemas-uid"},
		Data:       map[string]string{"answer.json": schema},
	}
	child := &v1alpha3.AgentTemplate{
		ObjectMeta: metav1.ObjectMeta{Name: "child", Namespace: "test", Labels: map[string]string{"runtime": "kagent"}},
		Spec: v1alpha3.AgentTemplateSpec{
			ModelConfig: &v1alpha3.ModelConfigReference{Name: "default-model"},
			// A child contract is intentionally not resolved while this template is nested.
			OutputSchema: &apiextensionsv1.JSON{Raw: []byte(`{"type":"object","oneOf":[]}`)},
		},
	}
	root := &v1alpha3.AgentTemplate{
		ObjectMeta: metav1.ObjectMeta{Name: "root", Namespace: "test", Labels: map[string]string{"runtime": "kagent"}},
		Spec: v1alpha3.AgentTemplateSpec{
			ModelConfig:      &v1alpha3.ModelConfigReference{Name: "default-model"},
			OutputSchemaFrom: &v1alpha3.ConfigMapKeyReference{Name: configMap.Name, Key: "answer.json"},
			Tools: []v1alpha3.ToolBinding{{SubAgent: &v1alpha3.SubAgentToolBinding{
				Name: "child", Description: "delegate", TemplateRef: &corev1.LocalObjectReference{Name: child.Name},
			}}},
		},
	}

	revision, err := compiler(t, modelConfig(), configMap, child, harness).CompileAgent(t.Context(), inlineAgent(harness, root))
	require.NoError(t, err)
	var config configv1.ADKConfig
	require.NoError(t, runtimeconfig.Unmarshal(revision.ConfigJSON, &config))
	require.JSONEq(t, schema, string(config.Agent.Output.JsonSchema))
	require.Len(t, config.Agent.Output.Sha256, 64)
	require.Len(t, config.Agent.SubAgents, 1)
	require.Nil(t, config.Agent.SubAgents[0].Output)
	require.Equal(t, int64(7), config.Agent.Memory.TtlDays)
	require.Equal(t, int64(5), *config.Agent.ContextConfig.Compaction.CompactionInterval)
	require.Equal(t, "sqlite+aiosqlite:////data/sessions.db", config.Agent.SessionDbUrl)
	require.Nil(t, config.Agent.SubAgents[0].Memory)
	require.Nil(t, config.Agent.SubAgents[0].ContextConfig)
	require.Empty(t, config.Agent.SubAgents[0].SessionDbUrl)
	require.Contains(t, string(revision.Provenance), `"kind":"ConfigMap"`)
	require.Equal(t, []string{"application/json"}, revision.AgentCard.DefaultOutputModes)
	original, err := revision.Digest()
	require.NoError(t, err)
	configMap.Data["answer.json"] = `{"type":"object","properties":{"changed":{"type":"string"}}}`
	changed, err := compiler(t, modelConfig(), configMap, child, harness).CompileAgent(t.Context(), inlineAgent(harness, root))
	require.NoError(t, err)
	updated, err := changed.Digest()
	require.NoError(t, err)
	require.NotEqual(t, original, updated, "resolved ConfigMap contents must still affect compiled runtime identity")
}

func TestCompileAgentOutputSchemaFromStringFormat(t *testing.T) {
	harness := &v1alpha3.Harness{
		ObjectMeta: metav1.ObjectMeta{Name: "kagent", Namespace: "test"},
		Spec: v1alpha3.HarnessSpec{
			Kagent:    &v1alpha3.KagentHarness{},
			Substrate: v1alpha3.RuntimeSubstratePolicy{WorkerPoolRef: v1alpha3.WorkerPoolReference{Name: "default"}},
		},
	}
	root := &v1alpha3.AgentTemplate{
		ObjectMeta: metav1.ObjectMeta{Name: "root", Namespace: "test", Labels: map[string]string{"runtime": "kagent"}},
		Spec: v1alpha3.AgentTemplateSpec{
			ModelConfig:      &v1alpha3.ModelConfigReference{Name: "default-model"},
			OutputSchemaFrom: &v1alpha3.ConfigMapKeyReference{Name: "schemas", Key: "ticket.json"},
		},
	}
	for _, tt := range []struct {
		name    string
		schema  string
		wantErr string
	}{
		{
			name:   "format and pattern",
			schema: `{"type":"object","properties":{"due":{"type":"string","format":"date-time"},"ticket":{"type":"string","pattern":"^OPS-[0-9]+$"}},"required":["due","ticket"],"additionalProperties":false}`,
		},
		{
			name:   "nullable type list with format",
			schema: `{"type":"object","properties":{"due":{"type":["string","null"],"format":"date-time"}},"required":["due"],"additionalProperties":false}`,
		},
		{
			name:    "format on nullable integer",
			schema:  `{"type":"object","properties":{"count":{"type":["integer","null"],"format":"date"}}}`,
			wantErr: "invalid output schema",
		},
		{
			name:    "unsupported format",
			schema:  `{"type":"object","properties":{"site":{"type":"string","format":"uri"}}}`,
			wantErr: "invalid output schema",
		},
		{
			name:    "word boundary pattern",
			schema:  `{"type":"object","properties":{"code":{"type":"string","pattern":"\\b[A-Z]{3}\\b"}}}`,
			wantErr: "uses a word boundary",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			configMap := &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{Name: "schemas", Namespace: "test", UID: "schemas-uid"},
				Data:       map[string]string{"ticket.json": tt.schema},
			}
			revision, err := compiler(t, modelConfig(), configMap, harness).CompileAgent(t.Context(), inlineAgent(harness, root))
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			var config configv1.ADKConfig
			require.NoError(t, runtimeconfig.Unmarshal(revision.ConfigJSON, &config))
			require.JSONEq(t, tt.schema, string(config.Agent.Output.JsonSchema))
		})
	}
}

func TestCompileAgentOutputSchemaStrict(t *testing.T) {
	harness := &v1alpha3.Harness{
		ObjectMeta: metav1.ObjectMeta{Name: "kagent", Namespace: "test"},
		Spec: v1alpha3.HarnessSpec{
			Kagent:    &v1alpha3.KagentHarness{},
			Substrate: v1alpha3.RuntimeSubstratePolicy{WorkerPoolRef: v1alpha3.WorkerPoolReference{Name: "default"}},
		},
	}
	const optionalField = `{"type":"object","properties":{"ticket":{"type":"string"},"note":{"type":"string"}},"required":["ticket"]}`
	const closed = `{"type":"object","properties":{"ticket":{"type":"string"}},"required":["ticket"],"additionalProperties":false}`
	for _, tt := range []struct {
		name    string
		schema  string
		strict  bool
		wantErr string
	}{
		{name: "false accepts an optional field", schema: optionalField},
		{name: "true accepts a strict schema", schema: closed, strict: true},
		{name: "true rejects an optional field", schema: optionalField, strict: true, wantErr: "outputSchemaStrict"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			root := &v1alpha3.AgentTemplate{
				ObjectMeta: metav1.ObjectMeta{Name: "root", Namespace: "test", Labels: map[string]string{"runtime": "kagent"}},
				Spec: v1alpha3.AgentTemplateSpec{
					ModelConfig:        &v1alpha3.ModelConfigReference{Name: "default-model"},
					OutputSchema:       &apiextensionsv1.JSON{Raw: []byte(tt.schema)},
					OutputSchemaStrict: tt.strict,
				},
			}
			revision, err := compiler(t, modelConfig(), harness).CompileAgent(t.Context(), inlineAgent(harness, root))
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			var config configv1.ADKConfig
			require.NoError(t, runtimeconfig.Unmarshal(revision.ConfigJSON, &config))
			require.Equal(t, tt.strict, config.Agent.Model.GetOpenai().StrictOutputSchema)
		})
	}
}

func TestResolveModelConfigFoundryEndpoint(t *testing.T) {
	ref := &corev1.ConfigMapKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: "account"}, Key: "endpoint"}
	const endpoint = "https://example.services.ai.azure.com"
	for _, tt := range []struct {
		name      string
		foundry   *v1alpha3.FoundryConfig
		data      map[string]string
		endpoint  string
		failure   string
		reference bool
	}{
		{name: "inline", foundry: &v1alpha3.FoundryConfig{Endpoint: endpoint}, endpoint: endpoint},
		{name: "inline takes precedence", foundry: &v1alpha3.FoundryConfig{Endpoint: endpoint, EndpointFrom: ref}, endpoint: endpoint},
		{name: "ConfigMap", foundry: &v1alpha3.FoundryConfig{EndpointFrom: ref}, data: map[string]string{"endpoint": endpoint}, endpoint: endpoint, reference: true},
		{name: "missing ConfigMap", foundry: &v1alpha3.FoundryConfig{EndpointFrom: ref}, failure: "EndpointConfigMapNotFound", reference: true},
		{name: "missing key", foundry: &v1alpha3.FoundryConfig{EndpointFrom: ref}, data: map[string]string{}, failure: "EndpointConfigMapKeyNotFound", reference: true},
		{name: "empty endpoint", foundry: &v1alpha3.FoundryConfig{EndpointFrom: ref}, data: map[string]string{"endpoint": ""}, failure: "EndpointConfigMapKeyEmpty", reference: true},
		{name: "missing endpoint", foundry: &v1alpha3.FoundryConfig{}, failure: "InvalidProviderConfig"},
		{name: "missing provider config", failure: "InvalidProviderConfig"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			model := &v1alpha3.ModelConfig{
				ObjectMeta: metav1.ObjectMeta{Name: "foundry", Namespace: "test"},
				Spec:       v1alpha3.ModelConfigSpec{Model: "gpt-4o", Provider: v1alpha3.ModelProviderFoundry, Foundry: tt.foundry},
			}
			original := model.DeepCopy()
			objects := []any{model}
			if tt.data != nil {
				objects = append(objects, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: ref.Name, Namespace: "test"}, Data: tt.data})
			}
			resolved := mockCollections(t, objects...).ResolvedModelConfigs.List()[0]
			require.Equal(t, original, model, "resolution must not mutate its input")
			require.Equal(t, original, resolved.Config, "retain the source configuration separately")
			require.Equal(t, tt.endpoint, resolved.FoundryEndpoint)
			if tt.failure == "" {
				require.True(t, resolved.Usable())
			} else {
				require.False(t, resolved.Usable())
				require.Equal(t, tt.failure, resolved.Failure().Reason)
			}
			if tt.reference {
				require.Equal(t, []translator.ModelConfigReference{{
					NamespacedName: types.NamespacedName{Namespace: "test", Name: ref.Name}, Kind: "ConfigMap", Key: ref.Key,
				}}, resolved.References)
			} else {
				require.Empty(t, resolved.References)
			}
		})
	}
}

type testHarnessCompiler struct{ input *translator.HarnessInput }

func (c *testHarnessCompiler) Compile(_ context.Context, input *translator.HarnessInput) (*translator.CompileResult, error) {
	c.input = input
	return &translator.CompileResult{Revision: translator.Revision{AgentName: input.AgentName}}, nil
}

func TestCompilerAcceptsExternalHarnessCompiler(t *testing.T) {
	adapter := &testHarnessCompiler{}
	harness := &v1alpha3.Harness{
		ObjectMeta: metav1.ObjectMeta{Name: "codex", Namespace: "test"},
		Spec: v1alpha3.HarnessSpec{
			Codex:     &v1alpha3.CodexHarness{},
			Substrate: v1alpha3.RuntimeSubstratePolicy{WorkerPoolRef: v1alpha3.WorkerPoolReference{Name: "default"}},
		},
	}
	template := &v1alpha3.AgentTemplate{ObjectMeta: metav1.ObjectMeta{Name: "assistant", Namespace: "test"}, Spec: v1alpha3.AgentTemplateSpec{ModelConfig: &v1alpha3.ModelConfigReference{Name: "default-model"}}}
	collections := mockCollections(t, modelConfig(), defaultWorkerPool(), harness)

	revision, err := translator.NewCompiler(krt.TestingDummyContext{}, collections, map[translator.HarnessType]translator.HarnessCompiler{
		translator.HarnessTypeCodex: adapter,
	}, testHarnessImages, &configv1.RuntimeDefaultsConfig{Cpu: new("500m"), Memory: new("2Gi")}).CompileAgent(context.Background(), inlineAgent(harness, template))
	require.NoError(t, err)
	require.Equal(t, "runnable-agent", revision.AgentName)
	require.Equal(t, "500m", revision.CPU)
	require.Equal(t, "2Gi", revision.Memory)
	require.Equal(t, testHarnessImages.GetCodex(), revision.Image)
	require.Nil(t, adapter.input.Harness.Spec.Workload.Image, "adapters receive the requested spec")
	require.Equal(t, "runnable-agent", adapter.input.Root.Template.Name)
	require.Equal(t, modelConfig().Spec, adapter.input.Root.ResolvedModelConfig.Config.Spec)
}

func TestCompilerRejectsStructuredOutputForUnsupportedHarness(t *testing.T) {
	adapter := &testHarnessCompiler{}
	harness := &v1alpha3.Harness{
		ObjectMeta: metav1.ObjectMeta{Name: "codex", Namespace: "test"},
		Spec:       v1alpha3.HarnessSpec{Codex: &v1alpha3.CodexHarness{}},
	}
	collections := mockCollections(t, modelConfig(), harness)
	template := &v1alpha3.AgentTemplate{
		ObjectMeta: metav1.ObjectMeta{Name: "assistant", Namespace: "test"},
		Spec: v1alpha3.AgentTemplateSpec{
			ModelConfig:  &v1alpha3.ModelConfigReference{Name: "default-model"},
			OutputSchema: &apiextensionsv1.JSON{Raw: []byte(`{"type":"object"}`)},
		},
	}

	_, err := translator.NewCompiler(krt.TestingDummyContext{}, collections, map[translator.HarnessType]translator.HarnessCompiler{
		translator.HarnessTypeCodex: adapter,
	}, testHarnessImages, testRuntimeDefaults()).CompileAgent(context.Background(), inlineAgent(harness, template))
	require.ErrorContains(t, err, `Harness runtime "codex" does not support structured output`)
	require.Nil(t, adapter.input)
}

func TestCompilerRejectsUnusableModelConfigBeforeHarnessCompiler(t *testing.T) {
	model := modelConfig()
	model.Spec.APIKeySecret = "missing"
	model.Spec.APIKeySecretKey = "key"
	adapter := &testHarnessCompiler{}
	harness := &v1alpha3.Harness{
		ObjectMeta: metav1.ObjectMeta{Name: "codex", Namespace: "test"},
		Spec:       v1alpha3.HarnessSpec{Codex: &v1alpha3.CodexHarness{}},
	}
	template := &v1alpha3.AgentTemplate{ObjectMeta: metav1.ObjectMeta{Name: "assistant", Namespace: "test"}, Spec: v1alpha3.AgentTemplateSpec{ModelConfig: &v1alpha3.ModelConfigReference{Name: model.Name}}}
	collections := mockCollections(t, model, harness)

	_, err := translator.NewCompiler(krt.TestingDummyContext{}, collections, map[translator.HarnessType]translator.HarnessCompiler{
		translator.HarnessTypeCodex: adapter,
	}, testHarnessImages, testRuntimeDefaults()).CompileAgent(context.Background(), inlineAgent(harness, template))
	require.ErrorContains(t, err, `resolve ModelConfig "test/default-model": secret missing not found`)
	require.Nil(t, adapter.input)
}

func TestCompilerPermitsBYOWithoutModelConfig(t *testing.T) {
	adapter := &testHarnessCompiler{}
	harness := &v1alpha3.Harness{ObjectMeta: metav1.ObjectMeta{Name: "byo", Namespace: "test"}, Spec: v1alpha3.HarnessSpec{
		BYO:       &v1alpha3.BYOHarness{},
		Workload:  v1alpha3.HarnessWorkload{Image: new("example.com/byo@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")},
		Substrate: v1alpha3.RuntimeSubstratePolicy{WorkerPoolRef: v1alpha3.WorkerPoolReference{Name: "default"}},
	}}
	template := &v1alpha3.AgentTemplate{ObjectMeta: metav1.ObjectMeta{Name: "assistant", Namespace: "test"}}

	_, err := translator.NewCompiler(krt.TestingDummyContext{}, mockCollections(t, defaultWorkerPool(), harness), map[translator.HarnessType]translator.HarnessCompiler{
		translator.HarnessTypeBYO: adapter,
	}, testHarnessImages, testRuntimeDefaults()).CompileAgent(context.Background(), inlineAgent(harness, template))
	require.NoError(t, err)
	require.Nil(t, adapter.input.Root.ResolvedModelConfig)
}

func gatewayCredentialHarness() *v1alpha3.Harness {
	return &v1alpha3.Harness{
		ObjectMeta: metav1.ObjectMeta{Name: "kagent", Namespace: "test"},
		Spec: v1alpha3.HarnessSpec{
			Kagent:   &v1alpha3.KagentHarness{},
			Workload: v1alpha3.HarnessWorkload{Image: new("example.com/kagent@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")},
			Substrate: v1alpha3.RuntimeSubstratePolicy{
				WorkerPoolRef:  v1alpha3.WorkerPoolReference{Name: "default"},
				SnapshotPolicy: v1alpha3.RuntimeSnapshotPolicy{Location: "snapshots"},
			},
		},
	}
}

// A Vertex AI ModelConfig with a service account key compiles for the kagent
// harness: the key is bound on the Google access-token provider class for the
// gateway to exchange, the runtime skips Google authentication of its own, and
// nothing of the key reaches the revision.
func TestCompileAgentBindsVertexAIAtGateway(t *testing.T) {
	vertex := v1alpha3.BaseVertexAIConfig{ProjectID: "project", Location: "us-east5"}
	for _, tt := range []struct {
		name string
		spec v1alpha3.ModelConfigSpec
	}{
		{"Gemini", v1alpha3.ModelConfigSpec{Provider: v1alpha3.ModelProviderGeminiVertexAI, Model: "gemini-2.5-pro", GeminiVertexAI: &v1alpha3.GeminiVertexAIConfig{BaseVertexAIConfig: vertex}}},
		{"Anthropic", v1alpha3.ModelConfigSpec{Provider: v1alpha3.ModelProviderAnthropicVertexAI, Model: "claude-sonnet-4-5@20250929", AnthropicVertexAI: &v1alpha3.AnthropicVertexAIConfig{BaseVertexAIConfig: vertex}}},
	} {
		for _, authority := range []struct {
			name, set, want string
			data            string
			wantErr         string
		}{
			// k8s.io would set the stored service account key as the bearer token.
			{"default authority", "", "", `{"type":"service_account","private_key":"private-key-must-not-be-serialized"}`, "set runtimeDefaults.modelCredentialAuthorities." + string(tt.spec.Provider)},
			{"minting authority", "tokens.example.com", "tokens.example.com", `{"type":"service_account","private_key":"private-key-must-not-be-serialized"}`, ""},
		} {
			t.Run(tt.name+"/"+authority.name, func(t *testing.T) {
				secret := &corev1.Secret{
					ObjectMeta: metav1.ObjectMeta{Name: "vertex-auth", Namespace: "test"},
					Data:       map[string][]byte{"credentials.json": []byte(authority.data)},
				}
				model := &v1alpha3.ModelConfig{ObjectMeta: metav1.ObjectMeta{Name: "default-model", Namespace: "test"}, Spec: tt.spec}
				model.Spec.APIKeySecret, model.Spec.APIKeySecretKey = secret.Name, "credentials.json"
				settings := testRuntimeDefaults()
				if authority.set != "" {
					settings.ModelCredentialAuthorities = map[string]string{string(tt.spec.Provider): authority.set}
				}
				harness := gatewayCredentialHarness()
				template := &v1alpha3.AgentTemplate{
					ObjectMeta: metav1.ObjectMeta{Name: "helper", Namespace: "test"},
					Spec:       v1alpha3.AgentTemplateSpec{ModelConfig: &v1alpha3.ModelConfigReference{Name: model.Name}, SystemPrompt: "help"},
				}
				spec, err := compilerWithImagesAndSettings(t, testHarnessImages, settings, model, secret, harness).CompileAgent(t.Context(), inlineAgent(harness, template))
				if authority.wantErr != "" {
					require.ErrorContains(t, err, authority.wantErr)
					return
				}
				require.NoError(t, err)
				require.Equal(t, []egress.Credential{{
					Origin: "https://us-east5-aiplatform.googleapis.com:443", Header: "authorization", Prefix: "Bearer ",
					URI: "ate-secret://" + authority.want + "/default/test/vertex-auth/credentials.json",
				}}, spec.Credentials)
				environment := map[string]string{}
				for _, variable := range spec.Environment {
					require.Nil(t, variable.ValueFrom, "%s is unresolved", variable.Name)
					environment[variable.Name] = variable.Value
				}
				require.Equal(t, "true", environment["KAGENT_SKIP_VERTEX_AUTH"])
				require.NotContains(t, environment, "GOOGLE_APPLICATION_CREDENTIALS")
				require.Contains(t, spec.EgressDestinations, "https://us-east5-aiplatform.googleapis.com:443")
				require.NotContains(t, spec.EgressDestinations, "https://oauth2.googleapis.com:443")
				require.False(t, bytes.Contains(spec.ConfigJSON, []byte("must-not-be-serialized")) || bytes.Contains(spec.Provenance, []byte("must-not-be-serialized")), "runtime revision contains credential material")
			})
		}
	}
}

// Credentials the runtime would have to sign or exchange itself have no
// gateway binding, so the compiler refuses them rather than placing them in
// the runtime.
func TestCompileAgentRejectsRuntimeSigningCredentials(t *testing.T) {
	for _, tt := range []struct {
		name string
		spec v1alpha3.ModelConfigSpec
		data map[string][]byte
	}{
		{
			name: "Bedrock IAM keys",
			spec: v1alpha3.ModelConfigSpec{Provider: v1alpha3.ModelProviderBedrock, Model: "us.anthropic.claude-sonnet-4-5-20250929-v1:0", Bedrock: &v1alpha3.BedrockConfig{Region: "us-east-1"}},
			data: map[string][]byte{"AWS_ACCESS_KEY_ID": []byte("access"), "AWS_SECRET_ACCESS_KEY": []byte("secret")},
		},
		{
			name: "SAP AI Core client credentials",
			spec: v1alpha3.ModelConfigSpec{Provider: v1alpha3.ModelProviderSAPAICore, Model: "gpt-4o", SAPAICore: &v1alpha3.SAPAICoreConfig{BaseURL: "https://api.ai.example.com", ResourceGroup: "default", AuthURL: "https://auth.example.com"}},
			data: map[string][]byte{"client_id": []byte("client"), "client_secret": []byte("secret")},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "model-auth", Namespace: "test"}, Data: tt.data}
			model := &v1alpha3.ModelConfig{ObjectMeta: metav1.ObjectMeta{Name: "default-model", Namespace: "test"}, Spec: tt.spec}
			model.Spec.APIKeySecret = secret.Name
			harness := gatewayCredentialHarness()
			template := &v1alpha3.AgentTemplate{
				ObjectMeta: metav1.ObjectMeta{Name: "helper", Namespace: "test"},
				Spec:       v1alpha3.AgentTemplateSpec{ModelConfig: &v1alpha3.ModelConfigReference{Name: model.Name}, SystemPrompt: "help"},
			}
			_, err := compiler(t, model, secret, harness).CompileAgent(t.Context(), inlineAgent(harness, template))
			var validation *translator.ValidationError
			require.ErrorAs(t, err, &validation)
			require.ErrorContains(t, err, "cannot use gateway header injection")
		})
	}
}

func TestCompileAgentInjectsCredentialsAtGateway(t *testing.T) {
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "mcp-auth", Namespace: "test"},
		Data:       map[string][]byte{"token": []byte("Bearer top-secret")},
	}
	secondSecret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "second-mcp-auth", Namespace: "test"},
		Data:       map[string][]byte{"token": []byte("Bearer another-secret")},
	}
	server := remoteMCPServer("remote", "https://mcp.example.com/mcp")
	server.Spec.HeadersFrom = []v1alpha3.ValueRef{{
		Name: "Authorization",
		ValueFrom: &v1alpha3.ValueSource{
			Type: v1alpha3.SecretValueSource, Name: secret.Name, Key: "token",
		},
	}}
	secondServer := remoteMCPServer("second-remote", "https://second-mcp.example.com/mcp")
	secondServer.Spec.HeadersFrom = []v1alpha3.ValueRef{{
		Name: "Authorization",
		ValueFrom: &v1alpha3.ValueSource{
			Type: v1alpha3.SecretValueSource, Name: secondSecret.Name, Key: "token",
		},
	}}
	harness := &v1alpha3.Harness{
		ObjectMeta: metav1.ObjectMeta{Name: "kagent", Namespace: "test"},
		Spec: v1alpha3.HarnessSpec{
			Kagent: &v1alpha3.KagentHarness{},

			Workload: v1alpha3.HarnessWorkload{Image: new("example.com/kagent@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")},
			Substrate: v1alpha3.RuntimeSubstratePolicy{
				WorkerPoolRef:  v1alpha3.WorkerPoolReference{Name: "default"},
				SnapshotPolicy: v1alpha3.RuntimeSnapshotPolicy{Location: "snapshots"},
			},
		},
	}
	template := &v1alpha3.AgentTemplate{
		ObjectMeta: metav1.ObjectMeta{Name: "helper", Namespace: "test"},
		Spec: v1alpha3.AgentTemplateSpec{
			ModelConfig:  &v1alpha3.ModelConfigReference{Name: "default-model"},
			SystemPrompt: "help",
			Tools: []v1alpha3.ToolBinding{{MCP: &v1alpha3.MCPToolBinding{
				Server: v1alpha3.MCPServerReference{Kind: new("RemoteMCPServer"), Name: server.Name},
				Tools:  []string{"lookup"},
			}}, {MCP: &v1alpha3.MCPToolBinding{
				Server: v1alpha3.MCPServerReference{Kind: new("RemoteMCPServer"), Name: secondServer.Name},
				Tools:  []string{"search"},
			}}},
		},
	}
	compiler := compiler(t, modelConfig(), server, secondServer, secret, secondSecret, harness)
	spec, err := compiler.CompileAgent(context.Background(), inlineAgent(harness, template))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(spec.ConfigJSON, secret.Data["token"]) || bytes.Contains(spec.Provenance, secret.Data["token"]) {
		t.Fatal("runtime revision contains credential value")
	}
	if count := bytes.Count(spec.Provenance, []byte(`"kind":"Secret"`)); count != 0 {
		t.Fatalf("provenance contains %d Secret entries, want 0: %s", count, spec.Provenance)
	}
	if !bytes.Contains(spec.ConfigJSON, []byte("__KAGENT_ENV[KAGENT_CREDENTIAL_")) {
		t.Fatalf("config does not contain credential placeholder: %s", spec.ConfigJSON)
	}
	foundSecretValues := map[string]bool{}
	for _, variable := range spec.Environment {
		if variable.ValueFrom != nil {
			t.Fatalf("runtime revision environment contains unresolved valueFrom: %+v", variable)
		}
		foundSecretValues[variable.Value] = true
	}
	if foundSecretValues[string(secret.Data["token"])] || foundSecretValues[string(secondSecret.Data["token"])] {
		t.Fatal("credential leaked into runtime environment")
	}
	require.True(t, foundSecretValues[translator.CredentialPlaceholder])
	require.Len(t, spec.Credentials, 2)
	firstDigest, err := spec.Digest()
	require.NoError(t, err)
	rotated := secret.DeepCopy()
	rotated.UID = "replacement-secret"
	rotated.Data["token"] = []byte("rotated-token")
	rotatedCompiler := translator.NewCompiler(krt.TestingDummyContext{}, mockCollections(t, modelConfig(), server, secondServer, rotated, secondSecret, defaultWorkerPool(), harness), map[translator.HarnessType]translator.HarnessCompiler{
		translator.HarnessTypeKagent: kagenttranslator.NewCompiler(krt.TestingDummyContext{}, mockCollections(t, modelConfig(), server, secondServer, rotated, secondSecret), testRuntimeDefaults()),
	}, testHarnessImages, testRuntimeDefaults())
	next, err := rotatedCompiler.CompileAgent(t.Context(), inlineAgent(harness, template))
	require.NoError(t, err)
	nextDigest, err := next.Digest()
	require.NoError(t, err)
	require.Equal(t, firstDigest, nextDigest, "gateway credential rotation must not change runtime revision")
	if !slices.Equal(spec.EgressDestinations, []string{"http://kagent-controller.kagent:8083", "https://api.openai.com:443", "https://mcp.example.com:443", "https://second-mcp.example.com:443"}) {
		t.Fatalf("egress destinations = %v", spec.EgressDestinations)
	}
}

func TestCompileAgentSharedADKConfig(t *testing.T) {
	harness := &v1alpha3.Harness{
		ObjectMeta: metav1.ObjectMeta{Name: "kagent", Namespace: "test"},
		Spec: v1alpha3.HarnessSpec{
			Kagent:    &v1alpha3.KagentHarness{},
			Workload:  v1alpha3.HarnessWorkload{Image: new("example.com/kagent@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")},
			Substrate: v1alpha3.RuntimeSubstratePolicy{WorkerPoolRef: v1alpha3.WorkerPoolReference{Name: "default"}, SnapshotPolicy: v1alpha3.RuntimeSnapshotPolicy{Location: "snapshots"}},
		},
	}
	child := &v1alpha3.AgentTemplate{
		ObjectMeta: metav1.ObjectMeta{Name: "researcher", Namespace: "test", Labels: map[string]string{"runtime": "kagent"}},
		Spec: v1alpha3.AgentTemplateSpec{
			ModelConfig: &v1alpha3.ModelConfigReference{Name: "default-model"}, Description: "template description", SystemPrompt: "research carefully",
			Tools: []v1alpha3.ToolBinding{{MCP: &v1alpha3.MCPToolBinding{
				Server: v1alpha3.MCPServerReference{Kind: new("RemoteMCPServer"), Name: "search"}, Tools: []string{"lookup"},
			}}},
			Skills: []v1alpha3.AgentTemplateSkill{{Name: "review", Source: v1alpha3.ArtifactSource{
				OCI: "ghcr.io/acme/review@sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
			}}},
		},
	}
	root := &v1alpha3.AgentTemplate{
		ObjectMeta: metav1.ObjectMeta{Name: "coordinator", Namespace: "test", Labels: map[string]string{"runtime": "kagent"}},
		Spec: v1alpha3.AgentTemplateSpec{
			ModelConfig: &v1alpha3.ModelConfigReference{Name: "default-model"}, SystemPrompt: "coordinate",
			Skills: child.Spec.Skills,
			Plugins: []v1alpha3.PluginBundle{{Source: v1alpha3.ArtifactSource{Git: &v1alpha3.GitArtifact{
				URL: "https://github.com/acme/plugin", Commit: "cccccccccccccccccccccccccccccccccccccccc",
			}}}},
			Tools: []v1alpha3.ToolBinding{{SubAgent: &v1alpha3.SubAgentToolBinding{
				Name: "web_researcher", Description: "research the web", TemplateRef: &corev1.LocalObjectReference{Name: child.Name},
			}}},
		},
	}

	var commonConfig []byte
	for _, kind := range []string{"kagent", "byo"} {
		t.Run(kind, func(t *testing.T) {
			runtimeHarness := harness.DeepCopy()
			if kind == "byo" {
				runtimeHarness.Spec.Kagent = nil
				runtimeHarness.Spec.BYO = &v1alpha3.BYOHarness{}
				runtimeHarness.Spec.Workload.Command = []string{"/app"}
			}
			policy, secret := egressPolicy()
			agent := inlineAgent(runtimeHarness, root)
			agent.Spec.EgressPolicyRefs = []v1alpha3.EgressPolicyReference{{Name: policy.Name}}
			revision, err := compiler(t, modelConfig(), child, runtimeHarness, policy, secret, remoteMCPServer("search", "https://search.example.com/mcp")).CompileAgent(context.Background(), agent)
			require.NoError(t, err)
			var config configv1.ADKConfig
			require.NoError(t, runtimeconfig.Unmarshal(revision.ConfigJSON, &config))
			require.Len(t, config.Agent.SubAgents, 1)
			require.Equal(t, "web_researcher", config.Agent.SubAgents[0].Name)
			require.Equal(t, "research the web", config.Agent.SubAgents[0].Description)
			require.Equal(t, "research carefully", config.Agent.SubAgents[0].Instruction)
			require.Equal(t, []string{"lookup"}, config.Agent.SubAgents[0].HttpTools[0].Tools)
			require.Equal(t, "review", config.Agent.SubAgents[0].AgentPlugins.Skills[0].Name)
			require.NotContains(t, revision.EgressDestinations, "https://tickets.example.com:443")
			require.Contains(t, revision.EgressDestinations, "https://search.example.com:443")
			require.NotContains(t, revision.EgressDestinations, "https://ghcr.io:443")
			require.Equal(t, []translator.SkillImage{translator.SkillImage(child.Spec.Skills[0].Source.OCI)}, revision.SkillImages)
			require.Equal(t, revision.SkillImages[0].MountPath(), config.Agent.SubAgents[0].AgentPlugins.Skills[0].Source.GetDirectory())
			require.Equal(t, config.Agent.AgentPlugins.Skills[0].Source.GetDirectory(), config.Agent.SubAgents[0].AgentPlugins.Skills[0].Source.GetDirectory())
			require.Contains(t, string(revision.Provenance), `"name":"researcher"`)

			require.Equal(t, "coordinate", config.Agent.Instruction)
			require.NotNil(t, config.Agent.Model)
			require.True(t, config.Agent.GetStream())
			require.Equal(t, "review", config.Agent.AgentPlugins.Skills[0].Name)
			require.Equal(t, "https://github.com/acme/plugin", config.Agent.AgentPlugins.Plugins[0].Source.GetGit().Url)
			require.Equal(t, "sqlite+aiosqlite:////data/sessions.db", config.Agent.SessionDbUrl)
			require.Empty(t, config.Agent.SubAgents[0].SessionDbUrl)
			require.Nil(t, config.Agent.Memory)
			require.Nil(t, config.Agent.ContextConfig)
			require.Nil(t, config.Agent.Output)
			if commonConfig == nil {
				commonConfig = revision.ConfigJSON
			} else {
				require.JSONEq(t, string(commonConfig), string(revision.ConfigJSON))
			}
		})
	}
}

func TestCompileAgentRejectsInvalidSharedTrees(t *testing.T) {
	harness := &v1alpha3.Harness{ObjectMeta: metav1.ObjectMeta{Name: "kagent", Namespace: "test"}, Spec: v1alpha3.HarnessSpec{
		Kagent: &v1alpha3.KagentHarness{},
	}}
	binding := func(name, target string) v1alpha3.ToolBinding {
		return v1alpha3.ToolBinding{SubAgent: &v1alpha3.SubAgentToolBinding{Name: name, Description: name, TemplateRef: &corev1.LocalObjectReference{Name: target}}}
	}
	template := func(name string, tools ...v1alpha3.ToolBinding) *v1alpha3.AgentTemplate {
		return &v1alpha3.AgentTemplate{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "test", Labels: map[string]string{"runtime": "kagent"}}, Spec: v1alpha3.AgentTemplateSpec{ModelConfig: &v1alpha3.ModelConfigReference{Name: "default-model"}, Tools: tools}}
	}

	t.Run("shared DAG", func(t *testing.T) {
		child := template("child")
		root := template("root", binding("first", child.Name), binding("second", child.Name))
		_, err := compiler(t, child, harness).CompileAgent(context.Background(), inlineAgent(harness, root))
		require.ErrorContains(t, err, "referenced more than once")
	})
	t.Run("cycle", func(t *testing.T) {
		root := template("root", binding("child", "child"))
		child := template("child", binding("root", root.Name))
		_, err := compiler(t, root, child, harness).CompileAgent(t.Context(), &v1alpha3.Agent{ObjectMeta: metav1.ObjectMeta{Name: "runnable-agent", Namespace: "test"}, Spec: v1alpha3.AgentSpec{
			Template:   v1alpha3.AgentTemplateSource{Ref: &corev1.LocalObjectReference{Name: root.Name}},
			HarnessRef: corev1.LocalObjectReference{Name: harness.Name},
		}})
		require.ErrorContains(t, err, "cycle")
	})
	t.Run("consecutive shared depth", func(t *testing.T) {
		root := template("root", binding("child", "child"))
		child := template("child", binding("grandchild", "grandchild"))
		grandchild := template("grandchild")
		_, err := compiler(t, child, grandchild, harness).CompileAgent(context.Background(), inlineAgent(harness, root))
		require.ErrorContains(t, err, "consecutive Shared")
	})
}

func TestCompileAgentRejectsInvalidSubagentReferences(t *testing.T) {
	harness := &v1alpha3.Harness{
		ObjectMeta: metav1.ObjectMeta{Name: "runtime", Namespace: "test"},
		Spec:       v1alpha3.HarnessSpec{Kagent: &v1alpha3.KagentHarness{}},
	}
	for _, tt := range []struct {
		name      string
		binding   v1alpha3.SubAgentToolBinding
		wantError string
	}{
		{
			name:      "missing reference",
			wantError: "requires templateRef.name",
		},
		{
			name:      "empty reference",
			binding:   v1alpha3.SubAgentToolBinding{TemplateRef: &corev1.LocalObjectReference{}},
			wantError: "requires templateRef.name",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			tt.binding.Name, tt.binding.Description = "review", "Review code"
			template := &v1alpha3.AgentTemplate{ObjectMeta: metav1.ObjectMeta{Name: "behavior", Namespace: "test"}, Spec: v1alpha3.AgentTemplateSpec{
				Tools: []v1alpha3.ToolBinding{{SubAgent: &tt.binding}},
			}}
			_, err := compiler(t, harness).CompileAgent(t.Context(), inlineAgent(harness, template))
			require.ErrorContains(t, err, tt.wantError)
			var validationError *translator.ValidationError
			require.ErrorAs(t, err, &validationError)
		})
	}
}

func TestCompileAgentRejectsInvalidSources(t *testing.T) {
	template := &v1alpha3.AgentTemplateSpec{}
	ref := &corev1.LocalObjectReference{Name: "shared"}
	for _, tt := range []struct {
		name      string
		spec      v1alpha3.AgentSpec
		wantError string
	}{
		{
			name:      "template has no source",
			spec:      v1alpha3.AgentSpec{HarnessRef: corev1.LocalObjectReference{Name: "runtime"}},
			wantError: "template requires exactly one of inline or ref",
		},
		{
			name: "template has two sources",
			spec: v1alpha3.AgentSpec{
				Template:   v1alpha3.AgentTemplateSource{Inline: template, Ref: ref},
				HarnessRef: corev1.LocalObjectReference{Name: "runtime"},
			},
			wantError: "template requires exactly one of inline or ref",
		},
		{
			name: "template ref has no name",
			spec: v1alpha3.AgentSpec{
				Template:   v1alpha3.AgentTemplateSource{Ref: &corev1.LocalObjectReference{}},
				HarnessRef: corev1.LocalObjectReference{Name: "runtime"},
			},
			wantError: "template ref.name must not be empty",
		},
		{
			name: "harness ref has no name",
			spec: v1alpha3.AgentSpec{
				Template: v1alpha3.AgentTemplateSource{Inline: template},
			},
			wantError: "harnessRef.name must not be empty",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := compiler(t).CompileAgent(t.Context(), &v1alpha3.Agent{Spec: tt.spec})
			require.ErrorContains(t, err, tt.wantError)
			var validationError *translator.ValidationError
			require.ErrorAs(t, err, &validationError)
		})
	}
}

func TestCompileAgentInlineAndReferencedTemplates(t *testing.T) {
	template := &v1alpha3.AgentTemplate{ObjectMeta: metav1.ObjectMeta{Namespace: "test", Name: "assistant", UID: "template-uid"}, Spec: v1alpha3.AgentTemplateSpec{
		ModelConfig: &v1alpha3.ModelConfigReference{Name: "default-model"}, SystemPrompt: "review code",
		Tools: []v1alpha3.ToolBinding{{SubAgent: &v1alpha3.SubAgentToolBinding{Name: "reviewer", Description: "delegate review", TemplateRef: &corev1.LocalObjectReference{Name: "child"}}}},
	}}
	child := &v1alpha3.AgentTemplate{ObjectMeta: metav1.ObjectMeta{Namespace: "test", Name: "child"}, Spec: v1alpha3.AgentTemplateSpec{ModelConfig: &v1alpha3.ModelConfigReference{Name: "default-model"}, SystemPrompt: "review security"}}
	harness := &v1alpha3.Harness{ObjectMeta: metav1.ObjectMeta{Namespace: "test", Name: "runtime", UID: "harness-uid"}, Spec: v1alpha3.HarnessSpec{
		Kagent: &v1alpha3.KagentHarness{}, Workload: v1alpha3.HarnessWorkload{Image: new("example.com/agent@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")},
		Substrate: v1alpha3.RuntimeSubstratePolicy{WorkerPoolRef: v1alpha3.WorkerPoolReference{Name: "default"}, SnapshotPolicy: v1alpha3.RuntimeSnapshotPolicy{Location: "snapshots"}},
	}}
	for _, tt := range []struct {
		name           string
		inlineTemplate bool
	}{
		{"reference", false}, {"inline", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			agent := &v1alpha3.Agent{ObjectMeta: metav1.ObjectMeta{Namespace: "test", Name: "assistant", UID: "agent-uid"}, Spec: v1alpha3.AgentSpec{
				HarnessRef: corev1.LocalObjectReference{Name: harness.Name},
			}}
			if tt.inlineTemplate {
				agent.Spec.Template.Inline = template.Spec.DeepCopy()
			} else {
				agent.Spec.Template.Ref = &corev1.LocalObjectReference{Name: template.Name}
			}
			original := agent.DeepCopy()
			c := compiler(t, modelConfig(), template, harness, child)
			result, err := c.CompileAgent(t.Context(), agent)
			require.NoError(t, err)
			require.Equal(t, "assistant", result.AgentName)
			require.Equal(t, "agent-uid", result.AgentUID)
			require.Contains(t, string(result.ConfigJSON), "review security")
			require.Equal(t, original, agent, "compilation must not mutate inline specs")
			first, err := result.Digest()
			require.NoError(t, err)
			agent.UID = "replacement-uid"
			replacement, err := c.CompileAgent(t.Context(), agent)
			require.NoError(t, err)
			second, err := replacement.Digest()
			require.NoError(t, err)
			require.NotEqual(t, first, second, "recreated Agents must not reuse the previous identity")
		})
	}
	t.Run("inline root can reference a template with the same name", func(t *testing.T) {
		agent := inlineAgent(harness, template)
		agent.Name = child.Name
		result, err := compiler(t, modelConfig(), child, harness).CompileAgent(t.Context(), agent)
		require.NoError(t, err)
		require.Contains(t, string(result.ConfigJSON), "review security")
		var provenance struct{ Inputs []struct{ Kind, Name string } }
		require.NoError(t, json.Unmarshal(result.Provenance, &provenance))
		for _, input := range provenance.Inputs {
			if input.Kind == "AgentTemplate" {
				require.Equal(t, child.Name, input.Name, "only the referenced child is a standalone template")
			}
		}
	})
	t.Run("missing local reference", func(t *testing.T) {
		agent := &v1alpha3.Agent{ObjectMeta: metav1.ObjectMeta{Namespace: "elsewhere", Name: "assistant"}, Spec: v1alpha3.AgentSpec{
			Template:   v1alpha3.AgentTemplateSource{Ref: &corev1.LocalObjectReference{Name: template.Name}},
			HarnessRef: corev1.LocalObjectReference{Name: harness.Name},
		}}
		_, err := compiler(t, template, harness).CompileAgent(t.Context(), agent)
		require.ErrorContains(t, err, "not found")
	})
}

func TestCompileAgentResolvesReferenceKinds(t *testing.T) {
	fixture := func() (*v1alpha3.Harness, *v1alpha3.AgentTemplate) {
		harness := &v1alpha3.Harness{ObjectMeta: metav1.ObjectMeta{Namespace: "test", Name: "kagent"}, Spec: v1alpha3.HarnessSpec{
			Kagent:    &v1alpha3.KagentHarness{Memory: &v1alpha3.KagentHarnessMemory{ModelConfigRef: v1alpha3.ModelConfigReference{Name: "default-model"}, TTLDays: 7}},
			Substrate: v1alpha3.RuntimeSubstratePolicy{WorkerPoolRef: v1alpha3.WorkerPoolReference{Name: "default"}},
		}}
		template := &v1alpha3.AgentTemplate{ObjectMeta: metav1.ObjectMeta{Namespace: "test", Name: "assistant"}, Spec: v1alpha3.AgentTemplateSpec{
			ModelConfig: &v1alpha3.ModelConfigReference{Name: "default-model"}, SystemPrompt: "help",
			Tools: []v1alpha3.ToolBinding{{MCP: &v1alpha3.MCPToolBinding{Server: v1alpha3.MCPServerReference{Name: "search"}}}},
		}}
		return harness, template
	}
	compile := func(t *testing.T, harness *v1alpha3.Harness, template *v1alpha3.AgentTemplate) (*translator.CompileResult, error) {
		t.Helper()
		return compiler(t, modelConfig(), remoteMCPServer("search", "https://search.example.com/mcp"), harness).CompileAgent(t.Context(), inlineAgent(harness, template))
	}
	digest := func(t *testing.T, harness *v1alpha3.Harness, template *v1alpha3.AgentTemplate) translator.RevisionID {
		t.Helper()
		result, err := compile(t, harness, template)
		require.NoError(t, err)
		id, err := result.Digest()
		require.NoError(t, err)
		return id
	}

	t.Run("Given a ModelConfig and a RemoteMCPServer, when references omit kinds, name default kinds, or come from a v1.0.x client, assert that each compiles to the same revision", func(t *testing.T) {
		harness, implicit := fixture()
		want := digest(t, harness, implicit)

		explicitHarness, explicit := fixture()
		explicit.Spec.ModelConfig.Group, explicit.Spec.ModelConfig.Kind = new("api.kagent.dev"), new("ModelConfig")
		explicit.Spec.Tools[0].MCP.Server.Group, explicit.Spec.Tools[0].MCP.Server.Kind = new("api.kagent.dev"), new("RemoteMCPServer")
		explicitHarness.Spec.Kagent.Memory.ModelConfigRef.Group, explicitHarness.Spec.Kagent.Memory.ModelConfigRef.Kind = new("api.kagent.dev"), new("ModelConfig")
		require.Equal(t, want, digest(t, explicitHarness, explicit))

		// v1.0.x Go clients wrote corev1.TypedObjectReference, which encodes apiGroup as null.
		var stored v1alpha3.AgentTemplate
		require.NoError(t, json.Unmarshal([]byte(`{"modelConfig":{"name":"default-model"},"systemPrompt":"help","tools":[{"mcp":{"server":{"apiGroup":null,"kind":"RemoteMCPServer","name":"search","namespace":""}}}]}`), &stored.Spec))
		require.Equal(t, want, digest(t, harness, &stored))
	})
	for _, tc := range []struct {
		field, want string
		mutate      func(*v1alpha3.Harness, *v1alpha3.AgentTemplate)
	}{
		{"template modelConfig", `resolve model "test/default-model": unsupported kind ModelProviderConfig.api.kagent.dev`, func(_ *v1alpha3.Harness, template *v1alpha3.AgentTemplate) {
			template.Spec.ModelConfig.Kind = new("ModelProviderConfig")
		}},
		{"MCP server", `resolve MCP server "test/search": unsupported kind RemoteMCPServer.example.com`, func(_ *v1alpha3.Harness, template *v1alpha3.AgentTemplate) {
			template.Spec.Tools[0].MCP.Server.Group, template.Spec.Tools[0].MCP.Server.Kind = new("example.com"), new("RemoteMCPServer")
		}},
		{"memory modelConfigRef", `resolve model "test/default-model": unsupported kind Model.example.com`, func(harness *v1alpha3.Harness, _ *v1alpha3.AgentTemplate) {
			harness.Spec.Kagent.Memory.ModelConfigRef.Group, harness.Spec.Kagent.Memory.ModelConfigRef.Kind = new("example.com"), new("Model")
		}},
		{"summarizer modelConfigRef", `resolve model "test/default-model": unsupported kind Model.example.com`, func(harness *v1alpha3.Harness, _ *v1alpha3.AgentTemplate) {
			harness.Spec.Kagent.Compaction = &v1alpha3.KagentHarnessCompaction{CompactionInterval: new(5), Summarizer: &v1alpha3.KagentHarnessSummarizer{
				ModelConfigRef: &v1alpha3.ModelConfigReference{Group: new("example.com"), Kind: new("Model"), Name: "default-model"},
			}}
		}},
	} {
		t.Run("Given a resolvable Agent, when the "+tc.field+" names an unsupported kind, assert that compilation fails with ErrInvalidKind", func(t *testing.T) {
			harness, template := fixture()
			tc.mutate(harness, template)
			_, err := compile(t, harness, template)
			require.ErrorIs(t, err, translator.ErrInvalidKind)
			require.ErrorContains(t, err, tc.want)
		})
	}
}

// Runtime identity also selects the ADK memory namespace. Reusing configuration
// must not merge Agents' memories or change an Agent's namespace when inlined.
func TestCompileAgentRuntimeIdentity(t *testing.T) {
	t.Setenv("OTEL_TRACES_EXPORTER", "otlp")
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "http://collector:4317")
	for _, kind := range []translator.HarnessType{
		translator.HarnessTypeKagent, translator.HarnessTypeCodex,
		translator.HarnessTypeClaude, translator.HarnessTypeBYO,
	} {
		t.Run(string(kind), func(t *testing.T) {
			model := modelConfig()
			model.Spec.APIKeySecret, model.Spec.APIKeySecretKey = "model-auth", "api-key"
			secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "test", Name: "model-auth"}, Data: map[string][]byte{"api-key": []byte("test-key")}}
			template := &v1alpha3.AgentTemplate{
				ObjectMeta: metav1.ObjectMeta{Namespace: "test", Name: "shared-context"},
				Spec:       v1alpha3.AgentTemplateSpec{ModelConfig: &v1alpha3.ModelConfigReference{Name: model.Name}, SystemPrompt: "help"},
			}
			harness := &v1alpha3.Harness{
				ObjectMeta: metav1.ObjectMeta{Namespace: "test", Name: "shared-runtime"},
				Spec: v1alpha3.HarnessSpec{
					Workload:  v1alpha3.HarnessWorkload{Image: new("example.com/runtime@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")},
					Substrate: v1alpha3.RuntimeSubstratePolicy{WorkerPoolRef: v1alpha3.WorkerPoolReference{Name: "default"}, SnapshotPolicy: v1alpha3.RuntimeSnapshotPolicy{Location: "snapshots"}},
				},
			}
			switch kind {
			case translator.HarnessTypeKagent:
				harness.Spec.Kagent = &v1alpha3.KagentHarness{Memory: &v1alpha3.KagentHarnessMemory{ModelConfigRef: v1alpha3.ModelConfigReference{Name: model.Name}}}
			case translator.HarnessTypeCodex:
				harness.Spec.Codex = &v1alpha3.CodexHarness{}
				model.Spec.OpenAI = &v1alpha3.OpenAIConfig{APIFormat: new(v1alpha3.OpenAIAPIFormatResponses)}
			case translator.HarnessTypeClaude:
				harness.Spec.Claude = &v1alpha3.ClaudeHarness{}
				model.Spec.Provider, model.Spec.Model = v1alpha3.ModelProviderAnthropic, "claude-sonnet-4-5"
			case translator.HarnessTypeBYO:
				harness.Spec.BYO = &v1alpha3.BYOHarness{}
			}
			c := compiler(t, model, template, harness, secret)
			for _, name := range []string{"finance-reviewer", "support-reviewer"} {
				for _, source := range []struct {
					name     string
					template bool
				}{
					{"reference", false}, {"inline-template", true},
				} {
					t.Run(name+"/"+source.name, func(t *testing.T) {
						agent := &v1alpha3.Agent{ObjectMeta: metav1.ObjectMeta{Namespace: "test", Name: name}, Spec: v1alpha3.AgentSpec{
							Template:   v1alpha3.AgentTemplateSource{Ref: &corev1.LocalObjectReference{Name: template.Name}},
							HarnessRef: corev1.LocalObjectReference{Name: harness.Name},
						}}
						if source.template {
							agent.Spec.Template = v1alpha3.AgentTemplateSource{Inline: template.Spec.DeepCopy()}
						}
						result, err := c.CompileAgent(t.Context(), agent)
						require.NoError(t, err)
						if kind == translator.HarnessTypeKagent || kind == translator.HarnessTypeBYO {
							var cfg configv1.ADKConfig
							require.NoError(t, runtimeconfig.Unmarshal(result.ConfigJSON, &cfg))
							require.Equal(t, name, cfg.Runtime.Name)
							require.Equal(t, agent.Namespace, cfg.Runtime.Namespace)
						} else {
							var cfg struct {
								RuntimeTelemetry tracing.RuntimeTelemetry `json:"runtime_telemetry"`
							}
							require.NoError(t, json.Unmarshal(result.ConfigJSON, &cfg))
							require.Equal(t, name, cfg.RuntimeTelemetry.AgentName)
							require.Equal(t, agent.Namespace, cfg.RuntimeTelemetry.AgentNamespace)
						}
						require.Equal(t, strings.ReplaceAll(name, "-", "_"), result.AgentCard.Name)
						if kind == translator.HarnessTypeKagent {
							var config configv1.ADKConfig
							require.NoError(t, runtimeconfig.Unmarshal(result.ConfigJSON, &config))
							require.NotNil(t, config.Agent.Memory)
						}
					})
				}
			}
		})
	}
}

// inlineAgent supplies inline behavior with a referenced Harness through the
// same public entry point as users.
func inlineAgent(harness *v1alpha3.Harness, template *v1alpha3.AgentTemplate) *v1alpha3.Agent {
	return &v1alpha3.Agent{ObjectMeta: metav1.ObjectMeta{Name: "runnable-agent", Namespace: harness.Namespace},
		Spec: v1alpha3.AgentSpec{
			Template:   v1alpha3.AgentTemplateSource{Inline: &template.Spec},
			HarnessRef: corev1.LocalObjectReference{Name: harness.Name},
		}}
}

func TestResolveModelConfigMistral(t *testing.T) {
	model := &v1alpha3.ModelConfig{
		ObjectMeta: metav1.ObjectMeta{Name: "mistral", Namespace: "test"},
		Spec: v1alpha3.ModelConfigSpec{Model: "mistral-large-latest", Provider: v1alpha3.ModelProviderMistral,
			APIKeySecret: "mistral-auth", APIKeySecretKey: "MISTRAL_API_KEY"},
	}
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "mistral-auth", Namespace: "test"}, Data: map[string][]byte{"MISTRAL_API_KEY": []byte("key")}}
	resolved := mockCollections(t, model, secret).ResolvedModelConfigs.List()[0]
	require.True(t, resolved.Usable(), "%+v", resolved.Failure())

	resolved = mockCollections(t, model).ResolvedModelConfigs.List()[0]
	require.Equal(t, "APIKeySecretNotFound", resolved.Failure().Reason)
}

func testRuntimeDefaults() *configv1.RuntimeDefaultsConfig {
	return &configv1.RuntimeDefaultsConfig{Cpu: new("1"), Memory: new("1Gi"), ControlPlaneUrl: new("http://kagent-controller.kagent:8083"), GatewayUrl: new("http://kagent-controller.kagent:8083"), Logging: &configv1.LoggingConfig{Level: new("info")}}
}

func TestRevisionDigestIncludesTokenPassthroughTargets(t *testing.T) {
	revision := translator.Revision{AgentName: "agent"}
	digest := func() translator.RevisionID {
		id, err := revision.Digest()
		require.NoError(t, err)
		return id
	}
	without := digest()
	revision.TokenPassthroughTargets = []egresspolicy.GatewayTarget{{Origin: "https://mcp.example.com:443", Header: "authorization", Prefix: "Bearer "}}
	bearer := digest()
	revision.TokenPassthroughTargets[0].Header = "x-api-key"
	require.NotEqual(t, without, bearer)
	require.NotEqual(t, bearer, digest(), "the header is part of revision identity")
}
