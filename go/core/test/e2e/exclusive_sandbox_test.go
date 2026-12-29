package e2e_test

import (
	"testing"
	"time"

	guestpb "github.com/agent-substrate/env/proto/ateenv/v1alpha"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
	"github.com/kagent-dev/kagent/go/core/internal/substrate"
	"github.com/kagent-dev/kagent/go/core/test/e2efixture"
)

// Exclusive: restarting the controller disrupts other clients.
// This test requires an endpoint that survives pod replacement, such as a
// NodePort or ingress; kubectl port-forward terminates with the original pod.
func TestExclusiveSandboxControllerRestart(t *testing.T) {
	f := newSandboxFixture(t)
	instance := f.create(t, 5*time.Minute)
	process, err := f.processes.StartProcess(f.guestContext(instance.Id), &guestpb.StartProcessRequest{
		Command: []string{"sh", "-c", "printf once >> restart-count; sleep 5; printf survived"},
	})
	require.NoError(t, err)
	actor, err := e2efixture.FindSubstrateActor(f.ctx, f.system, f.template.Namespace, substrate.ActorName(instance.Id))
	require.NoError(t, err)
	require.NotNil(t, actor)
	kube := e2efixture.KubeClient(t)
	pods := &corev1.PodList{}
	require.NoError(t, kube.List(f.ctx, pods, ctrlclient.InNamespace(f.template.Namespace), ctrlclient.MatchingLabels{"app.kubernetes.io/component": "controller"}))
	require.NotEmpty(t, pods.Items)
	for i := range pods.Items {
		require.NoError(t, kube.Delete(f.ctx, &pods.Items[i]))
	}
	e2efixture.WaitForControllerPodsTerminated(f.ctx, t, kube)
	require.Eventually(t, func() bool {
		current := &corev1.PodList{}
		if err := kube.List(f.ctx, current, ctrlclient.InNamespace(f.template.Namespace), ctrlclient.MatchingLabels{"app.kubernetes.io/component": "controller"}); err != nil {
			return false
		}
		for _, pod := range current.Items {
			old := false
			for _, previous := range pods.Items {
				old = old || previous.UID == pod.UID
			}
			if old {
				continue
			}
			for _, condition := range pod.Status.Conditions {
				if condition.Type == corev1.PodReady && condition.Status == corev1.ConditionTrue {
					return true
				}
			}
		}
		return false
	}, 90*time.Second, time.Second, "replacement controller did not become ready")
	require.Eventually(t, func() bool {
		response, err := f.client.GetSandbox(f.ctx, &apiv1.GetSandboxRequest{SandboxId: instance.Id})
		return err == nil && response.Sandbox.State == apiv1.RuntimeState_RUNTIME_STATE_READY
	}, 90*time.Second, time.Second)
	after, err := e2efixture.FindSubstrateActor(f.ctx, f.system, f.template.Namespace, substrate.ActorName(instance.Id))
	require.NoError(t, err)
	require.Equal(t, actor.GetMetadata().GetUid(), after.GetMetadata().GetUid(), "controller restart must preserve compute")
	// The replacement controller can become ready before the process's sleep
	// finishes. Observe completion instead of using rollout time as a delay.
	require.Eventually(t, func() bool {
		finished, err := f.processes.GetProcess(f.guestContext(instance.Id), &guestpb.GetProcessRequest{ProcessId: process.ProcessId})
		return err == nil && exitedCleanly(finished)
	}, 10*time.Second, 100*time.Millisecond, "process did not complete after controller replacement")
	require.Equal(t, "once", string(f.read(t, instance.Id, "restart-count")))
}
