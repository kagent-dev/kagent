package sandbox

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	sandboxapi "github.com/kagent-dev/kagent/go/api/sandbox"
)

const (
	proxyTestSandboxID = "33333333-3333-4333-8333-333333333333"
	proxyTestUserID    = "proxy-test"
)

func TestParsePortForwards(t *testing.T) {
	scenarios := []struct {
		name  string
		specs []string
		want  []portForward
		err   string
	}{
		{name: "a bare port forwards to the same local port", specs: []string{"8080"}, want: []portForward{{local: 8080, remote: 8080}}},
		{name: "a mapped port uses the given local port", specs: []string{"9000:8080"}, want: []portForward{{local: 9000, remote: 8080}}},
		{name: "local port 0 selects an ephemeral port", specs: []string{"0:8080", "0:9090"}, want: []portForward{{local: 0, remote: 8080}, {local: 0, remote: 9090}}},
		{name: "the port range bounds are accepted", specs: []string{"1", "65535:65535"}, want: []portForward{{local: 1, remote: 1}, {local: 65535, remote: 65535}}},
		{name: "remote port 0 is rejected", specs: []string{"0"}, err: "invalid remote port"},
		{name: "an out-of-range remote port is rejected", specs: []string{"9000:65536"}, err: "invalid remote port"},
		{name: "a non-numeric local port is rejected", specs: []string{"http:8080"}, err: "invalid local port"},
		{name: "an empty local port is rejected", specs: []string{":8080"}, err: "invalid local port"},
		{name: "extra separators are rejected", specs: []string{"1:2:3"}, err: "invalid remote port"},
		{name: "the reserved control port is rejected", specs: []string{"9000:80"}, err: "reserved for the sandbox control API"},
		{name: "a duplicate local port is rejected", specs: []string{"9000:8080", "9000:9090"}, err: "local port 9000 is forwarded more than once"},
	}
	for _, scenario := range scenarios {
		t.Run("Given port specs where "+scenario.name+", when they are parsed, assert that the result matches", func(t *testing.T) {
			got, err := parsePortForwards(scenario.specs)
			if scenario.err != "" {
				require.ErrorContains(t, err, scenario.err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, scenario.want, got)
		})
	}
}

func TestSandboxProxy(t *testing.T) {
	t.Run("Given a gateway that opens tunnels, when a local client sends bytes, assert that they echo through the sandbox target", func(t *testing.T) {
		f := newProxyFixture(t).GivenGatewayResponses().WhenProxyStarts(8080)
		f.AssertThatLocalConnectionEchoes("ping")
		f.AssertThatGatewaySaw(1, sandboxapi.TunnelAuthority(proxyTestSandboxID, 8080))
		f.AssertThatProxyStopsCleanlyOnCancel()
	})

	t.Run("Given an open tunnel whose local client is blocked reading, when the proxy is canceled, assert that the proxy stops and closes the client", func(t *testing.T) {
		f := newProxyFixture(t).GivenGatewayResponses().WhenProxyStarts(8080)
		closed := f.WhenLocalClientWaitsForData()
		f.AssertThatProxyStopsCleanlyOnCancel()
		select {
		case <-closed:
		case <-time.After(5 * time.Second):
			t.Fatal("local client connection stayed open after cancellation")
		}
	})

	t.Run("Given a gateway whose target is not yet listening, when a local client connects, assert that the tunnel is retried until it opens", func(t *testing.T) {
		f := newProxyFixture(t).GivenGatewayResponses(http.StatusBadGateway, http.StatusBadGateway).WhenProxyStarts(9090)
		f.AssertThatLocalConnectionEchoes("retried")
		f.AssertThatGatewaySaw(3, sandboxapi.TunnelAuthority(proxyTestSandboxID, 9090))
	})

	t.Run("Given a gateway that forbids the caller, when the first local client connects, assert that the proxy fails with the gateway message without retrying", func(t *testing.T) {
		f := newProxyFixture(t).GivenGatewayResponses(http.StatusForbidden).WhenProxyStarts(8080)
		f.WhenLocalClientConnects()
		f.AssertThatProxyFails("403 Forbidden: refused by test gateway")
		f.AssertThatGatewaySaw(1, sandboxapi.TunnelAuthority(proxyTestSandboxID, 8080))
	})

	t.Run("Given a gateway whose target never listens, when the first local client connects, assert that the proxy fails after the retry budget", func(t *testing.T) {
		f := newProxyFixture(t).GivenGatewayAlwaysResponds(http.StatusBadGateway).WhenProxyStarts(8080)
		f.WhenLocalClientConnects()
		f.AssertThatProxyFails("502 Bad Gateway: refused by test gateway")
	})
}

type proxyFixture struct {
	t *testing.T

	mu          sync.Mutex
	responses   []int
	always      int
	authorities []string
	userIDs     []string

	gateway  *httptest.Server
	address  string
	cancel   context.CancelFunc
	finished chan error
}

func newProxyFixture(t *testing.T) *proxyFixture {
	f := &proxyFixture{t: t}
	f.gateway = httptest.NewUnstartedServer(http.HandlerFunc(f.serveConnect))
	f.gateway.Config.Protocols = new(http.Protocols)
	f.gateway.Config.Protocols.SetUnencryptedHTTP2(true)
	f.gateway.Start()
	t.Cleanup(f.gateway.Close)
	return f
}

// GivenGatewayResponses makes the gateway refuse the first attempts with the
// given statuses and open every later tunnel.
func (f *proxyFixture) GivenGatewayResponses(statuses ...int) *proxyFixture {
	f.responses = statuses
	return f
}

func (f *proxyFixture) GivenGatewayAlwaysResponds(status int) *proxyFixture {
	f.always = status
	return f
}

func (f *proxyFixture) WhenProxyStarts(remotePort uint16) *proxyFixture {
	tunnels, err := newTunnelClient(tunnelClientConfig{GatewayURL: f.gateway.URL, UserID: proxyTestUserID, SandboxID: proxyTestSandboxID})
	require.NoError(f.t, err)
	tunnels.retryBudget = 500 * time.Millisecond
	tunnels.retryDelay = 10 * time.Millisecond
	f.t.Cleanup(tunnels.close)

	hosts, err := parseListenAddresses([]string{"127.0.0.1"})
	require.NoError(f.t, err)
	listeners, err := listenForwards([]portForward{{local: 0, remote: remotePort}}, hosts)
	require.NoError(f.t, err)
	f.address = listeners[0].listener.Addr().String()

	ctx, cancel := context.WithCancel(f.t.Context())
	f.cancel = cancel
	f.finished = make(chan error, 1)
	go func() { f.finished <- runProxy(ctx, tunnels, listeners, io.Discard, io.Discard) }()
	f.t.Cleanup(func() {
		cancel()
		<-f.finished
	})
	return f
}

func (f *proxyFixture) WhenLocalClientConnects() net.Conn {
	conn, err := net.Dial("tcp", f.address)
	require.NoError(f.t, err)
	f.t.Cleanup(func() { _ = conn.Close() })
	return conn
}

// WhenLocalClientWaitsForData opens a tunnel, then blocks reading from it
// without closing. The returned channel closes when the read ends.
func (f *proxyFixture) WhenLocalClientWaitsForData() <-chan struct{} {
	conn := f.WhenLocalClientConnects()
	require.NoError(f.t, conn.SetDeadline(time.Now().Add(5*time.Second)))
	_, err := conn.Write([]byte("open"))
	require.NoError(f.t, err)
	_, err = io.ReadFull(conn, make([]byte, len("open")))
	require.NoError(f.t, err)
	require.NoError(f.t, conn.SetDeadline(time.Time{}))
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		_, _ = conn.Read(make([]byte, 1))
	}()
	return closed
}

func (f *proxyFixture) AssertThatLocalConnectionEchoes(message string) {
	conn := f.WhenLocalClientConnects()
	require.NoError(f.t, conn.SetDeadline(time.Now().Add(5*time.Second)))
	_, err := conn.Write([]byte(message))
	require.NoError(f.t, err)
	echoed := make([]byte, len(message))
	_, err = io.ReadFull(conn, echoed)
	require.NoError(f.t, err)
	require.Equal(f.t, message, string(echoed))
	require.NoError(f.t, conn.Close())
}

func (f *proxyFixture) AssertThatGatewaySaw(attempts int, authority string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	require.Len(f.t, f.authorities, attempts)
	for i := range attempts {
		require.Equal(f.t, authority, f.authorities[i])
		require.Equal(f.t, proxyTestUserID, f.userIDs[i])
	}
}

func (f *proxyFixture) AssertThatProxyFails(message string) {
	select {
	case err := <-f.finished:
		f.finished <- err
		require.ErrorContains(f.t, err, message)
		require.ErrorContains(f.t, err, "sandbox "+proxyTestSandboxID)
	case <-time.After(5 * time.Second):
		f.t.Fatal("proxy did not stop after the first tunnel failed")
	}
}

func (f *proxyFixture) AssertThatProxyStopsCleanlyOnCancel() {
	f.cancel()
	select {
	case err := <-f.finished:
		f.finished <- err
		require.NoError(f.t, err)
	case <-time.After(5 * time.Second):
		f.t.Fatal("proxy did not stop after cancellation")
	}
}

func (f *proxyFixture) serveConnect(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodConnect || r.ProtoMajor != 2 {
		http.Error(w, "HTTP/2 CONNECT required", http.StatusHTTPVersionNotSupported)
		return
	}
	f.mu.Lock()
	f.authorities = append(f.authorities, r.Host)
	f.userIDs = append(f.userIDs, r.Header.Get(userIDHeader))
	status := f.always
	if status == 0 && len(f.responses) > 0 {
		status, f.responses = f.responses[0], f.responses[1:]
	}
	f.mu.Unlock()
	if status != 0 {
		http.Error(w, "refused by test gateway", status)
		return
	}

	w.WriteHeader(http.StatusOK)
	controller := http.NewResponseController(w)
	if err := controller.Flush(); err != nil {
		return
	}
	buffer := make([]byte, 32<<10)
	for {
		n, err := r.Body.Read(buffer)
		if n > 0 {
			if _, writeErr := w.Write(buffer[:n]); writeErr != nil {
				return
			}
			if flushErr := controller.Flush(); flushErr != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}
