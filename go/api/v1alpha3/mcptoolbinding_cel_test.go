package v1alpha3

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	apia2a "github.com/kagent-dev/kagent/go/api/a2a"
)

func testMCPAllowedHeaderValidation(t *testing.T, cl ctrlclient.Client, namespace string) {
	t.Helper()
	for _, scenario := range []struct {
		name   string
		header string
		reject string
	}{
		{name: "a tenant header", header: "X-Tenant-Id"},
		{name: "a lowercase header", header: "x-request-id"},
		{name: "dots", header: "x-trace.id"},
		{name: "the longest name", header: strings.Repeat("x", 128)},
		{name: "a name that is too long", header: strings.Repeat("x", 129), reject: "may not be more than 128"},
		{name: "whitespace", header: "X Tenant", reject: "must be header names"},
		{name: "a colon", header: "X:Tenant", reject: "must be header names"},
		{name: "a leading dash", header: "-X-Tenant", reject: "must be header names"},
		{name: "an empty name", header: "", reject: "must be header names"},
		{name: "Authorization", header: "Authorization", reject: "cannot be forwarded"},
		{name: "mixed-case Authorization", header: "aUTHORIZATION", reject: "cannot be forwarded"},
		{name: "Proxy-Authorization", header: "Proxy-Authorization", reject: "cannot be forwarded"},
		{name: "Cookie", header: "Cookie", reject: "cannot be forwarded"},
		{name: "Host", header: "Host", reject: "cannot be forwarded"},
		{name: "X-User-Id", header: "X-User-Id", reject: "cannot be forwarded"},
		{name: "a share token", header: "X-Share-Token", reject: "cannot be forwarded"},
		{name: "the A2A extensions header", header: "A2A-Extensions", reject: "cannot be forwarded"},
		{name: "Content-Type", header: "Content-Type", reject: "cannot be forwarded"},
		{name: "a hop-by-hop header", header: "Transfer-Encoding", reject: "cannot be forwarded"},
		{name: "the dispatch fence", header: apia2a.DispatchHeader, reject: "cannot be forwarded"},
		{name: "another kagent header", header: "X-Kagent-Source", reject: "cannot be forwarded"},
		{name: "the Substrate routing header", header: "ate-target-actor", reject: "cannot be forwarded"},
		{name: "a gRPC header", header: "grpc-timeout", reject: "cannot be forwarded"},
		{name: "a binary metadata key", header: "x-tenant-bin", reject: "cannot be forwarded"},
		{name: "an underscore", header: "x_tenant_id", reject: "must be header names"},
		{name: "the dispatch fence spelled with underscores", header: "x_kagent_dispatch_id", reject: "must be header names"},
		{name: "the MCP session header", header: "Mcp-Session-Id", reject: "cannot be forwarded"},
		{name: "the MCP protocol version header", header: "MCP-Protocol-Version", reject: "cannot be forwarded"},
		{name: "an MCP parameter header", header: "Mcp-Param-Region", reject: "cannot be forwarded"},
		{name: "Last-Event-ID", header: "Last-Event-ID", reject: "cannot be forwarded"},
		{name: "Accept", header: "Accept", reject: "cannot be forwarded"},
		{name: "Forwarded", header: "Forwarded", reject: "cannot be forwarded"},
		{name: "X-Forwarded-For", header: "X-Forwarded-For", reject: "cannot be forwarded"},
		{name: "X-Real-IP", header: "X-Real-IP", reject: "cannot be forwarded"},
		{name: "True-Client-IP", header: "True-Client-IP", reject: "cannot be forwarded"},
		{name: "an Envoy header", header: "X-Envoy-Original-Path", reject: "cannot be forwarded"},
		{name: "a name that only starts like an Envoy header", header: "X-Envoyish"},
		{name: "baggage", header: "baggage", reject: "cannot be forwarded"},
		{name: "traceparent", header: "traceparent", reject: "cannot be forwarded"},
		{name: "tracestate", header: "tracestate", reject: "cannot be forwarded"},
	} {
		t.Run("Given an MCP binding that allows "+scenario.name+", when it is created, assert that admission and the gateway agree", func(t *testing.T) {
			template := &AgentTemplate{ObjectMeta: metav1.ObjectMeta{GenerateName: "mcp-allowed-header-", Namespace: namespace}, Spec: AgentTemplateSpec{
				Tools: []ToolBinding{{MCP: &MCPToolBinding{Server: MCPServerReference{Name: "tools"}, AllowedHeaders: []string{scenario.header}}}},
			}}
			err := cl.Create(t.Context(), template)
			require.Equal(t, scenario.reject == "", apia2a.ForwardableHeader(scenario.header))
			if scenario.reject != "" {
				require.ErrorContains(t, err, scenario.reject)
				require.ErrorContains(t, err, "allowedHeaders[0]")
				return
			}
			require.NoError(t, err)
			stored := &AgentTemplate{}
			require.NoError(t, cl.Get(t.Context(), ctrlclient.ObjectKeyFromObject(template), stored))
			require.Equal(t, []string{scenario.header}, stored.Spec.Tools[0].MCP.AllowedHeaders)
		})
	}
	t.Run("Given an MCP binding that allows seventeen headers, when it is created, assert that admission rejects it", func(t *testing.T) {
		headers := make([]string, 17)
		for i := range headers {
			headers[i] = "x-header-" + string(rune('a'+i))
		}
		template := &AgentTemplate{ObjectMeta: metav1.ObjectMeta{GenerateName: "mcp-allowed-header-count-", Namespace: namespace}, Spec: AgentTemplateSpec{
			Tools: []ToolBinding{{MCP: &MCPToolBinding{Server: MCPServerReference{Name: "tools"}, AllowedHeaders: headers}}},
		}}
		require.ErrorContains(t, cl.Create(t.Context(), template), "must have at most 16 items")
	})
}
