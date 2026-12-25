package grpcserver

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"

	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
	"github.com/kagent-dev/kagent/go/core/internal/gatewaycatalog"
	authimpl "github.com/kagent-dev/kagent/go/core/internal/httpserver/auth"
	catalogservice "github.com/kagent-dev/kagent/go/core/internal/service/catalog"
	pkgauth "github.com/kagent-dev/kagent/go/core/pkg/auth"
)

func TestCatalogModelsOverGRPC(t *testing.T) {
	t.Run("Given a gateway with a file model, when a model is applied, listed and deleted over gRPC, assert that the gateway holds what each call says", func(t *testing.T) {
		gateway := newRESTGateway(t)
		gateway.store("llm.model", "file", map[string]any{"name": "claude-*", "provider": "anthropic"})
		client := newCatalogGRPCClient(t, gateway.service(t))
		spec := map[string]any{"provider": "openAI", "params": map[string]any{"baseUrl": "http://host/v1", "apiKey": "$OPENAI_API_KEY"}}
		stored := catalogEntry(t, "Model", "gpt-catalog", spec)
		stored.Source, stored.Revision = "database", "1"
		fromFile := catalogEntry(t, "Model", "claude-*", map[string]any{"provider": "anthropic"})
		fromFile.Source, fromFile.Revision = "file", "1"

		applied, err := client.ApplyCatalogResource(t.Context(), &apiv1.ApplyCatalogResourceRequest{Resource: catalogEntry(t, "Model", "gpt-catalog", spec)})
		require.NoError(t, err)
		require.True(t, proto.Equal(stored, applied.GetResource()))
		require.Equal(t, map[string]any{"name": "gpt-catalog", "provider": "openAI", "params": map[string]any{"baseUrl": "http://host/v1", "apiKey": "$OPENAI_API_KEY"}},
			gateway.value("llm.model", "gpt-catalog"))

		listed, err := client.ListCatalogResources(t.Context(), &apiv1.ListCatalogResourcesRequest{Kind: "Model"})
		require.NoError(t, err)
		require.Len(t, listed.GetResources(), 2)
		require.True(t, proto.Equal(fromFile, listed.GetResources()[0]))
		require.True(t, proto.Equal(stored, listed.GetResources()[1]))

		_, err = client.DeleteCatalogResource(t.Context(), &apiv1.DeleteCatalogResourceRequest{Kind: "Model", Name: "gpt-catalog"})
		require.NoError(t, err)
		require.Equal(t, []string{"claude-*"}, gateway.ids("llm.model"))

		_, err = client.DeleteCatalogResource(t.Context(), &apiv1.DeleteCatalogResourceRequest{Kind: "Model", Name: "claude-*"})
		assertGRPCCode(t, err, codes.FailedPrecondition)
		require.Contains(t, status.Convert(err).Message(), "claude-* is owned by the config file", "the gateway's own text reaches the caller")
	})
}

func TestCatalogExpectedRevisionOverGRPC(t *testing.T) {
	t.Run("Given a model at revision 1, when it is written as new, at another revision and at its own over gRPC, assert that only the last call changes it", func(t *testing.T) {
		gateway := newRESTGateway(t)
		gateway.store("llm.model", "database", map[string]any{"name": "gpt-5", "provider": "openAI"})
		client := newCatalogGRPCClient(t, gateway.service(t))
		changed := catalogEntry(t, "Model", "gpt-5", map[string]any{"provider": "anthropic"})

		_, err := client.ApplyCatalogResource(t.Context(), &apiv1.ApplyCatalogResourceRequest{Resource: changed, ExpectedRevision: new("")})
		assertGRPCCode(t, err, codes.AlreadyExists)
		_, err = client.ApplyCatalogResource(t.Context(), &apiv1.ApplyCatalogResourceRequest{Resource: changed, ExpectedRevision: new("9")})
		assertGRPCCode(t, err, codes.Aborted)
		_, err = client.DeleteCatalogResource(t.Context(), &apiv1.DeleteCatalogResourceRequest{Kind: "Model", Name: "gpt-5", ExpectedRevision: new("9")})
		assertGRPCCode(t, err, codes.Aborted)
		require.Equal(t, map[string]any{"name": "gpt-5", "provider": "openAI"}, gateway.value("llm.model", "gpt-5"))

		_, err = client.ApplyCatalogResource(t.Context(), &apiv1.ApplyCatalogResourceRequest{Resource: changed, ExpectedRevision: new("1")})
		require.NoError(t, err)
		require.Equal(t, "anthropic", gateway.value("llm.model", "gpt-5")["provider"])
	})
}

func TestCatalogMCPServersOverGRPC(t *testing.T) {
	t.Run("Given a gateway with an entry of two servers, when the entry is applied with one of them, settings and policies, then listed and deleted over gRPC, assert that the gateway holds what each call says", func(t *testing.T) {
		gateway := newRESTGateway(t)
		gateway.store("mcp.target", "database", map[string]any{"name": "alpha", "endpoint": "/merged/mcp", "mcp": map[string]any{"host": "http://old/mcp"}})
		gateway.store("mcp.target", "database", map[string]any{"name": "beta", "endpoint": "/merged/mcp"})
		gateway.store("mcp.target", "database", map[string]any{"name": "beta", "endpoint": "/other/mcp"})
		client := newCatalogGRPCClient(t, gateway.service(t))
		merged := func(server map[string]any) *apiv1.CatalogResource {
			server["name"] = "alpha"
			server["spec"] = map[string]any{"mcp": map[string]any{"host": "http://alpha/mcp"}}
			return catalogEntry(t, "MCPServer", "merged", map[string]any{
				"servers":  []any{server},
				"settings": map[string]any{"prefixMode": "always", "failureMode": "failOpen"},
				"policies": map[string]any{"authorization": map[string]any{"rules": []any{"true"}}, "localRateLimit": []any{map[string]any{"maxTokens": 1}}},
			})
		}

		applied, err := client.ApplyCatalogResource(t.Context(), &apiv1.ApplyCatalogResourceRequest{Resource: merged(map[string]any{})})
		require.NoError(t, err)
		require.True(t, proto.Equal(merged(map[string]any{}), applied.GetResource()))
		require.Equal(t, []string{"/merged/mcp:alpha", "/other/mcp:beta"}, gateway.ids("mcp.target"), "the server the apply did not list is deleted, in this entry only")
		require.Equal(t, map[string]any{"name": "alpha", "endpoint": "/merged/mcp", "mcp": map[string]any{"host": "http://alpha/mcp"}}, gateway.value("mcp.target", "/merged/mcp:alpha"))
		require.Equal(t, map[string]any{"endpoint": "/merged/mcp", "prefixMode": "always", "failureMode": "failOpen"}, gateway.value("mcp.settings", "/merged/mcp"))

		listed, err := client.ListCatalogResources(t.Context(), &apiv1.ListCatalogResourcesRequest{Kind: "MCPServer"})
		require.NoError(t, err)
		require.Len(t, listed.GetResources(), 2)
		want := merged(map[string]any{"source": "database", "revision": "1"})
		want.Revision = listed.GetResources()[0].GetRevision() // opaque
		require.NotEmpty(t, want.Revision)
		require.True(t, proto.Equal(want, listed.GetResources()[0]))
		require.Equal(t, "other", listed.GetResources()[1].GetName())
		require.NotContains(t, listed.GetResources()[1].GetSpec().GetStructValue().GetFields(), "settings")

		_, err = client.DeleteCatalogResource(t.Context(), &apiv1.DeleteCatalogResourceRequest{Kind: "MCPServer", Name: "merged"})
		require.NoError(t, err)
		require.Equal(t, []string{"/other/mcp:beta"}, gateway.ids("mcp.target"))
		require.Empty(t, gateway.ids("mcp.settings"))
		require.Empty(t, gateway.ids("mcp.policy"))

		_, err = client.DeleteCatalogResource(t.Context(), &apiv1.DeleteCatalogResourceRequest{Kind: "MCPServer", Name: "merged"})
		assertGRPCCode(t, err, codes.NotFound)
	})
}

func TestCatalogResourcesOverGRPC(t *testing.T) {
	t.Run("Given a gateway with a virtual model, when a policy that is a list is applied, listed and deleted over gRPC, assert that the gateway holds what each call says", func(t *testing.T) {
		gateway := newRESTGateway(t)
		gateway.store("llm.virtualModel", "file", map[string]any{"name": "smart"})
		client := newCatalogGRPCClient(t, gateway.service(t))
		value, err := structpb.NewValue([]any{map[string]any{"maxTokens": 1}})
		require.NoError(t, err)
		stored := &apiv1.CatalogResource{Kind: "ModelPolicy", Name: "localRateLimit", Spec: value, Source: "database", Revision: "1"}

		applied, err := client.ApplyCatalogResource(t.Context(), &apiv1.ApplyCatalogResourceRequest{Resource: &apiv1.CatalogResource{Kind: "ModelPolicy", Name: "localRateLimit", Spec: value}})
		require.NoError(t, err)
		require.True(t, proto.Equal(stored, applied.GetResource()))

		all, err := client.ListCatalogResources(t.Context(), &apiv1.ListCatalogResourcesRequest{})
		require.NoError(t, err)
		require.Len(t, all.GetResources(), 2)
		require.Equal(t, "smart", all.GetResources()[0].GetName())
		require.True(t, proto.Equal(stored, all.GetResources()[1]))

		one, err := client.ListCatalogResources(t.Context(), &apiv1.ListCatalogResourcesRequest{Kind: "VirtualModel"})
		require.NoError(t, err)
		require.Len(t, one.GetResources(), 1)

		_, err = client.DeleteCatalogResource(t.Context(), &apiv1.DeleteCatalogResourceRequest{Kind: "ModelPolicy", Name: "localRateLimit"})
		require.NoError(t, err)
		require.Empty(t, gateway.ids("llm.policy"))
	})
}

func TestCatalogWithoutAGatewayURL(t *testing.T) {
	client := newCatalogGRPCClient(t, catalogservice.NewService(nil, &pkgauth.NoopAuthorizer{}))
	for name, call := range map[string]func(context.Context) error{
		"the catalog is listed": func(ctx context.Context) error {
			_, err := client.ListCatalogResources(ctx, &apiv1.ListCatalogResourcesRequest{})
			return err
		},
		"an entry is applied": func(ctx context.Context) error {
			_, err := client.ApplyCatalogResource(ctx, &apiv1.ApplyCatalogResourceRequest{Resource: catalogEntry(t, "Model", "gpt-5", map[string]any{"provider": "openAI"})})
			return err
		},
		"an entry is deleted": func(ctx context.Context) error {
			_, err := client.DeleteCatalogResource(ctx, &apiv1.DeleteCatalogResourceRequest{Kind: "Model", Name: "gpt-5"})
			return err
		},
	} {
		t.Run("Given a controller without a gateway catalog URL, when "+name+" over gRPC, assert that the call fails with FailedPrecondition and names the setting", func(t *testing.T) {
			err := call(t.Context())

			assertGRPCCode(t, err, codes.FailedPrecondition)
			require.Contains(t, status.Convert(err).Message(), "gatewayCatalog.url")
		})
	}
}

func TestCatalogRequestValidation(t *testing.T) {
	apply := func(kind, name string, spec map[string]any) *apiv1.ApplyCatalogResourceRequest {
		return &apiv1.ApplyCatalogResourceRequest{Resource: catalogEntry(t, kind, name, spec)}
	}
	applyResource := func(kind, name string) *apiv1.ApplyCatalogResourceRequest {
		return apply(kind, name, map[string]any{"a": "b"})
	}
	tools := map[string]any{"servers": []any{map[string]any{"name": "weather", "spec": map[string]any{}}}}
	for _, scenario := range []struct {
		name    string
		request proto.Message
		valid   bool
	}{
		{"a model", applyResource("Model", "gpt-5"), true},
		{"a model whose name is a pattern", applyResource("Model", "gpt-*"), true},
		{"no entry", &apiv1.ApplyCatalogResourceRequest{}, false},
		{"a model without a name", applyResource("Model", ""), false},
		{"a model whose name holds a space", applyResource("Model", "gpt 5"), false},
		{"a model whose spec sets another name", apply("Model", "gpt-5", map[string]any{"name": "gpt-4"}), false},
		{"a model delete by pattern", &apiv1.DeleteCatalogResourceRequest{Kind: "Model", Name: "gpt-*"}, true},
		{"a model delete whose name holds a space", &apiv1.DeleteCatalogResourceRequest{Kind: "Model", Name: "gpt 5"}, false},
		{"an MCP server", apply("MCPServer", "tools", tools), true},
		{"an MCP server without servers", applyResource("MCPServer", "tools"), false},
		{"an MCP server without a name", apply("MCPServer", "", tools), false},
		{"an MCP server whose name is a path", apply("MCPServer", "team/tools", tools), false},
		{"an MCP server whose name has 63 letters", apply("MCPServer", strings.Repeat("a", 63), tools), true},
		{"an MCP server whose name has 64 letters", apply("MCPServer", strings.Repeat("a", 64), tools), false},
		{"an MCP server delete by name", &apiv1.DeleteCatalogResourceRequest{Kind: "MCPServer", Name: "tools"}, true},
		{"an MCP server delete whose name is a path", &apiv1.DeleteCatalogResourceRequest{Kind: "MCPServer", Name: "tools/mcp"}, false},
		{"a policy with a name", applyResource("ModelPolicy", "authorization"), true},
		{"a policy without a name", applyResource("ModelPolicy", ""), false},
		{"a policy of one MCP server as an entry of its own", applyResource("MCPServerPolicy", "/tools/mcp:authorization"), false},
		{"a virtual model with a name", applyResource("VirtualModel", "smart"), true},
		{"a virtual model whose name has a space", applyResource("VirtualModel", "smart one"), false},
		{"a virtual model without a name", applyResource("VirtualModel", ""), false},
		{"a key without a name", applyResource("ModelAPIKey", ""), true},
		{"the model catalog without a name", applyResource("ModelCatalog", ""), true},
		{"a second model catalog", applyResource("ModelCatalog", "other"), false},
		{"a gateway kind", applyResource("traffic.route", "x"), false},
		{"an entry without a spec", &apiv1.ApplyCatalogResourceRequest{Resource: &apiv1.CatalogResource{Kind: "ModelProvider", Name: "openai"}}, false},
		{"a list of every kind", &apiv1.ListCatalogResourcesRequest{}, true},
		{"a list of an unknown kind", &apiv1.ListCatalogResourcesRequest{Kind: "ui.policy"}, false},
		{"a delete by kind and name", &apiv1.DeleteCatalogResourceRequest{Kind: "VirtualModel", Name: "smart"}, true},
		{"a delete without a name", &apiv1.DeleteCatalogResourceRequest{Kind: "VirtualModel"}, false},
		{"a delete of one MCP server's policy", &apiv1.DeleteCatalogResourceRequest{Kind: "MCPServerPolicy", Name: "/tools/mcp:authorization"}, false},
	} {
		t.Run("Given a gateway, when a caller sends "+strings.ReplaceAll(scenario.name, "/", " over ")+", assert that only a valid request reaches the gateway", func(t *testing.T) {
			gateway := newRESTGateway(t)
			gateway.store("llm.model", "database", map[string]any{"name": "gpt-*"})
			gateway.store("mcp.target", "database", map[string]any{"name": "weather", "endpoint": "/tools/mcp"})
			gateway.store("llm.virtualModel", "database", map[string]any{"name": "smart"})
			before := gateway.requestCount()
			client := newCatalogGRPCClient(t, gateway.service(t))

			var err error
			switch request := scenario.request.(type) {
			case *apiv1.ListCatalogResourcesRequest:
				_, err = client.ListCatalogResources(t.Context(), request)
			case *apiv1.ApplyCatalogResourceRequest:
				_, err = client.ApplyCatalogResource(t.Context(), request)
			case *apiv1.DeleteCatalogResourceRequest:
				_, err = client.DeleteCatalogResource(t.Context(), request)
			}

			if scenario.valid {
				require.NoError(t, err)
				require.Greater(t, gateway.requestCount(), before)
				return
			}
			assertGRPCCode(t, err, codes.InvalidArgument)
			require.Equal(t, before, gateway.requestCount(), "an invalid request must not reach the gateway")
		})
	}
}

func TestCatalogPoliciesMatchTheirEffect(t *testing.T) {
	session := &testSession{principal: pkgauth.Principal{ID: "visitor"}}
	for _, scenario := range []struct {
		name   string
		method string
		want   pkgauth.AccessMode
		code   codes.Code
	}{
		{"lists catalog resources", apiv1.CatalogService_ListCatalogResources_FullMethodName, pkgauth.AccessRead, codes.OK},
		{"applies a catalog resource", apiv1.CatalogService_ApplyCatalogResource_FullMethodName, pkgauth.AccessUpdate, codes.PermissionDenied},
		{"deletes a catalog resource", apiv1.CatalogService_DeleteCatalogResource_FullMethodName, pkgauth.AccessDelete, codes.PermissionDenied},
	} {
		t.Run("Given a read-only share link, when its holder "+scenario.name+", assert that only reads pass authentication", func(t *testing.T) {
			policies := DefaultMethodPolicies()
			shareStore := &testShareStore{sessionShare: &apiv1.SessionShare{SessionId: testSessionID.String()}, ownerUserID: "owner"}
			ctx := metadata.NewIncomingContext(t.Context(), metadata.Pairs("x-share-token", "token"))

			_, err := authenticate(ctx, scenario.method, &testAuthenticator{session: session}, shareStore, policies, nil, nil)

			require.Equal(t, scenario.want, policies[scenario.method])
			require.Equal(t, scenario.code, status.Code(err), "error: %v", err)
		})
	}
}

func newCatalogGRPCClient(t *testing.T, service *catalogservice.Service) apiv1.CatalogServiceClient {
	t.Helper()
	listener := bufconn.Listen(DefaultMaxMessageSize)
	server, err := New(Config{
		Listener: listener, Authenticator: &authimpl.InsecureAuthenticator{},
		SystemService: testSystemService(), CatalogService: service,
	})
	require.NoError(t, err)
	serverContext, cancelServer := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- server.Start(serverContext) }()
	connection, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return listener.Dial() }))
	require.NoError(t, err)
	t.Cleanup(func() {
		_ = connection.Close()
		cancelServer()
		require.NoError(t, <-done)
	})
	return apiv1.NewCatalogServiceClient(connection)
}

func catalogEntry(t *testing.T, kind, name string, spec map[string]any) *apiv1.CatalogResource {
	t.Helper()
	value, err := structpb.NewValue(spec)
	require.NoError(t, err)
	return &apiv1.CatalogResource{Kind: kind, Name: name, Spec: value}
}

// restGateway serves the gateway's configuration API from memory: it takes each
// id from the value, replaces only what a PUT names, and refuses changes to file
// resources.
type restGateway struct {
	server    *httptest.Server
	mu        sync.Mutex
	resources map[string]map[string]map[string]any // kind -> id -> resource
	requests  int
}

func newRESTGateway(t *testing.T) *restGateway {
	t.Helper()
	gateway := &restGateway{resources: map[string]map[string]map[string]any{}}
	gateway.server = httptest.NewServer(http.HandlerFunc(gateway.serve))
	t.Cleanup(gateway.server.Close)
	return gateway
}

func (g *restGateway) service(t *testing.T) *catalogservice.Service {
	t.Helper()
	client, err := gatewaycatalog.NewClient(g.server.URL, nil, 5*time.Second)
	require.NoError(t, err)
	return catalogservice.NewService(client, &pkgauth.NoopAuthorizer{})
}

func restResourceID(kind string, value map[string]any) string {
	name, _ := value["name"].(string)
	endpoint, _ := value["endpoint"].(string)
	switch kind {
	case "mcp.target":
		return endpoint + ":" + name
	case "mcp.settings":
		return endpoint
	case "llm.apiKey", "modelCatalog":
		return "default"
	}
	return name
}

func (g *restGateway) store(kind, source string, value map[string]any) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.put(kind, source, value)
}

func (g *restGateway) put(kind, source string, value map[string]any) map[string]any {
	return g.putID(kind, restResourceID(kind, value), source, value)
}

func (g *restGateway) putID(kind, id, source string, value any) map[string]any {
	if g.resources[kind] == nil {
		g.resources[kind] = map[string]map[string]any{}
	}
	resource := map[string]any{"kind": kind, "id": id, "value": value, "source": source, "revision": 1}
	g.resources[kind][id] = resource
	return resource
}

func (g *restGateway) ids(kind string) []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.sortedIDs(kind)
}

func (g *restGateway) sortedIDs(kind string) []string {
	ids := make([]string, 0, len(g.resources[kind]))
	for id := range g.resources[kind] {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

func (g *restGateway) value(kind, id string) map[string]any {
	g.mu.Lock()
	defer g.mu.Unlock()
	value, _ := g.resources[kind][id]["value"].(map[string]any)
	return value
}

func (g *restGateway) requestCount() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.requests
}

func (g *restGateway) serve(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.requests++
	// The id is one escaped path segment, so split the path before decoding it.
	segments := strings.Split(strings.TrimPrefix(r.URL.EscapedPath(), "/api/config/resources/"), "/")
	kind := segments[0]
	switch {
	case r.Method == http.MethodGet && len(segments) == 1:
		resources := make([]map[string]any, 0, len(g.resources[kind]))
		for _, id := range g.sortedIDs(kind) {
			resources = append(resources, g.resources[kind][id])
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"resources": resources})
	case r.Method == http.MethodPut && len(segments) == 1:
		var body struct {
			Resources []struct {
				Value map[string]any `json:"value"`
			} `json:"resources"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusUnprocessableEntity)
			return
		}
		for _, resource := range body.Resources {
			if id := restResourceID(kind, resource.Value); g.resources[kind][id]["source"] == "file" {
				http.Error(w, id+" is owned by the config file", http.StatusConflict)
				return
			}
		}
		stored := []any{}
		for _, resource := range body.Resources {
			stored = append(stored, g.put(kind, "database", resource.Value))
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"resources": stored})
	case r.Method == http.MethodPut && len(segments) == 2:
		id, err := url.PathUnescape(segments[1])
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		var body struct {
			Value any `json:"value"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusUnprocessableEntity)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"resources": []any{g.putID(kind, id, "database", body.Value)}})
	case r.Method == http.MethodDelete && len(segments) == 2:
		id, err := url.PathUnescape(segments[1])
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		resource, found := g.resources[kind][id]
		switch {
		case !found:
			http.Error(w, id+" not found", http.StatusNotFound)
		case resource["source"] == "file":
			http.Error(w, id+" is owned by the config file", http.StatusConflict)
		default:
			delete(g.resources[kind], id)
			w.WriteHeader(http.StatusNoContent)
		}
	default:
		http.Error(w, "unknown route "+r.Method+" "+r.URL.EscapedPath(), http.StatusNotFound)
	}
}
