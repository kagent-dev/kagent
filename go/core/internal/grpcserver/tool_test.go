package grpcserver

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/test/bufconn"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/envtest"

	apiauthorization "github.com/kagent-dev/kagent/go/api/authorization"
	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
	"github.com/kagent-dev/kagent/go/api/structuredobject"
	"github.com/kagent-dev/kagent/go/api/v1alpha3"
	"github.com/kagent-dev/kagent/go/core/internal/database"
	"github.com/kagent-dev/kagent/go/core/internal/dbtest"
	authimpl "github.com/kagent-dev/kagent/go/core/internal/httpserver/auth"
	toolservice "github.com/kagent-dev/kagent/go/core/internal/service/tool"
	pkgAuth "github.com/kagent-dev/kagent/go/core/pkg/auth"
)

type toolGRPCDiscoveryStore struct {
	tools   []database.Tool
	servers []database.ToolServer
}

func (s *toolGRPCDiscoveryStore) ListTools(context.Context) ([]database.Tool, error) {
	return s.tools, nil
}

func (s *toolGRPCDiscoveryStore) ListToolServers(context.Context) ([]database.ToolServer, error) {
	return s.servers, nil
}

type toolGRPCMCPClient struct {
	mu        sync.Mutex
	arguments any
}

func (*toolGRPCMCPClient) ListTools(context.Context, toolservice.MCPServerRef) ([]toolservice.MCPAppTool, error) {
	return []toolservice.MCPAppTool{{
		Name:          "move_task",
		Description:   "Move a task",
		InputSchema:   map[string]any{"type": "object", "properties": map[string]any{"id": map[string]any{"type": "string"}}},
		UIResourceURI: "ui://board",
		Meta:          map[string]any{"ui": map[string]any{"resourceUri": "ui://board"}},
	}}, nil
}

func (c *toolGRPCMCPClient) CallTool(_ context.Context, _ toolservice.MCPServerRef, _ string, arguments any) (*mcp.CallToolResult, error) {
	c.mu.Lock()
	c.arguments = arguments
	c.mu.Unlock()
	return &mcp.CallToolResult{}, nil
}

func (*toolGRPCMCPClient) ReadResource(context.Context, toolservice.MCPServerRef, string) (*mcp.ReadResourceResult, error) {
	return &mcp.ReadResourceResult{}, nil
}

func (c *toolGRPCMCPClient) recordedArguments() any {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.arguments
}

type toolGRPCAuthorizer struct {
	mu   sync.Mutex
	verb pkgAuth.Verb
	deny bool
}

func (a *toolGRPCAuthorizer) Check(_ context.Context, _ pkgAuth.Principal, verb pkgAuth.Verb, _ pkgAuth.Resource) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.verb = verb
	if a.deny {
		return errors.New("denied")
	}
	return nil
}

func (a *toolGRPCAuthorizer) Scope(_ context.Context, _ pkgAuth.Principal, verb pkgAuth.Verb, _ string) (apiauthorization.AuthorizationScope, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.verb = verb
	if a.deny {
		return apiauthorization.AuthorizationScope{Kind: apiauthorization.ScopeNone}, nil
	}
	return apiauthorization.AuthorizationScope{Kind: apiauthorization.ScopeAll}, nil
}

func (a *toolGRPCAuthorizer) lastVerb() pkgAuth.Verb {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.verb
}

func (a *toolGRPCAuthorizer) setDenied(denied bool) {
	a.mu.Lock()
	a.deny = denied
	a.mu.Unlock()
}

func TestToolServerBeforeDiscovery(t *testing.T) {
	// Run against Kubernetes and PostgreSQL without starting the discovery reconciler.
	testEnv := &envtest.Environment{CRDDirectoryPaths: []string{"../../../../helm/kagent-crds/templates"}, ErrorIfCRDPathMissing: true}
	config, err := testEnv.Start()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, testEnv.Stop()) })
	scheme := runtime.NewScheme()
	require.NoError(t, v1alpha3.AddToScheme(scheme))
	kube, err := client.New(config, client.Options{Scheme: scheme})
	require.NoError(t, err)
	dsn := dbtest.StartT(context.WithoutCancel(t.Context()), t)
	dbtest.MigrateT(t, dsn, false)
	pool, err := database.Connect(t.Context(), &database.PostgresConfig{Pool: dbtest.PoolConfig(dsn)})
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	service := toolservice.NewService(kube, database.NewClient(pool, ""), &toolGRPCAuthorizer{}, "default", nil)
	tools, cleanup := newToolGRPCClient(t, service)
	t.Cleanup(cleanup)
	ctx := metadata.NewOutgoingContext(t.Context(), metadata.Pairs("x-user-id", "tool-user"))
	ref := &apiv1.ResourceReference{Namespace: "default", Name: "pending"}
	kind := string(toolservice.ServerTypeRemoteMCPServer)
	server := &v1alpha3.RemoteMCPServer{Spec: v1alpha3.RemoteMCPServerSpec{URL: "https://mcp.invalid/mcp", Description: "pending discovery"}}
	_, err = tools.CreateToolServer(ctx, &apiv1.CreateToolServerRequest{
		Type: kind, Ref: ref, Resource: toolGRPCResource(t, server, v1alpha3.GroupVersion.String(), kind),
	})
	require.NoError(t, err)

	listed, err := tools.ListToolServers(ctx, &apiv1.ListToolServersRequest{})
	require.NoError(t, err)
	if assert.Len(t, listed.GetToolServers(), 1, "new server should be listed before discovery") {
		assert.Equal(t, "default/pending", listed.ToolServers[0].GetRef())
		assert.Empty(t, listed.ToolServers[0].GetDiscoveredTools())
	}
	_, err = tools.DeleteToolServer(ctx, &apiv1.DeleteToolServerRequest{Ref: ref})
	require.NoError(t, err, "new server should be deletable before discovery")
	listed, err = tools.ListToolServers(ctx, &apiv1.ListToolServersRequest{})
	require.NoError(t, err)
	require.Empty(t, listed.GetToolServers())
}

func TestToolServiceGeneratedClient(t *testing.T) {
	kubeClient := toolGRPCKubeClient(t)
	catalogServer := &v1alpha3.RemoteMCPServer{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "shared"}}
	require.NoError(t, kubeClient.Create(t.Context(), catalogServer))
	store := &toolGRPCDiscoveryStore{
		tools:   []database.Tool{{ID: "move_task", ServerName: "default/shared", GroupKind: "RemoteMCPServer.api.kagent.dev", Description: "Move a task"}},
		servers: []database.ToolServer{{Name: "default/shared", GroupKind: "RemoteMCPServer.api.kagent.dev"}},
	}
	authorizer := &toolGRPCAuthorizer{}
	mcpClient := &toolGRPCMCPClient{}
	service := toolservice.NewService(kubeClient, store, authorizer, "default", mcpClient)
	toolClient, cleanup := newToolGRPCClient(t, service)
	defer cleanup()
	ctx := metadata.NewOutgoingContext(t.Context(), metadata.Pairs("x-user-id", "tool-user"))

	listedTools, err := toolClient.ListTools(ctx, &apiv1.ListToolsRequest{})
	if err != nil {
		t.Fatalf("ListTools() error = %v", err)
	}
	if len(listedTools.GetTools()) != 1 {
		t.Fatalf("ListTools() count = %d, want 1", len(listedTools.GetTools()))
	}
	if got := listedTools.GetTools()[0].GetResource().GetApiVersion(); got != "kagent.api/v1" {
		t.Errorf("Tool apiVersion = %q, want %q", got, "kagent.api/v1")
	}
	decodedTool := &database.Tool{}
	if err := structuredobject.ToGo(listedTools.GetTools()[0].GetResource(), toolKind, decodedTool, DefaultMaxMessageSize); err != nil {
		t.Fatalf("decode listed Tool: %v", err)
	}
	if decodedTool.ID != "move_task" || decodedTool.GroupKind != "RemoteMCPServer.api.kagent.dev" {
		t.Fatalf("decoded Tool = %+v", decodedTool)
	}

	listedServers, err := toolClient.ListToolServers(ctx, &apiv1.ListToolServersRequest{})
	if err != nil {
		t.Fatalf("ListToolServers() error = %v", err)
	}
	if len(listedServers.GetToolServers()) != 1 || listedServers.GetToolServers()[0].GetDiscoveredTools()[0].GetName() != "move_task" {
		t.Fatalf("ListToolServers() = %+v", listedServers.GetToolServers())
	}
	if authorizer.lastVerb() != pkgAuth.VerbList {
		t.Fatalf("ListToolServers() authorization verb = %q, want list", authorizer.lastVerb())
	}

	serverTypes, err := toolClient.ListToolServerTypes(ctx, &apiv1.ListToolServerTypesRequest{})
	if err != nil {
		t.Fatalf("ListToolServerTypes() error = %v", err)
	}
	if len(serverTypes.GetTypes()) != 1 || serverTypes.GetTypes()[0] != string(toolservice.ServerTypeRemoteMCPServer) {
		t.Fatalf("ListToolServerTypes() = %v", serverTypes.GetTypes())
	}

	ref := &apiv1.ResourceReference{Namespace: "default", Name: "shared"}
	require.NoError(t, kubeClient.Delete(t.Context(), catalogServer))
	remoteResource := toolGRPCResource(t, &v1alpha3.RemoteMCPServer{
		Spec: v1alpha3.RemoteMCPServerSpec{URL: "https://remote.example/mcp"},
	}, v1alpha3.GroupVersion.String(), string(toolservice.ServerTypeRemoteMCPServer))
	createdRemote, err := toolClient.CreateToolServer(ctx, &apiv1.CreateToolServerRequest{
		Type:     string(toolservice.ServerTypeRemoteMCPServer),
		Ref:      ref,
		Resource: remoteResource,
		Secrets:  []*apiv1.SecretMaterial{{Name: "shared-token", Key: "token", Value: "super-secret"}},
	})
	if err != nil {
		t.Fatalf("CreateToolServer(RemoteMCPServer) error = %v", err)
	}
	decodedRemote := &v1alpha3.RemoteMCPServer{}
	if err := structuredobject.ToGo(createdRemote.GetResource(), string(toolservice.ServerTypeRemoteMCPServer), decodedRemote, DefaultMaxMessageSize); err != nil {
		t.Fatalf("decode created RemoteMCPServer: %v", err)
	}
	if decodedRemote.Namespace != "default" || decodedRemote.Name != "shared" || decodedRemote.Spec.URL != "https://remote.example/mcp" {
		t.Fatalf("created RemoteMCPServer = %+v", decodedRemote)
	}
	encodedResponse, err := json.Marshal(createdRemote)
	if err != nil {
		t.Fatalf("marshal create response: %v", err)
	}
	if strings.Contains(string(encodedResponse), "super-secret") {
		t.Fatal("CreateToolServer response leaked companion secret material")
	}
	secret := &corev1.Secret{}
	if err := kubeClient.Get(ctx, client.ObjectKey{Namespace: "default", Name: "shared-token"}, secret); err != nil {
		t.Fatalf("get companion Secret: %v", err)
	}
	if string(secret.Data["token"]) != "super-secret" {
		t.Fatalf("companion Secret token = %q", secret.Data["token"])
	}
	if authorizer.lastVerb() != pkgAuth.VerbCreate {
		t.Fatalf("CreateToolServer() authorization verb = %q, want create", authorizer.lastVerb())
	}

	_, err = toolClient.CreateToolServer(ctx, &apiv1.CreateToolServerRequest{
		Type: string(toolservice.ServerTypeRemoteMCPServer), Ref: ref, Resource: remoteResource,
	})
	assertGRPCCode(t, err, codes.AlreadyExists)

	invalidKind := toolGRPCResource(t, &v1alpha3.RemoteMCPServer{}, v1alpha3.GroupVersion.String(), "Agent")
	_, err = toolClient.CreateToolServer(ctx, &apiv1.CreateToolServerRequest{
		Type: string(toolservice.ServerTypeRemoteMCPServer), Ref: &apiv1.ResourceReference{Name: "invalid"}, Resource: invalidKind,
	})
	assertGRPCCode(t, err, codes.InvalidArgument)

	mismatchedRef := toolGRPCResource(t, &v1alpha3.RemoteMCPServer{
		ObjectMeta: metav1.ObjectMeta{Name: "resource-name"},
	}, v1alpha3.GroupVersion.String(), string(toolservice.ServerTypeRemoteMCPServer))
	_, err = toolClient.CreateToolServer(ctx, &apiv1.CreateToolServerRequest{
		Type: string(toolservice.ServerTypeRemoteMCPServer), Ref: &apiv1.ResourceReference{Name: "ref-name"}, Resource: mismatchedRef,
	})
	assertGRPCCode(t, err, codes.InvalidArgument)

	mcpRef := &apiv1.MCPServerReference{Ref: ref, GroupKind: "RemoteMCPServer.api.kagent.dev"}
	mcpTools, err := toolClient.ListMCPAppTools(ctx, &apiv1.ListMCPAppToolsRequest{Server: mcpRef})
	if err != nil {
		t.Fatalf("ListMCPAppTools() error = %v", err)
	}
	if len(mcpTools.GetTools()) != 1 || mcpTools.GetTools()[0].GetUiResourceUri() != "ui://board" {
		t.Fatalf("ListMCPAppTools() = %+v", mcpTools.GetTools())
	}
	inputSchema := map[string]any{}
	if err := structuredobject.ToGo(mcpTools.GetTools()[0].GetInputSchema(), mcpInputSchemaKind, &inputSchema, DefaultMaxMessageSize); err != nil {
		t.Fatalf("decode MCP input schema: %v", err)
	}
	if inputSchema["type"] != "object" || authorizer.lastVerb() != pkgAuth.VerbGet {
		t.Fatalf("MCP input schema = %+v, verb = %q", inputSchema, authorizer.lastVerb())
	}

	arguments := toolGRPCResource(t, map[string]any{"id": "task-1"}, mcpAPIVersion, mcpArgumentsKind)
	called, err := toolClient.CallMCPAppTool(ctx, &apiv1.CallMCPAppToolRequest{
		Server: mcpRef, ToolName: "move_task", Arguments: arguments,
	})
	if err != nil {
		t.Fatalf("CallMCPAppTool() error = %v", err)
	}
	if called.GetResult().GetKind() != mcpCallToolResultKind || authorizer.lastVerb() != pkgAuth.VerbCreate {
		t.Fatalf("CallMCPAppTool() result kind = %q, verb = %q", called.GetResult().GetKind(), authorizer.lastVerb())
	}
	recordedArguments, ok := mcpClient.recordedArguments().(map[string]any)
	if !ok || recordedArguments["id"] != "task-1" {
		t.Fatalf("recorded MCP arguments = %#v", mcpClient.recordedArguments())
	}

	read, err := toolClient.ReadMCPAppResource(ctx, &apiv1.ReadMCPAppResourceRequest{Server: mcpRef, Uri: "ui://board"})
	if err != nil {
		t.Fatalf("ReadMCPAppResource() error = %v", err)
	}
	if read.GetResult().GetKind() != mcpReadResourceKind || authorizer.lastVerb() != pkgAuth.VerbGet {
		t.Fatalf("ReadMCPAppResource() result kind = %q, verb = %q", read.GetResult().GetKind(), authorizer.lastVerb())
	}
	_, err = toolClient.ReadMCPAppResource(ctx, &apiv1.ReadMCPAppResourceRequest{Server: mcpRef, Uri: "https://example.com"})
	assertGRPCCode(t, err, codes.InvalidArgument)

	authorizer.setDenied(true)
	deniedServers, err := toolClient.ListToolServers(ctx, &apiv1.ListToolServersRequest{})
	assertGRPCCode(t, err, codes.OK)
	if len(deniedServers.GetToolServers()) != 0 {
		t.Fatal("denied server list exposed resources")
	}
	deniedTools, err := toolClient.ListTools(ctx, &apiv1.ListToolsRequest{})
	assertGRPCCode(t, err, codes.OK)
	if len(deniedTools.GetTools()) != 0 {
		t.Fatal("denied flat tool list exposed resources")
	}
	_, err = toolClient.CallMCPAppTool(ctx, &apiv1.CallMCPAppToolRequest{Server: mcpRef, ToolName: "move_task", Arguments: arguments})
	assertGRPCCode(t, err, codes.PermissionDenied)
	authorizer.setDenied(false)

	if _, err := toolClient.DeleteToolServer(ctx, &apiv1.DeleteToolServerRequest{Ref: ref}); err != nil {
		t.Fatalf("DeleteToolServer() error = %v", err)
	}
	if err := kubeClient.Get(ctx, types.NamespacedName{Namespace: "default", Name: "shared"}, &v1alpha3.RemoteMCPServer{}); !apierrors.IsNotFound(err) {
		t.Fatalf("deleted RemoteMCPServer get error = %v, want NotFound", err)
	}
}

func newToolGRPCClient(t *testing.T, service *toolservice.Service) (apiv1.ToolServiceClient, func()) {
	t.Helper()
	listener := bufconn.Listen(DefaultMaxMessageSize)
	server, err := New(Config{
		Listener:      listener,
		Authenticator: &authimpl.InsecureAuthenticator{},
		SystemService: testSystemService(),
		ToolService:   service,
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	serverContext, cancelServer := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- server.Start(serverContext) }()

	connection, err := grpc.NewClient(
		"passthrough:///bufnet",
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return listener.Dial() }),
	)
	if err != nil {
		cancelServer()
		<-done
		t.Fatalf("grpc.NewClient() error = %v", err)
	}
	cleanup := func() {
		_ = connection.Close()
		cancelServer()
		if err := <-done; err != nil {
			t.Errorf("gRPC server shutdown error = %v", err)
		}
	}
	return apiv1.NewToolServiceClient(connection), cleanup
}

func toolGRPCKubeClient(t *testing.T) client.Client {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := v1alpha3.AddToScheme(scheme); err != nil {
		t.Fatalf("v1alpha3.AddToScheme() error = %v", err)
	}
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatalf("corev1.AddToScheme() error = %v", err)
	}
	return fake.NewClientBuilder().WithScheme(scheme).Build()
}

func toolGRPCResource(t *testing.T, value any, apiVersion, kind string) *apiv1.StructuredObject {
	t.Helper()
	resource, err := structuredobject.FromGo(value, apiVersion, kind, DefaultMaxMessageSize)
	if err != nil {
		t.Fatalf("structuredobject.FromGo(%s) error = %v", kind, err)
	}
	return resource
}
