package substrate

import (
	"testing"

	"github.com/stretchr/testify/require"
	ateapipb "go.ate.dev/substrate/api/ateapi/v1"
	"google.golang.org/protobuf/proto"

	"github.com/kagent-dev/kagent/go/core/internal/egress"
)

func TestTokenExchangeHeaderUsesGatewayExchange(t *testing.T) {
	const origin = "https://api.example.com:443"
	credential := egress.Credential{Origin: origin, Header: "Authorization", Prefix: "Bearer ", TokenExchange: &egress.TokenExchange{
		TokenURL:             "https://sts.example.com/v1/token",
		Subject:              egress.ActorJWT{Audiences: []string{"pool"}, ExpirationSeconds: 600},
		Audiences:            []string{"service"},
		Resources:            []string{"https://api.example.com"},
		Scopes:               []string{"read", "write"},
		RequestedTokenType:   "urn:ietf:params:oauth:token-type:access_token",
		AdditionalParameters: []egress.TokenExchangeParameter{{Name: "client_id", Value: "agent"}},
	}}
	access := egress.Access{Destinations: []string{testControlPlaneURL, origin}, Credentials: []egress.Credential{credential}}

	t.Run("Given a token exchange credential, when the Actor policy compiles, assert that the header carries the whole exchange and the runtime keeps its own Actor JWT", func(t *testing.T) {
		policy, err := compileActorEgressPolicy(t.Context(), "team", access, testControlPlaneURL, "", nil)

		require.NoError(t, err)
		headers, err := policyHeaders(policy)
		require.NoError(t, err)
		outbound := headers[origin+"\x00authorization"]
		require.NotNil(t, outbound)
		require.Equal(t, "Bearer ", outbound.GetPrefix())
		require.Empty(t, outbound.GetCredentialUri())
		require.Nil(t, outbound.GetActorJwt())
		require.True(t, proto.Equal(&ateapipb.TokenExchangeSource{
			TokenUrl:             "https://sts.example.com/v1/token",
			SubjectActorJwt:      &ateapipb.ActorJwtSource{Audiences: []string{"pool"}, ExpirationSeconds: 600},
			Audiences:            []string{"service"},
			Resources:            []string{"https://api.example.com"},
			Scopes:               []string{"read", "write"},
			RequestedTokenType:   "urn:ietf:params:oauth:token-type:access_token",
			AdditionalParameters: []*ateapipb.FormEntry{{Key: "client_id", Value: "agent"}},
		}, outbound.GetTokenExchange()), "got %v", outbound.GetTokenExchange())
		require.Equal(t, []string{RuntimeJWTAudience}, headers[testControlPlaneURL+"\x00authorization"].GetActorJwt().GetAudiences())
	})

	t.Run("Given a token exchange credential, when the golden policy compiles, assert that the exchange is kept", func(t *testing.T) {
		policy, err := goldenEgressPolicy("team", egress.Access{Destinations: []string{origin}, Credentials: []egress.Credential{credential}})

		require.NoError(t, err)
		headers, err := policyHeaders(&ateapipb.EgressPolicy{Rules: policy.Rules})
		require.NoError(t, err)
		require.Equal(t, "https://sts.example.com/v1/token", headers[origin+"\x00authorization"].GetTokenExchange().GetTokenUrl())
	})
}
