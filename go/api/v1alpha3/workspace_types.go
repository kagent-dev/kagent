// Copyright 2026 The kagent Authors
// SPDX-License-Identifier: Apache-2.0

package v1alpha3

import corev1 "k8s.io/api/core/v1"

// WorkspaceSpec selects the initial files captured in the prepared runtime.
// An empty object selects an empty workspace.
// +kubebuilder:validation:XValidation:rule="!has(self.repositories) || size(self.repositories) <= 1 || self.repositories.all(r, has(r.name) || r.url.matches('^https://[^/]+/(.*/)?[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?([.]git)?/*$'))",message="set an explicit name when the repository URL does not end in a valid checkout name"
// +kubebuilder:validation:XValidation:rule="!has(self.repositories) || size(self.repositories) <= 1 || [self.repositories.map(r, has(r.name) ? r.name : r.url.find('[^/]+/*$').find('^[^/.]+'))].all(names, names.all(n, names.indexOf(n) == names.lastIndexOf(n)))",message="repository names must be unique, set an explicit name to resolve a collision"
// +kubebuilder:validation:XValidation:rule="!has(self.workingDir) || self.workingDir == '.' || (has(self.repositories) && ((size(self.repositories) == 1 && !has(self.repositories[0].name)) || self.workingDir.split('/')[0] in self.repositories.map(r, has(r.name) ? r.name : r.url.find('[^/]+/*$').find('^[^/.]+'))))",message="a non-root workingDir requires a repository and must start with an exact checkout name for named repositories"
type WorkspaceSpec struct {
	// Repositories selects the Git repositories to check out during preparation.
	// Named repositories occupy /data/workspace/<name>. A single unnamed
	// repository occupies /data/workspace. An empty list leaves it empty.
	// +listType=atomic
	// +kubebuilder:validation:MaxItems=16
	// +optional
	Repositories []GitWorkspaceSource `json:"repositories,omitempty"`
	// WorkingDir selects the starting directory relative to /data/workspace.
	// Omitted or '.' selects the workspace root. For named repositories, any
	// other path must start with a checkout name. The directory must exist after preparation.
	// +kubebuilder:validation:Pattern=`^(\.|[A-Za-z0-9_-][A-Za-z0-9._-]*(/[A-Za-z0-9_-][A-Za-z0-9._-]*)*)$`
	// +kubebuilder:validation:MaxLength=1024
	// +optional
	WorkingDir *string `json:"workingDir,omitempty"`
}

// GitWorkspaceSource prepares one repository. New instances reuse the prepared
// commit; resumes and forks preserve their saved files without fetching again.
// +kubebuilder:validation:AtMostOneOf=credentialRef;credentialProvider
type GitWorkspaceSource struct {
	// Name overrides this checkout's directory name. With multiple repositories,
	// the default is the last URL path segment without a trailing .git suffix.
	// Set a unique name if the default is invalid or conflicts with another checkout.
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	// +kubebuilder:validation:MaxLength=63
	// +optional
	Name *string `json:"name,omitempty"`
	// URL is an HTTPS repository URL without embedded credentials or a query.
	// +kubebuilder:validation:Pattern=`^https://[^[:space:]@?#]+$`
	// +kubebuilder:validation:MaxLength=2048
	// +required
	URL string `json:"url"`
	// Ref selects a full commit SHA (recommended), branch, or tag.
	// Branches and tags are resolved during preparation; moving them does not
	// update the prepared workspace automatically. Use a SHA for reproducibility.
	// +kubebuilder:validation:Pattern=`^[A-Za-z0-9][A-Za-z0-9._/-]*$`
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=256
	// +required
	Ref string `json:"ref"`
	// CredentialRef selects a same-namespace Secret key containing the complete
	// Git HTTPS Authorization value. Only golden preparation receives this grant.
	// +kubebuilder:validation:XValidation:rule="has(self.name) && self.name != '' && self.key != '' && (!has(self.optional) || !self.optional)",message="credentialRef requires a Secret name and key and cannot be optional"
	// +optional
	CredentialRef *corev1.SecretKeySelector `json:"credentialRef,omitempty"`
	// CredentialProvider selects a credential of an external credential provider
	// that returns the complete Git HTTPS Authorization value. The provider
	// must be registered with the egress gateway. Only golden preparation receives this grant.
	// +optional
	CredentialProvider *EgressCredentialProvider `json:"credentialProvider,omitempty"`
	// Depth sets the Git fetch depth from Ref. Omit it to fetch only Ref, or
	// set it to 0 to fetch the full history of Ref.
	// A depth of 2 includes all immediate parents, so a merge can yield
	// more commits than the requested depth.
	// +kubebuilder:validation:Minimum=0
	// +optional
	Depth *int32 `json:"depth,omitempty"`
}
