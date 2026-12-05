package e2e_test

import (
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	a2atype "github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/kagent-dev/mockllm"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/proto"
	"k8s.io/apimachinery/pkg/util/wait"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"

	kagenta2a "github.com/kagent-dev/kagent/go/api/a2a"
	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
	"github.com/kagent-dev/kagent/go/api/v1alpha3"
	"github.com/kagent-dev/kagent/go/core/test/e2efixture"
)

//go:embed mocks/invoke_access_grant.json
var accessGrantMocks embed.FS

// resumedPhase is the fetch a message to a task waiting on access asks for.
const resumedPhase = "resumed"

func TestAccessRequestReview(t *testing.T) {
	t.Parallel()

	t.Run("Given an egress access request, when the user gets it, assert that it holds their Session's report and its Agent YAML creates a valid EgressPolicy", func(t *testing.T) {
		t.Parallel()
		s := newAccessScenario(t)
		blocked, reported := s.runSession(t, "blocked")
		require.Equal(t, "pending", reported["status"])
		id := fmt.Sprint(reported["id"])

		detail, err := s.accessRequests.GetAccessRequest(s.ctx, &apiv1.GetAccessRequestRequest{AccessRequestId: id})
		require.NoError(t, err)
		got := detail.GetAccessRequest()
		require.Equal(t, s.origin, got.GetKey())
		require.Equal(t, blocked.sessionID, got.GetSessionId())
		sent := s.report("blocked")
		require.Equal(t, []string{sent["target"], sent["reason"]}, []string{got.GetTarget(), got.GetReason()})
		require.True(t, proto.Equal(&apiv1.SessionAccess{CanGrant: true}, got.GetSessionAccess()), "%v", got.GetSessionAccess())
		// The test origin is an in-cluster Service name.
		require.NotEmpty(t, detail.GetWarning())

		policy := &v1alpha3.EgressPolicy{}
		require.NoError(t, yaml.UnmarshalStrict([]byte(detail.GetAgentPolicyYaml()), policy))
		require.Equal(t, []v1alpha3.EgressDestination{{Origin: s.origin}}, policy.Spec.Destinations)
		require.Contains(t, detail.GetAgentPolicyYaml(), "# Then add the policy to Agent kagent/"+s.agent+":")
		require.NoError(t, s.kube.Create(t.Context(), policy))
		t.Cleanup(func() { require.NoError(t, ctrlclient.IgnoreNotFound(s.kube.Delete(context.Background(), policy))) })
	})

	t.Run("Given egress access requests from two Sessions, when the user grants the first and then revokes it, assert that only the first reaches the origin while granted", func(t *testing.T) {
		t.Parallel()
		s := newAccessScenario(t)
		first, firstReported := s.runSession(t, "blocked")
		require.Equal(t, "pending", firstReported["status"])
		second, secondReported := s.runSession(t, "blocked")

		_, err := s.accessRequests.GrantForSession(s.ctx, &apiv1.GrantForSessionRequest{AccessRequestId: fmt.Sprint(firstReported["id"])})
		require.NoError(t, err)
		unblocked := map[string]bool{}
		for _, reported := range []map[string]any{firstReported, secondReported} {
			detail, err := s.accessRequests.GetAccessRequest(s.ctx, &apiv1.GetAccessRequestRequest{AccessRequestId: fmt.Sprint(reported["id"])})
			require.NoError(t, err)
			request := detail.GetAccessRequest()
			require.Empty(t, request.GetSessionAccess().GetDroppedReason())
			unblocked[request.GetSessionId()] = request.GetSessionAccess().GetUnblocked()
		}
		require.Equal(t, map[string]bool{first.sessionID: true, second.sessionID: false}, unblocked)

		listed, err := s.accessRequests.ListSessionGrants(s.ctx, &apiv1.ListSessionGrantsRequest{SessionId: first.sessionID})
		require.NoError(t, err)
		require.Len(t, listed.GetGrants(), 1)
		grant := listed.GetGrants()[0]
		require.Equal(t, [2]string{s.origin, ""}, [2]string{grant.GetKey(), grant.GetDroppedReason()})
		listed, err = s.accessRequests.ListSessionGrants(s.ctx, &apiv1.ListSessionGrantsRequest{SessionId: second.sessionID})
		require.NoError(t, err)
		require.Empty(t, listed.GetGrants())

		// The grant updated the first Session's live Actor; retry until its gateway serves the new policy.
		require.NoError(t, wait.PollUntilContextTimeout(s.ctx, time.Second, time.Minute, true, func(context.Context) (bool, error) {
			_, _, task := first.send(t, "Fetch the test origin. phase=granted")
			return strings.Contains(e2efixture.TaskText(task), "ORIGIN_FETCHED"), nil
		}))
		require.Positive(t, s.requests("granted"))
		require.Equal(t, "pending", s.reportAgain(t, second, "other")["status"], "the second Session must stay blocked")
		require.Zero(t, s.requests("other"))

		_, err = s.accessRequests.RevokeSessionGrant(s.ctx, &apiv1.RevokeSessionGrantRequest{SessionId: first.sessionID, Key: s.origin})
		require.NoError(t, err)
		listed, err = s.accessRequests.ListSessionGrants(s.ctx, &apiv1.ListSessionGrantsRequest{SessionId: first.sessionID})
		require.NoError(t, err)
		require.Empty(t, listed.GetGrants())
		_, err = s.accessRequests.RevokeSessionGrant(s.ctx, &apiv1.RevokeSessionGrantRequest{SessionId: first.sessionID, Key: s.origin})
		require.NoError(t, err, "revoking a removed grant re-applies and succeeds")
		// The revoke updated the first Session's live Actor; retry until its gateway blocks the origin again.
		require.NoError(t, wait.PollUntilContextTimeout(s.ctx, time.Second, time.Minute, true, func(context.Context) (bool, error) {
			_, _, task := first.send(t, "Fetch the test origin. phase=revoked")
			return strings.Contains(e2efixture.TaskText(task), "BLOCKER_REPORTED"), nil
		}))
	})

	t.Run("Given a task waiting on an egress access request, when the user allows it for the Session and sends a message to the task, assert that the task continues and reaches the origin", func(t *testing.T) {
		t.Parallel()
		forEachHarness(t, func(t *testing.T, harness testHarness) {
			if harness.runtimeLabel == "byo-adk" {
				t.Skip("BYO runs the Go ADK executor that the kagent case covers")
			}
			t.Parallel()
			w := newGrantedWait(t, harness)
			_, _, waiting := w.fixture.send(t, w.blocked)
			require.Equal(t, a2atype.TaskStateAuthRequired, waiting.Status.State, e2efixture.TaskText(waiting))
			wait := kagenta2a.ParseAccessRequestWait(waiting.Status.Message)
			require.NotNil(t, wait, "status message = %#v", waiting.Status.Message)
			require.Len(t, wait.Requests, 1)
			require.Equal(t, w.origin, wait.Requests[0].Key)

			_, err := w.accessRequests.GrantForSession(w.ctx, &apiv1.GrantForSessionRequest{AccessRequestId: wait.Requests[0].ID})
			require.NoError(t, err)
			reply := a2atype.NewMessage(a2atype.MessageRoleUser, a2atype.NewTextPart(w.resume))
			reply.TaskID, reply.ContextID = waiting.ID, waiting.ContextID
			response, err := sendResume(t, w.fixture, reply)
			require.NoError(t, err)
			continued, ok := response.(*a2atype.Task)
			require.True(t, ok, "response = %#v", response)
			require.Equal(t, waiting.ID, continued.ID)
			require.Equal(t, a2atype.TaskStateCompleted, continued.Status.State, e2efixture.TaskText(continued))
			require.Contains(t, e2efixture.TaskText(continued), "ORIGIN_FETCHED")
			require.Positive(t, w.requests(resumedPhase), "the granted origin must receive the fetch")
		})
	})
}

// grantedWait is a Session whose blocked prompt reports an ungranted origin and
// whose resume prompt fetches it.
type grantedWait struct {
	fixture         *interactionFixture
	blocked, resume string
	origin          string
	requests        func(string) int
	ctx             context.Context
	accessRequests  apiv1.AccessRequestServiceClient
}

func newGrantedWait(t *testing.T, harness testHarness) grantedWait {
	t.Helper()
	if harness.name == "kagent" {
		s := newAccessScenario(t)
		return grantedWait{
			fixture: newInteractionFixtureForTemplate(t, harness, s.target, s.agent),
			blocked: "Fetch the test origin. phase=blocked", resume: "Fetch the test origin. phase=" + resumedPhase,
			origin: s.origin, requests: s.requests, ctx: s.ctx, accessRequests: s.accessRequests,
		}
	}
	target := interactionTarget(t)
	origin, requests := startEgressDestination(t)
	return grantedWait{
		fixture: newInteractionFixture(t, harness, target, startAccessGrantModel(t, origin)),
		blocked: "Fetch the blocked origin.", resume: "Fetch the granted origin.",
		origin: origin, requests: requests,
		ctx:            metadata.AppendToOutgoingContext(t.Context(), "x-user-id", "e2e"),
		accessRequests: apiv1.NewAccessRequestServiceClient(e2efixture.Conn(t, target)),
	}
}

// startAccessGrantModel serves the Claude and Codex mocks that report origin, then fetch it.
func startAccessGrantModel(t *testing.T, origin string) string {
	t.Helper()
	raw, err := accessGrantMocks.ReadFile("mocks/invoke_access_grant.json")
	require.NoError(t, err)
	command := retriedFetch(origin, resumedPhase)
	encodedCommand, err := json.Marshal(command)
	require.NoError(t, err)
	codexArgs, err := json.Marshal(struct {
		Command     string `json:"cmd"`
		YieldTimeMS int    `json:"yield_time_ms"`
	}{command, 60000})
	require.NoError(t, err)
	encodedCodexArgs, err := json.Marshal(string(codexArgs))
	require.NoError(t, err)
	var config mockllm.Config
	require.NoError(t, json.Unmarshal([]byte(strings.NewReplacer(
		"ACCESS_ORIGIN", origin, `"COMMAND"`, string(encodedCommand), `"CODEX_COMMAND_ARGUMENTS"`, string(encodedCodexArgs),
	).Replace(string(raw))), &config))
	return e2efixture.ReachableModelURL(t, e2efixture.StartMockLLM(t, config))
}

// retriedFetch fetches origin until it answers: a session grant reaches the
// Actor's egress gateway after GrantForSession returns.
func retriedFetch(origin, phase string) string {
	return fmt.Sprintf("for i in $(seq 30); do wget -T 3 -qO- '%s/?phase=%s' && exit 0; sleep 1; done; exit 1", origin, phase)
}

// reportAgain runs a turn in an existing Session and returns its one report_blocker result.
func (s *accessScenario) reportAgain(t *testing.T, fixture *interactionFixture, phase string) map[string]any {
	t.Helper()
	_, _, task := fixture.send(t, "Fetch the test origin. phase="+phase)
	require.Contains(t, e2efixture.TaskText(task), "BLOCKER_REPORTED")
	responses := persistedToolResponses(t, fixture, task.ID, "report_blocker")
	require.Len(t, responses, 1)
	output, ok := responses[0].(map[string]any)["output"].(map[string]any)
	require.True(t, ok, "report_blocker result = %#v", responses[0])
	return output
}
