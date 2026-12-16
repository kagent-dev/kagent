package e2e_test

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kagent-dev/kagent/go/api/v1alpha3"
	"github.com/kagent-dev/kagent/go/core/test/e2efixture"
)

func TestEgressPolicyCredentialDelivery(t *testing.T) {
	t.Parallel()
	testEgressCredentialDelivery(t, func(origin string, ref *corev1.SecretKeySelector) []v1alpha3.EgressPolicySpec {
		var specs []v1alpha3.EgressPolicySpec
		for _, authentication := range []*v1alpha3.EgressRule{
			{Header: "Authorization", Prefix: new("Bearer "), SecretKeyRef: ref},
			{Header: "X-API-Key", SecretKeyRef: ref},
		} {
			specs = append(specs, v1alpha3.EgressPolicySpec{Destinations: []v1alpha3.EgressDestination{{Origin: origin, Authentication: authentication}}})
		}
		return specs
	})
}

// Given one EgressPolicy whose destination lists two rules, when an agent
// selects it, assert that the gateway injects both headers on a single request.
func TestEgressPolicyMultiHeaderCredentialDelivery(t *testing.T) {
	t.Parallel()
	testEgressCredentialDelivery(t, func(origin string, ref *corev1.SecretKeySelector) []v1alpha3.EgressPolicySpec {
		return []v1alpha3.EgressPolicySpec{{Destinations: []v1alpha3.EgressDestination{{Origin: origin, Rules: []v1alpha3.EgressRule{
			{Header: "Authorization", Prefix: new("Bearer "), SecretKeyRef: ref},
			{Header: "X-API-Key", SecretKeyRef: ref},
		}}}}}
	})
}

func testEgressCredentialDelivery(t *testing.T, policies func(origin string, ref *corev1.SecretKeySelector) []v1alpha3.EgressPolicySpec) {
	t.Helper()
	target := interactionTarget(t)
	kube := e2efixture.KubeClient(t)
	const token = "explicit-policy-test-token"
	destination := startAuthenticatedEgressDestination(t, token)
	image := publishSkillImage(t)
	forEachHarness(t, func(t *testing.T, harness testHarness) {
		t.Parallel()
		modelURL, model, runs := startEgressSkillMock(t, harness.skillsRoot(), destination, "credentials")
		config := harness.createModel(t, kube, modelURL, nil)
		template := &v1alpha3.AgentTemplate{ObjectMeta: metav1.ObjectMeta{GenerateName: "egress-credentials-", Namespace: "kagent", Labels: harness.labels()}, Spec: v1alpha3.AgentTemplateSpec{
			ModelConfig: &v1alpha3.ModelConfigReference{Name: config.Name}, SystemPrompt: "Load the egress skill and run its probe.",
			Skills: []v1alpha3.AgentTemplateSkill{{Name: "egress", Source: v1alpha3.ArtifactSource{OCI: image, Path: "egress"}}},
		}}
		createAndWaitInteractionTemplate(t, harness, kube, template)
		fixture := newInteractionFixtureForTemplate(t, harness, target, template.Name)
		secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{GenerateName: "egress-header-", Namespace: "kagent"}, StringData: map[string]string{"token": token}}
		require.NoError(t, kube.Create(t.Context(), secret))
		t.Cleanup(func() { assert.NoError(t, ctrlclient.IgnoreNotFound(kube.Delete(context.Background(), secret))) })
		ref := corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: secret.Name}, Key: "token"}
		var refs []v1alpha3.EgressPolicyReference
		for _, spec := range policies(destination, &ref) {
			policy := &v1alpha3.EgressPolicy{ObjectMeta: metav1.ObjectMeta{GenerateName: "egress-header-", Namespace: "kagent"}, Spec: spec}
			require.NoError(t, kube.Create(t.Context(), policy))
			t.Cleanup(func() { assert.NoError(t, ctrlclient.IgnoreNotFound(kube.Delete(context.Background(), policy))) })
			refs = append(refs, v1alpha3.EgressPolicyReference{Name: policy.Name})
		}
		run := runs("credentials")
		finish := runEgressSkill(t, fixture, model, run, "initial_DENIED", "authenticated_ALLOWED")
		run.expect(t, "initial", "DENIED")
		agent := &v1alpha3.Agent{}
		require.NoError(t, kube.Get(t.Context(), ctrlclient.ObjectKey{Namespace: "kagent", Name: template.Name}, agent))
		agent.Spec.EgressPolicyRefs = refs
		require.NoError(t, kube.Update(t.Context(), agent))
		run.setPhase("authenticated")
		run.expect(t, "authenticated", "ALLOWED")
		// The HTTP server returns success only when both placeholders have been
		// replaced from the Secret, with and without a prefix respectively.
		finish()
	})
}

func startAuthenticatedEgressDestination(t *testing.T, token string) string {
	t.Helper()
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token || r.Header.Get("X-API-Key") != token {
			http.Error(w, "credential injection required", http.StatusForbidden)
			return
		}
		_, _ = io.WriteString(w, "EGRESS_DESTINATION_AUTHENTICATED\n")
	}))
	require.NoError(t, server.Listener.Close())
	listener, err := net.Listen("tcp", "0.0.0.0:0")
	require.NoError(t, err)
	server.Listener = listener
	origin := e2efixture.ReachableServerURL(t, "http://"+listener.Addr().String(), "")
	parsed, err := url.Parse(origin)
	require.NoError(t, err)
	server.Start()
	t.Cleanup(server.Close)
	// Prove a successful fetch cannot be produced by a missing/unchanged header.
	for _, value := range []string{"", "kagent-credential-injected"} {
		request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+net.JoinHostPort("127.0.0.1", parsed.Port()), nil)
		require.NoError(t, err)
		request.Header.Set("Authorization", "Bearer "+value)
		request.Header.Set("X-API-Key", value)
		response, err := server.Client().Do(request)
		require.NoError(t, err)
		require.NoError(t, response.Body.Close())
		require.Equal(t, http.StatusForbidden, response.StatusCode)
	}
	return origin
}

func TestEgressPolicyCredentialProvider(t *testing.T) {
	t.Parallel()
	providerPolicy := func(namespace, provider, path string) *v1alpha3.EgressPolicy {
		return &v1alpha3.EgressPolicy{
			ObjectMeta: metav1.ObjectMeta{GenerateName: "provider-", Namespace: namespace},
			Spec: v1alpha3.EgressPolicySpec{Destinations: []v1alpha3.EgressDestination{{
				Origin: "https://api.example.com",
				Authentication: &v1alpha3.EgressRule{
					Header:             "Authorization",
					CredentialProvider: &v1alpha3.EgressCredentialProvider{Name: provider, Path: path},
				},
			}}},
		}
	}

	t.Run("Given a SandboxTemplate, when it selects a policy naming an external provider, assert that the policy is applied", func(t *testing.T) {
		t.Parallel()
		f := newSandboxFixture(t)
		kube := e2efixture.KubeClient(t)
		policy := providerPolicy(f.template.Namespace, "github-app.example.com", "my-org/token")
		require.NoError(t, kube.Create(f.ctx, policy))
		t.Cleanup(func() { assert.NoError(t, ctrlclient.IgnoreNotFound(kube.Delete(context.Background(), policy))) })
		template := &v1alpha3.SandboxTemplate{}
		key := ctrlclient.ObjectKey{Namespace: f.template.Namespace, Name: f.template.Name}
		require.NoError(t, kube.Get(f.ctx, key, template))
		base := template.DeepCopy()
		template.Spec.EgressPolicyRefs = []v1alpha3.EgressPolicyReference{{Name: policy.Name}}
		require.NoError(t, kube.Patch(f.ctx, template, ctrlclient.MergeFrom(base)))

		var condition *metav1.Condition
		require.NoError(t, wait.PollUntilContextTimeout(f.ctx, 200*time.Millisecond, time.Minute, true, func(ctx context.Context) (bool, error) {
			if err := kube.Get(ctx, key, template); err != nil {
				return false, err
			}
			condition = apimeta.FindStatusCondition(template.Status.Conditions, v1alpha3.SandboxTemplateConditionEgressPoliciesApplied)
			return condition != nil && condition.ObservedGeneration == template.Generation, nil
		}))
		require.Equal(t, metav1.ConditionTrue, condition.Status, condition.Message)
		require.Equal(t, v1alpha3.EgressPoliciesReasonApplied, condition.Reason)
	})

	scenarios := []struct{ name, provider, path string }{
		{"the Kubernetes Secret provider", "k8s.io", "default/other/secret/key"},
		{"a kagent provider", "caller-token.kagent.dev", "token"},
		{"a path that leaves its namespace", "github-app.example.com", "../other/token"},
	}
	for _, scenario := range scenarios {
		t.Run("Given the EgressPolicy API, when a policy names "+scenario.name+", assert that admission rejects it", func(t *testing.T) {
			t.Parallel()
			kube := e2efixture.KubeClient(t)
			policy := providerPolicy("kagent", scenario.provider, scenario.path)
			err := kube.Create(t.Context(), policy)
			if err == nil {
				require.NoError(t, kube.Delete(context.Background(), policy))
			}
			require.True(t, apierrors.IsInvalid(err), "got %v", err)
		})
	}
}
