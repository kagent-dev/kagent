// Package connection owns CLI server connectivity and Kubernetes port-forward fallback.
package connection

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
	"unicode"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/kagent-dev/kagent/go/api/client"
)

var errServerConnection = errors.New("error connecting to server")

const (
	defaultAPIURL     = client.DefaultAPIURL
	defaultGatewayURL = client.DefaultGatewayURL
	defaultTunnelURL  = "http://localhost:8084"
	defaultUserID     = "admin@kagent.dev"

	portForwardReadyTimeout = 15 * time.Second
	portForwardRetryDelay   = 100 * time.Millisecond
	kubectlErrorLimit       = 8 << 10
)

// Options is how the CLI reaches kagent: where to dial, who to dial as, the
// namespace to port-forward into, and whether to narrate the attempt.
type Options struct {
	APIURL     string
	GatewayURL string
	TunnelURL  string
	CAFile     string
	ServerName string
	Namespace  string
	Verbose    bool
	Timeout    time.Duration
	UserID     string

	// DialOptions are added to every client built from these options, after
	// the ones the CLI sets, so a binary that embeds the CLI can add
	// interceptors.
	DialOptions []grpc.DialOption
}

func DefaultOptions() Options {
	return Options{
		APIURL:     defaultAPIURL,
		GatewayURL: defaultGatewayURL,
		TunnelURL:  defaultTunnelURL,
		Namespace:  "kagent",
		Timeout:    300 * time.Second,
		UserID:     defaultUserID,
	}
}

func (o *Options) clientOptions() []client.ClientOption {
	clientOptions := []client.ClientOption{client.WithUserID(o.UserID)}
	if o.Timeout > 0 {
		clientOptions = append(clientOptions, client.WithGRPCTimeout(o.Timeout))
	}
	if o.CAFile != "" || o.ServerName != "" {
		clientOptions = append(clientOptions, client.WithGRPCTLS(client.GRPCTLSConfig{
			CAFile:     o.CAFile,
			ServerName: o.ServerName,
		}))
	}
	if len(o.DialOptions) > 0 {
		clientOptions = append(clientOptions, client.WithGRPCDialOptions(o.DialOptions...))
	}
	return clientOptions
}

func (o *Options) APIClient() (*client.APIClientSet, error) {
	return client.NewAPI(o.APIURL, o.clientOptions()...)
}

func (o *Options) GatewayClient() (*client.GatewayClientSet, error) {
	return client.NewGateway(o.GatewayURL, o.clientOptions()...)
}

func (o *Options) validate() error {
	if o.UserID == "" {
		return errors.New("caller identity is required")
	}
	if strings.IndexFunc(o.UserID, unicode.IsSpace) >= 0 {
		return errors.New("caller identity must not contain whitespace")
	}
	return nil
}

// Connect checks the configured server and starts a port-forward only for an
// unreachable default local endpoint.
func Connect(ctx context.Context, cfg *Options, endpoint string) (*PortForward, error) {
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	if cfg.Verbose {
		fmt.Fprintf(os.Stderr, "Using caller identity %q\n", cfg.UserID)
	}

	err := checkConfiguredServer(ctx, cfg, endpoint)
	if err == nil {
		return nil, nil
	}
	if !shouldPortForward(cfg, endpoint, err) {
		return nil, err
	}
	return NewPortForward(ctx, cfg, endpoint)
}

func shouldPortForward(cfg *Options, endpoint string, err error) bool {
	if cfg.CAFile != "" || cfg.ServerName != "" || strings.TrimRight(endpoint, "/") != defaultAPIURL {
		return false
	}
	code := status.Code(err)
	return code == codes.Unavailable || code == codes.DeadlineExceeded || errors.Is(err, context.DeadlineExceeded)
}

func checkConfiguredServer(ctx context.Context, cfg *Options, endpoint string) (err error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := client.CheckHealth(ctx, endpoint, cfg.clientOptions()...); err != nil {
		return fmt.Errorf("%w: %w", errServerConnection, err)
	}
	return nil
}

// PortForward is a running kubectl port-forward process.
type PortForward struct {
	cmd    *exec.Cmd
	cancel context.CancelFunc
	wait   <-chan error
	stop   sync.Once
}

// NewPortForward starts a port-forward and waits for the server to become reachable.
func NewPortForward(ctx context.Context, cfg *Options, endpoint string) (*PortForward, error) {
	return startPortForward(ctx, cfg, "8083:8083", func(ctx context.Context) error {
		return checkConfiguredServer(ctx, cfg, endpoint)
	})
}

// ConnectTunnel forwards the default local tunnel endpoint when needed.
func ConnectTunnel(ctx context.Context, cfg *Options) (*PortForward, error) {
	if strings.TrimRight(cfg.TunnelURL, "/") != defaultTunnelURL ||
		strings.TrimRight(cfg.APIURL, "/") != defaultAPIURL || cfg.CAFile != "" || cfg.ServerName != "" {
		return nil, nil
	}
	check := func(ctx context.Context) error {
		conn, err := (&net.Dialer{Timeout: time.Second}).DialContext(ctx, "tcp", "localhost:8084")
		if err == nil {
			_ = conn.Close()
		}
		return err
	}
	if check(ctx) == nil {
		return nil, nil
	}
	return startPortForward(ctx, cfg, "8084:8084", check)
}

func startPortForward(ctx context.Context, cfg *Options, ports string, check func(context.Context) error) (*PortForward, error) {
	ctx, cancel := context.WithCancel(ctx)
	cmd := exec.CommandContext(ctx, "kubectl", "-n", cfg.Namespace, "port-forward", "service/kagent-controller", ports)
	stderr := newBoundedBuffer(kubectlErrorLimit)
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		cancel()
		return nil, fmt.Errorf("start kubectl port-forward: %w", err)
	}

	wait := make(chan error, 1)
	go func() {
		wait <- cmd.Wait()
		close(wait)
	}()
	portForward := &PortForward{cmd: cmd, cancel: cancel, wait: wait}

	readyCtx, cancelReady := context.WithTimeout(ctx, portForwardReadyTimeout)
	defer cancelReady()
	ticker := time.NewTicker(portForwardRetryDelay)
	defer ticker.Stop()

	var lastErr error
	for {
		lastErr = check(readyCtx)
		if lastErr == nil {
			return portForward, nil
		}

		select {
		case processErr := <-wait:
			cancel()
			return nil, portForwardExitedError(processErr, lastErr, stderr.String())
		case <-readyCtx.Done():
			portForward.Stop()
			return nil, portForwardReadinessError(readyCtx.Err(), lastErr, stderr.String())
		case <-ticker.C:
		}
	}
}

func portForwardExitedError(processErr, serverErr error, stderr string) error {
	cause := errors.Join(processErr, serverErr)
	if cause == nil {
		cause = errServerConnection
	}
	return fmt.Errorf("kubectl port-forward exited before the server became ready%s: %w", kubectlDetails(stderr), cause)
}

func portForwardReadinessError(deadlineErr, serverErr error, stderr string) error {
	return fmt.Errorf("failed to establish connection to kagent-controller%s: %w", kubectlDetails(stderr), errors.Join(deadlineErr, serverErr))
}

func kubectlDetails(stderr string) string {
	stderr = strings.TrimSpace(stderr)
	if stderr == "" {
		return ""
	}
	return fmt.Sprintf(" (kubectl: %s)", stderr)
}

type boundedBuffer struct {
	buffer    bytes.Buffer
	remaining int
}

func newBoundedBuffer(limit int) *boundedBuffer {
	return &boundedBuffer{remaining: limit}
}

func (b *boundedBuffer) Write(data []byte) (int, error) {
	written := len(data)
	if len(data) > b.remaining {
		data = data[:b.remaining]
	}
	if _, err := b.buffer.Write(data); err != nil {
		return 0, err
	}
	b.remaining -= len(data)
	return written, nil
}

func (b *boundedBuffer) String() string {
	return b.buffer.String()
}

// Stop terminates the port-forward process and waits for it to be reaped.
func (p *PortForward) Stop() {
	if p == nil {
		return
	}
	p.stop.Do(func() {
		p.cancel()
		if p.cmd.Process != nil {
			_ = p.cmd.Process.Kill()
		}
		<-p.wait
	})
}
