package e2e_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/wait"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
	"github.com/kagent-dev/kagent/go/core/internal/substrate"
)

// Exclusive: restarting the controller disrupts other clients.
func TestExclusiveScheduledRunControllerRestart(t *testing.T) {
	var releases []func()
	restarted := false
	defer func() {
		for _, release := range releases {
			release()
		}
	}()
	forEachHarness(t, func(t *testing.T, harness testHarness) {
		target := interactionTarget(t)
		modelURL, started, release, calls := startScheduledRecoveryModel(t)
		f := newScheduledFixture(t, harness, target, modelURL, true, 3*time.Minute)
		execution := f.trigger(t)
		select {
		case <-started:
		case <-time.After(time.Minute):
			t.Fatal("scheduled agent did not reach the model before restart")
		}
		execution = f.waitExecution(t, execution.GetId(), apiv1.ScheduledRunExecutionState_SCHEDULED_RUN_EXECUTION_STATE_RUNNING)
		require.NotEmpty(t, execution.GetTaskId())
		releases = append(releases, release)
		// Parallel subtests resume only after the parent returns. Keep setup
		// before this barrier so every execution is running at the shared restart.
		t.Parallel()
		require.True(t, restarted, "shared controller restart did not complete")
		recovered := f.waitExecution(t, execution.GetId(), apiv1.ScheduledRunExecutionState_SCHEDULED_RUN_EXECUTION_STATE_SUCCEEDED)
		require.Equal(t, execution.GetSessionId(), recovered.GetSessionId())
		require.Equal(t, execution.GetTaskId(), recovered.GetTaskId())
		require.EqualValues(t, 1, calls.Load(), "restart must not resend the original prompt")
		f.assertCompletedTask(t, recovered)
	})
	// A subtest filter may select no harnesses. Failed setup must also leave the
	// controller alone; the deferred releases still unblock prepared executions.
	if len(releases) == 0 || t.Failed() {
		return
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	kube := interactionKubeClient(t)
	pods := &corev1.PodList{}
	require.NoError(t, kube.List(ctx, pods, ctrlclient.InNamespace("kagent"), ctrlclient.MatchingLabels{"app.kubernetes.io/component": "controller"}))
	require.Len(t, pods.Items, 1, "restart test requires a single controller replica")
	old := pods.Items[0]
	require.NoError(t, kube.Delete(ctx, &old))
	require.NoError(t, wait.PollUntilContextTimeout(ctx, time.Second, 90*time.Second, true, func(ctx context.Context) (bool, error) {
		current := &corev1.PodList{}
		if err := kube.List(ctx, current, ctrlclient.InNamespace("kagent"), ctrlclient.MatchingLabels{"app.kubernetes.io/component": "controller"}); err != nil {
			return false, err
		}
		for _, pod := range current.Items {
			if pod.UID == old.UID {
				continue
			}
			for _, condition := range pod.Status.Conditions {
				if condition.Type == corev1.PodReady && condition.Status == corev1.ConditionTrue {
					return true, nil
				}
			}
		}
		return false, nil
	}), "wait for replacement controller")
	newControllerConn(t, interactionTarget(t))
	restarted = true
}

// Exclusive: deleting an actor worker can interfere with other cluster tests.
func TestExclusiveScheduledRunContinuesAfterWorkerLoss(t *testing.T) {
	forEachHarness(t, func(t *testing.T, harness testHarness) {
		target := interactionTarget(t)
		const blockedPrompt = "Wait for the incident status"
		const followup = "What is 3+3?"
		url, entered, recalled := scheduledInterruptionModel(t, blockedPrompt, followup)
		f := newScheduledFixture(t, harness, target, url, true, 2*time.Minute)
		first := f.runInConversation(t, "What is 2+2?", 2*time.Minute, apiv1.ScheduledRunExecutionState_SCHEDULED_RUN_EXECUTION_STATE_SUCCEEDED)
		f.assertCompletedTask(t, first)
		active := f.runInConversation(t, blockedPrompt, 2*time.Minute, apiv1.ScheduledRunExecutionState_SCHEDULED_RUN_EXECUTION_STATE_RUNNING)
		select {
		case <-entered:
		case <-time.After(time.Minute):
			t.Fatal("scheduled task never reached the blocking model")
		}
		namespace, name := f.schedule.Agent.Namespace, substrate.ActorName(first.SessionId)
		actor, err := findSubstrateActor(f.ctx, f.system, namespace, name)
		require.NoError(t, err)
		require.NotNil(t, actor)
		crashActorWorker(t, f.ctx, f.system, namespace, name, actor)
		_, err = f.sessions.RevertSession(f.ctx, &apiv1.RevertSessionRequest{SessionId: first.SessionId})
		require.NoError(t, err)
		f.waitExecution(t, active.Id, apiv1.ScheduledRunExecutionState_SCHEDULED_RUN_EXECUTION_STATE_FAILED)
		last := f.runInConversation(t, followup, 2*time.Minute, apiv1.ScheduledRunExecutionState_SCHEDULED_RUN_EXECUTION_STATE_SUCCEEDED)
		require.Equal(t, first.SessionId, last.SessionId)
		require.True(t, recalled.Load(), "the resumed model must see the answer in the last durable snapshot")
	})
}
