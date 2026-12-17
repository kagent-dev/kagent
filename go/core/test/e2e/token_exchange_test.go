package e2e_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	guestpb "github.com/agent-substrate/env/proto/ateenv/v1alpha"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/utils/ptr"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kagent-dev/kagent/go/api/v1alpha3"
)

// This checks that the exchange reaches the gateway and that a request whose
// exchange fails is never forwarded. TestExclusiveEgressPolicyTokenExchange
// covers a successful exchange.
func TestEgressPolicyTokenExchangeFailsClosed(t *testing.T) {
	t.Parallel()
	f := newSandboxFixture(t)
	kube := interactionKubeClient(t)
	exchanged, exchangedRequests := startEgressDestination(t)
	open, openRequests := startEgressDestination(t)
	// The destination serves plain HTTP, so the gateway's TLS handshake with
	// this token endpoint fails.
	tokenURL, err := url.Parse(exchanged)
	require.NoError(t, err)
	tokenURL.Scheme, tokenURL.Path = "https", "/token"
	policy := &v1alpha3.EgressPolicy{ObjectMeta: metav1.ObjectMeta{GenerateName: "token-exchange-", Namespace: f.template.Namespace}, Spec: v1alpha3.EgressPolicySpec{Destinations: []v1alpha3.EgressDestination{
		{Origin: exchanged, Authentication: &v1alpha3.EgressRule{Header: "Authorization", Prefix: new("Bearer "), TokenExchange: &v1alpha3.TokenExchange{
			TokenURL:             tokenURL.String(),
			SubjectActorJWT:      v1alpha3.ActorJWT{Audiences: []string{"token-exchange-e2e"}, ExpirationSeconds: new(int64(600))},
			Audiences:            []string{"exchanged-e2e"},
			Resources:            []string{"https://resource.example/api"},
			Scopes:               []string{"read"},
			RequestedTokenType:   new("urn:ietf:params:oauth:token-type:access_token"),
			AdditionalParameters: []v1alpha3.TokenExchangeParameter{{Name: "tenant", Value: "e2e"}},
		}}},
		{Origin: open},
	}}}
	require.NoError(t, kube.Create(f.ctx, policy))
	t.Cleanup(func() { require.NoError(t, ctrlclient.IgnoreNotFound(kube.Delete(context.Background(), policy))) })
	template := &v1alpha3.SandboxTemplate{}
	require.NoError(t, kube.Get(f.ctx, ctrlclient.ObjectKey{Namespace: f.template.Namespace, Name: f.template.Name}, template))
	base := template.DeepCopy()
	template.Spec.EgressPolicyRefs = []v1alpha3.EgressPolicyReference{{Name: policy.Name}}
	require.NoError(t, kube.Patch(f.ctx, template, ctrlclient.MergeFrom(base)))
	instance := f.create(t, 5*time.Minute)
	probe := func(destination, phase string) string {
		t.Helper()
		return runSandboxCommand(t, f, instance.Id, fmt.Sprintf("if wget -T 10 -qO- --header 'Authorization: placeholder' '%s/?phase=%s'; then printf ALLOWED; else printf DENIED; fi", destination, phase))
	}

	t.Run("Given a policy with a plain destination, when the sandbox calls it, assert that the request arrives", func(t *testing.T) {
		require.Contains(t, probe(open, "open"), "ALLOWED")
		require.Positive(t, openRequests("open"))
	})
	t.Run("Given a token exchange whose endpoint fails, when the sandbox calls the destination, assert that the request is not forwarded", func(t *testing.T) {
		require.Contains(t, probe(exchanged, "exchange"), "DENIED")
		require.Zero(t, exchangedRequests("exchange"))
	})
}

// runSandboxCommand runs a shell command in the sandbox and returns its stdout.
func runSandboxCommand(t *testing.T, f *sandboxFixture, sandboxID, command string) string {
	t.Helper()
	process, err := f.processes.StartProcess(f.guestContext(sandboxID), &guestpb.StartProcessRequest{Command: []string{"sh", "-c", command}})
	require.NoError(t, err)
	outputs, err := f.processes.StreamProcessOutput(f.guestContext(sandboxID), &guestpb.StreamProcessOutputRequest{ProcessId: process.ProcessId, Follow: true})
	require.NoError(t, err)
	var result strings.Builder
	for {
		chunk, err := outputs.Recv()
		if err == io.EOF {
			break
		}
		require.NoError(t, err)
		result.Write(chunk.GetStdout())
	}
	return result.String()
}

type tokenExchangeEndpoint struct {
	// tokenURL is the HTTPS token endpoint as the egress gateway reaches it.
	tokenURL string
	// caPEM is the private CA that signed the endpoint's certificate.
	caPEM []byte
	// requests returns the form of every exchange request received so far.
	requests func() []url.Values
}

// startTokenExchangeEndpoint serves an RFC 8693 token endpoint on the test
// host. Its certificate comes from a CA made for this test, so the gateway
// accepts it only after trustTokenExchangeCA.
func startTokenExchangeEndpoint(t *testing.T, accessToken string) tokenExchangeEndpoint {
	t.Helper()
	var mu sync.Mutex
	var forms []url.Values
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		mu.Lock()
		forms = append(forms, r.PostForm)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token":      accessToken,
			"issued_token_type": "urn:ietf:params:oauth:token-type:access_token",
			"token_type":        "Bearer",
			"expires_in":        600,
		})
	}))
	_ = server.Listener.Close()
	listener, err := net.Listen("tcp", "0.0.0.0:0")
	require.NoError(t, err)
	server.Listener = listener
	tokenURL, err := url.Parse(reachableServerURL(t, "http://"+listener.Addr().String(), "/token"))
	require.NoError(t, err)
	tokenURL.Scheme = "https"

	now := time.Now()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	caTemplate := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "kagent e2e token exchange CA"},
		NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTemplate, caTemplate, &caKey.PublicKey, caKey)
	require.NoError(t, err)
	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	leafTemplate := &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: tokenURL.Hostname()},
		NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	if ip := net.ParseIP(tokenURL.Hostname()); ip != nil {
		leafTemplate.IPAddresses = []net.IP{ip}
	} else {
		leafTemplate.DNSNames = []string{tokenURL.Hostname()}
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leafTemplate, caTemplate, &leafKey.PublicKey, caKey)
	require.NoError(t, err)
	server.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{leafDER}, PrivateKey: leafKey}}}
	server.StartTLS()
	t.Cleanup(server.Close)
	return tokenExchangeEndpoint{
		tokenURL: tokenURL.String(),
		caPEM:    pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}),
		requests: func() []url.Values { mu.Lock(); defer mu.Unlock(); return append([]url.Values(nil), forms...) },
	}
}

// trustTokenExchangeCA publishes caPEM in the ClusterTrustBundle the Substrate
// chart mounts into the egress gateway, then restarts the gateway, which reads
// its roots only at startup. Deleting the bundle afterwards is enough cleanup:
// the CA's key does not outlive the test.
func trustTokenExchangeCA(t *testing.T, kube ctrlclient.Client, caPEM []byte) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	// The served version depends on the cluster's Kubernetes release.
	mapping, err := kube.RESTMapper().RESTMapping(schema.GroupKind{Group: "certificates.k8s.io", Kind: "ClusterTrustBundle"})
	require.NoError(t, err)
	bundle := &unstructured.Unstructured{}
	bundle.SetGroupVersionKind(mapping.GroupVersionKind)
	bundle.SetName("atenet-token-exchange-ca")
	require.NoError(t, ctrlclient.IgnoreNotFound(kube.Delete(ctx, bundle.DeepCopy())))
	require.NoError(t, unstructured.SetNestedField(bundle.Object, string(caPEM), "spec", "trustBundle"))
	require.NoError(t, kube.Create(ctx, bundle))
	t.Cleanup(func() { require.NoError(t, ctrlclient.IgnoreNotFound(kube.Delete(context.Background(), bundle))) })

	gateway := &appsv1.Deployment{}
	key := ctrlclient.ObjectKey{Namespace: "ate-system", Name: "atenet-egress"}
	require.NoError(t, kube.Get(ctx, key, gateway))
	base := gateway.DeepCopy()
	if gateway.Spec.Template.Annotations == nil {
		gateway.Spec.Template.Annotations = map[string]string{}
	}
	gateway.Spec.Template.Annotations["kubectl.kubernetes.io/restartedAt"] = time.Now().Format(time.RFC3339Nano)
	require.NoError(t, kube.Patch(ctx, gateway, ctrlclient.MergeFrom(base)))
	require.NoError(t, wait.PollUntilContextCancel(ctx, time.Second, true, func(ctx context.Context) (bool, error) {
		current := &appsv1.Deployment{}
		if err := kube.Get(ctx, key, current); err != nil {
			return false, err
		}
		replicas := ptr.Deref(current.Spec.Replicas, 1)
		status := current.Status
		return status.ObservedGeneration >= current.Generation && status.UpdatedReplicas == replicas && status.Replicas == replicas && status.AvailableReplicas == replicas, nil
	}), "egress gateway must finish restarting with the token exchange CA")
}
