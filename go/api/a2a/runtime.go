package a2a

// RuntimeIdentityPath is projected by Substrate and rebound on restore. It is
// routing metadata, not an authentication credential.
const RuntimeIdentityPath = "/run/kagent/identity/name"

// DispatchHeader carries the gateway's attempt fence to the runtime TaskStore.
const DispatchHeader = "x-kagent-dispatch-id"

// RuntimeDrainingReason is the reason code a runtime returns, as the whole
// message of an UNSUPPORTED_OPERATION error, for a send that arrives while it
// drains for shutdown. The refusal precedes persistence, so the gateway answers
// it as not accepted; clients never see this code. It travels as the message
// because the Python SDK cannot attach ErrorInfo metadata.
const RuntimeDrainingReason = "KAGENT_RUNTIME_DRAINING"

// RuntimeDrainAbortedMessage explains the FAILED status of a turn that was still
// running when the runtime's drain deadline passed.
const RuntimeDrainAbortedMessage = "The agent's worker shut down before this turn finished. Send the message again."
