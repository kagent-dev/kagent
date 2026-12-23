package e2e_test

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	a2apb "github.com/a2aproject/a2a-go/v2/a2apb/v1"
	"github.com/a2aproject/a2a-go/v2/a2apb/v1/pbconv"
	"github.com/kagent-dev/mockllm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	ateapipb "go.ate.dev/substrate/api/ateapi/v1"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/durationpb"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	apia2a "github.com/kagent-dev/kagent/go/api/a2a"
	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
	configv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/config/v1"
	"github.com/kagent-dev/kagent/go/core/internal/substrate"
	"github.com/kagent-dev/kagent/go/core/test/e2efixture"
)

// crashedTurn is a Session whose worker was deleted during its second turn. The
// first turn completed and left a durable snapshot; the second is still open.
type crashedTurn struct {
	fixture         *interactionFixture
	namespace, name string
	running         *ateapipb.Actor
	revert          *apiv1.RevertSessionRequest
	getTask         *a2apb.GetTaskRequest
	before          *a2apb.Task
	stopTurn        context.CancelFunc
	turnDone        chan sentTurn
	worker          *corev1.Pod
}

// sentTurn is the outcome of the second turn's send.
type sentTurn struct {
	response *a2apb.SendMessageResponse
	err      error
}

// crashDuringTurn holds the second turn's model call open, so the Actor is still
// running when its worker is deleted, and returns once the Actor is CRASHED.
func crashDuringTurn(t *testing.T, harness testHarness, target string) *crashedTurn {
	t.Helper()
	crash := blockTurnOnOwnWorker(t, harness, target)
	// A zero grace period kills the runtime without letting it drain.
	crash.deleteWorker(t, new(int64(0)))
	err := wait.PollUntilContextTimeout(crash.fixture.ctx, 100*time.Millisecond, time.Minute, true, func(ctx context.Context) (bool, error) {
		actor, err := e2efixture.FindSubstrateActor(ctx, crash.fixture.system, crash.namespace, crash.name)
		return actor.GetStatus().GetState() == ateapipb.ActorState_ACTOR_STATE_CRASHED, err
	})
	require.NoError(t, err)
	return crash
}

// blockTurnOnOwnWorker completes one turn, then holds the second turn's model
// call open indefinitely. It returns once the Actor runs that turn on a worker
// that hosts no other Actor. configure adjusts the second turn's request.
func blockTurnOnOwnWorker(t *testing.T, harness testHarness, target string, configure ...func(*a2a.SendMessageRequest)) *crashedTurn {
	t.Helper()
	cfg, err := mockllm.LoadConfigFromFile("mocks/invoke_agent.json", interactionMocks)
	require.NoError(t, err)
	upstream, err := url.Parse(e2efixture.StartMockLLM(t, cfg))
	require.NoError(t, err)
	proxy := httputil.NewSingleHostReverseProxy(upstream)
	// Only an interaction runs a Session's Actor; quiescence suspends it once the
	// turn settles.
	var blockNext atomic.Bool
	blocked := make(chan struct{}, 1)
	release := make(chan struct{})
	gate := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && blockNext.CompareAndSwap(true, false) {
			blocked <- struct{}{}
			select {
			case <-r.Context().Done():
			case <-release:
			}
			return
		}
		proxy.ServeHTTP(w, r)
	}))
	require.NoError(t, gate.Listener.Close())
	gate.Listener, err = net.Listen("tcp", "0.0.0.0:0")
	require.NoError(t, err)
	gate.Start()
	t.Cleanup(gate.Close)
	fixture := newInteractionFixture(t, harness, target, e2efixture.ReachableModelURL(t, gate.URL))
	t.Cleanup(func() {
		close(release)
		gate.CloseClientConnections()
	})
	_, _, task := fixture.send(t, "What is 2+2?")
	require.Equal(t, a2a.TaskStateCompleted, task.Status.State)
	assertActorSuspended(t, fixture)
	crash := &crashedTurn{fixture: fixture, getTask: &a2apb.GetTaskRequest{Tenant: fixture.tenant, Id: string(task.ID)},
		revert: &apiv1.RevertSessionRequest{SessionId: fixture.sessionID}, turnDone: make(chan sentTurn, 1)}
	crash.before, err = fixture.client.GetTask(fixture.ctx, crash.getTask)
	require.NoError(t, err)
	session, err := fixture.sessions.GetSession(fixture.ctx, &apiv1.GetSessionRequest{SessionId: fixture.sessionID})
	require.NoError(t, err)
	crash.namespace, crash.name = session.GetSession().GetAgent().GetRef().GetNamespace(), substrate.ActorName(fixture.sessionID)
	blockNext.Store(true)
	request := &a2a.SendMessageRequest{Message: a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("What is 2+2?"))}
	for _, adjust := range configure {
		adjust(request)
	}
	turn, err := pbconv.ToProtoSendMessageRequest(request)
	require.NoError(t, err)
	turn.Tenant, turn.Message.ContextId = fixture.tenant, fixture.sessionID
	var turnCtx context.Context
	turnCtx, crash.stopTurn = context.WithCancel(fixture.ctx)
	t.Cleanup(crash.stopTurn)
	go func() {
		response, err := e2efixture.SendMessageWithRetry(turnCtx, fixture.client, turn)
		crash.turnDone <- sentTurn{response: response, err: err}
	}()
	select {
	case <-blocked:
	case <-time.After(time.Minute):
		t.Fatal("second turn never reached the blocking model")
	}
	crash.running, err = e2efixture.FindSubstrateActor(fixture.ctx, fixture.system, crash.namespace, crash.name)
	require.NoError(t, err)
	require.NotNil(t, crash.running)
	require.Equal(t, ateapipb.ActorState_ACTOR_STATE_RUNNING, crash.running.GetStatus().GetState())
	require.NotEmpty(t, substrate.SnapshotURI(substrate.LatestDurableActorSnapshot(crash.running)))
	healthy, err := fixture.sessions.RevertSession(fixture.ctx, crash.revert)
	require.NoError(t, err, "a healthy runtime has nothing to recover")
	require.Equal(t, apiv1.RuntimeState_RUNTIME_STATE_READY, healthy.Session.State)
	assignment := crash.running.GetStatus().GetWorkerAssignment()
	require.Equal(t, crash.namespace, assignment.GetWorkerNamespace())
	require.NotEmpty(t, assignment.GetWorkerPod())
	for token := ""; ; {
		page, err := fixture.system.ListSubstrateActors(fixture.ctx, &apiv1.ListSubstrateActorsRequest{
			Page: &apiv1.PageRequest{Limit: 100, PageToken: token},
		})
		require.NoError(t, err)
		require.Empty(t, page.GetAteApiError())
		for _, actor := range page.GetActors() {
			other := actor.GetStatus().GetWorkerAssignment()
			if actor.GetMetadata().GetUid() != crash.running.GetMetadata().GetUid() {
				require.False(t, other.GetWorkerNamespace() == assignment.GetWorkerNamespace() && other.GetWorkerPod() == assignment.GetWorkerPod(),
					"refuse to delete a worker shared with another Actor")
			}
		}
		token = page.GetPage().GetNextPageToken()
		if token == "" {
			break
		}
	}
	crash.worker = &corev1.Pod{}
	require.NoError(t, e2efixture.KubeClient(t).Get(fixture.ctx, ctrlclient.ObjectKey{
		Namespace: assignment.GetWorkerNamespace(), Name: assignment.GetWorkerPod(),
	}, crash.worker))
	require.NotEmpty(t, crash.worker.UID)
	return crash
}

// deleteWorker deletes the Actor's worker pod. A nil grace period uses the pod's
// own, so the worker drains its runtimes as a scale-down or rollout would.
func (c *crashedTurn) deleteWorker(t *testing.T, grace *int64) {
	t.Helper()
	require.NoError(t, e2efixture.KubeClient(t).Delete(c.fixture.ctx, c.worker, &ctrlclient.DeleteOptions{
		GracePeriodSeconds: grace, Preconditions: &metav1.Preconditions{UID: &c.worker.UID},
	}))
}

// assertRecovered checks the Actor was restored in place, the completed turn kept
// its history, and the interrupted caller stopped.
func (c *crashedTurn) assertRecovered(t *testing.T) *ateapipb.Actor {
	t.Helper()
	recovered, err := e2efixture.FindSubstrateActor(c.fixture.ctx, c.fixture.system, c.namespace, c.name)
	require.NoError(t, err)
	require.Equal(t, c.running.GetMetadata().GetUid(), recovered.GetMetadata().GetUid(), "recovery restores the recorded Actor in place")
	retained, err := c.fixture.client.GetTask(c.fixture.ctx, c.getTask)
	require.NoError(t, err)
	require.True(t, proto.Equal(c.before, retained), "recovery preserves the completed task and its history")
	c.stopTurn()
	select {
	case <-c.turnDone:
	case <-time.After(10 * time.Second):
		t.Fatal("interrupted caller did not stop")
	}
	return recovered
}

// Exclusive: it deletes a worker pod, which would drain unrelated Actors.
//
// A worker shuts down during a turn whose model call never returns. The runtime
// drains instead of exiting: once config.runtimeDefaults.drainTimeout passes
// (5s in CI), the turn fails with a message to resend, and the Actor is
// suspended rather than crashed, so the next send resumes it on another worker.
// The drain is shared runtime code and the deadline is a slow path, so one
// harness covers it; unit tests cover each runtime's drain.
func TestExclusiveSessionTurnDrainsOnWorkerShutdown(t *testing.T) {
	target := interactionTarget(t)
	t.Run("Given a turn whose model call never returns, when its worker shuts down, assert that the turn fails with the drain message and the Actor is suspended", func(t *testing.T) {
		turn := blockTurnOnOwnWorker(t, testHarness{name: "kagent", runtimeLabel: "kagent"}, target)

		turn.deleteWorker(t, nil)

		var sent sentTurn
		select {
		case sent = <-turn.turnDone:
		case <-time.After(2 * time.Minute):
			t.Fatal("the drained turn never ended")
		}
		require.NoError(t, sent.err, "the turn's stream must survive the drain")
		result, err := pbconv.FromProtoSendMessageResponse(sent.response)
		require.NoError(t, err)
		failed, ok := result.(*a2a.Task)
		require.True(t, ok, "response = %T", result)
		require.Equal(t, a2a.TaskStateFailed, failed.Status.State)
		require.Equal(t, apia2a.RuntimeDrainAbortedMessage, statusText(failed), "only the drain fails a turn with this message")
		assertActorSuspended(t, turn.fixture)
		retained, err := turn.fixture.client.GetTask(turn.fixture.ctx, turn.getTask)
		require.NoError(t, err)
		require.True(t, proto.Equal(turn.before, retained), "the drain preserves the completed task and its history")
		_, _, next := turn.fixture.send(t, "What is 2+2?")
		require.Equal(t, a2a.TaskStateCompleted, next.Status.State)
		require.Contains(t, e2efixture.TaskText(next), "4")
	})
}

// statusText joins the text parts of task's status message.
func statusText(task *a2a.Task) string {
	if task.Status.Message == nil {
		return ""
	}
	var text strings.Builder
	for _, part := range task.Status.Message.Parts {
		text.WriteString(part.Text())
	}
	return text.String()
}

// A worker is lost during a turn and the client calls RevertSession, as chat's
// Recover does. The crashed Actor returns to its last durable snapshot.
// Exclusive: it deletes a worker pod, which would crash unrelated Actors.
func TestExclusiveSessionRevertCrashedRuntime(t *testing.T) {
	target := interactionTarget(t)
	forEachHarness(t, func(t *testing.T, harness testHarness) {
		crash := crashDuringTurn(t, harness, target)
		reverted, err := crash.fixture.sessions.RevertSession(crash.fixture.ctx, crash.revert)
		require.NoError(t, err)
		require.Equal(t, apiv1.RuntimeState_RUNTIME_STATE_READY, reverted.Session.State)
		// Retry as a client whose success response was lost.
		retried, err := crash.fixture.sessions.RevertSession(crash.fixture.ctx, crash.revert)
		require.NoError(t, err)
		require.Equal(t, apiv1.RuntimeState_RUNTIME_STATE_READY, retried.Session.State)
		recovered := crash.assertRecovered(t)
		require.Equal(t, ateapipb.ActorState_ACTOR_STATE_SUSPENDED, recovered.GetStatus().GetState())
		require.Equal(t, substrate.SnapshotURI(substrate.LatestDurableActorSnapshot(crash.running)), substrate.SnapshotURI(substrate.LatestActorSnapshot(recovered)))
		_, _, next := crash.fixture.send(t, "What is 2+2?")
		require.Equal(t, a2a.TaskStateCompleted, next.Status.State)
		require.Contains(t, e2efixture.TaskText(next), "4")
	})
}

// A worker is lost during a turn. The next send recovers the crashed Actor to its
// last durable snapshot and is answered by the restored runtime; the client calls
// nothing but SendMessage. Requires sessions.automaticRecovery.
// Exclusive: it deletes a worker pod, which would crash unrelated Actors.
func TestExclusiveSessionSendRecoversCrashedRuntime(t *testing.T) {
	target := interactionTarget(t)
	forEachHarness(t, func(t *testing.T, harness testHarness) {
		crash := crashDuringTurn(t, harness, target)
		_, next := e2efixture.NewMessageRequest(t, "What is 2+2?")
		next.Tenant, next.Message.ContextId = crash.fixture.tenant, crash.fixture.sessionID
		answered, err := e2efixture.SendMessageWithRetry(crash.fixture.ctx, crash.fixture.client, next)
		require.NoError(t, err, "the send recovers the crashed runtime and reaches the restored one")
		answer, err := pbconv.FromProtoSendMessageResponse(answered)
		require.NoError(t, err)
		answerTask, ok := answer.(*a2a.Task)
		require.True(t, ok, "response = %T", answer)
		require.Equal(t, a2a.TaskStateCompleted, answerTask.Status.State)
		require.Contains(t, e2efixture.TaskText(answerTask), "4")
		crash.assertRecovered(t)
		// RevertSession afterwards finds a healthy runtime.
		healthy, err := crash.fixture.sessions.RevertSession(crash.fixture.ctx, crash.revert)
		require.NoError(t, err)
		require.Equal(t, apiv1.RuntimeState_RUNTIME_STATE_READY, healthy.Session.State)
	})
}

// Exclusive: it deletes a worker pod, which would crash unrelated Actors, and a
// controller-wide setting requires setup and cleanup rollouts.
//
// A worker is lost during a turn and the client sends nothing more: it waits on
// the task's push notification, as a client that polls or subscribes would wait
// on the task. Background recovery fails the turn and notifies the client, the
// interrupted send names the lost runtime, and the Session can then be deleted
// without force. Background recovery runs only for this test, so the other crash
// tests keep recovering through their own revert or send.
func TestExclusiveSessionCrashSettlesTurnWithoutClient(t *testing.T) {
	target := interactionTarget(t)
	updateControllerConfig(t, target, func(cfg *configv1.ControllerConfig) {
		cfg.Sessions.AutomaticRecovery = true
		cfg.Sessions.AutomaticRecoveryInterval = durationpb.New(5 * time.Second)
	})
	forEachHarness(t, func(t *testing.T, harness testHarness) {
		callbackURL, callbacks := startPushCallbacks(t)
		crash := blockTurnOnOwnWorker(t, harness, target, func(request *a2a.SendMessageRequest) {
			request.Config = &a2a.SendMessageConfig{PushConfig: &a2a.PushConfig{URL: callbackURL}}
		})
		// A zero grace period kills the runtime without letting it drain.
		crash.deleteWorker(t, new(int64(0)))

		var failed *a2a.TaskStatusUpdateEvent
		select {
		case failed = <-callbacks:
		case <-time.After(2 * time.Minute):
			t.Fatal("no push notification for the interrupted turn")
		}
		require.Equal(t, a2a.TaskStateFailed, failed.Status.State)
		require.Equal(t, crash.fixture.sessionID, failed.ContextID)
		stored, err := crash.fixture.client.GetTask(crash.fixture.ctx, &a2apb.GetTaskRequest{Tenant: crash.fixture.tenant, Id: string(failed.TaskID)})
		require.NoError(t, err)
		require.Equal(t, a2apb.TaskState_TASK_STATE_FAILED, stored.GetStatus().GetState())

		var interrupted sentTurn
		select {
		case interrupted = <-crash.turnDone:
		case <-time.After(time.Minute):
			t.Fatal("the interrupted send never returned")
		}
		if interrupted.err != nil {
			// The send failed before recovery settled the task.
			require.Contains(t, []string{"KAGENT_RUNTIME_CRASHED", "KAGENT_RUNTIME_UNAVAILABLE"}, errorInfoReason(interrupted.err),
				"the interrupted send must name the lost runtime: %v", interrupted.err)
		} else {
			require.Equal(t, a2apb.TaskState_TASK_STATE_FAILED, interrupted.response.GetTask().GetStatus().GetState())
		}

		// Deleting while Substrate still reverts the Actor is a retryable race, so
		// let the recovery finish first.
		require.EventuallyWithT(t, func(collect *assert.CollectT) {
			current, err := crash.fixture.sessions.GetSession(crash.fixture.ctx, &apiv1.GetSessionRequest{SessionId: crash.fixture.sessionID})
			if assert.NoError(collect, err) {
				assert.Equal(collect, apiv1.RuntimeOperation_RUNTIME_OPERATION_NONE, current.GetSession().GetOperation())
			}
		}, time.Minute, 200*time.Millisecond)
		_, err = crash.fixture.sessions.DeleteSession(crash.fixture.ctx, &apiv1.DeleteSessionRequest{SessionId: crash.fixture.sessionID})
		require.NoError(t, err, "a Session whose turn the crash ended needs no force to delete")
	})
}

// startPushCallbacks serves a push notification receiver the controller can
// reach and returns its URL and the status updates it receives. It does not
// verify signatures; TestSessionHTTPPushNotifications covers those.
func startPushCallbacks(t *testing.T) (string, <-chan *a2a.TaskStatusUpdateEvent) {
	t.Helper()
	callbacks := make(chan *a2a.TaskStatusUpdateEvent, 8)
	receiver := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var envelope struct {
			StatusUpdate *a2a.TaskStatusUpdateEvent `json:"statusUpdate"`
		}
		if err := json.NewDecoder(r.Body).Decode(&envelope); err != nil || envelope.StatusUpdate == nil {
			http.Error(w, "invalid A2A callback", http.StatusBadRequest)
			return
		}
		callbacks <- envelope.StatusUpdate
		w.WriteHeader(http.StatusNoContent)
	}))
	require.NoError(t, receiver.Listener.Close())
	var err error
	receiver.Listener, err = net.Listen("tcp", "0.0.0.0:0")
	require.NoError(t, err)
	receiver.Start()
	t.Cleanup(receiver.Close)
	return e2efixture.ReachableServerURL(t, receiver.URL, "/callback"), callbacks
}

// errorInfoReason returns the kagent reason in a gRPC error's A2A ErrorInfo
// metadata, or "" when it carries none.
func errorInfoReason(err error) string {
	for _, detail := range status.Convert(err).Details() {
		if info, ok := detail.(*errdetails.ErrorInfo); ok && info.Domain == a2a.ProtocolDomain {
			return info.Metadata["reason"]
		}
	}
	return ""
}
