package egress

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func tokenExchangeCredential() Credential {
	return Credential{Origin: "https://api.example.com", Header: "Authorization", Prefix: "Bearer ", TokenExchange: &TokenExchange{
		TokenURL:             "https://sts.example.com/v1/token",
		Subject:              ActorJWT{Audiences: []string{"pool", "extra"}, ExpirationSeconds: 900},
		Audiences:            []string{"b", "a"},
		Resources:            []string{"https://api.example.com"},
		Scopes:               []string{"write", "read"},
		RequestedTokenType:   "urn:ietf:params:oauth:token-type:access_token",
		AdditionalParameters: []TokenExchangeParameter{{Name: "options", Value: "z"}, {Name: "client_id", Value: "a"}},
	}}
}

func TestTokenExchangeCredentials(t *testing.T) {
	t.Run("Given two exchanges that differ only in set order, when credentials are canonicalized, assert that they merge without mutating the inputs", func(t *testing.T) {
		base, reordered := tokenExchangeCredential(), tokenExchangeCredential()
		slices.Reverse(reordered.TokenExchange.Audiences)
		slices.Reverse(reordered.TokenExchange.Scopes)
		slices.Reverse(reordered.TokenExchange.Subject.Audiences)

		canonical, err := CanonicalCredentials([]Credential{base, reordered})

		require.NoError(t, err)
		require.Len(t, canonical, 1)
		require.Equal(t, []string{"a", "b"}, canonical[0].TokenExchange.Audiences)
		require.Equal(t, []string{"read", "write"}, canonical[0].TokenExchange.Scopes)
		require.Equal(t, []string{"extra", "pool"}, canonical[0].TokenExchange.Subject.Audiences)
		require.Equal(t, []string{"options", "client_id"}, []string{canonical[0].TokenExchange.AdditionalParameters[0].Name, canonical[0].TokenExchange.AdditionalParameters[1].Name}, "additional parameters keep their order")
		require.Equal(t, []string{"b", "a"}, base.TokenExchange.Audiences)
	})

	t.Run("Given a canonical exchange, when it is stored as JSON and read back, assert that it still equals the original", func(t *testing.T) {
		canonical, err := CanonicalCredentials([]Credential{tokenExchangeCredential()})
		require.NoError(t, err)

		encoded, err := json.Marshal(canonical)
		require.NoError(t, err)
		var decoded []Credential
		require.NoError(t, json.Unmarshal(encoded, &decoded))

		require.Len(t, decoded, 1)
		require.True(t, canonical[0].Equal(decoded[0]))
	})

	t.Run("Given an Actor JWT on one header, when an exchange is bound to the same header, assert that the conflict is rejected", func(t *testing.T) {
		actor := Credential{Origin: "https://api.example.com", Header: "Authorization", Prefix: "Bearer ", ActorJWT: &ActorJWT{Audiences: []string{"pool"}, ExpirationSeconds: 900}}

		_, err := CanonicalCredentials([]Credential{actor, tokenExchangeCredential()})

		require.ErrorContains(t, err, "conflicting credentials")
	})

	for _, scenario := range []struct {
		name   string
		modify func(*Credential)
	}{
		{"a different token URL", func(c *Credential) { c.TokenExchange.TokenURL = "https://sts.example.com/v2/token" }},
		{"a different subject lifetime", func(c *Credential) { c.TokenExchange.Subject.ExpirationSeconds = 600 }},
		{"a different scope", func(c *Credential) { c.TokenExchange.Scopes = []string{"read"} }},
		{"reordered additional parameters", func(c *Credential) { slices.Reverse(c.TokenExchange.AdditionalParameters) }},
	} {
		t.Run("Given an exchange on one header, when a second binds "+scenario.name+" to it, assert that the conflict is rejected", func(t *testing.T) {
			other := tokenExchangeCredential()
			other.TokenExchange.AdditionalParameters = slices.Clone(other.TokenExchange.AdditionalParameters)
			scenario.modify(&other)

			_, err := CanonicalCredentials([]Credential{tokenExchangeCredential(), other})

			require.ErrorContains(t, err, "conflicting credentials")
		})
	}

	for _, scenario := range []struct {
		name   string
		modify func(*Credential)
	}{
		{"a Secret source as well", func(c *Credential) { c.URI = "ate-secret://k8s.io/default/team/auth/token" }},
		{"an Actor JWT source as well", func(c *Credential) { c.ActorJWT = &ActorJWT{Audiences: []string{"pool"}, ExpirationSeconds: 900} }},
		{"a plain HTTP token URL", func(c *Credential) { c.TokenExchange.TokenURL = "http://sts.example.com/token" }},
		{"a token URL with a query", func(c *Credential) { c.TokenExchange.TokenURL = "https://sts.example.com/token?x=1" }},
		{"a token URL with user information", func(c *Credential) { c.TokenExchange.TokenURL = "https://user@sts.example.com/token" }},
		{"a token URL with an invalid escape", func(c *Credential) { c.TokenExchange.TokenURL = "https://sts.example.com/50%" }},
		{"a token URL with an IP address host", func(c *Credential) { c.TokenExchange.TokenURL = "https://10.0.0.1/token" }},
		{"a token URL whose hostname is longer than 253 characters", func(c *Credential) {
			c.TokenExchange.TokenURL = "https://" + strings.Repeat(strings.Repeat("a", 63)+".", 4) + "example.com/token"
		}},
		{"a token URL with port zero", func(c *Credential) { c.TokenExchange.TokenURL = "https://sts.example.com:0/token" }},
		{"a resource with an invalid escape", func(c *Credential) { c.TokenExchange.Resources = []string{"https://api.example.com/50%"} }},
		{"a resource with a non-numeric port", func(c *Credential) { c.TokenExchange.Resources = []string{"https://api.example.com:abc/"} }},
		{"a relative resource", func(c *Credential) { c.TokenExchange.Resources = []string{"/bucket"} }},
		{"a resource with a fragment", func(c *Credential) { c.TokenExchange.Resources = []string{"https://api.example.com/x#f"} }},
		{"no subject audience", func(c *Credential) { c.TokenExchange.Subject.Audiences = nil }},
		{"the runtime audience on the subject", func(c *Credential) { c.TokenExchange.Subject.Audiences = []string{"kagent-runtime"} }},
		{"a duplicate audience", func(c *Credential) { c.TokenExchange.Audiences = []string{"a", "a"} }},
		{"an empty scope", func(c *Credential) { c.TokenExchange.Scopes = []string{""} }},
		{"seventeen resources", func(c *Credential) {
			c.TokenExchange.Resources = nil
			for i := range 17 {
				c.TokenExchange.Resources = append(c.TokenExchange.Resources, "urn:r:"+string(rune('a'+i)))
			}
		}},
		{"a reserved additional parameter", func(c *Credential) {
			c.TokenExchange.AdditionalParameters = []TokenExchangeParameter{{Name: "subject_token", Value: "x"}}
		}},
		{"an empty additional parameter value", func(c *Credential) {
			c.TokenExchange.AdditionalParameters = []TokenExchangeParameter{{Name: "client_id"}}
		}},
	} {
		t.Run("Given an exchange with "+scenario.name+", when credentials are canonicalized, assert that it is rejected", func(t *testing.T) {
			credential := tokenExchangeCredential()
			scenario.modify(&credential)

			_, err := CanonicalCredentials([]Credential{credential})

			require.Error(t, err)
		})
	}
}
