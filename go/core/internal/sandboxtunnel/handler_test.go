package sandboxtunnel

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	configv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/config/v1"
	"github.com/kagent-dev/kagent/go/core/internal/service/sandbox"
	"github.com/kagent-dev/kagent/go/core/internal/service/serviceerrors"
	"github.com/kagent-dev/kagent/go/core/internal/substrate"
	"github.com/kagent-dev/kagent/go/core/pkg/auth"
)

const (
	sandboxID   = "0190a6c4-5b7e-7c3d-8e9f-0a1b2c3d4e5f"
	sandboxHost = sandboxID + ".sandboxes.kagent.dev"
)

func TestParseTarget(t *testing.T) {
	valid := []struct {
		name      string
		authority string
		id        string
		port      int
	}{
		{"Given a canonical authority, when it is parsed, assert that the ID and port are returned", sandboxHost + ":8080", sandboxID, 8080},
		{"Given an uppercase authority, when it is parsed, assert that the ID is normalized", strings.ToUpper(sandboxHost) + ":1", sandboxID, 1},
		{"Given the highest port, when it is parsed, assert that it is accepted", sandboxHost + ":65535", sandboxID, 65535},
	}
	for _, scenario := range valid {
		t.Run(scenario.name, func(t *testing.T) {
			id, port, err := parseTarget(scenario.authority)

			require.NoError(t, err)
			require.Equal(t, scenario.id, id)
			require.Equal(t, scenario.port, port)
		})
	}
	invalid := []struct {
		name      string
		authority string
	}{
		{"Given an authority without a port, when it is parsed, assert that it is rejected", sandboxHost},
		{"Given a bare UUID host, when it is parsed, assert that it is rejected", sandboxID + ":8080"},
		{"Given a UUID under another domain, when it is parsed, assert that it is rejected", sandboxID + ".example.com:8080"},
		{"Given a nested subdomain, when it is parsed, assert that it is rejected", "app." + sandboxHost + ":8080"},
		{"Given a session name instead of a UUID, when it is parsed, assert that it is rejected", "my-session.sandboxes.kagent.dev:8080"},
		{"Given a braced UUID, when it is parsed, assert that it is rejected", "{" + sandboxID + "}.sandboxes.kagent.dev:8080"},
		{"Given a URN UUID, when it is parsed, assert that it is rejected", "urn:uuid:" + sandboxHost + ":8080"},
		{"Given port zero, when it is parsed, assert that it is rejected", sandboxHost + ":0"},
		{"Given a port above 65535, when it is parsed, assert that it is rejected", sandboxHost + ":65536"},
		{"Given a signed port, when it is parsed, assert that it is rejected", sandboxHost + ":+80"},
		{"Given a named port, when it is parsed, assert that it is rejected", sandboxHost + ":http"},
		{"Given an empty authority, when it is parsed, assert that it is rejected", ""},
	}
	for _, scenario := range invalid {
		t.Run(scenario.name, func(t *testing.T) {
			_, _, err := parseTarget(scenario.authority)

			require.Error(t, err)
		})
	}
}

func TestIsTunnelAuthority(t *testing.T) {
	scenarios := []struct {
		name      string
		authority string
		want      bool
	}{
		{"Given a sandbox tunnel authority, when it is checked, assert that it is in the tunnel domain", sandboxHost + ":8080", true},
		{"Given a malformed sandbox label, when it is checked, assert that it is still in the tunnel domain", "not-a-uuid.SANDBOXES.kagent.dev:8080", true},
		{"Given a bare UUID authority, when it is checked, assert that it is outside the tunnel domain", sandboxID + ":8080", false},
		{"Given another host, when it is checked, assert that it is outside the tunnel domain", "example.com:443", false},
		{"Given the tunnel domain itself, when it is checked, assert that it is outside the tunnel domain", "sandboxes.kagent.dev:443", false},
		{"Given an authority without a port, when it is checked, assert that it is outside the tunnel domain", sandboxHost, false},
	}
	for _, scenario := range scenarios {
		t.Run(scenario.name, func(t *testing.T) {
			require.Equal(t, scenario.want, IsTunnelAuthority(scenario.authority))
		})
	}
}

func TestTunnelRejectsBeforeStreaming(t *testing.T) {
	scenarios := []struct {
		name      string
		authority string
		anonymous bool
		resolve   error
		status    int
	}{
		{"Given no credentials, when a client opens a tunnel, assert that it is unauthorized", sandboxHost + ":8080", true, nil, http.StatusUnauthorized},
		{"Given a non-UUID authority, when a client opens a tunnel, assert that it is a bad request", "session-1.sandboxes.kagent.dev:8080", false, nil, http.StatusBadRequest},
		{"Given an out-of-range port, when a client opens a tunnel, assert that it is a bad request", sandboxHost + ":70000", false, nil, http.StatusBadRequest},
		{"Given the caller lacks update access, when a client opens a tunnel, assert that it is forbidden", sandboxHost + ":8080", false, serviceerrors.NewPermissionDenied("Sandbox access denied", nil), http.StatusForbidden},
		{"Given an unknown sandbox, when a client opens a tunnel, assert that it is not found", sandboxHost + ":8080", false, serviceerrors.NewNotFound("Sandbox or process not found", nil), http.StatusNotFound},
		{"Given a suspended sandbox, when a client opens a tunnel, assert that it conflicts", sandboxHost + ":8080", false, serviceerrors.NewFailedPrecondition("Sandbox is not ready or has expired", sandbox.ErrSandboxNotReady), http.StatusConflict},
		{"Given an expired sandbox, when a client opens a tunnel, assert that it is gone", sandboxHost + ":8080", false, serviceerrors.NewFailedPrecondition("Sandbox is not ready or has expired", sandbox.ErrSandboxGone), http.StatusGone},
	}
	for _, scenario := range scenarios {
		t.Run(scenario.name, func(t *testing.T) {
			f := newFixture(t)
			f.resolver.err = scenario.resolve
			headers := http.Header{"X-User-Id": {"alice"}}
			if scenario.anonymous {
				headers = http.Header{}
			}

			response := f.connect(scenario.authority, headers)

			require.Equal(t, scenario.status, response.StatusCode)
			require.Equal(t, "private, no-store", response.Header.Get("Cache-Control"))
			require.Equal(t, "text/plain; charset=utf-8", response.Header.Get("Content-Type"))
		})
	}
	t.Run("Given the reserved guest port, when a client opens a tunnel, assert that it is misdirected before resolution", func(t *testing.T) {
		f := newFixture(t)

		response := f.connect(sandboxHost+":80", http.Header{"X-User-Id": {"alice"}})

		require.Equal(t, http.StatusMisdirectedRequest, response.StatusCode)
		require.Empty(t, f.resolver.ids())
	})
	t.Run("Given an HTTP 1.1 client, when it sends CONNECT, assert that the version is not supported", func(t *testing.T) {
		f := newFixture(t)
		protocols := new(http.Protocols)
		protocols.SetHTTP1(true)
		client := &http.Transport{Protocols: protocols}
		t.Cleanup(client.CloseIdleConnections)
		request, err := http.NewRequestWithContext(t.Context(), http.MethodConnect, f.server.URL, nil)
		require.NoError(t, err)
		request.Host = sandboxHost + ":8080"
		request.Header.Set("X-User-Id", "alice")

		response, err := client.RoundTrip(request)
		require.NoError(t, err)
		t.Cleanup(func() { _ = response.Body.Close() })
		require.Equal(t, 1, response.ProtoMajor)
		require.Equal(t, http.StatusHTTPVersionNotSupported, response.StatusCode)
		require.Empty(t, f.resolver.ids())
	})
}

type fixture struct {
	t        *testing.T
	server   *httptest.Server
	client   *http.Transport
	resolver *fakeResolver
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	resolver := &fakeResolver{target: sandbox.TunnelTarget{Atespace: "team-a", Actor: "sandbox-actor", ExpiresAt: time.Now().Add(time.Hour)}}
	// These cases are rejected before dialing, so the router address is never
	// contacted; streaming through a real router is covered end to end.
	dialer, err := substrate.NewRouterConnectDialer(&configv1.SubstrateConfig{RouterConnectUrl: new("http://127.0.0.1:1")})
	require.NoError(t, err)
	t.Cleanup(func() { _ = dialer.Close() })
	server := httptest.NewUnstartedServer(NewHandler(resolver, dialer, headerAuth{}))
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	protocols.SetUnencryptedHTTP2(true)
	server.Config.Protocols = protocols
	server.Start()
	t.Cleanup(server.Close)
	clientProtocols := new(http.Protocols)
	clientProtocols.SetUnencryptedHTTP2(true)
	client := &http.Transport{Protocols: clientProtocols}
	t.Cleanup(client.CloseIdleConnections)
	return &fixture{t: t, server: server, client: client, resolver: resolver}
}

func (f *fixture) connect(authority string, headers http.Header) *http.Response {
	f.t.Helper()
	reader, writer := io.Pipe()
	f.t.Cleanup(func() { _ = writer.Close() })
	request := (&http.Request{
		Method: http.MethodConnect,
		URL:    &url.URL{Scheme: "http", Host: f.server.Listener.Addr().String()},
		Host:   authority,
		Header: headers.Clone(),
		Body:   reader,
	}).WithContext(f.t.Context())
	if request.Header == nil {
		request.Header = http.Header{}
	}
	response, err := f.client.RoundTrip(request)
	require.NoError(f.t, err)
	f.t.Cleanup(func() { _ = response.Body.Close() })
	return response
}

type headerAuth struct{}

func (headerAuth) Authenticate(_ context.Context, headers http.Header, _ url.Values) (auth.Session, error) {
	if user := headers.Get("X-User-Id"); user != "" {
		return testSession(user), nil
	}
	return nil, errors.New("missing identity")
}

func (headerAuth) UpstreamAuth(*http.Request, auth.Session, string) error { return nil }

type testSession string

func (s testSession) Principal() auth.Principal { return auth.Principal{ID: string(s)} }

type fakeResolver struct {
	mu       sync.Mutex
	target   sandbox.TunnelTarget
	err      error
	resolved []string
}

func (r *fakeResolver) ResolveTunnel(_ context.Context, id string) (sandbox.TunnelTarget, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.resolved = append(r.resolved, id)
	return r.target, r.err
}

func (r *fakeResolver) ids() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.resolved...)
}
