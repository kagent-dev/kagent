package controller

import (
	"slices"

	atev1 "go.ate.dev/substrate/api/infra/k8s/ate/v1"
	"istio.io/istio/pkg/kube"
	"istio.io/istio/pkg/kube/controllers"
	"istio.io/istio/pkg/kube/kclient"
	"istio.io/istio/pkg/kube/krt"
	corev1 "k8s.io/api/core/v1"

	configv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/config/v1"
	kagentv1alpha3 "github.com/kagent-dev/kagent/go/api/v1alpha3"
	"github.com/kagent-dev/kagent/go/core/internal/translator"
)

// Collections contains shared Kubernetes inputs and compiled Agent state.
type Collections struct {
	watchNamespaces          []string
	EgressPolicies           krt.Collection[*kagentv1alpha3.EgressPolicy]
	SandboxTemplates         krt.Collection[*kagentv1alpha3.SandboxTemplate]
	Agents                   krt.Collection[*kagentv1alpha3.Agent]
	AgentTemplates           krt.Collection[*kagentv1alpha3.AgentTemplate]
	Harnesses                krt.Collection[*kagentv1alpha3.Harness]
	ModelConfigs             krt.Collection[*kagentv1alpha3.ModelConfig]
	RemoteMCPServers         krt.Collection[*kagentv1alpha3.RemoteMCPServer]
	ConfigMaps               krt.Collection[*corev1.ConfigMap]
	Secrets                  krt.Collection[*corev1.Secret]
	WorkerPools              krt.Collection[*atev1.WorkerPool]
	WorkerPoolNamespaces     []string
	AgentRuntimeObservations krt.StaticCollection[AgentRuntimeObservation]
	Reconciliations          krt.Collection[AgentReconciliation]
	ModelConfigStatuses      krt.StatusCollection[*kagentv1alpha3.ModelConfig, kagentv1alpha3.ModelConfigStatus]
	ResolvedModelConfigs     krt.Collection[translator.ResolvedModelConfig]
	AgentStatuses            krt.StatusCollection[*kagentv1alpha3.Agent, kagentv1alpha3.AgentStatus]
}

// AgentRuntimeObservation records a Agent's preparation. The revision prevents a
// cached observation from making changed inputs ready before reconciliation.
type AgentRuntimeObservation struct {
	Namespace  string
	AgentName  string
	RevisionID translator.RevisionID
	Golden     goldenProgress
	Failure    *ReconciliationFailure
}

func (p AgentRuntimeObservation) ResourceName() string {
	return p.Namespace + "/" + p.AgentName
}

// NewCollections creates the complete read-only input graph. An empty
// watchNamespaces list watches all namespaces. workerPoolNamespaces may hold
// WorkerPools referenced from other namespaces; only WorkerPools are watched
// there.
func NewCollections(client kube.Client, watchNamespaces, workerPoolNamespaces []string, opts krt.OptionsBuilder, settings *configv1.RuntimeDefaultsConfig, images *configv1.HarnessImagesConfig) Collections {
	egressPolicies := typedCollection[*kagentv1alpha3.EgressPolicy](client, watchNamespaces, "EgressPolicies", opts)
	sandboxTemplates := typedCollection[*kagentv1alpha3.SandboxTemplate](client, watchNamespaces, "SandboxTemplates", opts)
	agents := typedCollection[*kagentv1alpha3.Agent](client, watchNamespaces, "Agents", opts)
	agentTemplates := typedCollection[*kagentv1alpha3.AgentTemplate](client, watchNamespaces, "AgentTemplates", opts)
	harnesses := typedCollection[*kagentv1alpha3.Harness](client, watchNamespaces, "Harnesses", opts)
	modelConfigs := typedCollection[*kagentv1alpha3.ModelConfig](client, watchNamespaces, "ModelConfigs", opts)
	remoteMCPServers := typedCollection[*kagentv1alpha3.RemoteMCPServer](client, watchNamespaces, "RemoteMCPServers", opts)
	configMaps := typedCollection[*corev1.ConfigMap](client, watchNamespaces, "ConfigMaps", opts)
	secrets := typedCollection[*corev1.Secret](client, watchNamespaces, "Secrets", opts)
	workerPools := typedCollection[*atev1.WorkerPool](client, workerPoolWatchNamespaces(watchNamespaces, workerPoolNamespaces), "WorkerPools", opts)
	agentRuntimeObservations := krt.NewMutableCollection[AgentRuntimeObservation](nil, nil, opts.WithName("AgentRuntimeObservations")...)
	modelConfigStatuses, resolvedModelConfigs := newModelConfigReconciliations(modelConfigs, configMaps, secrets, opts)
	compilerCollections := translator.Collections{
		EgressPolicies: egressPolicies,
		Harnesses:      harnesses, AgentTemplates: agentTemplates, ResolvedModelConfigs: resolvedModelConfigs, RemoteMCPServers: remoteMCPServers,
		ConfigMaps: configMaps, Secrets: secrets, WorkerPools: workerPools, WorkerPoolNamespaces: slices.Clone(workerPoolNamespaces),
	}
	compilerCollections.Namespaces = newReferenceNamespaces(client, agents, compilerCollections, opts)
	reconciliations := newAgentReconciliations(agents, compilerCollections, agentRuntimeObservations.AsCollection(), opts, settings, images)
	statuses := newAgentStatuses(agents, reconciliations, opts)

	return Collections{
		watchNamespaces:          slices.Clone(watchNamespaces),
		EgressPolicies:           egressPolicies,
		SandboxTemplates:         sandboxTemplates,
		Agents:                   agents,
		AgentTemplates:           agentTemplates,
		Harnesses:                harnesses,
		ModelConfigs:             modelConfigs,
		RemoteMCPServers:         remoteMCPServers,
		ConfigMaps:               configMaps,
		Secrets:                  secrets,
		WorkerPools:              workerPools,
		WorkerPoolNamespaces:     slices.Clone(workerPoolNamespaces),
		AgentRuntimeObservations: agentRuntimeObservations,
		Reconciliations:          reconciliations,
		ModelConfigStatuses:      modelConfigStatuses,
		ResolvedModelConfigs:     resolvedModelConfigs,
		AgentStatuses:            statuses,
	}
}

// workerPoolWatchNamespaces adds the pool namespaces to a namespaced watch.
// An empty watch already covers them.
func workerPoolWatchNamespaces(watchNamespaces, workerPoolNamespaces []string) []string {
	if len(watchNamespaces) == 0 {
		return nil
	}
	namespaces := slices.Concat(watchNamespaces, workerPoolNamespaces)
	slices.Sort(namespaces)
	return slices.Compact(namespaces)
}

func typedCollection[T controllers.ComparableObject](client kube.Client, namespaces []string, name string, opts krt.OptionsBuilder) krt.Collection[T] {
	if len(namespaces) == 0 {
		return krt.NewInformer[T](client, opts.WithName(name)...)
	}

	collections := make([]krt.Collection[T], 0, len(namespaces))
	for _, namespace := range namespaces {
		collections = append(collections, krt.NewFilteredInformer[T](client, kclient.Filter{Namespace: namespace}, opts.WithName(name+"/"+namespace)...))
	}
	return krt.JoinCollection(collections, append(opts.WithName(name), krt.WithJoinUnchecked())...)
}
