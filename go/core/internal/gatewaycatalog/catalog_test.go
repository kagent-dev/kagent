package gatewaycatalog

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestModelNameMatches(t *testing.T) {
	for _, scenario := range []struct {
		catalog   string
		requested string
		want      bool
	}{
		{catalog: "gpt-5", requested: "gpt-5", want: true},
		{catalog: "gpt-5", requested: "gpt-5-mini"},
		{catalog: "gpt-5", requested: "gpt"},
		{catalog: "gpt-*", requested: "gpt-5", want: true},
		{catalog: "gpt-*", requested: "gpt-", want: true},
		{catalog: "gpt-*", requested: "claude-gpt-5"},
		{catalog: "gpt-*", requested: "gpt"},
		{catalog: "*-latest", requested: "claude-latest", want: true},
		{catalog: "*-latest", requested: "claude-latest-2"},
		{catalog: "*", requested: "anything", want: true},
		{catalog: "gpt-*-mini", requested: "gpt-5-mini"},
		{catalog: "gpt-5", requested: "gpt-*"},
		{catalog: "gpt-*", requested: "gpt-*", want: true},
	} {
		t.Run("Given the catalog model "+scenario.catalog+", when "+scenario.requested+" is requested, assert that only an exact name or a pattern with a star at one end serves it", func(t *testing.T) {
			require.Equal(t, scenario.want, ModelNameMatches(scenario.catalog, scenario.requested))
		})
	}
}

func TestMCPEntryEndpoints(t *testing.T) {
	t.Run("Given an entry name, when its endpoint is computed, assert that the endpoint names the same entry again", func(t *testing.T) {
		endpoint := EndpointForEntry("tools")

		require.Equal(t, "/tools/mcp", endpoint)
		name, ok := EntryForEndpoint(endpoint)
		require.True(t, ok)
		require.Equal(t, "tools", name)
		require.Equal(t, "/tools/mcp", SettingsID("tools"), "an entry's settings are stored under its endpoint")
	})

	for _, scenario := range []struct {
		name     string
		endpoint string
	}{
		{name: "the path without an entry", endpoint: "/mcp"},
		{name: "the path with an empty entry", endpoint: "//mcp"},
		{name: "a path that does not end in mcp", endpoint: "/tools"},
		{name: "a path of another protocol", endpoint: "/tools/sse"},
		{name: "a path without a leading slash", endpoint: "tools/mcp"},
		{name: "a path two segments deep", endpoint: "/team/tools/mcp"},
		{name: "the empty path", endpoint: ""},
	} {
		t.Run("Given "+scenario.name+", when its entry is asked for, assert that it is not one entry's path", func(t *testing.T) {
			_, ok := EntryForEndpoint(scenario.endpoint)

			require.False(t, ok)
		})
	}
}

func TestEntriesFromResources(t *testing.T) {
	t.Run("Given llm.model resources out of order, when they are read as entries, assert that each spec is the value without its name, in name order", func(t *testing.T) {
		value := map[string]any{"name": "gpt-5", "provider": "openAI", "params": map[string]any{"model": "gpt-5-2026"}}

		entries, err := Entries("Model", []Resource{
			{ID: "gpt-5", Value: value, Source: "database", Revision: "3"},
			{ID: "claude-*", Value: map[string]any{"name": "claude-*"}, Source: "file"},
			{ID: "nameless", Value: map[string]any{"provider": "openAI"}},
		})

		require.NoError(t, err)
		require.Equal(t, []Entry{
			{Kind: "Model", Name: "claude-*", Spec: map[string]any{}, Source: "file"},
			{Kind: "Model", Name: "gpt-5", Spec: map[string]any{"provider": "openAI", "params": map[string]any{"model": "gpt-5-2026"}}, Source: "database", Revision: "3"},
		}, entries)
		require.Equal(t, "gpt-5", value["name"], "reading an entry must not change the gateway's value")
	})

	t.Run("Given a model, when its gateway value is built, assert that the value is the spec with the name and the spec is unchanged", func(t *testing.T) {
		spec := map[string]any{"provider": "openAI"}

		_, value, err := EntryValue(Entry{Kind: "Model", Name: "gpt-5", Spec: spec})

		require.NoError(t, err)
		require.Equal(t, map[string]any{"name": "gpt-5", "provider": "openAI"}, value)
		require.Equal(t, map[string]any{"provider": "openAI"}, spec)
	})
}

func TestParseMCPServer(t *testing.T) {
	server := func(name string, spec any) map[string]any { return map[string]any{"name": name, "spec": spec} }
	mcp := map[string]any{"mcp": map[string]any{"host": "http://weather/mcp"}}

	t.Run("Given a listed entry with settings and policies, when it is parsed and encoded, assert that only the source and revision are dropped", func(t *testing.T) {
		listed := server("weather", mcp)
		listed["source"], listed["revision"] = "database", "2"
		settings, policies := map[string]any{}, map[string]any{"localRateLimit": []any{map[string]any{"maxTokens": 1.0}}}

		parsed, err := ParseMCPServer(Entry{Kind: MCPServerKind, Name: "tools", Spec: map[string]any{"servers": []any{listed}, "settings": settings, "policies": policies}})
		require.NoError(t, err)
		require.Equal(t, MCPServer{Name: "tools", Servers: []MCPTarget{{Name: "weather", Spec: mcp}}, Settings: settings, Policies: policies}, parsed)

		entry, err := parsed.Entry()
		require.NoError(t, err)
		require.Equal(t, Entry{Kind: MCPServerKind, Name: "tools", Spec: map[string]any{"servers": []any{server("weather", mcp)}, "settings": settings, "policies": policies}}, entry)
	})

	for _, scenario := range []struct {
		name string
		spec any
		want string
	}{
		{"a list for a spec", []any{}, "invalid MCPServer spec"},
		{"no servers", map[string]any{"settings": map[string]any{}}, "at least one server"},
		{"a misspelled field", map[string]any{"server": []any{}}, `unknown field "server"`},
		{"a misspelled field in a server", map[string]any{"servers": []any{map[string]any{"name": "weather", "spce": mcp}}}, `unknown field "spce"`},
		{"a name in its spec", map[string]any{"name": "other", "servers": []any{server("weather", mcp)}}, `unknown field "name"`},
		{"two servers of one name", map[string]any{"servers": []any{server("weather", mcp), server("weather", mcp)}}, `two servers are named "weather"`},
		{"a server without a name", map[string]any{"servers": []any{server("", mcp)}}, "invalid server name"},
		{"a server whose name holds a colon", map[string]any{"servers": []any{server("a:b", mcp)}}, `invalid server name "a:b"`},
		{"a server whose name is too long", map[string]any{"servers": []any{server(strings.Repeat("a", 64), mcp)}}, "at most 63"},
		{"a server without a spec", map[string]any{"servers": []any{map[string]any{"name": "weather"}}}, "has no spec"},
		{"a server whose spec sets a name", map[string]any{"servers": []any{server("weather", map[string]any{"name": "other"})}}, "must not set name or endpoint"},
		{"a server whose spec sets an endpoint", map[string]any{"servers": []any{server("weather", map[string]any{"endpoint": "/other/mcp"})}}, "must not set name or endpoint"},
	} {
		t.Run("Given an MCPServer with "+scenario.name+", when it is parsed, assert that the error says what is wrong", func(t *testing.T) {
			_, err := ParseMCPServer(Entry{Kind: MCPServerKind, Name: "tools", Spec: scenario.spec})

			require.ErrorContains(t, err, scenario.want)
		})
	}
}

func TestMCPServersFromResources(t *testing.T) {
	targets := []Resource{
		{ID: "/tools/mcp:weather", Value: map[string]any{"name": "weather", "endpoint": "/tools/mcp", "mcp": map[string]any{"host": "http://weather/mcp"}}, Source: "database", Revision: "2"},
		{ID: "/github/mcp:github", Value: map[string]any{"name": "github", "endpoint": "/github/mcp"}, Source: "file"},
		{ID: "/tools/mcp:notes", Value: map[string]any{"name": "notes", "endpoint": "/tools/mcp"}, Source: "database"},
		{ID: "/mcp:legacy", Value: map[string]any{"name": "legacy", "endpoint": "/mcp"}, Source: "file"},
	}
	settings := []Resource{
		{ID: "/tools/mcp", Value: map[string]any{"endpoint": "/tools/mcp", "prefixMode": "always"}},
		{ID: "/unused/mcp", Value: map[string]any{"endpoint": "/unused/mcp", "failureMode": "failOpen"}},
	}
	policies := []Resource{
		{Kind: KindMCPPolicy, ID: "/tools/mcp:authorization", Value: map[string]any{"rules": []any{"true"}}},
		{Kind: KindMCPPolicy, ID: "/tools/mcp:localRateLimit", Value: []any{map[string]any{"maxTokens": 1.0}}},
		{Kind: KindMCPPolicy, ID: "/unused/mcp:authorization", Value: map[string]any{}},
		{Kind: KindMCPPolicy, ID: "authorization", Value: map[string]any{"rules": []any{"false"}}},
	}

	t.Run("Given targets at two entries and at a path that is no entry's, when they are grouped, assert that each entry holds its own targets, settings and policies", func(t *testing.T) {
		servers := MCPServers(targets, settings, policies)

		for i := range servers {
			require.NotEmpty(t, servers[i].Revision)
			servers[i].Revision = "" // opaque
		}
		require.Equal(t, []MCPServer{
			{Name: "github", Servers: []MCPTarget{{Name: "github", Spec: map[string]any{}, Source: "file"}}},
			{Name: "tools", Settings: map[string]any{"prefixMode": "always"}, Policies: map[string]any{
				"authorization":  map[string]any{"rules": []any{"true"}},
				"localRateLimit": []any{map[string]any{"maxTokens": 1.0}},
			}, Servers: []MCPTarget{
				{Name: "notes", Spec: map[string]any{}, Source: "database"},
				{Name: "weather", Spec: map[string]any{"mcp": map[string]any{"host": "http://weather/mcp"}}, Source: "database", Revision: "2"},
			}},
		}, servers)
	})

	t.Run("Given targets at two entries, when one entry's targets are selected, assert that the other entry's targets are left out", func(t *testing.T) {
		selected := EntryTargets("tools", targets)

		require.Equal(t, []Resource{targets[0], targets[2]}, selected)
		require.Equal(t, "weather", ResourceName(selected[0]))
		require.Empty(t, EntryTargets("tool", targets), "a name that is a prefix of an entry is another entry")
	})

	t.Run("Given a target and settings of an entry, when their gateway values are built, assert that both carry the entry's endpoint and group back into the entry", func(t *testing.T) {
		target := MCPTarget{Name: "weather", Spec: map[string]any{"mcp": map[string]any{"host": "http://weather/mcp"}}}

		targetValue := TargetValue("tools", target)
		settingsValue := SettingsValue("tools", map[string]any{"prefixMode": "always", "failureMode": "failOpen"})

		require.Equal(t, map[string]any{"name": "weather", "endpoint": "/tools/mcp", "mcp": map[string]any{"host": "http://weather/mcp"}}, targetValue)
		require.Equal(t, map[string]any{"endpoint": "/tools/mcp", "prefixMode": "always", "failureMode": "failOpen"}, settingsValue)
		servers := MCPServers([]Resource{{Value: targetValue}}, []Resource{{Value: settingsValue}}, nil)
		require.Len(t, servers, 1)
		require.NotEmpty(t, servers[0].Revision)
		servers[0].Revision = "" // opaque
		require.Equal(t, []MCPServer{{Name: "tools", Servers: []MCPTarget{target}, Settings: map[string]any{"prefixMode": "always", "failureMode": "failOpen"}}}, servers)
	})
}
