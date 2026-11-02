package egress

import (
	"fmt"
	"net"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"golang.org/x/net/http/httpguts"
	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/kagent-dev/kagent/go/core/pkg/egresspolicy"
)

// KubernetesSecretAuthority is the Substrate credential provider class, the
// authority of an ate-secret:// URI, that injects a Secret value unchanged.
const KubernetesSecretAuthority = "k8s.io"

// CredentialURI names one Secret data entry of the default locator for a
// Substrate credential provider class.
func CredentialURI(authority, namespace, name, key string) string {
	return "ate-secret://" + authority + "/default/" + namespace + "/" + name + "/" + key
}

// Credential binds a provider reference to an exact destination and HTTP header.
// Values are fetched by the gateway and never enter a runtime revision.
type Credential struct {
	Origin   string    `json:"origin"`
	Header   string    `json:"header"`
	Prefix   string    `json:"prefix,omitempty"`
	URI      string    `json:"uri,omitempty"`
	ActorJWT *ActorJWT `json:"actorJwt,omitempty"`
	// TokenExchange makes the gateway trade an Actor token for the injected value.
	TokenExchange *TokenExchange `json:"tokenExchange,omitempty"`
}

// ActorJWT stores the resolved gateway token request without credential bytes.
type ActorJWT struct {
	Audiences         []string `json:"audiences"`
	ExpirationSeconds int64    `json:"expirationSeconds"`
}

// TokenExchange stores a resolved RFC 8693 request. The gateway mints Subject
// and sends it to TokenURL as the subject_token; no credential bytes are kept.
type TokenExchange struct {
	TokenURL             string                   `json:"tokenUrl"`
	Subject              ActorJWT                 `json:"subject"`
	Audiences            []string                 `json:"audiences,omitempty"`
	Resources            []string                 `json:"resources,omitempty"`
	Scopes               []string                 `json:"scopes,omitempty"`
	RequestedTokenType   string                   `json:"requestedTokenType,omitempty"`
	AdditionalParameters []TokenExchangeParameter `json:"additionalParameters,omitempty"`
}

// TokenExchangeParameter is one extra form field of the exchange request.
type TokenExchangeParameter struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

func (a ActorJWT) equal(other ActorJWT) bool {
	return a.ExpirationSeconds == other.ExpirationSeconds && slices.Equal(a.Audiences, other.Audiences)
}

func (t TokenExchange) equal(other TokenExchange) bool {
	return t.TokenURL == other.TokenURL && t.Subject.equal(other.Subject) && t.RequestedTokenType == other.RequestedTokenType &&
		slices.Equal(t.Audiences, other.Audiences) && slices.Equal(t.Resources, other.Resources) && slices.Equal(t.Scopes, other.Scopes) &&
		slices.Equal(t.AdditionalParameters, other.AdditionalParameters)
}

// Equal compares complete credential sources, including Actor token claims
// and token exchange requests.
func (c Credential) Equal(other Credential) bool {
	if c.Origin != other.Origin || c.Header != other.Header || c.Prefix != other.Prefix || c.URI != other.URI {
		return false
	}
	if (c.ActorJWT == nil) != (other.ActorJWT == nil) || (c.TokenExchange == nil) != (other.TokenExchange == nil) {
		return false
	}
	if c.ActorJWT != nil && !c.ActorJWT.equal(*other.ActorJWT) {
		return false
	}
	return c.TokenExchange == nil || c.TokenExchange.equal(*other.TokenExchange)
}

// CanonicalGatewayTargets validates, orders and deduplicates targets. One
// origin and header cannot carry two prefixes.
func CanonicalGatewayTargets(targets []egresspolicy.GatewayTarget) ([]egresspolicy.GatewayTarget, error) {
	if len(targets) == 0 {
		return nil, nil
	}
	result := slices.Clone(targets)
	for i := range result {
		t := &result[i]
		u, err := ParseOrigin(t.Origin)
		if err != nil || strings.Contains(t.Origin, "*") {
			return nil, fmt.Errorf("gateway target requires an exact HTTP(S) DNS origin, got %q", t.Origin)
		}
		t.Origin = u.String()
		t.Header = strings.ToLower(t.Header)
		if !validCredentialHeader(t.Header) {
			return nil, fmt.Errorf("invalid gateway target header %q", t.Header)
		}
		if !httpguts.ValidHeaderFieldValue(t.Prefix) {
			return nil, fmt.Errorf("invalid gateway target prefix %q", t.Prefix)
		}
	}
	slices.SortFunc(result, func(a, b egresspolicy.GatewayTarget) int {
		return strings.Compare(a.Origin+"\x00"+a.Header+"\x00"+a.Prefix, b.Origin+"\x00"+b.Header+"\x00"+b.Prefix)
	})
	result = slices.Compact(result)
	for i := 1; i < len(result); i++ {
		if a, b := result[i-1], result[i]; a.Origin == b.Origin && a.Header == b.Header {
			return nil, fmt.Errorf("conflicting gateway targets for %s header %s", a.Origin, a.Header)
		}
	}
	return result, nil
}

// CanonicalCredentials validates and orders bindings by complete origin and header.
func CanonicalCredentials(bindings []Credential) ([]Credential, error) {
	result := slices.Clone(bindings)
	for i := range result {
		c := &result[i]
		u, err := ParseOrigin(c.Origin)
		if err != nil || strings.Contains(c.Origin, "*") {
			return nil, fmt.Errorf("credential injection requires an exact HTTP(S) DNS origin, got %q", c.Origin)
		}
		c.Origin = u.String()
		c.Header = strings.ToLower(c.Header)
		if !validCredentialHeader(c.Header) || !httpguts.ValidHeaderFieldValue(c.Prefix) {
			return nil, fmt.Errorf("invalid credential injection header %q", c.Header)
		}
		sources := 0
		for _, set := range []bool{c.URI != "", c.ActorJWT != nil, c.TokenExchange != nil} {
			if set {
				sources++
			}
		}
		if sources != 1 {
			return nil, fmt.Errorf("credential requires exactly one Secret, Actor token or token exchange source")
		}
		if c.TokenExchange != nil {
			exchange, err := canonicalTokenExchange(*c.TokenExchange)
			if err != nil {
				return nil, err
			}
			c.TokenExchange = &exchange
		} else if c.ActorJWT != nil {
			c.ActorJWT = &ActorJWT{Audiences: slices.Clone(c.ActorJWT.Audiences), ExpirationSeconds: c.ActorJWT.ExpirationSeconds}
			if err := validateActorJWT(c.ActorJWT); err != nil {
				return nil, err
			}
			slices.Sort(c.ActorJWT.Audiences)
		} else if err := validCredentialURI(c.URI); err != nil {
			return nil, err
		}
	}
	slices.SortFunc(result, func(a, b Credential) int {
		return strings.Compare(a.Origin+"\x00"+a.Header, b.Origin+"\x00"+b.Header)
	})
	for i := 1; i < len(result); i++ {
		a, b := result[i-1], result[i]
		if a.Origin == b.Origin && a.Header == b.Header && !a.Equal(b) {
			return nil, fmt.Errorf("conflicting credentials for %s header %s", a.Origin, a.Header)
		}
	}
	result = slices.CompactFunc(result, Credential.Equal)
	counts := map[string]int{}
	for _, c := range result {
		counts[c.Origin]++
		if counts[c.Origin] > 16 {
			return nil, fmt.Errorf("credential injection supports at most 16 headers per origin")
		}
	}
	return result, nil
}

func validateActorJWT(source *ActorJWT) error {
	if len(source.Audiences) < 1 || len(source.Audiences) > 16 || source.ExpirationSeconds < 300 || source.ExpirationSeconds > 3600 {
		return fmt.Errorf("actor token requires 1 to 16 audiences and a lifetime of 300 to 3600 seconds")
	}
	seen := make(map[string]bool)
	for _, audience := range source.Audiences {
		if audience == "" || utf8.RuneCountInString(audience) > 512 || audience == "kagent-runtime" || seen[audience] {
			return fmt.Errorf("invalid, duplicate, or reserved Actor token audience")
		}
		seen[audience] = true
	}
	return nil
}

// reservedTokenExchangeParameters are the RFC 8693 form fields that the
// structured TokenExchange fields already set.
var reservedTokenExchangeParameters = []string{
	"grant_type", "subject_token", "subject_token_type", "actor_token", "actor_token_type",
	"resource", "audience", "scope", "requested_token_type",
}

// canonicalTokenExchange copies and validates source. Audiences, resources and
// scopes are sets, so they are sorted; additional parameters keep their order.
func canonicalTokenExchange(source TokenExchange) (TokenExchange, error) {
	if !validTokenURL(source.TokenURL) {
		return TokenExchange{}, fmt.Errorf("token exchange requires an HTTPS token URL with a DNS hostname and without user information, a query or a fragment")
	}
	result := source
	result.Subject.Audiences = slices.Clone(source.Subject.Audiences)
	if err := validateActorJWT(&result.Subject); err != nil {
		return TokenExchange{}, err
	}
	slices.Sort(result.Subject.Audiences)
	for name, values := range map[string]*[]string{"audiences": &result.Audiences, "resources": &result.Resources, "scopes": &result.Scopes} {
		*values = slices.Clone(*values)
		slices.Sort(*values)
		if len(*values) > 16 || slices.Contains(*values, "") || len(slices.Compact(slices.Clone(*values))) != len(*values) {
			return TokenExchange{}, fmt.Errorf("token exchange %s require at most 16 distinct, nonempty values", name)
		}
	}
	for _, resource := range result.Resources {
		if !validResourceURI(resource) {
			return TokenExchange{}, fmt.Errorf("token exchange resource %q must be an absolute URI without a fragment", resource)
		}
	}
	if len(source.AdditionalParameters) > 16 {
		return TokenExchange{}, fmt.Errorf("token exchange supports at most 16 additional parameters")
	}
	result.AdditionalParameters = slices.Clone(source.AdditionalParameters)
	for _, parameter := range result.AdditionalParameters {
		if parameter.Name == "" || parameter.Value == "" || slices.Contains(reservedTokenExchangeParameters, parameter.Name) {
			return TokenExchange{}, fmt.Errorf("token exchange additional parameter %q is empty or set by its own field", parameter.Name)
		}
	}
	return result, nil
}

// validTokenURL mirrors Substrate's token_url check: Substrate rejects a whole
// policy over a URL it cannot use, so kagent must not compile one.
func validTokenURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || len(raw) > 2048 || u.Scheme != "https" || u.Opaque != "" || u.User != nil || u.ForceQuery || u.RawQuery != "" || strings.Contains(raw, "#") {
		return false
	}
	host := u.Hostname()
	if len(validation.IsDNS1123Subdomain(host)) != 0 || strings.Trim(host[strings.LastIndexByte(host, '.')+1:], "0123456789") == "" {
		return false
	}
	if u.Port() == "" {
		return true
	}
	port, err := strconv.ParseUint(u.Port(), 10, 16)
	return err == nil && port != 0
}

// validResourceURI mirrors Substrate's resource check: an absolute URI without
// a fragment or whitespace.
func validResourceURI(raw string) bool {
	if strings.ContainsAny(raw, "# \t\r\n") {
		return false
	}
	u, err := url.Parse(raw)
	return err == nil && u.Scheme != "" && (u.Host != "" || u.Path != "" || u.Opaque != "")
}

var providerCredentialPath = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*(/[A-Za-z0-9][A-Za-z0-9._-]*)*$`)

// ReservedCredentialProvider reports whether name belongs to a built-in
// provider. Policies and administrators cannot select these: k8s.io reads
// Secrets, and kagent.dev names serve kagent's own credentials.
func ReservedCredentialProvider(name string) bool {
	return name == "k8s.io" || name == "kagent.dev" || strings.HasSuffix(name, ".kagent.dev")
}

// ProviderCredentialURI is ate-secret://<provider>/<namespace>/<path> for an
// external credential provider. The namespace is the selecting policy's, so a
// provider can compare it with the calling Actor's identity. Path segments
// cannot be empty, "." or "..", which keeps the namespace segment fixed.
func ProviderCredentialURI(provider, namespace, path string) (string, error) {
	if len(validation.IsDNS1123Subdomain(provider)) != 0 {
		return "", fmt.Errorf("credential provider name must be a lowercase DNS name")
	}
	if ReservedCredentialProvider(provider) {
		return "", fmt.Errorf("credential provider name %q is reserved", provider)
	}
	if len(validation.IsDNS1123Label(namespace)) != 0 {
		return "", fmt.Errorf("invalid credential namespace %q", namespace)
	}
	if len(path) > 512 || !providerCredentialPath.MatchString(path) {
		return "", fmt.Errorf("credential provider path must be 1 to 512 characters of letters, digits, '.', '_' and '-' in segments separated by '/'")
	}
	uri := "ate-secret://" + provider + "/" + namespace + "/" + path
	if err := validCredentialURI(uri); err != nil {
		return "", err
	}
	return uri, nil
}

// validCredentialURI accepts ate-secret://<provider>/<path>. Provider names are
// lowercase DNS names without ports that are not IP addresses. k8s.io paths
// name one Secret key.
func validCredentialURI(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "ate-secret" || u.Opaque != "" {
		return fmt.Errorf("invalid credential URI")
	}
	if u.User != nil || u.ForceQuery || u.RawQuery != "" || strings.Contains(raw, "#") {
		return fmt.Errorf("credential URI cannot carry user information, a query or a fragment")
	}
	if u.Host != u.Hostname() || len(validation.IsDNS1123Subdomain(u.Host)) != 0 || net.ParseIP(u.Host) != nil {
		return fmt.Errorf("credential provider must be a lowercase DNS name without a port, not an IP address")
	}
	// Substrate requires at least two nonempty, unescaped path segments.
	parts := strings.Split(strings.TrimPrefix(u.Path, "/"), "/")
	if u.EscapedPath() != u.Path || !strings.HasPrefix(u.Path, "/") || len(parts) < 2 || slices.Contains(parts, "") {
		return fmt.Errorf("credential URI must have at least two nonempty path segments without percent encoding")
	}
	if u.Host != KubernetesSecretAuthority {
		return nil
	}
	if len(parts) != 4 || parts[0] != "default" {
		return fmt.Errorf("credential URI must identify the default locator, namespace, Secret and key")
	}
	namespace, secret, key := parts[1], parts[2], parts[3]
	if len(validation.IsDNS1123Label(namespace)) != 0 || len(validation.IsDNS1123Subdomain(secret)) != 0 || len(validation.IsConfigMapKey(key)) != 0 {
		return fmt.Errorf("credential URI must identify the default locator, namespace, Secret and key")
	}
	return nil
}

// validCredentialHeader excludes routing, framing, hop-by-hop and cookie headers.
func validCredentialHeader(header string) bool {
	if len(header) > 256 || !httpguts.ValidHeaderFieldName(header) {
		return false
	}
	switch strings.ToLower(header) {
	case "host", "connection", "content-length", "transfer-encoding", "te", "trailer", "upgrade", "keep-alive", "proxy-authorization", "proxy-authenticate", "cookie":
		return false
	}
	return true
}
