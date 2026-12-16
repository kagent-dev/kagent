package translator_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/durationpb"
	corev1 "k8s.io/api/core/v1"

	configv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/config/v1"
	"github.com/kagent-dev/kagent/go/core/internal/translator"
	"github.com/kagent-dev/kagent/go/core/pkg/env"
)

func TestRuntimeEnvironmentIdleTimeout(t *testing.T) {
	for _, scenario := range []struct {
		name    string
		timeout *durationpb.Duration
		want    []corev1.EnvVar
	}{
		{name: "Given no idle timeout default, when runtime environment is built, assert that idle reporting is absent"},
		{name: "Given a zero idle timeout default, when runtime environment is built, assert that idle reporting is absent", timeout: durationpb.New(0)},
		{name: "Given a five minute idle timeout default, when runtime environment is built, assert that the runtime receives it", timeout: durationpb.New(5 * time.Minute), want: []corev1.EnvVar{{Name: env.RuntimeIdleTimeout.Name(), Value: "300s"}}},
		{name: "Given a fractional idle timeout default, when runtime environment is built, assert that it keeps sub-second precision", timeout: durationpb.New(1500 * time.Millisecond), want: []corev1.EnvVar{{Name: env.RuntimeIdleTimeout.Name(), Value: "1.5s"}}},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			got := translator.RuntimeEnvironment(&configv1.RuntimeDefaultsConfig{IdleTimeout: scenario.timeout})

			require.Equal(t, scenario.want, got)
			for _, variable := range got {
				parsed, err := time.ParseDuration(variable.Value)
				require.NoError(t, err, "Go runtimes parse the value with time.ParseDuration")
				require.Equal(t, scenario.timeout.AsDuration(), parsed)
			}
		})
	}
}

func TestRuntimeEnvironmentDrainTimeout(t *testing.T) {
	for _, scenario := range []struct {
		name    string
		timeout *durationpb.Duration
		want    []corev1.EnvVar
	}{
		{name: "Given no drain timeout default, when runtime environment is built, assert that the runtime keeps its own default"},
		{name: "Given a twenty minute drain timeout default, when runtime environment is built, assert that the runtime receives it", timeout: durationpb.New(20 * time.Minute), want: []corev1.EnvVar{{Name: env.RuntimeDrainTimeout.Name(), Value: "1200s"}}},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			got := translator.RuntimeEnvironment(&configv1.RuntimeDefaultsConfig{DrainTimeout: scenario.timeout})

			require.Equal(t, scenario.want, got)
		})
	}
}
