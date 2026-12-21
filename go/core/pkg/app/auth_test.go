package app_test

import (
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kagent-dev/kagent/go/core/pkg/app"
	"github.com/kagent-dev/kagent/go/core/pkg/auth"
)

func TestNewTrustedProxyAuthenticator(t *testing.T) {
	encode := base64.RawURLEncoding.EncodeToString
	header := encode([]byte(`{"alg":"RS256"}`))
	claims := encode([]byte(`{"sub":"alice","email":"alice@example.com"}`))
	bearer := "Bearer " + header + "." + claims + "." + encode([]byte("signature"))

	for _, tt := range []struct {
		name, claim, want string
	}{
		{name: "default subject", want: "alice"},
		{name: "custom claim", claim: "email", want: "alice@example.com"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			opts := app.Options{Authenticator: app.NewTrustedProxyAuthenticator(tt.claim)}
			session, err := opts.Authenticator.Authenticate(t.Context(), http.Header{"Authorization": {bearer}}, nil)
			require.NoError(t, err)
			require.Equal(t, auth.PrincipalID("trusted-proxy:", tt.want), session.Principal().ID)

			upstream := httptest.NewRequest(http.MethodGet, "/", nil)
			require.NoError(t, opts.Authenticator.UpstreamAuth(upstream, session, ""))
			require.Equal(t, bearer, upstream.Header.Get("Authorization"))
		})
	}
}
