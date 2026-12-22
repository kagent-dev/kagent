package e2e_test

import (
	"bytes"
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

	a2atype "github.com/a2aproject/a2a-go/v2/a2a"
	guestpb "github.com/agent-substrate/env/proto/ateenv/v1alpha"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kagent-dev/kagent/go/api/v1alpha3"
	"github.com/kagent-dev/kagent/go/core/internal/substrate"
	"github.com/kagent-dev/kagent/go/core/test/e2efixture"
)

// This checks that the exchange reaches the gateway and that a request whose
// exchange fails is never forwarded. TestEgressPolicyTokenExchange covers a
// successful exchange.
func TestEgressPolicyTokenExchangeFailsClosed(t *testing.T) {
	t.Parallel()
	f := newSandboxFixture(t)
	kube := e2efixture.KubeClient(t)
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
	kube := e2efixture.KubeClient(t)
	endpoint := startTokenExchangeEndpoint(t, "exchanged-e2e-token")
	recorder := startModelRecorder(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "received") }), nil)
	origin := e2efixture.ReachableServerURL(t, recorder.URL, "")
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
	actor, err := e2efixture.FindSubstrateActor(f.ctx, f.system, f.template.Namespace, substrate.ActorName(instance.Id))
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
			e2efixture.AssertInjectedActorJWT(t, form.Get("subject_token"), "token-exchange-e2e", actor.GetMetadata().GetUid())
			require.Equal(t, []string{"exchanged-e2e"}, form["audience"])
			require.Equal(t, []string{"https://resource.example/api"}, form["resource"])
			require.Equal(t, []string{"read", "write"}, strings.Fields(form.Get("scope")))
			require.Equal(t, "urn:ietf:params:oauth:token-type:access_token", form.Get("requested_token_type"))
			require.Equal(t, "e2e", form.Get("tenant"))
		}
	})
}

// runSandboxCommand runs a shell command in the sandbox and returns its stdout.
// The model compilers place the exchanged token in each provider's credential
// header, so every harness must deliver it to its model origin.
func TestModelTokenExchange(t *testing.T) {
	t.Parallel()
	forEachHarness(t, func(t *testing.T, harness testHarness) {
		target := interactionTarget(t)
		kube := e2efixture.KubeClient(t)
		endpoint := startTokenExchangeEndpoint(t, "exchanged-model-token")
		recorder := startModelRecorder(t, mockLLMProxy(t, startMockLLMServer(t, interactionMocks, "mocks/invoke_agent.json")), nil)
		model := harness.createModel(t, kube, e2efixture.ReachableModelURL(t, recorder.URL), nil)
		base := model.DeepCopy()
		model.Spec.APIKeySecret, model.Spec.APIKeySecretKey = "", ""
		model.Spec.TokenExchange = &v1alpha3.TokenExchange{
			TokenURL:        endpoint.tokenURL,
			SubjectActorJWT: v1alpha3.ActorJWT{Audiences: []string{"model-token-exchange-e2e"}, ExpirationSeconds: new(int64(600))},
		}
		require.NoError(t, kube.Patch(t.Context(), model, ctrlclient.MergeFrom(base)))
		template := &v1alpha3.AgentTemplate{ObjectMeta: metav1.ObjectMeta{GenerateName: "token-exchange-", Namespace: "kagent", Labels: harness.labels()}, Spec: v1alpha3.AgentTemplateSpec{
			ModelConfig: &v1alpha3.ModelConfigReference{Name: model.Name}, SystemPrompt: "Reply briefly.",
		}}
		createAndWaitInteractionTemplate(t, harness, kube, template)
		fixture := newInteractionFixtureForTemplate(t, harness, target, template.Name)

		_, _, task := fixture.send(t, "What is 2+2?")

		require.Equal(t, a2atype.TaskStateCompleted, task.Status.State)
		recorder.mu.Lock()
		requests := append([]recordedModelRequest(nil), recorder.requests...)
		recorder.mu.Unlock()
		modelCalls := 0
		for _, request := range requests {
			// Claude also probes the endpoint without sending credentials.
			if request.Method != http.MethodPost {
				continue
			}
			modelCalls++
			if harness.name == claudeE2EHarness {
				require.Equal(t, "exchanged-model-token", request.Header.Get("X-Api-Key"))
			} else {
				require.Equal(t, "Bearer exchanged-model-token", request.Header.Get("Authorization"))
			}
		}
		require.Positive(t, modelCalls, "the runtime must call the model")
		endpoint.assertSubject(t, fixture, "model-token-exchange-e2e")
	})
}

func TestMCPTokenExchange(t *testing.T) {
	t.Parallel()
	forEachHarness(t, func(t *testing.T, harness testHarness) {
		target := interactionTarget(t)
		endpoint := startTokenExchangeEndpoint(t, "exchanged-mcp-token")
		mcpURL, server := e2efixture.StartMCPMock(t)
		template, _ := createMCPReferenceTemplate(t, harness, &v1alpha3.RemoteMCPServer{
			ObjectMeta: metav1.ObjectMeta{GenerateName: "token-exchange-mcp-", Namespace: "kagent"},
			Spec: v1alpha3.RemoteMCPServerSpec{
				Description: "MCP token exchange E2E fixture",
				Protocol:    v1alpha3.RemoteMCPServerProtocolStreamableHttp,
				URL:         mcpURL,
				TokenExchange: &v1alpha3.TokenExchange{
					TokenURL:        endpoint.tokenURL,
					SubjectActorJWT: v1alpha3.ActorJWT{Audiences: []string{"mcp-token-exchange-e2e"}, ExpirationSeconds: new(int64(600))},
				},
			},
		}, false)
		require.Empty(t, endpoint.requests(), "an exchange needs an executing Actor, so discovery must wait for the runtime")
		fixture := newInteractionFixtureForTemplate(t, harness, target, template)

		_, _, task := fixture.send(t, "Add 3 and 5 using the configured MCP server.")

		require.Equal(t, a2atype.TaskStateCompleted, task.Status.State)
		require.Contains(t, e2efixture.TaskText(task), "result is 8")
		toolCalls := 0
		for _, request := range server.Requests() {
			if bytes.Contains(request.Body, []byte(`"method":"tools/call"`)) {
				toolCalls++
				require.Equal(t, "Bearer exchanged-mcp-token", request.Headers.Get("Authorization"))
			}
		}
		require.Positive(t, toolCalls, "the runtime must call the MCP tool")
		endpoint.assertSubject(t, fixture, "mcp-token-exchange-e2e")
	})
}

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
// assertSubject checks that every exchange presented the fixture Actor's own
// JWT for audience.
func (e tokenExchangeEndpoint) assertSubject(t *testing.T, fixture *interactionFixture, audience string) {
	t.Helper()
	actor, err := e2efixture.FindSubstrateActor(fixture.ctx, fixture.system, "kagent", substrate.ActorName(fixture.sessionID))
	require.NoError(t, err)
	exchanges := e.requests()
	require.NotEmpty(t, exchanges, "the gateway must exchange a token")
	for _, form := range exchanges {
		e2efixture.AssertInjectedActorJWT(t, form.Get("subject_token"), audience, actor.GetMetadata().GetUid())
	}
}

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
	tokenURL, err := url.Parse(e2efixture.ReachableServerURL(t, "http://"+listener.Addr().String(), "/token"))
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
