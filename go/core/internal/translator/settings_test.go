package translator_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/durationpb"

	configv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/config/v1"
	"github.com/kagent-dev/kagent/go/core/internal/translator"
)

func TestRuntimeConfigIdleTimeout(t *testing.T) {
	for _, scenario := range []struct {
		name    string
		timeout *durationpb.Duration
		want    *durationpb.Duration
	}{
		{name: "Given no idle timeout default, when runtime config is built, assert that idle reporting is absent"},
		{name: "Given a zero idle timeout default, when runtime config is built, assert that idle reporting is absent", timeout: durationpb.New(0)},
		{name: "Given a five minute idle timeout default, when runtime config is built, assert that the runtime receives it", timeout: durationpb.New(5 * time.Minute), want: durationpb.New(5 * time.Minute)},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			runtime := translator.RuntimeConfig(&configv1.RuntimeDefaultsConfig{IdleTimeout: scenario.timeout}, "assistant", "team")
			require.True(t, proto.Equal(scenario.want, runtime.GetIdleTimeout()), "idle timeout = %v, want %v", runtime.GetIdleTimeout(), scenario.want)
		})
	}
}
