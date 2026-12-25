package config_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	configv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/config/v1"
	"github.com/kagent-dev/kagent/go/core/pkg/config"
)

func TestControllerConfig(t *testing.T) {
	for _, tc := range []struct {
		name, input string
		invalid     bool
	}{
		{"defaults", "{}", false},
		{"actor JWT issuer", "substrate: {actorJwtIssuer: https://actors.example}", false},
		{"empty actor JWT issuer", "substrate: {actorJwtIssuer: ''}", true},
		{"HTTP actor JWT issuer", "substrate: {actorJwtIssuer: http://actors.example}", true},
		{"partial images", "harnessImages: {kagent: 'registry/image@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa'}", false},
		{"empty image", "harnessImages: {codex: ''}", false},
		{"image tag", "harnessImages: {claude: 'registry/image:latest'}", true},
		{"invalid digest", "harnessImages: {codex: 'registry/image@sha256:bad'}", true},
		{"unknown image", "harnessImages: {unknown: ''}", true},
		{"images JSON string", "harnessImages: '{}'", true},
		{"duplicate", "logging:\n  level: info\n  level: debug", true},
		{"unknown", "loging: {}", true},
		{"duplicate JSON", `{"logging":{"level":"info","level":"debug"}}`, true},
		{"null list item", "kubernetes: {watchNamespaces: [null]}", true},
		{"negative capture limit", "runtimeDefaults: {telemetry: {maxCaptureBytes: -1}}", true},
		{"invalid telemetry endpoint", "runtimeDefaults: {telemetry: {traces: {endpoint: 'file:///private'}}}", true},
		{"disabled runtime idle timeout", "runtimeDefaults: {idleTimeout: 0s}", false},
		{"runtime idle timeout", "runtimeDefaults: {idleTimeout: 1s}", false},
		{"negative runtime idle timeout", "runtimeDefaults: {idleTimeout: -1s}", true},
		{"subsecond runtime idle timeout", "runtimeDefaults: {idleTimeout: 500ms}", true},
		{"minimum runtime drain timeout", "runtimeDefaults: {drainTimeout: 1s}", false},
		{"maximum runtime drain timeout", "runtimeDefaults: {drainTimeout: 1500s}", false},
		{"zero runtime drain timeout", "runtimeDefaults: {drainTimeout: 0s}", true},
		{"subsecond runtime drain timeout", "runtimeDefaults: {drainTimeout: 500ms}", true},
		{"runtime drain timeout past the worker drain budget", "runtimeDefaults: {drainTimeout: 1501s}", true},
		{"null", "logging: null", false},
		{"type", "kubernetes: {leaderElection: 'false'}", true},
		{"alias", "logging: &log {level: info}\nruntimeDefaults: {logging: *log}", false},
		{"documents", "{}\n---\n{}", false},
		{"field aliases", "kubernetes: {leaderElection: true, leader_election: false}", true},
		{"pool bounds", "database: {pool: {minConns: 9, maxConns: 4}}", true},
		{"connect retry timeout", "database: {pool: {connectRetryTimeout: 90s}}", false},
		{"disabled connect retry", "database: {pool: {connectRetryTimeout: 0s}}", false},
		{"negative connect retry timeout", "database: {pool: {connectRetryTimeout: -1s}}", true},
		{"overlong connect retry timeout", "database: {pool: {connectRetryTimeout: 601s}}", true},
		{"database schemas", "database: {schema: tenant, vectorSchema: public}", false},
		{"invalid skip migrations type", "database: {skipMigrations: 'true'}", true},
		{"empty database schema", "database: {schema: ''}", true},
		{"invalid database schema", "database: {schema: 'tenant,public'}", true},
		{"invalid vector schema", "database: {vectorSchema: 'extension;DROP'}", true},
		{"ttl bounds", "sandboxes: {defaultTtl: 7200s, maxTtl: 3600s}", true},
		{"interval", "sessions: {expirationInterval: 0s}", true},
		{"old gateway push configuration", "gateway: {push: {allowHttp: true}}", true},
		{"push configuration", "push: {issuer: https://issuer.example, allowHttp: true, allowPrivateNetworks: true}", false},
		{"Given both push keys, when decoding configuration, assert that startup handoff is accepted", "push: {signingPrivateKeyFile: current.pem, previousSigningPrivateKeyFile: previous.pem}", false},
		{"Given only a previous push key, when decoding configuration, assert that missing current is rejected", "push: {previousSigningPrivateKeyFile: previous.pem}", true},
		{"invalid push issuer", "push: {issuer: invalid}", true},
		{"push key activation delay", "push: {signingKeyActivationDelay: 60s}", false},
		{"maximum push key activation delay", "push: {signingKeyActivationDelay: 86400s}", false},
		{"overlong push key activation delay", "push: {signingKeyActivationDelay: 86400.000000001s}", true},
		{"zero push key activation delay", "push: {signingKeyActivationDelay: 0s}", true},
		{"negative push key activation delay", "push: {signingKeyActivationDelay: -1s}", true},
		{"overflowing push key activation delay", "push: {signingKeyActivationDelay: 9223372007s}", true},
		{"push recovery interval", "push: {recoveryInterval: 15s}", false},
		{"zero push recovery interval", "push: {recoveryInterval: 0s}", true},
		{"negative push recovery interval", "push: {recoveryInterval: -60s}", true},
		{"push delivery settings", "push: {maxConcurrency: 4, sendTimeout: 60s}", false},
		{"serial push delivery", "push: {maxConcurrency: 1}", false},
		{"zero push concurrency", "push: {maxConcurrency: 0}", true},
		{"negative push concurrency", "push: {maxConcurrency: -1}", true},
		{"zero push timeout", "push: {sendTimeout: 0s}", true},
		{"negative push timeout", "push: {sendTimeout: -1s}", true},
		{"overflowing push timeout", "push: {sendTimeout: 9223372037s}", true},
		{"log level", "logging: {level: verbose}", true},
		{"runtime service name", "runtimeDefaults: {telemetry: {resourceAttributes: {service.name: shared}}}", true},
		{"runtime service namespace", "runtimeDefaults: {telemetry: {resourceAttributes: {service.namespace: shared}}}", true},
		{"runtime resource attributes", "runtimeDefaults: {telemetry: {resourceAttributes: {deployment.environment.name: production}}}", false},
		{"controller service labels", "telemetry: {resourceAttributes: {service.name: controller, service.namespace: control-plane}}", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &configv1.ControllerConfig{}
			err := config.Decode([]byte(tc.input), cfg)
			if err == nil {
				config.DefaultController(cfg)
				setLogins(cfg)
				err = config.Validate(cfg)
			}
			if tc.invalid {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestDatabaseSkipMigrations(t *testing.T) {
	for _, tc := range []struct {
		name, input string
		want        bool
	}{
		{"default", "{}", false},
		{"apply", "database: {skipMigrations: false}", false},
		{"verify", "database: {skipMigrations: true}", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &configv1.ControllerConfig{}
			require.NoError(t, config.Decode([]byte(tc.input), cfg))
			config.DefaultController(cfg)
			setLogins(cfg)
			require.NoError(t, config.Validate(cfg))
			require.Equal(t, tc.want, cfg.GetDatabase().GetSkipMigrations())
		})
	}
}

func TestDatabaseConnectRetryTimeout(t *testing.T) {
	scenarios := []struct {
		name, input string
		want        time.Duration
	}{
		{"Given no connect retry timeout, when the controller config is defaulted, assert that logins are retried for 90s", "{}", 90 * time.Second},
		{"Given connectRetryTimeout 0s, when the controller config is defaulted, assert that the retry stays disabled", "database: {pool: {connectRetryTimeout: 0s}}", 0},
		{"Given connectRetryTimeout 90s, when the controller config is defaulted, assert that logins are retried for 90s", "database: {pool: {connectRetryTimeout: 90s}}", 90 * time.Second},
	}
	for _, scenario := range scenarios {
		t.Run(scenario.name, func(t *testing.T) {
			cfg := &configv1.ControllerConfig{}
			require.NoError(t, config.Decode([]byte(scenario.input), cfg))

			config.DefaultController(cfg)

			setLogins(cfg)
			require.NoError(t, config.Validate(cfg))
			require.Equal(t, scenario.want, cfg.GetDatabase().GetPool().GetConnectRetryTimeout().AsDuration())
		})
	}
}

func TestGatewayCatalogConfig(t *testing.T) {
	for _, scenario := range []struct {
		name, input  string
		wantURL      string
		wantInterval time.Duration
		invalid      bool
	}{
		{name: "Given no gateway catalog settings, when the controller config is defaulted, assert that the catalog is off and would be polled every 60s", input: "{}", wantInterval: time.Minute},
		{name: "Given a gateway catalog URL, when the controller config is defaulted, assert that the URL is kept and polled every 60s", input: "gatewayCatalog: {url: 'https://atenet-egress.ate-system.svc:15000'}", wantURL: "https://atenet-egress.ate-system.svc:15000", wantInterval: time.Minute},
		{name: "Given a gateway catalog poll interval, when the controller config is defaulted, assert that the interval is kept", input: "gatewayCatalog: {url: 'https://gateway.example', pollInterval: 30s}", wantURL: "https://gateway.example", wantInterval: 30 * time.Second},
		{name: "Given an empty gateway catalog URL, when the controller config is validated, assert that the catalog is off", input: "gatewayCatalog: {url: ''}", wantInterval: time.Minute},
		{name: "Given a gateway catalog URL without TLS, when the controller config is validated, assert that it is rejected", input: "gatewayCatalog: {url: 'http://atenet-egress.ate-system.svc:15000'}", invalid: true},
		{name: "Given a gateway catalog URL without a scheme, when the controller config is validated, assert that it is rejected", input: "gatewayCatalog: {url: 'atenet-egress.ate-system.svc:15000'}", invalid: true},
		{name: "Given a gateway catalog URL of another scheme, when the controller config is validated, assert that it is rejected", input: "gatewayCatalog: {url: 'dns:///atenet-egress.ate-system.svc:15000'}", invalid: true},
		{name: "Given a zero gateway catalog poll interval, when the controller config is validated, assert that it is rejected", input: "gatewayCatalog: {pollInterval: 0s}", invalid: true},
		{name: "Given a negative gateway catalog poll interval, when the controller config is validated, assert that it is rejected", input: "gatewayCatalog: {pollInterval: -15s}", invalid: true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			cfg := &configv1.ControllerConfig{}
			require.NoError(t, config.Decode([]byte(scenario.input), cfg))

			config.DefaultController(cfg)

			setLogins(cfg)
			err := config.Validate(cfg)
			if scenario.invalid {
				require.ErrorContains(t, err, "gateway_catalog")
				return
			}
			require.NoError(t, err)
			require.Equal(t, scenario.wantURL, cfg.GetGatewayCatalog().GetUrl())
			require.Equal(t, scenario.wantInterval, cfg.GetGatewayCatalog().GetPollInterval().AsDuration())
		})
	}
}

func TestDefaultingPreservesPresence(t *testing.T) {
	cfg := &configv1.ControllerConfig{}
	require.NoError(t, config.Decode([]byte("kubernetes: {leaderElection: false}\nsessions: {idleTtl: 0s}\ndatabase: {pool: {minConns: 0}}"), cfg))
	config.DefaultController(cfg)
	setLogins(cfg)
	require.NoError(t, config.Validate(cfg))
	require.False(t, cfg.Kubernetes.GetLeaderElection())
	require.Equal(t, time.Duration(0), cfg.Sessions.IdleTtl.AsDuration())
	require.Equal(t, int32(0), cfg.Database.Pool.GetMinConns())
	require.Equal(t, time.Minute, cfg.Sessions.ExpirationInterval.AsDuration())
	require.Equal(t, "kagent", cfg.Database.GetSchema())
	require.Equal(t, "extensions", cfg.Database.GetVectorSchema())
	require.Empty(t, cfg.Push.SigningPrivateKeyFile)
	require.Empty(t, cfg.Push.PreviousSigningPrivateKeyFile)
	require.Equal(t, 5*time.Minute, cfg.Push.SigningKeyActivationDelay.AsDuration())
	require.Equal(t, time.Minute, cfg.Push.RecoveryInterval.AsDuration())
	require.EqualValues(t, 10, cfg.Push.GetMaxConcurrency())
	require.Equal(t, 5*time.Second, cfg.Push.SendTimeout.AsDuration())
}

func TestPushKeyPathsResolveFromConfigDirectory(t *testing.T) {
	// Given relative CSI paths, when resolving config, assert that both use the
	// configuration directory and an absolute previous path remains unchanged.
	cfg := &configv1.ControllerConfig{Push: &configv1.PushConfig{
		SigningPrivateKeyFile: "current.pem", PreviousSigningPrivateKeyFile: "previous.pem",
	}}
	config.DefaultController(cfg)
	config.ResolveControllerPaths(cfg, "/etc/kagent/controller.yaml")
	require.Equal(t, "/etc/kagent/current.pem", cfg.Push.SigningPrivateKeyFile)
	require.Equal(t, "/etc/kagent/previous.pem", cfg.Push.PreviousSigningPrivateKeyFile)
	config.ResolveControllerPaths(cfg, "/another/controller.yaml")
	require.Equal(t, "/etc/kagent/previous.pem", cfg.Push.PreviousSigningPrivateKeyFile)
}

func TestExplicitEmptyStringFailsSchemaValidation(t *testing.T) {
	cfg := &configv1.CLIConfig{}
	require.NoError(t, config.Decode([]byte("connection: {userId: ''}"), cfg))
	config.DefaultCLI(cfg)
	require.Error(t, config.Validate(cfg))
}

func TestInlineChartValues(t *testing.T) {
	for _, component := range []string{"kagent", "substrate", "podCertificate", "atelet"} {
		t.Run(component, func(t *testing.T) {
			for _, values := range []string{"{}", "{enabled: false, replicas: 0, args: [], nested: {key: value}}", "[]", "'replicas: 2'"} {
				cfg := &configv1.CLIConfig{}
				err := config.Decode([]byte("install: {"+component+": {values: "+values+"}}"), cfg)
				if values == "[]" || values == "'replicas: 2'" {
					require.Error(t, err)
					continue
				}
				require.NoError(t, err)
				config.DefaultCLI(cfg)
				require.NoError(t, config.Validate(cfg))
			}
		})
	}
}

func setLogins(cfg *configv1.ControllerConfig) {
	cfg.Database.Owner = &configv1.DatabaseLoginConfig{UrlFile: "owner-url", Role: "kagent_owner"}
	cfg.Database.ReadWrite = &configv1.DatabaseLoginConfig{UrlFile: "readwrite-url", Role: "kagent_readwrite"}
}

func TestDatabaseLogins(t *testing.T) {
	for _, tc := range []struct {
		name, input, wantErr string
	}{
		{"both logins", "database: {owner: {urlFile: o, role: kagent_owner}, readWrite: {urlFile: rw, role: kagent_readwrite}}", ""},
		{"no read/write login", "database: {owner: {urlFile: o, role: kagent_owner}}", "database.read_write"},
		{"no read/write role", "database: {owner: {urlFile: o, role: kagent_owner}, readWrite: {urlFile: rw}}", "database.read_write"},
		{"no owner login", "database: {readWrite: {urlFile: rw, role: kagent_readwrite}}", "database.owner"},
		{"no owner role", "database: {owner: {urlFile: o}, readWrite: {urlFile: rw, role: kagent_readwrite}}", "database.owner"},
		{"no owner when skipping migrations", "database: {skipMigrations: true, readWrite: {urlFile: rw, role: kagent_readwrite}}", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &configv1.ControllerConfig{}
			require.NoError(t, config.Decode([]byte(tc.input), cfg))
			config.DefaultController(cfg)
			err := config.Validate(cfg)
			if tc.wantErr == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tc.wantErr)
			}
		})
	}
}

func TestDefaultingUsesProtoPresence(t *testing.T) {
	for _, tc := range []struct {
		name, input    string
		leaderElection bool
		idleTTL        time.Duration
		runtimeIdle    time.Duration
		limit          *int64
	}{
		{name: "omitted", input: "{}", leaderElection: true, idleTTL: 7 * 24 * time.Hour, runtimeIdle: 5 * time.Minute},
		{name: "null", input: "kubernetes: {leaderElection: null}\nsessions: {idleTtl: null}\nruntimeDefaults: {maxContentLength: null, idleTimeout: null}\ndatabase: {pool: {minConns: null}}", leaderElection: true, idleTTL: 7 * 24 * time.Hour, runtimeIdle: 5 * time.Minute},
		{name: "explicit zero", input: "kubernetes: {leaderElection: false}\nsessions: {idleTtl: 0s}\nruntimeDefaults: {maxContentLength: 0, idleTimeout: 0s}\ndatabase: {pool: {minConns: 0}}", limit: new(int64(0))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &configv1.ControllerConfig{}
			require.NoError(t, config.Decode([]byte(tc.input), cfg))
			config.DefaultController(cfg)
			setLogins(cfg)
			require.NoError(t, config.Validate(cfg))
			require.Equal(t, tc.leaderElection, cfg.GetKubernetes().GetLeaderElection())
			require.Equal(t, tc.idleTTL, cfg.GetSessions().GetIdleTtl().AsDuration())
			require.Equal(t, tc.limit, cfg.GetRuntimeDefaults().MaxContentLength)
			require.Equal(t, tc.runtimeIdle, cfg.GetRuntimeDefaults().GetIdleTimeout().AsDuration())
			require.Equal(t, 20*time.Minute, cfg.GetRuntimeDefaults().GetDrainTimeout().AsDuration())
			require.Zero(t, cfg.GetDatabase().GetPool().GetMinConns())
			require.Zero(t, cfg.GetSessions().GetShareMaxTtl().AsDuration())
		})
	}
}

func TestYAMLConfigUsesLibraryScalarAndAliasSemantics(t *testing.T) {
	cfg := &configv1.ControllerConfig{}
	require.NoError(t, config.Decode([]byte(`
logging: &logging
  level: debug
runtimeDefaults:
  logging:
    <<: *logging
kubernetes:
  leaderElection: off
database:
  pool: {minConns: 0x10, maxConns: '32'}
telemetry:
  resourceAttributes: {123: 'off'}
`), cfg))
	config.DefaultController(cfg)
	setLogins(cfg)
	require.NoError(t, config.Validate(cfg))
	require.Equal(t, "debug", cfg.GetRuntimeDefaults().GetLogging().GetLevel())
	require.False(t, cfg.GetKubernetes().GetLeaderElection())
	require.Equal(t, int32(16), cfg.GetDatabase().GetPool().GetMinConns())
	require.Equal(t, int32(32), cfg.GetDatabase().GetPool().GetMaxConns())
	require.Equal(t, map[string]string{"123": "off"}, cfg.GetTelemetry().GetResourceAttributes())
}

func TestSessionIncrementalArtifactSaves(t *testing.T) {
	for _, scenario := range []struct {
		name, input string
		want        bool
	}{
		{"omitted", "{}", false},
		{"disabled", "sessions: {incrementalArtifactSaves: false}", false},
		{"enabled", "sessions: {incrementalArtifactSaves: true}", true},
	} {
		t.Run("Given controller config with incremental artifact saves "+scenario.name+", when it loads, assert that the setting is preserved", func(t *testing.T) {
			cfg := &configv1.ControllerConfig{}
			require.NoError(t, config.Decode([]byte(scenario.input), cfg))
			config.DefaultController(cfg)
			setLogins(cfg)
			require.NoError(t, config.Validate(cfg))
			require.Equal(t, scenario.want, cfg.GetSessions().GetIncrementalArtifactSaves())
		})
	}
}

func TestSessionAutomaticRecoveryInterval(t *testing.T) {
	load := func(input string) (*configv1.ControllerConfig, error) {
		cfg := &configv1.ControllerConfig{}
		if err := config.Decode([]byte(input), cfg); err != nil {
			return nil, err
		}
		config.DefaultController(cfg)
		setLogins(cfg)
		return cfg, config.Validate(cfg)
	}
	t.Run("Given controller config without a recovery interval, when it loads, assert that background recovery runs every minute", func(t *testing.T) {
		cfg, err := load("sessions: {automaticRecovery: true}")
		require.NoError(t, err)
		require.Equal(t, time.Minute, cfg.GetSessions().GetAutomaticRecoveryInterval().AsDuration())
	})
	t.Run("Given controller config with a recovery interval, when it loads, assert that the interval is preserved", func(t *testing.T) {
		cfg, err := load("sessions: {automaticRecovery: true, automaticRecoveryInterval: 5s}")
		require.NoError(t, err)
		require.Equal(t, 5*time.Second, cfg.GetSessions().GetAutomaticRecoveryInterval().AsDuration())
	})
	t.Run("Given controller config with a zero recovery interval, when it loads, assert that it is rejected", func(t *testing.T) {
		_, err := load("sessions: {automaticRecoveryInterval: 0s}")
		require.ErrorContains(t, err, "automatic_recovery_interval")
	})
}

func TestYAMLConfigReadsOnlyFirstDocument(t *testing.T) {
	cfg := &configv1.ControllerConfig{}
	require.NoError(t, config.Decode([]byte("logging: {level: debug}\n---\n["), cfg))
	require.Equal(t, "debug", cfg.GetLogging().GetLevel())
}

func TestSessionAutomaticRecovery(t *testing.T) {
	for _, scenario := range []struct {
		name, input string
		want        bool
	}{
		{"omitted", "{}", false},
		{"disabled", "sessions: {automaticRecovery: false}", false},
		{"enabled", "sessions: {automaticRecovery: true}", true},
	} {
		t.Run("Given controller config with automatic recovery "+scenario.name+", when it loads, assert that the setting is preserved", func(t *testing.T) {
			cfg := &configv1.ControllerConfig{}
			require.NoError(t, config.Decode([]byte(scenario.input), cfg))
			config.DefaultController(cfg)
			setLogins(cfg)
			require.NoError(t, config.Validate(cfg))
			require.Equal(t, scenario.want, cfg.GetSessions().GetAutomaticRecovery())
		})
	}
}
