package e2e_test

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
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
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kagent-dev/kagent/go/api/v1alpha3"
	"github.com/kagent-dev/kagent/go/core/internal/substrate"
)

// This checks that the exchange reaches the gateway and that a request whose
// exchange fails is never forwarded. TestEgressPolicyTokenExchange covers a
// successful exchange.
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

// The token endpoint's certificate comes from the suite's CA, which TestMain
// makes the egress gateway trust before any test runs.
func TestEgressPolicyTokenExchange(t *testing.T) {
	t.Parallel()
	f := newSandboxFixture(t)
	kube := interactionKubeClient(t)
	endpoint := startTokenExchangeEndpoint(t, "exchanged-e2e-token")
	recorder := startModelRecorder(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "received") }), nil)
	origin := reachableServerURL(t, recorder.URL, "")
	policy := &v1alpha3.EgressPolicy{ObjectMeta: metav1.ObjectMeta{GenerateName: "token-exchange-", Namespace: f.template.Namespace}, Spec: v1alpha3.EgressPolicySpec{Destinations: []v1alpha3.EgressDestination{
		{Origin: origin, Authentication: &v1alpha3.EgressRule{Header: "Authorization", Prefix: new("Bearer "), TokenExchange: &v1alpha3.TokenExchange{
			TokenURL:             endpoint.tokenURL,
			SubjectActorJWT:      v1alpha3.ActorJWT{Audiences: []string{"token-exchange-e2e"}, ExpirationSeconds: new(int64(600))},
			Audiences:            []string{"exchanged-e2e"},
			Resources:            []string{"https://resource.example/api"},
			Scopes:               []string{"read", "write"},
			RequestedTokenType:   new("urn:ietf:params:oauth:token-type:access_token"),
			AdditionalParameters: []v1alpha3.TokenExchangeParameter{{Name: "tenant", Value: "e2e"}},
		}}},
	}}}
	require.NoError(t, kube.Create(f.ctx, policy))
	t.Cleanup(func() { require.NoError(t, ctrlclient.IgnoreNotFound(kube.Delete(context.Background(), policy))) })
	template := &v1alpha3.SandboxTemplate{}
	require.NoError(t, kube.Get(f.ctx, ctrlclient.ObjectKey{Namespace: f.template.Namespace, Name: f.template.Name}, template))
	base := template.DeepCopy()
	template.Spec.EgressPolicyRefs = []v1alpha3.EgressPolicyReference{{Name: policy.Name}}
	require.NoError(t, kube.Patch(f.ctx, template, ctrlclient.MergeFrom(base)))
	instance := f.create(t, 5*time.Minute)
	actor, err := findSubstrateActor(f.ctx, f.system, f.template.Namespace, substrate.ActorName(instance.Id))
	require.NoError(t, err)

	// The gateway picks up a new actor's policy shortly after the actor starts,
	// so the first calls may not get through. Every call that reaches the
	// destination is checked below.
	require.Eventually(t, func() bool {
		return strings.Contains(runSandboxCommand(t, f, instance.Id, fmt.Sprintf("wget -T 10 -qO- --header 'Authorization: placeholder' '%s'", origin)), "received")
	}, time.Minute, time.Second, "the sandbox must reach the destination through the token exchange rule")

	t.Run("Given a token exchange rule, when the sandbox calls the destination, assert that the request carries the exchanged token", func(t *testing.T) {
		recorder.mu.Lock()
		requests := append([]recordedModelRequest(nil), recorder.requests...)
		recorder.mu.Unlock()
		require.NotEmpty(t, requests)
		for _, request := range requests {
			require.Equal(t, "Bearer exchanged-e2e-token", request.Header.Get("Authorization"))
		}
	})
	t.Run("Given a token exchange rule, when the gateway exchanges a token, assert that the endpoint receives the Actor JWT and the configured parameters", func(t *testing.T) {
		exchanges := endpoint.requests()
		require.NotEmpty(t, exchanges)
		for _, form := range exchanges {
			require.Equal(t, "urn:ietf:params:oauth:grant-type:token-exchange", form.Get("grant_type"))
			require.Equal(t, "urn:ietf:params:oauth:token-type:jwt", form.Get("subject_token_type"))
			assertInjectedActorJWT(t, form.Get("subject_token"), "token-exchange-e2e", actor.GetMetadata().GetUid())
			require.Equal(t, []string{"exchanged-e2e"}, form["audience"])
			require.Equal(t, []string{"https://resource.example/api"}, form["resource"])
			require.Equal(t, []string{"read", "write"}, strings.Fields(form.Get("scope")))
			require.Equal(t, "urn:ietf:params:oauth:token-type:access_token", form.Get("requested_token_type"))
			require.Equal(t, "e2e", form.Get("tenant"))
		}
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
	// requests returns the form of every exchange request received so far.
	requests func() []url.Values
}

// startTokenExchangeEndpoint serves an RFC 8693 token endpoint on the test
// host, with a certificate from the suite's CA.
func startTokenExchangeEndpoint(t *testing.T, accessToken string) tokenExchangeEndpoint {
	t.Helper()
	require.NoError(t, errSuiteTokenExchangeCA, "the egress gateway must trust the suite's token exchange CA")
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
	// The certificate names the host the gateway dials, which is known only
	// once the listener has a port.
	tokenURL, err := url.Parse(reachableServerURL(t, "http://"+listener.Addr().String(), "/token"))
	require.NoError(t, err)
	tokenURL.Scheme = "https"
	certificate, err := suiteTokenExchangeCA.serverCertificate(tokenURL.Hostname())
	require.NoError(t, err)
	server.TLS = &tls.Config{Certificates: []tls.Certificate{certificate}}
	server.StartTLS()
	t.Cleanup(server.Close)
	return tokenExchangeEndpoint{
		tokenURL: tokenURL.String(),
		requests: func() []url.Values { mu.Lock(); defer mu.Unlock(); return append([]url.Values(nil), forms...) },
	}
}
