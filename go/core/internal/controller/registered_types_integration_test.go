package controller

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"istio.io/istio/pkg/kube"
	"istio.io/istio/pkg/kube/controllers"
	"istio.io/istio/pkg/kube/krt"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/envtest"

	"github.com/kagent-dev/kagent/go/api/v1alpha3"
	"github.com/kagent-dev/kagent/go/core/internal/controller/apiclient"
)

// TestRegisteredTypesFollowAPIServer drives each kagent type the controller
// registers with KRT through a real API server and checks that the KRT
// collection the controller builds from that registration sees every change.
func TestRegisteredTypesFollowAPIServer(t *testing.T) {
	environment := &envtest.Environment{CRDDirectoryPaths: []string{"../../../../helm/kagent-crds/templates"}, ErrorIfCRDPathMissing: true}
	config, err := environment.Start()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, environment.Stop()) })
	client, err := apiclient.New(config)
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	_, err = client.Kube().CoreV1().Namespaces().Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: registeredTypesNamespace}}, metav1.CreateOptions{})
	require.NoError(t, err)

	opts := krt.NewOptionsBuilder(ctx.Done(), "registered-types", nil)
	sandbox := sandboxTestTemplate()
	sandbox.UID, sandbox.Generation = "", 0
	types := []registeredType{
		watchType[*v1alpha3.Agent](client, opts, "Agent", "agents", &v1alpha3.Agent{
			ObjectMeta: metav1.ObjectMeta{Name: "assistant"},
			Spec: v1alpha3.AgentSpec{HarnessRef: corev1.LocalObjectReference{Name: "runner"}, Template: v1alpha3.AgentTemplateSource{
				Inline: &v1alpha3.AgentTemplateSpec{ModelConfig: &v1alpha3.ModelConfigReference{Name: "model"}},
			}},
		}),
		watchType[*v1alpha3.AgentTemplate](client, opts, "AgentTemplate", "agenttemplates", &v1alpha3.AgentTemplate{
			ObjectMeta: metav1.ObjectMeta{Name: "assistant"},
			Spec:       v1alpha3.AgentTemplateSpec{SystemPrompt: "help", ModelConfig: &v1alpha3.ModelConfigReference{Name: "model"}},
		}),
		watchType[*v1alpha3.EgressPolicy](client, opts, "EgressPolicy", "egresspolicies", &v1alpha3.EgressPolicy{
			ObjectMeta: metav1.ObjectMeta{Name: "access"},
			Spec:       v1alpha3.EgressPolicySpec{Destinations: []v1alpha3.EgressDestination{{Origin: "https://tickets.example.com"}}},
		}),
		watchType[*v1alpha3.Harness](client, opts, "Harness", "harnesses", &v1alpha3.Harness{
			ObjectMeta: metav1.ObjectMeta{Name: "runner"},
			Spec: v1alpha3.HarnessSpec{Kagent: &v1alpha3.KagentHarness{}, Substrate: v1alpha3.RuntimeSubstratePolicy{
				WorkerPoolRef: v1alpha3.WorkerPoolReference{Name: "default"}, SnapshotPolicy: v1alpha3.RuntimeSnapshotPolicy{Location: "s3://snapshots/"},
			}},
		}),
		watchType[*v1alpha3.ModelConfig](client, opts, "ModelConfig", "modelconfigs", &v1alpha3.ModelConfig{
			ObjectMeta: metav1.ObjectMeta{Name: "model"},
			Spec:       v1alpha3.ModelConfigSpec{Provider: v1alpha3.ModelProviderOpenAI, Model: "example"},
		}),
		watchType[*v1alpha3.RemoteMCPServer](client, opts, "RemoteMCPServer", "remotemcpservers", &v1alpha3.RemoteMCPServer{
			ObjectMeta: metav1.ObjectMeta{Name: "tools"},
			Spec:       v1alpha3.RemoteMCPServerSpec{URL: "https://mcp.example.com/mcp"},
		}),
		watchType[*v1alpha3.SandboxTemplate](client, opts, "SandboxTemplate", "sandboxtemplates", sandbox),
	}
	// Start the informers without waiting for them: each case checks that its
	// own collection syncs, so a broken registration fails that case quickly
	// instead of hanging the whole test.
	go client.RunAndWait(ctx.Done())
	t.Cleanup(client.Shutdown)

	for _, typ := range types {
		t.Run("Given a KRT collection of "+typ.kind+" on a real API server, when one is created, relabelled and deleted, assert that the collection sees each change", func(t *testing.T) {
			name := typ.object.GetName()
			resource := client.Dynamic().Resource(typ.gvr).Namespace(registeredTypesNamespace)
			syncCtx, syncCancel := context.WithTimeout(ctx, 30*time.Second)
			defer syncCancel()
			require.True(t, typ.waitSynced(syncCtx.Done()), "the %s collection did not sync with the API server", typ.kind)

			_, err := resource.Create(ctx, typ.object.DeepCopy(), metav1.CreateOptions{})
			require.NoError(t, err)
			typ.events.awaitEvent(t, controllers.EventAdd, name, "")

			current, err := resource.Get(ctx, name, metav1.GetOptions{})
			require.NoError(t, err)
			current.SetLabels(map[string]string{"revision": "2"})
			_, err = resource.Update(ctx, current, metav1.UpdateOptions{})
			require.NoError(t, err)
			typ.events.awaitEvent(t, controllers.EventUpdate, name, "2")

			require.NoError(t, resource.Delete(ctx, name, metav1.DeleteOptions{}))
			// A delete event carries the object's last state, which has the label.
			typ.events.awaitEvent(t, controllers.EventDelete, name, "2")
		})
	}
}

const registeredTypesNamespace = "team-a"

type registeredType struct {
	kind       string
	gvr        schema.GroupVersionResource
	object     *unstructured.Unstructured
	events     *recordedEvents
	waitSynced func(stop <-chan struct{}) bool
}

// watchType builds the KRT collection the controller would build for T and
// records the events it delivers.
func watchType[T controllers.ComparableObject](client kube.Client, opts krt.OptionsBuilder, kind, resource string, object T) registeredType {
	content, err := runtime.DefaultUnstructuredConverter.ToUnstructured(object)
	if err != nil {
		panic(err)
	}
	u := &unstructured.Unstructured{Object: content}
	u.SetAPIVersion(v1alpha3.GroupVersion.String())
	u.SetKind(kind)
	u.SetNamespace(registeredTypesNamespace)

	events := &recordedEvents{}
	collection := typedCollection[T](client, []string{registeredTypesNamespace}, kind, opts)
	collection.Register(func(e krt.Event[T]) {
		latest := e.Latest()
		events.add(recordedEvent{event: e.Event, name: latest.GetName(), revision: latest.GetLabels()["revision"]})
	})
	return registeredType{kind: kind, gvr: v1alpha3.GroupVersion.WithResource(resource), object: u, events: events, waitSynced: collection.WaitUntilSynced}
}

type recordedEvent struct {
	event    controllers.EventType
	name     string
	revision string
}

type recordedEvents struct {
	mu     sync.Mutex
	events []recordedEvent
}

func (r *recordedEvents) add(e recordedEvent) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, e)
}

func (r *recordedEvents) awaitEvent(t *testing.T, event controllers.EventType, name, revision string) {
	t.Helper()
	want := recordedEvent{event: event, name: name, revision: revision}
	require.Eventually(t, func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		return slices.Contains(r.events, want)
	}, 10*time.Second, 10*time.Millisecond, "the collection did not report %s for %q (revision %q); got %s", event, name, revision, r.describe())
}

func (r *recordedEvents) describe() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	parts := make([]string, 0, len(r.events))
	for _, e := range r.events {
		parts = append(parts, e.event.String()+" "+e.name+" rev="+e.revision)
	}
	return "[" + strings.Join(parts, ", ") + "]"
}
