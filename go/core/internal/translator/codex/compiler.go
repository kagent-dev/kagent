// Package codex compiles resolved v1alpha3 inputs for the native Codex Harness adapter.
package codex

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/url"
	"reflect"
	"slices"
	"strings"

	"github.com/a2aproject/a2a-go/v2/a2apb/v1/pbconv"
	"istio.io/istio/pkg/kube/krt"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"

	"github.com/kagent-dev/kagent/go/adk/pkg/models"
	configv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/config/v1"
	"github.com/kagent-dev/kagent/go/api/v1alpha3"
	"github.com/kagent-dev/kagent/go/core/internal/egress"
	"github.com/kagent-dev/kagent/go/core/internal/translator"
	codexconfig "github.com/kagent-dev/kagent/go/harness/codex/config"
	"github.com/kagent-dev/kagent/go/pkg/tracing"
)

const (
	codexHomeEnv        = "CODEX_HOME"
	openAIAPIKeyEnv     = "OPENAI_API_KEY"
	awsRegionEnv        = "AWS_REGION"
	awsBedrockTokenEnv  = "AWS_BEARER_TOKEN_BEDROCK"
	awsAccessKeyEnv     = "AWS_ACCESS_KEY_ID"
	awsSecretKeyEnv     = "AWS_SECRET_ACCESS_KEY"
	awsSessionTokenEnv  = "AWS_SESSION_TOKEN"
	mcpCredentialPrefix = "KAGENT_CODEX_MCP_CREDENTIAL_"
)

var ownedEnvironment = map[string]struct{}{
	codexHomeEnv: {}, openAIAPIKeyEnv: {}, awsRegionEnv: {}, awsBedrockTokenEnv: {},
	awsAccessKeyEnv: {}, awsSecretKeyEnv: {}, awsSessionTokenEnv: {},
}

type Compiler struct {
	settings    *configv1.RuntimeDefaultsConfig
	ctx         krt.HandlerContext
	collections translator.Collections
}

func NewCompiler(ctx krt.HandlerContext, collections translator.Collections, settings *configv1.RuntimeDefaultsConfig) *Compiler {
	return &Compiler{settings: settings, ctx: ctx, collections: collections}
}

func (c *Compiler) Compile(ctx context.Context, input *translator.HarnessInput) (*translator.CompileResult, error) {
	if input == nil || input.Harness == nil || input.Root == nil || input.Root.Template == nil || input.Root.ResolvedModelConfig == nil || input.Root.ResolvedModelConfig.Config == nil {
		return nil, fmt.Errorf("codex compiler requires a resolved Harness, AgentTemplate, and ModelConfig")
	}
	model := input.Root.ResolvedModelConfig.Config
	if strings.TrimSpace(model.Spec.Model) == "" {
		return nil, translator.NewValidationError("Codex ModelConfig model is required")
	}
	if len(model.Spec.DefaultHeaders) != 0 || !model.Spec.TLS.IsEmpty() || ptr.Deref(model.Spec.TokenPassthrough, false) {
		return nil, translator.NewValidationError("Codex does not support ModelConfig defaultHeaders, TLS, or tokenPassthrough")
	}
	telemetryConfig, err := translator.TelemetryConfigFromSettings(c.settings.GetTelemetry())
	if err != nil {
		return nil, err
	}
	traceConfig, logConfig := telemetryConfig.Traces, telemetryConfig.Logs
	template, harness := input.Root.Template, input.Harness
	// The runtime reports this identity on every invocation span and on its
	// resource, so a user-supplied resource marker is never required.
	runtimeTelemetry := telemetryConfig.RuntimeTelemetry(
		tracing.RuntimeCodex, input.AgentName, template.Namespace, input.Root.ResolvedModelConfig)

	provider, providerEnvironment, egress, err := c.compileProvider(ctx, input.Root.ResolvedModelConfig)
	if err != nil {
		return nil, err
	}
	skills, err := translator.CompileSkillResources(input.Root.Template)
	if err != nil {
		return nil, err
	}
	mcp, err := c.compileMCP(ctx, input.Root.Template.Namespace, input.Root.MCPTools)
	if err != nil {
		return nil, err
	}
	if err := translator.ValidateHarnessEnvironment(input.Harness); err != nil {
		return nil, err
	}
	environment := append(providerEnvironment, mcp.environment...)
	environment = append(environment, translator.RuntimeEnvironment(c.settings)...)
	for _, variable := range input.Harness.Spec.Env {
		_, reserved := ownedEnvironment[variable.Name]
		if reserved || strings.HasPrefix(variable.Name, mcpCredentialPrefix) {
			return nil, translator.NewValidationError("Harness env %q conflicts with Codex's compiled configuration", variable.Name)
		}
		environment = append(environment, corev1.EnvVar{Name: variable.Name, Value: variable.Value})
	}

	agents, err := compileAgents(input.Root)
	if err != nil {
		return nil, err
	}
	cfg := codexconfig.Production(model.Spec.Model, input.Root.Instruction)
	if model.Spec.Provider == v1alpha3.ModelProviderOpenAI {
		cfg.ReasoningEffort = string(ptr.Deref(model.Spec.OpenAI.ReasoningEffort, ""))
	}
	cfg.Workspace = input.Workspace
	cfg.Provider, cfg.Agents, cfg.MCPServers = provider, agents, mcp.servers
	cfg.RuntimeTelemetry = runtimeTelemetry
	cfg.ControlPlaneURL = c.settings.GetControlPlaneUrl()
	cfg.MaxContentLength = c.settings.MaxContentLength // Preserve unset versus unlimited.
	cfg.LogLevel = c.settings.GetLogging().GetLevel()
	if traceConfig.Enabled || logConfig.Enabled {
		cfg.Telemetry = &codexconfig.Telemetry{CaptureContent: telemetryConfig.Runtime.CaptureContent}
		if traceConfig.Enabled {
			cfg.Telemetry.Traces = &codexconfig.OTLPExporter{Endpoint: traceConfig.Endpoint, Protocol: traceConfig.Protocol}
		}
		if logConfig.Enabled {
			cfg.Telemetry.Logs = &codexconfig.OTLPExporter{Endpoint: logConfig.Endpoint, Protocol: logConfig.Protocol}
		}
	}
	if len(skills.Resources.Skills) != 0 || len(skills.Resources.Plugins) != 0 {
		cfg.SkillResources = &skills.Resources
	}
	if err := cfg.Validate(); err != nil {
		return nil, translator.NewValidationError("invalid compiled Codex configuration: %v", err)
	}
	configJSON, err := json.Marshal(cfg)
	if err != nil {
		return nil, fmt.Errorf("marshal Codex config: %w", err)
	}
	card, err := pbconv.ToProtoAgentCard(translator.ManagedAgentCard(input.AgentName, input.Root.Template))
	if err != nil {
		return nil, fmt.Errorf("convert Codex agent card: %w", err)
	}
	provenance, err := c.buildProvenance(ctx, input, environment)
	if err != nil {
		return nil, fmt.Errorf("build Codex revision provenance: %w", err)
	}
	environment, credentials, tokenPassthroughTargets, err := translator.CompileCredentials(input, nil, environment)
	if err != nil {
		return nil, err
	}
	egress = append(egress, skills.Egress...)
	egress = append(egress, mcp.egress...)
	egress = append(egress, telemetryConfig.Destinations(environment)...)
	egress = append(egress, c.settings.GetControlPlaneUrl())
	slices.Sort(egress)
	egress = slices.Compact(egress)
	return &translator.CompileResult{
		Revision: translator.Revision{
			ControlPlaneURL: c.settings.GetControlPlaneUrl(),
			Namespace:       template.Namespace,
			SkillImages:     skills.Images,
			Environment:     environment, ConfigJSON: configJSON, AgentCard: card,
			SnapshotLocation:        harness.Spec.Substrate.SnapshotPolicy.Location,
			TokenPassthroughTargets: tokenPassthroughTargets, Credentials: credentials, Provenance: provenance, EgressDestinations: egress,
		},
		Warnings:          mcp.warnings,
		CatalogReferences: translator.CatalogReferencesOf(input.Root),
	}, nil
}

func (c *Compiler) compileProvider(ctx context.Context, resolved *translator.ResolvedModelConfig) (codexconfig.Provider, []corev1.EnvVar, []string, error) {
	if resolved.CatalogModel != "" {
		return gatewayProvider()
	}
	model := resolved.Config
	var credential corev1.EnvVar
	if translator.ModelGatewayCredential(model.Spec) != "" {
		var err error
		credential, err = translator.GatewayCredentialEnvironment(resolved)
		if err != nil {
			return codexconfig.Provider{}, nil, nil, err
		}
	}
	switch model.Spec.Provider {
	case v1alpha3.ModelProviderOpenAI:
		if model.Spec.OpenAI == nil || model.Spec.OpenAI.APIFormat == nil || *model.Spec.OpenAI.APIFormat != v1alpha3.OpenAIAPIFormatResponses {
			return codexconfig.Provider{}, nil, nil, translator.NewValidationError("Codex OpenAI requires openAI.apiFormat responses")
		}
		options := *model.Spec.OpenAI
		baseURL := strings.TrimSpace(options.BaseURL)
		options.BaseURL, options.APIFormat, options.ReasoningEffort = "", nil, nil
		if !reflect.DeepEqual(options, v1alpha3.OpenAIConfig{}) {
			return codexconfig.Provider{}, nil, nil, translator.NewValidationError("Codex does not support OpenAI provider options beyond baseUrl, apiFormat responses, and reasoningEffort")
		}
		if translator.ModelGatewayCredential(model.Spec) == "" {
			if err := c.requireSecretKey(ctx, model.Namespace, model.Spec.APIKeySecret, model.Spec.APIKeySecretKey); err != nil {
				return codexconfig.Provider{}, nil, nil, err
			}
			credential = secretEnvironment(openAIAPIKeyEnv, model.Spec.APIKeySecret, model.Spec.APIKeySecretKey)
		}
		provider := codexconfig.Provider{Name: "openai", BaseURL: baseURL}
		egress := []string{"https://api.openai.com:443"}
		if baseURL != "" {
			host, err := absoluteHTTPOrigin(baseURL)
			if err != nil {
				return codexconfig.Provider{}, nil, nil, translator.NewValidationError("Codex OpenAI baseUrl %v", err)
			}
			egress = []string{host}
		}
		return provider, []corev1.EnvVar{credential}, egress, nil
	case v1alpha3.ModelProviderBedrock:
		if model.Spec.Bedrock == nil || strings.TrimSpace(model.Spec.Bedrock.Region) == "" {
			return codexconfig.Provider{}, nil, nil, translator.NewValidationError("Codex Bedrock requires bedrock.region")
		}
		options := *model.Spec.Bedrock
		region := strings.TrimSpace(options.Region)
		if !strings.HasPrefix(model.Spec.Model, "gpt-") {
			return codexconfig.Provider{}, nil, nil, translator.NewValidationError("Codex Bedrock supports only OpenAI gpt-* model IDs")
		}
		options.Region = ""
		if options.CacheTTL == "5m" {
			options.CacheTTL = ""
		}
		if !reflect.DeepEqual(options, v1alpha3.BedrockConfig{}) {
			return codexconfig.Provider{}, nil, nil, translator.NewValidationError("Codex does not support Bedrock provider options beyond region")
		}
		if model.Spec.APIKeySecret == "" || model.Spec.APIKeySecretKey != "" {
			return codexconfig.Provider{}, nil, nil, translator.NewValidationError("Codex Bedrock requires apiKeySecret and an empty apiKeySecretKey")
		}
		secret, err := c.secret(ctx, model.Namespace, model.Spec.APIKeySecret)
		if err != nil {
			return codexconfig.Provider{}, nil, nil, err
		}
		environment := []corev1.EnvVar{{Name: awsRegionEnv, Value: region}}
		if len(secret.Data[awsBedrockTokenEnv]) != 0 {
			environment = append(environment, secretEnvironment(awsBedrockTokenEnv, secret.Name, awsBedrockTokenEnv))
		} else {
			for _, key := range []string{awsAccessKeyEnv, awsSecretKeyEnv} {
				if len(secret.Data[key]) == 0 {
					return codexconfig.Provider{}, nil, nil, translator.NewValidationError("Codex Bedrock Secret %q requires %s and %s, or %s", secret.Name, awsAccessKeyEnv, awsSecretKeyEnv, awsBedrockTokenEnv)
				}
				environment = append(environment, secretEnvironment(key, secret.Name, key))
			}
			if len(secret.Data[awsSessionTokenEnv]) != 0 {
				environment = append(environment, secretEnvironment(awsSessionTokenEnv, secret.Name, awsSessionTokenEnv))
			}
		}
		return codexconfig.Provider{Name: "amazon-bedrock"}, environment, []string{models.BedrockRuntimeOrigin(region) + ":443"}, nil
	default:
		return codexconfig.Provider{}, nil, nil, translator.NewValidationError("Codex does not support ModelConfig provider %q", model.Spec.Provider)
	}
}

// gatewayProvider points Codex at the egress gateway, which holds the provider key and
// serves the Responses API that Codex speaks. Codex appends /responses to the base URL
// and requires a key, so it is given the placeholder.
func gatewayProvider() (codexconfig.Provider, []corev1.EnvVar, []string, error) {
	origin, err := absoluteHTTPOrigin(translator.GatewayModelBaseURL)
	if err != nil {
		return codexconfig.Provider{}, nil, nil, fmt.Errorf("catalog model base URL %w", err)
	}
	return codexconfig.Provider{Name: "openai", BaseURL: translator.GatewayModelBaseURL},
		[]corev1.EnvVar{{Name: openAIAPIKeyEnv, Value: translator.CredentialPlaceholder}}, []string{origin}, nil
}

func compileAgents(root *translator.AgentInput) (map[string]codexconfig.Agent, error) {
	if len(root.Shared) == 0 {
		return nil, nil
	}
	agents := make(map[string]codexconfig.Agent, len(root.Shared))
	for _, binding := range root.Shared {
		child := binding.Agent
		if child == nil || child.Template == nil || child.ResolvedModelConfig == nil || child.ResolvedModelConfig.Config == nil {
			return nil, fmt.Errorf("codex Shared agent %q is not fully resolved", binding.Name)
		}
		if len(child.MCPTools) != 0 || len(child.Shared) != 0 || len(child.Template.Spec.Tools) != 0 || len(child.Template.Spec.Skills) != 0 || len(child.Template.Spec.Plugins) != 0 {
			return nil, translator.NewValidationError("Codex Shared agent %q cannot contain tools, skills, plugins, or nested agents", binding.Name)
		}
		if !sameProviderConfiguration(root.ResolvedModelConfig.Config.Spec, child.ResolvedModelConfig.Config.Spec) || !translator.SameModelCredentials(root.ResolvedModelConfig.Config, child.ResolvedModelConfig.Config) {
			return nil, translator.NewValidationError("Codex Shared agent %q must use the root provider and authentication configuration", binding.Name)
		}
		if _, exists := agents[binding.Name]; exists {
			return nil, translator.NewValidationError("duplicate Codex Shared agent name %q", binding.Name)
		}
		agents[binding.Name] = codexconfig.Agent{Description: binding.Description, Instruction: child.Instruction, Model: child.ResolvedModelConfig.Config.Spec.Model}
	}
	return agents, nil
}

func sameProviderConfiguration(root, child v1alpha3.ModelConfigSpec) bool {
	root.Model, child.Model = "", ""
	root.AllowedNamespaces, child.AllowedNamespaces = nil, nil
	return reflect.DeepEqual(root, child)
}

func (c *Compiler) requireSecretKey(ctx context.Context, namespace, name, key string) error {
	if name == "" || key == "" {
		return translator.NewValidationError("Codex OpenAI requires apiKeySecret and apiKeySecretKey")
	}
	secret, err := c.secret(ctx, namespace, name)
	if err != nil {
		return err
	}
	if len(secret.Data[key]) == 0 {
		return translator.NewValidationError("Codex credential Secret %q does not contain a non-empty key %q", name, key)
	}
	return nil
}

func (c *Compiler) secret(ctx context.Context, namespace, name string) (*corev1.Secret, error) {
	secret := krt.FetchOne(c.ctx, c.collections.Secrets, krt.FilterObjectName(types.NamespacedName{Namespace: namespace, Name: name}))
	if secret == nil {
		return nil, fmt.Errorf("read Codex credential Secret %q: not found", name)
	}
	return *secret, nil
}

func secretEnvironment(environmentName, secretName, key string) corev1.EnvVar {
	return corev1.EnvVar{Name: environmentName, ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{
		LocalObjectReference: corev1.LocalObjectReference{Name: secretName}, Key: key,
	}}}
}

func absoluteHTTPOrigin(raw string) (string, error) {
	parsed, err := url.Parse(raw)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Hostname() == "" || parsed.User != nil || parsed.Fragment != "" {
		return "", fmt.Errorf("must be an absolute HTTP(S) URL without credentials or fragment")
	}
	return egress.Origin(parsed), nil
}

type provenanceEntry struct {
	APIVersion string    `json:"apiVersion"`
	Kind       string    `json:"kind"`
	Name       string    `json:"name"`
	Key        string    `json:"key,omitempty"`
	UID        types.UID `json:"uid"`
	Generation int64     `json:"generation,omitempty"`
	Hash       string    `json:"hash"`
}

func (c *Compiler) buildProvenance(ctx context.Context, input *translator.HarnessInput, environment []corev1.EnvVar) ([]byte, error) {
	var entries []provenanceEntry
	// The Harness is always a standalone resource. Inline template configuration
	// is recorded by the enclosing Agent provenance below.
	entries = append(entries, objectProvenance(v1alpha3.GroupVersion.String(), "Harness", input.Harness.Name, input.Harness.Source.UID, input.Harness.Source.Generation, input.Harness.Spec))
	seenObjects := map[string]struct{}{}
	addObject := func(kind, name string, uid types.UID, generation int64, value any) {
		identity := kind + "\x00" + name
		if _, ok := seenObjects[identity]; !ok {
			seenObjects[identity] = struct{}{}
			entries = append(entries, objectProvenance(v1alpha3.GroupVersion.String(), kind, name, uid, generation, value))
		}
	}
	configMaps := map[types.NamespacedName]struct{}{}
	var addAgent func(*translator.AgentInput)
	addAgent = func(agent *translator.AgentInput) {
		model := agent.ResolvedModelConfig.Config
		if source := agent.Template.Source; source != nil {
			addObject("AgentTemplate", source.Name, source.UID, source.Generation, agent.Template.Spec)
		}
		addObject("ModelConfig", model.Namespace+"/"+model.Name, model.UID, model.Generation, model.Spec)
		if agent.Template.Spec.SystemPromptFrom != nil {
			configMaps[types.NamespacedName{Namespace: input.Harness.Namespace, Name: agent.Template.Spec.SystemPromptFrom.Name}] = struct{}{}
		}
		if agent.Template.Spec.PromptTemplate != nil {
			for _, source := range agent.Template.Spec.PromptTemplate.DataSources {
				configMaps[types.NamespacedName{Namespace: input.Harness.Namespace, Name: source.Name}] = struct{}{}
			}
		}
		for _, tool := range agent.MCPTools {
			if tool.Server != nil {
				identity := "RemoteMCPServer\x00" + tool.Server.Namespace + "/" + tool.Server.Name
				if _, ok := seenObjects[identity]; !ok {
					seenObjects[identity] = struct{}{}
					entries = append(entries, objectProvenance(v1alpha3.GroupVersion.String(), "RemoteMCPServer", tool.Server.Namespace+"/"+tool.Server.Name, tool.Server.UID, tool.Server.Generation, tool.Server.Spec))
				}
				for _, header := range tool.Server.Spec.HeadersFrom {
					if header.ValueFrom != nil && header.ValueFrom.Type == v1alpha3.ConfigMapValueSource {
						configMaps[types.NamespacedName{Namespace: tool.Server.Namespace, Name: header.ValueFrom.Name}] = struct{}{}
					}
				}
			}
		}
		for _, child := range agent.Shared {
			addAgent(child.Agent)
		}
	}
	addAgent(input.Root)
	for name := range configMaps {
		configMap := krt.FetchOne(c.ctx, c.collections.ConfigMaps, krt.FilterObjectName(name))
		if configMap == nil {
			return nil, fmt.Errorf("ConfigMap %q not found", name)
		}
		entries = append(entries, objectProvenance("v1", "ConfigMap", name.String(), (*configMap).UID, (*configMap).Generation, (*configMap).Data))
	}
	slices.SortFunc(entries, func(a, b provenanceEntry) int {
		return strings.Compare(a.APIVersion+"\x00"+a.Kind+"\x00"+a.Name+"\x00"+a.Key, b.APIVersion+"\x00"+b.Kind+"\x00"+b.Name+"\x00"+b.Key)
	})
	return json.Marshal(entries)
}

func objectProvenance(apiVersion, kind, name string, uid types.UID, generation int64, content any) provenanceEntry {
	raw, _ := json.Marshal(content)
	hash := sha256.Sum256(raw)
	return provenanceEntry{APIVersion: apiVersion, Kind: kind, Name: name, UID: uid, Generation: generation, Hash: fmt.Sprintf("%x", hash[:])}
}

var _ translator.HarnessCompiler = (*Compiler)(nil)
