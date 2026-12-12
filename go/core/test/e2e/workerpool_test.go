package e2e_test

import (
	"context"
	"testing"

	a2atype "github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kagent-dev/kagent/go/api/v1alpha3"
)

const crossNamespaceWorkerNamespace = "kagent-e2e-workers"

var workerPoolGVK = schema.GroupVersionKind{Group: "ate.dev", Version: "v1", Kind: "WorkerPool"}

func TestWorkerPoolInAnotherNamespace(t *testing.T) {
	t.Parallel()
	t.Run("Given a Harness whose WorkerPool is in another namespace, when an Agent on it is asked, assert that it answers", func(t *testing.T) {
		kube := interactionKubeClient(t)
		harness := testHarness{name: "kagent", runtimeLabel: "kagent"}
		pool := createWorkerPoolInNamespace(t, kube, harness.name, crossNamespaceWorkerNamespace)
		shared := createHarnessOnPool(t, kube, harness.name, v1alpha3.WorkerPoolReference{Name: pool.GetName(), Namespace: pool.GetNamespace()})

		model := harness.createModel(t, kube, startInteractionMock(t), nil)
		template := &v1alpha3.AgentTemplate{
			ObjectMeta: metav1.ObjectMeta{GenerateName: "shared-pool-", Namespace: "kagent", Labels: map[string]string{"kagent.dev/harness": shared.Name}},
			Spec:       v1alpha3.AgentTemplateSpec{ModelConfig: &v1alpha3.ModelConfigReference{Name: model.Name}, SystemPrompt: "Reply briefly."},
		}
		createAndWaitInteractionTemplateForHarness(t, kube, template, shared.Name)
		fixture := newInteractionFixtureForHarnessTemplate(t, interactionTarget(t), shared.Name, template.Name)
		_, _, task := fixture.send(t, "What is 2+2?")
		require.Equal(t, a2atype.TaskStateCompleted, task.Status.State)
	})
}

// createWorkerPoolInNamespace copies the pool of the named Harness into namespace
// under a different name, so a reference that ignored the namespace would not
// resolve. The copy gets one worker and its own ServiceAccount.
func createWorkerPoolInNamespace(t *testing.T, kube ctrlclient.Client, harnessName, namespace string) *unstructured.Unstructured {
	t.Helper()
	base := &v1alpha3.Harness{}
	require.NoError(t, kube.Get(t.Context(), ctrlclient.ObjectKey{Namespace: "kagent", Name: harnessName}, base))
	source := &unstructured.Unstructured{}
	source.SetGroupVersionKind(workerPoolGVK)
	require.NoError(t, kube.Get(t.Context(), ctrlclient.ObjectKey{Namespace: "kagent", Name: base.Spec.Substrate.WorkerPoolRef.Name}, source))

	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: namespace}}
	require.NoError(t, kube.Create(t.Context(), ns))
	t.Cleanup(func() { deleteIgnoringNotFound(t, kube, ns) })
	account := &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: "e2e-workers", Namespace: namespace}}
	require.NoError(t, kube.Create(t.Context(), account))

	const name = "e2e-shared"
	pool := &unstructured.Unstructured{}
	pool.SetGroupVersionKind(workerPoolGVK)
	pool.SetNamespace(namespace)
	pool.SetName(name)
	pool.SetLabels(map[string]string{"kagent.dev/worker-pool-name": name, "kagent.dev/worker-pool-namespace": namespace})
	spec, found, err := unstructured.NestedMap(source.Object, "spec")
	require.NoError(t, err)
	require.True(t, found, "WorkerPool %s/%s has no spec", source.GetNamespace(), source.GetName())
	spec["replicas"] = int64(1)
	require.NoError(t, unstructured.SetNestedField(spec, account.Name, "template", "serviceAccountName"))
	require.NoError(t, unstructured.SetNestedMap(pool.Object, spec, "spec"))
	require.NoError(t, kube.Create(t.Context(), pool))
	t.Cleanup(func() { deleteIgnoringNotFound(t, kube, pool) })
	return pool
}

// createHarnessOnPool clones the named Harness onto another WorkerPool.
func createHarnessOnPool(t *testing.T, kube ctrlclient.Client, harnessName string, pool v1alpha3.WorkerPoolReference) *v1alpha3.Harness {
	t.Helper()
	base := &v1alpha3.Harness{}
	require.NoError(t, kube.Get(t.Context(), ctrlclient.ObjectKey{Namespace: "kagent", Name: harnessName}, base))
	harness := &v1alpha3.Harness{ObjectMeta: metav1.ObjectMeta{GenerateName: "shared-pool-", Namespace: "kagent"}, Spec: *base.Spec.DeepCopy()}
	harness.Spec.Substrate.WorkerPoolRef = pool
	require.NoError(t, kube.Create(t.Context(), harness))
	t.Cleanup(func() { deleteIgnoringNotFound(t, kube, harness) })
	return harness
}

func deleteIgnoringNotFound(t *testing.T, kube ctrlclient.Client, object ctrlclient.Object) {
	t.Helper()
	if err := kube.Delete(context.Background(), object); err != nil && !apierrors.IsNotFound(err) {
		t.Errorf("delete %T %s/%s: %v", object, object.GetNamespace(), object.GetName(), err)
	}
}
