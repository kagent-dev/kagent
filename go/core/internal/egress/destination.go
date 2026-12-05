package egress

import (
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/kagent-dev/kagent/go/core/pkg/egresspolicy"
)

// Origin retains the protocol and destination port needed by Substrate's
// egress rules, without including a URL's path, credentials, query, or fragment.
func Origin(u *url.URL) string {
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	port := u.Port()
	if port == "" {
		switch u.Scheme {
		case "https":
			port = "443"
		case "http":
			port = "80"
		}
	}
	if port != "" {
		host = net.JoinHostPort(host, port)
	}
	return (&url.URL{Scheme: u.Scheme, Host: host}).String()
}

// TLSPassthroughScheme marks a grant for TLS that the gateway forwards without
// decrypting. It is internal to compiled grants and never part of an API origin.
const TLSPassthroughScheme = "tls"

// TLSPassthroughDestination returns the grant for TLS passed through to one
// hostname and port.
func TLSPassthroughDestination(hostname string, port int32) string {
	return TLSPassthroughScheme + "://" + net.JoinHostPort(hostname, strconv.Itoa(int(port)))
}

// ParseOrigin validates an HTTP(S) DNS origin and makes its port explicit.
// Wildcards replace one leftmost label and cannot cover an entire top-level domain.
func ParseOrigin(raw string) (*url.URL, error) {
	return parseDestination(raw, false)
}

// ParseDestination validates a compiled grant: an HTTP(S) origin, or a TLS
// passthrough hostname and port, which has no default port.
func ParseDestination(raw string) (*url.URL, error) {
	return parseDestination(raw, true)
}

func parseDestination(raw string, allowPassthrough bool) (*url.URL, error) {
	u, err := url.Parse(raw)
	passthrough := err == nil && allowPassthrough && u.Scheme == TLSPassthroughScheme
	// Errors name what the user wrote, which for passthrough has no scheme.
	subject, expected := fmt.Sprintf("egress origin %q", raw), "scheme, DNS hostname and optional port"
	if passthrough {
		subject, expected = fmt.Sprintf("TLS passthrough destination %q", strings.TrimPrefix(raw, TLSPassthroughScheme+"://")), "DNS hostname and port"
	}
	if err != nil || (u.Scheme != "http" && u.Scheme != "https" && !passthrough) || u.User != nil || u.Hostname() == "" || u.Path != "" || u.ForceQuery || u.RawQuery != "" || strings.Contains(raw, "#") || strings.HasSuffix(u.Host, ":") {
		return nil, fmt.Errorf("invalid %s: expected %s", subject, expected)
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	dns := strings.TrimPrefix(host, "*.")
	_, ipErr := netip.ParseAddr(dns)
	if ipErr == nil || len(validation.IsDNS1123Subdomain(dns)) != 0 || (strings.HasPrefix(host, "*.") && !strings.Contains(dns, ".")) {
		return nil, fmt.Errorf("invalid %s: expected a DNS name or leftmost-label wildcard", subject)
	}
	portText := u.Port()
	if portText == "" && !passthrough {
		portText = "80"
		if u.Scheme == "https" {
			portText = "443"
		}
	}
	port, err := strconv.ParseUint(portText, 10, 16)
	if err != nil || port == 0 {
		return nil, fmt.Errorf("invalid port in %s", subject)
	}
	u.Host = net.JoinHostPort(host, strconv.FormatUint(port, 10))
	return u, nil
}

// Access is a compiled network grant. It contains references,
// never Secret values.
type Access struct {
	// Destinations holds HTTP(S) origins the gateway intercepts and
	// tls://host:port grants it forwards undecrypted; ParseDestination reads
	// either. Credentials and tokenPassthrough targets name intercepted origins only.
	Destinations []string     `json:"destinations,omitempty"`
	Credentials  []Credential `json:"credentials,omitempty"`
	// TokenPassthroughTargets come from the revision; live grants never set them.
	TokenPassthroughTargets []egresspolicy.GatewayTarget `json:"tokenPassthroughTargets,omitempty" db:"-"`
}

// Allows reports whether a destination covers origin; scheme and port must match.
// "*." covers one leftmost label, like Substrate's HostnamePattern.Matches.
func (a Access) Allows(origin *url.URL) bool {
	host := origin.Hostname()
	for _, raw := range a.Destinations {
		d, err := ParseOrigin(raw)
		if err != nil || d.Scheme != origin.Scheme || d.Port() != origin.Port() {
			continue
		}
		pattern := d.Hostname()
		if pattern == host {
			return true
		}
		if suffix, ok := strings.CutPrefix(pattern, "*"); ok {
			label, matched := strings.CutSuffix(host, suffix)
			if matched && label != "" && !strings.Contains(label, ".") {
				return true
			}
		}
	}
	return false
}

// OriginOf reduces a target to an origin. isHost is false when it names no host
// (schemeless needs a dot); origin is nil when it is not one EgressPolicy origin.
func OriginOf(target string) (origin *url.URL, isHost bool) {
	schemeless := !strings.Contains(target, "://")
	if schemeless {
		target = "https://" + target
	}
	u, err := url.Parse(target)
	if schemeless && (err != nil || !strings.Contains(u.Hostname(), ".")) {
		return nil, false
	}
	if err != nil {
		return nil, true
	}
	origin, err = ParseOrigin(Origin(u))
	if err != nil {
		return nil, true
	}
	if strings.HasPrefix(origin.Hostname(), "*.") {
		return nil, true
	}
	return origin, true
}

// ClusterInternal reports whether origin names a service inside the cluster or a private zone.
// Such a name may be granted, but approvers should be told what it reaches.
func ClusterInternal(origin *url.URL) bool {
	host := origin.Hostname()
	return host == "kubernetes.default" || strings.HasSuffix(host, ".svc") || strings.HasSuffix(host, ".cluster.local") || strings.HasSuffix(host, ".internal")
}

// CanonicalAccess merges equivalent origins and validates destinations,
// credentials and tokenPassthrough targets. Credentials cannot use a target's origin.
// One host and port is either intercepted or passed through.
func CanonicalAccess(destinations []string, credentials []Credential, targets []egresspolicy.GatewayTarget) (Access, error) {
	result := Access{}
	protocols := map[string]string{}
	allowed := map[string]bool{}
	for _, raw := range destinations {
		u, err := ParseDestination(raw)
		if err != nil {
			return Access{}, err
		}
		if scheme, exists := protocols[u.Host]; exists && scheme != u.Scheme {
			if scheme == TLSPassthroughScheme || u.Scheme == TLSPassthroughScheme {
				return Access{}, fmt.Errorf("egress destination %q is both intercepted and passed through on the same port", u.Host)
			}
			return Access{}, fmt.Errorf("egress destination %q uses both HTTP and HTTPS on the same port", u.Host)
		}
		protocols[u.Host] = u.Scheme
		allowed[u.String()] = true
	}
	for origin := range allowed {
		result.Destinations = append(result.Destinations, origin)
	}
	slices.Sort(result.Destinations)
	if len(result.Destinations) > 256 {
		return Access{}, fmt.Errorf("egress policy exceeds 256 rules")
	}
	var err error
	result.Credentials, err = CanonicalCredentials(credentials)
	if err != nil {
		return Access{}, err
	}
	result.TokenPassthroughTargets, err = CanonicalGatewayTargets(targets)
	if err != nil {
		return Access{}, err
	}
	reserved := map[string]bool{}
	for _, target := range result.TokenPassthroughTargets {
		reserved[target.Origin] = true
	}
	for _, binding := range result.Credentials {
		if !allowed[binding.Origin] {
			return Access{}, fmt.Errorf("credential destination %q is not explicitly allowed", binding.Origin)
		}
		if reserved[binding.Origin] {
			return Access{}, fmt.Errorf("destination %q cannot combine caller-token passthrough with gateway credentials", binding.Origin)
		}
	}
	return result, nil
}
