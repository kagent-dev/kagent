package e2e_test

import (
	"bytes"
	"testing"

	a2atype "github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/metadata"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/kagent-dev/kagent/go/api/v1alpha3"
)

func TestMCPAllowedHeaders(t *testing.T) {
	t.Parallel()
	target := interactionTarget(t)
	forEachHarness(t, func(t *testing.T, harness testHarness) {
		if harness.name == codexE2EHarness || harness.name == claudeE2EHarness {
			t.Run("Given a native Harness, when an Agent binds an MCP server with allowedHeaders, assert that the Agent is incompatible", func(t *testing.T) {
				kube := interactionKubeClient(t)
				model := harness.createModel(t, kube, "http://127.0.0.1:1/v1", nil)
				server := &v1alpha3.RemoteMCPServer{
					ObjectMeta: metav1.ObjectMeta{GenerateName: "allowed-headers-mcp-", Namespace: "kagent"},
					Spec: v1alpha3.RemoteMCPServerSpec{
						Description: "MCP allowedHeaders E2E fixture",
						Protocol:    v1alpha3.RemoteMCPServerProtocolStreamableHttp,
						URL:         "http://127.0.0.1:1/mcp",
					},
				}
				require.NoError(t, kube.Create(t.Context(), server))
				deleteOnCleanup(t, kube, server)
				template := &v1alpha3.AgentTemplate{
					ObjectMeta: metav1.ObjectMeta{GenerateName: "allowed-headers-", Namespace: "kagent", Labels: harness.labels()},
					Spec: v1alpha3.AgentTemplateSpec{
						ModelConfig:  &v1alpha3.ModelConfigReference{Name: model.Name},
						SystemPrompt: "Use the configured MCP tool.",
						Tools: []v1alpha3.ToolBinding{{MCP: &v1alpha3.MCPToolBinding{
							Server:         v1alpha3.MCPServerReference{Name: server.Name},
							AllowedHeaders: []string{"X-E2E-Tenant"},
						}}},
					},
				}
				require.NoError(t, kube.Create(t.Context(), template))
				deleteOnCleanup(t, kube, template)
				agent := &v1alpha3.Agent{
					ObjectMeta: metav1.ObjectMeta{Name: template.Name, Namespace: template.Namespace},
					Spec: v1alpha3.AgentSpec{
						Template:   v1alpha3.AgentTemplateSource{Ref: &corev1.LocalObjectReference{Name: template.Name}},
						HarnessRef: corev1.LocalObjectReference{Name: harness.name},
					},
				}
				require.NoError(t, kube.Create(t.Context(), agent))
				deleteOnCleanup(t, kube, agent)

				compatible := waitForIncompatible(t, kube, agent)

				require.Contains(t, compatible.Message, "does not support allowedHeaders")
			})
			return
		}
		t.Run("Given an MCP binding that allows X-E2E-Tenant, when a caller sends it and an unlisted header, assert that only the allowed header reaches the tool call", func(t *testing.T) {
			url, mock := startMCPMock(t)
			server := &v1alpha3.RemoteMCPServer{
				ObjectMeta: metav1.ObjectMeta{GenerateName: "allowed-headers-mcp-", Namespace: "kagent"},
				Spec: v1alpha3.RemoteMCPServerSpec{
					Description: "MCP allowedHeaders E2E fixture",
					Protocol:    v1alpha3.RemoteMCPServerProtocolStreamableHttp,
					URL:         url,
				},
			}
			template, _ := createMCPReferenceTemplate(t, harness, server, v1alpha3.MCPToolBinding{AllowedHeaders: []string{"X-E2E-Tenant"}})
			fixture := newInteractionFixtureForTemplate(t, harness, target, template)
			fixture.ctx = metadata.AppendToOutgoingContext(fixture.ctx, "x-e2e-tenant", "amber", "x-e2e-unlisted", "withheld")

			_, _, task := fixture.send(t, "Add 3 and 5 using the configured MCP server.")

			require.Equal(t, a2atype.TaskStateCompleted, task.Status.State)
			toolCalls := 0
			for _, request := range mock.Requests() {
				if bytes.Contains(request.Body, []byte(`"method":"tools/call"`)) {
					toolCalls++
					require.Equal(t, "amber", request.Headers.Get("X-E2E-Tenant"))
					require.Empty(t, request.Headers.Values("X-E2E-Unlisted"))
				}
			}
			require.Positive(t, toolCalls, "the runtime must call the MCP tool")
		})
	})
}
