// Copyright 2026 The kagent Authors
// SPDX-License-Identifier: Apache-2.0

package v1alpha3

// TokenExchange authenticates with a token the gateway obtains by exchanging
// the executing Actor's JWT at an OAuth 2.0 token endpoint (RFC 8693). The
// gateway sends no client credentials, so the endpoint must accept an
// unauthenticated exchange. Neither token enters the runtime.
type TokenExchange struct {
	// TokenURL is the HTTPS token endpoint, with a lowercase DNS hostname and
	// no userinfo, query, or fragment. The gateway calls it directly, so it
	// needs no egress destination of its own.
	// +required
	// +kubebuilder:validation:MaxLength=2048
	// +kubebuilder:validation:XValidation:rule="isURL(self) && url(self).getHostname().size() <= 253",message="tokenUrl must be a valid URL whose hostname has at most 253 characters"
	// +kubebuilder:validation:Pattern=`^https://([a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?\.)*[a-z]([-a-z0-9]{0,61}[a-z0-9])?(:([1-9][0-9]{0,3}|[1-5][0-9]{4}|6[0-4][0-9]{3}|65[0-4][0-9]{2}|655[0-2][0-9]|6553[0-5]))?(/[^?#\x00-\x20\x7f]*)?$`
	TokenURL string `json:"tokenUrl"`
	// SubjectActorJWT configures the Actor JWT sent as the subject_token. Its
	// audiences identify the token endpoint and are independent of Audiences.
	// Some endpoints end the exchanged token when this JWT expires.
	// +required
	SubjectActorJWT ActorJWT `json:"subjectActorJwt"`
	// Audiences names the target services of the exchanged token. Each is sent
	// as a separate audience parameter.
	// +optional
	// +listType=set
	// +kubebuilder:validation:MaxItems=16
	// +kubebuilder:validation:items:MinLength=1
	// +kubebuilder:validation:items:MaxLength=512
	Audiences []string `json:"audiences,omitempty"`
	// Resources names the target resources of the exchanged token as absolute
	// URIs without a fragment. Each is sent as a separate resource parameter.
	// +optional
	// +listType=set
	// +kubebuilder:validation:MaxItems=16
	// +kubebuilder:validation:items:MaxLength=2048
	// +kubebuilder:validation:items:Pattern=`^[A-Za-z][A-Za-z0-9+.-]*:[^#\x00-\x20\x7f]+$`
	// +kubebuilder:validation:XValidation:rule="self.all(resource, isURL(resource))",message="resources must be valid absolute URIs"
	Resources []string `json:"resources,omitempty"`
	// Scopes are sent space-joined as the scope parameter.
	// +optional
	// +listType=set
	// +kubebuilder:validation:MaxItems=16
	// +kubebuilder:validation:items:MaxLength=256
	// +kubebuilder:validation:items:Pattern=`^[\x21\x23-\x5b\x5d-\x7e]+$`
	Scopes []string `json:"scopes,omitempty"`
	// RequestedTokenType is the requested_token_type parameter, for example
	// urn:ietf:params:oauth:token-type:access_token. Omitted when unset.
	// +optional
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=512
	RequestedTokenType *string `json:"requestedTokenType,omitempty"`
	// AdditionalParameters are extra form parameters the endpoint defines.
	// Names may repeat. They are stored in plain text and must not hold secrets.
	// +optional
	// +listType=atomic
	// +kubebuilder:validation:MaxItems=16
	AdditionalParameters []TokenExchangeParameter `json:"additionalParameters,omitempty"`
}

// TokenExchangeParameter is one form parameter of a token exchange request.
type TokenExchangeParameter struct {
	// Name is the parameter name. The RFC 8693 parameters that TokenExchange
	// sets through its own fields are reserved.
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=128
	// +kubebuilder:validation:XValidation:rule="!(self in ['grant_type', 'subject_token', 'subject_token_type', 'actor_token', 'actor_token_type', 'resource', 'audience', 'scope', 'requested_token_type'])",message="this RFC 8693 parameter is set by its own tokenExchange field"
	Name string `json:"name"`
	// Value is the parameter value.
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=2048
	Value string `json:"value"`
}
