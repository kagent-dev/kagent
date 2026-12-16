package controller

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	atev1 "go.ate.dev/substrate/api/infra/k8s/ate/v1"
	"istio.io/istio/pkg/kube/krt"
	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-api/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/envtest"

	"github.com/kagent-dev/kagent/go/core/internal/controller/apiclient"
)

// workerPoolCRD is a schemaless stand-in for Substrate's WorkerPool CRD.
func workerPoolCRD() *apiextensionsv1.CustomResourceDefinition {
	return &apiextensionsv1.CustomResourceDefinition{
		ObjectMeta: metav1.ObjectMeta{Name: "workerpools.ate.dev"},
		Spec: apiextensionsv1.CustomResourceDefinitionSpec{
			Group: atev1.GroupVersion.Group,
			Names: apiextensionsv1.CustomResourceDefinitionNames{Plural: "workerpools", Singular: "workerpool", Kind: "WorkerPool", ListKind: "WorkerPoolList"},
			Scope: apiextensionsv1.NamespaceScoped,
			Versions: []apiextensionsv1.CustomResourceDefinitionVersion{{
				Name: atev1.GroupVersion.Version, Served: true, Storage: true,
				Schema:       &apiextensionsv1.CustomResourceValidation{OpenAPIV3Schema: &apiextensionsv1.JSONSchemaProps{Type: "object", XPreserveUnknownFields: new(true)}},
				Subresources: &apiextensionsv1.CustomResourceSubresources{Status: &apiextensionsv1.CustomResourceSubresourceStatus{}},
			}},
		},
	}
}

func TestWorkerPoolWatchScope(t *testing.T) {
	environment := &envtest.Environment{
		CRDDirectoryPaths:     []string{"../../../../helm/kagent-crds/templates"},
		CRDs:                  []*apiextensionsv1.CustomResourceDefinition{workerPoolCRD()},
		ErrorIfCRDPathMissing: true,
	}
	config, err := environment.Start()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, environment.Stop()) })
	client, err := apiclient.New(config)
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	for _, namespace := range []string{"team-a", "ate-workers", "other-workers"} {
		_, err = client.Kube().CoreV1().Namespaces().Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: namespace}}, metav1.CreateOptions{})
		require.NoError(t, err)
		_, err = client.Substrate().AteV1().WorkerPools(namespace).Create(ctx, &atev1.WorkerPool{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "agents"}}, metav1.CreateOptions{})
		require.NoError(t, err)
	}

	for _, tt := range []struct {
		name                 string
		watchNamespaces      []string
		workerPoolNamespaces []string
		want                 []string
	}{
		{
			name:                 "Given a namespaced watch and a pool namespace, when WorkerPools sync, assert that only pools in watched and pool namespaces are visible",
			watchNamespaces:      []string{"team-a"},
			workerPoolNamespaces: []string{"ate-workers"},
			want:                 []string{"ate-workers", "team-a"},
		},
		{
			name:                 "Given a cluster-wide watch, when WorkerPools sync, assert that pools in every namespace are visible",
			workerPoolNamespaces: []string{"ate-workers"},
			want:                 []string{"ate-workers", "other-workers", "team-a"},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			stop := make(chan struct{})
			defer close(stop)
			client, err := apiclient.New(config)
			require.NoError(t, err)
			collections := NewCollections(client, tt.watchNamespaces, tt.workerPoolNamespaces, krt.NewOptionsBuilder(stop, "workerpool-scope", nil), testRuntimeDefaults(), nil)
			require.True(t, client.RunAndWait(stop))
			require.True(t, collections.WorkerPools.WaitUntilSynced(stop))
			require.EventuallyWithT(t, func(c *assert.CollectT) {
				var namespaces []string
				for _, pool := range collections.WorkerPools.List() {
					namespaces = append(namespaces, pool.Namespace)
				}
				slices.Sort(namespaces)
				assert.Equal(c, tt.want, namespaces)
			}, 10*time.Second, 50*time.Millisecond)
		})
	}
}
