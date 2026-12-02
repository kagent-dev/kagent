package e2e_test

import (
	"embed"
	"fmt"
	"slices"
	"strings"
	"testing"

	a2atype "github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	kagenta2a "github.com/kagent-dev/kagent/go/api/a2a"
	"github.com/kagent-dev/kagent/go/core/test/e2efixture"
)

//go:embed mocks/invoke_access_wait.json
var accessWaitMocks embed.FS

// accessWaitFollowUp redirects the agent without granting access.
const accessWaitFollowUp = "Continue without that origin."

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

func TestBlockedTurnWaitsOnAccess(t *testing.T) {
	// Given an Agent whose turn reports an ungranted origin, when the turn ends and
	// the person then sends a plain message to its task, assert that the task waits
	// on the access request and the message continues it to completion.
	t.Parallel()
	forEachHarness(t, func(t *testing.T, harness testHarness) {
		if harness.runtimeLabel == "byo-adk" {
			t.Skip("BYO runs the Go ADK executor that the kagent case covers")
		}
		t.Parallel()
		fixture, prompt := newAccessWaitFixture(t, harness)
		_, _, waiting := fixture.send(t, prompt)
		require.Equal(t, a2atype.TaskStateAuthRequired, waiting.Status.State, e2efixture.TaskText(waiting))
		wait := kagenta2a.ParseAccessRequestWait(waiting.Status.Message)
		require.NotNil(t, wait, "status message = %#v", waiting.Status.Message)
		require.Len(t, wait.Requests, 1)
		request := wait.Requests[0]
		require.Equal(t, "egress", request.Kind)
		require.NotEmpty(t, request.Key)
		_, err := uuid.Parse(request.ID)
		require.NoError(t, err, "access request ID")
		require.Contains(t, e2efixture.TaskText(waiting), "is waiting on access to "+request.Key)

		reply := a2atype.NewMessage(a2atype.MessageRoleUser, a2atype.NewTextPart(accessWaitFollowUp))
		reply.TaskID, reply.ContextID = waiting.ID, waiting.ContextID
		response, err := sendResume(t, fixture, reply)
		require.NoError(t, err)
		continued, ok := response.(*a2atype.Task)
		require.True(t, ok, "response = %#v", response)
		require.Equal(t, waiting.ID, continued.ID)
		require.Equal(t, a2atype.TaskStateCompleted, continued.Status.State, e2efixture.TaskText(continued))
		require.Contains(t, e2efixture.TaskText(continued), "ACCESS_WAIT_CONTINUED")
	})
}

// newAccessWaitFixture starts a Session whose model reports a blocker for its
// prompt, then answers accessWaitFollowUp with ACCESS_WAIT_CONTINUED.
func newAccessWaitFixture(t *testing.T, harness testHarness) (*interactionFixture, string) {
	t.Helper()
	target := interactionTarget(t)
	if harness.name == "kagent" {
		s := newAccessScenario(t)
		return newInteractionFixtureForTemplate(t, harness, target, s.agent), "Fetch the test origin. phase=wait"
	}
	modelURL := e2efixture.ReachableModelURL(t, startMockLLMServer(t, accessWaitMocks, "mocks/invoke_access_wait.json"))
	return newInteractionFixture(t, harness, target, modelURL), "Fetch the blocked origin."
}

// accessScenario is an Agent without a grant for a test origin. Its scripted model
// fetches the origin named by the prompt's phase, and reports a blocker when the fetch fails.
type accessScenario struct {
	target   string
	agent    string
	origin   string
	requests func(string) int
}

func newAccessScenario(t *testing.T) *accessScenario {
	t.Helper()
	s := &accessScenario{target: interactionTarget(t)}
	s.origin, s.requests = startEgressDestination(t)
	modelURL := startScriptedModel(t, func(request discoveryModelRequest) (string, any, string, error) {
		if names := request.toolNames(); !slices.Contains(names, "bash") || !slices.Contains(names, "report_blocker") {
			return "", nil, "", fmt.Errorf("model tools %v need bash and report_blocker", names)
		}
		if strings.Contains(request.lastUser(), accessWaitFollowUp) {
			return "", nil, "ACCESS_WAIT_CONTINUED", nil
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
	return s
}

func (s *accessScenario) command(phase string) string {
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
