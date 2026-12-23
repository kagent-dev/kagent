package cli_test

import (
	"bytes"
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"

	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
	"github.com/kagent-dev/kagent/go/core/cli"
)

func TestCatalogApply(t *testing.T) {
	t.Run("Given a YAML file with a model, an MCP server and a policy that is a list, when it is applied, assert that the server receives each with the gateway's configuration unchanged", func(t *testing.T) {
		server, endpoint := newCatalogTestServer(t)
		file := writeEntryFile(t, "catalog.yaml", `# shared entries
---
kind: Model
name: gpt-5
spec:
  provider: openAI
  params: {baseUrl: http://host/v1, apiKey: $OPENAI_API_KEY}
---
kind: MCPServer
name: tools
spec:
  servers:
    - name: weather
      spec: {mcp: {host: http://weather.tools.svc/mcp}}
    - name: notes
      spec:
        mcp: {host: http://notes.tools.svc/mcp}
        policies: {backendAuth: {key: {file: /run/catalog-secrets/NOTES_KEY}}}
  settings: {prefixMode: always}
  policies: {authorization: {rules: ["true"]}}
---
kind: ModelPolicy
name: localRateLimit
spec:
  - maxTokens: 1
`)

		out, err := runCatalogCLI(t, endpoint, nil, "catalog", "apply", "-f", file)

		require.NoError(t, err)
		require.Equal(t, "Model \"gpt-5\" applied\nMCPServer \"tools\" applied\nModelPolicy \"localRateLimit\" applied\n", out)
		require.True(t, proto.Equal(&apiv1.Model{Name: "gpt-5", Spec: catalogStruct(t, map[string]any{
			"provider": "openAI", "params": map[string]any{"baseUrl": "http://host/v1", "apiKey": "$OPENAI_API_KEY"},
		})}, server.appliedModel))
		require.True(t, proto.Equal(&apiv1.MCPServer{
			Name: "tools",
			Servers: []*apiv1.MCPServerTarget{
				{Name: "weather", Spec: catalogStruct(t, map[string]any{"mcp": map[string]any{"host": "http://weather.tools.svc/mcp"}})},
				{Name: "notes", Spec: catalogStruct(t, map[string]any{
					"mcp":      map[string]any{"host": "http://notes.tools.svc/mcp"},
					"policies": map[string]any{"backendAuth": map[string]any{"key": map[string]any{"file": "/run/catalog-secrets/NOTES_KEY"}}},
				})},
			},
			Settings: catalogStruct(t, map[string]any{"prefixMode": "always"}),
			Policies: catalogStruct(t, map[string]any{"authorization": map[string]any{"rules": []any{"true"}}}),
		}, server.appliedMCPServer))
		spec, err := structpb.NewValue([]any{map[string]any{"maxTokens": 1}})
		require.NoError(t, err)
		require.True(t, proto.Equal(&apiv1.CatalogResource{Kind: "ModelPolicy", Name: "localRateLimit", Spec: spec}, server.appliedResource))
	})

	t.Run("Given a model in JSON on standard input, when it is applied with JSON output, assert that the applied entry is printed as JSON", func(t *testing.T) {
		_, endpoint := newCatalogTestServer(t)

		out, err := runCatalogCLI(t, endpoint, strings.NewReader(`{"kind":"Model","name":"claude-*","spec":{"provider":"anthropic"}}`), "-o", "json", "catalog", "apply", "-f", "-")

		require.NoError(t, err)
		require.JSONEq(t, `[{"kind":"Model","name":"claude-*","spec":{"provider":"anthropic"}}]`, out)
	})

	t.Run("Given a server that generates a key, when a key is applied without one, assert that its name and the key are printed", func(t *testing.T) {
		server, endpoint := newCatalogTestServer(t)
		server.storedResource = &apiv1.CatalogResource{Kind: "ModelAPIKey", Name: "key-1", Spec: structpb.NewStructValue(catalogStruct(t, map[string]any{"key": "generated"}))}

		out, err := runCatalogCLI(t, endpoint, strings.NewReader(`{"kind":"ModelAPIKey","spec":{"metadata":{"team":"a"}}}`), "catalog", "apply", "-f", "-")

		require.NoError(t, err)
		require.Equal(t, "ModelAPIKey \"key-1\" applied\nkey: generated\n", out)
	})

	const validModel = "kind: Model\nname: gpt-5\nspec: {provider: openAI}\n---\n"
	for _, scenario := range []struct{ name, second, want string }{
		{"a misspelled key", "kind: Model\nname: b\nspce: {}\n", `unknown field "spce"`},
		{"a misspelled key in an MCP server's spec", "kind: MCPServer\nname: b\nspec: {server: []}\n", `unknown field "server"`},
		{"an MCP server whose spec sets a name", "kind: MCPServer\nname: b\nspec: {name: c}\n", "must not set name"},
		{"an unknown kind", "kind: llm.model\nname: b\nspec: {}\n", `unknown catalog kind "llm.model"`},
		{"no spec", "kind: Model\nname: b\n", "has no spec"},
	} {
		t.Run("Given a file whose second entry has "+scenario.name+", when it is applied, assert that the command names the entry and applies neither", func(t *testing.T) {
			server, endpoint := newCatalogTestServer(t)
			file := writeEntryFile(t, "catalog.yaml", validModel+scenario.second)

			_, err := runCatalogCLI(t, endpoint, nil, "catalog", "apply", "-f", file)

			require.ErrorContains(t, err, "decode entry 2")
			require.ErrorContains(t, err, scenario.want)
			require.Nil(t, server.appliedModel)
		})
	}

	t.Run("Given a server that refuses the second of two entries, when they are applied, assert that the first is reported and the gateway's text reaches the user", func(t *testing.T) {
		server, endpoint := newCatalogTestServer(t)
		server.applyErr = status.Error(codes.InvalidArgument, `unknown provider "openAi"`)
		file := writeEntryFile(t, "catalog.yaml", "kind: MCPServer\nname: tools\nspec: {servers: [{name: a, spec: {}}]}\n---\nkind: Model\nname: gpt-5\nspec: {provider: openAi}\n")

		out, err := runCatalogCLI(t, endpoint, nil, "catalog", "apply", "-f", file)

		require.ErrorContains(t, err, `apply catalog Model "gpt-5"`)
		require.ErrorContains(t, err, `unknown provider "openAi"`)
		require.Contains(t, out, "MCPServer \"tools\" applied\n")
	})

	t.Run("Given a file with only comments, when it is applied, assert that the command says it holds no entry", func(t *testing.T) {
		_, endpoint := newCatalogTestServer(t)

		_, err := runCatalogCLI(t, endpoint, strings.NewReader("# nothing\n---\n"), "catalog", "apply", "-f", "-")

		require.ErrorContains(t, err, "no catalog entry")
	})

	t.Run("Given no file flag, when entries are applied, assert that the command asks for the file", func(t *testing.T) {
		_, endpoint := newCatalogTestServer(t)

		_, err := runCatalogCLI(t, endpoint, nil, "catalog", "apply")

		require.ErrorContains(t, err, `required flag(s) "file" not set`)
	})
}

func TestCatalogList(t *testing.T) {
	setup := func(t *testing.T) (*catalogTestServer, string) {
		server, endpoint := newCatalogTestServer(t)
		server.models = []*apiv1.Model{{Name: "gpt-5", Spec: catalogStruct(t, map[string]any{"provider": "openAI"}), Source: "database", Revision: "7"}}
		server.mcpServers = []*apiv1.MCPServer{{Name: "tools", Settings: catalogStruct(t, map[string]any{"prefixMode": "always"}), Servers: []*apiv1.MCPServerTarget{
			{Name: "notes", Spec: catalogStruct(t, map[string]any{}), Source: "database"}, {Name: "weather", Spec: catalogStruct(t, map[string]any{}), Source: "file"},
		}}}
		server.storedResource = &apiv1.CatalogResource{Kind: "VirtualModel", Name: "smart", Spec: structpb.NewStructValue(catalogStruct(t, map[string]any{"routing": "x"})), Source: "database", Revision: "2"}
		return server, endpoint
	}

	t.Run("Given a server with entries of three kinds, when every kind is listed, assert that one table names them all", func(t *testing.T) {
		_, endpoint := setup(t)

		out, err := runCatalogCLI(t, endpoint, nil, "catalog", "list")

		require.NoError(t, err)
		require.Equal(t, [][]string{
			{"KIND", "NAME", "SOURCE", "REVISION"}, {"Model", "gpt-5", "database", "7"},
			{"VirtualModel", "smart", "database", "2"}, {"MCPServer", "tools", "database,file"},
		}, tableRows(out))
	})

	t.Run("Given a server with entries of three kinds, when one kind is listed in lower case, assert that only its entries are printed", func(t *testing.T) {
		_, endpoint := setup(t)

		out, err := runCatalogCLI(t, endpoint, nil, "catalog", "list", "virtualmodel")

		require.NoError(t, err)
		require.Equal(t, [][]string{{"KIND", "NAME", "SOURCE", "REVISION"}, {"VirtualModel", "smart", "database", "2"}}, tableRows(out))
	})

	t.Run("Given a listed MCP server, when its JSON is applied again, assert that the server receives the same servers and settings", func(t *testing.T) {
		server, endpoint := setup(t)
		out, err := runCatalogCLI(t, endpoint, nil, "-o", "json", "catalog", "list", "MCPServer")
		require.NoError(t, err)
		listed := strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(out), "["), "]")

		_, err = runCatalogCLI(t, endpoint, strings.NewReader(listed), "catalog", "apply", "-f", "-")

		require.NoError(t, err)
		require.True(t, proto.Equal(server.mcpServers[0], server.appliedMCPServer))
	})

	t.Run("Given a kind the catalog does not have, when it is listed, assert that the command names the kinds", func(t *testing.T) {
		_, endpoint := setup(t)

		_, err := runCatalogCLI(t, endpoint, nil, "catalog", "list", "Route")

		require.ErrorContains(t, err, "the kinds are Model, VirtualModel, MCPServer")
	})
}

func TestCatalogDelete(t *testing.T) {
	for _, kind := range []string{"Model", "MCPServer", "VirtualModel"} {
		t.Run("Given a server, when a "+kind+" is deleted by kind and name, assert that the server receives both", func(t *testing.T) {
			server, endpoint := newCatalogTestServer(t)

			out, err := runCatalogCLI(t, endpoint, nil, "catalog", "delete", kind, "a")

			require.NoError(t, err)
			require.Equal(t, kind+" \"a\" deleted\n", out)
			require.Equal(t, []string{kind + "/a"}, server.deleted)
		})
	}
}

type catalogTestServer struct {
	apiv1.UnimplementedCatalogServiceServer
	models           []*apiv1.Model
	mcpServers       []*apiv1.MCPServer
	appliedModel     *apiv1.Model
	appliedMCPServer *apiv1.MCPServer
	deleted          []string
	applyErr         error
	storedResource   *apiv1.CatalogResource
	appliedResource  *apiv1.CatalogResource
}

func newCatalogTestServer(t *testing.T) (*catalogTestServer, string) {
	t.Helper()
	s := &catalogTestServer{}
	server := grpc.NewServer()
	healthpb.RegisterHealthServer(server, health.NewServer())
	apiv1.RegisterCatalogServiceServer(server, s)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
	return s, "http://" + listener.Addr().String()
}

func runCatalogCLI(t *testing.T, endpoint string, stdin *strings.Reader, args ...string) (string, error) {
	t.Helper()
	cmd := cli.Root()
	var out, stderr bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&stderr)
	if stdin != nil {
		cmd.SetIn(stdin)
	}
	cmd.SetArgs(append([]string{"--api-url", endpoint, "--user-id", "cli-test"}, args...))
	err := cmd.ExecuteContext(t.Context())
	return out.String(), err
}

func writeEntryFile(t *testing.T, name, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	return path
}

func catalogStruct(t *testing.T, value map[string]any) *structpb.Struct {
	t.Helper()
	result, err := structpb.NewStruct(value)
	require.NoError(t, err)
	return result
}

func tableRows(output string) [][]string {
	var rows [][]string
	for line := range strings.SplitSeq(strings.TrimSpace(output), "\n") {
		rows = append(rows, strings.Fields(line))
	}
	return rows
}

func (s *catalogTestServer) ListModels(context.Context, *apiv1.ListModelsRequest) (*apiv1.ListModelsResponse, error) {
	return &apiv1.ListModelsResponse{Models: s.models}, nil
}

func (s *catalogTestServer) ApplyModel(_ context.Context, request *apiv1.ApplyModelRequest) (*apiv1.ApplyModelResponse, error) {
	if s.applyErr != nil {
		return nil, s.applyErr
	}
	s.appliedModel = request.GetModel()
	return &apiv1.ApplyModelResponse{Model: request.GetModel()}, nil
}

func (s *catalogTestServer) DeleteModel(_ context.Context, request *apiv1.DeleteModelRequest) (*apiv1.DeleteModelResponse, error) {
	s.deleted = append(s.deleted, "Model/"+request.GetName())
	return &apiv1.DeleteModelResponse{}, nil
}

func (s *catalogTestServer) ListMCPServers(context.Context, *apiv1.ListMCPServersRequest) (*apiv1.ListMCPServersResponse, error) {
	return &apiv1.ListMCPServersResponse{McpServers: s.mcpServers}, nil
}

func (s *catalogTestServer) ApplyMCPServer(_ context.Context, request *apiv1.ApplyMCPServerRequest) (*apiv1.ApplyMCPServerResponse, error) {
	s.appliedMCPServer = request.GetMcpServer()
	return &apiv1.ApplyMCPServerResponse{McpServer: request.GetMcpServer()}, nil
}

func (s *catalogTestServer) DeleteMCPServer(_ context.Context, request *apiv1.DeleteMCPServerRequest) (*apiv1.DeleteMCPServerResponse, error) {
	s.deleted = append(s.deleted, "MCPServer/"+request.GetName())
	return &apiv1.DeleteMCPServerResponse{}, nil
}

func (s *catalogTestServer) ListCatalogResources(_ context.Context, request *apiv1.ListCatalogResourcesRequest) (*apiv1.ListCatalogResourcesResponse, error) {
	response := &apiv1.ListCatalogResourcesResponse{}
	if s.storedResource != nil && s.storedResource.GetKind() == request.GetKind() {
		response.Resources = append(response.Resources, s.storedResource)
	}
	return response, nil
}

func (s *catalogTestServer) ApplyCatalogResource(_ context.Context, request *apiv1.ApplyCatalogResourceRequest) (*apiv1.ApplyCatalogResourceResponse, error) {
	s.appliedResource = request.GetResource()
	stored := s.storedResource
	if stored == nil {
		stored = request.GetResource()
	}
	return &apiv1.ApplyCatalogResourceResponse{Resource: stored}, nil
}

func (s *catalogTestServer) DeleteCatalogResource(_ context.Context, request *apiv1.DeleteCatalogResourceRequest) (*apiv1.DeleteCatalogResourceResponse, error) {
	s.deleted = append(s.deleted, request.GetKind()+"/"+request.GetName())
	return &apiv1.DeleteCatalogResourceResponse{}, nil
}
