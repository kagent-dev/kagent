package env

import "time"

// DefaultRuntimeDrainTimeout is how long a session runtime finishes its
// in-flight turn after SIGTERM. It must stay well below Substrate's worker
// drain budget, workloadGracePeriod (30m) in
// https://github.com/kagent-dev/substrate/blob/main/cmd/ateworker-gvisor/main.go,
// after which the worker kills the runtime before it can be suspended. Keep the
// two in sync, and the config maximum (25m) below workloadGracePeriod.
const DefaultRuntimeDrainTimeout = 20 * time.Minute

// Transitional runtime settings. The controller passes these to agent runtimes
// as environment variables rather than typed runtime config fields, because
// runtime images built before they existed reject unknown config fields, and
// a Harness can pin such an image.
//
// TODO(remove-legacy): pass each setting as a typed field in the runtime proto
// config instead, once the previous release's runtime images parse that config
// without erroring on unknown fields. Images from v1.1.x ignore unknown fields,
// so removable in release v1.2.x.
var (
	RuntimeIdleTimeout  = RegisterDurationVar("KAGENT_IDLE_TIMEOUT", 0, "How long a woken session runtime may receive no work before it reports itself idle. Unset or zero disables idle reporting. Set by the controller from config.runtimeDefaults.idleTimeout.", ComponentAgentRuntime)
	RuntimeDrainTimeout = RegisterDurationVar("KAGENT_DRAIN_TIMEOUT", DefaultRuntimeDrainTimeout, "How long a session runtime that receives SIGTERM keeps running its in-flight turn before it fails the turn. Set by the controller from config.runtimeDefaults.drainTimeout.", ComponentAgentRuntime)
)

// The egress gateway's model API, as a sandbox reaches it. The controller writes
// these addresses into an agent's model configuration, and the agent runtimes
// compare against them, so the two must agree. The Python runtime mirrors each
// constant in python/packages/kagent-core/src/kagent/core/_gateway.py.
const (
	// GatewayModelOrigin is where a sandbox reaches catalog models. Clients that
	// append their own versioned path, such as the Anthropic SDK, take this address.
	GatewayModelOrigin = "http://llm.internal"
	// GatewayModelBaseURL is the gateway's OpenAI-compatible base URL. A model
	// configuration with this base URL names a catalog model.
	GatewayModelBaseURL = GatewayModelOrigin + "/v1"
)

// Request formats the gateway lists in a model's preferred_endpoints.
const (
	GatewayEndpointChatCompletions = "/chat/completions"
	GatewayEndpointResponses       = "/responses"
	GatewayEndpointMessages        = "/messages"
)
