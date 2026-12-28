package substrate

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	configv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/config/v1"
)

func TestRouterConnectDialerTunnelsToActorPort(t *testing.T) {
	for _, scenario := range []struct {
		name string
		tls  bool
	}{
		{name: "Given a plaintext h2c router CONNECT listener, when a tunnel is dialed, assert that bytes reach the targeted Actor port and echo back", tls: false},
		{name: "Given an mTLS router CONNECT listener without ALPN, when a tunnel is dialed, assert that bytes reach the targeted Actor port and echo back", tls: true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			router := newConnectRouterFixture(t, scenario.tls)
			dialer := router.newDialer(t)

			stream, err := dialer.DialActor(t.Context(), "team-a", "sandbox-1", 8080)
			require.NoError(t, err)
			defer stream.Close()

			got := <-router.requests
			require.Equal(t, "sandbox-1:8080", got.authority)
			require.Equal(t, "team-a/sandbox-1", got.targetActor)
			assertEcho(t, stream, "hello actor")
			if scenario.tls {
				require.Empty(t, <-router.negotiatedProtocols, "the client must not depend on ALPN")
			}
		})
	}
}

func TestRouterConnectDialerMultiplexesTunnels(t *testing.T) {
	t.Run("Given an open tunnel, when a second tunnel is dialed to another Actor, assert that both share one router connection", func(t *testing.T) {
		router := newConnectRouterFixture(t, true)
		dialer := router.newDialer(t)

		first, err := dialer.DialActor(t.Context(), "team-a", "sandbox-1", 8080)
		require.NoError(t, err)
		defer first.Close()
		second, err := dialer.DialActor(t.Context(), "team-a", "sandbox-2", 9090)
		require.NoError(t, err)
		defer second.Close()

		assertEcho(t, first, "first")
		assertEcho(t, second, "second")
		require.Equal(t, int32(1), router.accepted.Load())
	})
}

func TestRouterConnectDialerRetiresIdleConnections(t *testing.T) {
	t.Run("Given a router connection whose tunnels have all closed, when it stays idle past the timeout, assert that the next tunnel dials a new connection", func(t *testing.T) {
		router := newConnectRouterFixture(t, false)
		dialer := router.newDialer(t)
		dialer.transport.IdleConnTimeout = 50 * time.Millisecond
		stream, err := dialer.DialActor(t.Context(), "team-a", "sandbox-1", 8080)
		require.NoError(t, err)
		assertEcho(t, stream, "before idle")
		require.NoError(t, stream.Close())

		require.Eventually(t, func() bool {
			dialer.mu.Lock()
			defer dialer.mu.Unlock()
			return dialer.conns[0].Err() != nil
		}, 5*time.Second, 10*time.Millisecond)
		next, err := dialer.DialActor(t.Context(), "team-a", "sandbox-1", 8080)
		require.NoError(t, err)
		defer next.Close()

		assertEcho(t, next, "after idle")
		require.Equal(t, int32(2), router.accepted.Load())
	})
}

func TestRouterConnectDialerEndsTunnelWithContext(t *testing.T) {
	t.Run("Given an open tunnel, when its context is canceled, assert that reads stop", func(t *testing.T) {
		router := newConnectRouterFixture(t, false)
		dialer := router.newDialer(t)
		ctx, cancel := context.WithCancel(t.Context())
		stream, err := dialer.DialActor(ctx, "team-a", "sandbox-1", 8080)
		require.NoError(t, err)
		defer stream.Close()
		assertEcho(t, stream, "before cancel")

		cancel()

		readErr := make(chan error, 1)
		go func() {
			_, err := stream.Read(make([]byte, 1))
			readErr <- err
		}()
		select {
		case err := <-readErr:
			require.Error(t, err)
		case <-time.After(5 * time.Second):
			t.Fatal("read did not stop after the tunnel context was canceled")
		}
	})
}

func TestRouterConnectDialerReportsRefusal(t *testing.T) {
	t.Run("Given a router that refuses the Actor, when a tunnel is dialed, assert that the status and message are reported", func(t *testing.T) {
		router := newConnectRouterFixture(t, false)
		dialer := router.newDialer(t)

		_, err := dialer.DialActor(t.Context(), "team-a", "refused", 8080)

		var refusal *RouterConnectError
		require.ErrorAs(t, err, &refusal)
		require.Equal(t, http.StatusServiceUnavailable, refusal.StatusCode)
		require.Equal(t, "actor unavailable", refusal.Message)
	})
}

func TestRouterConnectDialerRejectsInvalidTargets(t *testing.T) {
	for _, scenario := range []struct {
		name     string
		atespace string
		actor    string
		port     int
	}{
		{name: "Given a router, when a tunnel is dialed with an invalid atespace, assert that nothing is dialed", atespace: "Team_A", actor: "sandbox-1", port: 8080},
		{name: "Given a router, when a tunnel is dialed with an actor name containing a slash, assert that nothing is dialed", atespace: "team-a", actor: "sandbox/1", port: 8080},
		{name: "Given a router, when a tunnel is dialed to port 0, assert that nothing is dialed", atespace: "team-a", actor: "sandbox-1", port: 0},
		{name: "Given a router, when a tunnel is dialed to port 65536, assert that nothing is dialed", atespace: "team-a", actor: "sandbox-1", port: 65536},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			router := newConnectRouterFixture(t, false)
			dialer := router.newDialer(t)

			_, err := dialer.DialActor(t.Context(), scenario.atespace, scenario.actor, scenario.port)

			require.Error(t, err)
			require.Equal(t, int32(0), router.accepted.Load())
		})
	}
}

func TestNewRouterConnectDialerRejectsInvalidURLs(t *testing.T) {
	for _, scenario := range []struct {
		name string
		url  *string
	}{
		{name: "Given no router CONNECT URL, when a dialer is built, assert that it is rejected", url: nil},
		{name: "Given a router CONNECT URL without a host, when a dialer is built, assert that it is rejected", url: new("https://")},
		{name: "Given a router CONNECT URL with an unsupported scheme, when a dialer is built, assert that it is rejected", url: new("ftp://router:8444")},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			_, err := NewRouterConnectDialer(&configv1.SubstrateConfig{RouterConnectUrl: scenario.url})

			require.Error(t, err)
		})
	}
}

func assertEcho(t *testing.T, stream io.ReadWriter, message string) {
	t.Helper()
	_, err := stream.Write([]byte(message))
	require.NoError(t, err)
	got := make([]byte, len(message))
	_, err = io.ReadFull(stream, got)
	require.NoError(t, err)
	require.Equal(t, message, string(got))
}

type connectRequest struct {
	authority   string
	targetActor string
}

// connectRouterFixture mimics the router's CONNECT listener: HTTP/2 with prior
// knowledge, optionally behind mTLS that does not negotiate ALPN.
type connectRouterFixture struct {
	url                 string
	caFile              string
	clientCertFile      string
	accepted            atomic.Int32
	requests            chan connectRequest
	negotiatedProtocols chan string
}

func newConnectRouterFixture(t *testing.T, useTLS bool) *connectRouterFixture {
	t.Helper()
	f := &connectRouterFixture{requests: make(chan connectRequest, 8), negotiatedProtocols: make(chan string, 8)}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = listener.Close() })
	f.url = "http://" + listener.Addr().String()

	var serverTLS *tls.Config
	if useTLS {
		serverCert, clientCert := newTestTLSCert(t), newTestTLSCert(t)
		clientCAs := x509.NewCertPool()
		parsed, err := x509.ParseCertificate(clientCert.Certificate[0])
		require.NoError(t, err)
		clientCAs.AddCert(parsed)
		serverTLS = &tls.Config{
			MinVersion:   tls.VersionTLS12,
			Certificates: []tls.Certificate{serverCert},
			ClientAuth:   tls.RequireAndVerifyClientCert,
			ClientCAs:    clientCAs,
		}
		dir := t.TempDir()
		f.caFile = filepath.Join(dir, "ca.pem")
		require.NoError(t, os.WriteFile(f.caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: serverCert.Certificate[0]}), 0o600))
		f.clientCertFile = filepath.Join(dir, "client.pem")
		key, err := x509.MarshalPKCS8PrivateKey(clientCert.PrivateKey)
		require.NoError(t, err)
		bundle := append(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: clientCert.Certificate[0]}), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key})...)
		require.NoError(t, os.WriteFile(f.clientCertFile, bundle, 0o600))
		f.url = "https://" + listener.Addr().String()
	}

	protocols := new(http.Protocols)
	protocols.SetUnencryptedHTTP2(true)
	server := &http.Server{Handler: http.HandlerFunc(f.serveConnect), Protocols: protocols, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = server.Serve(&connectRouterListener{Listener: listener, fixture: f, tls: serverTLS}) }()
	t.Cleanup(func() { _ = server.Close() })
	return f
}

// connectRouterListener counts accepted connections and, like the router,
// terminates TLS without ALPN before speaking HTTP/2 with prior knowledge. The
// server only sees the wrapped conn, so it never takes its ALPN-based TLS path.
type connectRouterListener struct {
	net.Listener
	fixture *connectRouterFixture
	tls     *tls.Config
}

type opaqueConn struct{ net.Conn }

func (l *connectRouterListener) Accept() (net.Conn, error) {
	for {
		conn, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		l.fixture.accepted.Add(1)
		if l.tls == nil {
			return conn, nil
		}
		tlsConn := tls.Server(conn, l.tls)
		if err := tlsConn.Handshake(); err != nil {
			_ = conn.Close()
			continue
		}
		l.fixture.negotiatedProtocols <- tlsConn.ConnectionState().NegotiatedProtocol
		return opaqueConn{tlsConn}, nil
	}
}

func (f *connectRouterFixture) newDialer(t *testing.T) *RouterConnectDialer {
	t.Helper()
	dialer, err := NewRouterConnectDialer(&configv1.SubstrateConfig{RouterConnectUrl: new(f.url), CaFile: f.caFile, ClientCertFile: f.clientCertFile})
	require.NoError(t, err)
	t.Cleanup(func() { _ = dialer.Close() })
	return dialer
}

func (f *connectRouterFixture) serveConnect(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodConnect {
		http.Error(w, "CONNECT required", http.StatusMethodNotAllowed)
		return
	}
	f.requests <- connectRequest{authority: r.Host, targetActor: r.Header.Get(targetActorHeader)}
	if strings.HasPrefix(r.Host, "refused:") {
		http.Error(w, "actor unavailable", http.StatusServiceUnavailable)
		return
	}
	w.WriteHeader(http.StatusOK)
	controller := http.NewResponseController(w)
	_ = controller.Flush()
	buf := make([]byte, 1024)
	for {
		n, err := r.Body.Read(buf)
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				return
			}
			_ = controller.Flush()
		}
		if err != nil {
			return
		}
	}
}
