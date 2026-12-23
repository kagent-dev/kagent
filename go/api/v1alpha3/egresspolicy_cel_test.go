package v1alpha3

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
)

func testEgressPolicyValidation(t *testing.T, cl ctrlclient.Client, namespace string) {
	secret := corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: "auth"}, Key: "token"}
	bearer := &EgressRule{Header: "Authorization", Prefix: new("Bearer "), SecretKeyRef: &secret}
	apiKey := EgressRule{Header: "X-API-Key", SecretKeyRef: &secret}
	tooMany := make([]EgressRule, 17)
	for i := range tooMany {
		tooMany[i] = EgressRule{Header: fmt.Sprintf("X-Key-%d", i), SecretKeyRef: &secret}
	}
	for i, tc := range []struct {
		name        string
		destination EgressDestination
		reject      bool
	}{
		{"HTTPS", EgressDestination{Origin: "https://api.example.com"}, false},
		{"HTTP", EgressDestination{Origin: "http://registry.example.com:8080"}, false},
		{"wildcard", EgressDestination{Origin: "https://*.example.com"}, false},
		{"bearer", EgressDestination{Origin: "https://api.example.com:8443", Authentication: bearer}, false},
		{"API key", EgressDestination{Origin: "https://api.example.com", Authentication: &EgressRule{Header: "X-API-Key", SecretKeyRef: &secret}}, false},
		{"empty prefix", EgressDestination{Origin: "https://api.example.com", Authentication: &EgressRule{Header: "X-API-Key", Prefix: new(""), SecretKeyRef: &secret}}, false},
		{"custom prefix", EgressDestination{Origin: "https://api.example.com", Authentication: &EgressRule{Header: "Authorization", Prefix: new("Token "), SecretKeyRef: &secret}}, false},
		{"HTTP auth", EgressDestination{Origin: "http://api.example.com", Authentication: bearer}, false},
		{"HTTP wildcard auth", EgressDestination{Origin: "http://*.example.com", Authentication: bearer}, true},
		{"wildcard auth", EgressDestination{Origin: "https://*.example.com", Authentication: bearer}, true},
		{"empty auth", EgressDestination{Origin: "https://api.example.com", Authentication: &EgressRule{}}, true},
		{"missing header", EgressDestination{Origin: "https://api.example.com", Authentication: &EgressRule{SecretKeyRef: &secret}}, true},
		{"credential provider", EgressDestination{Origin: "https://api.example.com", Authentication: &EgressRule{Header: "Authorization", Prefix: new("token "), CredentialProvider: &EgressCredentialProvider{Name: "github-app.example.com", Path: "my-org/token"}}}, false},
		{"credential provider and Secret", EgressDestination{Origin: "https://api.example.com", Authentication: &EgressRule{Header: "Authorization", SecretKeyRef: &secret, CredentialProvider: &EgressCredentialProvider{Name: "github-app.example.com", Path: "token"}}}, true},
		{"credential provider and Actor JWT", EgressDestination{Origin: "https://api.example.com", Authentication: &EgressRule{Header: "Authorization", ActorJWT: &ActorJWT{Audiences: []string{"service"}}, CredentialProvider: &EgressCredentialProvider{Name: "github-app.example.com", Path: "token"}}}, true},
		{"Kubernetes credential provider", EgressDestination{Origin: "https://api.example.com", Authentication: &EgressRule{Header: "Authorization", CredentialProvider: &EgressCredentialProvider{Name: "k8s.io", Path: "default/other/auth/token"}}}, true},
		{"kagent credential provider", EgressDestination{Origin: "https://api.example.com", Authentication: &EgressRule{Header: "Authorization", CredentialProvider: &EgressCredentialProvider{Name: "caller-token.kagent.dev", Path: "token"}}}, true},
		{"credential provider with a port", EgressDestination{Origin: "https://api.example.com", Authentication: &EgressRule{Header: "Authorization", CredentialProvider: &EgressCredentialProvider{Name: "provider.example.com:443", Path: "token"}}}, true},
		{"credential provider without a path", EgressDestination{Origin: "https://api.example.com", Authentication: &EgressRule{Header: "Authorization", CredentialProvider: &EgressCredentialProvider{Name: "provider.example.com"}}}, true},
		{"credential provider parent path", EgressDestination{Origin: "https://api.example.com", Authentication: &EgressRule{Header: "Authorization", CredentialProvider: &EgressCredentialProvider{Name: "provider.example.com", Path: "../other/token"}}}, true},
		{"credential provider absolute path", EgressDestination{Origin: "https://api.example.com", Authentication: &EgressRule{Header: "Authorization", CredentialProvider: &EgressCredentialProvider{Name: "provider.example.com", Path: "/other/token"}}}, true},
		{"wildcard credential provider", EgressDestination{Origin: "https://*.example.com", Authentication: &EgressRule{Header: "Authorization", CredentialProvider: &EgressCredentialProvider{Name: "provider.example.com", Path: "token"}}}, true},
		{"multiple headers", EgressDestination{Origin: "https://api.example.com", Rules: []EgressRule{*bearer, apiKey}}, false},
		{"single-entry list", EgressDestination{Origin: "https://api.example.com", Rules: []EgressRule{apiKey}}, false},
		{"duplicate header ignoring case", EgressDestination{Origin: "https://api.example.com", Rules: []EgressRule{*bearer, {Header: "authorization", SecretKeyRef: &secret}}}, true},
		{"wildcard rules", EgressDestination{Origin: "https://*.example.com", Rules: []EgressRule{apiKey}}, true},
		{"both auth fields", EgressDestination{Origin: "https://api.example.com", Authentication: bearer, Rules: []EgressRule{apiKey}}, true},
		{"too many rules", EgressDestination{Origin: "https://api.example.com", Rules: tooMany}, true},
		{"protected header in list", EgressDestination{Origin: "https://api.example.com", Rules: []EgressRule{apiKey, {Header: "Host", SecretKeyRef: &secret}}}, true},
		{"two credentials in one entry", EgressDestination{Origin: "https://api.example.com", Rules: []EgressRule{{Header: "X-API-Key", SecretKeyRef: &secret, ActorJWT: &ActorJWT{Audiences: []string{"service"}}}}}, true},
		{"credential provider in rules", EgressDestination{Origin: "https://api.example.com", Rules: []EgressRule{apiKey, {Header: "Authorization", Prefix: new("token "), CredentialProvider: &EgressCredentialProvider{Name: "github-app.example.com", Path: "my-org/token"}}}}, false},
		{"credential provider and Secret in one rule", EgressDestination{Origin: "https://api.example.com", Rules: []EgressRule{{Header: "Authorization", SecretKeyRef: &secret, CredentialProvider: &EgressCredentialProvider{Name: "github-app.example.com", Path: "token"}}}}, true},
		{"reserved credential provider in rules", EgressDestination{Origin: "https://api.example.com", Rules: []EgressRule{{Header: "Authorization", CredentialProvider: &EgressCredentialProvider{Name: "k8s.io", Path: "default/other/auth/token"}}}}, true},
		{"path", EgressDestination{Origin: "https://api.example.com/v1"}, true},
		{"userinfo", EgressDestination{Origin: "https://user@api.example.com"}, true},
		{"query", EgressDestination{Origin: "https://api.example.com?"}, true},
		{"IP", EgressDestination{Origin: "https://192.0.2.1"}, true},
		{"all hosts", EgressDestination{Origin: "https://*"}, true},
		{"top level wildcard", EgressDestination{Origin: "https://*.com"}, true},
		{"interior wildcard", EgressDestination{Origin: "https://api.*.com"}, true},
		{"port zero", EgressDestination{Origin: "https://api.example.com:0"}, true},
		{"port overflow", EgressDestination{Origin: "https://api.example.com:65536"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			policy := &EgressPolicy{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: fmt.Sprintf("egress-%d", i)}, Spec: EgressPolicySpec{Destinations: []EgressDestination{tc.destination}}}
			err := cl.Create(t.Context(), policy)
			if tc.reject {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
				require.NoError(t, cl.Get(t.Context(), ctrlclient.ObjectKeyFromObject(policy), policy))
				require.Equal(t, tc.destination.Authentication, policy.Spec.Destinations[0].Authentication)
				require.Equal(t, tc.destination.Rules, policy.Spec.Destinations[0].Rules)
			}
		})
	}
	for i, header := range []string{"Host", "cOnNeCtIoN", "Content-Length", "Transfer-Encoding", "Cookie", "Proxy-Authorization", "X-Key\r\nInjected"} {
		policy := &EgressPolicy{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: fmt.Sprintf("bad-header-%d", i)}, Spec: EgressPolicySpec{Destinations: []EgressDestination{{Origin: "https://api.example.com", Authentication: &EgressRule{Header: header, SecretKeyRef: &secret}}}}}
		require.Error(t, cl.Create(t.Context(), policy), header)
	}
	for i, prefix := range []string{"Bearer\r", "Bearer\n", "\x00", "\x08", "\x0b", "\x1f", "\x7f", strings.Repeat("x", 257)} {
		policy := &EgressPolicy{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: fmt.Sprintf("bad-prefix-%d", i)}, Spec: EgressPolicySpec{Destinations: []EgressDestination{{Origin: "https://api.example.com", Authentication: &EgressRule{Header: "Authorization", Prefix: new(prefix), SecretKeyRef: &secret}}}}}
		require.Error(t, cl.Create(t.Context(), policy), "prefix %q", prefix)
	}
	for i, ref := range []corev1.SecretKeySelector{{Key: "token"}, {LocalObjectReference: corev1.LocalObjectReference{Name: "auth"}}, {LocalObjectReference: secret.LocalObjectReference, Key: "token", Optional: new(true)}} {
		policy := &EgressPolicy{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: fmt.Sprintf("bad-secret-%d", i)}, Spec: EgressPolicySpec{Destinations: []EgressDestination{{Origin: "https://api.example.com", Authentication: &EgressRule{Header: "Authorization", SecretKeyRef: &ref}}}}}
		require.Error(t, cl.Create(t.Context(), policy))
	}
	t.Run("Given an EgressPolicy, when a destination sends an empty rules list, assert that the API server rejects it", func(t *testing.T) {
		resource := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": GroupVersion.String(), "kind": EgressPolicyKind,
			"metadata": map[string]any{"namespace": namespace, "name": "empty-rules"},
			"spec":     map[string]any{"destinations": []any{map[string]any{"origin": "https://api.example.com", "rules": []any{}}}},
		}}
		require.Error(t, cl.Create(t.Context(), resource))
	})
	testEgressPolicyTLSPassthroughValidation(t, cl, namespace)
	for _, kind := range []string{"Agent", "SandboxTemplate", "AgentTemplate", "Harness"} {
		t.Run(kind+" attachment", func(t *testing.T) {
			var object ctrlclient.Object
			switch kind {
			case "Agent":
				object = &Agent{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "egress-agent"}, Spec: AgentSpec{Template: AgentTemplateSource{Ref: &corev1.LocalObjectReference{Name: "behavior"}}, HarnessRef: corev1.LocalObjectReference{Name: "runner"}}}
			case "SandboxTemplate":
				object = sandboxTemplateForValidation(namespace, "egress-sandbox", nil)
			case "AgentTemplate":
				object = validAgentTemplate(namespace, "egress-template", nil)
			case "Harness":
				object = validHarness(namespace, "egress-harness", HarnessSpec{Kagent: &KagentHarness{}})
			}
			data, err := runtime.DefaultUnstructuredConverter.ToUnstructured(object)
			require.NoError(t, err)
			resource := &unstructured.Unstructured{Object: data}
			resource.SetAPIVersion(GroupVersion.String())
			resource.SetKind(kind)
			require.NoError(t, unstructured.SetNestedSlice(data, []any{map[string]any{"name": "tickets"}}, "spec", "egressPolicyRefs"))
			err = cl.Create(t.Context(), resource, &ctrlclient.CreateOptions{FieldValidation: metav1.FieldValidationStrict})
			if kind == "AgentTemplate" || kind == "Harness" {
				require.ErrorContains(t, err, "unknown field")
				return
			}
			require.NoError(t, err)
			require.NoError(t, cl.Get(t.Context(), ctrlclient.ObjectKeyFromObject(resource), resource))
			refs, _, err := unstructured.NestedSlice(resource.Object, "spec", "egressPolicyRefs")
			require.NoError(t, err)
			require.Equal(t, []any{map[string]any{"name": "tickets"}}, refs)
			require.NoError(t, unstructured.SetNestedSlice(resource.Object, []any{map[string]any{"name": ""}}, "spec", "egressPolicyRefs"))
			require.Error(t, cl.Update(t.Context(), resource))
		})
	}
	for _, owner := range []string{"Agent", "SandboxTemplate"} {
		withRefs := func(refs ...EgressPolicyReference) ctrlclient.Object {
			if owner == "Agent" {
				return &Agent{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, GenerateName: "typed-egress-"}, Spec: AgentSpec{
					Template: AgentTemplateSource{Ref: &corev1.LocalObjectReference{Name: "behavior"}}, HarnessRef: corev1.LocalObjectReference{Name: "runner"}, EgressPolicyRefs: refs,
				}}
			}
			template := sandboxTemplateForValidation(namespace, "", func(spec *SandboxTemplateSpec) { spec.EgressPolicyRefs = refs })
			template.GenerateName = "typed-egress-"
			return template
		}
		storedRefs := func(object ctrlclient.Object) []EgressPolicyReference {
			if agent, ok := object.(*Agent); ok {
				return agent.Spec.EgressPolicyRefs
			}
			return object.(*SandboxTemplate).Spec.EgressPolicyRefs
		}
		t.Run("Given egress policy references with a group and kind, when the "+owner+" is created, assert that they are stored unchanged", func(t *testing.T) {
			refs := []EgressPolicyReference{{Name: "tickets"}, {Group: new("api.kagent.dev"), Kind: new("EgressPolicy"), Name: "registries"}, {Group: new("example.com"), Kind: new("Grant"), Name: "search"}}
			object := withRefs(refs...)
			require.NoError(t, cl.Create(t.Context(), object))
			require.NoError(t, cl.Get(t.Context(), ctrlclient.ObjectKeyFromObject(object), object))
			require.Equal(t, refs, storedRefs(object))
		})
		t.Run("Given an egress policy reference to another group, when the "+owner+" omits its kind or names EgressPolicy, assert that admission rejects it", func(t *testing.T) {
			for _, ref := range []EgressPolicyReference{{Group: new("example.com"), Name: "tickets"}, {Group: new("example.com"), Kind: new("EgressPolicy"), Name: "tickets"}} {
				err := cl.Create(t.Context(), withRefs(ref))
				require.True(t, apierrors.IsInvalid(err), "want Invalid, got %v", err)
				require.ErrorContains(t, err, "a group other than api.kagent.dev requires its own kind")
			}
		})
		t.Run("Given two egress policy references with one name, when the "+owner+" gives them different kinds, assert that admission rejects the duplicate", func(t *testing.T) {
			err := cl.Create(t.Context(), withRefs(EgressPolicyReference{Name: "tickets"}, EgressPolicyReference{Group: new("example.com"), Kind: new("Grant"), Name: "tickets"}))
			require.True(t, apierrors.IsInvalid(err), "want Invalid, got %v", err)
			require.ErrorContains(t, err, "Duplicate value")
		})
	}
}

func testEgressPolicyTLSPassthroughValidation(t *testing.T, cl ctrlclient.Client, namespace string) {
	passthrough := func(hostnames []string, ports ...int32) EgressTLSPassthrough {
		return EgressTLSPassthrough{Hostnames: hostnames, Ports: EgressPorts{Numbers: ports}}
	}
	destinations := func(count int) []EgressDestination {
		var result []EgressDestination
		for i := range count {
			result = append(result, EgressDestination{Origin: fmt.Sprintf("https://api%d.example.com", i)})
		}
		return result
	}
	hostnames := func(count int) []string {
		var result []string
		for i := range count {
			result = append(result, fmt.Sprintf("cache%d.example.com", i))
		}
		return result
	}
	ports := func(count int) []int32 {
		var result []int32
		for i := range count {
			result = append(result, int32(8000+i))
		}
		return result
	}
	create := func(t *testing.T, spec EgressPolicySpec) (*EgressPolicy, error) {
		t.Helper()
		policy := &EgressPolicy{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, GenerateName: "passthrough-"}, Spec: spec}
		return policy, cl.Create(t.Context(), policy)
	}
	for name, spec := range map[string]EgressPolicySpec{
		"only a passthrough entry":                   {TLSPassthrough: []EgressTLSPassthrough{passthrough([]string{"cache.example.com"}, 443)}},
		"a wildcard hostname on two ports":           {TLSPassthrough: []EgressTLSPassthrough{passthrough([]string{"*.example.com", "cache.example.net"}, 443, 8443)}},
		"a destination and a passthrough entry":      {Destinations: destinations(1), TLSPassthrough: []EgressTLSPassthrough{passthrough([]string{"cache.example.com"}, 65535)}},
		"64 destinations and no passthrough entries": {Destinations: destinations(64)},
		"64 hostname and port pairs in total":        {Destinations: destinations(16), TLSPassthrough: []EgressTLSPassthrough{passthrough(hostnames(4), ports(8)...), passthrough(hostnames(16), 443)}},
	} {
		t.Run("Given an EgressPolicy with "+name+", when it is created, assert that it is stored unchanged", func(t *testing.T) {
			policy, err := create(t, spec)
			require.NoError(t, err)
			require.NoError(t, cl.Get(t.Context(), ctrlclient.ObjectKeyFromObject(policy), policy))
			require.Equal(t, spec, policy.Spec)
		})
	}
	for name, spec := range map[string]EgressPolicySpec{
		"neither destinations nor passthrough entries": {},
		"a passthrough entry without hostnames":        {TLSPassthrough: []EgressTLSPassthrough{passthrough(nil, 443)}},
		"a passthrough entry without port numbers":     {TLSPassthrough: []EgressTLSPassthrough{passthrough([]string{"cache.example.com"})}},
		"passthrough on port zero":                     {TLSPassthrough: []EgressTLSPassthrough{passthrough([]string{"cache.example.com"}, 0)}},
		"passthrough on a port above 65535":            {TLSPassthrough: []EgressTLSPassthrough{passthrough([]string{"cache.example.com"}, 65536)}},
		"passthrough on more than 16 ports":            {TLSPassthrough: []EgressTLSPassthrough{passthrough([]string{"cache.example.com"}, ports(17)...)}},
		"a repeated passthrough port":                  {TLSPassthrough: []EgressTLSPassthrough{passthrough([]string{"cache.example.com"}, 443, 443)}},
		"a repeated passthrough hostname":              {TLSPassthrough: []EgressTLSPassthrough{passthrough([]string{"cache.example.com", "cache.example.com"}, 443)}},
		"a passthrough hostname with a scheme":         {TLSPassthrough: []EgressTLSPassthrough{passthrough([]string{"https://cache.example.com"}, 443)}},
		"a passthrough hostname with a port":           {TLSPassthrough: []EgressTLSPassthrough{passthrough([]string{"cache.example.com:443"}, 443)}},
		"a passthrough hostname with a path":           {TLSPassthrough: []EgressTLSPassthrough{passthrough([]string{"cache.example.com/v1"}, 443)}},
		"a passthrough IP address":                     {TLSPassthrough: []EgressTLSPassthrough{passthrough([]string{"192.0.2.1"}, 443)}},
		"passthrough to every host":                    {TLSPassthrough: []EgressTLSPassthrough{passthrough([]string{"*"}, 443)}},
		"passthrough to a top-level wildcard":          {TLSPassthrough: []EgressTLSPassthrough{passthrough([]string{"*.com"}, 443)}},
		"an interior passthrough wildcard":             {TLSPassthrough: []EgressTLSPassthrough{passthrough([]string{"cache.*.com"}, 443)}},
		"64 destinations and one passthrough pair":     {Destinations: destinations(64), TLSPassthrough: []EgressTLSPassthrough{passthrough([]string{"cache.example.com"}, 443)}},
		"one passthrough entry of 72 pairs":            {TLSPassthrough: []EgressTLSPassthrough{passthrough(hostnames(9), ports(8)...)}},
	} {
		t.Run("Given an EgressPolicy with "+name+", when it is created, assert that the API server rejects it", func(t *testing.T) {
			_, err := create(t, spec)
			require.True(t, apierrors.IsInvalid(err), "want Invalid, got %v", err)
		})
	}
	for name, spec := range map[string]map[string]any{
		"empty destinations and no passthrough entries": {"destinations": []any{}},
		"an empty passthrough list":                     {"tlsPassthrough": []any{}},
		"a passthrough entry without ports":             {"tlsPassthrough": []any{map[string]any{"hostnames": []any{"cache.example.com"}}}},
		"passthrough on all ports":                      {"tlsPassthrough": []any{map[string]any{"hostnames": []any{"cache.example.com"}, "ports": map[string]any{"all": map[string]any{}}}}},
		"credential rules on a passthrough entry": {"tlsPassthrough": []any{map[string]any{
			"hostnames": []any{"cache.example.com"}, "ports": map[string]any{"numbers": []any{int64(443)}},
			"rules": []any{map[string]any{"header": "Authorization", "actorJwt": map[string]any{"audiences": []any{"service"}}}},
		}}},
	} {
		t.Run("Given an EgressPolicy with "+name+", when it is created with strict validation, assert that the API server rejects it", func(t *testing.T) {
			resource := &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": GroupVersion.String(), "kind": EgressPolicyKind,
				"metadata": map[string]any{"namespace": namespace, "generateName": "passthrough-"},
				"spec":     spec,
			}}
			require.Error(t, cl.Create(t.Context(), resource, &ctrlclient.CreateOptions{FieldValidation: metav1.FieldValidationStrict}))
		})
	}
}
