package adkconfig

import (
	"testing"

	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	configv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/config/v1"
	"github.com/kagent-dev/kagent/go/api/v1alpha3"
)

func TestAddRemoteMCPServerPreservesBindingApproval(t *testing.T) {
	tests := []struct {
		name     string
		protocol v1alpha3.RemoteMCPServerProtocol
		assert   func(*testing.T, *configv1.ADKAgentConfig)
	}{
		{
			name:     "streamable HTTP",
			protocol: v1alpha3.RemoteMCPServerProtocolStreamableHttp,
			assert: func(t *testing.T, config *configv1.ADKAgentConfig) {
				require.Len(t, config.HttpTools, 1)
				require.Equal(t, "github", config.HttpTools[0].GetName())
				require.True(t, config.HttpTools[0].RequireApproval)
				require.Nil(t, config.HttpTools[0].Tools)
			},
		},
		{
			name:     "SSE with exposure filter",
			protocol: v1alpha3.RemoteMCPServerProtocolSse,
			assert: func(t *testing.T, config *configv1.ADKAgentConfig) {
				require.Len(t, config.SseTools, 1)
				require.Equal(t, "github", config.SseTools[0].GetName())
				require.True(t, config.SseTools[0].RequireApproval)
				require.Equal(t, []string{"write"}, config.SseTools[0].Tools)
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			config := &configv1.ADKAgentConfig{}
			server := &v1alpha3.RemoteMCPServer{ObjectMeta: metav1.ObjectMeta{Name: "github"}, Spec: v1alpha3.RemoteMCPServerSpec{
				URL: "https://mcp.example.test", Protocol: test.protocol,
			}}
			var tools []string
			if test.protocol == v1alpha3.RemoteMCPServerProtocolSse {
				tools = []string{"write"}
			}

			err := (&Builder{}).addRemoteMCPServer(config, server, tools, true, nil, nil)
			require.NoError(t, err)
			test.assert(t, config)
		})
	}
}

func TestAddRemoteMCPServerTokenPassthrough(t *testing.T) {
	config := &configv1.ADKAgentConfig{}
	for _, protocol := range []v1alpha3.RemoteMCPServerProtocol{v1alpha3.RemoteMCPServerProtocolStreamableHttp, v1alpha3.RemoteMCPServerProtocolSse} {
		server := &v1alpha3.RemoteMCPServer{Spec: v1alpha3.RemoteMCPServerSpec{
			URL: "https://mcp.example.test", Protocol: protocol, TokenPassthrough: new(true),
		}}
		require.NoError(t, (&Builder{}).addRemoteMCPServer(config, server, nil, false, nil, nil))
	}
	require.True(t, config.HttpTools[0].TokenPassthrough)
	require.True(t, config.SseTools[0].TokenPassthrough)
}

func TestAddRemoteMCPServerAllowedHeaders(t *testing.T) {
	config := &configv1.ADKAgentConfig{}
	for _, protocol := range []v1alpha3.RemoteMCPServerProtocol{v1alpha3.RemoteMCPServerProtocolStreamableHttp, v1alpha3.RemoteMCPServerProtocolSse} {
		server := &v1alpha3.RemoteMCPServer{Spec: v1alpha3.RemoteMCPServerSpec{URL: "https://mcp.example.test", Protocol: protocol}}
		require.NoError(t, (&Builder{}).addRemoteMCPServer(config, server, nil, false, []string{"X-Tenant-Id"}, nil))
	}
	require.Equal(t, []string{"X-Tenant-Id"}, config.HttpTools[0].AllowedHeaders)
	require.Equal(t, []string{"X-Tenant-Id"}, config.SseTools[0].AllowedHeaders)
}
