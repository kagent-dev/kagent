package byo

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/durationpb"
	"istio.io/istio/pkg/kube/krt"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	runtimeconfig "github.com/kagent-dev/kagent/go/adk/pkg/config"
	configv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/config/v1"
	"github.com/kagent-dev/kagent/go/api/v1alpha3"
	"github.com/kagent-dev/kagent/go/core/internal/substrate"
	"github.com/kagent-dev/kagent/go/core/internal/translator"
	kagentenv "github.com/kagent-dev/kagent/go/core/pkg/env"
)

func TestCompileOpaqueImage(t *testing.T) {
	harness := &translator.HarnessConfiguration{Name: "byo", Namespace: "test", Source: metav1.ObjectMeta{Name: "byo", Namespace: "test"}, Spec: v1alpha3.HarnessSpec{
		BYO:      &v1alpha3.BYOHarness{},
		Workload: v1alpha3.HarnessWorkload{Image: new("example.com/agent@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"), Command: []string{"/agent"}, Args: []string{"serve"}},
		Env:      []v1alpha3.RuntimeEnvVar{{Name: "MODE", Value: "production"}},
		Substrate: v1alpha3.RuntimeSubstratePolicy{
			WorkerPoolRef: v1alpha3.WorkerPoolReference{Name: "default"}, SnapshotPolicy: v1alpha3.RuntimeSnapshotPolicy{Location: "snapshots"},
		},
	}}
	template := &translator.TemplateConfiguration{Name: "custom-agent", Namespace: "test", Source: &metav1.ObjectMeta{Name: "custom-agent", Namespace: "test"}, Spec: v1alpha3.AgentTemplateSpec{
		Description: "custom A2A agent", SystemPrompt: "be helpful",
	}}

	revision, err := NewCompiler(krt.TestingDummyContext{}, translator.Collections{}, testRuntimeDefaults()).Compile(context.Background(), &translator.HarnessInput{
		AgentName: "runnable-agent",
		Harness:   harness, Root: &translator.AgentInput{Template: template, Instruction: template.Spec.SystemPrompt},
	})
	require.NoError(t, err)
	require.Equal(t, harness.Spec.Workload.Command, revision.Command)
	require.Equal(t, harness.Spec.Workload.Args, revision.Args)
	require.Equal(t, []string{"http://kagent-controller.kagent:8083"}, revision.EgressDestinations)
	require.Equal(t, []corev1.EnvVar{
		{Name: "MODE", Value: "production"},
	}, revision.Environment)

	var config configv1.ADKConfig
	require.NoError(t, runtimeconfig.Unmarshal(revision.ConfigJSON, &config))
	require.Nil(t, config.Agent.Model)
	require.Equal(t, "be helpful", config.Agent.Instruction)
	require.Equal(t, "sqlite+aiosqlite:////data/sessions.db", config.Agent.SessionDbUrl)
	require.True(t, revision.AgentCard.GetCapabilities().GetStreaming())
}

func TestCompileOpaqueImageKeepsItsOwnTelemetry(t *testing.T) {
	settings := testRuntimeDefaults()
	settings.Telemetry = &configv1.TelemetryConfig{Traces: &configv1.OTLPConfig{Endpoint: "http://collector:4317", Protocol: new("grpc")}}
	harness := &translator.HarnessConfiguration{Name: "byo", Namespace: "test", Source: metav1.ObjectMeta{Name: "byo", Namespace: "test"}, Spec: v1alpha3.HarnessSpec{
		BYO:      &v1alpha3.BYOHarness{},
		Workload: v1alpha3.HarnessWorkload{Image: new("example.com/agent@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")},
		Env: []v1alpha3.RuntimeEnvVar{
			{Name: "OTEL_SERVICE_NAME", Value: "my-langgraph"},
			{Name: "OTEL_EXPORTER_OTLP_ENDPOINT", Value: "https://otlp.example.com"},
		},
		Substrate: v1alpha3.RuntimeSubstratePolicy{
			WorkerPoolRef: v1alpha3.WorkerPoolReference{Name: "default"}, SnapshotPolicy: v1alpha3.RuntimeSnapshotPolicy{Location: "snapshots"},
		},
	}}
	template := &translator.TemplateConfiguration{Name: "custom-agent", Namespace: "test", Source: &metav1.ObjectMeta{Name: "custom-agent", Namespace: "test"}}

	revision, err := NewCompiler(krt.TestingDummyContext{}, translator.Collections{}, settings).Compile(context.Background(), &translator.HarnessInput{
		AgentName: "runnable-agent",
		Harness:   harness, Root: &translator.AgentInput{Template: template},
	})
	require.NoError(t, err)
	environment := map[string]string{}
	for _, variable := range revision.Environment {
		environment[variable.Name] = variable.Value
	}
	require.Equal(t, "my-langgraph", environment["OTEL_SERVICE_NAME"])
	require.Equal(t, "https://otlp.example.com", environment["OTEL_EXPORTER_OTLP_ENDPOINT"])
	require.Equal(t, "otlp", environment["OTEL_TRACES_EXPORTER"])
	require.Contains(t, environment["OTEL_RESOURCE_ATTRIBUTES"], "gen_ai.main_agent.name=runnable-agent")
}

func testRuntimeDefaults() *configv1.RuntimeDefaultsConfig {
	return &configv1.RuntimeDefaultsConfig{ControlPlaneUrl: new("http://kagent-controller.kagent:8083"), GatewayUrl: new("http://kagent-controller.kagent:8083"), Logging: &configv1.LoggingConfig{Level: new("info")}}
}

func TestCompiledTelemetryFitsTheActorEnvironmentBudget(t *testing.T) {
	settings := testRuntimeDefaults()
	settings.Telemetry = &configv1.TelemetryConfig{
		Traces:  &configv1.OTLPConfig{Endpoint: "http://collector:4317", Protocol: new("grpc")},
		Metrics: &configv1.OTLPConfig{Endpoint: "http://collector:4317", Protocol: new("grpc")},
		Logs:    &configv1.OTLPConfig{Endpoint: "http://collector:4317", Protocol: new("grpc")},
	}
	harness := &translator.HarnessConfiguration{Name: "byo", Namespace: "test", Source: metav1.ObjectMeta{Name: "byo", Namespace: "test"}, Spec: v1alpha3.HarnessSpec{
		BYO:       &v1alpha3.BYOHarness{},
		Workload:  v1alpha3.HarnessWorkload{Image: new("example.com/agent@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"), Command: []string{"/agent"}},
		Substrate: v1alpha3.RuntimeSubstratePolicy{WorkerPoolRef: v1alpha3.WorkerPoolReference{Name: "default"}, SnapshotPolicy: v1alpha3.RuntimeSnapshotPolicy{Location: "snapshots"}},
	}}
	// All three signals must leave room for fifteen user settings. The final
	// ActorTemplate also includes credentials/trust and bootstrap variables.
	for i := range 15 {
		harness.Spec.Env = append(harness.Spec.Env, v1alpha3.RuntimeEnvVar{Name: fmt.Sprintf("CUSTOM_%d", i), Value: "value"})
	}
	template := &translator.TemplateConfiguration{Name: "custom-agent", Namespace: "test", Source: &metav1.ObjectMeta{Name: "custom-agent", Namespace: "test"}}
	revision, err := NewCompiler(krt.TestingDummyContext{}, translator.Collections{}, settings).Compile(t.Context(), &translator.HarnessInput{
		AgentName: "runnable-agent", Harness: harness, Root: &translator.AgentInput{Template: template},
	})
	require.NoError(t, err)
	// Placement and limits normally come from the central runtime compiler.
	revision.CPU, revision.Memory = "1", "1Gi"
	id, err := revision.Digest()
	require.NoError(t, err)
	bundle, err := revision.BootstrapBundle(id)
	require.NoError(t, err)
	actor, err := substrate.ActorTemplateForRevision(&revision.Revision, id, bundle, "")
	require.NoError(t, err)
	require.Len(t, actor.GetContainers()[0].GetEnv(), 32)
	require.Contains(t, revision.EgressDestinations, "http://collector:4317")
	// Keep the actual Substrate boundary enforced after compaction.
	revision.Environment = append(revision.Environment, corev1.EnvVar{Name: "ONE_MORE", Value: "value"})
	_, err = substrate.ActorTemplateForRevision(&revision.Revision, id, bundle, "")
	require.ErrorContains(t, err, "Substrate supports at most 32")
	// A tool image list costs one variable of the same budget.
	revision.Environment = revision.Environment[:len(revision.Environment)-1]
	revision.ToolImages = []translator.ToolImage{{Name: "kubectl", Reference: "example.com/kubectl@sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"}}
	_, err = substrate.ActorTemplateForRevision(&revision.Revision, id, bundle, "")
	require.ErrorContains(t, err, "Substrate supports at most 32")
}

func TestCompileOpaqueImagePassesIdleTimeoutAsEnvironment(t *testing.T) {
	compile := func(t *testing.T, env []v1alpha3.RuntimeEnvVar) (*translator.CompileResult, error) {
		t.Helper()
		settings := testRuntimeDefaults()
		settings.IdleTimeout = durationpb.New(5 * time.Minute)
		settings.DrainTimeout = durationpb.New(20 * time.Minute)
		harness := &translator.HarnessConfiguration{Name: "byo", Namespace: "test", Source: metav1.ObjectMeta{Name: "byo", Namespace: "test"}, Spec: v1alpha3.HarnessSpec{
			BYO:      &v1alpha3.BYOHarness{},
			Workload: v1alpha3.HarnessWorkload{Image: new("example.com/agent@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"), Command: []string{"/agent"}},
			Env:      env,
			Substrate: v1alpha3.RuntimeSubstratePolicy{
				WorkerPoolRef: v1alpha3.WorkerPoolReference{Name: "default"}, SnapshotPolicy: v1alpha3.RuntimeSnapshotPolicy{Location: "snapshots"},
			},
		}}
		template := &translator.TemplateConfiguration{Name: "custom-agent", Namespace: "test", Source: &metav1.ObjectMeta{Name: "custom-agent", Namespace: "test"}, Spec: v1alpha3.AgentTemplateSpec{
			Description: "custom A2A agent", SystemPrompt: "be helpful",
		}}
		return NewCompiler(krt.TestingDummyContext{}, translator.Collections{}, settings).Compile(context.Background(), &translator.HarnessInput{
			AgentName: "runnable-agent", Harness: harness, Root: &translator.AgentInput{Template: template, Instruction: template.Spec.SystemPrompt},
		})
	}

	t.Run("Given an idle timeout default, when an opaque image compiles, assert that the timeout is an environment variable and not a config field", func(t *testing.T) {
		revision, err := compile(t, nil)

		require.NoError(t, err)
		require.Contains(t, revision.Environment, corev1.EnvVar{Name: kagentenv.RuntimeIdleTimeout.Name(), Value: "300s"})
		require.NotContains(t, string(revision.ConfigJSON), "idle_timeout", "images built before the setting reject unknown config fields")
	})

	t.Run("Given a Harness env entry for the idle timeout, when an opaque image compiles, assert that it is rejected", func(t *testing.T) {
		_, err := compile(t, []v1alpha3.RuntimeEnvVar{{Name: kagentenv.RuntimeIdleTimeout.Name(), Value: "1s"}})

		require.Error(t, err)
	})

	t.Run("Given a drain timeout default, when an opaque image compiles, assert that the timeout is an environment variable and not a config field", func(t *testing.T) {
		revision, err := compile(t, nil)

		require.NoError(t, err)
		require.Contains(t, revision.Environment, corev1.EnvVar{Name: kagentenv.RuntimeDrainTimeout.Name(), Value: "1200s"})
		require.NotContains(t, string(revision.ConfigJSON), "drain_timeout", "images built before the setting reject unknown config fields")
	})

	t.Run("Given a Harness env entry for the drain timeout, when an opaque image compiles, assert that it is rejected", func(t *testing.T) {
		_, err := compile(t, []v1alpha3.RuntimeEnvVar{{Name: kagentenv.RuntimeDrainTimeout.Name(), Value: "1s"}})

		require.ErrorContains(t, err, "config.runtimeDefaults.drainTimeout")
	})
}
