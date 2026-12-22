package e2efixture

import (
	"context"
	"embed"
	"net"
	"net/url"
	goruntime "runtime"
	"strconv"
	"testing"

	"github.com/kagent-dev/mockllm"
	"github.com/kagent-dev/mockmcp"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	kagentenv "github.com/kagent-dev/kagent/go/core/pkg/env"
)

// Mocks holds the mock LLM fixtures that drive MCP tool calls on each Harness.
//
//go:embed mocks/*.json
var Mocks embed.FS

// StartMockLLM serves cfg on the test host and returns its local base URL.
func StartMockLLM(t *testing.T, cfg mockllm.Config) string {
	t.Helper()
	server := mockllm.NewServer(cfg)
	baseURL, err := server.Start(t.Context())
	require.NoError(t, err, "start mock LLM")
	t.Cleanup(func() {
		if err := server.Stop(context.Background()); err != nil {
			t.Errorf("stop mock LLM: %v", err)
		}
	})
	return baseURL
}

// StartMCPMock serves the mock MCP tools on the test host, records each
// request, and returns the URL that runtimes in the cluster use.
func StartMCPMock(t *testing.T) (string, *mockmcp.Server) {
	t.Helper()
	server, err := mockmcp.NewServer(mockmcp.Options{Addr: "0.0.0.0:0", RecordRequests: true})
	require.NoError(t, err, "create mock MCP server")
	baseURL, err := server.Start(t.Context())
	require.NoError(t, err, "start mock MCP server")
	t.Cleanup(func() {
		if err := server.Stop(context.Background()); err != nil {
			t.Errorf("stop mock MCP server: %v", err)
		}
	})
	return ReachableServerURL(t, baseURL, mockmcp.MCPPath), server
}

// ReachableModelURL returns the cluster URL of a mock LLM for OpenAI clients.
func ReachableModelURL(t *testing.T, baseURL string) string {
	return ReachableServerURL(t, baseURL, "/v1")
}

// ReachableServerURL returns the URL that runtimes in the cluster use to reach
// a server on the test host. KAGENT_E2E_LOCAL_HOST names the host; an IP
// address gets a cluster Service name, because gateway rules match DNS names.
func ReachableServerURL(t *testing.T, baseURL, path string) string {
	t.Helper()
	parsed, err := url.Parse(baseURL)
	require.NoError(t, err, "parse mock server URL")
	_, port, err := net.SplitHostPort(parsed.Host)
	require.NoError(t, err, "parse mock server address")
	host := kagentenv.KagentLocalHost.Get()
	if host == "" {
		switch goruntime.GOOS {
		case "darwin":
			host = "host.docker.internal"
		case "linux":
			host = "172.17.0.1"
		default:
			t.Fatalf("KAGENT_E2E_LOCAL_HOST is required on %s", goruntime.GOOS)
		}
	}
	if net.ParseIP(host) != nil {
		host = mockOriginService(t, host, port)
	}
	parsed.Host = net.JoinHostPort(host, port)
	parsed.Path = path
	return parsed.String()
}

// Gateway credential rules match DNS names. Give host-based mocks a full
// cluster service name without depending on public DNS or changing the gateway.
func mockOriginService(t *testing.T, address, port string) string {
	t.Helper()
	number, err := strconv.ParseInt(port, 10, 32)
	require.NoError(t, err)
	kube := KubeClient(t)
	service := &corev1.Service{ObjectMeta: metav1.ObjectMeta{GenerateName: "mock-origin-", Namespace: Namespace}, Spec: corev1.ServiceSpec{Ports: []corev1.ServicePort{{Name: "http", Port: int32(number)}}}}
	require.NoError(t, kube.Create(t.Context(), service))
	t.Cleanup(func() {
		if err := kube.Delete(context.Background(), service); err != nil && !apierrors.IsNotFound(err) {
			t.Errorf("delete mock service: %v", err)
		}
	})
	addressType := discoveryv1.AddressTypeIPv4
	if net.ParseIP(address).To4() == nil {
		addressType = discoveryv1.AddressTypeIPv6
	}
	endpoints := &discoveryv1.EndpointSlice{ObjectMeta: metav1.ObjectMeta{Name: service.Name, Namespace: service.Namespace, Labels: map[string]string{discoveryv1.LabelServiceName: service.Name, discoveryv1.LabelManagedBy: "kagent-e2e"}, OwnerReferences: []metav1.OwnerReference{{APIVersion: "v1", Kind: "Service", Name: service.Name, UID: service.UID}}}, AddressType: addressType, Ports: []discoveryv1.EndpointPort{{Name: new("http"), Port: new(int32(number)), Protocol: new(corev1.ProtocolTCP)}}, Endpoints: []discoveryv1.Endpoint{{Addresses: []string{address}, Conditions: discoveryv1.EndpointConditions{Ready: new(true)}}}}
	require.NoError(t, kube.Create(t.Context(), endpoints))
	return service.Name + "." + service.Namespace + ".svc.cluster.local"
}
