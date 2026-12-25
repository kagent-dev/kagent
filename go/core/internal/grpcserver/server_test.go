package grpcserver

import (
	"context"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/test/bufconn"

	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
	systemservice "github.com/kagent-dev/kagent/go/core/internal/service/system"
	"github.com/kagent-dev/kagent/go/core/internal/version"
)

func testSystemService() *systemservice.Service {
	return systemservice.NewService(nil, nil, nil, nil)
}

func TestServerServesGRPCAndHTTP(t *testing.T) {
	oldVersion, oldCommit, oldDate := version.Version, version.GitCommit, version.BuildDate
	version.Version, version.GitCommit, version.BuildDate = "v1.2.3", "abc123", "2026-07-28"
	t.Cleanup(func() {
		version.Version, version.GitCommit, version.BuildDate = oldVersion, oldCommit, oldDate
	})

	listener := bufconn.Listen(1024 * 1024)
	server, err := New(Config{
		Listener:      listener,
		SystemService: testSystemService(),
		HTTPHandler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		}),
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- server.Start(ctx) }()

	connection, err := grpc.NewClient(
		"passthrough:///bufnet",
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return listener.Dial() }),
	)
	if err != nil {
		cancel()
		t.Fatalf("grpc.NewClient() error = %v", err)
	}
	t.Cleanup(func() { _ = connection.Close() })

	response, err := apiv1.NewSystemServiceClient(connection).GetVersion(t.Context(), &apiv1.GetVersionRequest{})
	if err != nil {
		cancel()
		t.Fatalf("GetVersion() error = %v", err)
	}
	if response.GetKagentVersion() != "v1.2.3" || response.GetGitCommit() != "abc123" || response.GetBuildDate() != "2026-07-28" {
		t.Fatalf("GetVersion() = %+v", response)
	}

	healthResponse, err := grpc_health_v1.NewHealthClient(connection).Check(t.Context(), &grpc_health_v1.HealthCheckRequest{})
	if err != nil {
		cancel()
		t.Fatalf("Health.Check() error = %v", err)
	}
	if healthResponse.GetStatus() != grpc_health_v1.HealthCheckResponse_SERVING {
		t.Fatalf("Health.Check() status = %v", healthResponse.GetStatus())
	}

	httpClient := &http.Client{Transport: &http.Transport{
		DialContext: func(context.Context, string, string) (net.Conn, error) { return listener.Dial() },
	}}
	httpResponse, err := httpClient.Get("http://bufnet/healthz")
	if err != nil {
		cancel()
		t.Fatalf("HTTP GET error = %v", err)
	}
	_ = httpResponse.Body.Close()
	if httpResponse.StatusCode != http.StatusNoContent {
		cancel()
		t.Fatalf("HTTP GET status = %v", httpResponse.Status)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Start() error = %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("gRPC server did not stop after context cancellation")
	}
}

func TestNewRejectsPartialTLSConfiguration(t *testing.T) {
	_, err := New(Config{TLSCertFile: "cert.pem", SystemService: testSystemService()})
	if err == nil {
		t.Fatal("New() error = nil, want partial TLS configuration error")
	}
}

func TestNewRejectsMissingSystemService(t *testing.T) {
	_, err := New(Config{})
	if err == nil {
		t.Fatal("New() error = nil, want missing system service error")
	}
}

func TestServerHTTPMiddleware(t *testing.T) {
	// The middleware claims /api/claimed/ and passes every other request on.
	claimed := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasPrefix(r.URL.Path, "/api/claimed/") {
				w.WriteHeader(http.StatusTeapot)
				return
			}
			next.ServeHTTP(w, r)
		})
	}

	t.Run("Given a middleware that claims a path, when a gRPC-Web request targets that path, assert that the middleware answers before gRPC-Web", func(t *testing.T) {
		listener := startServer(t, Config{Listener: bufconn.Listen(1024 * 1024), SystemService: testSystemService(), HTTPMiddleware: claimed})
		request, err := http.NewRequest(http.MethodPost, "http://bufnet/api/claimed/kagent.api.v1.SystemService/GetVersion", strings.NewReader(""))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Content-Type", "application/grpc-web+proto")

		response, err := httpClient(listener).Do(request)

		if err != nil {
			t.Fatalf("HTTP POST error = %v", err)
		}
		_ = response.Body.Close()
		if response.StatusCode != http.StatusTeapot {
			t.Fatalf("HTTP POST status = %v, want %v", response.Status, http.StatusTeapot)
		}
	})

	t.Run("Given a middleware that claims a path, when a gRPC call targets a core service, assert that core still serves it", func(t *testing.T) {
		listener := startServer(t, Config{Listener: bufconn.Listen(1024 * 1024), SystemService: testSystemService(), HTTPMiddleware: claimed})
		connection, err := grpc.NewClient("passthrough:///bufnet", grpc.WithTransportCredentials(insecure.NewCredentials()),
			grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return listener.Dial() }))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = connection.Close() })

		_, err = apiv1.NewSystemServiceClient(connection).GetVersion(t.Context(), &apiv1.GetVersionRequest{})

		if err != nil {
			t.Fatalf("GetVersion() error = %v", err)
		}
	})
}

func startServer(t *testing.T, config Config) *bufconn.Listener {
	t.Helper()
	server, err := New(config)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- server.Start(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Start() error = %v", err)
		}
	})
	return config.Listener.(*bufconn.Listener)
}

func httpClient(listener *bufconn.Listener) *http.Client {
	return &http.Client{Transport: &http.Transport{
		DialContext: func(context.Context, string, string) (net.Conn, error) { return listener.Dial() },
	}}
}
