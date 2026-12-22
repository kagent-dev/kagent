package providers_test

import (
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kagent-dev/kagent/go/core/pkg/auth"
	"github.com/kagent-dev/kagent/go/core/pkg/auth/providers"
)

func TestNewTrustedProxy(t *testing.T) {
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
			provider := providers.NewTrustedProxy(tt.claim)
			session, err := provider.Authenticate(t.Context(), http.Header{"Authorization": {bearer}}, nil)
			require.NoError(t, err)
			require.Equal(t, auth.PrincipalID("trusted-proxy:", tt.want), session.Principal().ID)

			upstream := httptest.NewRequest(http.MethodGet, "/", nil)
			require.NoError(t, provider.UpstreamAuth(upstream, session, ""))
			require.Equal(t, bearer, upstream.Header.Get("Authorization"))
		})
	}
}

func TestNewInsecure(t *testing.T) {
	provider := providers.NewInsecure()
	session, err := provider.Authenticate(t.Context(), http.Header{"X-User-Id": {"alice"}}, nil)
	require.NoError(t, err)
	require.Equal(t, "alice", session.Principal().ID)
}
