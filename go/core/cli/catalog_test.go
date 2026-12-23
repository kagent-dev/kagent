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

func TestModelCommands(t *testing.T) {
	t.Run("Given a model file in YAML, when it is applied, assert that the server receives the name and the gateway's spec unchanged", func(t *testing.T) {
		server, endpoint := newCatalogTestServer(t)
		file := writeEntryFile(t, "model.yaml", "name: gpt-5\nspec:\n  provider: openAI\n  params:\n    baseUrl: http://host/v1\n    apiKey: $OPENAI_API_KEY\n")

		out, err := runCatalogCLI(t, endpoint, nil, "model", "apply", "-f", file)

		require.NoError(t, err)
		require.Equal(t, "model \"gpt-5\" applied\n", out)
		require.True(t, proto.Equal(&apiv1.Model{Name: "gpt-5", Spec: catalogStruct(t, map[string]any{
			"provider": "openAI", "params": map[string]any{"baseUrl": "http://host/v1", "apiKey": "$OPENAI_API_KEY"},
		})}, server.appliedModel))
	})

	t.Run("Given a model in JSON on standard input, when it is applied with JSON output, assert that the applied model is printed as JSON", func(t *testing.T) {
		server, endpoint := newCatalogTestServer(t)

		out, err := runCatalogCLI(t, endpoint, strings.NewReader(`{"name":"claude-*","spec":{"provider":"anthropic"}}`), "-o", "json", "model", "apply", "-f", "-")

		require.NoError(t, err)
		require.JSONEq(t, `{"name":"claude-*","spec":{"provider":"anthropic"}}`, out)
		require.Equal(t, "claude-*", server.appliedModel.GetName())
	})

	t.Run("Given a model file with a misspelled key, when it is applied, assert that the command fails before the server is called", func(t *testing.T) {
		server, endpoint := newCatalogTestServer(t)
		file := writeEntryFile(t, "model.yaml", "name: gpt-5\nspce:\n  provider: openAI\n")

		_, err := runCatalogCLI(t, endpoint, nil, "model", "apply", "-f", file)

		require.ErrorContains(t, err, "decode entry")
		require.Nil(t, server.appliedModel)
	})

	t.Run("Given a server with two models, when they are listed, assert that the table names each with its source and revision", func(t *testing.T) {
		server, endpoint := newCatalogTestServer(t)
		server.models = []*apiv1.Model{
			{Name: "claude-*", Spec: catalogStruct(t, map[string]any{"provider": "anthropic"}), Source: "file"},
			{Name: "gpt-5", Spec: catalogStruct(t, map[string]any{"provider": "openAI"}), Source: "database", Revision: "7"},
		}

		out, err := runCatalogCLI(t, endpoint, nil, "model", "list")

		require.NoError(t, err)
		require.Equal(t, [][]string{{"NAME", "SOURCE", "REVISION"}, {"claude-*", "file"}, {"gpt-5", "database", "7"}}, tableRows(out))

		out, err = runCatalogCLI(t, endpoint, nil, "-o", "json", "model", "list")
		require.NoError(t, err)
		require.JSONEq(t, `{"models":[{"name":"claude-*","spec":{"provider":"anthropic"},"source":"file"},{"name":"gpt-5","spec":{"provider":"openAI"},"source":"database","revision":"7"}]}`, out)
	})

	t.Run("Given a server, when a model is deleted by name, assert that the server receives that name", func(t *testing.T) {
		server, endpoint := newCatalogTestServer(t)

		out, err := runCatalogCLI(t, endpoint, nil, "model", "delete", "gpt-5")

		require.NoError(t, err)
		require.Equal(t, "model \"gpt-5\" deleted\n", out)
		require.Equal(t, []string{"gpt-5"}, server.deletedModels)
	})

	t.Run("Given a server whose gateway refuses the model, when it is applied, assert that the gateway's text reaches the user", func(t *testing.T) {
		server, endpoint := newCatalogTestServer(t)
		server.applyErr = status.Error(codes.InvalidArgument, `Failed to apply catalog model "gpt-5": unknown provider "openAi"`)
		file := writeEntryFile(t, "model.yaml", "name: gpt-5\nspec: {provider: openAi}\n")

		_, err := runCatalogCLI(t, endpoint, nil, "model", "apply", "-f", file)

		require.ErrorContains(t, err, `unknown provider "openAi"`)
	})
}

func TestMCPServerCommands(t *testing.T) {
	t.Run("Given an MCP server file in YAML, when it is applied, assert that the server receives the entry, its servers and its settings", func(t *testing.T) {
		server, endpoint := newCatalogTestServer(t)
		file := writeEntryFile(t, "tools.yaml", "name: tools\nservers:\n  - name: weather\n    spec:\n      mcp:\n        host: http://weather.tools.svc/mcp\n  - name: notes\n    spec:\n      mcp: {host: http://notes.tools.svc/mcp}\n      policies: {backendAuth: {key: {file: /run/catalog-secrets/NOTES_KEY}}}\nsettings:\n  prefixMode: always\npolicies:\n  authorization: {rules: [\"true\"]}\n")

		out, err := runCatalogCLI(t, endpoint, nil, "mcpserver", "apply", "-f", file)

		require.NoError(t, err)
		require.Equal(t, "mcpserver \"tools\" applied\n", out)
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
	})

	t.Run("Given a server with two entries, when they are listed, assert that the table names each entry with its servers", func(t *testing.T) {
		server, endpoint := newCatalogTestServer(t)
		server.mcpServers = []*apiv1.MCPServer{
			{Name: "github", Servers: []*apiv1.MCPServerTarget{{Name: "github", Source: "file"}}},
			{Name: "tools", Servers: []*apiv1.MCPServerTarget{{Name: "notes", Source: "database"}, {Name: "weather", Source: "database"}}},
		}

		out, err := runCatalogCLI(t, endpoint, nil, "mcpserver", "list")

		require.NoError(t, err)
		require.Equal(t, [][]string{{"NAME", "SERVERS", "SOURCE"}, {"github", "github", "file"}, {"tools", "notes,weather", "database"}}, tableRows(out))
	})

	t.Run("Given a server, when an MCP server is deleted by name with JSON output, assert that the server receives that name", func(t *testing.T) {
		server, endpoint := newCatalogTestServer(t)

		out, err := runCatalogCLI(t, endpoint, nil, "-o", "json", "mcpserver", "delete", "tools")

		require.NoError(t, err)
		require.JSONEq(t, `{"name":"tools","status":"deleted"}`, out)
		require.Equal(t, []string{"tools"}, server.deletedMCPServers)
	})

	t.Run("Given no file flag, when an MCP server is applied, assert that the command asks for the file", func(t *testing.T) {
		_, endpoint := newCatalogTestServer(t)

		_, err := runCatalogCLI(t, endpoint, nil, "mcpserver", "apply")

		require.ErrorContains(t, err, `required flag(s) "file" not set`)
	})
}

func TestCatalogCommands(t *testing.T) {
	t.Run("Given a policy file whose value is a list, when it is applied, assert that the server receives the kind, the id and the list", func(t *testing.T) {
		server, endpoint := newCatalogTestServer(t)
		file := writeEntryFile(t, "policy.yaml", "kind: llm.policy\nid: localRateLimit\nvalue:\n  - maxTokens: 1\n")

		out, err := runCatalogCLI(t, endpoint, nil, "catalog", "apply", "-f", file)

		require.NoError(t, err)
		require.Equal(t, "llm.policy \"localRateLimit\" applied\n", out)
		value, err := structpb.NewValue([]any{map[string]any{"maxTokens": 1}})
		require.NoError(t, err)
		require.True(t, proto.Equal(&apiv1.CatalogResource{Kind: "llm.policy", Id: "localRateLimit", Value: value}, server.appliedResource))
	})

	t.Run("Given a server that generates a key, when a key is applied without one, assert that the id and the key are printed", func(t *testing.T) {
		server, endpoint := newCatalogTestServer(t)
		server.storedResource = &apiv1.CatalogResource{Kind: "llm.apiKey", Id: "key-1", Value: structpb.NewStructValue(catalogStruct(t, map[string]any{"key": "generated"}))}

		out, err := runCatalogCLI(t, endpoint, strings.NewReader(`{"kind":"llm.apiKey","value":{"metadata":{"team":"a"}}}`), "catalog", "apply", "-f", "-")

		require.NoError(t, err)
		require.Equal(t, "llm.apiKey \"key-1\" applied\nkey: generated\n", out)
	})

	t.Run("Given a server with a virtual model, when that kind is listed, assert that the server receives the kind and the table names the resource", func(t *testing.T) {
		server, endpoint := newCatalogTestServer(t)
		server.storedResource = &apiv1.CatalogResource{Kind: "llm.virtualModel", Id: "smart", Source: "database", Revision: "2"}

		out, err := runCatalogCLI(t, endpoint, nil, "catalog", "list", "llm.virtualModel")

		require.NoError(t, err)
		require.Equal(t, "llm.virtualModel", server.listedKind)
		require.Equal(t, [][]string{{"KIND", "ID", "SOURCE", "REVISION"}, {"llm.virtualModel", "smart", "database", "2"}}, tableRows(out))
	})

	t.Run("Given a server, when a resource is deleted by kind and id, assert that the server receives both", func(t *testing.T) {
		server, endpoint := newCatalogTestServer(t)

		out, err := runCatalogCLI(t, endpoint, nil, "catalog", "delete", "llm.virtualModel", "smart")

		require.NoError(t, err)
		require.Equal(t, "llm.virtualModel \"smart\" deleted\n", out)
		require.Equal(t, []string{"llm.virtualModel/smart"}, server.deletedResources)
	})
}

type catalogTestServer struct {
	apiv1.UnimplementedCatalogServiceServer
	models            []*apiv1.Model
	mcpServers        []*apiv1.MCPServer
	appliedModel      *apiv1.Model
	appliedMCPServer  *apiv1.MCPServer
	deletedModels     []string
	deletedMCPServers []string
	applyErr          error
	storedResource    *apiv1.CatalogResource
	appliedResource   *apiv1.CatalogResource
	listedKind        string
	deletedResources  []string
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
	s.deletedModels = append(s.deletedModels, request.GetName())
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
	s.deletedMCPServers = append(s.deletedMCPServers, request.GetName())
	return &apiv1.DeleteMCPServerResponse{}, nil
}

func (s *catalogTestServer) ListCatalogResources(_ context.Context, request *apiv1.ListCatalogResourcesRequest) (*apiv1.ListCatalogResourcesResponse, error) {
	s.listedKind = request.GetKind()
	return &apiv1.ListCatalogResourcesResponse{Resources: []*apiv1.CatalogResource{s.storedResource}}, nil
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
	s.deletedResources = append(s.deletedResources, request.GetKind()+"/"+request.GetId())
	return &apiv1.DeleteCatalogResourceResponse{}, nil
}
