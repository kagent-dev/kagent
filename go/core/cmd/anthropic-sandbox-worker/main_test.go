package main

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	anthropic "github.com/anthropics/anthropic-sdk-go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/metric/noop"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"

	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
	"github.com/kagent-dev/kagent/go/core/internal/anthropicselfhostedsandboxworker"
	"github.com/kagent-dev/kagent/go/core/internal/dbtest"
)

func TestSandboxClientUsesRotatedServiceAccountToken(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	received := make(chan []string, 2)
	server := grpc.NewServer(grpc.UnaryInterceptor(func(ctx context.Context, _ any, _ *grpc.UnaryServerInfo, _ grpc.UnaryHandler) (any, error) {
		received <- metadata.ValueFromIncomingContext(ctx, "authorization")
		return &apiv1.GetSandboxResponse{}, nil
	}))
	apiv1.RegisterSandboxServiceServer(server, &apiv1.UnimplementedSandboxServiceServer{})
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	tokenFile := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(tokenFile, []byte("initial-token\n"), 0o600))
	kagent, err := newKagentClient("http://"+listener.Addr().String(), tokenFile)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, kagent.Close()) })

	_, err = kagent.Sandbox.GetSandbox(ctx, &apiv1.GetSandboxRequest{})
	require.NoError(t, err)
	require.Equal(t, []string{"Bearer initial-token"}, <-received)
	require.NoError(t, os.WriteFile(tokenFile+".new", []byte("rotated-token"), 0o600))
	require.NoError(t, os.Rename(tokenFile+".new", tokenFile))

	_, err = kagent.Sandbox.GetSandbox(ctx, &apiv1.GetSandboxRequest{})
	require.NoError(t, err)
	require.Equal(t, []string{"Bearer rotated-token"}, <-received)
}

func TestWorkerStartupVerifiesAnthropicTrack(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	t.Setenv("ANTHROPIC_SANDBOX_DATABASE_URL", dbtest.StartT(context.Background(), t))
	t.Setenv("ANTHROPIC_SANDBOX_DATABASE_SCHEMA", "worker_startup")
	t.Setenv("ANTHROPIC_SANDBOX_DATABASE_ROLE", dbtest.Role)
	t.Setenv("ANTHROPIC_SANDBOX_ENCRYPTION_KEY", "!")
	ctx := t.Context()

	err := run(ctx, false, "", "", time.Minute)
	require.ErrorContains(t, err, "verify Anthropic sandbox migrations")

	require.NoError(t, run(ctx, true, "", "", time.Minute))
	err = run(ctx, false, "", "", time.Minute)
	require.EqualError(t, err, "invalid base64 ANTHROPIC_SANDBOX_ENCRYPTION_KEY")
}

func TestLoadEnvironmentSandboxTemplates(t *testing.T) {
	root := t.TempDir()
	config := filepath.Join(root, "config.yaml")
	require.NoError(t, os.WriteFile(config, []byte(`environments:
  - environmentSecretRef: {name: other-environment, idKey: CUSTOM_ID}
    sandboxTemplateName: other-bash
    sandboxTemplateNamespace: workloads
  - environmentSecretRef: {name: test-environment}
    sandboxTemplateName: bash
`), 0o600))
	writeEnvironmentCredentials(t, filepath.Join(root, "test-environment"), "env_test", "test-key")
	writeEnvironmentCredentials(t, filepath.Join(root, "other-environment"), "env_other", "other-key")

	environments, err := loadEnvironments(config, root, "release-namespace")

	require.NoError(t, err)
	require.Len(t, environments, 2)
	assert.Equal(t, "env_other", environments[0].ID)
	assert.Equal(t, "other-key", environments[0].Key)
	assert.Equal(t, "other-bash", environments[0].Template.GetName())
	assert.Equal(t, "workloads", environments[0].Template.GetNamespace())
	assert.Equal(t, "env_test", environments[1].ID)
	assert.Equal(t, "test-key", environments[1].Key)
	assert.Equal(t, "bash", environments[1].Template.GetName())
	assert.Equal(t, "release-namespace", environments[1].Template.GetNamespace())
}

func TestLoadEnvironmentRequiresSandboxTemplate(t *testing.T) {
	root := t.TempDir()
	config := filepath.Join(root, "config.yaml")
	require.NoError(t, os.WriteFile(config, []byte(`environments:
  - environmentSecretRef: {name: test-environment}
`), 0o600))

	_, err := loadEnvironments(config, root, "release-namespace")

	require.EqualError(t, err, "sandbox template name and namespace are required in environments[0]")
}

func TestWorkerRejectsDuplicateEnvironmentIDs(t *testing.T) {
	root := t.TempDir()
	config := filepath.Join(root, "config.yaml")
	require.NoError(t, os.WriteFile(config, []byte(`environments:
  - environmentSecretRef: {name: first-secret}
    sandboxTemplateName: bash
  - environmentSecretRef: {name: second-secret}
    sandboxTemplateName: bash
`), 0o600))
	writeEnvironmentCredentials(t, filepath.Join(root, "first-secret"), "env_test", "first-key")
	writeEnvironmentCredentials(t, filepath.Join(root, "second-secret"), "env_test\n", "second-key")
	environments, err := loadEnvironments(config, root, "release-namespace")
	require.NoError(t, err)

	_, err = anthropicselfhostedsandboxworker.New(nil, anthropic.Client{}, nil, environments, make([]byte, 32), time.Second, noop.Meter{})

	require.EqualError(t, err, `duplicate Anthropic environment ID "env_test"`)
}

func TestLoadEnvironmentsRejectsDuplicateSecrets(t *testing.T) {
	root := t.TempDir()
	config := filepath.Join(root, "config.yaml")
	require.NoError(t, os.WriteFile(config, []byte(`environments:
  - environmentSecretRef: {name: shared}
    sandboxTemplateName: first
  - environmentSecretRef: {name: shared}
    sandboxTemplateName: second
`), 0o600))
	writeEnvironmentCredentials(t, filepath.Join(root, "shared"), "env_test", "test-key")

	_, err := loadEnvironments(config, root, "release")

	require.EqualError(t, err, `duplicate environment Secret reference "shared"`)
}

func writeEnvironmentCredentials(t *testing.T, dir, id, key string) {
	t.Helper()
	require.NoError(t, os.Mkdir(dir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "environment-id"), []byte(id), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "environment-key"), []byte(key), 0o600))
}
