package sandbox

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/spf13/cobra"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"

	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
	sandboxapi "github.com/kagent-dev/kagent/go/api/sandbox"
	"github.com/kagent-dev/kagent/go/core/cli/internal/connection"
)

const (
	// reservedRemotePort is the guest control API, which is reachable only
	// through the sandbox service and never through a tunnel.
	reservedRemotePort = 80

	userIDHeader        = "x-user-id"
	authorizationHeader = "authorization"

	defaultTunnelRetryBudget = 10 * time.Second
	defaultTunnelRetryDelay  = 250 * time.Millisecond
	maxTunnelRetryDelay      = 2 * time.Second
	tunnelErrorMessageLimit  = 1 << 10
	gatewayPingInterval      = 30 * time.Second
)

func newProxyCmd() *cobra.Command {
	var addresses []string
	cmd := &cobra.Command{
		Use:   "proxy ID [LOCAL_PORT:]REMOTE_PORT [...[LOCAL_PORT_N:]REMOTE_PORT_N]",
		Short: "Forward local ports to ports in a sandbox",
		Long: `Forward one or more local ports to ports in a sandbox.

Each accepted local connection opens one HTTP/2 CONNECT tunnel through the kagent
tunnel listener, using the CLI's tunnel URL, identity, and TLS settings. Use a local port
of 0 to choose a free port. Remote port 80 is reserved for the sandbox control API.
Sandbox ports must serve HTTP; upgrades such as WebSocket are supported, raw TCP
is not.

The command runs until interrupted. It exits with an error if the first tunnel
cannot be opened; later tunnel failures are reported and only close that local
connection. Tunnels are retried for a short time while the application starts.`,
		Example: `  # Listen on ports 5000 and 6000 locally, forwarding to the same ports in the sandbox
  kagent sandbox proxy SANDBOX_ID 5000 6000

  # Listen on port 8888 locally, forwarding to port 5000 in the sandbox
  kagent sandbox proxy SANDBOX_ID 8888:5000

  # Listen on a random local port, forwarding to port 5000 in the sandbox
  kagent sandbox proxy SANDBOX_ID 0:5000

  # Listen on port 8888 on localhost and a selected IP, forwarding to port 5000 in the sandbox
  kagent sandbox proxy SANDBOX_ID 8888:5000 --address localhost,10.19.21.23`,
		Args: cobra.MinimumNArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			forwards, err := parsePortForwards(args[1:])
			if err != nil {
				return err
			}
			hosts, err := parseListenAddresses(addresses)
			if err != nil {
				return err
			}
			options, err := connection.OptionsFromCommand(cmd)
			if err != nil {
				return err
			}
			return runProxyCommand(cmd.Context(), options, args[0], forwards, hosts, cmd.OutOrStdout(), cmd.ErrOrStderr())
		},
	}
	cmd.Flags().StringSliceVar(&addresses, "address", []string{"127.0.0.1"}, "Addresses to listen on (comma separated). Only accepts IP addresses or localhost.")
	return cmd
}

// runProxyCommand keeps the API session, and any kubectl port-forward it
// started, alive until ctx ends; only its GetSandbox calls are bounded by
// options.Timeout because the proxy itself is long-running.
func runProxyCommand(ctx context.Context, options connection.Options, sandboxID string, forwards []portForward, hosts []listenHost, stdout, stderr io.Writer) (err error) {
	// Added after the embedder's options so it runs after their interceptors.
	options.DialOptions = append(slices.Clip(options.DialOptions), grpc.WithChainUnaryInterceptor(captureAuthorization))
	session, err := connection.OpenAPI(ctx, options)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, session.Close()) }()

	authorize := func(ctx context.Context) ([]string, error) {
		if options.Timeout > 0 {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, options.Timeout)
			defer cancel()
		}
		var authorization []string
		ctx = context.WithValue(ctx, authorizationSink{}, &authorization)
		if _, err := session.API.Sandbox.GetSandbox(ctx, &apiv1.GetSandboxRequest{SandboxId: sandboxID}); err != nil {
			return nil, fmt.Errorf("failed to get sandbox %s: %w", sandboxID, err)
		}
		return authorization, nil
	}
	if _, err := authorize(ctx); err != nil {
		return err
	}

	portForward, err := connection.ConnectTunnel(ctx, &options)
	if err != nil {
		return err
	}
	defer portForward.Stop()

	tunnels, err := newTunnelClient(tunnelClientConfig{
		TunnelURL:  options.TunnelURL,
		CAFile:     options.CAFile,
		ServerName: options.ServerName,
		UserID:     options.UserID,
		SandboxID:  sandboxID,
		Authorize:  authorize,
	})
	if err != nil {
		return err
	}
	defer tunnels.close()

	listeners, err := listenForwards(forwards, hosts)
	if err != nil {
		return err
	}
	out := &lockedWriter{w: stdout}
	for _, l := range listeners {
		if _, err := fmt.Fprintf(out, "Forwarding from %s -> %d\n", l.listener.Addr(), l.remote); err != nil {
			closeListeners(listeners)
			return err
		}
	}
	return runProxy(ctx, tunnels, listeners, out, &lockedWriter{w: stderr})
}

// authorizationSink is the context key under which a caller asks
// captureAuthorization to record a call's authorization metadata.
type authorizationSink struct{}

// captureAuthorization records the authorization metadata that earlier unary
// interceptors, such as an embedding binary's, attached to the call. Tunnels
// are plain HTTP CONNECT requests that gRPC interceptors never see, so each
// tunnel replays the credential captured from a GetSandbox call made just
// before it opens. Credentials from grpc.WithPerRPCCredentials are added below
// the interceptor chain and are not visible here.
func captureAuthorization(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
	if sink, ok := ctx.Value(authorizationSink{}).(*[]string); ok {
		md, _ := metadata.FromOutgoingContext(ctx)
		*sink = slices.Clone(md.Get(authorizationHeader))
	}
	return invoker(ctx, method, req, reply, cc, opts...)
}

// portForward is one requested mapping from a local port to a sandbox port.
type portForward struct {
	// local is 0 when the operating system should choose the port.
	local  uint16
	remote uint16
}

// parsePortForwards parses kubectl-style [LOCAL_PORT:]REMOTE_PORT specs.
func parsePortForwards(specs []string) ([]portForward, error) {
	forwards := make([]portForward, 0, len(specs))
	seen := map[uint16]bool{}
	for _, spec := range specs {
		localText, remoteText, mapped := strings.Cut(spec, ":")
		if !mapped {
			remoteText = spec
		}
		remote, err := parsePort(remoteText, false)
		if err != nil {
			return nil, fmt.Errorf("invalid remote port in %q: %w", spec, err)
		}
		if remote == reservedRemotePort {
			return nil, fmt.Errorf("invalid remote port in %q: port %d is reserved for the sandbox control API", spec, reservedRemotePort)
		}
		local, err := parsePort(localText, true)
		if err != nil {
			return nil, fmt.Errorf("invalid local port in %q: %w", spec, err)
		}
		if local != 0 {
			if seen[local] {
				return nil, fmt.Errorf("local port %d is forwarded more than once", local)
			}
			seen[local] = true
		}
		forwards = append(forwards, portForward{local: local, remote: remote})
	}
	return forwards, nil
}

func parsePort(text string, allowZero bool) (uint16, error) {
	port, err := strconv.ParseUint(text, 10, 16)
	if err != nil || (port == 0 && !allowZero) {
		if allowZero {
			return 0, fmt.Errorf("%q must be a number from 0 to 65535", text)
		}
		return 0, fmt.Errorf("%q must be a number from 1 to 65535", text)
	}
	return uint16(port), nil
}

// listenHost is a local IP to listen on. Optional hosts come from expanding
// localhost and may be unavailable, such as IPv6 loopback on an IPv4-only host.
type listenHost struct {
	ip       string
	optional bool
}

func parseListenAddresses(addresses []string) ([]listenHost, error) {
	var hosts []listenHost
	add := func(host listenHost) {
		if !slices.ContainsFunc(hosts, func(h listenHost) bool { return h.ip == host.ip }) {
			hosts = append(hosts, host)
		}
	}
	for _, address := range addresses {
		if address == "localhost" {
			add(listenHost{ip: "127.0.0.1"})
			add(listenHost{ip: "::1", optional: true})
			continue
		}
		ip := net.ParseIP(address)
		if ip == nil {
			return nil, fmt.Errorf("address %q must be an IP address or localhost", address)
		}
		add(listenHost{ip: ip.String()})
	}
	if len(hosts) == 0 {
		return nil, errors.New("at least one address is required")
	}
	return hosts, nil
}

type forwardListener struct {
	listener net.Listener
	local    uint16
	remote   uint16
}

// listenForwards binds every forward on every host. An ephemeral local port is
// chosen by the first bind and reused for the remaining hosts.
func listenForwards(forwards []portForward, hosts []listenHost) ([]forwardListener, error) {
	var listeners []forwardListener
	for _, forward := range forwards {
		local := forward.local
		bound := 0
		for _, host := range hosts {
			address := net.JoinHostPort(host.ip, strconv.Itoa(int(local)))
			listener, err := net.Listen("tcp", address)
			if err != nil {
				if host.optional {
					continue
				}
				closeListeners(listeners)
				return nil, fmt.Errorf("failed to listen on %s: %w", address, err)
			}
			local = uint16(listener.Addr().(*net.TCPAddr).Port)
			listeners = append(listeners, forwardListener{listener: listener, local: local, remote: forward.remote})
			bound++
		}
		if bound == 0 {
			closeListeners(listeners)
			return nil, fmt.Errorf("failed to listen for remote port %d on any address", forward.remote)
		}
	}
	return listeners, nil
}

func closeListeners(listeners []forwardListener) {
	for _, l := range listeners {
		_ = l.listener.Close()
	}
}

// runProxy accepts local connections until ctx ends, splicing each through its
// own tunnel. A tunnel failure before any tunnel has opened ends the run with
// that error; later failures only close the affected local connection.
func runProxy(ctx context.Context, tunnels *tunnelClient, listeners []forwardListener, stdout, stderr io.Writer) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	var failure error
	var failOnce sync.Once
	fail := func(err error) {
		failOnce.Do(func() {
			failure = err
			cancel()
		})
	}

	var established atomic.Bool
	var wg sync.WaitGroup
	for _, l := range listeners {
		wg.Go(func() {
			for {
				conn, err := l.listener.Accept()
				if err != nil {
					if ctx.Err() == nil {
						fail(fmt.Errorf("failed to accept connection on %s: %w", l.listener.Addr(), err))
					}
					return
				}
				wg.Go(func() {
					_, _ = fmt.Fprintf(stdout, "Handling connection for %d\n", l.local)
					tunnel, err := tunnels.open(ctx, l.remote)
					if err != nil {
						_ = conn.Close()
						if ctx.Err() != nil {
							return
						}
						if !established.Load() {
							fail(err)
							return
						}
						_, _ = fmt.Fprintf(stderr, "error: %v\n", err)
						return
					}
					established.Store(true)
					if err := tunnel.splice(ctx, conn); err != nil && ctx.Err() == nil {
						_, _ = fmt.Fprintf(stderr, "error: tunnel for local port %d: %v\n", l.local, err)
					}
				})
			}
		})
	}

	<-ctx.Done()
	closeListeners(listeners)
	wg.Wait()
	return failure
}

// tunnelError is a gateway refusal received before any tunneled bytes.
type tunnelError struct {
	StatusCode int
	Message    string
}

func (e *tunnelError) Error() string {
	message := fmt.Sprintf("tunnel listener returned %d %s", e.StatusCode, http.StatusText(e.StatusCode))
	if e.Message != "" {
		message += ": " + e.Message
	}
	return message
}

type tunnelClientConfig struct {
	TunnelURL  string
	CAFile     string
	ServerName string
	UserID     string
	SandboxID  string
	// Authorize returns the Authorization header values for the next tunnel.
	// It is nil when tunnels carry only the user ID.
	Authorize func(context.Context) ([]string, error)
}

// tunnelClient opens HTTP/2 CONNECT tunnels to one sandbox. All tunnels share
// one transport so they multiplex over a single listener connection.
type tunnelClient struct {
	endpoint  *url.URL
	transport *http.Transport
	userID    string
	sandboxID string
	authorize func(context.Context) ([]string, error)

	// retryBudget bounds retries of 502 responses, which the listener returns
	// while the sandbox application is not yet listening.
	retryBudget time.Duration
	retryDelay  time.Duration
}

func newTunnelClient(config tunnelClientConfig) (*tunnelClient, error) {
	endpoint, err := url.Parse(config.TunnelURL)
	if err != nil {
		return nil, fmt.Errorf("failed to parse tunnel URL %q: %w", config.TunnelURL, err)
	}
	if endpoint.Host == "" || endpoint.User != nil || (endpoint.Path != "" && endpoint.Path != "/") || endpoint.RawQuery != "" || endpoint.Fragment != "" {
		return nil, fmt.Errorf("tunnel URL %q must contain only a scheme and authority", config.TunnelURL)
	}
	// The listener accepts CONNECT only over HTTP/2, so HTTP/1 is never offered.
	protocols := new(http.Protocols)
	transport := &http.Transport{
		Protocols: protocols,
		HTTP2:     &http.HTTP2Config{SendPingTimeout: gatewayPingInterval},
	}
	switch endpoint.Scheme {
	case "http":
		// Cleartext HTTP/2 with prior knowledge (h2c).
		protocols.SetUnencryptedHTTP2(true)
	case "https":
		tlsConfig, err := gatewayTLSConfig(config.CAFile, config.ServerName)
		if err != nil {
			return nil, err
		}
		protocols.SetHTTP2(true)
		transport.TLSClientConfig = tlsConfig
	default:
		return nil, fmt.Errorf("tunnel URL %q must use http or https", config.TunnelURL)
	}
	return &tunnelClient{
		endpoint:    &url.URL{Scheme: endpoint.Scheme, Host: endpoint.Host},
		transport:   transport,
		userID:      config.UserID,
		sandboxID:   config.SandboxID,
		authorize:   config.Authorize,
		retryBudget: defaultTunnelRetryBudget,
		retryDelay:  defaultTunnelRetryDelay,
	}, nil
}

// gatewayTLSConfig mirrors the CLI's gRPC TLS settings: system roots plus an
// optional CA file, and an optional server name override.
func gatewayTLSConfig(caFile, serverName string) (*tls.Config, error) {
	config := &tls.Config{MinVersion: tls.VersionTLS12, ServerName: serverName}
	if caFile == "" {
		return config, nil
	}
	caPEM, err := os.ReadFile(caFile)
	if err != nil {
		return nil, fmt.Errorf("failed to read CA file %s: %w", caFile, err)
	}
	roots, err := x509.SystemCertPool()
	if err != nil {
		roots = x509.NewCertPool()
	}
	if !roots.AppendCertsFromPEM(caPEM) {
		return nil, fmt.Errorf("CA file %q contains no certificates", caFile)
	}
	config.RootCAs = roots
	return config, nil
}

func (c *tunnelClient) close() {
	c.transport.CloseIdleConnections()
}

// open opens a tunnel to remotePort, retrying 502 responses with backoff
// within the retry budget. The tunnel lives until ctx ends or it is spliced
// to completion.
func (c *tunnelClient) open(ctx context.Context, remotePort uint16) (*tunnel, error) {
	var authorization []string
	if c.authorize != nil {
		var err error
		if authorization, err = c.authorize(ctx); err != nil {
			return nil, err
		}
	}
	deadline := time.Now().Add(c.retryBudget)
	delay := c.retryDelay
	for {
		t, err := c.openOnce(ctx, remotePort, authorization)
		var refusal *tunnelError
		if err == nil || !errors.As(err, &refusal) || refusal.StatusCode != http.StatusBadGateway || time.Now().Add(delay).After(deadline) {
			return t, err
		}
		select {
		case <-ctx.Done():
			return nil, err
		case <-time.After(delay):
		}
		delay = min(delay*2, maxTunnelRetryDelay)
	}
}

func (c *tunnelClient) openOnce(ctx context.Context, remotePort uint16, authorization []string) (*tunnel, error) {
	// Local bytes enter the pipe only after the tunnel opens, so a refused
	// attempt never consumes data that a retry would need.
	body, send := io.Pipe()
	request, err := http.NewRequestWithContext(ctx, http.MethodConnect, c.endpoint.String(), body)
	if err != nil {
		return nil, fmt.Errorf("failed to build tunnel request: %w", err)
	}
	request.Host = net.JoinHostPort(c.endpoint.Hostname(), strconv.Itoa(int(remotePort)))
	request.Header.Set(sandboxapi.IDHeader, c.sandboxID)
	request.Header.Set(userIDHeader, c.userID)
	for _, value := range authorization {
		request.Header.Add(authorizationHeader, value)
	}
	response, err := c.transport.RoundTrip(request)
	if err != nil {
		_ = send.Close()
		return nil, fmt.Errorf("failed to open tunnel to sandbox %s port %d: %w", c.sandboxID, remotePort, err)
	}
	if response.StatusCode != http.StatusOK {
		message, readErr := io.ReadAll(io.LimitReader(response.Body, tunnelErrorMessageLimit))
		_ = response.Body.Close()
		_ = send.Close()
		refusal := &tunnelError{StatusCode: response.StatusCode, Message: strings.TrimSpace(string(message))}
		if readErr != nil && refusal.Message == "" {
			refusal.Message = fmt.Sprintf("(failed to read response: %v)", readErr)
		}
		return nil, fmt.Errorf("failed to open tunnel to sandbox %s port %d: %w", c.sandboxID, remotePort, refusal)
	}
	return &tunnel{send: send, receive: response.Body}, nil
}

// tunnel is an open CONNECT stream: send carries local bytes to the sandbox
// and receive carries sandbox bytes back.
type tunnel struct {
	send    *io.PipeWriter
	receive io.ReadCloser
}

// splice copies bytes both ways until the sandbox side ends or ctx ends, then
// closes everything. Local EOF half-closes the tunnel so the sandbox can finish
// responding.
func (t *tunnel) splice(ctx context.Context, local net.Conn) error {
	// Neither a blocked local read nor an HTTP/2 response body read observes
	// ctx, so cancellation closes both ends to unblock the copies.
	stop := context.AfterFunc(ctx, func() {
		_ = local.Close()
		_ = t.receive.Close()
		_ = t.send.Close()
	})
	defer stop()
	uploaded := make(chan error, 1)
	go func() {
		_, err := io.Copy(t.send, local)
		// A nil error ends the request stream cleanly; anything else resets it.
		_ = t.send.CloseWithError(err)
		uploaded <- err
	}()
	_, downloadErr := io.Copy(local, t.receive)
	_ = local.Close()
	_ = t.receive.Close()
	_ = t.send.Close()
	uploadErr := <-uploaded
	if errors.Is(uploadErr, net.ErrClosed) {
		uploadErr = nil
	}
	return errors.Join(downloadErr, uploadErr)
}

// lockedWriter serializes progress lines written from concurrent connections.
type lockedWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}
