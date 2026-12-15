package translator

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kagent-dev/kagent/go/api/v1alpha3"
)

func TestForwardedHeaders(t *testing.T) {
	binding := func(server string, headers ...string) ResolvedMCPTool {
		return ResolvedMCPTool{Binding: v1alpha3.MCPToolBinding{Server: v1alpha3.MCPServerReference{Name: server}, AllowedHeaders: headers}}
	}

	t.Run("Given bindings that allow overlapping headers, when the revision is compiled, assert that it forwards their lowercase union once each", func(t *testing.T) {
		headers, err := ForwardedHeaders([]ResolvedMCPTool{
			binding("github", "X-Tenant-Id", "X-Request-Id"),
			binding("jira"),
			binding("subagent-tools", "x-tenant-id", "X-Region"),
		})
		require.NoError(t, err)
		require.Equal(t, []string{"x-region", "x-request-id", "x-tenant-id"}, headers)
	})

	t.Run("Given bindings that allow no headers, when the revision is compiled, assert that it forwards none", func(t *testing.T) {
		headers, err := ForwardedHeaders([]ResolvedMCPTool{binding("github")})
		require.NoError(t, err)
		require.Empty(t, headers)
	})

	t.Run("Given a binding that lists Authorization, when the revision is compiled, assert that compilation fails", func(t *testing.T) {
		_, err := ForwardedHeaders([]ResolvedMCPTool{binding("github", "X-Tenant-Id"), binding("jira", "Authorization")})
		require.ErrorContains(t, err, `MCP binding for "jira" cannot forward header "Authorization"`)
		var invalid *ValidationError
		require.ErrorAs(t, err, &invalid)
	})
}
