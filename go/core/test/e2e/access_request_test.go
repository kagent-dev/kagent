package e2e_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	a2atype "github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/metadata"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
	"github.com/kagent-dev/kagent/go/core/test/e2efixture"
)

func TestAgentRequestsUngrantedOrigin(t *testing.T) {
	// Given an Agent without a grant for a test origin, when each of two Sessions
	// fails to fetch it and calls report_blocker, assert that each gets its own
	// pending egress access request and the origin never receives a request.
	t.Parallel()
	s := newAccessScenario(t)
	_, first := s.runSession(t, "blocked")
	require.Equal(t, "egress", first["kind"])
	require.Equal(t, "pending", first["status"])
	require.Equal(t, s.origin+" is not granted to this agent. Tell the user what you need and end your turn. The user will tell you when to try again.", first["message"])
	_, err := uuid.Parse(fmt.Sprint(first["id"]))
	require.NoError(t, err, "access request ID")

	_, second := s.runSession(t, "blocked")
	require.NotEqual(t, first["id"], second["id"], "an access request belongs to one Session")
	delete(first, "id")
	delete(second, "id")
	require.Equal(t, first, second)
	require.Zero(t, s.requests("blocked"), "the ungranted origin must not receive the fetch")
}

// accessScenario is an Agent without a grant for a test origin. Its scripted model
// fetches the origin named by the prompt's phase, and reports a blocker when the fetch fails.
type accessScenario struct {
	ctx            context.Context
	target         string
	agent          string
	origin         string
	requests       func(string) int
	kube           ctrlclient.Client
	accessRequests apiv1.AccessRequestServiceClient
}

func newAccessScenario(t *testing.T) *accessScenario {
	t.Helper()
	s := &accessScenario{
		ctx:    metadata.AppendToOutgoingContext(t.Context(), "x-user-id", "e2e"),
		target: interactionTarget(t), kube: e2efixture.KubeClient(t),
	}
	s.origin, s.requests = startEgressDestination(t)
	modelURL := startScriptedModel(t, func(request discoveryModelRequest) (string, any, string, error) {
		if names := request.toolNames(); !slices.Contains(names, "bash") || !slices.Contains(names, "report_blocker") {
			return "", nil, "", fmt.Errorf("model tools %v need bash and report_blocker", names)
		}
		_, phase, ok := strings.Cut(request.lastUser(), "phase=")
		if !ok {
			return "", nil, "", fmt.Errorf("prompt %q has no phase", request.lastUser())
		}
		results := request.toolResults(true)
		fetched, ran := results["bash"]
		switch _, reported := results["report_blocker"]; {
		case !ran:
			return "bash", map[string]string{"command": s.command(phase)}, "", nil
		case strings.Contains(fetched, "EGRESS_DESTINATION_REACHED"):
			return "", nil, "ORIGIN_FETCHED", nil
		case !reported:
			return "report_blocker", s.report(phase), "", nil
		default:
			return "", nil, "BLOCKER_REPORTED", nil
		}
	})
	// The scripted model answers without streaming, which this ModelConfig requests.
	s.agent = createMCPDiscoveryTemplate(t, modelURL)
	s.accessRequests = apiv1.NewAccessRequestServiceClient(e2efixture.Conn(t, s.target))
	return s
}

func (s *accessScenario) command(phase string) string {
	if phase == resumedPhase {
		return retriedFetch(s.origin, phase)
	}
	return fmt.Sprintf("wget -T 5 -qO- '%s/?phase=%s'", s.origin, phase)
}

func (s *accessScenario) report(phase string) map[string]string {
	return map[string]string{
		"target": s.origin + "/?phase=" + phase, "action": s.command(phase),
		"error": "wget: download timed out", "reason": "The task reads the test origin.",
	}
}

// send runs one turn in a new Session of the Agent. Its report leaves the task waiting on access.
func (s *accessScenario) send(t *testing.T, phase string) (*interactionFixture, *a2atype.Task) {
	t.Helper()
	fixture := newInteractionFixtureForTemplate(t, testHarness{name: "kagent"}, s.target, s.agent)
	_, _, task := fixture.send(t, "Fetch the test origin. phase="+phase)
	require.Equal(t, a2atype.TaskStateAuthRequired, task.Status.State, e2efixture.TaskText(task))
	return fixture, task
}

// runSession runs a turn whose fetch fails and returns its one report_blocker result.
func (s *accessScenario) runSession(t *testing.T, phase string) (*interactionFixture, map[string]any) {
	t.Helper()
	fixture, task := s.send(t, phase)
	require.Contains(t, e2efixture.TaskText(task), "BLOCKER_REPORTED")
	responses := persistedToolResponses(t, fixture, task.ID, "report_blocker")
	require.Len(t, responses, 1, "the task must persist one report_blocker result")
	output, ok := responses[0].(map[string]any)["output"].(map[string]any)
	require.True(t, ok, "report_blocker result = %#v", responses[0])
	return fixture, output
}
