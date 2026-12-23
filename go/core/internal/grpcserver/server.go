package grpcserver

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"sync"
	"time"

	"buf.build/go/protovalidate"
	a2agrpc "github.com/a2aproject/a2a-go/v2/a2agrpc/v1"
	a2apb "github.com/a2aproject/a2a-go/v2/a2apb/v1"
	"github.com/a2aproject/a2a-go/v2/a2asrv"
	guestpb "github.com/agent-substrate/env/proto/ateenv/v1alpha"
	protovalidatemiddleware "github.com/grpc-ecosystem/go-grpc-middleware/v2/interceptors/protovalidate"
	atev1 "go.ate.dev/substrate/api/infra/k8s/ate/v1"
	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc"
	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc/filters"
	"google.golang.org/grpc"
	"google.golang.org/grpc/health"
	grpc_health_v1 "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/reflection"

	"github.com/kagent-dev/kagent/go/api/client"
	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
	runtimev1 "github.com/kagent-dev/kagent/go/api/gen/kagent/runtime/v1"
	"github.com/kagent-dev/kagent/go/api/v1alpha3"
	"github.com/kagent-dev/kagent/go/core/internal/service/agentidentity"
	"github.com/kagent-dev/kagent/go/core/internal/service/bootstrap"
	"github.com/kagent-dev/kagent/go/core/internal/service/checkpoint"
	"github.com/kagent-dev/kagent/go/core/internal/service/kubecrud"
	memoryservice "github.com/kagent-dev/kagent/go/core/internal/service/memory"
	modelservice "github.com/kagent-dev/kagent/go/core/internal/service/model"
	prompttemplateservice "github.com/kagent-dev/kagent/go/core/internal/service/prompttemplate"
	"github.com/kagent-dev/kagent/go/core/internal/service/sandbox"
	"github.com/kagent-dev/kagent/go/core/internal/service/scheduledrun"
	sessionsvc "github.com/kagent-dev/kagent/go/core/internal/service/session"
	systemservice "github.com/kagent-dev/kagent/go/core/internal/service/system"
	"github.com/kagent-dev/kagent/go/core/internal/service/taskstore"
	toolservice "github.com/kagent-dev/kagent/go/core/internal/service/tool"
	"github.com/kagent-dev/kagent/go/core/pkg/auth"
	"github.com/kagent-dev/kagent/go/pkg/logging"
)

const (
	DefaultBindAddress     = ":8083"
	DefaultMaxMessageSize  = client.DefaultGRPCMaxMessageSize
	defaultShutdownTimeout = 5 * time.Second
)

type Config struct {
	BootstrapService *bootstrap.Service
	SandboxService   *sandbox.Service
	BindAddress      string
	MaxMessageBytes  int
	Reflection       bool
	// TLSBindAddress, TLSCertFile, and TLSKeyFile add a second listener that
	// serves the same API over TLS. The plaintext listener is unaffected, so
	// runtimes compiled against either URL keep working.
	TLSBindAddress         string
	TLSCertFile            string
	TLSKeyFile             string
	Authenticator          auth.AuthProvider
	ShareStore             sessionsvc.ShareStore
	AgentService           *kubecrud.Service[*v1alpha3.Agent, *v1alpha3.AgentList]
	AgentIdentityService   *agentidentity.Service
	AgentTemplateService   *kubecrud.Service[*v1alpha3.AgentTemplate, *v1alpha3.AgentTemplateList]
	HarnessService         *kubecrud.Service[*v1alpha3.Harness, *v1alpha3.HarnessList]
	ModelService           *modelservice.Service
	ToolService            *toolservice.Service
	PromptTemplateService  *prompttemplateservice.Service
	SystemService          *systemservice.Service
	WorkerPoolService      *kubecrud.Service[*atev1.WorkerPool, *atev1.WorkerPoolList]
	MemoryService          *memoryservice.Service
	TaskStoreService       *taskstore.Service
	SessionService         *sessionsvc.Service
	CheckpointService      *checkpoint.Service
	ScheduledRunService    *scheduledrun.Service
	A2AHandler             a2asrv.RequestHandler
	SandboxTemplateService *kubecrud.Service[*v1alpha3.SandboxTemplate, *v1alpha3.SandboxTemplateList]
	EgressPolicyService    *kubecrud.Service[*v1alpha3.EgressPolicy, *v1alpha3.EgressPolicyList]
	// RegisterServices registers services core does not own. Called during New,
	// because gRPC requires every service to be registered before Serve.
	RegisterServices func(grpc.ServiceRegistrar)
	MethodPolicies   MethodPolicies
	Listener         net.Listener
	// TLSListener replaces listening on TLSBindAddress. TLS is still terminated
	// by the server with the configured key pair.
	TLSListener          net.Listener
	HTTPHandler          http.Handler
	TunnelHandler        http.Handler
	TunnelBindAddress    string
	TunnelTLSBindAddress string
}

type Server struct {
	config       Config
	server       *grpc.Server
	healthServer *health.Server
	tlsConfig    *tls.Config
}

func New(config Config) (*Server, error) {
	if config.BindAddress == "" {
		config.BindAddress = DefaultBindAddress
	}
	if config.MaxMessageBytes <= 0 {
		config.MaxMessageBytes = DefaultMaxMessageSize
	}
	if config.SystemService == nil {
		return nil, fmt.Errorf("system service is required")
	}
	if config.MethodPolicies == nil {
		config.MethodPolicies = DefaultMethodPolicies()
	}

	validator, err := protovalidate.New()
	if err != nil {
		return nil, fmt.Errorf("create protobuf validator: %w", err)
	}

	serverOptions := []grpc.ServerOption{
		grpc.MaxRecvMsgSize(config.MaxMessageBytes),
		grpc.MaxSendMsgSize(config.MaxMessageBytes),
		grpc.StatsHandler(otelgrpc.NewServerHandler(otelgrpc.WithFilter(filters.Not(filters.HealthCheck())))),
		grpc.ChainUnaryInterceptor(
			loggingUnaryInterceptor,
			recoverUnaryInterceptor,
			authenticationUnaryInterceptor(config.Authenticator, config.ShareStore, config.MethodPolicies, config.AgentIdentityService, config.BootstrapService),
			protovalidatemiddleware.UnaryServerInterceptor(validator),
			errorMappingUnaryInterceptor,
		),
		grpc.ChainStreamInterceptor(
			loggingStreamInterceptor,
			recoverStreamInterceptor,
			authenticationStreamInterceptor(config.Authenticator, config.ShareStore, config.MethodPolicies, config.AgentIdentityService, config.BootstrapService),
			protovalidatemiddleware.StreamServerInterceptor(validator),
			errorMappingStreamInterceptor,
		),
	}

	tlsConfig, err := loadTLSConfig(config.TLSCertFile, config.TLSKeyFile)
	if err != nil {
		return nil, err
	}
	if tlsConfig != nil && config.TLSBindAddress == "" && config.TLSListener == nil {
		return nil, errors.New("a gRPC TLS bind address is required with a TLS certificate")
	}
	if tlsConfig == nil && (config.TLSBindAddress != "" || config.TLSListener != nil) {
		return nil, errors.New("gRPC TLS certificate and key files are required with a TLS bind address")
	}
	if config.TunnelTLSBindAddress != "" && tlsConfig == nil {
		return nil, errors.New("TLS certificate and key files are required with a tunnel TLS bind address")
	}
	if config.TunnelHandler != nil && config.TunnelBindAddress == "" {
		return nil, errors.New("a tunnel bind address is required with a tunnel handler")
	}
	if config.TunnelTLSBindAddress != "" && config.TunnelHandler == nil {
		return nil, errors.New("a tunnel handler is required with a tunnel TLS bind address")
	}

	grpcServer := grpc.NewServer(serverOptions...)
	healthServer := health.NewServer()
	grpc_health_v1.RegisterHealthServer(grpcServer, healthServer)
	apiv1.RegisterSystemServiceServer(grpcServer, newSystemServer(config.SystemService, config.WorkerPoolService, config.MaxMessageBytes))
	apiv1.RegisterAgentServiceServer(grpcServer, newAgentServer(config.AgentService, config.MaxMessageBytes))
	runtimev1.RegisterBootstrapServiceServer(grpcServer, &bootstrapServer{service: config.BootstrapService})
	apiv1.RegisterAgentIdentityServiceServer(grpcServer, &agentIdentityServer{service: config.AgentIdentityService})
	apiv1.RegisterAgentTemplateServiceServer(grpcServer, newAgentTemplateServer(config.AgentTemplateService, config.MaxMessageBytes))
	apiv1.RegisterHarnessServiceServer(grpcServer, newHarnessServer(config.HarnessService, config.MaxMessageBytes))
	apiv1.RegisterSandboxServiceServer(grpcServer, &sandboxServer{service: config.SandboxService})
	guestServer := &sandboxGuestServer{service: config.SandboxService}
	guestpb.RegisterProcessServiceServer(grpcServer, guestServer)
	guestpb.RegisterFileSystemServiceServer(grpcServer, guestServer)
	apiv1.RegisterSandboxTemplateServiceServer(grpcServer, &sandboxTemplateServer{service: config.SandboxTemplateService, maxMessageBytes: config.MaxMessageBytes})
	apiv1.RegisterEgressPolicyServiceServer(grpcServer, &egressPolicyServer{service: config.EgressPolicyService, maxMessageBytes: config.MaxMessageBytes})
	apiv1.RegisterModelServiceServer(grpcServer, newModelServer(config.ModelService, config.MaxMessageBytes))
	apiv1.RegisterToolServiceServer(grpcServer, newToolServer(config.ToolService, config.MaxMessageBytes))
	apiv1.RegisterPromptTemplateServiceServer(grpcServer, newPromptTemplateServer(config.PromptTemplateService))
	runtimev1.RegisterMemoryServiceServer(grpcServer, newMemoryServer(config.MemoryService))
	runtimev1.RegisterTaskStoreServiceServer(grpcServer, &taskStoreServer{service: config.TaskStoreService})
	apiv1.RegisterSessionServiceServer(grpcServer, &sessionServer{service: config.SessionService})
	apiv1.RegisterScheduledRunServiceServer(grpcServer, &scheduledRunServer{service: config.ScheduledRunService})
	apiv1.RegisterCheckpointServiceServer(grpcServer, &checkpointServer{service: config.CheckpointService})
	a2apb.RegisterA2AServiceServer(grpcServer, a2agrpc.NewHandler(config.A2AHandler))
	// After core's own, so reflection sees them and a consumer registering a
	// duplicate service name panics here rather than silently taking over.
	if config.RegisterServices != nil {
		config.RegisterServices(grpcServer)
	}
	if config.Reflection {
		reflection.Register(grpcServer)
	}

	return &Server{
		config:       config,
		server:       grpcServer,
		healthServer: healthServer,
		tlsConfig:    tlsConfig,
	}, nil
}

func (s *Server) Start(ctx context.Context) error {
	logger := logging.FromContext(ctx).With("component", "api_server")
	servers, err := s.listen()
	if err != nil {
		return err
	}
	s.healthServer.SetServingStatus("", grpc_health_v1.HealthCheckResponse_SERVING)

	serveErr := make(chan error, len(servers))
	for _, serving := range servers {
		logger.InfoContext(ctx, "starting API server", "address", serving.listener.Addr().String(), "tls", serving.server.TLSConfig != nil)
		go func() { serveErr <- serving.server.Serve(serving.listener) }()
	}

	// One listener failing stops the others: a controller serving only part of
	// its configured endpoints would strand the runtimes compiled against the rest.
	var failure error
	running := len(servers)
	select {
	case err := <-serveErr:
		running--
		if !errors.Is(err, http.ErrServerClosed) {
			failure = fmt.Errorf("serve API: %w", err)
		}
	case <-ctx.Done():
		logger.InfoContext(ctx, "shutting down API server")
	}

	s.healthServer.SetServingStatus("", grpc_health_v1.HealthCheckResponse_NOT_SERVING)
	shutdownContext, cancel := context.WithTimeout(context.Background(), defaultShutdownTimeout)
	defer cancel()
	// Drain the listeners together so each gets the whole shutdown window.
	var draining sync.WaitGroup
	for _, serving := range servers {
		draining.Go(func() {
			if err := serving.server.Shutdown(shutdownContext); err != nil {
				_ = serving.server.Close()
			}
		})
	}
	draining.Wait()
	s.server.Stop()
	for ; running > 0; running-- {
		if err := <-serveErr; err != nil && !errors.Is(err, http.ErrServerClosed) && failure == nil {
			failure = fmt.Errorf("serve API during shutdown: %w", err)
		}
	}
	return failure
}

type servingListener struct {
	listener net.Listener
	server   *http.Server
}

// listen opens every configured listener before any of them serves, so a bad
// address fails startup instead of leaving a partly reachable API.
func (s *Server) listen() (_ []servingListener, err error) {
	var servers []servingListener
	defer func() {
		if err != nil {
			for _, serving := range servers {
				_ = serving.listener.Close()
			}
		}
	}()
	add := func(listener net.Listener, address string, tlsConfig *tls.Config, handler http.Handler) error {
		if listener == nil {
			var err error
			if listener, err = net.Listen("tcp", address); err != nil {
				return fmt.Errorf("listen for gRPC on %s: %w", address, err)
			}
		}
		protocols := new(http.Protocols)
		protocols.SetHTTP1(true)
		if tlsConfig == nil {
			protocols.SetUnencryptedHTTP2(true)
		} else {
			protocols.SetHTTP2(true)
			listener = tls.NewListener(listener, tlsConfig)
		}
		server := &http.Server{
			Handler:   handler,
			TLSConfig: tlsConfig,
			Protocols: protocols,
		}
		if tlsConfig != nil {
			// Bounds the TLS handshake, which otherwise holds a connection open
			// for a peer that never completes it.
			server.ReadHeaderTimeout = tlsHandshakeTimeout
		}
		servers = append(servers, servingListener{listener: listener, server: server})
		return nil
	}
	if err := add(s.config.Listener, s.config.BindAddress, nil, s.HandlerOr(s.config.HTTPHandler)); err != nil {
		return nil, err
	}
	if s.tlsConfig != nil {
		if err := add(s.config.TLSListener, s.config.TLSBindAddress, s.tlsConfig, s.HandlerOr(s.config.HTTPHandler)); err != nil {
			return nil, err
		}
	}
	if s.config.TunnelHandler != nil {
		if err := add(nil, s.config.TunnelBindAddress, nil, s.config.TunnelHandler); err != nil {
			return nil, err
		}
		if s.config.TunnelTLSBindAddress != "" {
			if err := add(nil, s.config.TunnelTLSBindAddress, s.tlsConfig, s.config.TunnelHandler); err != nil {
				return nil, err
			}
		}
	}
	return servers, nil
}

func loadTLSConfig(certFile, keyFile string) (*tls.Config, error) {
	if certFile == "" && keyFile == "" {
		return nil, nil
	}
	if certFile == "" || keyFile == "" {
		return nil, errors.New("both gRPC TLS certificate and key files must be configured")
	}
	certificate := &reloadingCertificate{certFile: certFile, keyFile: keyFile}
	// Fail startup on an unusable key pair rather than on the first handshake.
	if _, err := certificate.get(nil); err != nil {
		return nil, fmt.Errorf("load gRPC TLS key pair: %w", err)
	}
	return &tls.Config{
		GetCertificate: certificate.get,
		NextProtos:     []string{"h2", "http/1.1"},
		MinVersion:     tls.VersionTLS12,
	}, nil
}

// reloadingCertificate serves a key pair from disk and re-reads it after the
// files change. Pod certificates rotate in place, well within the lifetime of a
// controller process.
type reloadingCertificate struct {
	certFile, keyFile string

	mu          sync.Mutex
	modified    time.Time
	certificate *tls.Certificate
	// rejected is the modification time of a key pair that failed to load, so
	// a bad rotation is neither re-read nor logged on every handshake.
	rejected time.Time
}

const tlsHandshakeTimeout = 10 * time.Second

func (r *reloadingCertificate) get(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	info, err := os.Stat(r.certFile)
	if err == nil && r.certificate != nil && (info.ModTime().Equal(r.modified) || info.ModTime().Equal(r.rejected)) {
		return r.certificate, nil
	}
	if err == nil {
		var loaded tls.Certificate
		if loaded, err = tls.LoadX509KeyPair(r.certFile, r.keyFile); err == nil {
			r.certificate, r.modified = &loaded, info.ModTime()
			return r.certificate, nil
		}
	}
	// A rotation can be observed half-written. Keep serving the previous key
	// pair until the new one loads; it stays valid past the rotation.
	if r.certificate != nil {
		if hello != nil {
			ctx := hello.Context()
			logging.FromContext(ctx).WarnContext(ctx, "keeping the previous gRPC TLS key pair; the one on disk did not load", "cert_file", r.certFile, "error", err)
		}
		if info != nil {
			r.rejected = info.ModTime()
		}
		return r.certificate, nil
	}
	return nil, err
}
