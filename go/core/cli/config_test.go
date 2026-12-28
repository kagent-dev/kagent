package cli_test

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/encoding/protojson"

	configv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/config/v1"
	"github.com/kagent-dev/kagent/go/core/cli"
)

func executeConfig(t *testing.T, args ...string) (string, error) {
	t.Helper()
	cmd := cli.Root()
	var output bytes.Buffer
	cmd.SetOut(&output)
	cmd.SetErr(&bytes.Buffer{})
	cmd.SetArgs(args)
	err := cmd.ExecuteContext(t.Context())
	return output.String(), err
}

func TestConfigFileAndFlagPrecedence(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	require.NoError(t, os.WriteFile(path, []byte(`connection:
  namespace: file-ns
  userId: file-user
  tunnelUrl: https://file.example:8445
  timeout: 12s
  caFile: ca.pem
  verbose: true
output:
  format: json
database:
  owner:
    urlFile: secret-not-present
install:
  substrate:
    repository: oci://mirror.example/substrate/
    version: v1.2.3
  atelet:
    valuesFiles: [atelet.yaml]
`), 0600))
	output, err := executeConfig(t, "--config", path, "config", "view", "--namespace", "flag-ns", "--timeout", "0", "--verbose=false")
	require.NoError(t, err)
	cfg := &configv1.CLIConfig{}
	require.NoError(t, protojson.Unmarshal([]byte(output), cfg))
	require.Equal(t, "flag-ns", cfg.GetConnection().GetNamespace())
	require.Equal(t, "file-user", cfg.GetConnection().GetUserId())
	require.Equal(t, "https://file.example:8445", cfg.GetConnection().GetTunnelUrl())
	require.Zero(t, cfg.GetConnection().GetTimeout().AsDuration())
	require.False(t, cfg.GetConnection().GetVerbose())
	require.Equal(t, filepath.Join(dir, "ca.pem"), cfg.GetConnection().GetCaFile())
	require.Equal(t, "json", cfg.GetOutput().GetFormat())
	require.Equal(t, "v1.2.3", cfg.GetInstall().GetPodCertificate().GetVersion())
	require.Equal(t, "v1.2.3", cfg.GetInstall().GetAtelet().GetVersion())
	require.Equal(t, "oci://mirror.example/substrate/", cfg.GetInstall().GetAtelet().GetRepository())
	require.Equal(t, []string{filepath.Join(dir, "atelet.yaml")}, cfg.GetInstall().GetAtelet().GetValuesFiles())
	require.Equal(t, filepath.Join(dir, "secret-not-present"), cfg.GetDatabase().GetOwner().GetUrlFile())
	_, err = executeConfig(t, "--config", path, "config", "validate")
	require.NoError(t, err)
}

func TestAteletChartOverrides(t *testing.T) {
	t.Run("Given a separate Atelet chart source, when configuration is loaded, assert that explicit overrides are preserved", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "config.yaml")
		require.NoError(t, os.WriteFile(path, []byte(`install:
  substrate:
    repository: oci://base.example/helm/
    version: 1.0.0
  atelet:
    repository: oci://node.example/helm/
    version: 1.0.1
`), 0o600))
		output, err := executeConfig(t, "--config", path, "config", "view")
		require.NoError(t, err)
		cfg := &configv1.CLIConfig{}
		require.NoError(t, protojson.Unmarshal([]byte(output), cfg))
		require.Equal(t, "oci://node.example/helm/", cfg.GetInstall().GetAtelet().GetRepository())
		require.Equal(t, "1.0.1", cfg.GetInstall().GetAtelet().GetVersion())
		require.Equal(t, "1.0.0", cfg.GetInstall().GetSubstrate().GetVersion())
	})
}

func TestConfigIndependentCommands(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "absent.yaml")
	for _, args := range [][]string{{"--help"}, {"version"}, {"config", "schema"}} {
		_, err := executeConfig(t, append([]string{"--config", missing}, args...)...)
		require.NoError(t, err)
	}
	_, err := executeConfig(t, "--config", missing, "config", "validate")
	require.ErrorIs(t, err, os.ErrNotExist)
}

func TestConfigViewRedactsInlineChartValues(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	require.NoError(t, os.WriteFile(path, []byte(`install:
  kagent:
    valuesFiles: [overrides.yaml]
    values: {password: kagent-secret}
  substrate:
    values: {password: substrate-secret}
  podCertificate:
    values: {password: podcert-secret}
  atelet:
    values: {password: atelet-secret}
`), 0o600))
	output, err := executeConfig(t, "--config", path, "config", "view")
	require.NoError(t, err)
	require.NotContains(t, output, "kagent-secret")
	require.NotContains(t, output, "substrate-secret")
	require.NotContains(t, output, "podcert-secret")
	require.NotContains(t, output, "atelet-secret")
	cfg := &configv1.CLIConfig{}
	require.NoError(t, protojson.Unmarshal([]byte(output), cfg))
	for _, chart := range []*configv1.ChartConfig{cfg.Install.Kagent, cfg.Install.Substrate, cfg.Install.PodCertificate, cfg.Install.Atelet} {
		require.True(t, chart.Values.Fields["[redacted]"].GetBoolValue())
	}
	require.Equal(t, []string{filepath.Join(dir, "overrides.yaml")}, cfg.Install.Kagent.ValuesFiles)
	_, err = executeConfig(t, "--config", path, "config", "validate")
	require.NoError(t, err)
}

func TestDefaultConfigIsOptionalAndCommandTreesAreIndependent(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	first, err := executeConfig(t, "config", "view", "--namespace", "first")
	require.NoError(t, err)
	cfg := &configv1.CLIConfig{}
	require.NoError(t, protojson.Unmarshal([]byte(first), cfg))
	require.Equal(t, "first", cfg.GetConnection().GetNamespace())
	second, err := executeConfig(t, "config", "view")
	require.NoError(t, err)
	require.NoError(t, protojson.Unmarshal([]byte(second), cfg))
	require.Equal(t, "kagent", cfg.GetConnection().GetNamespace())
}

func TestDatabasePreRunLoadsRootConfig(t *testing.T) {
	for _, command := range []string{"status", "version"} {
		t.Run(command, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.yaml")
			require.NoError(t, os.WriteFile(path, []byte("unexpected: true"), 0600))
			_, err := executeConfig(t, "--config", path, "db", "migrate", command)
			require.ErrorContains(t, err, "unknown field")
			require.NoError(t, os.WriteFile(path, []byte("database: {owner: {urlFile: missing-url}}"), 0600))
			_, err = executeConfig(t, "--config", path, "db", "migrate", command)
			require.ErrorContains(t, err, "missing-url")
		})
	}
}

// tui.sidebar is set by hand: shown by default, hidden when the file says so, and nothing else.
func TestConfigTUISidebar(t *testing.T) {
	dir := t.TempDir()
	write := func(body string) string {
		path := filepath.Join(dir, "config.yaml")
		require.NoError(t, os.WriteFile(path, []byte(body), 0600))
		return path
	}
	view := func(path string) *configv1.CLIConfig {
		output, err := executeConfig(t, "--config", path, "config", "view")
		require.NoError(t, err)
		cfg := &configv1.CLIConfig{}
		require.NoError(t, protojson.Unmarshal([]byte(output), cfg))
		return cfg
	}
	require.Equal(t, "shown", view(write("output:\n  format: table\n")).GetTui().GetSidebar(), "the default")
	require.Equal(t, "hidden", view(write("tui:\n  sidebar: hidden\n")).GetTui().GetSidebar())

	_, err := executeConfig(t, "--config", write("tui:\n  sidebar: closed\n"), "config", "validate")
	require.ErrorContains(t, err, "tui.sidebar")
}
