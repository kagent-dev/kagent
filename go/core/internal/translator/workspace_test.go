// Copyright 2026 The kagent Authors
// SPDX-License-Identifier: Apache-2.0

package translator_test

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
	"istio.io/istio/pkg/kube/krt"
	"istio.io/istio/pkg/kube/krt/krttest"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/kagent-dev/kagent/go/api/bootstrap"
	configv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/config/v1"
	"github.com/kagent-dev/kagent/go/api/v1alpha3"
	"github.com/kagent-dev/kagent/go/core/internal/egress"
	"github.com/kagent-dev/kagent/go/core/internal/substrate"
	"github.com/kagent-dev/kagent/go/core/internal/translator"
)

func workspaceInputs() (*v1alpha3.Agent, *v1alpha3.AgentTemplate, *v1alpha3.Harness, *corev1.Secret) {
	template := &v1alpha3.AgentTemplate{ObjectMeta: metav1.ObjectMeta{Name: "coding", Namespace: "test"}, Spec: v1alpha3.AgentTemplateSpec{
		ModelConfig: &v1alpha3.ModelConfigReference{Name: "default-model"}, SystemPrompt: "help",
	}}
	harness := &v1alpha3.Harness{ObjectMeta: metav1.ObjectMeta{Name: "runtime", Namespace: "test"}, Spec: v1alpha3.HarnessSpec{
		Kagent:    &v1alpha3.KagentHarness{},
		Substrate: v1alpha3.RuntimeSubstratePolicy{WorkerPoolRef: v1alpha3.WorkerPoolReference{Name: "default"}, SnapshotPolicy: v1alpha3.RuntimeSnapshotPolicy{Location: "snapshots"}},
	}}
	agent := &v1alpha3.Agent{ObjectMeta: metav1.ObjectMeta{Name: "coder", Namespace: "test", UID: "uid"}, Spec: v1alpha3.AgentSpec{Template: v1alpha3.AgentTemplateSource{Ref: &corev1.LocalObjectReference{Name: template.Name}}, HarnessRef: corev1.LocalObjectReference{Name: harness.Name}}}
	agent.Spec.Workspace = &v1alpha3.WorkspaceSpec{Repositories: []v1alpha3.GitWorkspaceSource{{URL: "https://github.com/org/repo.git", Ref: "main", CredentialRef: &corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: "git"}, Key: "authorization"}}}}
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "git", Namespace: "test"}, Data: map[string][]byte{"authorization": []byte("Bearer private-token")}}
	return agent, template, harness, secret
}

func TestWorkspaceSelectionAndPreparationAccess(t *testing.T) {
	for _, runtime := range []string{"kagent", "codex", "claude"} {
		t.Run(runtime, func(t *testing.T) {
			for _, selection := range []string{"referenced", "inline", "public", "omitted", "empty"} {
				t.Run(selection, func(t *testing.T) {
					agent, template, harness, secret := workspaceInputs()
					model := modelConfig()
					model.Spec.APIKeySecret, model.Spec.APIKeySecretKey = "model-auth", "key"
					modelSecret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "model-auth", Namespace: "test"}, Data: map[string][]byte{"key": []byte("model-key")}}
					if runtime == "codex" {
						harness.Spec.Kagent = nil
						harness.Spec.Codex = &v1alpha3.CodexHarness{}
						model.Spec.OpenAI = &v1alpha3.OpenAIConfig{APIFormat: new(v1alpha3.OpenAIAPIFormatResponses)}
					}
					if runtime == "claude" {
						harness.Spec.Kagent = nil
						harness.Spec.Claude = &v1alpha3.ClaudeHarness{}
						model.Spec.Provider = v1alpha3.ModelProviderAnthropic
					}
					objects := []any{model, template, harness, modelSecret}
					wantURL := agent.Spec.Workspace.Repositories[0].URL
					var wantDepth *int32
					switch selection {
					case "referenced", "inline":
						objects = append(objects, secret)
					case "public":
						// An explicit zero must stay distinct from an omitted depth.
						wantURL, wantDepth = "https://git.example.com/other/repo.git", new(int32(0))
						agent.Spec.Workspace = &v1alpha3.WorkspaceSpec{Repositories: []v1alpha3.GitWorkspaceSource{{URL: wantURL, Ref: "release", Depth: wantDepth}}}
					case "omitted":
						wantURL = ""
						agent.Spec.Workspace = nil
					case "empty":
						wantURL = ""
						agent.Spec.Workspace = &v1alpha3.WorkspaceSpec{}
					}
					if selection == "inline" {
						agent.Spec.Template = v1alpha3.AgentTemplateSource{Inline: template.Spec.DeepCopy()}
					}
					original := agent.DeepCopy()
					result, err := compiler(t, objects...).CompileAgent(t.Context(), agent)
					require.NoError(t, err)
					require.Equal(t, original, agent)
					var compiled struct {
						Workspace *configv1.GitWorkspaceConfig `json:"workspace"`
					}
					require.NoError(t, json.Unmarshal(result.ConfigJSON, &compiled))
					require.Equal(t, wantURL, compiled.Workspace.GetUrl())
					var gotDepth *int32
					if compiled.Workspace != nil {
						gotDepth = compiled.Workspace.Depth
					}
					require.Equal(t, wantDepth, gotDepth)
					require.NotContains(t, result.EgressDestinations, "https://github.com:443")
					for _, credential := range result.Credentials {
						require.NotEqual(t, "https://github.com:443", credential.Origin)
					}
					require.NotContains(t, string(result.ConfigJSON), "private-token")
					id, err := result.Digest()
					require.NoError(t, err)
					bundle, err := result.BootstrapBundle(id)
					require.NoError(t, err)
					actor, err := substrate.ActorTemplateForRevision(&result.Revision, id, bundle, "")
					require.NoError(t, err)
					if selection == "empty" || selection == "omitted" {
						require.Len(t, actor.GoldenEgressPolicy.Rules, 1, "bootstrap access remains without a workspace")
						require.EqualValues(t, 30, actor.Containers[0].WakeupProbe.TimeoutSeconds)
						require.Nil(t, compiled.Workspace)
						return
					}
					require.NotNil(t, result.GoldenAccess)
					require.NotNil(t, actor.GoldenEgressPolicy)
					require.Len(t, actor.GoldenEgressPolicy.Rules, 2, "only bootstrap and Git belong in the golden")
					var audiences []string
					for _, rule := range actor.GoldenEgressPolicy.Rules {
						effects := rule.GetHttps().GetEffects()
						if rule.GetHttp() != nil {
							effects = rule.GetHttp().GetEffects()
						}
						for _, header := range effects.GetReplaceHeaders() {
							if header.GetActorJwt() != nil {
								audiences = append(audiences, header.GetActorJwt().GetAudiences()...)
							}
						}
					}
					require.Equal(t, []string{bootstrap.Audience}, audiences)
					require.EqualValues(t, 240, actor.Containers[0].WakeupProbe.TimeoutSeconds)
					if selection == "public" {
						require.False(t, compiled.Workspace.Authorization)
						require.Empty(t, result.GoldenAccess.Credentials)
						require.Equal(t, []string{"https://git.example.com:443"}, result.GoldenAccess.Destinations)
					} else {
						require.True(t, compiled.Workspace.Authorization)
						require.Equal(t, "ate-secret://k8s.io/default/test/git/authorization", result.GoldenAccess.Credentials[0].URI)
					}
				})
			}
		})
	}
}

func TestWorkspaceRevisionIdentity(t *testing.T) {
	agent, template, harness, secret := workspaceInputs()
	compile := func() translator.RevisionID {
		t.Helper()
		result, err := compiler(t, modelConfig(), template, harness, secret).CompileAgent(t.Context(), agent)
		require.NoError(t, err)
		id, err := result.Digest()
		require.NoError(t, err)
		return id
	}
	original := compile()
	secret.Data["authorization"] = []byte("Bearer rotated")
	require.Equal(t, original, compile(), "Secret values are resolved only at the gateway")
	agent.Generation++
	agent.Spec.EgressPolicyRefs = []v1alpha3.EgressPolicyReference{{Name: "live"}}
	require.Equal(t, original, compile(), "live policy edits and incidental generations do not change the prepared revision")
	agent.Spec.Workspace.Repositories[0].Ref = "0123456789abcdef0123456789abcdef01234567"
	pinned := compile()
	require.NotEqual(t, original, pinned)
	agent.Spec.Workspace.Repositories[0].CredentialRef.Key = "other"
	secret.Data["other"] = secret.Data["authorization"]
	require.NotEqual(t, pinned, compile(), "the reference, not its value, is immutable input")
	omitted := compile()
	agent.Spec.Workspace.Repositories[0].Depth = new(int32(0))
	fullHistory := compile()
	require.NotEqual(t, omitted, fullHistory, "an explicit zero depth is not an omitted depth")
	agent.Spec.Workspace.Repositories[0].Depth = new(int32(1))
	require.NotEqual(t, fullHistory, compile())
}

func TestAgentsChooseRepositoriesIndependentlyOfTemplate(t *testing.T) {
	first, template, harness, secret := workspaceInputs()
	child := template.DeepCopy()
	child.Name = "reviewer"
	template.Spec.Tools = []v1alpha3.ToolBinding{{SubAgent: &v1alpha3.SubAgentToolBinding{Name: child.Name, Description: "review", TemplateRef: &corev1.LocalObjectReference{Name: child.Name}}}}
	second := first.DeepCopy()
	second.Name = "other-repo"
	second.Spec.Workspace = &v1alpha3.WorkspaceSpec{Repositories: []v1alpha3.GitWorkspaceSource{{URL: "https://git.example.com/other/repo.git", Ref: "release"}}}
	original := template.DeepCopy()
	compiler := compiler(t, modelConfig(), template, child, harness, secret)
	for _, agent := range []*v1alpha3.Agent{first, second} {
		result, err := compiler.CompileAgent(t.Context(), agent)
		require.NoError(t, err)
		var compiled struct {
			Workspace *configv1.GitWorkspaceConfig `json:"workspace"`
			Agent     *configv1.ADKAgentConfig     `json:"agent"`
		}
		require.NoError(t, json.Unmarshal(result.ConfigJSON, &compiled))
		require.Equal(t, agent.Spec.Workspace.Repositories[0].URL, compiled.Workspace.Url)
		require.Equal(t, agent.Spec.Workspace.Repositories[0].Ref, compiled.Workspace.Ref)
		require.Equal(t, agent.Spec.Workspace.Repositories[0].CredentialRef != nil, compiled.Workspace.Authorization)
		require.Len(t, compiled.Agent.SubAgents, 1, "shared subagents use the root Agent's workspace")
	}
	require.Equal(t, original, template)
}

func TestWorkspaceRejectsUnsupportedAndMissingInputs(t *testing.T) {
	for _, test := range []struct {
		name   string
		mutate func(*v1alpha3.Agent, *v1alpha3.Harness, *corev1.Secret)
		want   string
	}{
		{"duplicate inferred names", func(a *v1alpha3.Agent, _ *v1alpha3.Harness, _ *corev1.Secret) {
			a.Spec.Workspace.Repositories = append(a.Spec.Workspace.Repositories, v1alpha3.GitWorkspaceSource{URL: "https://github.com/another/repo", Ref: "main"})
		}, "repository names must be unique"},
		{"invalid inferred name", func(a *v1alpha3.Agent, _ *v1alpha3.Harness, _ *corev1.Secret) {
			a.Spec.Workspace.Repositories = append(a.Spec.Workspace.Repositories, v1alpha3.GitWorkspaceSource{URL: "https://github.com/org/bad_name.git", Ref: "main"})
		}, "name"},
		{"missing credential", func(_ *v1alpha3.Agent, _ *v1alpha3.Harness, s *corev1.Secret) { s.Data = nil }, "missing or empty"},
		{"optional credential", func(a *v1alpha3.Agent, _ *v1alpha3.Harness, _ *corev1.Secret) {
			a.Spec.Workspace.Repositories[0].CredentialRef.Optional = new(true)
		}, "cannot be optional"},
		{"IP URL", func(a *v1alpha3.Agent, _ *v1alpha3.Harness, _ *corev1.Secret) {
			a.Spec.Workspace.Repositories[0].URL = "https://127.0.0.1/repo.git"
		}, "DNS"},
		{"BYO", func(_ *v1alpha3.Agent, h *v1alpha3.Harness, _ *corev1.Secret) {
			h.Spec.Kagent = nil
			h.Spec.BYO = &v1alpha3.BYOHarness{}
		}, "do not support workspace"},
	} {
		t.Run(test.name, func(t *testing.T) {
			agent, template, harness, secret := workspaceInputs()
			test.mutate(agent, harness, secret)
			_, err := compiler(t, modelConfig(), template, harness, secret).CompileAgent(t.Context(), agent)
			require.ErrorContains(t, err, test.want)
		})
	}
}

func TestWorkspaceCredentialProvider(t *testing.T) {
	compile := func(t *testing.T, namespace string, source v1alpha3.GitWorkspaceSource) (*configv1.GitWorkspaceConfig, egress.Access, error) {
		t.Helper()
		secrets := krttest.GetMockCollection[*corev1.Secret](krttest.NewMock(t, []any{
			&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "git", Namespace: namespace}, Data: map[string][]byte{"authorization": []byte("Bearer private-token")}},
		}))
		return translator.CompileWorkspace(krt.TestingDummyContext{}, secrets, namespace, &v1alpha3.WorkspaceSpec{Repositories: []v1alpha3.GitWorkspaceSource{source}})
	}
	repository := func(provider, path string) v1alpha3.GitWorkspaceSource {
		return v1alpha3.GitWorkspaceSource{URL: "https://github.com/org/repo.git", Ref: "main", CredentialProvider: &v1alpha3.EgressCredentialProvider{Name: provider, Path: path}}
	}

	for _, namespace := range []string{"team-a", "team-b"} {
		t.Run("Given a workspace in "+namespace+", when it names a provider, assert that preparation fetches the credential under that namespace", func(t *testing.T) {
			config, access, err := compile(t, namespace, repository("github-app.example.com", "my-org/token"))
			require.NoError(t, err)
			require.True(t, config.Authorization)
			require.Equal(t, []egress.Credential{{Origin: "https://github.com:443", Header: "authorization", URI: "ate-secret://github-app.example.com/" + namespace + "/my-org/token"}}, access.Credentials)
		})
	}

	scenarios := []struct {
		name   string
		source v1alpha3.GitWorkspaceSource
		want   string
	}{
		{"the Kubernetes Secret provider", repository("k8s.io", "default/team-b/git/authorization"), "reserved"},
		{"a kagent provider", repository("caller-token.kagent.dev", "token"), "reserved"},
		{"a path that leaves its namespace", repository("github-app.example.com", "../team-b/token"), "path"},
		{"a percent-encoded path", repository("github-app.example.com", "%2e%2e/team-b/token"), "path"},
		{"an empty path", repository("github-app.example.com", ""), "path"},
		{"both a provider and a Secret", func() v1alpha3.GitWorkspaceSource {
			source := repository("github-app.example.com", "my-org/token")
			source.CredentialRef = &corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: "git"}, Key: "authorization"}
			return source
		}(), "at most one"},
	}
	for _, scenario := range scenarios {
		t.Run("Given a workspace in team-a, when it names "+scenario.name+", assert that it is refused without preparation access", func(t *testing.T) {
			config, access, err := compile(t, "team-a", scenario.source)
			require.ErrorContains(t, err, scenario.want)
			require.Nil(t, config)
			require.Empty(t, access.Credentials)
			require.Empty(t, access.Destinations)
		})
	}
}

func TestNamedWorkspaceCompilation(t *testing.T) {
	agent, template, harness, secret := workspaceInputs()
	agent.Spec.Workspace.Repositories[0].Name = new("frontend")
	agent.Spec.Workspace.Repositories[0].Depth = new(int32(0))
	agent.Spec.Workspace.Repositories = append(agent.Spec.Workspace.Repositories, v1alpha3.GitWorkspaceSource{Name: new("api"), URL: "https://github.com/org/api.git", Ref: "release", CredentialRef: agent.Spec.Workspace.Repositories[0].CredentialRef})
	agent.Spec.Workspace.WorkingDir = new("frontend")
	c := compiler(t, modelConfig(), template, harness, secret)
	first, err := c.CompileAgent(t.Context(), agent)
	require.NoError(t, err)
	var compiled struct {
		Workspace *configv1.GitWorkspaceConfig `json:"workspace"`
	}
	require.NoError(t, json.Unmarshal(first.ConfigJSON, &compiled))
	require.Equal(t, "frontend", compiled.Workspace.WorkingDir)
	require.Equal(t, "api", compiled.Workspace.Repositories[0].Name)
	require.Equal(t, "frontend", compiled.Workspace.Repositories[1].Name)
	require.Nil(t, compiled.Workspace.Repositories[0].Depth)
	require.Equal(t, new(int32(0)), compiled.Workspace.Repositories[1].Depth)
	require.Len(t, first.GoldenAccess.Credentials, 1)
	require.NotContains(t, string(first.ConfigJSON), "private-token")
	agent.Spec.Workspace.Repositories[0], agent.Spec.Workspace.Repositories[1] = agent.Spec.Workspace.Repositories[1], agent.Spec.Workspace.Repositories[0]
	reordered, err := c.CompileAgent(t.Context(), agent)
	require.NoError(t, err)
	firstID, err := first.Digest()
	require.NoError(t, err)
	reorderedID, err := reordered.Digest()
	require.NoError(t, err)
	require.Equal(t, firstID, reorderedID, "repository order must not select a working directory or alter prepared identity")
	agent.Spec.Workspace.Repositories[0].Name = nil
	inferred, err := c.CompileAgent(t.Context(), agent)
	require.NoError(t, err)
	require.Equal(t, first.ConfigJSON, inferred.ConfigJSON, "omitting a redundant name must preserve the workspace receipt")
	agent.Spec.Workspace.WorkingDir = new("api")
	changed, err := c.CompileAgent(t.Context(), agent)
	require.NoError(t, err)
	changedID, err := changed.Digest()
	require.NoError(t, err)
	require.NotEqual(t, firstID, changedID)
}

func TestWorkspaceCredentialConflict(t *testing.T) {
	for _, scenario := range []struct {
		name     string
		secret   *corev1.SecretKeySelector
		provider *v1alpha3.EgressCredentialProvider
	}{
		{name: "another Secret key", secret: &corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: "git"}, Key: "other"}},
		{name: "a provider", provider: &v1alpha3.EgressCredentialProvider{Name: "github.example.com", Path: "different"}},
	} {
		t.Run("Given a private checkout, when a sibling uses "+scenario.name+" on the same origin, assert that compilation names both conflicting checkouts", func(t *testing.T) {
			agent, template, harness, secret := workspaceInputs()
			secret.Data["other"] = []byte("Bearer other-private-token")
			agent.Spec.Workspace.Repositories[0].Name = new("frontend")
			agent.Spec.Workspace.Repositories = append(agent.Spec.Workspace.Repositories, v1alpha3.GitWorkspaceSource{
				URL: "https://GITHUB.com:443/org/api.git", Ref: "main",
				CredentialRef: scenario.secret, CredentialProvider: scenario.provider,
			})

			result, err := compiler(t, modelConfig(), template, harness, secret).CompileAgent(t.Context(), agent)
			require.Nil(t, result)
			var validation *translator.ValidationError
			require.ErrorAs(t, err, &validation)
			require.ErrorContains(t, err, "conflicting credentials for https://github.com:443")
			require.ErrorContains(t, err, "frontend")
			require.ErrorContains(t, err, "api")
			require.NotContains(t, err.Error(), "private-token")
			require.NotContains(t, err.Error(), "ate-secret://")
		})
	}
}
