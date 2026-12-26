package e2e_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	a2atype "github.com/a2aproject/a2a-go/v2/a2a"
	a2apb "github.com/a2aproject/a2a-go/v2/a2apb/v1"
	"github.com/stretchr/testify/require"
	ateapipb "go.ate.dev/substrate/api/ateapi/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
	"github.com/kagent-dev/kagent/go/api/v1alpha3"
	"github.com/kagent-dev/kagent/go/core/internal/substrate"
	"github.com/kagent-dev/kagent/go/core/test/e2efixture"
)

// The Go ADK startup delay reproduces the router timeout independently of the
// model protocol. Ordinary deletion of the stuck actor must not wait for resume
// recovery. The installed Harness is left intact.
func TestSessionDeletionAfterInterruptedResume(t *testing.T) {
	t.Parallel()
	target := interactionTarget(t)
	kube := e2efixture.KubeClient(t)
	base := &v1alpha3.Harness{}
	require.NoError(t, kube.Get(t.Context(), ctrlclient.ObjectKey{Namespace: "kagent", Name: "kagent"}, base))
	harness := &v1alpha3.Harness{
		ObjectMeta: metav1.ObjectMeta{GenerateName: "interrupted-resume-", Namespace: "kagent"},
		Spec:       *base.Spec.DeepCopy(),
	}
	// The golden actor boots normally and snapshots the marker. Restored startup
	// exceeds the E2E fixture's 5s parking budget and 10s backend timeout.
	harness.Spec.Workload.Command = []string{"/bin/sh", "-c"}
	harness.Spec.Workload.Args = []string{`if [ -f /data/interrupted-resume ]; then sleep 15; fi; touch /data/interrupted-resume; exec /app`}
	require.NoError(t, kube.Create(t.Context(), harness))
	t.Cleanup(func() {
		if err := kube.Delete(context.Background(), harness); err != nil && !apierrors.IsNotFound(err) {
			t.Errorf("delete interrupted-resume Harness: %v", err)
		}
	})
	model := e2efixture.CreateOpenAIModel(t, kube, startInteractionMock(t), nil)
	template := &v1alpha3.AgentTemplate{
		ObjectMeta: metav1.ObjectMeta{GenerateName: "interrupted-resume-", Namespace: "kagent"},
		Spec: v1alpha3.AgentTemplateSpec{
			ModelConfig: &v1alpha3.ModelConfigReference{Name: model.Name}, SystemPrompt: "Reply briefly.",
		},
	}
	e2efixture.CreateAgent(t, kube, template, harness.Name)
	fixture := newInteractionFixtureForHarnessTemplate(t, target, harness.Name, template.Name)
	actorName := substrate.ActorName(fixture.sessionID)
	initial, err := e2efixture.FindSubstrateActor(fixture.ctx, fixture.system, "kagent", actorName)
	require.NoError(t, err)
	require.NotNil(t, initial)
	require.Equal(t, ateapipb.ActorState_ACTOR_STATE_SUSPENDED, initial.GetStatus().GetState())

	_, request := e2efixture.NewMessageRequest(t, "Reply OK")
	request.Tenant, request.Message.ContextId = fixture.tenant, fixture.sessionID
	// Let the router interrupt resume; the client's deadline must not cause it.
	sendCtx, cancel := context.WithTimeout(fixture.ctx, time.Minute)
	defer cancel()
	_, err = fixture.client.SendMessage(sendCtx, request)
	require.NoError(t, sendCtx.Err(), "router timeout must precede the client deadline")
	require.True(t, e2efixture.SendNotAccepted(err), "resume must fail before accepting the message: %v", err)
	stuck, err := e2efixture.FindSubstrateActor(fixture.ctx, fixture.system, "kagent", actorName)
	require.NoError(t, err)
	require.NotNil(t, stuck)
	require.Equal(t, ateapipb.ActorState_ACTOR_STATE_RESUMING, stuck.GetStatus().GetState())
	current, err := fixture.sessions.GetSession(fixture.ctx, &apiv1.GetSessionRequest{SessionId: fixture.sessionID})
	require.NoError(t, err)
	require.Equal(t, apiv1.RuntimeState_RUNTIME_STATE_READY, current.GetSession().GetState())
	t.Logf("message timeout left actor kagent/%s in RESUMING; deleting Session %s", actorName, fixture.sessionID)

	// Resume recovery may already hold the actor. Deletion must make it yield
	// within seconds, not after its retry budget.
	var deleted *apiv1.DeleteSessionResponse
	require.NoError(t, wait.PollUntilContextTimeout(fixture.ctx, 100*time.Millisecond, 10*time.Second, true, func(ctx context.Context) (bool, error) {
		var err error
		deleted, err = fixture.sessions.DeleteSession(ctx, &apiv1.DeleteSessionRequest{SessionId: fixture.sessionID})
		if status.Code(err) != codes.Unavailable {
			return err == nil, err
		}
		// Retry only while the actor is stuck or being deleted. A transition
		// through RUNNING or SUSPENDED means recovery did not yield.
		actor, readErr := e2efixture.FindSubstrateActor(ctx, fixture.system, "kagent", actorName)
		if readErr != nil {
			return false, readErr
		}
		if state := actor.GetStatus().GetState(); actor != nil && state != ateapipb.ActorState_ACTOR_STATE_RESUMING && state != ateapipb.ActorState_ACTOR_STATE_DELETING {
			return false, fmt.Errorf("unexpected actor state %s during deletion: %w", state, err)
		}
		return false, nil
	}), "deleting a session whose actor is stuck RESUMING must succeed within seconds")
	require.Equal(t, apiv1.RuntimeState_RUNTIME_STATE_DELETED, deleted.GetSession().GetState())
	_, err = fixture.sessions.GetSession(fixture.ctx, &apiv1.GetSessionRequest{SessionId: fixture.sessionID})
	require.Equal(t, codes.NotFound, status.Code(err))
	actor, err := e2efixture.FindSubstrateActor(fixture.ctx, fixture.system, "kagent", actorName)
	require.NoError(t, err)
	require.Nil(t, actor)
}

func TestCanceledSendReleasesRuntimeCapacity(t *testing.T) {
	t.Parallel()
	const blockedMessageID = "cancel-before-task-admission"
	for _, scenario := range []struct {
		name           string
		state          ateapipb.ActorState
		streaming      bool
		immediateRetry bool
	}{
		{name: "Given a restoring actor, when a streaming send is canceled, assert that the actor suspends without another send", state: ateapipb.ActorState_ACTOR_STATE_RESUMING, streaming: true},
		{name: "Given a just-ready actor, when a unary send is canceled, assert that the actor suspends without another send", state: ateapipb.ActorState_ACTOR_STATE_RUNNING},
		{name: "Given a canceled send, when the user retries immediately, assert that exactly one turn completes", state: ateapipb.ActorState_ACTOR_STATE_RUNNING, immediateRetry: true},
		{name: "Given a send canceled while restoring, when the user retries immediately, assert that exactly one turn completes", state: ateapipb.ActorState_ACTOR_STATE_RESUMING, immediateRetry: true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			t.Parallel()
			kube := e2efixture.KubeClient(t)
			base := &v1alpha3.Harness{}
			require.NoError(t, kube.Get(t.Context(), ctrlclient.ObjectKey{Namespace: "kagent", Name: "byo-e2e"}, base))
			harness := &v1alpha3.Harness{ObjectMeta: metav1.ObjectMeta{GenerateName: "cancel-send-", Namespace: "kagent"}, Spec: *base.Spec.DeepCopy()}
			harness.Spec.Workload.Args = []string{"--block-message-id=" + blockedMessageID}
			if scenario.state == ateapipb.ActorState_ACTOR_STATE_RESUMING {
				// Delay only restored startup, so cancellation lands while RESUMING
				// without waiting for the router's timeout.
				harness.Spec.Workload.Command = []string{"/bin/sh", "-c"}
				harness.Spec.Workload.Args = []string{`if [ -f /data/cancel-resume ]; then sleep 2; fi; touch /data/cancel-resume; exec /app --block-message-id=` + blockedMessageID}
			}
			require.NoError(t, kube.Create(t.Context(), harness))
			t.Cleanup(func() {
				if err := kube.Delete(context.Background(), harness); err != nil && !apierrors.IsNotFound(err) {
					t.Errorf("delete cancellation Harness: %v", err)
				}
			})
			template := &v1alpha3.AgentTemplate{
				ObjectMeta: metav1.ObjectMeta{GenerateName: "cancel-send-", Namespace: "kagent"},
				Spec:       v1alpha3.AgentTemplateSpec{Description: "Canceled send without task admission"},
			}
			e2efixture.CreateAgent(t, kube, template, harness.Name)
			fixture := newInteractionFixtureForHarnessTemplate(t, interactionTarget(t), harness.Name, template.Name)
			actorName := substrate.ActorName(fixture.sessionID)
			initial, err := e2efixture.FindSubstrateActor(fixture.ctx, fixture.system, "kagent", actorName)
			require.NoError(t, err)
			require.NotNil(t, initial)

			_, request := e2efixture.NewMessageRequest(t, "This message must never start a turn")
			request.Tenant, request.Message.ContextId, request.Message.MessageId = fixture.tenant, fixture.sessionID, blockedMessageID
			ctx, cancel := context.WithCancel(fixture.ctx)
			defer cancel()
			sendDone := make(chan error, 1)
			go func() {
				if scenario.streaming {
					stream, err := fixture.client.SendStreamingMessage(ctx, request)
					for err == nil {
						_, err = stream.Recv()
					}
					sendDone <- err
					return
				}
				_, err := fixture.client.SendMessage(ctx, request)
				sendDone <- err
			}()
			require.NoError(t, wait.PollUntilContextTimeout(fixture.ctx, 50*time.Millisecond, 30*time.Second, true, func(ctx context.Context) (bool, error) {
				actor, err := e2efixture.FindSubstrateActor(ctx, fixture.system, "kagent", actorName)
				return actor != nil && actor.GetStatus().GetState() == scenario.state, err
			}))
			cancel()
			select {
			case err := <-sendDone:
				require.Error(t, err)
			case <-time.After(5 * time.Second):
				t.Fatal("send did not return after cancellation")
			}

			if scenario.immediateRetry {
				_, retry := e2efixture.NewMessageRequest(t, "Retry immediately after cancellation")
				retry.Tenant, retry.Message.ContextId = fixture.tenant, fixture.sessionID
				response := sendOncePerResume(t, fixture, actorName, retry)
				require.Equal(t, a2apb.TaskState_TASK_STATE_COMPLETED, response.GetTask().GetStatus().GetState())
				listed, err := fixture.client.ListTasks(fixture.ctx, &a2apb.ListTasksRequest{Tenant: fixture.tenant, ContextId: fixture.contextID})
				require.NoError(t, err)
				require.Len(t, listed.GetTasks(), 1, "only the retried message may start a turn")
				return
			}
			var settled *ateapipb.Actor
			require.NoError(t, wait.PollUntilContextTimeout(fixture.ctx, 100*time.Millisecond, 2*time.Minute, true, func(ctx context.Context) (bool, error) {
				actor, err := e2efixture.FindSubstrateActor(ctx, fixture.system, "kagent", actorName)
				if err != nil || actor == nil || actor.GetMetadata().GetUid() != initial.GetMetadata().GetUid() {
					return false, err
				}
				settled = actor
				state := actor.GetStatus().GetState()
				return state == ateapipb.ActorState_ACTOR_STATE_SUSPENDED || state == ateapipb.ActorState_ACTOR_STATE_CRASHED, nil
			}), "the canceled send must release the same actor's capacity; CI uses config.runtimeDefaults.idleTimeout: 5s")
			skipOnCanceledRestoreCrash(t, settled)
			require.Equal(t, ateapipb.ActorState_ACTOR_STATE_SUSPENDED, settled.GetStatus().GetState(), "actor crashed: %s", settled.GetStatus().GetCrash().GetMessage())
			listed, err := fixture.client.ListTasks(fixture.ctx, &a2apb.ListTasksRequest{Tenant: fixture.tenant, ContextId: fixture.contextID})
			require.NoError(t, err)
			require.Empty(t, listed.GetTasks(), "the canceled send must not have admitted a task")
			_, _, task := fixture.send(t, "A later message must resume normally")
			require.Equal(t, a2atype.TaskStateCompleted, task.Status.State)
		})
	}
}

// sendOncePerResume sends the request at once and, each time the gateway proves
// it was not accepted, waits for the Actor to leave RESUMING before sending it
// again. A live send makes resume recovery yield, so a client that keeps
// resending holds every restore to the router's parking budget, and a restore
// slower than that never finishes. Waiting leaves it to resume recovery, whose
// deadline is longer. An Actor that recovery leaves RESUMING fails the test.
func sendOncePerResume(t *testing.T, fixture *interactionFixture, actorName string, request *a2apb.SendMessageRequest) *a2apb.SendMessageResponse {
	t.Helper()
	var response *a2apb.SendMessageResponse
	// The poll allows as long as resume recovery's budget.
	err := wait.PollUntilContextTimeout(fixture.ctx, 100*time.Millisecond, 2*time.Minute, true, func(ctx context.Context) (bool, error) {
		var sendErr error
		// An accepted request keeps the fixture's deadline, not the poll's.
		response, sendErr = fixture.client.SendMessage(fixture.ctx, request)
		if !e2efixture.SendNotAccepted(sendErr) {
			return sendErr == nil, sendErr
		}
		if waitErr := wait.PollUntilContextCancel(ctx, 100*time.Millisecond, true, func(ctx context.Context) (bool, error) {
			actor, findErr := e2efixture.FindSubstrateActor(ctx, fixture.system, "kagent", actorName)
			return actor != nil && actor.GetStatus().GetState() != ateapipb.ActorState_ACTOR_STATE_RESUMING, findErr
		}); waitErr != nil {
			return false, fmt.Errorf("wait for the Actor to leave RESUMING: %w", waitErr)
		}
		return false, nil
	})
	require.NoError(t, err, "send A2A message")
	return response
}

// canceledRestoreCrashSignature is the worker error Substrate reports when it
// crashes an actor whose resume was retried right after a canceled one.
const canceledRestoreCrashSignature = "while starting virtiofsd"

// skipOnCanceledRestoreCrash skips the test when Substrate crashed the actor
// with the known canceled-restore failure, tracked in
// https://github.com/agent-substrate/substrate/issues/4352. Any other crash
// still fails the test.
func skipOnCanceledRestoreCrash(t *testing.T, actor *ateapipb.Actor) {
	t.Helper()
	if actor.GetStatus().GetState() != ateapipb.ActorState_ACTOR_STATE_CRASHED {
		return
	}
	if message := actor.GetStatus().GetCrash().GetMessage(); strings.Contains(message, canceledRestoreCrashSignature) {
		t.Skipf("Substrate crashed the actor after a canceled resume, see https://github.com/agent-substrate/substrate/issues/4352: %s", message)
	}
}
