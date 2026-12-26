package substrate

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"
	ateapipb "go.ate.dev/substrate/api/ateapi/v1"

	"github.com/kagent-dev/kagent/go/core/internal/egress"
	"github.com/kagent-dev/kagent/go/core/pkg/egresspolicy"
)

const testControlPlaneURL = "http://kagent-controller.kagent.svc:8083"

func TestActorPolicyRequiresControlPlaneOrigin(t *testing.T) {
	for _, test := range []struct {
		name string
		url  string
	}{
		{"missing", ""},
		{"invalid", "kagent-controller.kagent.svc:8083"},
	} {
		t.Run(test.name, func(t *testing.T) {
			policy, err := ActorEgressPolicy("team", nil, nil, test.url, "")
			require.ErrorContains(t, err, "invalid runtime control-plane origin")
			require.Nil(t, policy)
		})
	}
}

func TestActorPolicyKeepsCredentialsOnExactOrigin(t *testing.T) {
	policy, err := ActorEgressPolicy("team", []string{"https://*.example.com", "https://api.example.com:443", "https://api.example.com:8443", "http://api.example.com"}, []egress.Credential{
		{Origin: "https://api.example.com", Header: "authorization", Prefix: "Bearer ", URI: "ate-secret://k8s.io/default/team/auth/token"},
		{Origin: "https://api.example.com:8443", Header: "x-api-key", URI: "ate-secret://k8s.io/default/team/other/key"},
	}, testControlPlaneURL, "")
	require.NoError(t, err)
	require.Len(t, policy.Rules, 4)
	require.Empty(t, policy.Rules[0].GetHttp().GetEffects().GetReplaceHeaders())
	require.Equal(t, []string{"*.example.com"}, policy.Rules[1].GetHttps().GetHostnames())
	require.Empty(t, policy.Rules[1].GetHttps().GetEffects().GetReplaceHeaders())
	for i, header := range []string{"authorization", "x-api-key"} {
		rule := policy.Rules[i+2].GetHttps()
		require.Equal(t, []string{"api.example.com"}, rule.GetHostnames())
		require.Len(t, rule.GetEffects().GetReplaceHeaders(), 1)
		require.Equal(t, header, rule.GetEffects().GetReplaceHeaders()[0].Header)
	}
	require.Equal(t, []int32{443}, policy.Rules[2].GetHttps().GetPorts().GetNumbers())
	require.Equal(t, []int32{8443}, policy.Rules[3].GetHttps().GetPorts().GetNumbers())
}

type compilerFunc func(context.Context, egresspolicy.Input, *ateapipb.EgressPolicy) error

func (f compilerFunc) Compile(ctx context.Context, input egresspolicy.Input, policy *ateapipb.EgressPolicy) error {
	return f(ctx, input, policy)
}

func TestCompileActorEgressPolicyExtensions(t *testing.T) {
	secret := egress.Credential{Origin: "https://other.example.com:443", Header: "x-api-key", URI: "ate-secret://k8s.io/default/team/auth/token"}
	target := egresspolicy.GatewayTarget{Origin: "https://api.example.com:443", Header: "authorization", Prefix: "Bearer "}
	access := egress.Access{Destinations: []string{"https://api.example.com:443", "https://other.example.com:443"}, Credentials: []egress.Credential{secret}, TokenPassthroughTargets: []egresspolicy.GatewayTarget{target}}
	addHeader := func(host, header, prefix, uri string) compilerFunc {
		return func(_ context.Context, _ egresspolicy.Input, policy *ateapipb.EgressPolicy) error {
			for _, rule := range policy.GetRules() {
				if https := rule.GetHttps(); https != nil && https.GetHostnames()[0] == host {
					if https.Effects == nil {
						https.Effects = &ateapipb.HttpRuleEffects{}
					}
					https.Effects.ReplaceHeaders = append(https.Effects.ReplaceHeaders, &ateapipb.CredentialHeader{Header: header, Prefix: prefix, CredentialUri: uri})
				}
			}
			return nil
		}
	}
	const callerURI = "ate-secret://caller-token.example/v1/https/api.example.com:443"
	bind := addHeader("api.example.com", "Authorization", "Bearer ", callerURI)
	for _, test := range []struct {
		name      string
		compilers []egresspolicy.Compiler
		wantErr   string
	}{
		{name: "binds the target", compilers: []egresspolicy.Compiler{bind}},
		{name: "extensions run after the built-in policy with their own input", compilers: []egresspolicy.Compiler{
			compilerFunc(func(_ context.Context, input egresspolicy.Input, policy *ateapipb.EgressPolicy) error {
				input.GatewayTargets[0].Header = "changed"
				if policy.GetMetadata().GetAtespace() != "team" || len(policy.GetRules()) != 2 {
					return errors.New("built-in policy missing")
				}
				return nil
			}),
			compilerFunc(func(ctx context.Context, input egresspolicy.Input, policy *ateapipb.EgressPolicy) error {
				if input.GatewayTargets[0] != target {
					return errors.New("input shared between compilers")
				}
				return bind(ctx, input, policy)
			}),
		}},
		{name: "unbound target", compilers: []egresspolicy.Compiler{compilerFunc(func(context.Context, egresspolicy.Input, *ateapipb.EgressPolicy) error { return nil })}, wantErr: "has no credential"},
		{name: "compiler error", compilers: []egresspolicy.Compiler{compilerFunc(func(context.Context, egresspolicy.Input, *ateapipb.EgressPolicy) error {
			return errors.New("denied")
		})}, wantErr: "denied"},
		{name: "invalid URI", compilers: []egresspolicy.Compiler{addHeader("api.example.com", "authorization", "Bearer ", "https://caller-token.example/token")}, wantErr: "credential"},
		{name: "rebinding the target", compilers: []egresspolicy.Compiler{bind, bind}, wantErr: "duplicate credential header"},
		{name: "extensions may change earlier output", compilers: []egresspolicy.Compiler{bind, compilerFunc(func(_ context.Context, _ egresspolicy.Input, policy *ateapipb.EgressPolicy) error {
			policy.GetRules()[1].GetHttps().GetEffects().GetReplaceHeaders()[0] = &ateapipb.CredentialHeader{Header: "x-api-key", ActorJwt: &ateapipb.ActorJwtSource{}}
			policy.Rules = append(policy.Rules, &ateapipb.EgressRule{Https: &ateapipb.HttpsRule{Hostnames: []string{"*"}}})
			return nil
		})}},
	} {
		t.Run(test.name, func(t *testing.T) {
			policy, err := compileActorEgressPolicy(t.Context(), "team", access, testControlPlaneURL, "", test.compilers)
			if test.wantErr != "" {
				require.ErrorContains(t, err, test.wantErr)
				require.Nil(t, policy)
				return
			}
			require.NoError(t, err)
			require.Equal(t, callerURI, policy.GetRules()[0].GetHttps().GetEffects().GetReplaceHeaders()[0].GetCredentialUri())
		})
	}
}

func TestCompileActorEgressPolicyWithoutExtensionsLeavesTargetsUnbound(t *testing.T) {
	target := egresspolicy.GatewayTarget{Origin: "https://api.example.com:443", Header: "authorization", Prefix: "Bearer "}
	policy, err := compileActorEgressPolicy(t.Context(), "team", egress.Access{Destinations: []string{target.Origin}, TokenPassthroughTargets: []egresspolicy.GatewayTarget{target}}, testControlPlaneURL, "", nil)
	require.NoError(t, err, "runtimes forward the caller token without an extension")
	require.Empty(t, policy.GetRules()[0].GetHttps().GetEffects().GetReplaceHeaders())
}

func TestActorPolicyInjectsRuntimeJWTOnlyAtControlPlane(t *testing.T) {
	const controlPlane = testControlPlaneURL
	policy, err := ActorEgressPolicy("team", []string{controlPlane, "https://models.example"}, nil, "http://KAGENT-CONTROLLER.kagent.svc.:8083", "")
	require.NoError(t, err)
	headers := policy.Rules[0].GetHttp().GetEffects().GetReplaceHeaders()
	require.Len(t, headers, 1)
	require.Equal(t, "authorization", headers[0].Header)
	require.Equal(t, "Bearer ", headers[0].Prefix)
	require.Empty(t, headers[0].CredentialUri)
	require.Equal(t, []string{RuntimeJWTAudience}, headers[0].ActorJwt.Audiences)
	require.EqualValues(t, 300, headers[0].ActorJwt.ExpirationSeconds)
	require.Empty(t, policy.Rules[1].GetHttps().GetEffects().GetReplaceHeaders())
	policy, err = ActorEgressPolicy("team", nil, nil, controlPlane, "")
	require.NoError(t, err)
	require.Empty(t, policy.Rules, "runtime authentication must not grant sandbox network access")
	_, err = ActorEgressPolicy("team", []string{controlPlane}, []egress.Credential{
		{Origin: controlPlane, Header: "Authorization", URI: "ate-secret://k8s.io/default/team/auth/token"},
	}, controlPlane, "")
	require.Error(t, err, "a credential binding must not override runtime identity")
}

func TestActorJWTHeaderUsesGatewayMinting(t *testing.T) {
	for _, origin := range []string{"http://mcp.example.com:80", "https://mcp.example.com:443"} {
		t.Run(origin, func(t *testing.T) {
			credential := egress.Credential{Origin: origin, Header: "Authorization", Prefix: "Bearer ", ActorJWT: &egress.ActorJWT{Audiences: []string{"mcp"}, ExpirationSeconds: 900}}
			policy, err := ActorEgressPolicy("team", []string{testControlPlaneURL, origin}, []egress.Credential{credential}, testControlPlaneURL, "")
			require.NoError(t, err)
			headers, err := policyHeaders(policy)
			require.NoError(t, err)
			outbound := headers[origin+"\x00authorization"]
			require.NotNil(t, outbound)
			require.Equal(t, []string{"mcp"}, outbound.ActorJwt.Audiences)
			require.EqualValues(t, 900, outbound.ActorJwt.ExpirationSeconds)
			require.Empty(t, outbound.CredentialUri)
			require.Equal(t, "Bearer ", outbound.Prefix)
			internal := headers[testControlPlaneURL+"\x00authorization"]
			require.Equal(t, []string{RuntimeJWTAudience}, internal.ActorJwt.Audiences)
		})
	}
}

func TestGoldenPolicyComposesBootstrapAndGit(t *testing.T) {
	t.Run("Given private Git access, when compiling golden policy, assert that bootstrap and Git keep distinct credentials", func(t *testing.T) {
		access := egress.Access{Destinations: []string{"https://git.example"}, Credentials: []egress.Credential{{Origin: "https://git.example", Header: "Authorization", URI: "ate-secret://k8s.io/default/team/git/header"}}}
		policy, err := bootstrapEgressPolicy("team", "https://controller.example", "", &access)
		require.NoError(t, err)
		require.Len(t, policy.Rules, 2)
		headers, err := policyHeaders(&ateapipb.EgressPolicy{Rules: policy.Rules})
		require.NoError(t, err)
		bootstrap := headers["https://controller.example:443\x00authorization"]
		require.Equal(t, []string{"kagent-bootstrap"}, bootstrap.GetActorJwt().GetAudiences())
		require.Empty(t, bootstrap.GetCredentialUri())
		git := headers["https://git.example:443\x00authorization"]
		require.Equal(t, access.Credentials[0].URI, git.GetCredentialUri())
		require.Nil(t, git.GetActorJwt())
	})
	t.Run("Given Git on the bootstrap origin, when compiling its Authorization grant, assert that the conflict is rejected", func(t *testing.T) {
		access := egress.Access{Destinations: []string{"https://CONTROLLER.example:443"}, Credentials: []egress.Credential{{Origin: "https://controller.example", Header: "Authorization", URI: "ate-secret://k8s.io/default/team/git/header"}}}
		_, err := bootstrapEgressPolicy("team", "https://controller.example", "", &access)
		require.ErrorContains(t, err, "conflicting")
	})
	t.Run("Given duplicate bootstrap access without credentials, when composing policy, assert that one rule retains bootstrap authority", func(t *testing.T) {
		policy, err := bootstrapEgressPolicy("team", "https://controller.example", "", &egress.Access{Destinations: []string{"https://CONTROLLER.example:443"}})
		require.NoError(t, err)
		require.Len(t, policy.Rules, 1)
		require.Equal(t, []string{"kagent-bootstrap"}, policy.Rules[0].GetHttps().GetEffects().GetReplaceHeaders()[0].GetActorJwt().GetAudiences())
	})
}

func TestControlPlaneAliasRule(t *testing.T) {
	const shortName, fullName = "kagent-controller.kagent.svc", "kagent-controller.kagent.svc.cluster.local"
	const controlPlane = "https://" + shortName + ":8443"
	hostnames := func(rules []*ateapipb.EgressRule) (https, http []string) {
		for _, rule := range rules {
			https = append(https, rule.GetHttps().GetHostnames()...)
			http = append(http, rule.GetHttp().GetHostnames()...)
		}
		return https, http
	}

	t.Run("Given a control plane named by its .svc name, when the actor policy is compiled, assert that the cluster-domain name carries the same Actor JWT", func(t *testing.T) {
		policy, err := compileActorEgressPolicy(t.Context(), "team", egress.Access{Destinations: []string{controlPlane}}, controlPlane, "cluster.local", nil)
		require.NoError(t, err)
		require.Len(t, policy.GetRules(), 2)
		require.Equal(t, []string{shortName}, policy.GetRules()[0].GetHttps().GetHostnames())
		require.Len(t, policy.GetRules()[0].GetHttps().GetEffects().GetReplaceHeaders(), 1)
		alias := policy.GetRules()[1].GetHttps()
		require.Equal(t, []string{fullName}, alias.GetHostnames())
		require.Equal(t, []int32{8443}, alias.GetPorts().GetNumbers())
		require.Len(t, alias.GetEffects().GetReplaceHeaders(), 1, "neither name may reach the control plane without the Actor JWT")
		require.Equal(t, []string{RuntimeJWTAudience}, alias.GetEffects().GetReplaceHeaders()[0].GetActorJwt().GetAudiences())
	})

	for _, scenario := range []struct {
		name         string
		destinations []string
		expected     []string
	}{
		{name: "Given a revision with no destinations, when the actor policy is compiled, assert that it allows nothing"},
		{name: "Given a revision that lists only another destination, when the actor policy is compiled, assert that it allows neither control-plane name", destinations: []string{"https://api.example.com"}, expected: []string{"api.example.com"}},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			policy, err := compileActorEgressPolicy(t.Context(), "team", egress.Access{Destinations: scenario.destinations}, controlPlane, "cluster.local", nil)
			require.NoError(t, err)
			https, http := hostnames(policy.GetRules())
			require.Equal(t, scenario.expected, https)
			require.Empty(t, http)
		})
	}

	t.Run("Given a control plane named by its .svc name, when the bootstrap policy is compiled, assert that the cluster-domain name carries the same bootstrap JWT", func(t *testing.T) {
		policy, err := bootstrapEgressPolicy("team", controlPlane, "cluster.local", nil)
		require.NoError(t, err)
		https, _ := hostnames(policy.GetRules())
		require.Equal(t, []string{shortName, fullName}, https)
		for _, rule := range policy.GetRules() {
			require.Len(t, rule.GetHttps().GetEffects().GetReplaceHeaders(), 1)
			require.Equal(t, []string{"kagent-bootstrap"}, rule.GetHttps().GetEffects().GetReplaceHeaders()[0].GetActorJwt().GetAudiences())
		}
	})

	t.Run("Given another in-cluster destination named by its .svc name, when the actor policy is compiled, assert that only the control plane gets a cluster-domain name", func(t *testing.T) {
		policy, err := compileActorEgressPolicy(t.Context(), "team", egress.Access{Destinations: []string{controlPlane, "https://git.tools.svc:8443", "https://api.example.com"}}, controlPlane, "cluster.local", nil)
		require.NoError(t, err)
		https, http := hostnames(policy.GetRules())
		require.ElementsMatch(t, []string{shortName, fullName, "git.tools.svc", "api.example.com"}, https)
		require.Empty(t, http)
	})

	t.Run("Given a destination that already names the control plane's cluster-domain name on another protocol, when the actor policy is compiled, assert that no second rule names it", func(t *testing.T) {
		policy, err := compileActorEgressPolicy(t.Context(), "team", egress.Access{Destinations: []string{controlPlane, "http://" + fullName + ":8443"}}, controlPlane, "cluster.local", nil)
		require.NoError(t, err)
		https, http := hostnames(policy.GetRules())
		require.Equal(t, []string{shortName}, https)
		require.Equal(t, []string{fullName}, http)
	})

	t.Run("Given a policy already at the rule limit, when the control plane's cluster-domain name is added, assert that compilation fails", func(t *testing.T) {
		rules := make([]*ateapipb.EgressRule, maxEgressRules)
		for i := range rules {
			rules[i] = &ateapipb.EgressRule{Https: &ateapipb.HttpsRule{Hostnames: []string{fmt.Sprintf("host-%d.example.com", i)}}}
		}
		rules[0] = &ateapipb.EgressRule{Https: &ateapipb.HttpsRule{Hostnames: []string{shortName}, Ports: &ateapipb.Ports{Numbers: []int32{8443}}}}
		_, err := withControlPlaneAlias(rules, controlPlane, "cluster.local")
		require.ErrorContains(t, err, "exceeds 256 rules")
	})

	t.Run("Given a policy with no rule for the control-plane URL, when its cluster-domain name is added, assert that the policy is unchanged", func(t *testing.T) {
		rules := []*ateapipb.EgressRule{
			{Https: &ateapipb.HttpsRule{Hostnames: []string{"api.example.com"}, Ports: &ateapipb.Ports{Numbers: []int32{8443}}}},
			{Https: &ateapipb.HttpsRule{Hostnames: []string{shortName}, Ports: &ateapipb.Ports{Numbers: []int32{443}}}},
			{Http: &ateapipb.HttpRule{Hostnames: []string{shortName}, Ports: &ateapipb.Ports{Numbers: []int32{8443}}}},
		}
		aliased, err := withControlPlaneAlias(rules, controlPlane, "cluster.local")
		require.NoError(t, err)
		require.Equal(t, rules, aliased)
	})

	t.Run("Given a control plane named by its full cluster name, when the actor policy is compiled, assert that only that name is allowed", func(t *testing.T) {
		full := "http://" + fullName + ":8083"
		policy, err := compileActorEgressPolicy(t.Context(), "team", egress.Access{Destinations: []string{full}}, full, "cluster.local", nil)
		require.NoError(t, err)
		_, http := hostnames(policy.GetRules())
		require.Equal(t, []string{fullName}, http)
	})

	t.Run("Given no cluster domain, when the actor policy is compiled, assert that only the .svc name is allowed", func(t *testing.T) {
		policy, err := compileActorEgressPolicy(t.Context(), "team", egress.Access{Destinations: []string{testControlPlaneURL}}, testControlPlaneURL, "", nil)
		require.NoError(t, err)
		_, http := hostnames(policy.GetRules())
		require.Equal(t, []string{shortName}, http)
	})
}

func TestActorPolicyFollowsControlPlaneHost(t *testing.T) {
	const shortName, fullName = "kagent-controller.kagent.svc", "kagent-controller.kagent.svc.cluster.local"
	const plaintext, tls = "http://" + shortName + ":8083", "https://" + shortName + ":8444"
	// runtimeJWT returns the hostname and port of every rule that injects the runtime Actor JWT.
	runtimeJWT := func(policy *ateapipb.EgressPolicy) (origins []string) {
		for _, rule := range policy.GetRules() {
			hostnames, ports, effects := rule.GetHttps().GetHostnames(), rule.GetHttps().GetPorts(), rule.GetHttps().GetEffects()
			if rule.GetHttp() != nil {
				hostnames, ports, effects = rule.GetHttp().GetHostnames(), rule.GetHttp().GetPorts(), rule.GetHttp().GetEffects()
			}
			for _, header := range effects.GetReplaceHeaders() {
				if slices.Equal(header.GetActorJwt().GetAudiences(), []string{RuntimeJWTAudience}) {
					origins = append(origins, fmt.Sprintf("%s:%d", hostnames[0], ports.GetNumbers()[0]))
				}
			}
		}
		return origins
	}

	scenarios := []struct {
		name            string
		revisionURL     string
		controlPlaneURL string
		expected        []string
	}{
		{name: "Given a revision built with the plaintext URL, when the control plane moves to the TLS listener, assert that both names of the plaintext URL keep the Actor JWT", revisionURL: plaintext, controlPlaneURL: tls, expected: []string{shortName + ":8083", fullName + ":8083"}},
		{name: "Given a revision built with the TLS URL, when the control plane moves back to plaintext, assert that both names of the TLS URL keep the Actor JWT", revisionURL: tls, controlPlaneURL: plaintext, expected: []string{shortName + ":8444", fullName + ":8444"}},
		{name: "Given a revision built with the cluster-domain name, when the control plane moves to the .svc name, assert that the cluster-domain name keeps the Actor JWT", revisionURL: "http://" + fullName + ":8083", controlPlaneURL: tls, expected: []string{fullName + ":8083"}},
		{name: "Given a revision built with the .svc name, when the control plane moves to the cluster-domain name, assert that both names of the revision's URL keep the Actor JWT", revisionURL: plaintext, controlPlaneURL: "http://" + fullName + ":8083", expected: []string{shortName + ":8083", fullName + ":8083"}},
	}
	for _, scenario := range scenarios {
		t.Run(scenario.name, func(t *testing.T) {
			policy, err := compileActorEgressPolicy(t.Context(), "team", egress.Access{Destinations: []string{scenario.revisionURL, "https://models.example"}}, scenario.controlPlaneURL, "cluster.local", nil)
			require.NoError(t, err)
			require.Equal(t, scenario.expected, runtimeJWT(policy))
		})
	}

	t.Run("Given a revision built with the .svc name, when the control plane moves to the cluster-domain name, assert that the cluster-domain name is allowed on the revision's port with the Actor JWT", func(t *testing.T) {
		policy, err := compileActorEgressPolicy(t.Context(), "team", egress.Access{Destinations: []string{plaintext}}, "https://"+fullName+":8444", "cluster.local", nil)
		require.NoError(t, err)
		require.Len(t, policy.GetRules(), 2)
		alias := policy.GetRules()[1].GetHttp()
		require.Equal(t, []string{fullName}, alias.GetHostnames())
		require.Equal(t, []int32{8083}, alias.GetPorts().GetNumbers())
		require.Equal(t, []string{shortName + ":8083", fullName + ":8083"}, runtimeJWT(policy))
	})

	t.Run("Given a revision built with a URL on another host, when the actor policy is compiled, assert that it gets no Actor JWT", func(t *testing.T) {
		policy, err := compileActorEgressPolicy(t.Context(), "team", egress.Access{Destinations: []string{"http://kagent-controller.other.svc:8083", "http://" + shortName + ".example.com:8083"}}, tls, "cluster.local", nil)
		require.NoError(t, err)
		require.Empty(t, runtimeJWT(policy))
	})

	t.Run("Given no cluster domain, when a revision uses the cluster-domain name of a .svc control plane, assert that it gets no Actor JWT", func(t *testing.T) {
		policy, err := compileActorEgressPolicy(t.Context(), "team", egress.Access{Destinations: []string{"http://" + fullName + ":8083"}}, plaintext, "", nil)
		require.NoError(t, err)
		require.Empty(t, runtimeJWT(policy))
	})

	t.Run("Given a credential for the Authorization header on another port of the control plane's host, when the actor policy is compiled, assert that it is rejected", func(t *testing.T) {
		_, err := compileActorEgressPolicy(t.Context(), "team", egress.Access{
			Destinations: []string{plaintext},
			Credentials:  []egress.Credential{{Origin: plaintext, Header: "authorization", URI: "ate-secret://k8s.io/default/team/auth/token"}},
		}, tls, "cluster.local", nil)
		require.ErrorContains(t, err, "reserved for Actor JWTs")
	})
}

func TestControlPlaneAlias(t *testing.T) {
	scenarios := []struct {
		name, controlPlaneURL, clusterDomain, alias string
	}{
		{"Given a control plane named by its .svc name, when its alias is derived, assert that it is the cluster-domain name", "https://kagent-controller.kagent.svc:8443", "cluster.local", "kagent-controller.kagent.svc.cluster.local"},
		{"Given a cluster domain in mixed case with dots around it, when the alias is derived, assert that it is a lowercase DNS name", "https://kagent-controller.kagent.svc:8443", ".Cluster.Local.", "kagent-controller.kagent.svc.cluster.local"},
		{"Given a control plane named by its full cluster name, when its alias is derived, assert that there is none", "http://kagent-controller.kagent.svc.cluster.local:8083", "cluster.local", ""},
		{"Given a control plane outside the cluster, when its alias is derived, assert that there is none", "https://controller.example", "cluster.local", ""},
		{"Given no cluster domain, when the alias is derived, assert that there is none", "https://kagent-controller.kagent.svc:8443", "", ""},
		{"Given an unparseable control-plane URL, when the alias is derived, assert that there is none", "kagent-controller.kagent.svc", "cluster.local", ""},
	}
	for _, scenario := range scenarios {
		t.Run(scenario.name, func(t *testing.T) {
			require.Equal(t, scenario.alias, controlPlaneAlias(scenario.controlPlaneURL, scenario.clusterDomain))
		})
	}
}

func TestActorPolicyPassesTLSThrough(t *testing.T) {
	destinations := []string{"https://api.example.com", "tls://cache.example.com:8443", "tls://*.example.com:443"}
	assertThatPassthroughRulesAreCompiled := func(t *testing.T, rules []*ateapipb.EgressRule) {
		t.Helper()
		require.Len(t, rules, 3)
		require.Equal(t, []string{"api.example.com"}, rules[0].GetHttps().GetHostnames())
		for i, want := range []struct {
			hostname string
			port     int32
		}{{"*.example.com", 443}, {"cache.example.com", 8443}} {
			rule := rules[i+1]
			require.Nil(t, rule.GetHttps())
			require.Nil(t, rule.GetHttp())
			require.Equal(t, []string{want.hostname}, rule.GetTlsPassthrough().GetHostnames())
			require.Equal(t, []int32{want.port}, rule.GetTlsPassthrough().GetPorts().GetNumbers())
		}
	}
	t.Run("Given passthrough grants beside an HTTPS origin, when the actor policy is compiled, assert that each grant is a tls_passthrough rule on its hostname and port", func(t *testing.T) {
		policy, err := ActorEgressPolicy("team", destinations, nil, testControlPlaneURL, "cluster.local")
		require.NoError(t, err)
		assertThatPassthroughRulesAreCompiled(t, policy.Rules)
	})
	t.Run("Given a passthrough grant beside a credentialed origin, when the actor policy runs the compiler chain, assert that only the intercepted origin carries headers", func(t *testing.T) {
		access := egress.Access{
			Destinations: []string{"https://api.example.com:443", "tls://cache.example.com:443"},
			Credentials:  []egress.Credential{{Origin: "https://api.example.com:443", Header: "x-api-key", URI: "ate-secret://k8s.io/default/team/auth/token"}},
		}
		policy, err := compileActorEgressPolicy(t.Context(), "team", access, testControlPlaneURL, "cluster.local", nil)
		require.NoError(t, err)
		headers, err := policyHeaders(policy)
		require.NoError(t, err)
		require.Len(t, headers, 1)
		require.NotNil(t, headers["https://api.example.com:443\x00x-api-key"])
	})
	t.Run("Given a passthrough grant on the control plane's host and port, when the actor policy is compiled, assert that the runtime keeps its intercepted origin", func(t *testing.T) {
		_, err := ActorEgressPolicy("team", []string{testControlPlaneURL, "tls://kagent-controller.kagent.svc:8083"}, nil, testControlPlaneURL, "cluster.local")
		require.ErrorContains(t, err, "both intercepted and passed through")
	})
}
