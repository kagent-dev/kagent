package apiclient

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	atev1 "go.ate.dev/substrate/api/infra/k8s/ate/v1"
	"istio.io/istio/pkg/config/schema/kubeclient"
	"istio.io/istio/pkg/kube/kubetypes"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/rest"

	kagentv1alpha3 "github.com/kagent-dev/kagent/go/api/v1alpha3"
)

func TestRegisteredTypeInformers(t *testing.T) {
	types := []struct {
		kind  string
		gvr   schema.GroupVersionResource
		start func(c Client, gvr schema.GroupVersionResource, stop <-chan struct{})
	}{
		{"Agent", kagentv1alpha3.GroupVersion.WithResource("agents"), startInformer[*kagentv1alpha3.Agent]},
		{"AgentTemplate", kagentv1alpha3.GroupVersion.WithResource("agenttemplates"), startInformer[*kagentv1alpha3.AgentTemplate]},
		{"EgressPolicy", kagentv1alpha3.GroupVersion.WithResource("egresspolicies"), startInformer[*kagentv1alpha3.EgressPolicy]},
		{"Harness", kagentv1alpha3.GroupVersion.WithResource("harnesses"), startInformer[*kagentv1alpha3.Harness]},
		{"ModelConfig", kagentv1alpha3.GroupVersion.WithResource("modelconfigs"), startInformer[*kagentv1alpha3.ModelConfig]},
		{"RemoteMCPServer", kagentv1alpha3.GroupVersion.WithResource("remotemcpservers"), startInformer[*kagentv1alpha3.RemoteMCPServer]},
		{"SandboxTemplate", kagentv1alpha3.GroupVersion.WithResource("sandboxtemplates"), startInformer[*kagentv1alpha3.SandboxTemplate]},
		{"WorkerPool", atev1.GroupVersion.WithResource("workerpools"), startInformer[*atev1.WorkerPool]},
	}
	// The informer first opens a watch-list stream. An API server that rejects
	// it makes the informer fall back to a plain list, so the two server modes
	// cover the registered watch and list functions separately.
	pending := []struct {
		request string
		mode    serverMode
		watch   bool
	}{
		{request: "initial watch", mode: holdEveryRequest, watch: true},
		{request: "list", mode: rejectWatches, watch: false},
	}
	for _, typ := range types {
		path := "/apis/" + typ.gvr.Group + "/" + typ.gvr.Version + "/namespaces/" + testNamespace + "/" + typ.gvr.Resource

		t.Run("Given registered types, when an informer for "+typ.kind+" starts, assert that it requests the "+typ.kind+" resource", func(t *testing.T) {
			server := newHangingAPIServer(t, holdEveryRequest)
			stop := make(chan struct{})
			defer close(stop)

			typ.start(server.client(t), typ.gvr, stop)

			require.Equal(t, path, server.awaitRequest(t).path)
		})

		for _, p := range pending {
			t.Run("Given an informer for "+typ.kind+" whose "+p.request+" is pending on the API server, when the informer stops, assert that the "+p.request+" is cancelled", func(t *testing.T) {
				server := newHangingAPIServer(t, p.mode)
				stop := make(chan struct{})
				typ.start(server.client(t), typ.gvr, stop)
				held := server.awaitRequest(t)
				require.Equal(t, p.watch, held.watch, "the API server held a different request than this case covers")

				close(stop)

				server.awaitCancellation(t)
			})
		}
	}
}

const testNamespace = "team-a"

// startInformer starts the informer KRT would build for T, through the type
// registration that RegisterTypes installs.
func startInformer[T runtime.Object](c Client, gvr schema.GroupVersionResource, stop <-chan struct{}) {
	kubeclient.GetInformerFiltered[T](c, kubetypes.InformerOptions{Namespace: testNamespace}, gvr).Start(stop)
}

type serverMode int

const (
	// holdEveryRequest holds every request open.
	holdEveryRequest serverMode = iota
	// rejectWatches fails watch requests at once, as an API server without
	// watch-list support would, and holds every other request open.
	rejectWatches
)

type heldRequest struct {
	path  string
	watch bool
}

// hangingAPIServer records each held request, then keeps it open without
// sending response headers until the client cancels it. A request that ignores
// its caller's context therefore never finishes.
type hangingAPIServer struct {
	server    *httptest.Server
	requests  chan heldRequest
	cancelled chan struct{}
}

func newHangingAPIServer(t *testing.T, mode serverMode) *hangingAPIServer {
	t.Helper()
	s := &hangingAPIServer{requests: make(chan heldRequest, 16), cancelled: make(chan struct{}, 16)}
	s.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		watch := r.URL.Query().Get("watch") == "true" || r.URL.Query().Get("watch") == "1"
		if watch && mode == rejectWatches {
			http.Error(w, "watch is not supported", http.StatusInternalServerError)
			return
		}
		s.requests <- heldRequest{path: r.URL.Path, watch: watch}
		<-r.Context().Done()
		s.cancelled <- struct{}{}
	}))
	// Close client connections first: Close waits for active requests, so a
	// request that was never cancelled would otherwise hang the test binary.
	t.Cleanup(func() {
		s.server.CloseClientConnections()
		s.server.Close()
	})
	return s
}

func (s *hangingAPIServer) client(t *testing.T) Client {
	t.Helper()
	c, err := New(&rest.Config{Host: s.server.URL})
	require.NoError(t, err)
	return c
}

func (s *hangingAPIServer) awaitRequest(t *testing.T) heldRequest {
	t.Helper()
	select {
	case r := <-s.requests:
		return r
	case <-time.After(10 * time.Second):
		t.Fatal("the informer sent no request to the API server")
		return heldRequest{}
	}
}

func (s *hangingAPIServer) awaitCancellation(t *testing.T) {
	t.Helper()
	select {
	case <-s.cancelled:
	case <-time.After(10 * time.Second):
		t.Fatal("the API server request was not cancelled after the informer stopped")
	}
}
