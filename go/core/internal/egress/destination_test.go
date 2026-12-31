package egress

import (
	"fmt"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kagent-dev/kagent/go/core/pkg/egresspolicy"
)

func TestCanonicalAccess(t *testing.T) {
	credential := Credential{Origin: "https://API.example.com", Header: "Authorization", URI: "ate-secret://k8s.io/default/team/auth/token"}
	access, err := CanonicalAccess([]string{"https://*.example.com", "https://api.example.com:0443", "https://API.example.com.", "https://api.example.com:8443", "http://api.example.com"}, []Credential{credential, credential}, nil)
	require.NoError(t, err)
	require.Equal(t, []string{"http://api.example.com:80", "https://*.example.com:443", "https://api.example.com:443", "https://api.example.com:8443"}, access.Destinations)
	require.Len(t, access.Credentials, 1)
	require.Equal(t, "https://api.example.com:443", access.Credentials[0].Origin)
	_, err = CanonicalAccess([]string{credential.Origin}, []Credential{credential}, []egresspolicy.GatewayTarget{{Origin: "https://API.example.com", Header: "authorization"}})
	require.ErrorContains(t, err, "cannot combine caller-token passthrough with gateway credentials")
	_, err = CanonicalAccess([]string{credential.Origin}, []Credential{credential}, []egresspolicy.GatewayTarget{{Origin: "https://api.example.com:8443", Header: "authorization"}, {Origin: "http://api.example.com:443", Header: "authorization"}})
	require.NoError(t, err, "caller tokens on different origins do not conflict")
	for _, raw := range []string{"https://*", "https://*.com", "https://foo.*.com", "https://192.0.2.1", "https://[::1]", "https://user@api.example.com", "https://api.example.com/", "https://api.example.com?", "https://api.example.com#", "https://api.example.com:", "https://api.example.com:0", "https://api.example.com:65536", "ftp://api.example.com"} {
		t.Run(raw, func(t *testing.T) {
			_, err := ParseOrigin(raw)
			require.Error(t, err)
		})
	}
	for _, allowed := range []string{"https://*.example.com", "http://api.example.com", "https://api.example.com:8443"} {
		_, err := CanonicalAccess([]string{allowed}, []Credential{credential}, nil)
		require.ErrorContains(t, err, "not explicitly allowed", "credential must require its exact origin")
	}
	_, err = CanonicalAccess([]string{"http://api.example.com:443", "https://api.example.com"}, nil, nil)
	require.ErrorContains(t, err, "both HTTP and HTTPS")
	var origins []string
	for i := range 257 {
		origins = append(origins, fmt.Sprintf("https://api%d.example.com", i))
	}
	_, err = CanonicalAccess(origins, nil, nil)
	require.ErrorContains(t, err, "256 rules")
}

func TestCredentialsIsolatePortsAndRejectProtectedHeaders(t *testing.T) {
	one := Credential{Origin: "https://api.example.com", Header: "Authorization", URI: "ate-secret://k8s.io/default/team/auth/token"}
	two := one
	two.Origin, two.URI = "https://api.example.com:8443", "ate-secret://k8s.io/default/team/other/token"
	bindings, err := CanonicalCredentials([]Credential{one, two})
	require.NoError(t, err)
	require.Len(t, bindings, 2)
	for _, header := range []string{"hOsT", "Content-Length", "Connection", "Transfer-Encoding", "Cookie", "Proxy-Authorization"} {
		one.Header = header
		_, err := CanonicalCredentials([]Credential{one})
		require.Error(t, err)
	}
}

func TestOrigin(t *testing.T) {
	for _, tt := range []struct{ raw, want string }{
		{"https://API.Example.com./v1?key=private#fragment", "https://api.example.com:443"},
		{"http://user:password@model.example:8080/v1", "http://model.example:8080"},
		{"https://model.example:8443/v1", "https://model.example:8443"},
		{"http://collector/v1/traces", "http://collector:80"},
		{"http://[2001:db8::1]:4317", "http://[2001:db8::1]:4317"},
	} {
		t.Run(tt.raw, func(t *testing.T) {
			u, err := url.Parse(tt.raw)
			require.NoError(t, err)
			require.Equal(t, tt.want, Origin(u))
		})
	}
}

func TestTLSPassthroughDestination(t *testing.T) {
	t.Run("Given a hostname and port, when a passthrough grant is parsed, assert that it is canonical and keeps its port", func(t *testing.T) {
		for _, tt := range []struct{ raw, want string }{
			{TLSPassthroughDestination("cache.example.com", 443), "tls://cache.example.com:443"},
			{"tls://Cache.Example.com.:08443", "tls://cache.example.com:8443"},
			{"tls://*.example.com:443", "tls://*.example.com:443"},
		} {
			u, err := ParseDestination(tt.raw)
			require.NoError(t, err, tt.raw)
			require.Equal(t, tt.want, u.String())
		}
	})
	for _, raw := range []string{"tls://cache.example.com", "tls://cache.example.com:", "tls://cache.example.com:0", "tls://cache.example.com:65536", "tls://192.0.2.1:443", "tls://*.com:443", "tls://user@cache.example.com:443", "tls://cache.example.com:443/", "ftp://cache.example.com:21"} {
		t.Run("Given a malformed passthrough grant, when "+strings.ReplaceAll(raw, "/", "|")+" is parsed, assert that it is rejected", func(t *testing.T) {
			_, err := ParseDestination(raw)
			require.Error(t, err)
			if strings.HasPrefix(raw, "tls://") {
				require.ErrorContains(t, err, "TLS passthrough destination")
				require.NotContains(t, err.Error(), "tls://", "the internal scheme is not shown to users")
			}
		})
	}
	t.Run("Given an HTTP(S) origin, when it is parsed as a destination, assert that it matches ParseOrigin", func(t *testing.T) {
		for _, raw := range []string{"https://API.example.com", "http://api.example.com:8080"} {
			origin, err := ParseOrigin(raw)
			require.NoError(t, err)
			destination, err := ParseDestination(raw)
			require.NoError(t, err)
			require.Equal(t, origin.String(), destination.String())
		}
	})
	t.Run("Given a passthrough grant, when it is parsed as an HTTP(S) origin, assert that it is rejected", func(t *testing.T) {
		_, err := ParseOrigin("tls://cache.example.com:443")
		require.Error(t, err)
	})
}

func TestCanonicalAccessTLSPassthrough(t *testing.T) {
	passthrough := "tls://cache.example.com:443"
	t.Run("Given passthrough and intercepted grants on different hosts and ports, when access is canonicalized, assert that all are retained", func(t *testing.T) {
		access, err := CanonicalAccess([]string{"tls://Cache.example.com:443", passthrough, "https://api.example.com", "https://cache.example.com:8443"}, nil, nil)
		require.NoError(t, err)
		require.Equal(t, []string{"https://api.example.com:443", "https://cache.example.com:8443", passthrough}, access.Destinations)
	})
	for _, intercepted := range []string{"https://cache.example.com", "http://cache.example.com:443"} {
		t.Run("Given a passthrough grant, when "+strings.ReplaceAll(intercepted, "/", "|")+" is granted on the same host and port, assert that the conflict is rejected", func(t *testing.T) {
			for _, destinations := range [][]string{{passthrough, intercepted}, {intercepted, passthrough}} {
				_, err := CanonicalAccess(destinations, nil, nil)
				require.ErrorContains(t, err, "both intercepted and passed through")
			}
		})
	}
	for _, scenario := range []struct{ name, origin, reason string }{
		{"the grant itself", passthrough, "credential injection requires an exact HTTP(S) DNS origin"},
		{"the HTTPS origin of its host and port", "https://cache.example.com", "is not explicitly allowed"},
	} {
		t.Run("Given a passthrough grant, when a credential is bound to "+scenario.name+", assert that the binding is rejected", func(t *testing.T) {
			_, err := CanonicalAccess([]string{passthrough}, []Credential{{Origin: scenario.origin, Header: "Authorization", URI: "ate-secret://k8s.io/default/team/auth/token"}}, nil)
			require.ErrorContains(t, err, scenario.reason)
		})
	}
	t.Run("Given a passthrough grant, when a caller token targets it, assert that the target is rejected as not an HTTP(S) origin", func(t *testing.T) {
		_, err := CanonicalAccess([]string{passthrough}, nil, []egresspolicy.GatewayTarget{{Origin: passthrough, Header: "authorization"}})
		require.ErrorContains(t, err, "gateway target requires an exact HTTP(S) DNS origin")
	})
}

func TestAccessAllows(t *testing.T) {
	access, err := CanonicalAccess([]string{"https://api.example.com", "https://*.wild.example.com", "http://plain.example.com"}, nil, nil)
	require.NoError(t, err)
	scenarios := []struct {
		name   string
		origin string
		want   bool
	}{
		{"an exact origin", "https://api.example.com", true},
		{"a different port", "https://api.example.com:8443", false},
		{"a different scheme", "http://api.example.com", false},
		{"one label under a wildcard", "https://a.wild.example.com", true},
		{"two labels under a wildcard", "https://a.b.wild.example.com", false},
		{"the wildcard's own domain", "https://wild.example.com", false},
		{"an HTTP origin on its default port", "http://plain.example.com:80", true},
	}
	for _, s := range scenarios {
		t.Run("Given grants with an exact and a wildcard origin, when checking "+s.name+", assert that Allows is "+fmt.Sprint(s.want), func(t *testing.T) {
			origin, err := ParseOrigin(s.origin)
			require.NoError(t, err)
			require.Equal(t, s.want, access.Allows(origin))
		})
	}
}

func TestOriginOf(t *testing.T) {
	const ungrantable = "ungrantable"
	scenarios := []struct {
		name   string
		target string
		want   string // the origin, ungrantable, or empty when the target names no host
	}{
		{"a full URL with a path", "https://api.github.com/repos/x?page=2", "https://api.github.com:443"},
		{"a bare host", "api.github.com", "https://api.github.com:443"},
		{"a host and port", "api.github.com:8443/v1", "https://api.github.com:8443"},
		{"an HTTP URL", "http://Plain.Example.com/x", "http://plain.example.com:80"},
		{"an IP address", "10.0.0.1:8080", ungrantable},
		{"an IP URL", "http://169.254.169.254/latest", ungrantable},
		{"a non-HTTP scheme", "ftp://files.example.com/a", ungrantable},
		{"an unparseable URL", "https://exa mple.com/%zz", ungrantable},
		{"a wildcard", "https://*.github.com", ungrantable},
		{"a single-label host", "http://localhost:8080", "http://localhost:8080"},
		{"an internal DNS name", "http://metadata.google.internal/computeMetadata/v1", "http://metadata.google.internal:80"},
		{"a cluster service", "http://api.team-a.svc.cluster.local:8080/x", "http://api.team-a.svc.cluster.local:8080"},
		{"a bare word", "kubectl", ""},
		{"a Kubernetes resource", "pods/team-a", ""},
		{"an SSH remote", "git@github.com:org/repo.git", ""},
	}
	for _, s := range scenarios {
		t.Run(fmt.Sprintf("Given %s, when reducing it, assert that OriginOf returns %q", s.name, s.want), func(t *testing.T) {
			origin, isHost := OriginOf(s.target)
			got := ""
			switch {
			case origin != nil:
				got = origin.String()
			case isHost:
				got = ungrantable
			}
			require.Equal(t, s.want, got)
		})
	}
}

func TestClusterInternal(t *testing.T) {
	scenarios := []struct {
		origin string
		want   bool
	}{
		{"https://api.github.com", false},
		{"https://kubernetes.default", true},
		{"https://kubernetes.default.svc", true},
		{"http://api.team-a.svc.cluster.local:8080", true},
		{"https://db.corp.internal", true},
		{"https://internal.example.com", false},
	}
	for _, s := range scenarios {
		t.Run(fmt.Sprintf("Given the origin %s, when classifying it, assert that ClusterInternal is %v", s.origin, s.want), func(t *testing.T) {
			origin, err := ParseOrigin(s.origin)
			require.NoError(t, err)
			require.Equal(t, s.want, ClusterInternal(origin))
		})
	}
}
