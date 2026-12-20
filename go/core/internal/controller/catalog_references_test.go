package controller

import (
	"testing"

	"github.com/stretchr/testify/require"
	atev1 "go.ate.dev/substrate/api/infra/k8s/ate/v1"
	"istio.io/istio/pkg/kube/krt"
	"istio.io/istio/pkg/kube/krt/krttest"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	kagentv1alpha3 "github.com/kagent-dev/kagent/go/api/v1alpha3"
	"github.com/kagent-dev/kagent/go/core/internal/translator"
)

func TestReconciliationCarriesCatalogReferences(t *testing.T) {
	t.Run("Given an AgentTemplate that names a catalog model and a catalog MCP server, when its Agent is compiled, assert that the reconciliation names both gateway entries", func(t *testing.T) {
		state := catalogReferenceReconciliation(t, kagentv1alpha3.AgentTemplateSpec{
			SystemPrompt: "help", ModelConfig: &kagentv1alpha3.ModelConfigReference{Kind: new("Model"), Name: "gpt-5"},
			Tools: []kagentv1alpha3.ToolBinding{{MCP: &kagentv1alpha3.MCPToolBinding{Server: kagentv1alpha3.MCPServerReference{Kind: new("MCPServer"), Name: "github"}}}},
		})

		require.Nil(t, state.CompilationFailure)
		require.NotNil(t, state.Target)
		require.Equal(t, translator.CatalogReferences{Models: []string{"gpt-5"}, MCPServers: []string{"github"}}, state.CatalogReferences)
	})

	t.Run("Given an AgentTemplate that uses a ModelConfig, when its Agent is compiled, assert that the reconciliation names no gateway entry", func(t *testing.T) {
		state := catalogReferenceReconciliation(t, kagentv1alpha3.AgentTemplateSpec{
			SystemPrompt: "help", ModelConfig: &kagentv1alpha3.ModelConfigReference{Name: "model"},
		})

		require.Nil(t, state.CompilationFailure)
		require.NotNil(t, state.Target)
		require.Equal(t, translator.CatalogReferences{}, state.CatalogReferences)
	})
}

// catalogReferenceReconciliation compiles one kagent Agent beside a keyless ModelConfig named model.
func catalogReferenceReconciliation(t *testing.T, spec kagentv1alpha3.AgentTemplateSpec) *AgentReconciliation {
	t.Helper()
	stop := make(chan struct{})
	t.Cleanup(func() { close(stop) })
	opts := krt.NewOptionsBuilder(stop, "gateway-references", nil)
	template := &kagentv1alpha3.AgentTemplate{ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "assistant"}, Spec: spec}
	runtimeHarness := harness("team-a", "kagent", nil)
	runtimeHarness.Spec.Kagent = &kagentv1alpha3.KagentHarness{}
	runtimeHarness.Spec.Workload.Image = new("example.com/agent@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
	runtimeHarness.Spec.Substrate = kagentv1alpha3.RuntimeSubstratePolicy{
		WorkerPoolRef: kagentv1alpha3.WorkerPoolReference{Name: "default"}, SnapshotPolicy: kagentv1alpha3.RuntimeSnapshotPolicy{Location: "snapshots"},
	}
	mock := krttest.NewMock(t, []any{
		template, runtimeHarness,
		&kagentv1alpha3.ModelConfig{ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "model"}, Spec: kagentv1alpha3.ModelConfigSpec{Provider: kagentv1alpha3.ModelProviderOpenAI, Model: "gpt-5"}},
		&atev1.WorkerPool{ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "default"}},
	})
	configMaps, secrets := krttest.GetMockCollection[*corev1.ConfigMap](mock), krttest.GetMockCollection[*corev1.Secret](mock)
	_, resolvedModels := newModelConfigReconciliations(krttest.GetMockCollection[*kagentv1alpha3.ModelConfig](mock), configMaps, secrets, opts)
	states := newAgentReconciliations(
		krt.NewStaticCollection(nil, []*kagentv1alpha3.Agent{testAgent(template, runtimeHarness)}, opts.WithName("Agents")...),
		translator.Collections{
			Harnesses: krttest.GetMockCollection[*kagentv1alpha3.Harness](mock), AgentTemplates: krttest.GetMockCollection[*kagentv1alpha3.AgentTemplate](mock),
			ResolvedModelConfigs: resolvedModels, ConfigMaps: configMaps, Secrets: secrets,
			RemoteMCPServers: krttest.GetMockCollection[*kagentv1alpha3.RemoteMCPServer](mock), WorkerPools: krttest.GetMockCollection[*atev1.WorkerPool](mock),
		}, krt.NewStaticCollection[AgentRuntimeObservation](nil, nil, opts.WithName("Observations")...), opts, testRuntimeDefaults(), nil,
	)
	// The ModelConfig case resolves a derived collection, so wait for the compile that sees it.
	waitFor(t, func() bool {
		state := states.GetKey("team-a/assistant")
		return state != nil && state.CompilationFailure == nil
	})
	return states.GetKey("team-a/assistant")
}
