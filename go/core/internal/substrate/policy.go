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

	"github.com/kagent-dev/kagent/go/api/bootstrap"
	"github.com/kagent-dev/kagent/go/core/internal/egress"
	"github.com/kagent-dev/kagent/go/core/pkg/egresspolicy"
)

// ActorEgressPolicy compiles HTTP(S) origins into an actor's default allowlist.
// Credential bindings are already canonicalized by the store.
func ActorEgressPolicy(atespace string, destinations []string, credentials []egress.Credential, controlPlaneURL string) (*ateapipb.EgressPolicy, error) {
	access, err := egress.CanonicalAccess(destinations, credentials, nil)
	if err != nil {
		return nil, err
	}
	u, err := egress.ParseOrigin(controlPlaneURL)
	if err != nil {
		return nil, fmt.Errorf("invalid runtime control-plane origin: %w", err)
	}
	runtimeOrigin := u.String()
	return originEgressPolicy(atespace, access, runtimeOrigin)
}

// goldenEgressPolicy has no Session identity or live runtime grants.
func goldenEgressPolicy(atespace string, access egress.Access) (*ateapipb.EgressPolicyTemplate, error) {
	canonical, err := egress.CanonicalAccess(access.Destinations, access.Credentials, nil)
	if err != nil {
		return nil, err
	}
	policy, err := originEgressPolicy(atespace, canonical, "")
	if err != nil {
		return nil, err
	}
	return &ateapipb.EgressPolicyTemplate{Rules: policy.Rules}, nil
}

func originEgressPolicy(atespace string, access egress.Access, runtimeOrigin string) (*ateapipb.EgressPolicy, error) {
	effects := map[string]*ateapipb.HttpRuleEffects{}
	for _, binding := range access.Credentials {
		if binding.Origin == runtimeOrigin && binding.Header == "authorization" {
			return nil, fmt.Errorf("runtime authorization header is reserved for Actor JWTs")
		}
		if effects[binding.Origin] == nil {
			effects[binding.Origin] = &ateapipb.HttpRuleEffects{}
		}
		header := &ateapipb.CredentialHeader{Header: binding.Header, Prefix: binding.Prefix, CredentialUri: binding.URI}
		if token := binding.ActorJWT; token != nil {
			header.ActorJwt = &ateapipb.ActorJwtSource{Audiences: slices.Clone(token.Audiences), ExpirationSeconds: token.ExpirationSeconds}
		}
		effects[binding.Origin].ReplaceHeaders = append(effects[binding.Origin].ReplaceHeaders, header)
	}
	policy := &ateapipb.EgressPolicy{Metadata: &ateapipb.ResourceMetadata{Atespace: atespace, Name: "default"}}
	for _, origin := range access.Destinations {
		if origin == runtimeOrigin {
			if effects[origin] == nil {
				effects[origin] = &ateapipb.HttpRuleEffects{}
			}
			effects[origin].ReplaceHeaders = append(effects[origin].ReplaceHeaders, &ateapipb.CredentialHeader{
				Header: "authorization", Prefix: "Bearer ",
				ActorJwt: &ateapipb.ActorJwtSource{Audiences: []string{RuntimeJWTAudience}, ExpirationSeconds: 300},
			})
		}
		target, _ := egress.ParseOrigin(origin) // validated by CanonicalAccess
		port, _ := strconv.ParseInt(target.Port(), 10, 32)
		ports := &ateapipb.Ports{Numbers: []int32{int32(port)}}
		// One rule per origin: exact matches win over wildcard rules, keeping
		// credentials on their exact origin even when a wildcard also grants access.
		if target.Scheme == "https" {
			policy.Rules = append(policy.Rules, &ateapipb.EgressRule{Https: &ateapipb.HttpsRule{Hostnames: []string{target.Hostname()}, Ports: ports, Effects: effects[origin]}})
		} else {
			policy.Rules = append(policy.Rules, &ateapipb.EgressRule{Http: &ateapipb.HttpRule{Hostnames: []string{target.Hostname()}, Ports: ports, Effects: effects[origin]}})
		}
	}
	return policy, nil
}

// defaultEgressPolicyCompiler adds the allowlist, Secret credentials, and Actor JWTs. It runs first.
type defaultEgressPolicyCompiler struct {
	access          egress.Access
	controlPlaneURL string
}

func (c defaultEgressPolicyCompiler) Compile(_ context.Context, input egresspolicy.Input, policy *ateapipb.EgressPolicy) error {
	base, err := ActorEgressPolicy(input.Atespace, c.access.Destinations, c.access.Credentials, c.controlPlaneURL)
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
	chain := append([]egresspolicy.Compiler{defaultEgressPolicyCompiler{access: access, controlPlaneURL: controlPlaneURL}}, compilers...)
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
		if header.GetActorJwt() != nil {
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
	policy.Rules = withClusterServiceAliases(policy.Rules, clusterDomain)
	return policy, nil
}

// withClusterServiceAliases appends a rule for <service>.<namespace>.svc.<clusterDomain>
// beside each rule that names <service>.<namespace>.svc.
//
// Cluster DNS answers only the full name, and an actor reaches it by search-domain
// expansion. The sandbox DNS relay denies every query name the policy does not
// list, so without the alias the expansion is denied and the short name never
// resolves. The alias is a separate rule without effects: a credential rule
// names one hostname, and the actor still connects with the short name.
func withClusterServiceAliases(rules []*ateapipb.EgressRule, clusterDomain string) []*ateapipb.EgressRule {
	clusterDomain = strings.Trim(clusterDomain, ".")
	if clusterDomain == "" {
		return rules
	}
	type destination struct {
		scheme, hostname string
		port             int32
	}
	destinations := func(rule *ateapipb.EgressRule) (string, []string, []int32) {
		switch {
		case rule.GetHttp() != nil:
			return "http", rule.GetHttp().GetHostnames(), rule.GetHttp().GetPorts().GetNumbers()
		case rule.GetHttps() != nil:
			return "https", rule.GetHttps().GetHostnames(), rule.GetHttps().GetPorts().GetNumbers()
		}
		return "", nil, nil
	}
	listed := map[destination]bool{}
	for _, rule := range rules {
		scheme, hostnames, ports := destinations(rule)
		for _, hostname := range hostnames {
			for _, port := range ports {
				listed[destination{scheme, hostname, port}] = true
			}
		}
	}
	out := slices.Clone(rules)
	for _, rule := range rules {
		scheme, hostnames, ports := destinations(rule)
		for _, hostname := range hostnames {
			if !strings.HasSuffix(hostname, ".svc") || strings.HasPrefix(hostname, "*") {
				continue
			}
			alias := hostname + "." + clusterDomain
			for _, port := range ports {
				if listed[destination{scheme, alias, port}] {
					continue
				}
				listed[destination{scheme, alias, port}] = true
				numbers := &ateapipb.Ports{Numbers: []int32{port}}
				if scheme == "https" {
					out = append(out, &ateapipb.EgressRule{Https: &ateapipb.HttpsRule{Hostnames: []string{alias}, Ports: numbers}})
				} else {
					out = append(out, &ateapipb.EgressRule{Http: &ateapipb.HttpRule{Hostnames: []string{alias}, Ports: numbers}})
				}
			}
		}
	}
	return out
}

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
	policy.Rules = withClusterServiceAliases(policy.Rules, clusterDomain)
	return policy, nil
}
