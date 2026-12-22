package e2e_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	a2atype "github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/kagent-dev/mockllm"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"k8s.io/apimachinery/pkg/util/wait"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
	"github.com/kagent-dev/kagent/go/api/v1alpha3"
	"github.com/kagent-dev/kagent/go/core/internal/substrate"
	"github.com/kagent-dev/kagent/go/core/test/e2efixture"
)

const (
	upgradeContinuationPrompt = "What was the answer before the upgrade?"
	upgradedSystemPrompt      = "Reply briefly. session-upgrade-prompt-marker"
)

// An explicit upgrade moves an existing Session to the Agent's newer revision
// on the same Actor: the next turn runs with the new prompt and still sees the
// conversation from before the upgrade.
func TestSessionUpgrade(t *testing.T) {
	t.Parallel()
	target := interactionTarget(t)
	forEachHarness(t, func(t *testing.T, harness testHarness) {
		kube := e2efixture.KubeClient(t)
		templateName := createInteractionTemplate(t, harness, startUpgradeMemoryMock(t))
		fixture := newInteractionFixtureForTemplate(t, harness, target, templateName)
		_, _, task := fixture.send(t, "What is 2+2?")
		require.Equal(t, a2atype.TaskStateCompleted, task.Status.State, "task failed: %s", e2efixture.TaskText(task))
		assertActorSuspended(t, fixture)
		read, err := fixture.sessions.GetSession(fixture.ctx, &apiv1.GetSessionRequest{SessionId: fixture.sessionID})
		require.NoError(t, err)
		before := read.GetSession()
		require.Empty(t, before.GetAvailableRevision(), "a Session on the Agent's current revision has nothing to upgrade to")
		actorBefore, err := e2efixture.FindSubstrateActor(fixture.ctx, fixture.system, "", substrate.ActorName(fixture.sessionID))
		require.NoError(t, err)
		require.NotNil(t, actorBefore)

		template := &v1alpha3.AgentTemplate{}
		require.NoError(t, kube.Get(t.Context(), ctrlclient.ObjectKey{Namespace: "kagent", Name: templateName}, template))
		template.Spec.SystemPrompt = upgradedSystemPrompt
		require.NoError(t, kube.Update(t.Context(), template))
		var available string
		require.NoError(t, wait.PollUntilContextTimeout(fixture.ctx, time.Second, 2*time.Minute, true, func(ctx context.Context) (bool, error) {
			current, err := fixture.sessions.GetSession(ctx, &apiv1.GetSessionRequest{SessionId: fixture.sessionID})
			if err != nil {
				return false, err
			}
			require.Equal(t, before.GetPreparedRevision(), current.GetSession().GetPreparedRevision(), "an Agent edit must not move an existing Session")
			available = current.GetSession().GetAvailableRevision()
			return available != "", nil
		}), "the edited Agent's revision never became available to the Session")

		upgraded := upgradeIdleSession(t, fixture)

		require.Equal(t, available, upgraded.GetPreparedRevision())
		require.Empty(t, upgraded.GetAvailableRevision())
		require.Equal(t, apiv1.RuntimeState_RUNTIME_STATE_READY, upgraded.GetState())
		actorAfter, err := e2efixture.FindSubstrateActor(fixture.ctx, fixture.system, "", substrate.ActorName(fixture.sessionID))
		require.NoError(t, err)
		require.NotNil(t, actorAfter)
		require.Equal(t, actorBefore.GetMetadata().GetUid(), actorAfter.GetMetadata().GetUid(), "an upgrade must keep the Session's Actor")
		require.NotEqual(t, actorBefore.GetActorTemplate().GetName(), actorAfter.GetActorTemplate().GetName())
		// The mock rejects this turn unless it carries the new prompt and the earlier answer.
		_, _, continued := fixture.send(t, upgradeContinuationPrompt)
		require.Equal(t, a2atype.TaskStateCompleted, continued.Status.State, "task after upgrade failed: %s", e2efixture.TaskText(continued))
		require.Contains(t, e2efixture.TaskText(continued), "The answer is 4.")
	})
}

// startUpgradeMemoryMock answers the continuation prompt only when the request
// carries both the upgraded system prompt and the conversation before it.
func startUpgradeMemoryMock(t *testing.T) string {
	t.Helper()
	fixture, err := interactionMocks.ReadFile("mocks/invoke_agent.json")
	require.NoError(t, err)
	var config, continuation mockllm.Config
	require.NoError(t, json.Unmarshal(fixture, &config))
	require.NoError(t, json.Unmarshal(bytes.ReplaceAll(fixture, []byte("What is 2+2?"), []byte(upgradeContinuationPrompt)), &continuation))
	config.OpenAI = append(config.OpenAI, continuation.OpenAI...)
	config.OpenAIResponse = append(config.OpenAIResponse, continuation.OpenAIResponse...)
	config.Anthropic = append(config.Anthropic, continuation.Anthropic...)
	recorder := startModelRecorder(t, mockLLMProxy(t, e2efixture.StartMockLLM(t, config)), func(body []byte) error {
		if !bytes.Contains(body, []byte(upgradeContinuationPrompt)) {
			return nil
		}
		if !bytes.Contains(body, []byte("The answer is 4.")) {
			return errors.New("upgraded runtime lost the conversation")
		}
		if !bytes.Contains(body, []byte("session-upgrade-prompt-marker")) {
			return errors.New("upgraded runtime did not use the new system prompt")
		}
		return nil
	})
	return e2efixture.ReachableModelURL(t, recorder.URL)
}

// upgradeIdleSession upgrades the fixture's Session, repeating the call while
// idle suspension still owns the Session or the upgrade is pending.
func upgradeIdleSession(t *testing.T, fixture *interactionFixture) *apiv1.Session {
	t.Helper()
	var upgraded *apiv1.Session
	var lastErr error
	pollErr := wait.PollUntilContextTimeout(fixture.ctx, time.Second, 2*time.Minute, true, func(ctx context.Context) (bool, error) {
		response, err := fixture.sessions.UpgradeSession(ctx, &apiv1.UpgradeSessionRequest{SessionId: fixture.sessionID})
		lastErr = err
		switch status.Code(err) {
		case codes.OK:
			upgraded = response.GetSession()
			return true, nil
		case codes.Aborted, codes.FailedPrecondition, codes.Unavailable:
			// Idle suspension may still own or be settling the Session, and a
			// pending upgrade is continued by repeating the call.
			return false, nil
		default:
			return false, err
		}
	})
	require.NoError(t, pollErr, "upgrade did not complete; last error: %v", lastErr)
	return upgraded
}
