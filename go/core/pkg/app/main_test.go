package app

import (
	"context"
	"encoding/base64"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	configv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/config/v1"
	authimpl "github.com/kagent-dev/kagent/go/core/internal/httpserver/auth"
	"github.com/kagent-dev/kagent/go/core/pkg/auth"
	"github.com/kagent-dev/kagent/go/core/pkg/auth/providers"
)

func TestCheckConfigAllowsUnsignedPush(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "controller.yaml")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "database-url"), []byte("postgres://localhost/kagent"), 0o600))
	const database = "database: {owner: {urlFile: database-url, role: kagent_owner}, readWrite: {urlFile: database-url, role: kagent_readwrite}}\n"
	require.NoError(t, os.WriteFile(path, []byte(database), 0o600))
	require.NoError(t, run(path, true, "", nil))
	require.NoError(t, os.WriteFile(path, []byte(database+"push: {signingPrivateKeyFile: missing.pem}\n"), 0o600))
	require.ErrorContains(t, run(path, true, "", nil), filepath.Join(dir, "missing.pem"))
}

func TestCheckConfigAllowsMissingPreviousPushKey(t *testing.T) {
	// Given a required current key, when previous is missing, assert that
	// preflight accepts the fallback but still rejects other read errors.
	dir := t.TempDir()
	path := filepath.Join(dir, "controller.yaml")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "database-url"), []byte("postgres://localhost/kagent"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "current.pem"), []byte("-----BEGIN PRIVATE KEY-----\nMC4CAQAwBQYDK2VwBCIEIHNzc3Nzc3Nzc3Nzc3Nzc3Nzc3Nzc3Nzc3Nzc3Nzc3Nz\n-----END PRIVATE KEY-----\n"), 0o600))
	const contents = "database: {owner: {urlFile: database-url, role: kagent_owner}, readWrite: {urlFile: database-url, role: kagent_readwrite}}\npush: {signingPrivateKeyFile: current.pem, previousSigningPrivateKeyFile: previous.pem}\n"
	require.NoError(t, os.WriteFile(path, []byte(contents), 0o600))
	require.NoError(t, run(path, true, "", nil))
	require.NoError(t, os.Mkdir(filepath.Join(dir, "previous.pem"), 0o700))
	require.ErrorContains(t, run(path, true, "", nil), "previous.pem")
}

func TestCheckConfigSkipsOwnerFileWhenSkippingMigrations(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "controller.yaml")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "readwrite-url"), []byte("postgres://localhost/kagent"), 0o600))
	const database = "database: {owner: {urlFile: missing-owner-url, role: kagent_owner}, readWrite: {urlFile: readwrite-url, role: kagent_readwrite}"
	require.NoError(t, os.WriteFile(path, []byte(database+", skipMigrations: true}\n"), 0o600))
	require.NoError(t, run(path, true, "", nil))
	require.NoError(t, os.WriteFile(path, []byte(database+"}\n"), 0o600))
	require.ErrorContains(t, run(path, true, "", nil), "missing-owner-url")
}

func TestControllerAuthenticator(t *testing.T) {
	for _, tt := range []struct {
		name, mode, claim, payload, wantUser string
		wantConfigError, wantAuthError       bool
	}{
		{name: "default", mode: "insecure", wantUser: "admin@kagent.dev"},
		{name: "subject", mode: "trusted-proxy", payload: `{"sub":"subject","email":"user@example.com"}`, wantUser: "subject"},
		{name: "email", mode: "trusted-proxy", claim: "email", payload: `{"sub":"subject","email":"user@example.com"}`, wantUser: "user@example.com"},
		{name: "fallback", mode: "trusted-proxy", claim: "email", payload: `{"sub":"subject"}`, wantUser: "subject"},
		{name: "empty custom claim", mode: "trusted-proxy", claim: "email", payload: `{"sub":"subject","email":""}`, wantUser: "subject"},
		{name: "non-string custom claim", mode: "trusted-proxy", claim: "email", payload: `{"sub":"subject","email":42}`, wantUser: "subject"},
		{name: "no identity", mode: "trusted-proxy", claim: "email", payload: `{}`, wantAuthError: true},
		{name: "non-string subject", mode: "trusted-proxy", payload: `{"sub":42}`, wantAuthError: true},
		{name: "missing credentials", mode: "trusted-proxy", wantAuthError: true},
		{name: "malformed credentials", mode: "trusted-proxy", payload: "invalid", wantAuthError: true},
		{name: "unsupported mode", mode: "oidc", wantConfigError: true},
		{name: "empty mode", mode: "", wantConfigError: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			authenticator, err := controllerAuthenticator(tt.mode, tt.claim)
			if tt.wantConfigError {
				require.ErrorContains(t, err, "server.auth.mode")
				require.Nil(t, authenticator)
				return
			}
			require.NoError(t, err)
			headers := http.Header{}
			if tt.payload != "" {
				header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))
				headers.Set("Authorization", "Bearer "+header+"."+base64.RawURLEncoding.EncodeToString([]byte(tt.payload))+"."+base64.RawURLEncoding.EncodeToString([]byte("signature")))
			}
			session, err := authenticator.Authenticate(context.Background(), headers, url.Values{})
			if tt.wantAuthError {
				require.ErrorIs(t, err, authimpl.ErrUnauthenticated)
				return
			}
			require.NoError(t, err)
			if tt.mode == "trusted-proxy" {
				tt.wantUser = auth.PrincipalID("trusted-proxy:", tt.wantUser)
			}
			require.Equal(t, tt.wantUser, session.Principal().ID)
		})
	}
}

func TestMainCustomizesControllerOptions(t *testing.T) {
	t.Run("Given a valid configuration, when the controller starts with a customize function that replaces the authenticator, assert that the controller runs with the replacement", func(t *testing.T) {
		fixture := newStartupFixture(t)
		replacement := providers.NewTrustedProxy("email")
		var defaults Options
		err := run(fixture.path, false, "", func(cfg *configv1.ControllerConfig, opts Options) (Options, error) {
			require.Equal(t, "insecure", cfg.GetServer().GetAuth().GetMode())
			defaults = opts
			opts.Authenticator = replacement
			return opts, nil
		})
		require.NoError(t, err)
		require.NotNil(t, defaults.Authenticator, "customize receives the built-in authenticator")
		require.True(t, fixture.started)
		assert.Same(t, replacement, fixture.options.Authenticator)
	})

	t.Run("Given a valid configuration, when customize returns an error, assert that the controller does not start and the error is returned", func(t *testing.T) {
		fixture := newStartupFixture(t)
		want := errors.New("customize failed")
		err := run(fixture.path, false, "", func(*configv1.ControllerConfig, Options) (Options, error) {
			return Options{}, want
		})
		require.ErrorIs(t, err, want)
		assert.False(t, fixture.started)
	})

	t.Run("Given a valid configuration, when the controller runs with check-config, assert that customize is not called", func(t *testing.T) {
		fixture := newStartupFixture(t)
		called := false
		require.NoError(t, run(fixture.path, true, "", func(_ *configv1.ControllerConfig, opts Options) (Options, error) {
			called = true
			return opts, nil
		}))
		assert.False(t, called)
		assert.False(t, fixture.started)
	})
}

type startupFixture struct {
	path    string
	started bool
	options Options
}

// newStartupFixture writes a minimal valid configuration and records what the controller would start with instead of starting it.
func newStartupFixture(t *testing.T) *startupFixture {
	t.Helper()
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "database-url"), []byte("postgres://localhost/kagent"), 0o600))
	fixture := &startupFixture{path: filepath.Join(dir, "controller.yaml")}
	require.NoError(t, os.WriteFile(fixture.path, []byte("database: {owner: {urlFile: database-url, role: kagent_owner}, readWrite: {urlFile: database-url, role: kagent_readwrite}}\n"), 0o600))
	previousRun, previousLogger := runController, slog.Default()
	runController = func(_ context.Context, _ *configv1.ControllerConfig, opts Options) error {
		fixture.started, fixture.options = true, opts
		return nil
	}
	t.Cleanup(func() { runController = previousRun; slog.SetDefault(previousLogger) })
	return fixture
}
