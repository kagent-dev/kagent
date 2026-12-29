package egress

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kagent-dev/kagent/go/core/pkg/egresspolicy"
)

func TestCanonicalCredentials(t *testing.T) {
	base := Credential{Origin: "https://API.Example.com.", Header: "Authorization", Prefix: "Bearer ", URI: "ate-secret://k8s.io/default/team/auth/token"}
	got, err := CanonicalCredentials([]Credential{base, base})
	require.NoError(t, err)
	require.Equal(t, []Credential{{Origin: "https://api.example.com:443", Header: "authorization", Prefix: "Bearer ", URI: base.URI}}, got)
	require.Equal(t, "https://API.Example.com.", base.Origin)
	for _, test := range []struct {
		name   string
		change func(*Credential)
	}{
		{"wildcard", func(c *Credential) { c.Origin = "https://*.example.com" }},
		{"IP", func(c *Credential) { c.Origin = "https://192.0.2.1" }},
		{"header", func(c *Credential) { c.Header = "Authorization\r\nInjected" }},
		{"prefix", func(c *Credential) { c.Prefix = "Bearer\n" }},
		{"provider", func(c *Credential) { c.URI = "https://example.com/secret" }},
		{"missing key", func(c *Credential) { c.URI = "ate-secret://k8s.io/default/team/auth" }},
		{"empty key", func(c *Credential) { c.URI = "ate-secret://k8s.io/default/team/auth/" }},
		{"mixed case Kubernetes provider", func(c *Credential) { c.URI = "ate-secret://K8s.io/default/team/auth/token" }},
		{"Kubernetes provider port", func(c *Credential) { c.URI = "ate-secret://k8s.io:443/default/team/auth/token" }},
		{"mixed case external provider", func(c *Credential) { c.URI = "ate-secret://Provider.example/default/token" }},
		{"external provider port", func(c *Credential) { c.URI = "ate-secret://provider.example:443/default/token" }},
		{"empty provider port", func(c *Credential) { c.URI = "ate-secret://provider.example:/default/token" }},
		{"IPv6 provider", func(c *Credential) { c.URI = "ate-secret://[2001:db8::1]/default/token" }},
		{"missing provider", func(c *Credential) { c.URI = "ate-secret:///team/auth/token" }},
		{"userinfo", func(c *Credential) { c.URI = "ate-secret://user@provider.example/default/token" }},
		{"opaque", func(c *Credential) { c.URI = "ate-secret:provider.example/token" }},
		{"empty query", func(c *Credential) { c.URI += "?" }},
		{"fragment", func(c *Credential) { c.URI += "#token" }},
		{"empty fragment", func(c *Credential) { c.URI += "#" }},
		{"invalid escape", func(c *Credential) { c.URI = "ate-secret://provider.example/%xx" }},
		{"invalid provider DNS name", func(c *Credential) { c.URI = "ate-secret://provider_name/default/token" }},
		{"provider trailing dot", func(c *Credential) { c.URI = "ate-secret://provider.example./default/token" }},
		{"missing path", func(c *Credential) { c.URI = "ate-secret://provider.example" }},
		{"single path segment", func(c *Credential) { c.URI = "ate-secret://provider.example/token" }},
		{"empty path segment", func(c *Credential) { c.URI = "ate-secret://provider.example/default//token" }},
		{"empty first path segment", func(c *Credential) { c.URI = "ate-secret://provider.example//default/token" }},
		{"trailing slash", func(c *Credential) { c.URI = "ate-secret://provider.example/default/token/" }},
		{"encoded path", func(c *Credential) {
			c.URI = "ate-secret://provider.example/default/https%3A%2F%2Fapi.example.com%3A8443"
		}},
		{"encoded unreserved character", func(c *Credential) { c.URI = "ate-secret://provider.example/default/%74oken" }},
		{"unescaped space", func(c *Credential) { c.URI = "ate-secret://provider.example/default/session token" }},
		{"encoded Kubernetes key", func(c *Credential) { c.URI = "ate-secret://k8s.io/default/team/auth/%74oken" }},
		{"IP provider", func(c *Credential) { c.URI = "ate-secret://192.0.2.1/default/team/auth/token" }},
		{"missing locator", func(c *Credential) { c.URI = "ate-secret://k8s.io/team/auth/token" }},
		{"unsupported locator", func(c *Credential) { c.URI = "ate-secret://k8s.io/remote/team/auth/token" }},
		{"query", func(c *Credential) { c.URI += "?key=other" }},
	} {
		t.Run(test.name, func(t *testing.T) {
			binding := base
			test.change(&binding)
			_, err := CanonicalCredentials([]Credential{binding})
			require.Error(t, err)
		})
	}
	other := base
	other.URI = "ate-secret://k8s.io/default/team/other/token"
	_, err = CanonicalCredentials([]Credential{base, other})
	require.ErrorContains(t, err, "conflicting credentials")

	// Any provider class the gateway routes is a DNS subdomain authority.
	minted := Credential{Origin: "https://us-east5-aiplatform.googleapis.com", Header: "authorization", Prefix: "Bearer ", URI: CredentialURI("tokens.example.com", "team", "vertex", "credentials.json")}
	got, err = CanonicalCredentials([]Credential{minted})
	require.NoError(t, err)
	require.Equal(t, "ate-secret://tokens.example.com/default/team/vertex/credentials.json", got[0].URI)
}

func TestCanonicalGatewayTargets(t *testing.T) {
	target := egresspolicy.GatewayTarget{Origin: "https://API.Example.com.:0443", Header: "Authorization", Prefix: "Bearer "}
	got, err := CanonicalGatewayTargets([]egresspolicy.GatewayTarget{target, target, {Origin: "http://api.example.com", Header: "x-api-key"}})
	require.NoError(t, err)
	require.Equal(t, []egresspolicy.GatewayTarget{
		{Origin: "http://api.example.com:80", Header: "x-api-key"},
		{Origin: "https://api.example.com:443", Header: "authorization", Prefix: "Bearer "},
	}, got)
	for _, test := range []struct {
		name   string
		change func(*egresspolicy.GatewayTarget)
	}{
		{"wildcard", func(g *egresspolicy.GatewayTarget) { g.Origin = "https://*.example.com" }},
		{"path", func(g *egresspolicy.GatewayTarget) { g.Origin = "https://api.example.com/mcp" }},
		{"header", func(g *egresspolicy.GatewayTarget) { g.Header = "Authorization\r\nInjected" }},
		{"prefix", func(g *egresspolicy.GatewayTarget) { g.Prefix = "Bearer\n" }},
	} {
		t.Run(test.name, func(t *testing.T) {
			invalid := target
			test.change(&invalid)
			_, err := CanonicalGatewayTargets([]egresspolicy.GatewayTarget{invalid})
			require.Error(t, err)
		})
	}
	other := target
	other.Prefix = ""
	_, err = CanonicalGatewayTargets([]egresspolicy.GatewayTarget{target, other})
	require.ErrorContains(t, err, "conflicting gateway targets")
}

func TestCanonicalCredentialsExternalProvider(t *testing.T) {
	for _, uri := range []string{
		"ate-secret://provider.example/default/session-token",
		"ate-secret://caller-token.kagent.dev/default/token",
		"ate-secret://provider.example/default/api.example.com:8443",
		"ate-secret://caller-token.example/v1/https/api.example.com:8443",
	} {
		t.Run(uri, func(t *testing.T) {
			binding := Credential{Origin: "https://api.example.com:8443", Header: "authorization", Prefix: "Bearer ", URI: uri}
			got, err := CanonicalCredentials([]Credential{binding})
			require.NoError(t, err)
			require.Equal(t, []Credential{binding}, got)
		})
	}
}

func TestProviderCredentialURI(t *testing.T) {
	t.Run("Given an external provider, when a URI is built for a namespace and path, assert that the namespace is the first path segment", func(t *testing.T) {
		uri, err := ProviderCredentialURI("github-app.example.com", "team-a", "my-org/token")
		require.NoError(t, err)
		require.Equal(t, "ate-secret://github-app.example.com/team-a/my-org/token", uri)
		_, err = CanonicalCredentials([]Credential{{Origin: "https://api.github.com", Header: "Authorization", URI: uri}})
		require.NoError(t, err)
	})
	for _, scenario := range []struct{ name, provider, namespace, path string }{
		{"the Kubernetes Secret provider", "k8s.io", "team-a", "default/team-b/auth/token"},
		{"the kagent domain", "kagent.dev", "team-a", "token"},
		{"a kagent subdomain", "caller-token.kagent.dev", "team-a", "token"},
		{"an uppercase provider", "Provider.example.com", "team-a", "token"},
		{"a provider with a port", "provider.example.com:443", "team-a", "token"},
		{"a provider with a path", "provider.example.com/team-b", "team-a", "token"},
		{"an invalid namespace", "provider.example.com", "team-a/other", "token"},
		{"an empty path", "provider.example.com", "team-a", ""},
		{"a parent segment", "provider.example.com", "team-a", "../team-b/token"},
		{"a dot segment", "provider.example.com", "team-a", "./token"},
		{"a leading slash", "provider.example.com", "team-a", "/token"},
		{"a trailing slash", "provider.example.com", "team-a", "token/"},
		{"a percent escape", "provider.example.com", "team-a", "%2e%2e/token"},
		{"a query", "provider.example.com", "team-a", "token?x=1"},
		{"a fragment", "provider.example.com", "team-a", "token#x"},
		{"an overlong path", "provider.example.com", "team-a", strings.Repeat("a", 513)},
	} {
		t.Run("Given an external provider request, when a URI is built with "+scenario.name+", assert that it is refused", func(t *testing.T) {
			uri, err := ProviderCredentialURI(scenario.provider, scenario.namespace, scenario.path)
			require.Error(t, err)
			require.Empty(t, uri)
		})
	}
}
