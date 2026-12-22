package config_test

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	configv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/config/v1"
	"github.com/kagent-dev/kagent/go/core/pkg/config"
)

func TestHelmControllerConfig(t *testing.T) {
	if _, err := exec.LookPath("helm"); err != nil {
		t.Skip("Helm is required for chart/config integration")
	}
	// Use the real templates without unrelated subcharts or generated chart metadata.
	chart := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(chart, "templates"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(chart, "Chart.yaml"), []byte("apiVersion: v2\nname: kagent\nversion: 0.0.0\n"), 0o600))
	for _, file := range []string{"values.yaml", "templates/_helpers.tpl", "templates/_images.tpl", "templates/controller-configmap.yaml", "templates/controller-deployment.yaml"} {
		data, err := os.ReadFile(filepath.Join("../../../../helm/kagent", file))
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(chart, file), data, 0o600))
	}
	render := func(values string) (*configv1.ControllerConfig, string, error) {
		cmd := exec.CommandContext(t.Context(), "helm", "template", "demo", chart, "--namespace", "team", "-f", "-")
		cmd.Stdin = strings.NewReader(values)
		output, err := cmd.CombinedOutput()
		require.NoError(t, err, string(output))
		decoder := yaml.NewDecoder(strings.NewReader(string(output)))
		cfg := &configv1.ControllerConfig{}
		checksum := ""
		for {
			var object struct {
				Kind string            `yaml:"kind"`
				Data map[string]string `yaml:"data"`
				Spec struct {
					Template struct {
						Metadata struct {
							Annotations map[string]string `yaml:"annotations"`
						} `yaml:"metadata"`
					} `yaml:"template"`
				} `yaml:"spec"`
			}
			err := decoder.Decode(&object)
			if err == io.EOF {
				break
			}
			require.NoError(t, err)
			if object.Kind == "ConfigMap" {
				if err := config.Decode([]byte(object.Data["controller.yaml"]), cfg); err != nil {
					return nil, "", err
				}
			}
			if object.Kind == "Deployment" {
				checksum = object.Spec.Template.Metadata.Annotations["checksum/configmap"]
			}
		}
		config.DefaultController(cfg)
		return cfg, checksum, config.Validate(cfg)
	}
	base, checksum, err := render("{}")
	require.NoError(t, err)
	require.Equal(t, "team", base.Kubernetes.GetNamespace())
	require.Equal(t, "http://demo-controller.team.svc.cluster.local:8083", base.RuntimeDefaults.GetControlPlaneUrl())
	require.Equal(t, "cluster.local", base.RuntimeDefaults.GetClusterDomain())
	require.NotEmpty(t, checksum)
	require.False(t, base.GetSessions().GetAutomaticRecovery())
	require.False(t, base.GetSessions().GetIncrementalArtifactSaves())
	require.Equal(t, 5*time.Minute, base.GetRuntimeDefaults().GetIdleTimeout().AsDuration(), "the controller defaults the unrendered idle timeout")
	require.Equal(t, ":8083", base.GetServer().GetBindAddress())
	require.Equal(t, ":8444", base.GetServer().GetTls().GetBindAddress(), "the chart serves TLS beside the plaintext listener")
	require.NotEmpty(t, base.GetServer().GetTls().GetCertFile())
	require.Equal(t, base.GetServer().GetTls().GetCertFile(), base.GetServer().GetTls().GetKeyFile())
	httpsRuntimes, _, err := render("config:\n  runtimeDefaults: {controlPlaneUrl: \"https://demo-controller.team.svc:8444\"}\n")
	require.NoError(t, err)
	require.Equal(t, "https://demo-controller.team.svc:8444", httpsRuntimes.GetRuntimeDefaults().GetControlPlaneUrl())
	idle, _, err := render("config:\n  runtimeDefaults: {idleTimeout: 60s}\n")
	require.NoError(t, err)
	require.Equal(t, time.Minute, idle.GetRuntimeDefaults().GetIdleTimeout().AsDuration())
	recovery, recoveryChecksum, err := render("config:\n  sessions: {automaticRecovery: true}\n")
	require.NoError(t, err)
	require.True(t, recovery.GetSessions().GetAutomaticRecovery())
	require.NotEqual(t, checksum, recoveryChecksum)
	require.Nil(t, base.GetServer().GetAuth().GetServiceAccount())
	machine, _, err := render("config:\n  server:\n    auth:\n      serviceAccount: {authority: cluster-a}\n")
	require.NoError(t, err)
	require.Equal(t, "cluster-a", machine.GetServer().GetAuth().GetServiceAccount().GetAuthority())
	require.Equal(t, "kagent", base.Database.GetSchema())
	require.Equal(t, "extensions", base.Database.GetVectorSchema())
	require.False(t, base.GetDatabase().GetSkipMigrations())
	require.Empty(t, base.Push.SigningPrivateKeyFile)
	require.Empty(t, base.Push.PreviousSigningPrivateKeyFile)
	require.Equal(t, 5*time.Minute, base.Push.SigningKeyActivationDelay.AsDuration())
	require.EqualValues(t, 10, base.Push.GetMaxConcurrency())
	require.Equal(t, 5*time.Second, base.Push.SendTimeout.AsDuration())
	require.Equal(t, 90*time.Second, base.GetDatabase().GetPool().GetConnectRetryTimeout().AsDuration())
	noRetry, _, err := render("config:\n  database:\n    pool: {connectRetryTimeout: 0s}\n")
	require.NoError(t, err)
	require.Zero(t, noRetry.GetDatabase().GetPool().GetConnectRetryTimeout().AsDuration())
	verify, verifyChecksum, err := render("config:\n  database: {skipMigrations: true}\n")
	require.NoError(t, err)
	require.True(t, verify.GetDatabase().GetSkipMigrations())
	require.NotEqual(t, checksum, verifyChecksum)
	signed, signedChecksum, err := render("controller:\n  push:\n    signing: {secretName: receiver-key}\nconfig:\n  database: {schema: tenant, vectorSchema: public}\n")
	require.NoError(t, err)
	require.Equal(t, "/etc/kagent/secrets/push-private-key.pem", signed.Push.SigningPrivateKeyFile)
	require.Equal(t, "tenant", signed.Database.GetSchema())
	require.Equal(t, "public", signed.Database.GetVectorSchema())
	require.NotEqual(t, checksum, signedChecksum)
	t.Run("Given separate signing Secrets, when rendering, assert that both paths configure startup handoff", func(t *testing.T) {
		handoff, handoffChecksum, err := render("controller:\n  push:\n    signing: {secretName: current-key, previousSecretName: previous-key}\n")
		require.NoError(t, err)
		require.Equal(t, "/etc/kagent/secrets/push-private-key.pem", handoff.Push.SigningPrivateKeyFile)
		require.Equal(t, "/etc/kagent/secrets/push-previous-private-key.pem", handoff.Push.PreviousSigningPrivateKeyFile)
		require.NotEqual(t, signedChecksum, handoffChecksum)
	})
	t.Run("Given CSI files, when rendering, assert that both file references are preserved", func(t *testing.T) {
		handoff, _, err := render("config:\n  push: {signingPrivateKeyFile: /csi/current.pem, previousSigningPrivateKeyFile: /csi/previous.pem}\n")
		require.NoError(t, err)
		require.Equal(t, "/csi/current.pem", handoff.Push.SigningPrivateKeyFile)
		require.Equal(t, "/csi/previous.pem", handoff.Push.PreviousSigningPrivateKeyFile)
	})
	changed, changedChecksum, err := render("config:\n  sessions: {idleTtl: 0s}\n  kubernetes: {leaderElection: false}\n  telemetry:\n    traces: {endpoint: 'http://collector:4317'}\n")
	require.NoError(t, err)
	require.Zero(t, changed.Sessions.IdleTtl.AsDuration())
	require.False(t, changed.Kubernetes.GetLeaderElection())
	require.Equal(t, "grpc", changed.Telemetry.Traces.GetProtocol())
	require.Nil(t, changed.RuntimeDefaults.Telemetry.Traces)
	require.NotEqual(t, checksum, changedChecksum)
	images, imagesChecksum, err := render("global: {imageRegistry: mirror.example}\nconfig:\n  harnessImages:\n    release: 1.0.0-alpha9\n    codex: ghcr.io/kagent-dev/kagent/codex-harness@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\n")
	require.NoError(t, err)
	require.Equal(t, "1.0.0-alpha9", images.HarnessImages.Release)
	require.Equal(t, "mirror.example/kagent-dev/kagent/codex-harness@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", images.HarnessImages.Codex)
	require.Empty(t, images.HarnessImages.Kagent)
	require.NotEqual(t, checksum, imagesChecksum)
	push, pushChecksum, err := render("config:\n  push: {signingPrivateKeyFile: /mnt/signing/private-key.pem, signingKeyActivationDelay: 60s, issuer: https://issuer.example, recoveryInterval: 15s, maxConcurrency: 4, sendTimeout: 60s, allowHttp: true, allowPrivateNetworks: true}\n")
	require.NoError(t, err)
	require.Equal(t, "https://issuer.example", push.Push.GetIssuer())
	require.Equal(t, "/mnt/signing/private-key.pem", push.Push.SigningPrivateKeyFile)
	require.Equal(t, time.Minute, push.Push.SigningKeyActivationDelay.AsDuration())
	require.Equal(t, 15*time.Second, push.Push.RecoveryInterval.AsDuration())
	require.EqualValues(t, 4, push.Push.GetMaxConcurrency())
	require.Equal(t, time.Minute, push.Push.SendTimeout.AsDuration())
	require.True(t, push.Push.AllowHttp)
	require.True(t, push.Push.AllowPrivateNetworks)
	require.NotEqual(t, checksum, pushChecksum)
	tools, toolsChecksum, err := render("config:\n  runtimeDefaults:\n    builtinTools:\n      disableAskUser: true\n")
	require.NoError(t, err)
	require.True(t, tools.GetRuntimeDefaults().GetBuiltinTools().GetDisableAskUser())
	require.NotEqual(t, checksum, toolsChecksum)
	bridged, _, err := render("config:\n  telemetry: {bridgeLogs: true}\n  runtimeDefaults:\n    telemetry: {bridgeLogs: true}\n")
	require.NoError(t, err)
	require.True(t, bridged.GetTelemetry().GetBridgeLogs())
	require.True(t, bridged.GetRuntimeDefaults().GetTelemetry().GetBridgeLogs())
	require.False(t, base.GetTelemetry().GetBridgeLogs())
	require.False(t, base.GetRuntimeDefaults().GetTelemetry().GetBridgeLogs())
	t.Run("Given no gateway catalog value, when rendering, assert that the catalog is off", func(t *testing.T) {
		require.Empty(t, base.GetGatewayCatalog().GetUrl())
		require.Equal(t, 15*time.Second, base.GetGatewayCatalog().GetPollInterval().AsDuration())
	})
	t.Run("Given a gateway catalog URL and poll interval, when rendering, assert that the controller reads both", func(t *testing.T) {
		catalog, catalogChecksum, err := render("config:\n  gatewayCatalog: {url: 'https://atenet-egress.ate-system.svc:15000', pollInterval: 30s}\n")
		require.NoError(t, err)
		require.Equal(t, "https://atenet-egress.ate-system.svc:15000", catalog.GetGatewayCatalog().GetUrl())
		require.Equal(t, 30*time.Second, catalog.GetGatewayCatalog().GetPollInterval().AsDuration())
		require.NotEqual(t, checksum, catalogChecksum)
	})
	_, _, err = render("config:\n  loging: {level: debug}\n")
	require.ErrorContains(t, err, "unknown field")
}
