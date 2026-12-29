package gatewaycatalog_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	catalog "github.com/kagent-dev/kagent/go/core/internal/gatewaycatalog"
	authimpl "github.com/kagent-dev/kagent/go/core/internal/httpserver/auth"
	"github.com/kagent-dev/kagent/go/core/internal/service/catalog"
	"github.com/kagent-dev/kagent/go/core/internal/service/serviceerrors"
	pkgauth "github.com/kagent-dev/kagent/go/core/pkg/auth"
)

func TestApplyMCPServerReplacesTheEntry(t *testing.T) {
	t.Run("Given an entry with two servers and settings beside another entry, when the entry is applied with one kept server, one new server and no settings, assert that exactly the listed servers remain and the other entry is untouched", func(t *testing.T) {
		fixture := newFixture(t)
		fixture.gateway.store(catalog.KindMCPTarget, "database", map[string]any{"name": "weather", "endpoint": "/tools/mcp", "mcp": map[string]any{"host": "http://old-weather/mcp"}})
		fixture.gateway.store(catalog.KindMCPTarget, "database", map[string]any{"name": "notes", "endpoint": "/tools/mcp"})
		fixture.gateway.store(catalog.KindMCPSettings, "database", map[string]any{"endpoint": "/tools/mcp", "prefixMode": "always"})
		fixture.gateway.store(catalog.KindMCPTarget, "database", map[string]any{"name": "notes", "endpoint": "/github/mcp"})
		fixture.gateway.store(catalog.KindMCPSettings, "database", map[string]any{"endpoint": "/github/mcp", "prefixMode": "never"})

		err := fixture.applyMCPServer(t, catalog.MCPServer{Name: "tools", Servers: []catalog.MCPTarget{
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

		err := fixture.applyMCPServer(t, catalog.MCPServer{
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

		err := fixture.applyMCPServer(t, catalog.MCPServer{Name: "tools",
			Servers:  []catalog.MCPTarget{{Name: "search", Spec: map[string]any{}}},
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

		err := fixture.applyMCPServer(t, catalog.MCPServer{Name: "tools", Servers: []catalog.MCPTarget{{Name: "weather", Spec: map[string]any{}}}})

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

		err := fixture.service.DeleteEntry(fixture.ctx, catalog.MCPServerKind, "tools", nil)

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

		err := fixture.service.DeleteEntry(fixture.ctx, catalog.MCPServerKind, "tools", nil)

		require.NoError(t, err)
		require.Empty(t, fixture.gateway.ids(catalog.KindMCPTarget))
	})

	t.Run("Given a gateway with another entry only, when a missing entry is deleted, assert that the caller is told it was not found", func(t *testing.T) {
		fixture := newFixture(t)
		fixture.gateway.store(catalog.KindMCPTarget, "database", map[string]any{"name": "weather", "endpoint": "/tools/mcp"})

		err := fixture.service.DeleteEntry(fixture.ctx, catalog.MCPServerKind, "github", nil)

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

		entries, err := fixture.service.ListEntries(fixture.ctx, catalog.MCPServerKind)

		require.NoError(t, err)
		clearMCPServerRevisions(t, entries)
		require.Equal(t, []catalog.Entry{
			{Kind: "MCPServer", Name: "github", Spec: map[string]any{
				"servers": []any{map[string]any{"name": "github", "spec": map[string]any{}, "source": "file", "revision": "1"}},
			}},
			{Kind: "MCPServer", Name: "tools", Spec: map[string]any{
				"servers":  []any{map[string]any{"name": "weather", "spec": map[string]any{"mcp": map[string]any{"host": "http://weather/mcp"}}, "source": "database", "revision": "1"}},
				"settings": map[string]any{"prefixMode": "always"},
			}},
		}, entries)
	})
}

func TestEntriesPassThroughToTheGateway(t *testing.T) {
	t.Run("Given resources of several kinds, when every kind is listed, assert that each is named by its catalog kind and a single server's policy is part of its MCPServer", func(t *testing.T) {
		fixture := newFixture(t)
		fixture.gateway.store(catalog.KindModel, "database", map[string]any{"name": "gpt-5"})
		fixture.gateway.store(catalog.KindVirtualModel, "database", map[string]any{"name": "smart", "routing": "x"})
		fixture.gateway.store(catalog.KindMCPTarget, "database", map[string]any{"name": "weather", "endpoint": "/tools/mcp"})
		fixture.gateway.storeID(catalog.KindModelPolicy, "localRateLimit", "file", []any{map[string]any{"maxTokens": 1.0}})
		fixture.gateway.storeID(catalog.KindMCPPolicy, "authorization", "database", map[string]any{})
		fixture.gateway.storeID(catalog.KindMCPPolicy, "/tools/mcp:authorization", "database", map[string]any{})

		entries, err := fixture.service.ListEntries(fixture.ctx, "")

		require.NoError(t, err)
		clearMCPServerRevisions(t, entries)
		require.Equal(t, []catalog.Entry{
			{Kind: "Model", Name: "gpt-5", Spec: map[string]any{}, Source: "database", Revision: "1"},
			{Kind: "VirtualModel", Name: "smart", Spec: map[string]any{"routing": "x"}, Source: "database", Revision: "1"},
			{Kind: "MCPServer", Name: "tools", Spec: map[string]any{
				"servers":  []any{map[string]any{"name": "weather", "spec": map[string]any{}, "source": "database", "revision": "1"}},
				"policies": map[string]any{"authorization": map[string]any{}},
			}},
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
		{"a model", catalog.Entry{Kind: "Model", Name: "gpt-5", Spec: spec}, catalog.KindModel, "gpt-5", map[string]any{"name": "gpt-5", "a": "b"}},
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

			stored, err := fixture.service.ApplyEntry(fixture.ctx, scenario.entry, nil)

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
		{"an MCP server without servers", catalog.Entry{Kind: "MCPServer", Name: "tools", Spec: spec}},
		{"a gateway kind", catalog.Entry{Kind: "traffic.route", Name: "x", Spec: spec}},
	} {
		t.Run("Given a gateway, when "+scenario.name+" is applied, assert that it is refused before the gateway is called", func(t *testing.T) {
			fixture := newFixture(t)

			_, err := fixture.service.ApplyEntry(fixture.ctx, scenario.entry, nil)

			require.Equal(t, serviceerrors.CodeInvalidArgument, serviceerrors.CodeOf(err))
			require.Empty(t, fixture.gateway.calls)
		})
	}
}

func TestSecretsAreReturnedRedacted(t *testing.T) {
	t.Run("Given a model and an MCP server that hold keys, when every kind is listed, assert that the keys are redacted and the rest is returned", func(t *testing.T) {
		fixture := newFixture(t)
		fixture.gateway.store(catalog.KindModel, "database", map[string]any{"name": "gpt-5", "params": map[string]any{"model": "gpt-5", "apiKey": "sk-model"}})
		fixture.gateway.store(catalog.KindMCPTarget, "database", map[string]any{"name": "weather", "endpoint": "/tools/mcp",
			"mcp": map[string]any{"host": "http://weather/mcp"}, "policies": map[string]any{"backendAuth": map[string]any{"key": "sk-server"}}})

		entries, err := fixture.service.ListEntries(fixture.ctx, "")

		require.NoError(t, err)
		require.Len(t, entries, 2)
		require.Equal(t, map[string]any{"params": map[string]any{"model": "gpt-5", "apiKey": catalog.Redacted}}, entries[0].Spec)
		require.Equal(t, map[string]any{"servers": []any{map[string]any{"name": "weather", "source": "database", "revision": "1", "spec": map[string]any{
			"mcp": map[string]any{"host": "http://weather/mcp"}, "policies": map[string]any{"backendAuth": map[string]any{"key": catalog.Redacted}},
		}}}}, entries[1].Spec)
	})

	t.Run("Given a stored model, when it is applied as listed with another base URL, assert that the gateway keeps the key and the caller does not see it", func(t *testing.T) {
		fixture := newFixture(t)
		fixture.gateway.store(catalog.KindModel, "database", map[string]any{"name": "gpt-5", "params": map[string]any{"baseUrl": "http://old", "apiKey": "sk-model"}})

		applied, err := fixture.service.ApplyEntry(fixture.ctx, catalog.Entry{Kind: "Model", Name: "gpt-5",
			Spec: map[string]any{"params": map[string]any{"baseUrl": "http://new", "apiKey": catalog.Redacted}}}, nil)

		require.NoError(t, err)
		require.Equal(t, map[string]map[string]any{"gpt-5": {"name": "gpt-5", "params": map[string]any{"baseUrl": "http://new", "apiKey": "sk-model"}}}, fixture.gateway.values(catalog.KindModel))
		require.Equal(t, map[string]any{"params": map[string]any{"baseUrl": "http://new", "apiKey": catalog.Redacted}}, applied.Spec)
	})

	t.Run("Given an MCP server with two servers that hold keys, when it is applied as listed without the first, assert that the second keeps its own key", func(t *testing.T) {
		fixture := newFixture(t)
		for _, name := range []string{"notes", "weather"} {
			fixture.gateway.store(catalog.KindMCPTarget, "database", map[string]any{"name": name, "endpoint": "/tools/mcp", "policies": map[string]any{"backendAuth": map[string]any{"key": "sk-" + name}}})
		}
		entries, err := fixture.service.ListEntries(fixture.ctx, catalog.MCPServerKind)
		require.NoError(t, err)
		spec := entries[0].Spec.(map[string]any)
		spec["servers"] = spec["servers"].([]any)[1:]

		applied, err := fixture.service.ApplyEntry(fixture.ctx, entries[0], nil)

		require.NoError(t, err)
		require.Equal(t, map[string]map[string]any{
			"/tools/mcp:weather": {"name": "weather", "endpoint": "/tools/mcp", "policies": map[string]any{"backendAuth": map[string]any{"key": "sk-weather"}}},
		}, fixture.gateway.values(catalog.KindMCPTarget))
		require.False(t, holdsText(applied.Spec, "sk-weather"))
	})

	t.Run("Given a gateway without the model, when a model is applied with a redacted key, assert that it is refused and nothing is written", func(t *testing.T) {
		fixture := newFixture(t)

		_, err := fixture.service.ApplyEntry(fixture.ctx, catalog.Entry{Kind: "Model", Name: "gpt-5", Spec: map[string]any{"params": map[string]any{"apiKey": catalog.Redacted}}}, nil)

		require.Equal(t, serviceerrors.CodeInvalidArgument, serviceerrors.CodeOf(err))
		require.Contains(t, serviceerrors.MessageOf(err), "spec.params.apiKey")
		require.Empty(t, fixture.gateway.ids(catalog.KindModel))
	})

	for _, scenario := range []struct {
		name string
		spec map[string]any
		want any
	}{
		{"without a key, assert that the key the gateway generated is returned", map[string]any{"metadata": map[string]any{"team": "a"}}, "sk-generated"},
		{"with a key, assert that the key is not returned", map[string]any{"key": "sk-mine"}, catalog.Redacted},
	} {
		t.Run("Given a gateway that generates missing keys, when a ModelAPIKey is applied "+scenario.name, func(t *testing.T) {
			fixture := newFixture(t)
			fixture.gateway.generatedKey = "sk-generated"

			applied, err := fixture.service.ApplyEntry(fixture.ctx, catalog.Entry{Kind: "ModelAPIKey", Spec: scenario.spec}, nil)

			require.NoError(t, err)
			require.Equal(t, scenario.want, applied.Spec.(map[string]any)["key"])
		})
	}
}

func holdsText(value any, text string) bool { return strings.Contains(fmt.Sprint(value), text) }

func TestGatewayFailuresMapToServiceErrors(t *testing.T) {
	for _, scenario := range []struct {
		name    string
		failure error
		code    serviceerrors.Code
		message string
	}{
		{name: "rejects the entry as invalid", failure: &catalog.Error{StatusCode: http.StatusUnprocessableEntity, Message: `unknown provider "openAi"`}, code: serviceerrors.CodeInvalidArgument, message: `Failed to apply catalog Model "gpt-5": unknown provider "openAi"`},
		{name: "reports a clash with a file-owned entry", failure: &catalog.Error{StatusCode: http.StatusConflict, Message: "gpt-5 is owned by the config file"}, code: serviceerrors.CodeFailedPrecondition, message: `Failed to apply catalog Model "gpt-5": gpt-5 is owned by the config file`},
		{name: "lacks something the entry needs", failure: &catalog.Error{StatusCode: http.StatusInternalServerError, Message: "environment variable not found"}, code: serviceerrors.CodeFailedPrecondition, message: `Failed to apply catalog Model "gpt-5": environment variable not found`},
		{name: "is behind a proxy that cannot reach it", failure: &catalog.Error{StatusCode: http.StatusBadGateway, Message: "bad gateway"}, code: serviceerrors.CodeUnavailable, message: `Failed to apply catalog Model "gpt-5": bad gateway`},
		{name: "cannot be reached", failure: errors.New("dial tcp: connection refused"), code: serviceerrors.CodeUnavailable, message: `Failed to apply catalog Model "gpt-5": the gateway could not be reached`},
	} {
		t.Run("Given a gateway that "+scenario.name+", when a model is applied, assert that the caller gets the matching code and the gateway's text", func(t *testing.T) {
			fixture := newFixture(t)
			fixture.gateway.putFailure = fmt.Errorf("failed to apply gateway llm.model resources: %w", scenario.failure)

			_, err := fixture.service.ApplyEntry(fixture.ctx, catalog.Entry{Kind: "Model", Name: "gpt-5", Spec: map[string]any{"provider": "openAi"}}, nil)

			require.Equal(t, scenario.code, serviceerrors.CodeOf(err))
			require.Equal(t, scenario.message, serviceerrors.MessageOf(err))
			require.ErrorIs(t, err, scenario.failure)
		})
	}

	t.Run("Given a gateway without the model, when the model is deleted, assert that the caller is told it was not found", func(t *testing.T) {
		fixture := newFixture(t)

		err := fixture.service.DeleteEntry(fixture.ctx, "Model", "gpt-5", nil)

		require.Equal(t, serviceerrors.CodeNotFound, serviceerrors.CodeOf(err))
	})
}

func TestModelsAreFoundByName(t *testing.T) {
	expect := func(revision string) *string { return &revision }
	apply := func(f fixture, spec map[string]any, expected *string) error {
		_, err := f.service.ApplyEntry(f.ctx, catalog.Entry{Kind: "Model", Name: "gpt-5", Spec: spec}, expected)
		return err
	}
	for _, scenario := range []struct {
		name     string
		expected *string
	}{{"without a revision", nil}, {"with its revision", expect("1")}} {
		t.Run("Given a model whose gateway id is not its name, when it is deleted "+scenario.name+", assert that the model is gone", func(t *testing.T) {
			f := newFixture(t)
			f.gateway.store(catalog.KindModel, "database", map[string]any{"id": "model_01", "name": "gpt-5"})

			require.NoError(t, f.service.DeleteEntry(f.ctx, "Model", "gpt-5", scenario.expected))

			require.Empty(t, f.gateway.ids(catalog.KindModel))
		})

		t.Run("Given a model whose gateway id is not its name, when a spec without the id is applied "+scenario.name+", assert that the model is replaced under its id", func(t *testing.T) {
			f := newFixture(t)
			f.gateway.store(catalog.KindModel, "database", map[string]any{"id": "model_01", "name": "gpt-5", "params": map[string]any{"apiKey": "sk-stored"}})

			require.NoError(t, apply(f, map[string]any{"provider": "openAI", "params": map[string]any{"apiKey": catalog.Redacted}}, scenario.expected))

			require.Equal(t, map[string]map[string]any{
				"model_01": {"id": "model_01", "name": "gpt-5", "provider": "openAI", "params": map[string]any{"apiKey": "sk-stored"}},
			}, f.gateway.values(catalog.KindModel))
		})
	}

	t.Run("Given a model that changed after it was read, when it is applied and deleted without a revision, assert that the last write wins", func(t *testing.T) {
		f := newFixture(t)
		f.gateway.store(catalog.KindModel, "database", map[string]any{"name": "gpt-5"})
		f.gateway.beforeWrite = func() {
			f.gateway.store(catalog.KindModel, "database", map[string]any{"name": "gpt-5", "provider": "newer"})
		}

		require.NoError(t, apply(f, map[string]any{"provider": "mine"}, nil))
		require.Equal(t, "mine", f.gateway.values(catalog.KindModel)["gpt-5"]["provider"])
		require.NoError(t, f.service.DeleteEntry(f.ctx, "Model", "gpt-5", nil))
	})

	twoModels := func(t *testing.T) fixture {
		f := newFixture(t)
		for _, id := range []string{"model_01", "model_02"} {
			f.gateway.store(catalog.KindModel, "database", map[string]any{"id": id, "name": "gpt-5", "params": map[string]any{"apiKey": "sk-" + id}})
		}
		return f
	}

	t.Run("Given two models with one name, when the name is deleted or applied without an id, assert that both are refused and neither model changes", func(t *testing.T) {
		f := twoModels(t)
		before := f.gateway.values(catalog.KindModel)

		for _, err := range []error{f.service.DeleteEntry(f.ctx, "Model", "gpt-5", nil), apply(f, map[string]any{"provider": "openAI"}, nil)} {
			require.Equal(t, serviceerrors.CodeFailedPrecondition, serviceerrors.CodeOf(err))
			require.Contains(t, serviceerrors.MessageOf(err), "2 entries of kind Model named \"gpt-5\"")
		}
		require.Equal(t, before, f.gateway.values(catalog.KindModel))
	})

	t.Run("Given two models with one name, when the second is applied as listed with its id, assert that only it changes and it keeps its own key", func(t *testing.T) {
		f := twoModels(t)

		require.NoError(t, apply(f, map[string]any{"id": "model_02", "provider": "openAI", "params": map[string]any{"apiKey": catalog.Redacted}}, nil))

		require.Equal(t, map[string]map[string]any{
			"model_01": {"id": "model_01", "name": "gpt-5", "params": map[string]any{"apiKey": "sk-model_01"}},
			"model_02": {"id": "model_02", "name": "gpt-5", "provider": "openAI", "params": map[string]any{"apiKey": "sk-model_02"}},
		}, f.gateway.values(catalog.KindModel))
	})
}

func TestCatalogRequiresAGatewayAndAnAuthorizedCaller(t *testing.T) {
	type operation struct {
		name string
		call func(context.Context, *gatewaycatalog.Service) error
	}
	operations := []operation{
		{"every kind is listed", func(ctx context.Context, s *gatewaycatalog.Service) error {
			_, err := s.ListEntries(ctx, "")
			return err
		}},
		{"a model is applied", func(ctx context.Context, s *gatewaycatalog.Service) error {
			_, err := s.ApplyEntry(ctx, catalog.Entry{Kind: "Model", Name: "gpt-5", Spec: map[string]any{"provider": "openAI"}}, nil)
			return err
		}},
		{"a model is deleted", func(ctx context.Context, s *gatewaycatalog.Service) error {
			return s.DeleteEntry(ctx, "Model", "gpt-5", nil)
		}},
		{"MCP servers are listed", func(ctx context.Context, s *gatewaycatalog.Service) error {
			_, err := s.ListEntries(ctx, "MCPServer")
			return err
		}},
		{"an MCP server is applied", func(ctx context.Context, s *gatewaycatalog.Service) error {
			_, err := s.ApplyEntry(ctx, catalog.Entry{Kind: "MCPServer", Name: "tools", Spec: map[string]any{"servers": []any{map[string]any{"name": "weather", "spec": map[string]any{}}}}}, nil)
			return err
		}},
		{"an MCP server is deleted", func(ctx context.Context, s *gatewaycatalog.Service) error {
			return s.DeleteEntry(ctx, "MCPServer", "tools", nil)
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
			fixture.gateway.calls = nil

			err := operation.call(fixture.ctx, fixture.service)

			require.NoError(t, err)
			require.NotEmpty(t, fixture.gateway.calls)
		})
	}

	t.Run("Given an authorizer, when entries of different kinds are listed, applied and deleted, assert that it is asked about each entry's kind and name", func(t *testing.T) {
		fixture := newFixture(t)
		authorizer := &recordingAuthorizer{}
		service := gatewaycatalog.NewService(fixture.gateway, authorizer)

		_, err := service.ListEntries(fixture.ctx, "MCPServer")
		require.NoError(t, err)
		_, err = service.ApplyEntry(fixture.ctx, catalog.Entry{Kind: "Model", Name: "gpt-5", Spec: map[string]any{}}, nil)
		require.NoError(t, err)
		require.NoError(t, service.DeleteEntry(fixture.ctx, "Model", "gpt-5", nil))

		require.Equal(t, []string{
			fmt.Sprintf("%s MCPServer", pkgauth.VerbList), fmt.Sprintf("%s Model gpt-5", pkgauth.VerbUpdate), fmt.Sprintf("%s Model gpt-5", pkgauth.VerbDelete),
		}, authorizer.checks)
	})

	t.Run("Given a request without an authenticated caller, when models are listed, assert that the call is unauthenticated", func(t *testing.T) {
		fixture := newFixture(t)

		_, err := fixture.service.ListEntries(t.Context(), "Model")

		require.Equal(t, serviceerrors.CodeUnauthenticated, serviceerrors.CodeOf(err))
		require.Empty(t, fixture.gateway.calls)
	})
}

func TestExpectedRevision(t *testing.T) {
	expect := func(revision string) *string { return &revision }
	model := func(provider string) catalog.Entry {
		return catalog.Entry{Kind: "Model", Name: "gpt-5", Spec: map[string]any{"provider": provider}}
	}
	server := func(host string) catalog.Entry {
		return catalog.Entry{Kind: "MCPServer", Name: "tools", Spec: map[string]any{
			"servers":  []any{map[string]any{"name": "weather", "spec": map[string]any{"mcp": map[string]any{"host": host}}}},
			"policies": map[string]any{"authorization": map[string]any{"rules": []any{"true"}}},
		}}
	}
	// revisionOf reads the entry as an editor would before changing it.
	revisionOf := func(t *testing.T, f fixture, kind string) string {
		t.Helper()
		entries, err := f.service.ListEntries(f.ctx, kind)
		require.NoError(t, err)
		require.Len(t, entries, 1)
		require.NotEmpty(t, entries[0].Revision)
		return entries[0].Revision
	}

	for _, scenario := range []struct {
		kind  string
		entry func(string) catalog.Entry
	}{{"Model", model}, {"MCPServer", server}} {
		t.Run("Given a "+scenario.kind+" that was read, when it is applied and deleted with its revision, assert that both succeed", func(t *testing.T) {
			f := newFixture(t)
			_, err := f.service.ApplyEntry(f.ctx, scenario.entry("first"), expect(""))
			require.NoError(t, err)

			_, err = f.service.ApplyEntry(f.ctx, scenario.entry("second"), expect(revisionOf(t, f, scenario.kind)))
			require.NoError(t, err)
			entries, err := f.service.ListEntries(f.ctx, scenario.kind)
			require.NoError(t, err)
			require.True(t, holdsText(entries[0].Spec, "second"))

			require.NoError(t, f.service.DeleteEntry(f.ctx, scenario.kind, scenario.entry("").Name, expect(entries[0].Revision)))
			require.Empty(t, f.gateway.ids(catalog.KindModel))
			require.Empty(t, f.gateway.ids(catalog.KindMCPTarget))
		})

		t.Run("Given a "+scenario.kind+" that changed after it was read, when it is applied or deleted with the old revision, assert that the newer entry stays", func(t *testing.T) {
			f := newFixture(t)
			_, err := f.service.ApplyEntry(f.ctx, scenario.entry("first"), nil)
			require.NoError(t, err)
			stale := revisionOf(t, f, scenario.kind)
			_, err = f.service.ApplyEntry(f.ctx, scenario.entry("newer"), nil)
			require.NoError(t, err)

			_, err = f.service.ApplyEntry(f.ctx, scenario.entry("mine"), expect(stale))
			require.Equal(t, serviceerrors.CodeAborted, serviceerrors.CodeOf(err))
			err = f.service.DeleteEntry(f.ctx, scenario.kind, scenario.entry("").Name, expect(stale))
			require.Equal(t, serviceerrors.CodeAborted, serviceerrors.CodeOf(err))

			entries, err := f.service.ListEntries(f.ctx, scenario.kind)
			require.NoError(t, err)
			require.True(t, holdsText(entries[0].Spec, "newer"))
		})

		t.Run("Given a "+scenario.kind+" that exists, when one with its name is applied as new, assert that it is refused and nothing is written", func(t *testing.T) {
			f := newFixture(t)
			_, err := f.service.ApplyEntry(f.ctx, scenario.entry("first"), nil)
			require.NoError(t, err)
			before := revisionOf(t, f, scenario.kind)

			_, err = f.service.ApplyEntry(f.ctx, scenario.entry("second"), expect(""))

			require.Equal(t, serviceerrors.CodeAlreadyExists, serviceerrors.CodeOf(err))
			require.Equal(t, before, revisionOf(t, f, scenario.kind))
		})

		t.Run("Given a "+scenario.kind+" that was deleted after it was read, when it is applied with its revision, assert that it is not created again", func(t *testing.T) {
			f := newFixture(t)

			_, err := f.service.ApplyEntry(f.ctx, scenario.entry("mine"), expect("1"))

			require.Equal(t, serviceerrors.CodeAborted, serviceerrors.CodeOf(err))
			require.Empty(t, f.gateway.ids(catalog.KindModel))
			require.Empty(t, f.gateway.ids(catalog.KindMCPTarget))
		})
	}

	t.Run("Given an MCPServer that was read, when only one of its policies changes, assert that its revision changes", func(t *testing.T) {
		f := newFixture(t)
		_, err := f.service.ApplyEntry(f.ctx, server("host"), nil)
		require.NoError(t, err)
		before := revisionOf(t, f, "MCPServer")

		f.gateway.storeID(catalog.KindMCPPolicy, "/tools/mcp:authorization", "database", map[string]any{"rules": []any{"false"}})

		require.NotEqual(t, before, revisionOf(t, f, "MCPServer"))
	})

	t.Run("Given a model another writer changes between kagent's check and its write, when it is applied with its revision, assert that the gateway's refusal is reported as a change", func(t *testing.T) {
		f := newFixture(t)
		f.gateway.store(catalog.KindModel, "database", map[string]any{"name": "gpt-5"})
		f.gateway.beforeWrite = func() {
			f.gateway.store(catalog.KindModel, "database", map[string]any{"name": "gpt-5", "provider": "newer"})
		}

		_, err := f.service.ApplyEntry(f.ctx, model("mine"), expect("1"))

		require.Equal(t, serviceerrors.CodeAborted, serviceerrors.CodeOf(err))
		require.Equal(t, "newer", f.gateway.values(catalog.KindModel)["gpt-5"]["provider"])
	})

	t.Run("Given a model another writer creates between kagent's check and its write, when one with its name is applied as new, assert that the caller is told it exists", func(t *testing.T) {
		f := newFixture(t)
		f.gateway.beforeWrite = func() {
			f.gateway.store(catalog.KindModel, "database", map[string]any{"name": "gpt-5", "provider": "newer"})
		}

		_, err := f.service.ApplyEntry(f.ctx, model("mine"), expect(""))

		require.Equal(t, serviceerrors.CodeAlreadyExists, serviceerrors.CodeOf(err))
		require.Equal(t, "newer", f.gateway.values(catalog.KindModel)["gpt-5"]["provider"])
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

func (f fixture) applyMCPServer(t *testing.T, server catalog.MCPServer) error {
	t.Helper()
	entry, err := server.Entry()
	require.NoError(t, err)
	_, err = f.service.ApplyEntry(f.ctx, entry, nil)
	return err
}

// clearMCPServerRevisions checks that each MCPServer has a revision and removes it. Its
// text is opaque; TestExpectedRevision covers when it changes.
func clearMCPServerRevisions(t *testing.T, entries []catalog.Entry) {
	t.Helper()
	for i := range entries {
		if entries[i].Kind == catalog.MCPServerKind {
			require.NotEmpty(t, entries[i].Revision)
			entries[i].Revision = ""
		}
	}
}

// recordingAuthorizer admits every call and keeps what it was asked.
type recordingAuthorizer struct{ checks []string }

func (a *recordingAuthorizer) Check(_ context.Context, _ pkgauth.Principal, verb pkgauth.Verb, resource pkgauth.Resource) error {
	a.checks = append(a.checks, strings.TrimSpace(fmt.Sprintf("%s %s %s", verb, resource.Type, resource.Name)))
	return nil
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
	// generatedKey is the key a new llm.apiKey without one gets.
	generatedKey string
	// beforeWrite runs just before a revision is checked, as another writer could.
	beforeWrite func()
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
	case catalog.KindModel:
		if id, _ := value["id"].(string); id != "" {
			return id
		}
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
	revision, _ := strconv.Atoi(g.resources[kind][id].Revision)
	resource := catalog.Resource{Kind: kind, ID: id, Value: value, Source: source, Revision: strconv.Itoa(revision + 1)}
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
		if fields := value.(map[string]any); kind == catalog.KindAPIKey && g.generatedKey != "" && fields["key"] == nil {
			value = map[string]any{"key": g.generatedKey}
		}
		stored = append(stored, g.storeID(kind, resourceID(kind, value.(map[string]any)), "database", value))
	}
	return stored, nil
}

func (g *fakeGateway) Create(ctx context.Context, kind string, value any) ([]catalog.Resource, error) {
	if g.beforeWrite != nil {
		g.beforeWrite()
	}
	if id := resourceID(kind, value.(map[string]any)); g.has(kind, id) {
		return nil, &catalog.Error{StatusCode: http.StatusConflict, Message: id + " already exists"}
	}
	return g.Put(ctx, kind, []any{value})
}

func (g *fakeGateway) has(kind, id string) bool {
	_, found := g.resources[kind][id]
	return found
}

// ensureRevision refuses a write that depends on another revision, as the gateway does.
func (g *fakeGateway) ensureRevision(kind, id, revision string) error {
	if g.beforeWrite != nil {
		g.beforeWrite()
	}
	if revision != "" && g.resources[kind][id].Revision != revision {
		return &catalog.Error{StatusCode: http.StatusPreconditionFailed, Message: id + " was modified concurrently"}
	}
	return nil
}

func (g *fakeGateway) PutID(_ context.Context, kind, id, revision string, value any) ([]catalog.Resource, error) {
	g.calls = append(g.calls, "PUT "+kind+" "+id)
	if err := g.ensureRevision(kind, id, revision); err != nil {
		return nil, err
	}
	return []catalog.Resource{g.storeID(kind, id, "database", value)}, nil
}

func (g *fakeGateway) Delete(_ context.Context, kind, id, revision string) error {
	g.calls = append(g.calls, "DELETE "+kind+" "+id)
	if err := g.ensureRevision(kind, id, revision); err != nil {
		return err
	}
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
