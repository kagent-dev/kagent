package e2e_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/encoding/protojson"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	configv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/config/v1"
	controllerconfig "github.com/kagent-dev/kagent/go/core/pkg/config"
)

// Exclusive: it changes controller replica count and replaces the leader. The configured API endpoint must survive pod replacement.
func TestExclusiveSessionHTTPPushFromNonleader(t *testing.T) {
	target := interactionTarget(t)
	leaderTarget, followerTarget, replaceLeader := preparePushLeaderHandoff(t)
	leaderKeys, followerKeys := pushJWKSKeys(t, leaderTarget), pushJWKSKeys(t, followerTarget)
	id := exerciseHTTPPush(t, testHarness{name: "kagent", runtimeLabel: "kagent"}, target, true, followerTarget, replaceLeader)
	if id == "" {
		require.Empty(t, leaderKeys)
		require.Empty(t, followerKeys)
		return
	}
	require.Contains(t, leaderKeys, id, "the replacement must reuse the signing key")
	require.Equal(t, leaderKeys[id], followerKeys[id])
}

// Exclusive: it rotates shared signing material and restarts the controller.
// The callback caches A before rotation, then a later callback verifies against
// cached A+B. Pull requests skip it with -short: it waits minutes for kubelet
// Secret propagation, and the merge queue and main still run it.
func TestExclusiveSessionHTTPPushSigningKeyReload(t *testing.T) {
	if testing.Short() {
		t.Skip("signing key rotation waits minutes for Secret propagation; it runs without -short")
	}
	const (
		configVolumeName     = "controller-config"
		configFile           = "controller.yaml"
		currentKeyFile       = "push-private-key.pem"
		missingPreviousFile  = "e2e-missing-previous-key.pem"
		secretKey            = "private-key.pem"
		keyPropagationBuffer = 30 * time.Second
	)
	apiTarget := interactionTarget(t)
	kube := interactionKubeClient(t)
	deployments := &appsv1.DeploymentList{}
	require.NoError(t, kube.List(t.Context(), deployments, ctrlclient.InNamespace("kagent"), ctrlclient.MatchingLabels{"app.kubernetes.io/component": "controller"}))
	require.Len(t, deployments.Items, 1)
	deployment := deployments.Items[0]
	var signingSecret string
	for _, volume := range deployment.Spec.Template.Spec.Volumes {
		if volume.Projected == nil {
			continue
		}
		for _, source := range volume.Projected.Sources {
			if source.Secret != nil && slices.ContainsFunc(source.Secret.Items, func(item corev1.KeyToPath) bool { return item.Path == currentKeyFile }) {
				signingSecret = source.Secret.Name
			}
		}
	}
	if signingSecret == "" {
		t.Skip("requires controller.push.signing.secretName; enabled in CI")
	}
	require.Equal(t, new(int32(1)), deployment.Spec.Replicas, "rotation E2E requires one controller replica")
	pod := waitPushControllerPod(t, t.Context(), kube, &deployment)
	target := forwardPushController(t, pod)
	configVolumeIndex := slices.IndexFunc(deployment.Spec.Template.Spec.Volumes, func(volume corev1.Volume) bool {
		return volume.Name == configVolumeName && volume.ConfigMap != nil
	})
	require.NotEqual(t, -1, configVolumeIndex, "controller must mount its ConfigMap")
	configName := deployment.Spec.Template.Spec.Volumes[configVolumeIndex].ConfigMap.Name
	configMap := &corev1.ConfigMap{}
	require.NoError(t, kube.Get(t.Context(), ctrlclient.ObjectKey{Namespace: deployment.Namespace, Name: configName}, configMap))
	cfg := &configv1.ControllerConfig{}
	require.NoError(t, controllerconfig.Decode([]byte(configMap.Data[configFile]), cfg))
	controllerconfig.DefaultController(cfg)
	secret := &corev1.Secret{}
	secretRef := ctrlclient.ObjectKey{Namespace: deployment.Namespace, Name: signingSecret}
	require.NoError(t, kube.Get(t.Context(), secretRef, secret))
	original := secret.DeepCopy()
	block, _ := pem.Decode(original.Data[secretKey])
	require.NotNil(t, block)
	key, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	require.NoError(t, err)
	require.IsType(t, ed25519.PrivateKey{}, key)
	originalPublic := key.(ed25519.PrivateKey).Public().(ed25519.PublicKey)
	originalID := pushPublicKeyID(originalPublic)
	var restartConfig corev1.ConfigMap
	var rotationAttempted bool
	t.Cleanup(func() {
		if !rotationAttempted {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		current := &corev1.Secret{}
		require.NoError(t, kube.Get(ctx, secretRef, current))
		current.Data = original.Data
		require.NoError(t, kube.Update(ctx, current))

		// Restore the configuration and signing key with a single Pod replacement.
		restored := &appsv1.Deployment{}
		require.NoError(t, kube.Get(ctx, ctrlclient.ObjectKeyFromObject(&deployment), restored))
		volume := restored.Spec.Template.Spec.Volumes[configVolumeIndex].ConfigMap
		if volume.Name != configName {
			base := restored.DeepCopy()
			volume.Name = configName
			require.NoError(t, kube.Patch(ctx, restored, ctrlclient.MergeFrom(base)))
			waitPushControllerPod(t, ctx, kube, restored)
		} else {
			currentPod := waitPushControllerPod(t, ctx, kube, restored)
			require.NoError(t, kube.Delete(ctx, currentPod))
			restarted := waitPushControllerPod(t, ctx, kube, restored)
			require.NotEqual(t, currentPod.UID, restarted.UID)
		}
		if restartConfig.Name != "" {
			require.NoError(t, ctrlclient.IgnoreNotFound(kube.Delete(ctx, &restartConfig)))
		}
	})

	harness := testHarness{name: "kagent", runtimeLabel: "kagent"}
	var publishedAt time.Time
	var replacementID string
	oldID := exerciseHTTPPush(t, harness, apiTarget, true, "", func() {
		_, private, err := ed25519.GenerateKey(rand.Reader)
		require.NoError(t, err)
		replacementID = pushPublicKeyID(private.Public().(ed25519.PublicKey))
		der, err := x509.MarshalPKCS8PrivateKey(private)
		require.NoError(t, err)
		secret.Data[secretKey] = pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
		rotationAttempted = true
		require.NoError(t, kube.Update(t.Context(), secret))
		require.Eventually(t, func() bool {
			keys := pushJWKSKeys(t, target)
			return keys[replacementID] != nil
		}, 2*time.Minute, time.Second, "running pod must publish the replacement from its Secret volume")
		publishedAt = time.Now()
	})
	require.Equal(t, originalID, oldID, "the original signing Secret must sign throughout staging")
	// The public configuration controls the wait; the 30s buffer is fixed by the
	// rotation contract. Waiting from observation is conservative by one HTTP poll.
	activateAfter := publishedAt.Add(cfg.GetPush().GetSigningKeyActivationDelay().AsDuration() + keyPropagationBuffer)
	timer := time.NewTimer(max(time.Until(activateAfter), 0))
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-t.Context().Done():
		t.Fatal("timed out waiting for key activation")
	}
	newID := exerciseHTTPPush(t, harness, apiTarget, false, "", nil)
	require.Equal(t, replacementID, newID)
	require.Contains(t, pushJWKSKeys(t, target), oldID, "old tokens remain verifiable after activation")
	unchanged := &corev1.Pod{}
	require.NoError(t, kube.Get(t.Context(), ctrlclient.ObjectKeyFromObject(pod), unchanged))
	require.Equal(t, pod.UID, unchanged.UID)
	require.Len(t, unchanged.Status.ContainerStatuses, len(pod.Status.ContainerStatuses))
	for i := range pod.Status.ContainerStatuses {
		require.Equal(t, pod.Status.ContainerStatuses[i].RestartCount, unchanged.Status.ContainerStatuses[i].RestartCount)
	}

	// Give the new Pod a fresh ConfigMap with a missing previous-key file. Startup
	// requires B's activation record, and JWKS must recover A from PostgreSQL.
	cfg.Push.PreviousSigningPrivateKeyFile = missingPreviousFile
	contents, err := protojson.Marshal(cfg)
	require.NoError(t, err)
	restartConfig = corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Namespace: deployment.Namespace, GenerateName: "push-signing-restart-"},
		Data:       map[string]string{configFile: string(contents)},
	}
	require.NoError(t, kube.Create(t.Context(), &restartConfig))
	base := deployment.DeepCopy()
	deployment.Spec.Template.Spec.Volumes[configVolumeIndex].ConfigMap.Name = restartConfig.Name
	require.NoError(t, kube.Patch(t.Context(), &deployment, ctrlclient.MergeFrom(base)))
	restarted := waitPushControllerPod(t, t.Context(), kube, &deployment)
	require.NotEqual(t, pod.UID, restarted.UID)
	keys := pushJWKSKeys(t, forwardPushController(t, restarted))
	require.Equal(t, originalPublic, keys[originalID], "restart must recover the previous public key")
	require.Contains(t, keys, replacementID)
	id := exerciseHTTPPush(t, harness, apiTarget, false, "", nil)
	require.Equal(t, replacementID, id, "restarting the controller must preserve current-key signing")
}
