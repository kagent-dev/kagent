package v1alpha3

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
)

func testTokenExchangeValidation(t *testing.T, cl ctrlclient.Client, namespace string) {
	valid := func() *TokenExchange {
		return &TokenExchange{TokenURL: "https://sts.example.com/v1/token", SubjectActorJWT: ActorJWT{Audiences: []string{"sts"}}}
	}
	// create submits the exchange on one kind and returns the stored copy.
	create := func(t *testing.T, kind string, exchange *TokenExchange) (*TokenExchange, error) {
		metadata := metav1.ObjectMeta{GenerateName: "token-exchange-", Namespace: namespace}
		switch kind {
		case "ModelConfig":
			object := &ModelConfig{ObjectMeta: metadata, Spec: ModelConfigSpec{Provider: ModelProviderOpenAI, Model: "test", TokenExchange: exchange}}
			if err := cl.Create(t.Context(), object); err != nil {
				return nil, err
			}
			return object.Spec.TokenExchange, cl.Get(t.Context(), ctrlclient.ObjectKeyFromObject(object), object)
		case "RemoteMCPServer":
			object := &RemoteMCPServer{ObjectMeta: metadata, Spec: RemoteMCPServerSpec{URL: "https://mcp.example.com", TokenExchange: exchange}}
			if err := cl.Create(t.Context(), object); err != nil {
				return nil, err
			}
			return object.Spec.TokenExchange, cl.Get(t.Context(), ctrlclient.ObjectKeyFromObject(object), object)
		default:
			object := &EgressPolicy{ObjectMeta: metadata, Spec: EgressPolicySpec{Destinations: []EgressDestination{{
				Origin: "https://api.example.com", Rules: []EgressRule{{Header: "Authorization", Prefix: new("Bearer "), TokenExchange: exchange}},
			}}}}
			if err := cl.Create(t.Context(), object); err != nil {
				return nil, err
			}
			return object.Spec.Destinations[0].Rules[0].TokenExchange, cl.Get(t.Context(), ctrlclient.ObjectKeyFromObject(object), object)
		}
	}
	kinds := []string{"ModelConfig", "RemoteMCPServer", "EgressPolicy"}

	for _, kind := range kinds {
		t.Run("Given a "+kind+", when it is created with every tokenExchange field set, assert that admission stores it with the default subject lifetime", func(t *testing.T) {
			exchange := valid()
			exchange.Audiences = []string{"//iam.googleapis.com/projects/123/locations/global/workloadIdentityPools/ate/providers/actors"}
			exchange.Resources = []string{"https://storage.example.com/bucket", "https://api.example.com/a%20b?x=1", "https://[::1]:8443/x", "urn:example:resource"}
			exchange.Scopes = []string{"https://www.googleapis.com/auth/cloud-platform", "read"}
			exchange.RequestedTokenType = new("urn:ietf:params:oauth:token-type:access_token")
			exchange.AdditionalParameters = []TokenExchangeParameter{{Name: "options", Value: `{"userProject":"p"}`}, {Name: "options", Value: "second"}}

			stored, err := create(t, kind, exchange)

			require.NoError(t, err)
			want := exchange.DeepCopy()
			want.SubjectActorJWT.ExpirationSeconds = new(int64(900))
			require.Equal(t, want, stored)
		})
	}

	scenarios := []struct {
		name   string
		mutate func(*TokenExchange)
		reject string
	}{
		{"an http token URL", func(e *TokenExchange) { e.TokenURL = "http://sts.example.com/token" }, "tokenUrl"},
		{"a token URL with userinfo", func(e *TokenExchange) { e.TokenURL = "https://user@sts.example.com/token" }, "tokenUrl"},
		{"a token URL with a query", func(e *TokenExchange) { e.TokenURL = "https://sts.example.com/token?a=b" }, "tokenUrl"},
		{"a token URL with an empty query", func(e *TokenExchange) { e.TokenURL = "https://sts.example.com/token?" }, "tokenUrl"},
		{"a token URL with a fragment", func(e *TokenExchange) { e.TokenURL = "https://sts.example.com/token#f" }, "tokenUrl"},
		{"a token URL with an IP address host", func(e *TokenExchange) { e.TokenURL = "https://10.0.0.1/token" }, "tokenUrl"},
		{"a token URL with port zero", func(e *TokenExchange) { e.TokenURL = "https://sts.example.com:0/token" }, "tokenUrl"},
		{"a token URL longer than 2048 characters", func(e *TokenExchange) { e.TokenURL = "https://sts.example.com/" + strings.Repeat("a", 2048) }, "tokenUrl"},
		{"a token URL with an invalid escape", func(e *TokenExchange) { e.TokenURL = "https://sts.example.com/50%" }, "tokenUrl"},
		{"a token URL whose hostname is longer than 253 characters", func(e *TokenExchange) {
			e.TokenURL = "https://" + strings.Repeat(strings.Repeat("a", 63)+".", 4) + "example.com/token"
		}, "tokenUrl"},
		{"no subject audiences", func(e *TokenExchange) { e.SubjectActorJWT.Audiences = nil }, "audiences"},
		{"the reserved runtime audience as a subject audience", func(e *TokenExchange) { e.SubjectActorJWT.Audiences = []string{"sts", "kagent-runtime"} }, "the runtime control-plane audience is reserved"},
		{"a subject lifetime under 300 seconds", func(e *TokenExchange) { e.SubjectActorJWT.ExpirationSeconds = new(int64(299)) }, "expirationSeconds"},
		{"an empty audience", func(e *TokenExchange) { e.Audiences = []string{""} }, "audiences"},
		{"a duplicate audience", func(e *TokenExchange) { e.Audiences = []string{"a", "a"} }, "audiences"},
		{"a relative resource", func(e *TokenExchange) { e.Resources = []string{"/bucket"} }, "resources"},
		{"a resource with a fragment", func(e *TokenExchange) { e.Resources = []string{"https://storage.example.com/bucket#f"} }, "resources"},
		{"a resource with an invalid escape", func(e *TokenExchange) { e.Resources = []string{"https://api.example.com/50%"} }, "resources"},
		{"a resource with a non-numeric port", func(e *TokenExchange) { e.Resources = []string{"https://api.example.com:abc/"} }, "resources"},
		{"a resource with an invalid host character", func(e *TokenExchange) { e.Resources = []string{"https://exa{mple.com/"} }, "resources"},
		{"a scope containing a space", func(e *TokenExchange) { e.Scopes = []string{"read write"} }, "scopes"},
		{"a scope containing a double quote", func(e *TokenExchange) { e.Scopes = []string{`re"ad`} }, "scopes"},
		{"an empty scope", func(e *TokenExchange) { e.Scopes = []string{""} }, "scopes"},
		{"an empty requested token type", func(e *TokenExchange) { e.RequestedTokenType = new("") }, "requestedTokenType"},
		{"a reserved additional parameter name", func(e *TokenExchange) {
			e.AdditionalParameters = []TokenExchangeParameter{{Name: "subject_token", Value: "forged"}}
		}, "this RFC 8693 parameter is set by its own tokenExchange field"},
		{"an additional parameter without a value", func(e *TokenExchange) { e.AdditionalParameters = []TokenExchangeParameter{{Name: "options"}} }, "value"},
		{"seventeen additional parameters", func(e *TokenExchange) {
			e.AdditionalParameters = slicesRepeat(TokenExchangeParameter{Name: "options", Value: "v"}, 17)
		}, "additionalParameters"},
	}
	for _, kind := range kinds {
		for _, scenario := range scenarios {
			t.Run("Given a "+kind+", when it is created with "+scenario.name+", assert that admission rejects the field", func(t *testing.T) {
				exchange := valid()
				scenario.mutate(exchange)

				_, err := create(t, kind, exchange)

				require.True(t, apierrors.IsInvalid(err), "want Invalid, got %v", err)
				require.ErrorContains(t, err, scenario.reject)
			})
		}
	}

	conflicts := []struct {
		name   string
		object ctrlclient.Object
		reject string
	}{
		{"a ModelConfig with tokenExchange and actorJwt", &ModelConfig{Spec: ModelConfigSpec{Provider: ModelProviderOpenAI, Model: "test", TokenExchange: valid(), ActorJWT: &ActorJWT{Audiences: []string{"service"}}}}, "at most one of the fields"},
		{"a ModelConfig with tokenExchange and an API key Secret", &ModelConfig{Spec: ModelConfigSpec{Provider: ModelProviderOpenAI, Model: "test", TokenExchange: valid(), APIKeySecret: "auth", APIKeySecretKey: "key"}}, "at most one of the fields"},
		{"a ModelConfig with tokenExchange and disabled tokenPassthrough", &ModelConfig{Spec: ModelConfigSpec{Provider: ModelProviderOpenAI, Model: "test", TokenExchange: valid(), TokenPassthrough: new(false)}}, "at most one of the fields"},
		{"a Bedrock ModelConfig with tokenExchange", &ModelConfig{Spec: ModelConfigSpec{Provider: ModelProviderBedrock, Model: "test", Bedrock: &BedrockConfig{Region: "us-east-1"}, TokenExchange: valid()}}, "Bedrock requires AWS credentials and does not support tokenExchange"},
		{"an Ollama ModelConfig with tokenExchange", &ModelConfig{Spec: ModelConfigSpec{Provider: ModelProviderOllama, Model: "test:cloud", Ollama: &OllamaConfig{}, TokenExchange: valid()}}, "tokenExchange requires a provider with a configurable endpoint and header credentials"},
		{"a Vertex ModelConfig with tokenExchange", &ModelConfig{Spec: ModelConfigSpec{Provider: ModelProviderGeminiVertexAI, Model: "test", TokenExchange: valid()}}, "tokenExchange requires a provider with a configurable endpoint and header credentials"},
		{"a RemoteMCPServer with tokenExchange and actorJwt", &RemoteMCPServer{Spec: RemoteMCPServerSpec{URL: "https://mcp.example.com", TokenExchange: valid(), ActorJWT: &ActorJWT{Audiences: []string{"service"}}}}, "at most one of the fields"},
		{"a RemoteMCPServer with tokenExchange and tokenPassthrough", &RemoteMCPServer{Spec: RemoteMCPServerSpec{URL: "https://mcp.example.com", TokenExchange: valid(), TokenPassthrough: new(true)}}, "at most one of the fields"},
		{"a RemoteMCPServer with tokenExchange and an Authorization header", &RemoteMCPServer{Spec: RemoteMCPServerSpec{URL: "https://mcp.example.com", TokenExchange: valid(), HeadersFrom: []ValueRef{{Name: "aUTHORIZATION", Value: "conflict"}}}}, "headersFrom cannot set Authorization when tokenExchange is enabled"},
		{"an EgressPolicy rule with tokenExchange and actorJwt", &EgressPolicy{Spec: EgressPolicySpec{Destinations: []EgressDestination{{Origin: "https://api.example.com", Rules: []EgressRule{{Header: "Authorization", TokenExchange: valid(), ActorJWT: &ActorJWT{Audiences: []string{"service"}}}}}}}}, "exactly one of the fields"},
		{"an EgressPolicy rule with tokenExchange and a Secret", &EgressPolicy{Spec: EgressPolicySpec{Destinations: []EgressDestination{{Origin: "https://api.example.com", Rules: []EgressRule{{Header: "Authorization", TokenExchange: valid(), SecretKeyRef: &corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: "auth"}, Key: "key"}}}}}}}, "exactly one of the fields"},
		{"an EgressPolicy with tokenExchange on a wildcard origin", &EgressPolicy{Spec: EgressPolicySpec{Destinations: []EgressDestination{{Origin: "https://*.example.com", Rules: []EgressRule{{Header: "Authorization", TokenExchange: valid()}}}}}}, "rules require an exact HTTP(S) origin"},
	}
	for _, conflict := range conflicts {
		t.Run("Given a valid tokenExchange, when "+conflict.name+" is created, assert that admission rejects the combination", func(t *testing.T) {
			conflict.object.SetNamespace(namespace)
			conflict.object.SetGenerateName("token-exchange-conflict-")

			err := cl.Create(t.Context(), conflict.object)

			require.True(t, apierrors.IsInvalid(err), "want Invalid, got %v", err)
			require.ErrorContains(t, err, conflict.reject)
		})
	}

	t.Run("Given a RemoteMCPServer with tokenExchange, when it also sets a header other than Authorization, assert that admission accepts it", func(t *testing.T) {
		server := &RemoteMCPServer{ObjectMeta: metav1.ObjectMeta{GenerateName: "token-exchange-header-", Namespace: namespace}, Spec: RemoteMCPServerSpec{
			URL: "https://mcp.example.com", TokenExchange: valid(), HeadersFrom: []ValueRef{{Name: "X-Tenant", Value: "a"}},
		}}

		require.NoError(t, cl.Create(t.Context(), server))
	})
}

func slicesRepeat[T any](value T, count int) []T {
	out := make([]T, count)
	for i := range out {
		out[i] = value
	}
	return out
}
