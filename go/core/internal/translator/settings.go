package translator

import (
	"fmt"
	"net/url"
	"strconv"

	"google.golang.org/protobuf/proto"
	corev1 "k8s.io/api/core/v1"

	configv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/config/v1"
	"github.com/kagent-dev/kagent/go/core/pkg/config"
	"github.com/kagent-dev/kagent/go/core/pkg/env"
)

func TelemetryConfigFromSettings(cfg *configv1.TelemetryConfig) (TelemetryConfig, error) {
	result := TelemetryConfig{Runtime: config.RuntimeTelemetry(cfg)}
	if cfg == nil {
		return result, nil
	}
	for signal, source := range map[Signal]*configv1.OTLPConfig{SignalTraces: cfg.GetTraces(), SignalMetrics: cfg.GetMetrics(), SignalLogs: cfg.GetLogs()} {
		if source == nil {
			continue
		}
		endpoint, err := url.Parse(source.GetEndpoint())
		if err != nil || endpoint.Hostname() == "" || (endpoint.Scheme != "http" && endpoint.Scheme != "https") {
			return TelemetryConfig{}, fmt.Errorf("telemetry.%s.endpoint must be an HTTP(S) URL", signal)
		}
		*result.signal(signal) = SignalConfig{Enabled: true, Endpoint: source.GetEndpoint(),
			Protocol: source.GetProtocol(), Hostname: endpoint.Hostname()}
	}
	return result, nil
}

// RuntimeConfig builds the per-agent ADK or BYO process configuration from the
// controller's validated runtime defaults, without reading process environment.
func RuntimeConfig(cfg *configv1.RuntimeDefaultsConfig, name, namespace string) *configv1.ADKRuntimeConfig {
	return &configv1.ADKRuntimeConfig{
		ControlPlaneUrl: cfg.GetControlPlaneUrl(), GatewayUrl: cfg.GetGatewayUrl(),
		Name: name, Namespace: namespace, LogLevel: cfg.GetLogging().GetLevel(), Port: new(uint32(80)),
		// Preserve optional presence: zero disables the runtime's request limit.
		MaxContentLength: cfg.MaxContentLength,
		BuiltinTools:     proto.CloneOf(cfg.GetBuiltinTools()),
		TokenPropagation: proto.CloneOf(cfg.GetTokenPropagation()),
		Telemetry:        proto.CloneOf(cfg.GetTelemetry()),
	}
}

// RuntimeEnvironment returns the transitional runtime settings that are passed
// as environment variables rather than typed config fields, so runtime images
// built before them still start. A zero idle timeout is omitted.
// TODO(remove-legacy): see go/core/pkg/env/runtime.go; removable in release v1.2.x.
func RuntimeEnvironment(cfg *configv1.RuntimeDefaultsConfig) []corev1.EnvVar {
	idle := cfg.GetIdleTimeout().AsDuration()
	if idle <= 0 {
		return nil
	}
	return []corev1.EnvVar{{Name: env.RuntimeIdleTimeout.Name(), Value: strconv.FormatFloat(idle.Seconds(), 'f', -1, 64) + "s"}}
}

// ValidateHarnessEnvironment rejects Harness env entries that would override a
// controller-owned runtime setting.
// TODO(remove-legacy): see go/core/pkg/env/runtime.go; removable in release v1.2.x.
func ValidateHarnessEnvironment(harness *HarnessConfiguration) error {
	for _, variable := range harness.Spec.Env {
		if variable.Name == env.RuntimeIdleTimeout.Name() {
			return NewValidationError("Harness env %q is set by the controller from config.runtimeDefaults.idleTimeout", variable.Name)
		}
	}
	return nil
}
