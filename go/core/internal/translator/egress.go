package translator

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"istio.io/istio/pkg/kube/krt"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/util/validation"

	v1alpha3 "github.com/kagent-dev/kagent/go/api/v1alpha3"
	"github.com/kagent-dev/kagent/go/core/internal/egress"
)

// EgressGrantIssue describes one policy resolution error.
type EgressGrantIssue struct {
	Policy  string
	Reason  string
	Message string
}

// EgressGrantResolution contains the union of individually valid policies.
// Admission checks conflicts across this union and the desired revision's base.
type EgressGrantResolution struct {
	Access egress.Access
	Issues []EgressGrantIssue
}

// CompileEgressPolicies resolves each same-namespace policy independently.
// KRT tracks policy and Secret dependencies. An unresolved policy contributes
// no grants, without removing grants supplied by the remaining policies.
func CompileEgressPolicies(ctx krt.HandlerContext, collections Collections, namespace string, refs []v1alpha3.EgressPolicyReference) EgressGrantResolution {
	return compileEgressPolicies(namespace, refs, func(ref v1alpha3.EgressPolicyReference) (*v1alpha3.EgressPolicy, error) {
		policy, err := fetchEgressPolicy(ctx, collections, namespace, ref)
		if err == nil && policy == nil {
			err = apierrors.NewNotFound(v1alpha3.GroupVersion.WithResource("egresspolicies").GroupResource(), ref.Name)
		}
		return policy, err
	}, func(name string) (*corev1.Secret, error) {
		secret := krt.FetchOne(ctx, collections.Secrets, krt.FilterKey(namespace+"/"+name))
		if secret == nil {
			return nil, apierrors.NewNotFound(corev1.Resource("secrets"), name)
		}
		return *secret, nil
	})
}

func compileEgressPolicies(namespace string, refs []v1alpha3.EgressPolicyReference, getPolicy func(v1alpha3.EgressPolicyReference) (*v1alpha3.EgressPolicy, error), getSecret func(string) (*corev1.Secret, error)) EgressGrantResolution {
	var result EgressGrantResolution
	var invalidRefs string
	if len(refs) > 16 {
		invalidRefs = "at most 16 egressPolicyRefs are supported"
	}
	for _, ref := range refs {
		if len(validation.IsDNS1123Subdomain(ref.Name)) != 0 {
			invalidRefs = fmt.Sprintf("invalid EgressPolicy reference %q", ref.Name)
			break
		}
	}
	for _, ref := range refs {
		issue := EgressGrantIssue{Policy: namespace + "/" + ref.Name, Reason: v1alpha3.EgressPoliciesReasonInvalidEgressPolicy}
		if invalidRefs != "" {
			issue.Message = invalidRefs
			result.Issues = append(result.Issues, issue)
			continue
		}
		policy, err := getPolicy(ref)
		if err != nil || !policy.DeletionTimestamp.IsZero() {
			switch {
			case err == nil || apierrors.IsNotFound(err):
				issue.Reason = v1alpha3.EgressPoliciesReasonNotFound
			case errors.Is(err, ErrInvalidKind):
				issue.Reason = v1alpha3.EgressPoliciesReasonInvalidKind
			}
			issue.Message = "EgressPolicy is being deleted"
			if err != nil {
				issue.Message = err.Error()
			}
			result.Issues = append(result.Issues, issue)
			continue
		}
		access, err := compileEgressPolicy(namespace, policy, getSecret)
		if err != nil {
			issue.Message = err.Error()
			result.Issues = append(result.Issues, issue)
			continue
		}
		result.Access.Destinations = append(result.Access.Destinations, access.Destinations...)
		result.Access.Credentials = append(result.Access.Credentials, access.Credentials...)
	}
	slices.SortFunc(result.Issues, func(a, b EgressGrantIssue) int { return strings.Compare(a.Policy, b.Policy) })
	return result
}

// compileEgressPolicy resolves one policy.
func compileEgressPolicy(namespace string, policy *v1alpha3.EgressPolicy, getSecret func(string) (*corev1.Secret, error)) (egress.Access, error) {
	grants := len(policy.Spec.Destinations)
	for _, passthrough := range policy.Spec.TLSPassthrough {
		if len(passthrough.Hostnames) == 0 || len(passthrough.Ports.Numbers) == 0 {
			return egress.Access{}, NewValidationError("a tlsPassthrough entry requires hostnames and port numbers")
		}
		grants += len(passthrough.Hostnames) * len(passthrough.Ports.Numbers)
	}
	if grants == 0 || grants > 64 {
		return egress.Access{}, NewValidationError("requires 1 to 64 destinations, counting each tlsPassthrough hostname and port")
	}
	var destinations []string
	for _, passthrough := range policy.Spec.TLSPassthrough {
		for _, hostname := range passthrough.Hostnames {
			for _, port := range passthrough.Ports.Numbers {
				grant, err := egress.ParseDestination(egress.TLSPassthroughDestination(hostname, port))
				if err != nil {
					return egress.Access{}, err
				}
				destinations = append(destinations, grant.String())
			}
		}
	}
	var credentials []egress.Credential
	for _, destination := range policy.Spec.Destinations {
		origin, err := egress.ParseOrigin(destination.Origin)
		if err != nil {
			return egress.Access{}, err
		}
		destinations = append(destinations, origin.String())
		rules, err := destinationRules(destination)
		if err != nil {
			return egress.Access{}, err
		}
		if len(rules) == 0 {
			continue
		}
		if strings.Contains(origin.Host, "*") {
			return egress.Access{}, NewValidationError("rules require an exact HTTP(S) origin")
		}
		for _, rule := range rules {
			sources := 0
			for _, set := range []bool{rule.SecretKeyRef != nil, rule.ActorJWT != nil, rule.CredentialProvider != nil, rule.TokenExchange != nil} {
				if set {
					sources++
				}
			}
			if sources != 1 {
				return egress.Access{}, NewValidationError("a rule requires exactly one secretKeyRef, actorJwt, credentialProvider or tokenExchange")
			}
			binding := egress.Credential{Origin: origin.String(), Header: rule.Header}
			if rule.Prefix != nil {
				binding.Prefix = *rule.Prefix
			}
			if rule.ActorJWT != nil {
				binding.ActorJWT = actorJWTSource(rule.ActorJWT)
				credentials = append(credentials, binding)
				continue
			}
			if rule.TokenExchange != nil {
				binding.TokenExchange = tokenExchangeSource(rule.TokenExchange)
				credentials = append(credentials, binding)
				continue
			}
			if provider := rule.CredentialProvider; provider != nil {
				uri, err := egress.ProviderCredentialURI(provider.Name, namespace, provider.Path)
				if err != nil {
					return egress.Access{}, NewValidationError("%s", err.Error())
				}
				binding.URI = uri
				credentials = append(credentials, binding)
				continue
			}
			secret := rule.SecretKeyRef
			if secret.Name == "" || secret.Key == "" || (secret.Optional != nil && *secret.Optional) {
				return egress.Access{}, NewValidationError("requires a non-optional Secret name and key")
			}
			binding.URI = egress.CredentialURI(egress.KubernetesSecretAuthority, namespace, secret.Name, secret.Key)
			if _, err := egress.CanonicalCredentials([]egress.Credential{binding}); err != nil {
				return egress.Access{}, err
			}
			found, err := getSecret(secret.Name)
			if err != nil {
				return egress.Access{}, fmt.Errorf("resolve Secret %q: %w", secret.Name, err)
			}
			if _, ok := found.Data[secret.Key]; !ok {
				return egress.Access{}, NewValidationError("Secret %q is missing key %q", secret.Name, secret.Key)
			}
			credentials = append(credentials, binding)
		}
	}
	return egress.CanonicalAccess(destinations, credentials, nil)
}

// destinationRules returns a destination's rules, reading the deprecated
// single rule when Rules is unset. Setting both fails closed.
func destinationRules(destination v1alpha3.EgressDestination) ([]v1alpha3.EgressRule, error) {
	single := destination.Authentication //nolint:staticcheck // SA1019: compatibility read of the deprecated field
	switch {
	case single != nil && len(destination.Rules) > 0:
		return nil, NewValidationError("set rules or the deprecated authentication, not both")
	case single != nil:
		return []v1alpha3.EgressRule{*single}, nil
	default:
		return destination.Rules, nil
	}
}
