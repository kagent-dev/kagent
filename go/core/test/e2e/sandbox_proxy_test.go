package e2e_test

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	guestpb "github.com/agent-substrate/env/proto/ateenv/v1alpha"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
	sandboxapi "github.com/kagent-dev/kagent/go/api/sandbox"
	kagentenv "github.com/kagent-dev/kagent/go/core/pkg/env"
)

const tunnelAppHTTPPort = 8080

func TestSandboxProxy(t *testing.T) {
	t.Parallel()
	f := newSandboxFixture(t)
	sandbox := f.create(t, 10*time.Minute)
	f.startTunnelApp(t, sandbox.Id)
	proxy := startSandboxProxy(t, sandbox.Id, tunnelAppHTTPPort)

	t.Run("Given an HTTP server in a ready sandbox, when a client sends a GET through kagent sandbox proxy, assert that it receives the sandbox response", func(t *testing.T) {
		response, err := http.Get("http://" + proxy[tunnelAppHTTPPort] + "/hello")
		require.NoError(t, err)
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, response.StatusCode)
		require.Equal(t, "hello from sandbox\n", string(body))
	})

	t.Run("Given an open event stream in a sandbox, when a client subscribes through kagent sandbox proxy, assert that the first event arrives before the stream ends", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+proxy[tunnelAppHTTPPort]+"/events", nil)
		require.NoError(t, err)
		response, err := http.DefaultClient.Do(request)
		require.NoError(t, err)
		defer response.Body.Close()
		line, err := bufio.NewReader(response.Body).ReadString('\n')
		require.NoError(t, err)
		require.Equal(t, "data: first\n", line)
	})

	t.Run("Given an upgrade-capable echo server in a sandbox, when a client upgrades and streams bytes through kagent sandbox proxy, assert that every byte is echoed", func(t *testing.T) {
		conn := openUpgradedEcho(t, proxy[tunnelAppHTTPPort])
		payload := strings.Repeat("ping\x00\xff", 50000)
		go func() { _, _ = io.WriteString(conn, payload) }()
		received := make([]byte, len(payload))
		_, err := io.ReadFull(conn, received)
		require.NoError(t, err)
		require.Equal(t, payload, string(received))
	})

	scenarios := []struct {
		name   string
		id     string
		port   int
		userID string
		status int
	}{
		{name: "the reserved guest control port", id: sandbox.Id, port: 80, userID: "e2e", status: http.StatusMisdirectedRequest},
		{name: "an unknown sandbox", id: uuid.NewString(), port: 8080, userID: "e2e", status: http.StatusNotFound},
		{name: "another owner's sandbox", id: sandbox.Id, port: 8080, userID: "another-owner", status: http.StatusNotFound},
		{name: "a malformed sandbox ID", id: "not-a-sandbox", port: 8080, userID: "e2e", status: http.StatusBadRequest},
	}
	for _, scenario := range scenarios {
		t.Run("Given a ready sandbox, when a caller sends a CONNECT to "+scenario.name+", assert that the gateway rejects it with "+http.StatusText(scenario.status), func(t *testing.T) {
			response, _ := connectSandbox(t, scenario.id, scenario.port, scenario.userID, nil)
			defer response.Body.Close()
			require.Equal(t, scenario.status, response.StatusCode)
		})
	}

	t.Run("Given a ready sandbox, when a caller sends a CONNECT with spoofed routing headers, assert that the tunnel still reaches the sandbox application", func(t *testing.T) {
		response, send := connectSandbox(t, sandbox.Id, tunnelAppHTTPPort, "e2e", http.Header{
			"Ate-Target-Actor": {"kagent-e2e-other/victim"},
			"Kagent-Sandbox":   {uuid.NewString()},
		})
		defer response.Body.Close()
		require.Equal(t, http.StatusOK, response.StatusCode)

		require.Equal(t, "hello from sandbox\n", getThroughTunnel(t, send, response.Body, "/hello"))
	})
}

func TestSandboxProxyLifecycle(t *testing.T) {
	t.Parallel()

	t.Run("Given a suspended sandbox, when a caller sends a CONNECT to an application port, assert that the gateway rejects it with Conflict", func(t *testing.T) {
		t.Parallel()
		f := newSandboxFixture(t)
		sandbox := f.create(t, 10*time.Minute)
		_, err := f.client.SuspendSandbox(f.ctx, &apiv1.SuspendSandboxRequest{SandboxId: sandbox.Id})
		require.NoError(t, err)
		f.wait(t, sandbox.Id, apiv1.RuntimeState_RUNTIME_STATE_SUSPENDED)

		response, _ := connectSandbox(t, sandbox.Id, tunnelAppHTTPPort, "e2e", nil)
		defer response.Body.Close()
		require.Equal(t, http.StatusConflict, response.StatusCode)
	})

	t.Run("Given an open tunnel to a sandbox, when the sandbox is deleted, assert that the tunnel closes and new tunnels are rejected with Gone", func(t *testing.T) {
		t.Parallel()
		f := newSandboxFixture(t)
		sandbox := f.create(t, 10*time.Minute)
		f.startTunnelApp(t, sandbox.Id)
		proxy := startSandboxProxy(t, sandbox.Id, tunnelAppHTTPPort)
		conn := openUpgradedEcho(t, proxy[tunnelAppHTTPPort])
		_, err := io.WriteString(conn, "ping")
		require.NoError(t, err)
		echoed := make([]byte, 4)
		_, err = io.ReadFull(conn, echoed)
		require.NoError(t, err)
		require.Equal(t, "ping", string(echoed))

		_, err = f.client.DeleteSandbox(f.ctx, &apiv1.DeleteSandboxRequest{SandboxId: sandbox.Id})
		require.NoError(t, err)
		f.wait(t, sandbox.Id, apiv1.RuntimeState_RUNTIME_STATE_DELETED)

		closed := make(chan struct{})
		go func() {
			_, _ = io.ReadAll(conn)
			close(closed)
		}()
		select {
		case <-closed:
		case <-time.After(2 * time.Minute):
			require.Fail(t, "tunnel stayed open after the sandbox was deleted")
		}
		response, _ := connectSandbox(t, sandbox.Id, tunnelAppHTTPPort, "e2e", nil)
		defer response.Body.Close()
		require.Equal(t, http.StatusGone, response.StatusCode)
	})

	t.Run("Given an open tunnel to a sandbox with a short TTL, when the sandbox expires, assert that the tunnel closes", func(t *testing.T) {
		t.Parallel()
		f := newSandboxFixture(t)
		sandbox := f.create(t, 2*time.Minute)
		f.startTunnelApp(t, sandbox.Id)
		proxy := startSandboxProxy(t, sandbox.Id, tunnelAppHTTPPort)
		conn := openUpgradedEcho(t, proxy[tunnelAppHTTPPort])
		expiresAt := sandbox.GetExpiresAt().AsTime()

		closed := make(chan time.Time, 1)
		go func() {
			_, _ = io.Copy(io.Discard, conn)
			closed <- time.Now()
		}()

		select {
		case at := <-closed:
			require.False(t, at.Before(expiresAt.Add(-time.Second)), "tunnel closed at %s, before the sandbox expired at %s", at, expiresAt)
		case <-time.After(time.Until(expiresAt) + 30*time.Second):
			require.Fail(t, "tunnel stayed open after the sandbox expired")
		}
	})
}

// startTunnelApp uploads testdata/tunnelapp into the sandbox and starts it.
func (f *sandboxFixture) startTunnelApp(t *testing.T, id string) {
	t.Helper()
	binary := filepath.Join(t.TempDir(), "tunnelapp")
	build := exec.CommandContext(t.Context(), "go", "build", "-o", binary, "./testdata/tunnelapp")
	build.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH="+runtime.GOARCH)
	output, err := build.CombinedOutput()
	require.NoError(t, err, "build tunnel app: %s", output)
	data, err := os.ReadFile(binary)
	require.NoError(t, err)

	writer, err := f.files.WriteFile(f.guestContext(id))
	require.NoError(t, err)
	require.NoError(t, writer.Send(&guestpb.WriteFileRequest{Path: "tunnelapp", Mode: 0o755}))
	for offset := 0; offset < len(data); offset += 64000 {
		require.NoError(t, writer.Send(&guestpb.WriteFileRequest{Chunk: data[offset:min(offset+64000, len(data))]}))
	}
	_, err = writer.CloseAndRecv()
	require.NoError(t, err)
	_, err = f.processes.StartProcess(f.guestContext(id), &guestpb.StartProcessRequest{Command: []string{"./tunnelapp"}})
	require.NoError(t, err)
}

// openUpgradedEcho upgrades an HTTP/1.1 connection to the tunnel app's /echo
// endpoint at address and returns the raw byte stream.
func openUpgradedEcho(t *testing.T, address string) io.ReadWriteCloser {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+address+"/echo", nil)
	require.NoError(t, err)
	request.Header.Set("Connection", "Upgrade")
	request.Header.Set("Upgrade", "echo")
	response, err := http.DefaultClient.Do(request)
	require.NoError(t, err)
	t.Cleanup(func() { _ = response.Body.Close() })
	require.Equal(t, http.StatusSwitchingProtocols, response.StatusCode)
	conn, ok := response.Body.(io.ReadWriteCloser)
	require.True(t, ok, "upgraded response body is not writable")
	return conn
}

var forwardingLine = regexp.MustCompile(`^Forwarding from (\S+) -> (\d+)$`)

// startSandboxProxy runs `kagent sandbox proxy` for the remote ports on random
// local ports and returns each remote port's local address.
func startSandboxProxy(t *testing.T, id string, remotePorts ...int) map[int]string {
	t.Helper()
	endpoint := "http://" + interactionTarget(t)
	args := []string{"--api-url", endpoint, "--tunnel-url", "http://" + tunnelTarget(t), "--user-id", "e2e", "--timeout", "2m", "sandbox", "proxy", id}
	for _, port := range remotePorts {
		args = append(args, fmt.Sprintf("0:%d", port))
	}
	ctx, cancel := context.WithCancel(context.Background())
	command := exec.CommandContext(ctx, kagentCLI(t), args...)
	var stderr strings.Builder
	command.Stderr = &stderr
	stdout, err := command.StdoutPipe()
	require.NoError(t, err)
	require.NoError(t, command.Start())
	t.Cleanup(func() {
		cancel()
		_ = command.Wait()
		t.Logf("kagent sandbox proxy stderr: %s", stderr.String())
	})

	addresses := map[int]string{}
	lines := bufio.NewScanner(stdout)
	for len(addresses) < len(remotePorts) && lines.Scan() {
		if match := forwardingLine.FindStringSubmatch(lines.Text()); match != nil {
			var port int
			_, err := fmt.Sscan(match[2], &port)
			require.NoError(t, err)
			addresses[port] = match[1]
		}
	}
	require.Len(t, addresses, len(remotePorts), "proxy exited before listening; stderr: %s", stderr.String())
	go func() { _, _ = io.Copy(io.Discard, stdout) }()
	return addresses
}

// connectSandbox sends one HTTP/2 CONNECT to the tunnel listener.
func connectSandbox(t *testing.T, id string, port int, userID string, header http.Header) (*http.Response, io.Writer) {
	t.Helper()
	protocols := new(http.Protocols)
	protocols.SetUnencryptedHTTP2(true)
	transport := &http.Transport{Protocols: protocols}
	t.Cleanup(transport.CloseIdleConnections)
	body, send := io.Pipe()
	t.Cleanup(func() { _ = send.Close() })
	target := tunnelTarget(t)
	request, err := http.NewRequestWithContext(t.Context(), http.MethodConnect, (&url.URL{Scheme: "http", Host: target}).String(), body)
	require.NoError(t, err)
	host, _, err := net.SplitHostPort(target)
	require.NoError(t, err)
	request.Host = net.JoinHostPort(host, fmt.Sprint(port))
	maps.Copy(request.Header, header)
	request.Header.Set("x-user-id", userID)
	request.Header.Set(sandboxapi.IDHeader, id)
	response, err := transport.RoundTrip(request)
	require.NoError(t, err)
	return response, send
}

func tunnelTarget(t *testing.T) string {
	t.Helper()
	if raw := kagentenv.E2ETunnelURL.Get(); raw != "" {
		u, err := url.Parse(raw)
		require.NoError(t, err)
		require.Equal(t, "http", u.Scheme, "E2E tunnel tests use h2c")
		require.NotEmpty(t, u.Host)
		return u.Host
	}
	host, _, err := net.SplitHostPort(interactionTarget(t))
	require.NoError(t, err)
	return net.JoinHostPort(host, "8084")
}

// getThroughTunnel sends an HTTP/1.1 GET for path over an open CONNECT tunnel
// and returns the response body.
func getThroughTunnel(t *testing.T, send io.Writer, receive io.Reader, path string) string {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://sandbox"+path, nil)
	require.NoError(t, err)
	go func() { _ = request.Write(send) }()
	response, err := http.ReadResponse(bufio.NewReader(receive), request)
	require.NoError(t, err)
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	return string(body)
}
