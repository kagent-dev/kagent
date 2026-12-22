package translator_test

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
	"istio.io/istio/pkg/kube/krt"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/kagent-dev/kagent/go/api/v1alpha3"
	"github.com/kagent-dev/kagent/go/core/internal/egress"
	"github.com/kagent-dev/kagent/go/core/internal/translator"
)

func egressPolicy() (*v1alpha3.EgressPolicy, *corev1.Secret) {
	return &v1alpha3.EgressPolicy{ObjectMeta: metav1.ObjectMeta{Namespace: "test", Name: "tickets"}, Spec: v1alpha3.EgressPolicySpec{
		Destinations: []v1alpha3.EgressDestination{{Origin: "https://tickets.example.com", Rules: []v1alpha3.EgressRule{{
			Header: "Authorization", Prefix: new("Bearer "), SecretKeyRef: &corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: "ticket-auth"}, Key: "token"},
		}}}},
	}}, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "test", Name: "ticket-auth"}, Data: map[string][]byte{"token": []byte("private-ticket-token")}}
}

func TestEgressPolicyCredentialPrefixes(t *testing.T) {
	for _, tc := range []struct {
		name   string
		header string
		prefix *string
		want   string
	}{
		{name: "bearer token", header: "Authorization", prefix: new("Bearer "), want: "Bearer "},
		{name: "API key", header: "X-API-Key"},
		{name: "empty prefix", header: "X-API-Key", prefix: new("")},
		{name: "custom prefix", header: "Authorization", prefix: new("Token "), want: "Token "},
		{name: "literal prefix", header: "Authorization", prefix: new("Token"), want: "Token"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			policy, secret := egressPolicy()
			auth := &policy.Spec.Destinations[0].Rules[0]
			auth.Header, auth.Prefix = tc.header, tc.prefix
			resolution := translator.CompileEgressPolicies(krt.TestingDummyContext{}, mockCollections(t, policy, secret), "test", []v1alpha3.EgressPolicyReference{{Name: policy.Name}})
			require.Empty(t, resolution.Issues)
			access := resolution.Access
			wantHeader := "authorization"
			if tc.header == "X-API-Key" {
				wantHeader = "x-api-key"
			}
			require.Equal(t, []egress.Credential{{Origin: "https://tickets.example.com:443", Header: wantHeader, Prefix: tc.want, URI: "ate-secret://k8s.io/default/test/ticket-auth/token"}}, access.Credentials)
		})
	}
}

func TestEgressPolicyHTTPCredentials(t *testing.T) {
	policy, secret := egressPolicy()
	policy.Spec.Destinations[0].Origin = "http://tickets.example.com:8080"
	resolution := translator.CompileEgressPolicies(krt.TestingDummyContext{}, mockCollections(t, policy, secret), "test", []v1alpha3.EgressPolicyReference{{Name: policy.Name}})
	require.Empty(t, resolution.Issues)
	access := resolution.Access
	require.Equal(t, []string{"http://tickets.example.com:8080"}, access.Destinations)
	require.Equal(t, []egress.Credential{{Origin: "http://tickets.example.com:8080", Header: "authorization", Prefix: "Bearer ", URI: "ate-secret://k8s.io/default/test/ticket-auth/token"}}, access.Credentials)
}

func TestEgressPolicyDeprecatedAuthentication(t *testing.T) {
	t.Run("Given a destination using the deprecated authentication field, when its policy is compiled, assert that it grants the same credential as a one-item rules list", func(t *testing.T) {
		policy, secret := egressPolicy()
		rules := translator.CompileEgressPolicies(krt.TestingDummyContext{}, mockCollections(t, policy, secret), "test", []v1alpha3.EgressPolicyReference{{Name: policy.Name}})
		rule := policy.Spec.Destinations[0].Rules[0]
		policy.Spec.Destinations[0] = v1alpha3.EgressDestination{Origin: policy.Spec.Destinations[0].Origin, Authentication: &rule} //nolint:staticcheck // SA1019: exercises the deprecated field
		legacy := translator.CompileEgressPolicies(krt.TestingDummyContext{}, mockCollections(t, policy, secret), "test", []v1alpha3.EgressPolicyReference{{Name: policy.Name}})
		require.Empty(t, legacy.Issues)
		require.Equal(t, rules.Access, legacy.Access)
		require.Len(t, legacy.Access.Credentials, 1)
	})
}

func TestEgressPolicyMultipleCredentials(t *testing.T) {
	t.Run("Given a destination with two rules, when its policy is compiled, assert that each header gets its own credential", func(t *testing.T) {
		policy, secret := egressPolicy()
		destination := &policy.Spec.Destinations[0]
		bearer := destination.Rules[0]
		destination.Rules = []v1alpha3.EgressRule{
			bearer,
			{Header: "X-API-Key", SecretKeyRef: bearer.SecretKeyRef},
		}
		resolution := translator.CompileEgressPolicies(krt.TestingDummyContext{}, mockCollections(t, policy, secret), "test", []v1alpha3.EgressPolicyReference{{Name: policy.Name}})
		require.Empty(t, resolution.Issues)
		require.Equal(t, []string{"https://tickets.example.com:443"}, resolution.Access.Destinations)
		require.Equal(t, []egress.Credential{
			{Origin: "https://tickets.example.com:443", Header: "authorization", Prefix: "Bearer ", URI: "ate-secret://k8s.io/default/test/ticket-auth/token"},
			{Origin: "https://tickets.example.com:443", Header: "x-api-key", URI: "ate-secret://k8s.io/default/test/ticket-auth/token"},
		}, resolution.Access.Credentials)
	})
	t.Run("Given a destination with a Secret rule and a credential provider rule, when its policy is compiled, assert that each header gets its own credential", func(t *testing.T) {
		policy, secret := egressPolicy()
		destination := &policy.Spec.Destinations[0]
		bearer := destination.Rules[0]
		destination.Rules = []v1alpha3.EgressRule{
			bearer,
			{Header: "X-API-Key", CredentialProvider: &v1alpha3.EgressCredentialProvider{Name: "github-app.example.com", Path: "my-org/token"}},
		}
		resolution := translator.CompileEgressPolicies(krt.TestingDummyContext{}, mockCollections(t, policy, secret), "test", []v1alpha3.EgressPolicyReference{{Name: policy.Name}})
		require.Empty(t, resolution.Issues)
		require.Equal(t, []egress.Credential{
			{Origin: "https://tickets.example.com:443", Header: "authorization", Prefix: "Bearer ", URI: "ate-secret://k8s.io/default/test/ticket-auth/token"},
			{Origin: "https://tickets.example.com:443", Header: "x-api-key", URI: "ate-secret://github-app.example.com/test/my-org/token"},
		}, resolution.Access.Credentials)
	})
}

func TestAgentEgressPoliciesDoNotChangeRuntimeAcrossHarnesses(t *testing.T) {
	for _, kind := range []string{"kagent", "codex", "claude", "byo"} {
		t.Run(kind, func(t *testing.T) {
			policy, secret := egressPolicy()
			harness := &v1alpha3.Harness{ObjectMeta: metav1.ObjectMeta{Namespace: "test", Name: "runner"}, Spec: v1alpha3.HarnessSpec{
				Workload:  v1alpha3.HarnessWorkload{Image: new("runtime@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")},
				Substrate: v1alpha3.RuntimeSubstratePolicy{WorkerPoolRef: v1alpha3.WorkerPoolReference{Name: "default"}, SnapshotPolicy: v1alpha3.RuntimeSnapshotPolicy{Location: "snapshots"}},
			}}
			switch kind {
			case "kagent":
				harness.Spec.Kagent = &v1alpha3.KagentHarness{}
			case "codex":
				harness.Spec.Codex = &v1alpha3.CodexHarness{}
			case "claude":
				harness.Spec.Claude = &v1alpha3.ClaudeHarness{}
			case "byo":
				harness.Spec.BYO = &v1alpha3.BYOHarness{}
			}
			model := modelConfig()
			if kind == "codex" {
				model.Spec.APIKeySecret, model.Spec.APIKeySecretKey = secret.Name, "token"
				model.Spec.OpenAI = &v1alpha3.OpenAIConfig{APIFormat: new(v1alpha3.OpenAIAPIFormatResponses)}
			}
			if kind == "claude" {
				model.Spec.Provider, model.Spec.Model = v1alpha3.ModelProviderAnthropic, "claude-sonnet-4-5"
				model.Spec.APIKeySecret, model.Spec.APIKeySecretKey = secret.Name, "token"
			}
			template := &v1alpha3.AgentTemplate{ObjectMeta: metav1.ObjectMeta{Namespace: "test", Name: "helper"}, Spec: v1alpha3.AgentTemplateSpec{ModelConfig: &v1alpha3.ModelConfigReference{Name: model.Name}, SystemPrompt: "help"}}
			agent := inlineAgent(harness, template)
			agent.Spec.EgressPolicyRefs = []v1alpha3.EgressPolicyReference{{Name: policy.Name}}
			compile := func() *translator.CompileResult {
				result, err := compiler(t, model, harness, policy, secret).CompileAgent(t.Context(), agent)
				require.NoError(t, err)
				return result
			}
			result := compile()
			var recorded struct{ Spec v1alpha3.AgentSpec }
			require.NoError(t, json.Unmarshal(result.Provenance, &recorded))
			require.Equal(t, agent.Spec, recorded.Spec, "record the full source spec, including live policy references")
			require.NotContains(t, result.EgressDestinations, "https://tickets.example.com:443")
			require.NotEmpty(t, result.EgressDestinations, "preserve inferred integration access")
			for _, binding := range result.Credentials {
				require.NotEqual(t, "https://tickets.example.com:443", binding.Origin)
			}
			encoded, err := json.Marshal(result)
			require.NoError(t, err)
			require.NotContains(t, string(encoded), string(secret.Data["token"]))
			original, err := result.Digest()
			require.NoError(t, err)
			secret.Data["token"], secret.UID = []byte("rotated-token"), "replacement"
			rotated, err := compile().Digest()
			require.NoError(t, err)
			require.Equal(t, original, rotated)
			policy.Spec.Destinations = append(policy.Spec.Destinations, v1alpha3.EgressDestination{Origin: "https://registry.npmjs.org"})
			changed := compile()
			updated, err := changed.Digest()
			require.NoError(t, err)
			require.Equal(t, original, updated)
			agent.Spec.EgressPolicyRefs = nil
			unreferenced, err := compile().Digest()
			require.NoError(t, err)
			require.Equal(t, original, unreferenced)
			agent.Spec.EgressPolicyRefs = []v1alpha3.EgressPolicyReference{{Name: policy.Name}}
			require.NotContains(t, result.EgressDestinations, "https://registry.npmjs.org:443", "previous revision remains pinned")
			// Conflicting and missing policies are independent of runtime compilation.
			policy.Spec.Destinations[0].Origin = "https://api.openai.com"
			auth := &policy.Spec.Destinations[0].Rules[0]
			if kind == "claude" {
				policy.Spec.Destinations[0].Origin = "https://api.anthropic.com"
				auth.Header, auth.Prefix = "x-api-key", nil
			}
			auth.SecretKeyRef.Key = "alternate"
			secret.Data["alternate"] = []byte("different-token")
			model.Spec.APIKeySecret, model.Spec.APIKeySecretKey = secret.Name, "token"
			_, err = compiler(t, model, harness, policy, secret).CompileAgent(t.Context(), agent)
			require.NoError(t, err)
			withConflict, err := compile().Digest()
			require.NoError(t, err)
			agent.Spec.EgressPolicyRefs = []v1alpha3.EgressPolicyReference{{Name: "missing"}}
			missing, err := compile().Digest()
			require.NoError(t, err)
			require.Equal(t, withConflict, missing)
			// Codex and Claude reject caller-token passthrough independently.
			if kind == "claude" || kind == "codex" {
				return
			}
			model.Spec.APIKeySecret, model.Spec.APIKeySecretKey = "", ""
			model.Spec.TokenPassthrough = new(true)
			_, err = compiler(t, model, harness, policy, secret).CompileAgent(t.Context(), agent)
			require.NoError(t, err)
		})
	}
}

func TestEgressPolicyResolutionFailsClosed(t *testing.T) {
	for _, name := range []string{"missing policy", "other namespace", "missing secret", "missing key", "optional secret", "wildcard auth", "empty auth", "missing header", "protected header", "invalid prefix", "conflicting auth", "conflicting prefix", "wildcard rules", "invalid entry in rules", "missing key in rules", "duplicate header in rules", "both auth fields"} {
		t.Run(name, func(t *testing.T) {
			policy, secret := egressPolicy()
			objects := []any{policy, secret}
			refs := []v1alpha3.EgressPolicyReference{{Name: policy.Name}}
			switch name {
			case "missing policy":
				objects = []any{secret}
			case "other namespace":
				policy.Namespace = "other"
			case "missing secret":
				objects = []any{policy}
			case "missing key":
				secret.Data = nil
			case "optional secret":
				policy.Spec.Destinations[0].Rules[0].SecretKeyRef.Optional = new(true)
			case "wildcard auth":
				policy.Spec.Destinations[0].Origin = "https://*.example.com"
			case "empty auth":
				policy.Spec.Destinations[0].Rules[0] = v1alpha3.EgressRule{}
			case "missing header":
				policy.Spec.Destinations[0].Rules[0].Header = ""
			case "protected header":
				policy.Spec.Destinations[0].Rules[0].Header = "Host"
			case "invalid prefix":
				policy.Spec.Destinations[0].Rules[0].Prefix = new("Bearer\r\nInjected: ")
			case "wildcard rules", "invalid entry in rules", "missing key in rules", "duplicate header in rules":
				auth := policy.Spec.Destinations[0].Rules[0]
				second := v1alpha3.EgressRule{Header: "X-API-Key", SecretKeyRef: auth.SecretKeyRef.DeepCopy()}
				switch name {
				case "wildcard rules":
					policy.Spec.Destinations[0].Origin = "https://*.example.com"
				case "invalid entry in rules":
					second.Header = "Host"
				case "missing key in rules":
					second.SecretKeyRef.Key = "absent"
				case "duplicate header in rules":
					second.Header, second.Prefix = "authorization", new("Token ")
				}
				policy.Spec.Destinations[0].Rules = []v1alpha3.EgressRule{auth, second}
			case "both auth fields":
				auth := policy.Spec.Destinations[0].Rules[0]
				policy.Spec.Destinations[0] = v1alpha3.EgressDestination{
					Origin: policy.Spec.Destinations[0].Origin, Authentication: &auth, //nolint:staticcheck // SA1019: exercises the deprecated field
					Rules: []v1alpha3.EgressRule{{Header: "X-API-Key", SecretKeyRef: auth.SecretKeyRef.DeepCopy()}},
				}
			case "conflicting auth", "conflicting prefix":
				other := policy.DeepCopy()
				other.Name = "other"
				if name == "conflicting prefix" {
					other.Spec.Destinations[0].Rules[0].Prefix = new("Token ")
				} else {
					other.Spec.Destinations[0].Rules[0].SecretKeyRef.Key = "other"
					secret.Data["other"] = []byte("different")
				}
				objects = append(objects, other)
				refs = append(refs, v1alpha3.EgressPolicyReference{Name: other.Name})
			}
			resolution := translator.CompileEgressPolicies(krt.TestingDummyContext{}, mockCollections(t, objects...), "test", refs)
			if name == "conflicting auth" || name == "conflicting prefix" {
				require.Empty(t, resolution.Issues, "individually valid policies reach admission")
				_, err := egress.CanonicalAccess(resolution.Access.Destinations, resolution.Access.Credentials, nil)
				require.Error(t, err)
			} else {
				require.Len(t, resolution.Issues, 1)
				require.Empty(t, resolution.Access.Destinations)
				if name == "both auth fields" {
					require.Contains(t, resolution.Issues[0].Message, "not both")
				}
			}
		})
	}
}

func TestEgressPoliciesMergeCredentialsAndOrigins(t *testing.T) {
	policy, secret := egressPolicy()
	other := policy.DeepCopy()
	other.Name = "registries"
	other.Spec.Destinations = append(other.Spec.Destinations, v1alpha3.EgressDestination{Origin: "https://*.npmjs.org"}, v1alpha3.EgressDestination{
		Origin: "https://tickets.example.com:8443", Rules: []v1alpha3.EgressRule{{Header: "X-API-Key", SecretKeyRef: policy.Spec.Destinations[0].Rules[0].SecretKeyRef}},
	})
	collections := mockCollections(t, policy, other, secret)
	refs := []v1alpha3.EgressPolicyReference{{Name: policy.Name}, {Name: other.Name}}
	resolution := translator.CompileEgressPolicies(krt.TestingDummyContext{}, collections, "test", refs)
	require.Empty(t, resolution.Issues)
	access, err := egress.CanonicalAccess(resolution.Access.Destinations, resolution.Access.Credentials, nil)
	require.NoError(t, err)
	require.Len(t, access.Destinations, 3)
	require.Len(t, access.Credentials, 2)
	require.Equal(t, "x-api-key", access.Credentials[1].Header)
	refs[0], refs[1] = refs[1], refs[0]
	reversed := translator.CompileEgressPolicies(krt.TestingDummyContext{}, collections, "test", refs)
	require.Empty(t, reversed.Issues)
	canonical, err := egress.CanonicalAccess(reversed.Access.Destinations, reversed.Access.Credentials, nil)
	require.NoError(t, err)
	require.Equal(t, access, canonical)
}

func TestEgressPoliciesResolveIndependently(t *testing.T) {
	policy, secret := egressPolicy()
	resolution := translator.CompileEgressPolicies(krt.TestingDummyContext{}, mockCollections(t, policy, secret), "test",
		[]v1alpha3.EgressPolicyReference{{Name: "z-missing"}, {Name: policy.Name}, {Name: "a-missing"}})
	require.Equal(t, []string{"https://tickets.example.com:443"}, resolution.Access.Destinations)
	require.Len(t, resolution.Access.Credentials, 1)
	require.Len(t, resolution.Issues, 2)
	require.Equal(t, "test/a-missing", resolution.Issues[0].Policy)
	require.Equal(t, v1alpha3.EgressPoliciesReasonNotFound, resolution.Issues[0].Reason)
	require.Equal(t, "test/z-missing", resolution.Issues[1].Policy)
}

func TestInvalidEgressReferencesRevokeAll(t *testing.T) {
	for _, name := range []string{"too many", "invalid name"} {
		t.Run(name, func(t *testing.T) {
			policy, secret := egressPolicy()
			refs := []v1alpha3.EgressPolicyReference{{Name: policy.Name}}
			if name == "invalid name" {
				refs = append(refs, v1alpha3.EgressPolicyReference{Name: "Invalid!"})
			} else {
				for range 16 {
					refs = append(refs, v1alpha3.EgressPolicyReference{Name: policy.Name})
				}
			}
			resolution := translator.CompileEgressPolicies(krt.TestingDummyContext{}, mockCollections(t, policy, secret), "test", refs)
			require.Empty(t, resolution.Access.Destinations)
			require.Empty(t, resolution.Access.Credentials)
			require.Len(t, resolution.Issues, len(refs))
			for _, issue := range resolution.Issues {
				require.Equal(t, v1alpha3.EgressPoliciesReasonInvalidEgressPolicy, issue.Reason)
			}
		})
	}
}

func providerEgressPolicy(namespace, provider, path string) *v1alpha3.EgressPolicy {
	return &v1alpha3.EgressPolicy{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "github"}, Spec: v1alpha3.EgressPolicySpec{
		Destinations: []v1alpha3.EgressDestination{{Origin: "https://api.github.com", Rules: []v1alpha3.EgressRule{{
			Header: "Authorization", Prefix: new("token "), CredentialProvider: &v1alpha3.EgressCredentialProvider{Name: provider, Path: path},
		}}}},
	}}
}

func compileProviderPolicy(t *testing.T, policy *v1alpha3.EgressPolicy) translator.EgressGrantResolution {
	t.Helper()
	return translator.CompileEgressPolicies(krt.TestingDummyContext{}, mockCollections(t, policy), policy.Namespace, []v1alpha3.EgressPolicyReference{{Name: policy.Name}})
}

func TestEgressPolicyCredentialProvider(t *testing.T) {
	const provider = "github-app.example.com"

	t.Run("Given a policy in team-a, when it names a provider, assert that the credential URI names the provider, the policy namespace and the path", func(t *testing.T) {
		resolution := compileProviderPolicy(t, providerEgressPolicy("team-a", provider, "my-org/token"))
		require.Empty(t, resolution.Issues)
		require.Equal(t, []egress.Credential{{Origin: "https://api.github.com:443", Header: "authorization", Prefix: "token ", URI: "ate-secret://github-app.example.com/team-a/my-org/token"}}, resolution.Access.Credentials)
	})

	t.Run("Given a policy in team-b, when it names the same provider and path, assert that its URI carries its own namespace", func(t *testing.T) {
		resolution := compileProviderPolicy(t, providerEgressPolicy("team-b", provider, "my-org/token"))
		require.Empty(t, resolution.Issues)
		require.Equal(t, "ate-secret://github-app.example.com/team-b/my-org/token", resolution.Access.Credentials[0].URI)
	})

	for _, scenario := range []struct {
		name, provider, path, message string
	}{
		{"the reserved Kubernetes Secret provider", "k8s.io", "default/other/auth/token", "reserved"},
		{"a reserved kagent provider", "caller-token.kagent.dev", "token", "reserved"},
		{"a path that climbs to another namespace", provider, "../team-b/token", "path"},
		{"a path with an empty segment", provider, "my-org//token", "path"},
		{"a path with a leading slash", provider, "/team-b/token", "path"},
		{"a percent-encoded path", provider, "..%2Fteam-b/token", "path"},
		{"a path with a query", provider, "token?namespace=team-b", "path"},
		{"an empty path", provider, "", "path"},
		{"a provider name with a path", provider + "/team-b", "token", "DNS name"},
	} {
		t.Run("Given a policy in team-a, when it names "+scenario.name+", assert that the policy grants nothing", func(t *testing.T) {
			resolution := compileProviderPolicy(t, providerEgressPolicy("team-a", scenario.provider, scenario.path))
			require.Empty(t, resolution.Access.Destinations)
			require.Empty(t, resolution.Access.Credentials)
			require.Len(t, resolution.Issues, 1)
			require.Equal(t, "team-a/github", resolution.Issues[0].Policy)
			require.Equal(t, v1alpha3.EgressPoliciesReasonInvalidEgressPolicy, resolution.Issues[0].Reason)
			require.Contains(t, resolution.Issues[0].Message, scenario.message)
		})
	}

	t.Run("Given a policy in team-a, when it sets a provider and a Secret on one destination, assert that the policy grants nothing", func(t *testing.T) {
		policy := providerEgressPolicy("team-a", provider, "token")
		policy.Spec.Destinations[0].Rules[0].SecretKeyRef = &corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: "auth"}, Key: "token"}
		resolution := compileProviderPolicy(t, policy)
		require.Empty(t, resolution.Access.Credentials)
		require.Len(t, resolution.Issues, 1)
		require.Contains(t, resolution.Issues[0].Message, "exactly one")
	})
}

func TestEgressPolicyReferenceKinds(t *testing.T) {
	t.Run("Given an EgressPolicy, when a reference names its group and kind, assert that its grant applies", func(t *testing.T) {
		policy, secret := egressPolicy()
		refs := []v1alpha3.EgressPolicyReference{{Group: new("api.kagent.dev"), Kind: new("EgressPolicy"), Name: policy.Name}}
		resolution := translator.CompileEgressPolicies(krt.TestingDummyContext{}, mockCollections(t, policy, secret), "test", refs)
		require.Empty(t, resolution.Issues)
		require.Equal(t, []string{"https://tickets.example.com:443"}, resolution.Access.Destinations)
	})
	t.Run("Given an EgressPolicy with the same name, when a reference names another kind, assert that it reports InvalidKind and grants nothing", func(t *testing.T) {
		policy, secret := egressPolicy()
		refs := []v1alpha3.EgressPolicyReference{{Group: new("example.com"), Kind: new("Grant"), Name: policy.Name}}
		resolution := translator.CompileEgressPolicies(krt.TestingDummyContext{}, mockCollections(t, policy, secret), "test", refs)
		require.Empty(t, resolution.Access.Destinations)
		require.Empty(t, resolution.Access.Credentials)
		require.Len(t, resolution.Issues, 1)
		issue := resolution.Issues[0]
		require.Equal(t, "test/tickets", issue.Policy)
		require.Equal(t, v1alpha3.EgressPoliciesReasonInvalidKind, issue.Reason)
		require.NotContains(t, issue.Message, issue.Policy, "the condition already prefixes the key")
	})
	t.Run("Given an EgressPolicy, when the list also names another kind, assert that the policy applies and only the other reference reports InvalidKind", func(t *testing.T) {
		policy, secret := egressPolicy()
		refs := []v1alpha3.EgressPolicyReference{{Group: new("example.com"), Kind: new("Grant"), Name: "search"}, {Name: policy.Name}}
		resolution := translator.CompileEgressPolicies(krt.TestingDummyContext{}, mockCollections(t, policy, secret), "test", refs)
		require.Equal(t, []string{"https://tickets.example.com:443"}, resolution.Access.Destinations)
		require.Len(t, resolution.Access.Credentials, 1)
		require.Len(t, resolution.Issues, 1)
		require.Equal(t, "test/search", resolution.Issues[0].Policy)
		require.Equal(t, v1alpha3.EgressPoliciesReasonInvalidKind, resolution.Issues[0].Reason)
	})
	t.Run("Given no EgressPolicy, when a reference names it, assert that NotFound names the EgressPolicy resource", func(t *testing.T) {
		resolution := translator.CompileEgressPolicies(krt.TestingDummyContext{}, mockCollections(t), "test", []v1alpha3.EgressPolicyReference{{Name: "tickets"}})
		require.Equal(t, []translator.EgressGrantIssue{{Policy: "test/tickets", Reason: v1alpha3.EgressPoliciesReasonNotFound, Message: `egresspolicies.api.kagent.dev "tickets" not found`}}, resolution.Issues)
	})
}

func TestEgressPolicyTLSPassthrough(t *testing.T) {
	passthrough := func(hostnames []string, ports ...int32) v1alpha3.EgressTLSPassthrough {
		return v1alpha3.EgressTLSPassthrough{Hostnames: hostnames, Ports: v1alpha3.EgressPorts{Numbers: ports}}
	}
	compile := func(t *testing.T, spec v1alpha3.EgressPolicySpec) translator.EgressGrantResolution {
		t.Helper()
		policy, secret := egressPolicy()
		policy.Spec = spec
		return translator.CompileEgressPolicies(krt.TestingDummyContext{}, mockCollections(t, policy, secret), "test", []v1alpha3.EgressPolicyReference{{Name: policy.Name}})
	}
	t.Run("Given a policy with only a passthrough entry, when it is compiled, assert that every hostname is granted on every port", func(t *testing.T) {
		resolution := compile(t, v1alpha3.EgressPolicySpec{TLSPassthrough: []v1alpha3.EgressTLSPassthrough{passthrough([]string{"Cache.example.com", "*.example.net"}, 443, 8443)}})
		require.Empty(t, resolution.Issues)
		require.Equal(t, []string{"tls://*.example.net:443", "tls://*.example.net:8443", "tls://cache.example.com:443", "tls://cache.example.com:8443"}, resolution.Access.Destinations)
		require.Empty(t, resolution.Access.Credentials)
	})
	t.Run("Given a policy with a credentialed destination, when a passthrough entry for another host is added and compiled, assert that both are granted and the credential stays on its origin", func(t *testing.T) {
		policy, _ := egressPolicy()
		spec := policy.Spec
		spec.TLSPassthrough = []v1alpha3.EgressTLSPassthrough{passthrough([]string{"cache.example.com"}, 443)}
		resolution := compile(t, spec)
		require.Empty(t, resolution.Issues)
		require.Equal(t, []string{"https://tickets.example.com:443", "tls://cache.example.com:443"}, resolution.Access.Destinations)
		require.Len(t, resolution.Access.Credentials, 1)
		require.Equal(t, "https://tickets.example.com:443", resolution.Access.Credentials[0].Origin)
	})
	for name, spec := range map[string]v1alpha3.EgressPolicySpec{
		"passes through a destination's host and port": {
			Destinations:   []v1alpha3.EgressDestination{{Origin: "https://cache.example.com"}},
			TLSPassthrough: []v1alpha3.EgressTLSPassthrough{passthrough([]string{"cache.example.com"}, 443)},
		},
		"has neither destinations nor passthrough entries": {},
		"has a passthrough entry without hostnames":        {TLSPassthrough: []v1alpha3.EgressTLSPassthrough{passthrough([]string{"cache.example.com"}, 443), passthrough(nil, 443)}},
		"has a passthrough entry without ports":            {TLSPassthrough: []v1alpha3.EgressTLSPassthrough{passthrough([]string{"cache.example.com"}, 443), passthrough([]string{"other.example.com"})}},
		"passes through an IP address":                     {TLSPassthrough: []v1alpha3.EgressTLSPassthrough{passthrough([]string{"192.0.2.1"}, 443)}},
		"passes through a hostname with a port":            {TLSPassthrough: []v1alpha3.EgressTLSPassthrough{passthrough([]string{"cache.example.com:8443"}, 443)}},
		"passes through port zero":                         {TLSPassthrough: []v1alpha3.EgressTLSPassthrough{passthrough([]string{"cache.example.com"}, 0)}},
		"grants more than 64 hostname and port pairs": {
			Destinations:   []v1alpha3.EgressDestination{{Origin: "https://api.example.com"}},
			TLSPassthrough: []v1alpha3.EgressTLSPassthrough{passthrough([]string{"a.example.com", "b.example.com", "c.example.com", "d.example.com", "e.example.com", "f.example.com", "g.example.com", "h.example.com"}, 1, 2, 3, 4, 5, 6, 7, 8)},
		},
	} {
		t.Run("Given a policy that "+name+", when it is compiled, assert that it grants nothing", func(t *testing.T) {
			resolution := compile(t, spec)
			require.Len(t, resolution.Issues, 1)
			require.Equal(t, v1alpha3.EgressPoliciesReasonInvalidEgressPolicy, resolution.Issues[0].Reason)
			require.Empty(t, resolution.Access.Destinations)
		})
	}
	t.Run("Given a policy that passes through a host, when another policy grants that host and port as HTTPS, assert that each compiles and their union conflicts", func(t *testing.T) {
		policy, secret := egressPolicy()
		other := policy.DeepCopy()
		other.Name = "passthrough"
		other.Spec = v1alpha3.EgressPolicySpec{TLSPassthrough: []v1alpha3.EgressTLSPassthrough{passthrough([]string{"tickets.example.com"}, 443)}}
		resolution := translator.CompileEgressPolicies(krt.TestingDummyContext{}, mockCollections(t, policy, other, secret), "test", []v1alpha3.EgressPolicyReference{{Name: policy.Name}, {Name: other.Name}})
		require.Empty(t, resolution.Issues, "individually valid policies reach admission")
		_, err := egress.CanonicalAccess(resolution.Access.Destinations, resolution.Access.Credentials, nil)
		require.ErrorContains(t, err, "both intercepted and passed through")
	})
}
