package e2e_test

import (
	"strings"
	"testing"

	a2atype "github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2apb/v1/pbconv"
	"github.com/stretchr/testify/require"

	"github.com/kagent-dev/kagent/go/core/test/e2efixture"
)

// Exclusive: each resume is one unretried send bounded by the discovery parking
// timeout, so restore latency from concurrent load would look like the bug.
func TestExclusiveSlowMCPDiscoveryDoesNotBlockResume(t *testing.T) {
	for _, slow := range []string{"tools/list", "GET"} {
		t.Run("Given slow "+strings.ReplaceAll(slow, "/", " ")+", when an agent becomes ready and resumes repeatedly, assert that discovery waits until invocation", func(t *testing.T) {
			target := interactionTarget(t)
			harness := testHarness{name: "kagent", runtimeLabel: "kagent"}
			url, runtimeDiscovery := startSlowMCPServer(t, slow)
			template, _ := createMCPInteractionTemplate(t, harness, url, false, nil)
			require.Zero(t, runtimeDiscovery.Load(), "golden runtime readiness must not depend on MCP discovery")
			fixture := newInteractionFixtureForTemplate(t, harness, target, template)
			for turn := range 2 {
				if turn > 0 {
					assertActorSuspended(t, fixture)
				}
				// Use one SendMessage call: retries would hide a parking timeout.
				_, request := e2efixture.NewMessageRequest(t, "Add 3 and 5 using the configured MCP server.")
				request.Message.ContextId = fixture.sessionID
				request.Tenant = fixture.tenant
				response, err := fixture.client.SendMessage(fixture.ctx, request)
				require.NoError(t, err, "slow MCP discovery must not make the router reject a restore")
				result, err := pbconv.FromProtoSendMessageResponse(response)
				require.NoError(t, err)
				task, ok := result.(*a2atype.Task)
				require.True(t, ok, "A2A response = %T, want Task", result)
				require.Equal(t, a2atype.TaskStateCompleted, task.Status.State, e2efixture.TaskText(task))
				require.Contains(t, e2efixture.TaskText(task), "result is 8")
			}
			require.Positive(t, runtimeDiscovery.Load(), "successful invocations must actually discover the slow server")
		})
	}
}
