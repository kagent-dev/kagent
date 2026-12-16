package models

import (
	"crypto/tls"
	"fmt"
	"net/http"
)

// BuildTLSTransport returns an http.RoundTripper with TLS applied.
// Returns base unchanged unless certificate verification is disabled.
func BuildTLSTransport(
	base http.RoundTripper,
	insecureSkipVerify *bool,
) (http.RoundTripper, error) {
	// Default to http.DefaultTransport if base is nil
	if base == nil {
		base = http.DefaultTransport
	}

	if insecureSkipVerify == nil || !*insecureSkipVerify {
		return base, nil
	}

	// Clone the base transport to avoid modifying the default
	baseTransport, ok := base.(*http.Transport)
	if !ok {
		return nil, fmt.Errorf("BuildTLSTransport: base must be *http.Transport, got %T", base)
	}
	cloned := baseTransport.Clone()
	cloned.TLSClientConfig = &tls.Config{
		InsecureSkipVerify: true,
	}
	return cloned, nil
}
