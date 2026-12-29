package translator

import (
	"fmt"
	"net/url"
	"strings"

	"istio.io/istio/pkg/kube/krt"
	corev1 "k8s.io/api/core/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"

	"github.com/kagent-dev/kagent/go/api/v1alpha3"
	"github.com/kagent-dev/kagent/go/core/pkg/env"
)

// ModelConfigReference records an object consulted while resolving a ModelConfig.
// It intentionally contains object identity only; secret values remain in Kubernetes.
type ModelConfigReference struct {
	NamespacedName types.NamespacedName
	Kind           string
	Key            string
}

// ModelConfigFailure describes either an invalid ModelConfig or an unavailable
// Kubernetes input it references.
type ModelConfigFailure struct {
	Reason  string
	Message string
}

// ResolvedModelConfig is the harness-neutral ModelConfig input. Harness adapters
// render it into their runtime-specific model and credential configuration.
type ResolvedModelConfig struct {
	Config            *v1alpha3.ModelConfig
	References        []ModelConfigReference
	SemanticFailures  []ModelConfigFailure
	ReferenceFailures []ModelConfigFailure
	// FoundryEndpoint is the effective inline or ConfigMap-backed endpoint.
	FoundryEndpoint string
	// CatalogModel is the name of a model in the egress gateway's catalog. When set,
	// Config is synthesized: no ModelConfig object exists and the gateway holds the key.
	CatalogModel string
}

// The gateway's addresses resolve only inside a sandbox whose egress policy has a rule
// for the host, and the egress gateway answers them.
const (
	// GatewayModelOrigin is where a sandbox reaches catalog models. Clients that append
	// their own versioned path, such as Claude Code, take this address.
	GatewayModelOrigin = env.GatewayModelOrigin
	// GatewayModelBaseURL is the gateway's OpenAI-compatible base URL.
	GatewayModelBaseURL = env.GatewayModelBaseURL
	// GatewayMCPBaseURL is where a sandbox reaches catalog MCP servers, one path per server.
	GatewayMCPBaseURL = "http://mcp.internal"
)

// GatewayMCPServerURL is the Streamable HTTP endpoint of one catalog MCP server.
func GatewayMCPServerURL(name string) string {
	return GatewayMCPBaseURL + "/" + url.PathEscape(name) + "/mcp"
}

// catalogModel describes a catalog model as the OpenAI-compatible endpoint the gateway
// serves. The reference is client configuration only: it says what the sandbox calls,
// not what it may call. Reconciling never calls the gateway: the name alone is enough,
// and a name the gateway does not have is refused there.
func catalogModel(namespace, name string) *ResolvedModelConfig {
	return &ResolvedModelConfig{
		CatalogModel: name,
		Config: &v1alpha3.ModelConfig{
			ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name},
			Spec: v1alpha3.ModelConfigSpec{
				Provider: v1alpha3.ModelProviderOpenAI, Model: name,
				OpenAI: &v1alpha3.OpenAIConfig{BaseURL: GatewayModelBaseURL},
			},
		},
	}
}

// catalogMCPServer describes a catalog MCP server as the endpoint the gateway serves.
// Like a catalog model it is client configuration only, and the gateway holds whatever
// credential the server behind it needs, so the description carries none.
func catalogMCPServer(namespace, name string) (*v1alpha3.RemoteMCPServer, error) {
	// The name is one path segment of the gateway's address.
	if strings.Contains(name, "/") || name == "." || name == ".." {
		return nil, fmt.Errorf("resolve MCP server %q: a catalog MCP server name must be a single path segment", name)
	}
	return &v1alpha3.RemoteMCPServer{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name},
		Spec: v1alpha3.RemoteMCPServerSpec{
			URL: GatewayMCPServerURL(name), Protocol: v1alpha3.RemoteMCPServerProtocolStreamableHttp,
		},
	}, nil
}

func (r ResolvedModelConfig) ResourceName() string {
	if r.Config == nil {
		return ""
	}
	return r.Config.Namespace + "/" + r.Config.Name
}

func (r ResolvedModelConfig) Equals(other ResolvedModelConfig) bool {
	return apiequality.Semantic.DeepEqual(r, other)
}

// Usable reports whether every intrinsic configuration requirement and every
// referenced Kubernetes input was resolved.
func (r *ResolvedModelConfig) Usable() bool {
	return r != nil && r.Config != nil && len(r.SemanticFailures) == 0 && len(r.ReferenceFailures) == 0
}

// Failure returns the first diagnostic suitable for reporting at a compilation
// boundary. Reconciliation should inspect both failure lists to report status.
func (r *ResolvedModelConfig) Failure() *ModelConfigFailure {
	if r == nil || r.Config == nil {
		return &ModelConfigFailure{Reason: "ModelConfigMissing", Message: "model config is required"}
	}
	if len(r.SemanticFailures) > 0 {
		return &r.SemanticFailures[0]
	}
	if len(r.ReferenceFailures) > 0 {
		return &r.ReferenceFailures[0]
	}
	return nil
}

// ResolveModelConfig validates and resolves ModelConfig data shared by every
// harness. It does not expose secret values or produce runtime-specific inputs.
func ResolveModelConfig(ctx krt.HandlerContext, collections Collections, config *v1alpha3.ModelConfig) (*ResolvedModelConfig, error) {
	if config == nil {
		return &ResolvedModelConfig{SemanticFailures: []ModelConfigFailure{{Reason: "ModelConfigMissing", Message: "model config is required"}}}, nil
	}
	resolved := &ResolvedModelConfig{Config: config.DeepCopy()}
	tokenPassthrough := ptr.Deref(config.Spec.TokenPassthrough, false)
	addSemanticFailure := func(reason, message string) {
		resolved.SemanticFailures = append(resolved.SemanticFailures, ModelConfigFailure{Reason: reason, Message: message})
	}
	addReferenceFailure := func(reason, message string) {
		resolved.ReferenceFailures = append(resolved.ReferenceFailures, ModelConfigFailure{Reason: reason, Message: message})
	}
	requireSecret := func(name, notFoundReason, keyNotFoundReason string, keys ...string) *corev1.Secret {
		key := types.NamespacedName{Namespace: config.Namespace, Name: name}
		fetched := krt.FetchOne(ctx, collections.Secrets, krt.FilterObjectName(key))
		if fetched == nil {
			addReferenceFailure(notFoundReason, fmt.Sprintf("secret %s not found", name))
			return nil
		}
		secret := *fetched
		for _, secretKey := range keys {
			if _, ok := secret.Data[secretKey]; !ok {
				addReferenceFailure(keyNotFoundReason, fmt.Sprintf("secret %s does not contain key %q", name, secretKey))
			}
		}
		for _, secretKey := range keys {
			resolved.References = append(resolved.References, ModelConfigReference{NamespacedName: key, Kind: "Secret", Key: secretKey})
		}
		if len(keys) == 0 {
			resolved.References = append(resolved.References, ModelConfigReference{NamespacedName: key, Kind: "Secret"})
		}
		return secret
	}
	requireAPIKey := func() {
		if config.Spec.APIKeySecret == "" {
			return
		}
		requireSecret(config.Spec.APIKeySecret, "APIKeySecretNotFound", "APIKeySecretKeyNotFound", config.Spec.APIKeySecretKey)
	}

	switch config.Spec.Provider {
	case v1alpha3.ModelProviderOpenAI:
		if !tokenPassthrough && config.Spec.APIKeySecret != "" {
			requireAPIKey()
		}
	case v1alpha3.ModelProviderAnthropic, v1alpha3.ModelProviderAzureOpenAI, v1alpha3.ModelProviderFoundry, v1alpha3.ModelProviderMistral:
		if !tokenPassthrough && config.Spec.APIKeySecret != "" {
			requireAPIKey()
		}
	case v1alpha3.ModelProviderGemini:
		requireAPIKey()
	case v1alpha3.ModelProviderGeminiVertexAI, v1alpha3.ModelProviderAnthropicVertexAI:
		if config.Spec.APIKeySecret != "" {
			requireAPIKey()
		}
	}

	switch config.Spec.Provider {
	case v1alpha3.ModelProviderAzureOpenAI:
		if config.Spec.AzureOpenAI == nil {
			addSemanticFailure("InvalidProviderConfig", "AzureOpenAI model config is required")
		}
	case v1alpha3.ModelProviderGeminiVertexAI:
		if config.Spec.GeminiVertexAI == nil {
			addSemanticFailure("InvalidProviderConfig", "GeminiVertexAI model config is required")
		}
	case v1alpha3.ModelProviderAnthropicVertexAI:
		if config.Spec.AnthropicVertexAI == nil {
			addSemanticFailure("InvalidProviderConfig", "AnthropicVertexAI model config is required")
		}
	case v1alpha3.ModelProviderOllama:
		if config.Spec.Ollama == nil {
			addSemanticFailure("InvalidProviderConfig", "ollama model config is required")
		}
	case v1alpha3.ModelProviderBedrock:
		if config.Spec.Bedrock == nil {
			addSemanticFailure("InvalidProviderConfig", "bedrock model config is required")
			break
		}
		if !tokenPassthrough && config.Spec.APIKeySecret != "" {
			key := types.NamespacedName{Namespace: config.Namespace, Name: config.Spec.APIKeySecret}
			fetched := krt.FetchOne(ctx, collections.Secrets, krt.FilterObjectName(key))
			if fetched == nil {
				addReferenceFailure("APIKeySecretNotFound", fmt.Sprintf("secret %s not found", config.Spec.APIKeySecret))
				break
			}
			secret := *fetched
			if _, ok := secret.Data[env.AWSBearerTokenBedrock.Name()]; ok {
				resolved.References = append(resolved.References, ModelConfigReference{NamespacedName: key, Kind: "Secret", Key: env.AWSBearerTokenBedrock.Name()})
			} else {
				requireSecret(config.Spec.APIKeySecret, "APIKeySecretNotFound", "BedrockCredentialKeyNotFound", env.AWSAccessKeyID.Name(), env.AWSSecretAccessKey.Name())
				if _, ok := secret.Data[env.AWSSessionToken.Name()]; ok {
					resolved.References = append(resolved.References, ModelConfigReference{NamespacedName: key, Kind: "Secret", Key: env.AWSSessionToken.Name()})
				}
			}
		}
	case v1alpha3.ModelProviderSAPAICore:
		if config.Spec.SAPAICore == nil {
			addSemanticFailure("InvalidProviderConfig", "sapAICore model config is required")
		}
		if !tokenPassthrough && config.Spec.APIKeySecret != "" {
			requireSecret(config.Spec.APIKeySecret, "APIKeySecretNotFound", "SAPAICoreCredentialKeyNotFound", "client_id", "client_secret")
		}
	case v1alpha3.ModelProviderFoundry:
		if config.Spec.Foundry == nil {
			addSemanticFailure("InvalidProviderConfig", "foundry model config is required")
			break
		}
		resolved.FoundryEndpoint = config.Spec.Foundry.Endpoint
		if resolved.FoundryEndpoint == "" && config.Spec.Foundry.EndpointFrom != nil {
			ref := config.Spec.Foundry.EndpointFrom
			key := types.NamespacedName{Namespace: config.Namespace, Name: ref.Name}
			resolved.References = append(resolved.References, ModelConfigReference{NamespacedName: key, Kind: "ConfigMap", Key: ref.Key})
			fetched := krt.FetchOne(ctx, collections.ConfigMaps, krt.FilterObjectName(key))
			if fetched == nil {
				addReferenceFailure("EndpointConfigMapNotFound", fmt.Sprintf("config map %s not found", ref.Name))
			} else {
				configMap := *fetched
				endpoint, ok := configMap.Data[ref.Key]
				if !ok {
					addReferenceFailure("EndpointConfigMapKeyNotFound", fmt.Sprintf("config map %s does not contain key %q", ref.Name, ref.Key))
				} else if endpoint == "" {
					addReferenceFailure("EndpointConfigMapKeyEmpty", fmt.Sprintf("config map %s has an empty endpoint at key %q", ref.Name, ref.Key))
				} else {
					resolved.FoundryEndpoint = endpoint
				}
			}
		}
		if config.Spec.Foundry.Endpoint == "" && config.Spec.Foundry.EndpointFrom == nil {
			addSemanticFailure("InvalidProviderConfig", "foundry endpoint could not be resolved: set foundry.endpoint or a foundry.endpointFrom whose ConfigMap key exists")
		}
	case v1alpha3.ModelProviderOpenAI, v1alpha3.ModelProviderAnthropic, v1alpha3.ModelProviderGemini, v1alpha3.ModelProviderMistral:
	default:
		addSemanticFailure("UnsupportedProvider", fmt.Sprintf("unsupported model provider: %s", config.Spec.Provider))
	}
	return resolved, nil
}
