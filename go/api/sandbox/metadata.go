// Package sandbox defines routing metadata for sandbox execution APIs.
package sandbox

import (
	"net"
	"strconv"
)

// IDHeader selects the Sandbox UUID for an upstream env process or file RPC.
// Supply exactly one value per RPC; authentication is supplied separately.
const IDHeader = "kagent-sandbox-id"

// TunnelDomain is the parent domain of sandbox tunnel authorities. An HTTP/2
// CONNECT to <sandbox-uuid>.TunnelDomain:<port> reaches that port in the sandbox.
const TunnelDomain = "sandboxes.kagent.dev"

// TunnelAuthority returns the CONNECT authority for port in sandbox id.
func TunnelAuthority(id string, port uint16) string {
	return net.JoinHostPort(id+"."+TunnelDomain, strconv.Itoa(int(port)))
}
