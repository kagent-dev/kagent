package env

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
	RuntimeIdleTimeout = RegisterDurationVar("KAGENT_IDLE_TIMEOUT", 0, "How long a woken session runtime may receive no work before it reports itself idle. Unset or zero disables idle reporting. Set by the controller from config.runtimeDefaults.idleTimeout.", ComponentAgentRuntime)
)
