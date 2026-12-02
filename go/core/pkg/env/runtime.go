package env

// Transitional runtime settings. The controller passes these to agent runtimes
// as environment variables rather than typed runtime config fields, because
// runtime images built before they existed reject unknown config fields, and
// a Harness can pin such an image.
//
// TODO: once supported runtime images ignore unknown config fields (one release
// after their parsers became tolerant), move each setting to a typed runtime
// config field, read the field first with this variable as a fallback, then
// remove the variable.
var (
	RuntimeIdleTimeout = RegisterDurationVar("KAGENT_IDLE_TIMEOUT", 0, "How long a woken session runtime may receive no work before it reports itself idle. Unset or zero disables idle reporting. Set by the controller from config.runtimeDefaults.idleTimeout.", ComponentAgentRuntime)
)
