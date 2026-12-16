package translator

import (
	"slices"
	"strings"

	apia2a "github.com/kagent-dev/kagent/go/api/a2a"
)

// ForwardedHeaders returns the lowercase, sorted union of the caller headers
// that the MCP bindings allow. It rejects a name the gateway must never forward,
// so a revision cannot carry one even if admission validation was bypassed.
func ForwardedHeaders(tools []ResolvedMCPTool) ([]string, error) {
	var headers []string
	for _, tool := range tools {
		for _, name := range tool.Binding.AllowedHeaders {
			if !apia2a.ForwardableHeader(name) {
				return nil, NewValidationError("MCP binding for %q cannot forward header %q", tool.Binding.Server.Name, name)
			}
			headers = append(headers, strings.ToLower(name))
		}
	}
	slices.Sort(headers)
	return slices.Compact(headers), nil
}
