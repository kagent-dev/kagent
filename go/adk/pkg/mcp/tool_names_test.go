package mcp

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestServerBasePrefix(t *testing.T) {
	scenarios := []struct {
		name   string
		params mcpServerParams
		want   string
	}{
		{"Given namespace and name, when building prefix, assert that both are joined", mcpServerParams{Namespace: "team-a", Name: "books-mcp", URL: "https://books.example.com/mcp"}, "team_a_books_mcp"},
		{"Given name without namespace, when building prefix, assert that name is used", mcpServerParams{Name: "github.tools", URL: "https://github.example.com/mcp"}, "github_tools"},
		{"Given leading digit, when building prefix, assert that it starts with a letter", mcpServerParams{Namespace: "123-team", Name: "books"}, "mcp_123_team_books"},
		{"Given unnamed remote server, when building prefix, assert that host is used", mcpServerParams{URL: "https://books.example.com/mcp"}, "books_example_com"},
		{"Given unnamed stdio server, when building prefix, assert that command is used", mcpServerParams{URL: "./server", ServerType: "stdio"}, "server"},
		{"Given empty server metadata, when building prefix, assert that default prefix is used", mcpServerParams{}, "mcp"},
	}
	for _, scenario := range scenarios {
		t.Run(scenario.name, func(t *testing.T) {
			require.Equal(t, scenario.want, serverBasePrefix(scenario.params))
		})
	}
}

func TestAssignServerPrefixesDisambiguatesDuplicates(t *testing.T) {
	t.Run("Given servers with colliding base prefixes and an existing numbered prefix, when assigning prefixes, assert that all prefixes are distinct", func(t *testing.T) {
		members := []*mcpAppToolset{
			{basePrefix: "shared_files"},
			{basePrefix: "shared_files"},
			{basePrefix: "shared_files_1"},
			{basePrefix: "unique_server"},
		}
		assignServerPrefixes(members)
		require.Equal(t, "shared_files_2", members[0].prefix)
		require.Equal(t, "shared_files_3", members[1].prefix)
		require.Equal(t, "shared_files_1", members[2].prefix)
		require.Equal(t, "unique_server", members[3].prefix)
	})
}

func TestBuildAliasedName(t *testing.T) {
	const validName = `^[a-zA-Z][a-zA-Z0-9_-]{0,63}$`

	t.Run("Given a short colliding tool name, when aliasing it, assert that the readable prefix and tool name are preserved", func(t *testing.T) {
		used := map[string]bool{}
		got := buildAliasedName("kagent_books", "search", 0, used)
		require.Equal(t, "kagent_books__search", got)
		require.Regexp(t, validName, got)
	})

	t.Run("Given two colliding names with a long common prefix, when aliasing them, assert that both stay valid and distinct within 64 characters", func(t *testing.T) {
		used := map[string]bool{}
		common := strings.Repeat("archive.", 9)
		first := buildAliasedName("kagent_books", common+"books", 0, used)
		used[first] = true
		second := buildAliasedName("kagent_books", common+"articles", 0, used)
		require.Regexp(t, validName, first)
		require.Regexp(t, validName, second)
		require.NotEqual(t, first, second)
	})

	t.Run("Given a colliding tool whose prefixed name matches an existing bare tool, when aliasing it, assert that it receives a distinct valid fallback", func(t *testing.T) {
		used := map[string]bool{"articles__search": true}
		got := buildAliasedName("articles", "search", 1, used)
		require.Regexp(t, validName, got)
		require.NotEqual(t, "articles__search", got)
	})
}
