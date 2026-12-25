package env

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	apia2a "github.com/kagent-dev/kagent/go/api/a2a"
)

const pythonRuntimeSource = "../../../../python/packages/kagent-core/src/kagent/core"

func TestPythonRuntimeMirrorsGoConstants(t *testing.T) {
	t.Run("Given the Python runtime's copies of Go runtime constants, when the sources are read, assert that each copy equals its Go constant", func(t *testing.T) {
		runtimeEnv := readPythonConstants(t, "_runtime_env.py")
		taskStore := readPythonConstants(t, "a2a/_task_store.py")
		gateway := readPythonConstants(t, "_gateway.py")

		require.Equal(t, RuntimeIdleTimeout.Name(), runtimeEnv.string(t, "IDLE_TIMEOUT_ENV"))
		require.Equal(t, RuntimeDrainTimeout.Name(), runtimeEnv.string(t, "DRAIN_TIMEOUT_ENV"))
		require.Equal(t, DefaultRuntimeDrainTimeout.Seconds(), runtimeEnv.float(t, "DEFAULT_DRAIN_TIMEOUT_SECONDS"))
		require.Equal(t, apia2a.RuntimeIdentityPath, taskStore.string(t, "_IDENTITY_PATH"))
		require.Equal(t, apia2a.DispatchHeader, taskStore.string(t, "_DISPATCH_HEADER"))
		require.Equal(t, apia2a.RuntimeDrainingReason, taskStore.string(t, "RUNTIME_DRAINING_REASON"))
		require.Equal(t, apia2a.RuntimeDrainAbortedMessage, taskStore.string(t, "RUNTIME_DRAIN_ABORTED_MESSAGE"))
		require.Equal(t, GatewayModelOrigin, gateway.string(t, "GATEWAY_MODEL_ORIGIN"))
		require.Equal(t, GatewayModelBaseURL, gateway.string(t, "GATEWAY_MODEL_BASE_URL"))
		require.Equal(t, GatewayEndpointChatCompletions, gateway.string(t, "GATEWAY_ENDPOINT_CHAT_COMPLETIONS"))
		require.Equal(t, GatewayEndpointResponses, gateway.string(t, "GATEWAY_ENDPOINT_RESPONSES"))
		require.Equal(t, GatewayEndpointMessages, gateway.string(t, "GATEWAY_ENDPOINT_MESSAGES"))
	})
}

// pythonConstants maps each module-level NAME = value assignment to its value.
type pythonConstants map[string]string

var pythonAssignment = regexp.MustCompile(`(?m)^([A-Z_]+) = (.+)$`)

func readPythonConstants(t *testing.T, name string) pythonConstants {
	t.Helper()
	source, err := os.ReadFile(filepath.Join(pythonRuntimeSource, name))
	require.NoError(t, err)
	constants := pythonConstants{}
	for _, match := range pythonAssignment.FindAllStringSubmatch(string(source), -1) {
		constants[match[1]] = match[2]
	}
	return constants
}

// string returns a string literal, optionally wrapped in Path().
func (c pythonConstants) string(t *testing.T, name string) string {
	t.Helper()
	value, ok := c[name]
	require.True(t, ok, "Python constant %s is missing", name)
	value = strings.TrimSuffix(strings.TrimPrefix(value, "Path("), ")")
	unquoted, err := strconv.Unquote(value)
	require.NoError(t, err, "Python constant %s is not a string literal: %s", name, value)
	return unquoted
}

func (c pythonConstants) float(t *testing.T, name string) float64 {
	t.Helper()
	value, ok := c[name]
	require.True(t, ok, "Python constant %s is missing", name)
	number, err := strconv.ParseFloat(value, 64)
	require.NoError(t, err, "Python constant %s is not a number literal: %s", name, value)
	return number
}
