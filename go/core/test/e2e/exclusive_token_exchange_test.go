package e2e_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kagent-dev/kagent/go/api/v1alpha3"
	"github.com/kagent-dev/kagent/go/core/internal/substrate"
)

// Exclusive: the egress gateway reads its token endpoint roots at startup, so
// this test restarts it, and the trust bundle it reads has one cluster-wide name.
func TestExclusiveEgressPolicyTokenExchange(t *testing.T) {
	f := newSandboxFixture(t)
	kube := interactionKubeClient(t)
	endpoint := startTokenExchangeEndpoint(t, "exchanged-e2e-token")
	trustTokenExchangeCA(t, kube, endpoint.caPEM)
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

	output := runSandboxCommand(t, f, instance.Id, fmt.Sprintf("wget -T 10 -qO- --header 'Authorization: placeholder' '%s'", origin))

	t.Run("Given a token exchange rule, when the sandbox calls the destination, assert that the request carries the exchanged token", func(t *testing.T) {
		require.Contains(t, output, "received")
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
