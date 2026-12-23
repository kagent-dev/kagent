package e2e_test

import (
	"context"
	"crypto/sha256"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	a2apb "github.com/a2aproject/a2a-go/v2/a2apb/v1"
	"github.com/a2aproject/a2a-go/v2/a2apb/v1/pbconv"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/types/known/durationpb"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/wait"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
	configv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/config/v1"
	"github.com/kagent-dev/kagent/go/core/internal/substrate"
	configloader "github.com/kagent-dev/kagent/go/core/pkg/config"
	"github.com/kagent-dev/kagent/go/core/test/e2efixture"
)

// Exclusive: controller rollouts must not overlap other tests.
// Harness subtests run in parallel to share the idle period and expiration sweep.
// The API endpoint must survive pod replacement (NodePort or ingress).
func TestExclusiveSessionIdleExpiration(t *testing.T) {
	target := interactionTarget(t)
	setSessionExpirationPolicy(t, target, "30s", "5s")
	forEachHarness(t, func(t *testing.T, harness testHarness) {
		t.Parallel()
		fixture := newInteractionFixture(t, harness, target, startInteractionMock(t))
		original, err := fixture.sessions.GetSession(fixture.ctx, &apiv1.GetSessionRequest{SessionId: fixture.sessionID})
		require.NoError(t, err)
		request := &apiv1.CreateSessionRequest{Agent: original.Session.GetAgent().Ref, RequestId: uuid.NewString()}
		created, err := fixture.sessions.CreateSession(fixture.ctx, request)
		require.NoError(t, err)
		id := created.Session.Id
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(context.WithoutCancel(fixture.ctx), time.Minute)
			defer cancel()
			require.NoError(t, e2efixture.DeleteIdleSession(ctx, fixture.sessions, id))
		})
		conversation := *fixture
		conversation.sessionID, conversation.contextID = id, created.Session.ContextId
		_, _, task := conversation.send(t, "What is 2+2?")
		require.Equal(t, a2a.TaskStateCompleted, task.Status.State)
		assertActorSuspended(t, &conversation)
		require.Eventually(t, func() bool {
			_, err := fixture.sessions.GetSession(fixture.ctx, &apiv1.GetSessionRequest{SessionId: id})
			return status.Code(err) == codes.NotFound
		}, 2*time.Minute, time.Second, "idle session did not expire")
		for _, message := range []*a2a.Message{
			{ID: uuid.NewString(), ContextID: conversation.contextID},
			{ID: uuid.NewString(), ContextID: uuid.NewString()},
			{ID: uuid.NewString(), TaskID: task.ID},
		} {
			message.Role = a2a.MessageRoleUser
			message.Parts = a2a.ContentParts{a2a.NewTextPart("Continue")}
			continuation, err := pbconv.ToProtoSendMessageRequest(&a2a.SendMessageRequest{Tenant: conversation.tenant, Message: message})
			require.NoError(t, err)
			_, err = fixture.client.SendMessage(fixture.ctx, continuation)
			require.Equal(t, codes.NotFound, status.Code(err), "expired and missing conversations must be distinguishable from authorization failures")
		}
		_, err = fixture.client.GetTask(fixture.ctx, &a2apb.GetTaskRequest{Tenant: conversation.tenant, Id: string(task.ID)})
		require.Equal(t, codes.NotFound, status.Code(err))
		actor, err := e2efixture.FindSubstrateActor(fixture.ctx, fixture.system, request.Agent.Namespace, substrate.ActorName(id))
		require.NoError(t, err)
		require.Nil(t, actor, "expiration must remove the Substrate Actor")
		var fresh *apiv1.CreateSessionResponse
		require.Eventually(t, func() bool {
			fresh, err = fixture.sessions.CreateSession(fixture.ctx, request)
			return err == nil && fresh.Session.Id != id
		}, time.Minute, time.Second, "expiration must release the conversation request ID")
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(context.WithoutCancel(fixture.ctx), time.Minute)
			defer cancel()
			require.NoError(t, e2efixture.DeleteIdleSession(ctx, fixture.sessions, fresh.Session.Id))
		})
		require.NotEqual(t, created.Session.ContextId, fresh.Session.ContextId)
	})
}

func setSessionExpirationPolicy(t *testing.T, target, ttl, pollInterval string) {
	t.Helper()
	idle, err := time.ParseDuration(ttl)
	require.NoError(t, err)
	poll, err := time.ParseDuration(pollInterval)
	require.NoError(t, err)
	updateControllerConfig(t, target, func(cfg *configv1.ControllerConfig) {
		cfg.Sessions.IdleTtl = durationpb.New(idle)
		cfg.Sessions.ExpirationInterval = durationpb.New(poll)
	})
}

// Keep callers sequential and use a stable endpoint across controller rollouts.
func updateControllerConfig(t *testing.T, target string, update func(*configv1.ControllerConfig)) {
	t.Helper()
	kube := e2efixture.KubeClient(t)
	deployments := &appsv1.DeploymentList{}
	require.NoError(t, kube.List(t.Context(), deployments, ctrlclient.InNamespace("kagent"), ctrlclient.MatchingLabels{"app.kubernetes.io/component": "controller"}))
	require.Len(t, deployments.Items, 1)
	deployment := &deployments.Items[0]
	configName := ""
	for _, volume := range deployment.Spec.Template.Spec.Volumes {
		if volume.Name == "controller-config" && volume.ConfigMap != nil {
			configName = volume.ConfigMap.Name
		}
	}
	require.NotEmpty(t, configName)
	configKey := ctrlclient.ObjectKey{Namespace: deployment.Namespace, Name: configName}
	configMap := &corev1.ConfigMap{}
	require.NoError(t, kube.Get(t.Context(), configKey, configMap))
	original := configMap.Data["controller.yaml"]
	cfg := &configv1.ControllerConfig{}
	require.NoError(t, configloader.Decode([]byte(original), cfg))
	configloader.DefaultController(cfg)
	update(cfg)
	require.NoError(t, configloader.Validate(cfg))
	updated, err := protojson.Marshal(cfg)
	require.NoError(t, err)
	key := ctrlclient.ObjectKeyFromObject(deployment)
	apply := func(document string) {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		cm := &corev1.ConfigMap{}
		require.NoError(t, kube.Get(ctx, configKey, cm))
		cmBase := cm.DeepCopy()
		cm.Data["controller.yaml"] = document
		require.NoError(t, kube.Patch(ctx, cm, ctrlclient.MergeFrom(cmBase)))
		current := &appsv1.Deployment{}
		require.NoError(t, kube.Get(ctx, key, current))
		base := current.DeepCopy()
		if current.Spec.Template.Annotations == nil {
			current.Spec.Template.Annotations = map[string]string{}
		}
		current.Spec.Template.Annotations["checksum/config"] = fmt.Sprintf("%x", sha256.Sum256([]byte(document)))
		require.NoError(t, kube.Patch(ctx, current, ctrlclient.MergeFrom(base)))
		waitForControllerRollout(ctx, t, kube, current, target)
	}
	t.Cleanup(func() { apply(original) })
	apply(string(updated))
}

// waitForControllerRollout waits until the Deployment has rolled out the
// generation in patched, no replaced pod is still terminating, and the API
// answers on a fresh connection. Deployment status stops counting a pod when it
// starts terminating, but the pod keeps serving with its old configuration
// through its preStop sleep.
func waitForControllerRollout(ctx context.Context, t *testing.T, kube ctrlclient.Client, patched *appsv1.Deployment, target string) {
	t.Helper()
	require.NoError(t, wait.PollUntilContextCancel(ctx, time.Second, true, func(ctx context.Context) (bool, error) {
		observed := &appsv1.Deployment{}
		if err := kube.Get(ctx, ctrlclient.ObjectKeyFromObject(patched), observed); err != nil {
			return false, err
		}
		if observed.Status.ObservedGeneration < patched.Generation || observed.Status.UpdatedReplicas != *observed.Spec.Replicas || observed.Status.AvailableReplicas != *observed.Spec.Replicas || observed.Status.Replicas != *observed.Spec.Replicas {
			return false, nil
		}
		pods := &corev1.PodList{}
		if err := kube.List(ctx, pods, ctrlclient.InNamespace(observed.Namespace), ctrlclient.MatchingLabels(observed.Spec.Selector.MatchLabels)); err != nil {
			return false, err
		}
		return !slices.ContainsFunc(pods.Items, func(pod corev1.Pod) bool { return pod.DeletionTimestamp != nil }), nil
	}))
	// Deployment readiness can precede Service/load-balancer routing.
	// Check a fresh API connection after both setup and cleanup rollouts
	// before handing the controller back to the next test.
	conn, err := grpc.NewClient(target, grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	defer func() { require.NoError(t, conn.Close()) }()
	err = e2efixture.WaitForControllerAPI(ctx, conn)
	require.NoError(t, err, "controller API did not become reachable after rollout")
}
