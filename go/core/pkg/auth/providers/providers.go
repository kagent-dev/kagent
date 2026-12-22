// Package providers exposes the built-in controller authenticators for use
// with a custom authorizer.
package providers

import (
	authimpl "github.com/kagent-dev/kagent/go/core/internal/httpserver/auth"
	"github.com/kagent-dev/kagent/go/core/pkg/auth"
)

// NewTrustedProxy returns an authenticator that reads identity from a bearer
// token. The user ID claim defaults to "sub" and falls back to "sub" when the
// configured claim is missing, empty, or not a string.
//
// The proxy must verify tokens and prevent direct access to the controller
// because this authenticator reads claims without verifying signatures.
func NewTrustedProxy(userIDClaim string) auth.AuthProvider {
	return authimpl.NewProxyAuthenticator(userIDClaim)
}

// NewInsecure returns an authenticator that admits every request and trusts
// caller-supplied identities. Use it only in trusted development environments.
func NewInsecure() auth.AuthProvider {
	return &authimpl.InsecureAuthenticator{}
}
