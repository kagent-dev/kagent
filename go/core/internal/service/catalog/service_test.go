package gatewaycatalog_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	catalog "github.com/kagent-dev/kagent/go/core/internal/gatewaycatalog"
	authimpl "github.com/kagent-dev/kagent/go/core/internal/httpserver/auth"
	"github.com/kagent-dev/kagent/go/core/internal/service/catalog"
	"github.com/kagent-dev/kagent/go/core/internal/service/serviceerrors"
	pkgauth "github.com/kagent-dev/kagent/go/core/pkg/auth"
)

func TestModelsPassThroughToTheGateway(t *testing.T) {
	t.Run("Given a gateway with a file model and a database model, when models are listed, assert that both are returned as the gateway holds them", func(t *testing.T) {
		fixture := newFixture(t)
		fixture.gateway.store(catalog.KindModel, "database", map[string]any{"name": "gpt-5", "provider": "openAI", "params": map[string]any{"apiKey": "$OPENAI_API_KEY"}})
		fixture.gateway.store(catalog.KindModel, "file", map[string]any{"name": "claude-*", "provider": "anthropic"})

		models, err := fixture.service.ListModels(fixture.ctx)

		require.NoError(t, err)
		require.Equal(t, []catalog.Model{
			{Name: "claude-*", Spec: map[string]any{"provider": "anthropic"}, Source: "file", Revision: "1"},
			{Name: "gpt-5", Spec: map[string]any{"provider": "openAI", "params": map[string]any{"apiKey": "$OPENAI_API_KEY"}}, Source: "database", Revision: "1"},
		}, models)
	})

	t.Run("Given a gateway with one model, when another model is applied, assert that the gateway stores the spec under the model's name beside the first", func(t *testing.T) {
		fixture := newFixture(t)
		fixture.gateway.store(catalog.KindModel, "database", map[string]any{"name": "gpt-5", "provider": "openAI"})

		err := fixture.service.ApplyModel(fixture.ctx, catalog.Model{Name: "claude-catalog", Spec: map[string]any{"provider": "anthropic", "params": map[string]any{"baseUrl": "http://host/v1"}}})

		require.NoError(t, err)
		require.Equal(t, map[string]map[string]any{
			"gpt-5":          {"name": "gpt-5", "provider": "openAI"},
			"claude-catalog": {"name": "claude-catalog", "provider": "anthropic", "params": map[string]any{"baseUrl": "http://host/v1"}},
		}, fixture.gateway.values(catalog.KindModel))
	})

	t.Run("Given a gateway with two models, when one is deleted, assert that only that model is gone", func(t *testing.T) {
		fixture := newFixture(t)
		fixture.gateway.store(catalog.KindModel, "database", map[string]any{"name": "gpt-5"})
		fixture.gateway.store(catalog.KindModel, "database", map[string]any{"name": "gpt-5-mini"})

		err := fixture.service.DeleteModel(fixture.ctx, "gpt-5")

		require.NoError(t, err)
		require.Equal(t, []string{"gpt-5-mini"}, fixture.gateway.ids(catalog.KindModel))
	})
}

func TestApplyMCPServerReplacesTheEntry(t *testing.T) {
	t.Run("Given an entry with two servers and settings beside another entry, when the entry is applied with one kept server, one new server and no settings, assert that exactly the listed servers remain and the other entry is untouched", func(t *testing.T) {
		fixture := newFixture(t)
		fixture.gateway.store(catalog.KindMCPTarget, "database", map[string]any{"name": "weather", "endpoint": "/tools/mcp", "mcp": map[string]any{"host": "http://old-weather/mcp"}})
		fixture.gateway.store(catalog.KindMCPTarget, "database", map[string]any{"name": "notes", "endpoint": "/tools/mcp"})
		fixture.gateway.store(catalog.KindMCPSettings, "database", map[string]any{"endpoint": "/tools/mcp", "prefixMode": "always"})
		fixture.gateway.store(catalog.KindMCPTarget, "database", map[string]any{"name": "notes", "endpoint": "/github/mcp"})
		fixture.gateway.store(catalog.KindMCPSettings, "database", map[string]any{"endpoint": "/github/mcp", "prefixMode": "never"})

		err := fixture.service.ApplyMCPServer(fixture.ctx, catalog.MCPServer{Name: "tools", Servers: []catalog.MCPTarget{
			{Name: "weather", Spec: map[string]any{"mcp": map[string]any{"host": "http://weather/mcp"}}},
			{Name: "search", Spec: map[string]any{"mcp": map[string]any{"host": "http://search/mcp"}}},
		}})

		require.NoError(t, err)
		require.Equal(t, map[string]map[string]any{
			"/tools/mcp:weather": {"name": "weather", "endpoint": "/tools/mcp", "mcp": map[string]any{"host": "http://weather/mcp"}},
			"/tools/mcp:search":  {"name": "search", "endpoint": "/tools/mcp", "mcp": map[string]any{"host": "http://search/mcp"}},
			"/github/mcp:notes":  {"name": "notes", "endpoint": "/github/mcp"},
		}, fixture.gateway.values(catalog.KindMCPTarget))
		require.Equal(t, []string{"/github/mcp"}, fixture.gateway.ids(catalog.KindMCPSettings), "settings the apply does not carry are removed, for this entry only")
		require.Less(t, fixture.gateway.callIndex("PUT mcp.target"), fixture.gateway.callIndex("DELETE mcp.target /tools/mcp:notes"),
			"the gateway drops an entry with its last server, so servers are written before any is deleted")
	})

	t.Run("Given a gateway without the entry, when the entry is applied with settings, assert that its server and its settings are stored under the entry's endpoint", func(t *testing.T) {
		fixture := newFixture(t)

		err := fixture.service.ApplyMCPServer(fixture.ctx, catalog.MCPServer{
			Name:     "merged",
			Servers:  []catalog.MCPTarget{{Name: "alpha", Spec: map[string]any{"mcp": map[string]any{"host": "http://alpha/mcp"}}}},
			Settings: map[string]any{"prefixMode": "always", "failureMode": "failOpen"},
		})

		require.NoError(t, err)
		require.Equal(t, []string{"/merged/mcp:alpha"}, fixture.gateway.ids(catalog.KindMCPTarget))
		require.Equal(t, map[string]map[string]any{
			"/merged/mcp": {"endpoint": "/merged/mcp", "prefixMode": "always", "failureMode": "failOpen"},
		}, fixture.gateway.values(catalog.KindMCPSettings))
		require.Less(t, fixture.gateway.callIndex("PUT mcp.target"), fixture.gateway.callIndex("PUT mcp.settings"),
			"the gateway does not serve settings without a server")
	})

	t.Run("Given an entry with two policies beside other policies, when the entry is applied with one of them changed, assert that the other is deleted and no server is written before the new rule", func(t *testing.T) {
		fixture := newFixture(t)
		fixture.gateway.store(catalog.KindMCPTarget, "database", map[string]any{"name": "weather", "endpoint": "/tools/mcp"})
		fixture.gateway.storeID(catalog.KindMCPPolicy, "/tools/mcp:authorization", "database", map[string]any{"rules": []any{"false"}})
		fixture.gateway.storeID(catalog.KindMCPPolicy, "/tools/mcp:localRateLimit", "database", []any{})
		fixture.gateway.storeID(catalog.KindMCPPolicy, "/github/mcp:localRateLimit", "database", []any{})
		fixture.gateway.storeID(catalog.KindMCPPolicy, "localRateLimit", "database", []any{})

		err := fixture.service.ApplyMCPServer(fixture.ctx, catalog.MCPServer{Name: "tools",
			Servers:  []catalog.MCPTarget{{Name: "search"}},
			Policies: map[string]any{"authorization": map[string]any{"rules": []any{"true"}}},
		})

		require.NoError(t, err)
		require.Equal(t, []string{"/github/mcp:localRateLimit", "/tools/mcp:authorization", "localRateLimit"}, fixture.gateway.ids(catalog.KindMCPPolicy))
		require.Equal(t, map[string]any{"rules": []any{"true"}}, fixture.gateway.values(catalog.KindMCPPolicy)["/tools/mcp:authorization"])
		require.Less(t, fixture.gateway.callIndex("PUT mcp.policy /tools/mcp:authorization"), fixture.gateway.callIndex("PUT mcp.target"))
		require.Less(t, fixture.gateway.callIndex("DELETE mcp.target /tools/mcp:weather"), fixture.gateway.callIndex("DELETE mcp.policy /tools/mcp:localRateLimit"),
			"a server the apply removes stays under its old rules until it is gone")
	})

	t.Run("Given an entry with a server the gateway's file owns, when the entry is applied without it, assert that the gateway's refusal reaches the caller", func(t *testing.T) {
		fixture := newFixture(t)
		fixture.gateway.store(catalog.KindMCPTarget, "file", map[string]any{"name": "builtin", "endpoint": "/tools/mcp"})

		err := fixture.service.ApplyMCPServer(fixture.ctx, catalog.MCPServer{Name: "tools", Servers: []catalog.MCPTarget{{Name: "weather", Spec: map[string]any{}}}})

		require.Equal(t, serviceerrors.CodeFailedPrecondition, serviceerrors.CodeOf(err))
		require.Contains(t, serviceerrors.MessageOf(err), "/tools/mcp:builtin is owned by the config file")
	})
}

func TestDeleteMCPServerRemovesTheEntry(t *testing.T) {
	t.Run("Given two entries with settings and policies, when one is deleted, assert that its servers, settings and policies are gone and the other entry is untouched", func(t *testing.T) {
		fixture := newFixture(t)
		for _, endpoint := range []string{"/tools/mcp", "/github/mcp"} {
			fixture.gateway.store(catalog.KindMCPTarget, "database", map[string]any{"name": "a", "endpoint": endpoint})
			fixture.gateway.store(catalog.KindMCPTarget, "database", map[string]any{"name": "b", "endpoint": endpoint})
			fixture.gateway.store(catalog.KindMCPSettings, "database", map[string]any{"endpoint": endpoint, "prefixMode": "always"})
			fixture.gateway.storeID(catalog.KindMCPPolicy, endpoint+":authorization", "database", map[string]any{})
		}

		err := fixture.service.DeleteMCPServer(fixture.ctx, "tools")

		require.NoError(t, err)
		require.Equal(t, []string{"/github/mcp:a", "/github/mcp:b"}, fixture.gateway.ids(catalog.KindMCPTarget))
		require.Equal(t, []string{"/github/mcp"}, fixture.gateway.ids(catalog.KindMCPSettings))
		require.Equal(t, []string{"/github/mcp:authorization"}, fixture.gateway.ids(catalog.KindMCPPolicy))
		require.Less(t, fixture.gateway.callIndex("DELETE mcp.target /tools/mcp:b"), fixture.gateway.callIndex("DELETE mcp.policy"),
			"a server is never served without the rules that limit it")
	})

	t.Run("Given an entry without settings, when it is deleted, assert that the missing settings are not an error", func(t *testing.T) {
		fixture := newFixture(t)
		fixture.gateway.store(catalog.KindMCPTarget, "database", map[string]any{"name": "weather", "endpoint": "/tools/mcp"})

		err := fixture.service.DeleteMCPServer(fixture.ctx, "tools")

		require.NoError(t, err)
		require.Empty(t, fixture.gateway.ids(catalog.KindMCPTarget))
	})

	t.Run("Given a gateway with another entry only, when a missing entry is deleted, assert that the caller is told it was not found", func(t *testing.T) {
		fixture := newFixture(t)
		fixture.gateway.store(catalog.KindMCPTarget, "database", map[string]any{"name": "weather", "endpoint": "/tools/mcp"})

		err := fixture.service.DeleteMCPServer(fixture.ctx, "github")

		require.Equal(t, serviceerrors.CodeNotFound, serviceerrors.CodeOf(err))
		require.Equal(t, []string{"/tools/mcp:weather"}, fixture.gateway.ids(catalog.KindMCPTarget))
	})
}

func TestListMCPServersGroupsTargetsIntoEntries(t *testing.T) {
	t.Run("Given targets at two entries and settings for one, when MCP servers are listed, assert that each entry carries its own servers and settings", func(t *testing.T) {
		fixture := newFixture(t)
		fixture.gateway.store(catalog.KindMCPTarget, "database", map[string]any{"name": "weather", "endpoint": "/tools/mcp", "mcp": map[string]any{"host": "http://weather/mcp"}})
		fixture.gateway.store(catalog.KindMCPTarget, "file", map[string]any{"name": "github", "endpoint": "/github/mcp"})
		fixture.gateway.store(catalog.KindMCPSettings, "database", map[string]any{"endpoint": "/tools/mcp", "prefixMode": "always"})

		servers, err := fixture.service.ListMCPServers(fixture.ctx)

		require.NoError(t, err)
		require.Equal(t, []catalog.MCPServer{
			{Name: "github", Servers: []catalog.MCPTarget{{Name: "github", Spec: map[string]any{}, Source: "file", Revision: "1"}}},
			{Name: "tools", Settings: map[string]any{"prefixMode": "always"}, Servers: []catalog.MCPTarget{
				{Name: "weather", Spec: map[string]any{"mcp": map[string]any{"host": "http://weather/mcp"}}, Source: "database", Revision: "1"},
			}},
		}, servers)
	})
}

func TestEntriesPassThroughToTheGateway(t *testing.T) {
	t.Run("Given resources of several kinds, when every kind is listed, assert that each is named by its catalog kind and models and single servers' policies are left out", func(t *testing.T) {
		fixture := newFixture(t)
		fixture.gateway.store(catalog.KindModel, "database", map[string]any{"name": "gpt-5"})
		fixture.gateway.store(catalog.KindVirtualModel, "database", map[string]any{"name": "smart", "routing": "x"})
		fixture.gateway.storeID(catalog.KindModelPolicy, "localRateLimit", "file", []any{map[string]any{"maxTokens": 1.0}})
		fixture.gateway.storeID(catalog.KindMCPPolicy, "authorization", "database", map[string]any{})
		fixture.gateway.storeID(catalog.KindMCPPolicy, "/tools/mcp:authorization", "database", map[string]any{})

		entries, err := fixture.service.ListEntries(fixture.ctx, "")

		require.NoError(t, err)
		require.Equal(t, []catalog.Entry{
			{Kind: "VirtualModel", Name: "smart", Spec: map[string]any{"routing": "x"}, Source: "database", Revision: "1"},
			{Kind: "ModelPolicy", Name: "localRateLimit", Spec: []any{map[string]any{"maxTokens": 1.0}}, Source: "file", Revision: "1"},
			{Kind: "MCPServerPolicy", Name: "authorization", Spec: map[string]any{}, Source: "database", Revision: "1"},
		}, entries)
	})

	spec := map[string]any{"a": "b"}
	for _, scenario := range []struct {
		name        string
		entry       catalog.Entry
		gatewayKind string
		wantID      string
		wantValue   map[string]any
	}{
		{"a policy", catalog.Entry{Kind: "ModelPolicy", Name: "authorization", Spec: spec}, catalog.KindModelPolicy, "authorization", spec},
		{"a policy for every MCP server", catalog.Entry{Kind: "MCPServerPolicy", Name: "authorization", Spec: spec}, catalog.KindMCPPolicy, "authorization", spec},
		{"a virtual model", catalog.Entry{Kind: "VirtualModel", Name: "smart", Spec: spec}, catalog.KindVirtualModel, "smart", map[string]any{"name": "smart", "a": "b"}},
		{"a provider", catalog.Entry{Kind: "ModelProvider", Name: "openai", Spec: spec}, catalog.KindProvider, "openai", map[string]any{"name": "openai", "a": "b"}},
		{"a new key", catalog.Entry{Kind: "ModelAPIKey", Spec: spec}, catalog.KindAPIKey, "generated-id", spec},
		{"an existing key", catalog.Entry{Kind: "ModelAPIKey", Name: "key-1", Spec: spec}, catalog.KindAPIKey, "key-1", spec},
		{"the model catalog", catalog.Entry{Kind: "ModelCatalog", Name: "default", Spec: spec}, catalog.KindModelCatalog, "default", spec},
	} {
		t.Run("Given a gateway, when "+scenario.name+" is applied, assert that the gateway stores it in its own form and the caller gets the entry back", func(t *testing.T) {
			fixture := newFixture(t)

			stored, err := fixture.service.ApplyEntry(fixture.ctx, scenario.entry)

			require.NoError(t, err)
			require.Equal(t, map[string]map[string]any{scenario.wantID: scenario.wantValue}, fixture.gateway.values(scenario.gatewayKind))
			require.Equal(t, &catalog.Entry{Kind: scenario.entry.Kind, Name: scenario.wantID, Spec: spec, Source: "database", Revision: "1"}, stored)
		})
	}

	for _, scenario := range []struct {
		name  string
		entry catalog.Entry
	}{
		{"a virtual model whose spec sets a name", catalog.Entry{Kind: "VirtualModel", Name: "smart", Spec: map[string]any{"name": "other"}}},
		{"a provider whose spec is a list", catalog.Entry{Kind: "ModelProvider", Name: "openai", Spec: []any{}}},
		{"a gateway kind", catalog.Entry{Kind: "traffic.route", Name: "x", Spec: spec}},
	} {
		t.Run("Given a gateway, when "+scenario.name+" is applied, assert that it is refused before the gateway is called", func(t *testing.T) {
			fixture := newFixture(t)

			_, err := fixture.service.ApplyEntry(fixture.ctx, scenario.entry)

			require.Equal(t, serviceerrors.CodeInvalidArgument, serviceerrors.CodeOf(err))
			require.Empty(t, fixture.gateway.calls)
		})
	}
}

func TestGatewayFailuresMapToServiceErrors(t *testing.T) {
	for _, scenario := range []struct {
		name    string
		failure error
		code    serviceerrors.Code
		message string
	}{
		{name: "rejects the entry as invalid", failure: &catalog.Error{StatusCode: http.StatusUnprocessableEntity, Message: `unknown provider "openAi"`}, code: serviceerrors.CodeInvalidArgument, message: `Failed to apply catalog model "gpt-5": unknown provider "openAi"`},
		{name: "reports a clash with a file-owned entry", failure: &catalog.Error{StatusCode: http.StatusConflict, Message: "gpt-5 is owned by the config file"}, code: serviceerrors.CodeFailedPrecondition, message: `Failed to apply catalog model "gpt-5": gpt-5 is owned by the config file`},
		{name: "fails internally", failure: &catalog.Error{StatusCode: http.StatusInternalServerError, Message: "database is down"}, code: serviceerrors.CodeUnavailable, message: `Failed to apply catalog model "gpt-5": database is down`},
		{name: "cannot be reached", failure: errors.New("dial tcp: connection refused"), code: serviceerrors.CodeUnavailable, message: `Failed to apply catalog model "gpt-5": the gateway could not be reached`},
	} {
		t.Run("Given a gateway that "+scenario.name+", when a model is applied, assert that the caller gets the matching code and the gateway's text", func(t *testing.T) {
			fixture := newFixture(t)
			fixture.gateway.putFailure = fmt.Errorf("failed to apply gateway llm.model resources: %w", scenario.failure)

			err := fixture.service.ApplyModel(fixture.ctx, catalog.Model{Name: "gpt-5", Spec: map[string]any{"provider": "openAi"}})

			require.Equal(t, scenario.code, serviceerrors.CodeOf(err))
			require.Equal(t, scenario.message, serviceerrors.MessageOf(err))
			require.ErrorIs(t, err, scenario.failure)
		})
	}

	t.Run("Given a gateway without the model, when the model is deleted, assert that the caller is told it was not found", func(t *testing.T) {
		fixture := newFixture(t)

		err := fixture.service.DeleteModel(fixture.ctx, "gpt-5")

		require.Equal(t, serviceerrors.CodeNotFound, serviceerrors.CodeOf(err))
	})
}

func TestCatalogRequiresAGatewayAndAnAuthorizedCaller(t *testing.T) {
	type operation struct {
		name string
		call func(context.Context, *gatewaycatalog.Service) error
	}
	operations := []operation{
		{"models are listed", func(ctx context.Context, s *gatewaycatalog.Service) error { _, err := s.ListModels(ctx); return err }},
		{"a model is applied", func(ctx context.Context, s *gatewaycatalog.Service) error {
			return s.ApplyModel(ctx, catalog.Model{Name: "gpt-5", Spec: map[string]any{"provider": "openAI"}})
		}},
		{"a model is deleted", func(ctx context.Context, s *gatewaycatalog.Service) error { return s.DeleteModel(ctx, "gpt-5") }},
		{"MCP servers are listed", func(ctx context.Context, s *gatewaycatalog.Service) error {
			_, err := s.ListMCPServers(ctx)
			return err
		}},
		{"an MCP server is applied", func(ctx context.Context, s *gatewaycatalog.Service) error {
			return s.ApplyMCPServer(ctx, catalog.MCPServer{Name: "tools", Servers: []catalog.MCPTarget{{Name: "weather"}}})
		}},
		{"an MCP server is deleted", func(ctx context.Context, s *gatewaycatalog.Service) error { return s.DeleteMCPServer(ctx, "tools") }},
		{"other entries are listed", func(ctx context.Context, s *gatewaycatalog.Service) error {
			_, err := s.ListEntries(ctx, "")
			return err
		}},
		{"another entry is applied", func(ctx context.Context, s *gatewaycatalog.Service) error {
			_, err := s.ApplyEntry(ctx, catalog.Entry{Kind: "ModelProvider", Name: "openai", Spec: map[string]any{}})
			return err
		}},
		{"another entry is deleted", func(ctx context.Context, s *gatewaycatalog.Service) error {
			return s.DeleteEntry(ctx, "ModelPolicy", "authorization")
		}},
	}
	for _, operation := range operations {
		t.Run("Given a controller without a gateway catalog URL, when "+operation.name+", assert that the call fails as a precondition naming the setting", func(t *testing.T) {
			fixture := newFixture(t)
			service := gatewaycatalog.NewService(nil, &pkgauth.NoopAuthorizer{})

			err := operation.call(fixture.ctx, service)

			require.Equal(t, serviceerrors.CodeFailedPrecondition, serviceerrors.CodeOf(err))
			require.Contains(t, serviceerrors.MessageOf(err), "gatewayCatalog.url")
		})

		t.Run("Given a caller the authorizer denies, when "+operation.name+", assert that the gateway is not called", func(t *testing.T) {
			fixture := newFixture(t)
			fixture.gateway.store(catalog.KindModel, "database", map[string]any{"name": "gpt-5"})
			fixture.gateway.store(catalog.KindMCPTarget, "database", map[string]any{"name": "weather", "endpoint": "/tools/mcp"})
			fixture.gateway.storeID(catalog.KindModelPolicy, "authorization", "database", map[string]any{})
			fixture.gateway.calls = nil
			service := gatewaycatalog.NewService(fixture.gateway, denyAuthorizer{})

			err := operation.call(fixture.ctx, service)

			require.Equal(t, serviceerrors.CodePermissionDenied, serviceerrors.CodeOf(err))
			require.Empty(t, fixture.gateway.calls)
		})

		t.Run("Given a configured gateway and an authorized caller, when "+operation.name+", assert that the call reaches the gateway", func(t *testing.T) {
			fixture := newFixture(t)
			fixture.gateway.store(catalog.KindModel, "database", map[string]any{"name": "gpt-5"})
			fixture.gateway.store(catalog.KindMCPTarget, "database", map[string]any{"name": "weather", "endpoint": "/tools/mcp"})
			fixture.gateway.storeID(catalog.KindModelPolicy, "authorization", "database", map[string]any{})
			fixture.gateway.calls = nil

			err := operation.call(fixture.ctx, fixture.service)

			require.NoError(t, err)
			require.NotEmpty(t, fixture.gateway.calls)
		})
	}

	t.Run("Given a request without an authenticated caller, when models are listed, assert that the call is unauthenticated", func(t *testing.T) {
		fixture := newFixture(t)

		_, err := fixture.service.ListModels(t.Context())

		require.Equal(t, serviceerrors.CodeUnauthenticated, serviceerrors.CodeOf(err))
		require.Empty(t, fixture.gateway.calls)
	})
}

type fixture struct {
	ctx     context.Context
	gateway *fakeGateway
	service *gatewaycatalog.Service
}

func newFixture(t *testing.T) fixture {
	t.Helper()
	gateway := &fakeGateway{resources: map[string]map[string]catalog.Resource{}}
	return fixture{
		ctx:     pkgauth.AuthSessionTo(t.Context(), &authimpl.SimpleSession{P: pkgauth.Principal{ID: "platform-admin"}}),
		gateway: gateway,
		service: gatewaycatalog.NewService(gateway, &pkgauth.NoopAuthorizer{}),
	}
}

type denyAuthorizer struct{}

func (denyAuthorizer) Check(context.Context, pkgauth.Principal, pkgauth.Verb, pkgauth.Resource) error {
	return errors.New("denied")
}

// fakeGateway keeps resources as the gateway does: it takes each id from the
// value, replaces only what a put names, and refuses changes to file resources.
type fakeGateway struct {
	resources  map[string]map[string]catalog.Resource
	calls      []string
	putFailure error
}

var _ gatewaycatalog.Gateway = (*fakeGateway)(nil)

func resourceID(kind string, value map[string]any) string {
	name, _ := value["name"].(string)
	endpoint, _ := value["endpoint"].(string)
	switch kind {
	case catalog.KindMCPTarget:
		return endpoint + ":" + name
	case catalog.KindMCPSettings:
		return endpoint
	case catalog.KindAPIKey:
		return "generated-id"
	case catalog.KindModelCatalog:
		return "default"
	}
	return name
}

func (g *fakeGateway) store(kind, source string, value map[string]any) {
	g.storeID(kind, resourceID(kind, value), source, value)
}

func (g *fakeGateway) storeID(kind, id, source string, value any) catalog.Resource {
	if g.resources[kind] == nil {
		g.resources[kind] = map[string]catalog.Resource{}
	}
	resource := catalog.Resource{Kind: kind, ID: id, Value: value, Source: source, Revision: "1"}
	g.resources[kind][id] = resource
	return resource
}

func (g *fakeGateway) ids(kind string) []string {
	return slices.Sorted(maps.Keys(g.resources[kind]))
}

func (g *fakeGateway) values(kind string) map[string]map[string]any {
	values := map[string]map[string]any{}
	for id, resource := range g.resources[kind] {
		values[id], _ = resource.Value.(map[string]any)
	}
	return values
}

// callIndex is the position of the first call with the given prefix, or -1.
func (g *fakeGateway) callIndex(prefix string) int {
	return slices.IndexFunc(g.calls, func(call string) bool { return strings.HasPrefix(call, prefix) })
}

func (g *fakeGateway) List(_ context.Context, kind string) ([]catalog.Resource, error) {
	g.calls = append(g.calls, "GET "+kind)
	var resources []catalog.Resource
	for _, id := range g.ids(kind) {
		resources = append(resources, g.resources[kind][id])
	}
	return resources, nil
}

func (g *fakeGateway) Put(_ context.Context, kind string, values []any) ([]catalog.Resource, error) {
	g.calls = append(g.calls, "PUT "+kind)
	if g.putFailure != nil {
		return nil, g.putFailure
	}
	for _, value := range values {
		id := resourceID(kind, value.(map[string]any))
		if g.resources[kind][id].Source == "file" {
			return nil, &catalog.Error{StatusCode: http.StatusConflict, Message: id + " is owned by the config file"}
		}
	}
	var stored []catalog.Resource
	for _, value := range values {
		stored = append(stored, g.storeID(kind, resourceID(kind, value.(map[string]any)), "database", value))
	}
	return stored, nil
}

func (g *fakeGateway) PutID(_ context.Context, kind, id string, value any) ([]catalog.Resource, error) {
	g.calls = append(g.calls, "PUT "+kind+" "+id)
	return []catalog.Resource{g.storeID(kind, id, "database", value)}, nil
}

func (g *fakeGateway) Delete(_ context.Context, kind, id string) error {
	g.calls = append(g.calls, "DELETE "+kind+" "+id)
	resource, found := g.resources[kind][id]
	if !found {
		return &catalog.Error{StatusCode: http.StatusNotFound, Message: id + " not found"}
	}
	if resource.Source == "file" {
		return &catalog.Error{StatusCode: http.StatusConflict, Message: id + " is owned by the config file"}
	}
	delete(g.resources[kind], id)
	return nil
}
