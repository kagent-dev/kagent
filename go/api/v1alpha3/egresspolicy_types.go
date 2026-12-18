// Copyright 2026 The kagent Authors
// SPDX-License-Identifier: Apache-2.0

package v1alpha3

import (
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

const EgressPolicyKind = "EgressPolicy"

// EgressPolicySpec grants additional HTTP(S) access to workloads in its namespace.
type EgressPolicySpec struct {
	// Destinations are additional origins the workload may reach.
	// +required
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=64
	// +listType=map
	// +listMapKey=origin
	Destinations []EgressDestination `json:"destinations"`
}

// EgressDestination grants access to one HTTP(S) origin, including all its paths.
// +kubebuilder:validation:XValidation:rule="(!has(self.authentication) && !has(self.rules)) || !self.origin.contains('*')",message="rules require an exact HTTP(S) origin"
// +kubebuilder:validation:XValidation:rule="!(has(self.authentication) && has(self.rules))",message="set rules or the deprecated authentication, not both"
type EgressDestination struct {
	// Origin is a scheme, DNS hostname, and optional port. A wildcard replaces
	// exactly one leftmost DNS label, for example https://*.example.com.
	// +required
	// +kubebuilder:validation:MaxLength=270
	// +kubebuilder:validation:Pattern=`^https?://(\*\.([a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?\.)+|([a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?\.)*)[a-z]([-a-z0-9]{0,61}[a-z0-9])?(:([1-9][0-9]{0,3}|[1-5][0-9]{4}|6[0-4][0-9]{3}|65[0-4][0-9]{2}|655[0-2][0-9]|6553[0-5]))?$`
	Origin string `json:"origin"`
	// Authentication is a single rule.
	//
	// Deprecated: use Rules. Authentication is mutually exclusive with Rules.
	// +optional
	Authentication *EgressRule `json:"authentication,omitempty"`
	// Rules inject credentials at the gateway. Each rule applies to every
	// request to the origin and replaces one placeholder header that the request
	// must send; credential values are never supplied to the runtime. Header
	// names must be unique, ignoring case.
	// +optional
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=16
	// +listType=atomic
	// +kubebuilder:validation:XValidation:rule="self.all(a, self.exists_one(b, b.header.lowerAscii() == a.header.lowerAscii()))",message="rule headers must be unique (case-insensitive)"
	Rules []EgressRule `json:"rules,omitempty"`
}

// EgressRule replaces one request header with a prefix and credential on every
// request to the destination's origin.
// +kubebuilder:validation:ExactlyOneOf=secretKeyRef;actorJwt;credentialProvider;tokenExchange
type EgressRule struct {
	// Header is the request header carrying the credential, for example
	// Authorization or X-API-Key.
	// +required
	// +kubebuilder:validation:MaxLength=256
	// +kubebuilder:validation:Pattern=`^[!#$%&'*+.^_|~0-9A-Za-z-]+$`
	// +kubebuilder:validation:XValidation:rule="!(self.lowerAscii() in ['host', 'connection', 'content-length', 'transfer-encoding', 'te', 'trailer', 'upgrade', 'keep-alive', 'proxy-authorization', 'proxy-authenticate', 'cookie'])",message="this header cannot carry an egress credential"
	Header string `json:"header"`
	// Prefix is prepended verbatim to the credential value, for example "Bearer ".
	// Include any separating space. Omitted or empty means no prefix.
	// +optional
	// +kubebuilder:validation:MaxLength=256
	// +kubebuilder:validation:Pattern=`^[^\x00-\x08\x0a-\x1f\x7f]*$`
	Prefix *string `json:"prefix,omitempty"`
	// SecretKeyRef selects a required key in the EgressPolicy's namespace.
	// +optional
	// +kubebuilder:validation:XValidation:rule="has(self.name) && self.name != '' && self.key != ''",message="secretKeyRef requires a name and key"
	// +kubebuilder:validation:XValidation:rule="!has(self.optional) || !self.optional",message="egress credentials cannot be optional"
	SecretKeyRef *corev1.SecretKeySelector `json:"secretKeyRef,omitempty"`
	// ActorJWT authenticates as the executing Actor. The gateway mints and injects the token.
	// +optional
	ActorJWT *ActorJWT `json:"actorJwt,omitempty"`
	// CredentialProvider selects a credential served by an external credential
	// provider registered with the egress gateway. Kagent does not check that the
	// provider or the credential exists.
	// +optional
	CredentialProvider *EgressCredentialProvider `json:"credentialProvider,omitempty"`
	// TokenExchange authenticates with a token the gateway obtains by exchanging
	// the executing Actor's JWT at a token endpoint.
	// +optional
	TokenExchange *TokenExchange `json:"tokenExchange,omitempty"`
}

// EgressCredentialProvider names one credential of an external credential provider.
// The gateway asks the provider for <name>/<resource namespace>/<path>, where the
// namespace is that of the resource naming the provider, and
// passes the executing Actor's identity, which the provider must authorize.
type EgressCredentialProvider struct {
	// Name is the provider's name as registered with the egress gateway, a
	// lowercase DNS name. k8s.io and kagent.dev names are reserved.
	// +required
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?(\.[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?)*$`
	// +kubebuilder:validation:XValidation:rule="self != 'k8s.io' && self != 'kagent.dev' && !self.endsWith('.kagent.dev')",message="this credential provider name is reserved"
	Name string `json:"name"`
	// Path identifies the credential within the provider, as one or more
	// segments separated by "/". The provider defines its meaning. The
	// namespace of the resource naming the provider always precedes it and
	// cannot be overridden.
	// +required
	// +kubebuilder:validation:MaxLength=512
	// +kubebuilder:validation:Pattern=`^[A-Za-z0-9][A-Za-z0-9._-]*(/[A-Za-z0-9][A-Za-z0-9._-]*)*$`
	Path string `json:"path"`
}

// +genclient
// +kubebuilder:object:root=true
// +kubebuilder:resource:path=egresspolicies,singular=egresspolicy,scope=Namespaced,categories=kagent

// EgressPolicy is a reusable grant of additional network access. Workloads in its
// namespace select it explicitly; changes update their existing runtime Actors.
type EgressPolicy struct {
	metav1.TypeMeta `json:",inline"`
	// +optional
	metav1.ObjectMeta `json:"metadata,omitempty"`
	// +required
	Spec EgressPolicySpec `json:"spec"`
}

// +kubebuilder:object:root=true

// EgressPolicyList contains EgressPolicy resources.
type EgressPolicyList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []EgressPolicy `json:"items"`
}

func init() {
	SchemeBuilder.Register(func(s *runtime.Scheme) error {
		s.AddKnownTypes(GroupVersion, &EgressPolicy{}, &EgressPolicyList{})
		return nil
	})
}

// Reasons for the independent EgressPoliciesApplied condition on Agents and
// SandboxTemplates. Grant resolution and admission never block runtime readiness.
const (
	EgressPoliciesReasonApplied             = "Applied"
	EgressPoliciesReasonNotFound            = "EgressPolicyNotFound"
	EgressPoliciesReasonInvalidEgressPolicy = "InvalidEgressPolicy"
	EgressPoliciesReasonConflict            = "EgressGrantConflict"
	EgressPoliciesReasonInvalidKind         = "InvalidKind"
)
