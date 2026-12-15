package cli_test

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/metadata"

	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
	"github.com/kagent-dev/kagent/go/core/cli"
	"github.com/kagent-dev/kagent/go/core/pkg/migrations"
)

// addAuthorization stands in for an embedding binary's interceptor.
func addAuthorization(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
	return invoker(metadata.AppendToOutgoingContext(ctx, "authorization", "Bearer user-token"), method, req, reply, cc, opts...)
}

// foundSandbox answers GetSandbox for any ID.
type foundSandbox struct {
	apiv1.UnimplementedSandboxServiceServer
}

func (foundSandbox) GetSandbox(context.Context, *apiv1.GetSandboxRequest) (*apiv1.GetSandboxResponse, error) {
	return &apiv1.GetSandboxResponse{}, nil
}

// startAuthorizationRecorder serves gRPC health and sandboxes on loopback and
// records the authorization metadata of every call.
func startAuthorizationRecorder(t *testing.T) (string, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var seen []string
	server := grpc.NewServer(grpc.UnaryInterceptor(func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		md, _ := metadata.FromIncomingContext(ctx)
		mu.Lock()
		seen = append(seen, md.Get("authorization")...)
		mu.Unlock()
		return handler(ctx, req)
	}))
	healthpb.RegisterHealthServer(server, health.NewServer())
	apiv1.RegisterSandboxServiceServer(server, foundSandbox{})
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
	return "http://" + listener.Addr().String(), func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), seen...)
	}
}

// An embedding binary adds a command that calls its own service over Dial.
// Its interceptor must run on that call and on the reachability check, and the
// command must see the resolved configuration.
func TestEmbeddedCommandDialsWithDialOptions(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	endpoint, seen := startAuthorizationRecorder(t)
	root := cli.Root(cli.WithGRPCDialOptions(grpc.WithChainUnaryInterceptor(addAuthorization)))
	root.AddCommand(&cobra.Command{
		Use: "probe",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if cli.ConfigFromContext(cmd.Context()) == nil {
				return errors.New("configuration was not resolved")
			}
			conn, closeConn, err := cli.Dial(cmd)
			if err != nil {
				return err
			}
			defer func() { _ = closeConn() }()
			_, err = healthpb.NewHealthClient(conn).Check(cmd.Context(), &healthpb.HealthCheckRequest{})
			return err
		},
	})
	root.SetOut(&bytes.Buffer{})
	root.SetArgs([]string{"--api-url", endpoint, "probe"})

	require.NoError(t, root.ExecuteContext(t.Context()))

	// The reachability check and the command's own call both carry it.
	require.Equal(t, []string{"Bearer user-token", "Bearer user-token"}, seen())
}

// An embedding binary authenticates with an interceptor. Sandbox proxy tunnels
// are HTTP CONNECT requests the interceptor never sees, so they must carry the
// authorization it attaches to gRPC calls.
func TestEmbeddedSandboxProxyTunnelsCarryInterceptorAuthorization(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	endpoint, _ := startAuthorizationRecorder(t)
	gatewayURL, connectAuthorization := startConnectRecorder(t)
	root := cli.Root(cli.WithGRPCDialOptions(grpc.WithChainUnaryInterceptor(addAuthorization)))
	stdout, stdoutWriter := io.Pipe()
	root.SetOut(stdoutWriter)
	root.SetErr(io.Discard)
	root.SetArgs([]string{"--api-url", endpoint, "--gateway-url", gatewayURL, "sandbox", "proxy", "33333333-3333-4333-8333-333333333333", "0:8080"})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	finished := make(chan error, 1)
	go func() { finished <- root.ExecuteContext(ctx) }()

	// "Forwarding from 127.0.0.1:PORT -> 8080"
	lines := bufio.NewReader(stdout)
	line, err := lines.ReadString('\n')
	require.NoError(t, err)
	go func() { _, _ = io.Copy(io.Discard, lines) }()
	conn, err := net.Dial("tcp", strings.Fields(line)[2])
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()
	require.NoError(t, conn.SetDeadline(time.Now().Add(5*time.Second)))
	// The gateway ends each tunnel at once, so EOF means the tunnel was served.
	_, err = io.ReadAll(conn)
	require.NoError(t, err)
	cancel()
	require.NoError(t, <-finished)

	require.Equal(t, []string{"Bearer user-token"}, connectAuthorization())
}

// startConnectRecorder serves h2c CONNECT on loopback, records the
// Authorization header values of every tunnel, and ends each tunnel at once.
func startConnectRecorder(t *testing.T) (string, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var seen []string
	gateway := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			http.Error(w, "CONNECT required", http.StatusMethodNotAllowed)
			return
		}
		mu.Lock()
		seen = append(seen, r.Header.Values("Authorization")...)
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	gateway.Config.Protocols = new(http.Protocols)
	gateway.Config.Protocols.SetUnencryptedHTTP2(true)
	gateway.Start()
	t.Cleanup(gateway.Close)
	return gateway.URL, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), seen...)
	}
}

func TestExtraMigrationsRunWithTheCommand(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	called := false
	root := cli.Root(cli.WithExtraMigrations(func(ctx context.Context) ([]migrations.Source, error) {
		called = true
		if cli.ConfigFromContext(ctx) == nil {
			return nil, errors.New("configuration was not resolved")
		}
		return nil, errors.New("extra tracks resolved")
	}))
	require.False(t, called, "the tracks resolve when a db command runs, not when the tree is built")
	root.SetOut(&bytes.Buffer{})
	root.SetErr(&bytes.Buffer{})
	root.SetArgs([]string{"db", "migrate", "version", "--db-url", "postgres://unused", "--db-role", "kagent_owner"})

	require.ErrorContains(t, root.ExecuteContext(t.Context()), "extra tracks resolved")
}
