// Copyright 2026 The kagent Authors
// SPDX-License-Identifier: Apache-2.0

package v1alpha3

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
)

func testWorkspaceValidation(t *testing.T, cl ctrlclient.Client, namespace string) {
	t.Helper()
	repositories := func(items ...any) map[string]any {
		return map[string]any{"repositories": items}
	}
	publicRepo := map[string]any{"url": "https://github.com/org/repo.git", "ref": "main"}
	frontend := map[string]any{"name": "frontend", "url": "https://github.com/org/frontend.git", "ref": "main"}
	api := map[string]any{"name": "api", "url": "https://github.com/org/api.git", "ref": "main"}
	inferredAPI := map[string]any{"url": "https://github.com/org/api.git", "ref": "release"}
	other := map[string]any{"url": "https://github.com/org/other", "ref": "main"}
	maximum := make([]any, 16)
	for i := range maximum {
		maximum[i] = map[string]any{"url": fmt.Sprintf("https://github.com/org/repo-%d.git", i), "ref": "main"}
	}
	for _, resource := range []struct {
		kind   string
		object ctrlclient.Object
	}{
		{"Agent", &Agent{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "workspace-agent"}, Spec: AgentSpec{Template: AgentTemplateSource{Ref: &corev1.LocalObjectReference{Name: "behavior"}}, HarnessRef: corev1.LocalObjectReference{Name: "runtime"}}}},
		{"SandboxTemplate", sandboxTemplateForValidation(namespace, "workspace-sandbox", nil)},
	} {
		for _, test := range []struct {
			name      string
			workspace map[string]any
			wantError string
		}{
			{"omitted", nil, ""},
			{"empty", map[string]any{}, ""},
			{"empty-list", map[string]any{"repositories": []any{}}, ""},
			{"inferred", map[string]any{"workingDir": "other/src", "repositories": []any{publicRepo, other}}, ""},
			{"inferred-with-alias", map[string]any{"workingDir": "api/src", "repositories": []any{frontend, inferredAPI}}, ""},
			{"maximum", repositories(maximum...), ""},
			{"duplicate-inferred", repositories(publicRepo, map[string]any{"url": "https://git.example.org/repo/", "ref": "release"}), "repository names must be unique"},
			{"duplicate-mixed", repositories(api, inferredAPI), "repository names must be unique"},
			{"alias-resolves-collision", repositories(inferredAPI, map[string]any{"url": "https://git.example.org/org/api.git", "ref": "main", "name": "web"}), ""},
			{"encoded-separator", repositories(publicRepo, map[string]any{"url": "https://github.com/org/foo%2Fapi.git", "ref": "main"}), "explicit name"},
			{"invalid-inferred", repositories(publicRepo, map[string]any{"url": "https://github.com/org/Bad_Name.git", "ref": "main"}), "explicit name"},
			{"host-only", repositories(publicRepo, map[string]any{"url": "https://example", "ref": "main"}), "explicit name"},
			{"inferred-prefix", map[string]any{"workingDir": "api-v2/src", "repositories": []any{frontend, inferredAPI}}, "checkout name"},
			{"named-pair", map[string]any{"workingDir": "frontend", "repositories": []any{frontend, api}}, ""},
			{"named-single", repositories(frontend), ""},
			{"named-root", map[string]any{"workingDir": ".", "repositories": []any{frontend, api}}, ""},
			{"named-nested", map[string]any{"workingDir": "api/src", "repositories": []any{frontend, api}}, ""},
			{"unnamed-nested", map[string]any{"workingDir": "src/app", "repositories": []any{publicRepo}}, ""},
			{"unknown-checkout", map[string]any{"workingDir": "backend", "repositories": []any{frontend, api}}, "checkout name"},
			{"partial-match", map[string]any{"workingDir": "api-v2/src", "repositories": []any{api}}, "checkout name"},
			{"duplicate-name", repositories(map[string]any{"name": "api", "url": "https://github.com/org/frontend.git", "ref": "main"}, map[string]any{"name": "api", "url": "https://github.com/org/api.git", "ref": "main"}), "repository names must be unique"},
			{"invalid-name", repositories(map[string]any{"name": "../api", "url": "https://github.com/org/api.git", "ref": "main"}), "name"},
			{"traversal", map[string]any{"repositories": []any{publicRepo}, "workingDir": "frontend/../api"}, "workingDir"},
			{"absolute-working-dir", map[string]any{"repositories": []any{publicRepo}, "workingDir": "/tmp"}, "workingDir"},
			{"empty-working-dir", map[string]any{"repositories": []any{publicRepo}, "workingDir": ""}, "workingDir"},
			{"no-repository-dir", map[string]any{"workingDir": "frontend"}, "workingDir requires a repository"},
			{"empty-root", map[string]any{"workingDir": "."}, ""},
			{"one-repository", repositories(map[string]any{"url": "https://github.com/org/repo.git", "ref": "main", "credentialRef": map[string]any{"name": "git-auth", "key": "authorization"}}), ""},
			{"credential-provider", repositories(map[string]any{"url": "https://github.com/org/repo.git", "ref": "main", "credentialProvider": map[string]any{"name": "github-app.example.com", "path": "my-org/token"}}), ""},
			{"credential-provider-and-secret", repositories(map[string]any{"url": "https://github.com/org/repo.git", "ref": "main", "credentialProvider": map[string]any{"name": "github-app.example.com", "path": "my-org/token"}, "credentialRef": map[string]any{"name": "git-auth", "key": "authorization"}}), "at most one of the fields"},
			{"reserved-credential-provider", repositories(map[string]any{"url": "https://github.com/org/repo.git", "ref": "main", "credentialProvider": map[string]any{"name": "k8s.io", "path": "default/other/git/authorization"}}), "spec.workspace.repositories[0].credentialProvider.name"},
			{"kagent-credential-provider", repositories(map[string]any{"url": "https://github.com/org/repo.git", "ref": "main", "credentialProvider": map[string]any{"name": "caller-token.kagent.dev", "path": "token"}}), "spec.workspace.repositories[0].credentialProvider.name"},
			{"credential-provider-path-escape", repositories(map[string]any{"url": "https://github.com/org/repo.git", "ref": "main", "credentialProvider": map[string]any{"name": "github-app.example.com", "path": "../other/token"}}), "spec.workspace.repositories[0].credentialProvider.path"},
			{"missing-ref", repositories(map[string]any{"url": "https://github.com/org/repo.git"}), "spec.workspace.repositories[0].ref"},
			{"http", repositories(map[string]any{"url": "http://github.com/org/repo.git", "ref": "main"}), "spec.workspace.repositories[0].url"},
			{"credential-url", repositories(map[string]any{"url": "https://token@github.com/org/repo.git", "ref": "main"}), "spec.workspace.repositories[0].url"},
			{"ref-option", repositories(map[string]any{"url": "https://github.com/org/repo.git", "ref": "--option"}), "spec.workspace.repositories[0].ref"},
			{"empty-secret-name", repositories(map[string]any{"url": "https://github.com/org/repo.git", "ref": "main", "credentialRef": map[string]any{"name": "", "key": "authorization"}}), "spec.workspace.repositories[0].credentialRef"},
			{"empty-secret-key", repositories(map[string]any{"url": "https://github.com/org/repo.git", "ref": "main", "credentialRef": map[string]any{"name": "auth", "key": ""}}), "spec.workspace.repositories[0].credentialRef"},
			{"optional-secret", repositories(map[string]any{"url": "https://github.com/org/repo.git", "ref": "main", "credentialRef": map[string]any{"name": "auth", "key": "authorization", "optional": true}}), "spec.workspace.repositories[0].credentialRef"},
			{"depth", repositories(map[string]any{"url": "https://github.com/org/repo.git", "ref": "main", "depth": int64(25)}), ""},
			{"full-history-depth", repositories(map[string]any{"url": "https://github.com/org/repo.git", "ref": "main", "depth": int64(0)}), ""},
			{"negative-depth", repositories(map[string]any{"url": "https://github.com/org/repo.git", "ref": "main", "depth": int64(-1)}), "spec.workspace.repositories[0].depth"},
		} {
			t.Run(resource.kind+"/"+test.name, func(t *testing.T) {
				data, err := runtime.DefaultUnstructuredConverter.ToUnstructured(resource.object)
				require.NoError(t, err)
				object := &unstructured.Unstructured{Object: data}
				object.SetAPIVersion(GroupVersion.String())
				object.SetKind(resource.kind)
				object.SetName(object.GetName() + "-" + test.name)
				if test.workspace != nil {
					require.NoError(t, unstructured.SetNestedMap(object.Object, test.workspace, "spec", "workspace"))
				}
				err = cl.Create(t.Context(), object, &ctrlclient.CreateOptions{FieldValidation: metav1.FieldValidationStrict})
				if test.wantError != "" {
					require.ErrorContains(t, err, test.wantError)
					return
				}
				require.NoError(t, err)
				require.NoError(t, cl.Get(t.Context(), ctrlclient.ObjectKeyFromObject(object), object))
				value, found, err := unstructured.NestedMap(object.Object, "spec", "workspace")
				require.NoError(t, err)
				require.Equal(t, test.workspace != nil, found)
				require.Equal(t, test.workspace, value)
			})
		}
	}

	for _, resource := range []struct {
		kind   string
		object ctrlclient.Object
		path   []string
	}{
		{"AgentTemplate", validAgentTemplate(namespace, "workspace-template-rejected", nil), []string{"spec", "workspace"}},
		{"Agent", &Agent{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "workspace-inline-rejected"}, Spec: AgentSpec{Template: AgentTemplateSource{Inline: validAgentTemplate(namespace, "behavior", nil).Spec.DeepCopy()}, HarnessRef: corev1.LocalObjectReference{Name: "runtime"}}}, []string{"spec", "template", "inline", "workspace"}},
	} {
		t.Run(resource.kind+" rejects template workspace", func(t *testing.T) {
			data, err := runtime.DefaultUnstructuredConverter.ToUnstructured(resource.object)
			require.NoError(t, err)
			object := &unstructured.Unstructured{Object: data}
			object.SetAPIVersion(GroupVersion.String())
			object.SetKind(resource.kind)
			require.NoError(t, unstructured.SetNestedMap(object.Object, repositories(publicRepo), resource.path...))
			err = cl.Create(t.Context(), object, &ctrlclient.CreateOptions{FieldValidation: metav1.FieldValidationStrict})
			require.ErrorContains(t, err, "unknown field")
			require.ErrorContains(t, err, "workspace")
		})
	}
}
