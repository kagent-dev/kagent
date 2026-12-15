package a2a

import (
	"regexp"
	"slices"
	"strings"
)

// RuntimeIdentityPath is projected by Substrate and rebound on restore. It is
// routing metadata, not an authentication credential.
const RuntimeIdentityPath = "/run/kagent/identity/name"

// DispatchHeader carries the gateway's attempt fence to the runtime TaskStore.
const DispatchHeader = "x-kagent-dispatch-id"

var forwardableHeaderName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)

// reservedHeaders carry credentials, identity, framing or A2A protocol state
// that the gateway or transport sets, so a caller's value must never replace them.
var reservedHeaders = []string{
	"authorization", "proxy-authorization", "proxy-authenticate", "cookie", "host",
	"x-user-id", "x-share-token", "a2a-extensions",
	"content-type", "content-length", "connection", "transfer-encoding", "te", "trailer", "upgrade", "keep-alive",
}

// ForwardableHeader reports whether the gateway may copy a caller's header of
// this name to a runtime. Names must also be valid gRPC metadata keys, and the
// kagent, Substrate and gRPC namespaces stay reserved. The MCPToolBinding
// allowedHeaders CEL rules mirror this check.
func ForwardableHeader(name string) bool {
	if len(name) > 128 || !forwardableHeaderName.MatchString(name) {
		return false
	}
	name = strings.ToLower(name)
	if slices.Contains(reservedHeaders, name) {
		return false
	}
	for _, prefix := range []string{"x-kagent-", "ate-", "grpc-"} {
		if strings.HasPrefix(name, prefix) {
			return false
		}
	}
	return !strings.HasSuffix(name, "-bin")
}

// RuntimeDrainingReason is the reason code a runtime returns, as the whole
// message of an UNSUPPORTED_OPERATION error, for a send that arrives while it
// drains for shutdown. The refusal precedes persistence, so the gateway answers
// it as not accepted; clients never see this code. It travels as the message
// because the Python SDK cannot attach ErrorInfo metadata.
const RuntimeDrainingReason = "KAGENT_RUNTIME_DRAINING"

// RuntimeDrainAbortedMessage explains the FAILED status of a turn that was still
// running when the runtime's drain deadline passed.
const RuntimeDrainAbortedMessage = "The agent's worker shut down before this turn finished. Send the message again."
