// Copyright 2026 The kagent Authors
// SPDX-License-Identifier: Apache-2.0

package translator

import (
	"cmp"
	"errors"
	"fmt"
	"net/url"
	"path"
	"slices"
	"strings"

	"istio.io/istio/pkg/kube/krt"
	corev1 "k8s.io/api/core/v1"

	configv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/config/v1"
	"github.com/kagent-dev/kagent/go/api/v1alpha3"
	"github.com/kagent-dev/kagent/go/core/internal/egress"
	"github.com/kagent-dev/kagent/go/pkg/workspace"
)

// CompileWorkspace resolves the selected source and its preparation-only access.
// Secret values never enter the compiled inputs.
func CompileWorkspace(ctx krt.HandlerContext, secrets krt.Collection[*corev1.Secret], namespace string, selected *v1alpha3.WorkspaceSpec) (*configv1.GitWorkspaceConfig, egress.Access, error) {
	if selected == nil {
		return nil, egress.Access{}, nil
	}
	if len(selected.Repositories) == 0 {
		if selected.WorkingDir != nil && *selected.WorkingDir != "." {
			return nil, egress.Access{}, NewValidationError("workspace workingDir requires a repository")
		}
		return nil, egress.Access{}, nil
	}
	config := &configv1.GitWorkspaceConfig{}
	if selected.WorkingDir != nil {
		config.WorkingDir = *selected.WorkingDir
	}
	var destinations []string
	var credentials []egress.Credential
	checkoutsByOrigin := make(map[string][]string)
	for _, source := range selected.Repositories {
		compiled, access, err := compileWorkspaceSource(ctx, secrets, namespace, source)
		if err != nil {
			return nil, egress.Access{}, err
		}
		if len(selected.Repositories) == 1 && source.Name == nil {
			config.Url, config.Ref, config.Depth, config.Authorization = compiled.Url, compiled.Ref, compiled.Depth, compiled.Authorization
		} else {
			name := checkoutName(source)
			config.Repositories = append(config.Repositories, &configv1.GitRepositoryConfig{Name: name, Url: compiled.Url, Ref: compiled.Ref, Depth: compiled.Depth, Authorization: compiled.Authorization})
			for _, credential := range access.Credentials {
				checkoutsByOrigin[credential.Origin] = append(checkoutsByOrigin[credential.Origin], name)
			}
		}
		destinations = append(destinations, access.Destinations...)
		credentials = append(credentials, access.Credentials...)
	}
	slices.SortFunc(config.Repositories, func(a, b *configv1.GitRepositoryConfig) int { return cmp.Compare(a.Name, b.Name) })
	if err := workspace.Validate(config); err != nil {
		return nil, egress.Access{}, NewValidationError("invalid workspace: %v", err)
	}
	access, err := egress.CanonicalAccess(destinations, credentials, nil)
	if err != nil {
		if conflict, ok := errors.AsType[*egress.CredentialConflictError](err); ok {
			names := checkoutsByOrigin[conflict.Origin]
			slices.Sort(names)
			return nil, egress.Access{}, NewValidationError("workspace repositories %s: %w", strings.Join(names, ", "), err)
		}
		return nil, egress.Access{}, NewValidationError("invalid workspace access: %w", err)
	}
	return config, access, nil
}

// checkoutName runs after URL validation. Use the escaped path so an encoded
// slash cannot change the final segment that admission checked.
func checkoutName(source v1alpha3.GitWorkspaceSource) string {
	if source.Name != nil {
		return *source.Name
	}
	u, _ := url.Parse(source.URL)
	return strings.TrimSuffix(path.Base(u.EscapedPath()), ".git")
}

func compileWorkspaceSource(ctx krt.HandlerContext, secrets krt.Collection[*corev1.Secret], namespace string, source v1alpha3.GitWorkspaceSource) (*configv1.GitWorkspaceConfig, egress.Access, error) {
	config := &configv1.GitWorkspaceConfig{Url: source.URL, Ref: source.Ref, Depth: source.Depth, Authorization: source.CredentialRef != nil || source.CredentialProvider != nil}
	if source.CredentialRef != nil && source.CredentialProvider != nil {
		return nil, egress.Access{}, NewValidationError("workspace allows at most one of credentialRef and credentialProvider")
	}
	if err := workspace.Validate(config); err != nil {
		return nil, egress.Access{}, NewValidationError("invalid workspace: %v", err)
	}
	u, _ := url.Parse(config.Url) // validated above
	origin := egress.Origin(u)
	var credentials []egress.Credential
	if ref := source.CredentialRef; ref != nil {
		if ref.Name == "" || ref.Key == "" || (ref.Optional != nil && *ref.Optional) {
			return nil, egress.Access{}, NewValidationError("workspace credentialRef requires a Secret name and key and cannot be optional")
		}
		secret := krt.FetchOne(ctx, secrets, krt.FilterKey(namespace+"/"+ref.Name))
		if secret == nil || len((*secret).Data[ref.Key]) == 0 {
			return nil, egress.Access{}, fmt.Errorf("workspace credential Secret %s/%s key %q is missing or empty", namespace, ref.Name, ref.Key)
		}
		credentials = []egress.Credential{{Origin: origin, Header: "authorization", URI: secretURI(namespace, ref.Name, ref.Key)}}
	}
	if provider := source.CredentialProvider; provider != nil {
		uri, err := egress.ProviderCredentialURI(provider.Name, namespace, provider.Path)
		if err != nil {
			return nil, egress.Access{}, NewValidationError("invalid workspace credentialProvider: %v", err)
		}
		credentials = []egress.Credential{{Origin: origin, Header: "authorization", URI: uri}}
	}
	access, err := egress.CanonicalAccess([]string{origin}, credentials, nil)
	if err != nil {
		return nil, egress.Access{}, NewValidationError("invalid workspace access: %v", err)
	}
	return config, access, nil
}
