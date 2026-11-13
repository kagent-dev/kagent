package controller

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"istio.io/istio/pkg/kube/krt"
	corev1 "k8s.io/api/core/v1"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	kagentfake "github.com/kagent-dev/kagent/go/api/clientset/versioned/fake"
	kagentv1alpha3 "github.com/kagent-dev/kagent/go/api/v1alpha3"
)

const (
	egressTestSecretName = "credentials"
	egressTestSecretKey  = "key"
)

func TestEgressPolicyReferenceStatusTracksSecrets(t *testing.T) {
	const namespace, headerName = "team-a", "Authorization"
	opts := krt.NewOptionsBuilder(t.Context().Done(), "test", nil)
	policy := &kagentv1alpha3.EgressPolicy{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "egress", Generation: 3},
		Spec:       kagentv1alpha3.EgressPolicySpec{Destinations: []kagentv1alpha3.EgressDestination{{Origin: "https://example.com", Authentication: &kagentv1alpha3.EgressRule{Header: headerName, SecretKeyRef: &corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: egressTestSecretName}, Key: egressTestSecretKey}}}}},
	}
	policies := krt.NewMutableCollection(nil, []*kagentv1alpha3.EgressPolicy{policy}, opts.WithName("Policies")...)
	secrets := krt.NewMutableCollection[*corev1.Secret](nil, nil, opts.WithName("Secrets")...)
	statuses := newEgressPolicyStatuses(policies.AsCollection(), secrets.AsCollection(), opts)
	clientset := kagentfake.NewSimpleClientset(policy.DeepCopy())
	statusClient := clientset.ApiV1alpha3()
	reconciler := &Reconciler{collections: Collections{EgressPolicies: policies.AsCollection(), EgressPolicyStatuses: statuses}, status: statusClient}
	assertStatus := func(reason string, expected metav1.ConditionStatus) {
		t.Helper()
		require.Eventually(t, func() bool {
			desired := statuses.GetKey("team-a/egress")
			return desired != nil && desired.Status.Conditions[0].Reason == reason
		}, time.Second*5, time.Millisecond)
		require.NoError(t, reconciler.reconcileEgressPolicyStatus(t.Context(), "team-a/egress"))
		updated, err := statusClient.EgressPolicies(policy.Namespace).Get(t.Context(), policy.Name, metav1.GetOptions{})
		require.NoError(t, err)
		condition := apimeta.FindStatusCondition(updated.Status.Conditions, kagentv1alpha3.EgressPolicyConditionTypeResolvedRefs)
		require.NotNil(t, condition)
		require.Equal(t, expected, condition.Status)
		require.Equal(t, policy.Generation, condition.ObservedGeneration)
		require.False(t, condition.LastTransitionTime.IsZero())
		policies.UpdateObject(updated)
		before := len(clientset.Actions())
		require.NoError(t, reconciler.reconcileEgressPolicyStatus(t.Context(), "team-a/egress"))
		require.Len(t, clientset.Actions(), before)
	}
	assertStatus(kagentv1alpha3.EgressPolicyReasonSecretNotFound, metav1.ConditionFalse)
	secrets.UpdateObject(&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "other", Name: egressTestSecretName}, Data: map[string][]byte{egressTestSecretKey: {}}})
	assertStatus(kagentv1alpha3.EgressPolicyReasonSecretNotFound, metav1.ConditionFalse)
	secrets.UpdateObject(&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: policy.Namespace, Name: egressTestSecretName}})
	assertStatus(kagentv1alpha3.EgressPolicyReasonSecretKeyNotFound, metav1.ConditionFalse)
	secrets.UpdateObject(&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: policy.Namespace, Name: egressTestSecretName}, Data: map[string][]byte{egressTestSecretKey: {}}})
	assertStatus("Resolved", metav1.ConditionTrue)
	secrets.DeleteObject("team-a/credentials")
	assertStatus(kagentv1alpha3.EgressPolicyReasonSecretNotFound, metav1.ConditionFalse)
	policy = policy.DeepCopy()
	policy.Generation++
	policy.Spec.Destinations[0].Authentication = nil //nolint:staticcheck // SA1019: covers the deprecated field
	policies.UpdateObject(policy)
	assertStatus("Resolved", metav1.ConditionTrue)
}

func TestEgressPolicyReferenceStatusReadsEveryRule(t *testing.T) {
	opts := krt.NewOptionsBuilder(t.Context().Done(), "test", nil)
	secretRule := func(header, secret string) kagentv1alpha3.EgressRule {
		return kagentv1alpha3.EgressRule{Header: header, SecretKeyRef: &corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: secret}, Key: "key"}}
	}
	policy := &kagentv1alpha3.EgressPolicy{
		ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "egress", Generation: 1},
		Spec: kagentv1alpha3.EgressPolicySpec{Destinations: []kagentv1alpha3.EgressDestination{{
			Origin: "https://example.com",
			Rules:  []kagentv1alpha3.EgressRule{secretRule("Authorization", "present"), secretRule("X-Api-Key", "absent")},
		}}},
	}
	policies := krt.NewMutableCollection(nil, []*kagentv1alpha3.EgressPolicy{policy}, opts.WithName("Policies")...)
	present := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "present"}, Data: map[string][]byte{"key": {}}}
	secrets := krt.NewMutableCollection(nil, []*corev1.Secret{present}, opts.WithName("Secrets")...)
	statuses := newEgressPolicyStatuses(policies.AsCollection(), secrets.AsCollection(), opts)

	requireCondition := func(status metav1.ConditionStatus, reason, message string) {
		t.Helper()
		require.EventuallyWithT(t, func(c *assert.CollectT) {
			desired := statuses.GetKey("team-a/egress")
			if !assert.NotNil(c, desired) {
				return
			}
			condition := desired.Status.Conditions[0]
			assert.Equal(c, status, condition.Status)
			assert.Equal(c, reason, condition.Reason)
			assert.Contains(c, condition.Message, message)
		}, 5*time.Second, time.Millisecond)
	}
	requireCondition(metav1.ConditionFalse, kagentv1alpha3.EgressPolicyReasonSecretNotFound, "spec.destinations[0].rules[1].secretKeyRef")
	secrets.UpdateObject(&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "absent"}, Data: map[string][]byte{"key": {}}})
	requireCondition(metav1.ConditionTrue, "Resolved", "")
}
