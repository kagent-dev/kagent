package substrate

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"slices"
	"strconv"
	"strings"

	ateapipb "go.ate.dev/substrate/api/ateapi/v1"
	"google.golang.org/protobuf/proto"

	"github.com/kagent-dev/kagent/go/api/bootstrap"
	"github.com/kagent-dev/kagent/go/core/internal/egress"
	"github.com/kagent-dev/kagent/go/core/pkg/egresspolicy"
)

// ActorEgressPolicy compiles HTTP(S) origins and TLS passthrough grants into an
// actor's default allowlist.
// Credential bindings are already canonicalized by the store.
//
// Every destination on the control plane's host gets the Actor JWT, whatever
// its scheme or port. A revision lists the control-plane URL it was built
// with, so its Sessions keep authenticating after that URL moves to another
// listener of the same Service, or between the Service's .svc name and its
// clusterDomain name.
func ActorEgressPolicy(atespace string, destinations []string, credentials []egress.Credential, controlPlaneURL, clusterDomain string) (*ateapipb.EgressPolicy, error) {
	access, err := egress.CanonicalAccess(destinations, credentials, nil)
	if err != nil {
		return nil, err
	}
	onControlPlane, err := controlPlaneHostMatcher(controlPlaneURL, clusterDomain)
	if err != nil {
		return nil, err
	}
	return originEgressPolicy(atespace, access, onControlPlane)
}

// controlPlaneHostMatcher reports whether an origin is on the control plane's
// host. <service>.<namespace>.svc and its clusterDomain name are one host.
func controlPlaneHostMatcher(controlPlaneURL, clusterDomain string) (func(origin string) bool, error) {
	u, err := egress.ParseOrigin(controlPlaneURL)
	if err != nil {
		return nil, fmt.Errorf("invalid runtime control-plane origin: %w", err)
	}
	suffix := ".svc." + strings.ToLower(strings.Trim(clusterDomain, "."))
	serviceHost := func(host string) string {
		if short, qualified := strings.CutSuffix(host, suffix); qualified && suffix != ".svc." {
			return short + ".svc"
		}
		return host
	}
	controlPlaneHost := serviceHost(u.Hostname())
	return func(origin string) bool {
		target, err := egress.ParseOrigin(origin)
		return err == nil && serviceHost(target.Hostname()) == controlPlaneHost
	}, nil
}

// goldenEgressPolicy has no Session identity or live runtime grants.
func goldenEgressPolicy(atespace string, access egress.Access) (*ateapipb.EgressPolicyTemplate, error) {
	canonical, err := egress.CanonicalAccess(access.Destinations, access.Credentials, nil)
	if err != nil {
		return nil, err
	}
	policy, err := originEgressPolicy(atespace, canonical, func(string) bool { return false })
	if err != nil {
		return nil, err
	}
	return &ateapipb.EgressPolicyTemplate{Rules: policy.Rules}, nil
}

// originEgressPolicy adds the runtime Actor JWT to each destination that
// onControlPlane accepts.
func originEgressPolicy(atespace string, access egress.Access, onControlPlane func(origin string) bool) (*ateapipb.EgressPolicy, error) {
	effects := map[string]*ateapipb.HttpRuleEffects{}
	for _, binding := range access.Credentials {
		if binding.Header == "authorization" && onControlPlane(binding.Origin) {
			return nil, fmt.Errorf("runtime authorization header is reserved for Actor JWTs")
		}
		if effects[binding.Origin] == nil {
			effects[binding.Origin] = &ateapipb.HttpRuleEffects{}
		}
		header := &ateapipb.CredentialHeader{Header: binding.Header, Prefix: binding.Prefix, CredentialUri: binding.URI}
		if token := binding.ActorJWT; token != nil {
			header.ActorJwt = &ateapipb.ActorJwtSource{Audiences: slices.Clone(token.Audiences), ExpirationSeconds: token.ExpirationSeconds}
		}
		if exchange := binding.TokenExchange; exchange != nil {
			header.TokenExchange = tokenExchangeSource(exchange)
		}
		effects[binding.Origin].ReplaceHeaders = append(effects[binding.Origin].ReplaceHeaders, header)
	}
	policy := &ateapipb.EgressPolicy{Metadata: &ateapipb.ResourceMetadata{Atespace: atespace, Name: "default"}}
	for _, origin := range access.Destinations {
		if onControlPlane(origin) {
			if effects[origin] == nil {
				effects[origin] = &ateapipb.HttpRuleEffects{}
			}
			effects[origin].ReplaceHeaders = append(effects[origin].ReplaceHeaders, &ateapipb.CredentialHeader{
				Header: "authorization", Prefix: "Bearer ",
				ActorJwt: &ateapipb.ActorJwtSource{Audiences: []string{RuntimeJWTAudience}, ExpirationSeconds: 300},
			})
		}
		target, _ := egress.ParseDestination(origin) // validated by CanonicalAccess
		port, _ := strconv.ParseInt(target.Port(), 10, 32)
		ports := &ateapipb.Ports{Numbers: []int32{int32(port)}}
		// One rule per origin: exact matches win over wildcard rules, keeping
		// credentials on their exact origin even when a wildcard also grants access.
		switch target.Scheme {
		case egress.TLSPassthroughScheme:
			// The gateway forwards the connection undecrypted, so the rule has no effects.
			policy.Rules = append(policy.Rules, &ateapipb.EgressRule{TlsPassthrough: &ateapipb.TlsPassthroughRule{Hostnames: []string{target.Hostname()}, Ports: ports}})
		case "https":
			policy.Rules = append(policy.Rules, &ateapipb.EgressRule{Https: &ateapipb.HttpsRule{Hostnames: []string{target.Hostname()}, Ports: ports, Effects: effects[origin]}})
		default:
			policy.Rules = append(policy.Rules, &ateapipb.EgressRule{Http: &ateapipb.HttpRule{Hostnames: []string{target.Hostname()}, Ports: ports, Effects: effects[origin]}})
		}
	}
	return policy, nil
}

func tokenExchangeSource(exchange *egress.TokenExchange) *ateapipb.TokenExchangeSource {
	source := &ateapipb.TokenExchangeSource{
		TokenUrl:           exchange.TokenURL,
		SubjectActorJwt:    &ateapipb.ActorJwtSource{Audiences: slices.Clone(exchange.Subject.Audiences), ExpirationSeconds: exchange.Subject.ExpirationSeconds},
		Resources:          slices.Clone(exchange.Resources),
		Audiences:          slices.Clone(exchange.Audiences),
		Scopes:             slices.Clone(exchange.Scopes),
		RequestedTokenType: exchange.RequestedTokenType,
	}
	for _, parameter := range exchange.AdditionalParameters {
		source.AdditionalParameters = append(source.AdditionalParameters, &ateapipb.FormEntry{Key: parameter.Name, Value: parameter.Value})
	}
	return source
}

// defaultEgressPolicyCompiler adds the allowlist, Secret credentials, and Actor JWTs. It runs first.
type defaultEgressPolicyCompiler struct {
	access          egress.Access
	controlPlaneURL string
	clusterDomain   string
}

func (c defaultEgressPolicyCompiler) Compile(_ context.Context, input egresspolicy.Input, policy *ateapipb.EgressPolicy) error {
	base, err := ActorEgressPolicy(input.Atespace, c.access.Destinations, c.access.Credentials, c.controlPlaneURL, c.clusterDomain)
	if err != nil {
		return err
	}
	policy.Rules = append(policy.Rules, base.Rules...)
	return nil
}

// compileActorEgressPolicy runs the built-in compiler, then each extension.
// Extensions may change anything; the result must still validate, and with
// any extension every tokenPassthrough target must end bound.
func compileActorEgressPolicy(ctx context.Context, atespace string, access egress.Access, controlPlaneURL, clusterDomain string, compilers []egresspolicy.Compiler) (*ateapipb.EgressPolicy, error) {
	policy := &ateapipb.EgressPolicy{Metadata: &ateapipb.ResourceMetadata{Atespace: atespace, Name: "default"}}
	chain := append([]egresspolicy.Compiler{defaultEgressPolicyCompiler{access: access, controlPlaneURL: controlPlaneURL, clusterDomain: clusterDomain}}, compilers...)
	for _, compiler := range chain {
		input := egresspolicy.Input{Atespace: atespace, GatewayTargets: slices.Clone(access.TokenPassthroughTargets)}
		if err := compiler.Compile(ctx, input, policy); err != nil {
			return nil, fmt.Errorf("compile egress policy with %T: %w", compiler, err)
		}
	}
	headers, err := policyHeaders(policy)
	if err != nil {
		return nil, err
	}
	var bindings []egress.Credential
	for key, header := range headers {
		// Substrate validates gateway-minted sources; only Secret references
		// need kagent's own URI checks.
		if header.GetActorJwt() != nil || header.GetTokenExchange() != nil {
			continue
		}
		origin, _, _ := strings.Cut(key, "\x00")
		bindings = append(bindings, egress.Credential{Origin: origin, Header: header.GetHeader(), Prefix: header.GetPrefix(), URI: header.GetCredentialUri()})
	}
	if _, err := egress.CanonicalCredentials(bindings); err != nil {
		return nil, err
	}
	for _, target := range access.TokenPassthroughTargets {
		if len(compilers) != 0 && headers[target.Origin+"\x00"+target.Header] == nil {
			return nil, fmt.Errorf("gateway target %s header %s has no credential", target.Origin, target.Header)
		}
	}
	// Only the control-plane URLs the revision lists: the current URL alone
	// must not open the control plane to a revision that never named it.
	onControlPlane, err := controlPlaneHostMatcher(controlPlaneURL, clusterDomain)
	if err != nil {
		return nil, err
	}
	for _, origin := range access.Destinations {
		if !onControlPlane(origin) {
			continue
		}
		policy.Rules, err = withControlPlaneAlias(policy.Rules, origin, clusterDomain)
		if err != nil {
			return nil, err
		}
	}
	return policy, nil
}

// controlPlaneAlias returns <service>.<namespace>.svc.<clusterDomain> for a
// control plane addressed as <service>.<namespace>.svc, and "" for any other.
//
// Cluster DNS answers only the full name, and an actor reaches the short one by
// search-domain expansion. The sandbox DNS relay denies every name the egress
// policy does not list, so the policy must list the full name too.
func controlPlaneAlias(controlPlaneURL, clusterDomain string) string {
	clusterDomain = strings.ToLower(strings.Trim(clusterDomain, "."))
	u, err := egress.ParseOrigin(controlPlaneURL)
	if err != nil || clusterDomain == "" {
		return ""
	}
	host := u.Hostname()
	if !strings.HasSuffix(host, ".svc") || strings.HasPrefix(host, "*") {
		return ""
	}
	return host + "." + clusterDomain
}

// withControlPlaneAlias appends a copy of the rule for a control plane
// addressed as <service>.<namespace>.svc that names its cluster-domain name.
//
// The copy exists so the name resolves, and it keeps the rule's effects so
// neither name reaches the control plane without the Actor JWT. Nothing is
// added when the policy has no rule for the URL or already names the alias.
func withControlPlaneAlias(rules []*ateapipb.EgressRule, controlPlaneURL, clusterDomain string) ([]*ateapipb.EgressRule, error) {
	alias := controlPlaneAlias(controlPlaneURL, clusterDomain)
	if alias == "" {
		return rules, nil
	}
	u, err := egress.ParseOrigin(controlPlaneURL)
	if err != nil {
		return nil, fmt.Errorf("invalid control-plane origin: %w", err)
	}
	port, err := strconv.ParseInt(u.Port(), 10, 32)
	if err != nil {
		return nil, fmt.Errorf("invalid control-plane port: %w", err)
	}
	var source *ateapipb.EgressRule
	for _, rule := range rules {
		if slices.Contains(slices.Concat(rule.GetHttp().GetHostnames(), rule.GetHttps().GetHostnames(), rule.GetTlsPassthrough().GetHostnames()), alias) {
			return rules, nil
		}
		hostnames, ports := rule.GetHttp().GetHostnames(), rule.GetHttp().GetPorts()
		if u.Scheme == "https" {
			hostnames, ports = rule.GetHttps().GetHostnames(), rule.GetHttps().GetPorts()
		}
		if source == nil && slices.Contains(hostnames, u.Hostname()) && slices.Contains(ports.GetNumbers(), int32(port)) {
			source = rule
		}
	}
	if source == nil {
		return rules, nil
	}
	if len(rules) >= maxEgressRules {
		return nil, fmt.Errorf("egress policy exceeds %d rules with the control-plane cluster-domain name", maxEgressRules)
	}
	aliased := proto.CloneOf(source)
	if u.Scheme == "https" {
		aliased.Https.Hostnames = []string{alias}
	} else {
		aliased.Http.Hostnames = []string{alias}
	}
	return append(slices.Clone(rules), aliased), nil
}

// maxEgressRules is Substrate's limit on rules in one egress policy.
const maxEgressRules = 256

// policyHeaders returns credential headers keyed by origin and lowercase header.
func policyHeaders(policy *ateapipb.EgressPolicy) (map[string]*ateapipb.CredentialHeader, error) {
	headers := map[string]*ateapipb.CredentialHeader{}
	for _, rule := range policy.GetRules() {
		scheme, hostnames, ports, effects := "https", rule.GetHttps().GetHostnames(), rule.GetHttps().GetPorts(), rule.GetHttps().GetEffects()
		if rule.GetHttp() != nil {
			scheme, hostnames, ports, effects = "http", rule.GetHttp().GetHostnames(), rule.GetHttp().GetPorts(), rule.GetHttp().GetEffects()
		}
		if len(effects.GetReplaceHeaders()) == 0 {
			continue
		}
		if len(hostnames) != 1 || len(ports.GetNumbers()) != 1 {
			return nil, fmt.Errorf("credential headers require a rule with one hostname and port")
		}
		u := url.URL{Scheme: scheme, Host: net.JoinHostPort(hostnames[0], strconv.Itoa(int(ports.GetNumbers()[0])))}
		origin := egress.Origin(&u)
		for _, header := range effects.GetReplaceHeaders() {
			key := origin + "\x00" + strings.ToLower(header.GetHeader())
			if headers[key] != nil {
				return nil, fmt.Errorf("duplicate credential header %s on %s", header.GetHeader(), origin)
			}
			headers[key] = header
		}
	}
	return headers, nil
}

// bootstrapEgressPolicy combines the bootstrap binding with preparation-only
// access. Runtime grants and invoking-user credentials do not enter a golden.
func bootstrapEgressPolicy(atespace, controlPlaneURL, clusterDomain string, preparation *egress.Access) (*ateapipb.EgressPolicyTemplate, error) {
	u, err := egress.ParseOrigin(controlPlaneURL)
	if err != nil {
		return nil, fmt.Errorf("invalid bootstrap control-plane origin: %w", err)
	}
	access := egress.Access{
		Destinations: []string{u.String()},
		Credentials: []egress.Credential{{
			Origin: u.String(), Header: "authorization", Prefix: "Bearer ",
			ActorJWT: &egress.ActorJWT{Audiences: []string{bootstrap.Audience}, ExpirationSeconds: 300},
		}},
	}
	if preparation != nil {
		access, err = egress.MergeAccess(access, *preparation)
		if err != nil {
			return nil, fmt.Errorf("combine bootstrap and preparation access: %w", err)
		}
	}
	policy, err := goldenEgressPolicy(atespace, access)
	if err != nil {
		return nil, err
	}
	policy.Rules, err = withControlPlaneAlias(policy.Rules, controlPlaneURL, clusterDomain)
	if err != nil {
		return nil, err
	}
	return policy, nil
}
