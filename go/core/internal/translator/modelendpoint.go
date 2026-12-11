package translator

import (
	"net/url"
	"strconv"
	"strings"
)

// ModelEndpoint returns the host and port of the endpoint a ModelConfig
// compiles against. It takes the first endpoint the credential compiler lists
// for the model, so telemetry and the egress and credential bindings cannot
// disagree about where the model is: the base URL or host the spec names, the
// provider's public endpoint, a Foundry endpoint read from a ConfigMap, a
// Bedrock or Vertex regional host. It reports the endpoint the harness is
// configured with, not one observed per request, so a proxy in front of it
// stays invisible. It returns "" and 0 when no endpoint is known, or when the
// configured value does not parse.
func ModelEndpoint(resolved *ResolvedModelConfig) (string, int) {
	if resolved == nil || resolved.Config == nil {
		return "", 0
	}
	endpoints := modelEndpoints(resolved, nil)
	if len(endpoints) == 0 {
		return "", 0
	}
	return hostPort(endpoints[0])
}

// hostPort returns the host and port of a URL, with its scheme's default port
// when it names none. A value with no scheme is read as HTTP, which is how a
// bare Ollama host is used.
func hostPort(raw string) (string, int) {
	raw = strings.TrimSpace(raw)
	if !strings.Contains(raw, "://") {
		raw = "http://" + raw
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Hostname() == "" {
		return "", 0
	}
	if port := parsed.Port(); port != "" {
		value, err := strconv.Atoi(port)
		if err != nil || value < 1 || value > 65535 {
			return "", 0
		}
		return parsed.Hostname(), value
	}
	switch parsed.Scheme {
	case "https":
		return parsed.Hostname(), 443
	case "http":
		return parsed.Hostname(), 80
	}
	return "", 0
}
