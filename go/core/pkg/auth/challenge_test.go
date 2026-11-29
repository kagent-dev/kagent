package auth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
)

type rejectingProvider struct{}

func (rejectingProvider) Authenticate(context.Context, http.Header, url.Values) (Session, error) {
	return nil, errors.New("no credentials")
}

func (rejectingProvider) UpstreamAuth(*http.Request, Session, string) error { return nil }

func TestAuthnMiddlewareSendsChallenge(t *testing.T) {
	handler := AuthnMiddleware(rejectingProvider{})(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Fatal("handler must not run for an unauthenticated request")
	}))

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/agents/default/agent", nil))

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rec.Code)
	}
	if got := rec.Header().Get("WWW-Authenticate"); got != "Bearer" {
		t.Errorf("WWW-Authenticate = %q, want Bearer", got)
	}
}
