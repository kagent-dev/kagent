package adkconfig

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"google.golang.org/protobuf/encoding/protojson"
	"istio.io/istio/pkg/kube/krt"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"

	runtimeconfig "github.com/kagent-dev/kagent/go/adk/pkg/config"
	"github.com/kagent-dev/kagent/go/adk/pkg/models"
	configv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/config/v1"
	"github.com/kagent-dev/kagent/go/api/v1alpha3"
	"github.com/kagent-dev/kagent/go/core/internal/egress"
	"github.com/kagent-dev/kagent/go/core/internal/translator"
)

// provenanceEntry records a non-secret Kubernetes input to a compiled revision.
type provenanceEntry struct {
	APIVersion string    `json:"apiVersion"`
	Kind       string    `json:"kind"`
	Name       string    `json:"name"`
	Key        string    `json:"key,omitempty"`
	UID        types.UID `json:"uid"`
	Generation int64     `json:"generation,omitempty"`
	Hash       string    `json:"hash"`
}

// Builder assembles resolved inputs into an ADK agent configuration.
type Builder struct {
	ctx         krt.HandlerContext
	collections translator.Collections
}

// NewBuilder constructs an ADK configuration builder.
func NewBuilder(ctx krt.HandlerContext, collections translator.Collections) *Builder {
	return &Builder{ctx: ctx, collections: collections}
}

type Result struct {
	Config      *configv1.ADKAgentConfig
	Models      []*translator.ResolvedModelConfig
	Templates   []*translator.TemplateConfiguration
	Environment []corev1.EnvVar
	Egress      []string
	SkillImages []translator.SkillImage
	MCPTools    []translator.ResolvedMCPTool
}

// HarnessEnvironment converts portable Harness environment entries to Pod environment variables.
func HarnessEnvironment(harness *translator.HarnessConfiguration) []corev1.EnvVar {
	environment := make([]corev1.EnvVar, 0, len(harness.Spec.Env))
	for _, value := range harness.Spec.Env {
		environment = append(environment, corev1.EnvVar{Name: value.Name, Value: value.Value})
	}
	return environment
}

// Build returns the complete ADK configuration shared by kagent and BYO.
// Runtime policy belongs to the root runner; shared subagents contribute only
// agent behavior and use that runner's session store.
func (c *Builder) Build(ctx context.Context, input *translator.HarnessInput) (*Result, error) {
	if input.Harness.Spec.Kagent != nil {
		if err := requireModels(input.Root); err != nil {
			return nil, err
		}
	}
	result, err := c.compileAgent(ctx, input.Root)
	if err != nil {
		return nil, err
	}
	if input.Harness.Spec.Kagent != nil {
		if err := applyOutputSchema(result.Config, input.OutputSchema); err != nil {
			return nil, err
		}
		if err := c.applyCompaction(result, input.Harness, input.Root.Template); err != nil {
			return nil, err
		}
		if err := c.applyMemory(result, input.Harness); err != nil {
			return nil, err
		}
	}
	// The Python runtime needs an async SQLite driver; the Go runtime accepts
	// this URL and strips the driver before opening the same durable database.
	result.Config.SessionDbUrl = "sqlite+aiosqlite:////data/sessions.db"
	return result, nil
}

func (c *Builder) compileAgent(ctx context.Context, input *translator.AgentInput) (*Result, error) {
	modelRuntime := &modelRuntime{}
	var modelConfig *v1alpha3.ModelConfig
	if input.ResolvedModelConfig != nil {
		modelConfig = input.ResolvedModelConfig.Config
		var err error
		modelRuntime, err = resolveModel(input.ResolvedModelConfig)
		if err != nil {
			return nil, fmt.Errorf("render ModelConfig %q: %w", modelConfig.Name, err)
		}
	}
	if modelRuntime.HasUnsupportedVolumes {
		return nil, translator.NewValidationError("ModelConfig requires volume mounts unsupported by Substrate ActorTemplate")
	}
	stream := new(true)
	if modelConfig != nil && modelConfig.Spec.Stream != nil {
		stream = modelConfig.Spec.Stream
	}
	cfg := &configv1.ADKAgentConfig{Model: modelRuntime.Model, Description: input.Template.Spec.Description, Instruction: input.Instruction, Stream: stream}
	plugins, err := translator.CompileSkillResources(input.Template)
	if err != nil {
		return nil, err
	}
	if len(plugins.Resources.Skills) > 0 || len(plugins.Resources.Plugins) > 0 {
		cfg.AgentPlugins = runtimeconfig.PluginConfig(plugins.Resources)
	}
	for _, tool := range input.MCPTools {
		headers, credentialEnv, err := c.resolveAgentTemplateHeaders(ctx, tool.Server.Namespace, tool.Server.Spec.HeadersFrom)
		if err != nil {
			return nil, fmt.Errorf("resolve %s %q: %w", tool.Binding.Server.GroupKind().Kind, tool.Binding.Server.Name, err)
		}
		server := tool.Server.DeepCopy()
		server.Spec.HeadersFrom = nil
		if err := c.addRemoteMCPServer(cfg, server, tool.Binding.Tools, tool.Binding.RequireApproval, headers); err != nil {
			return nil, fmt.Errorf("compile %s %q: %w", tool.Binding.Server.GroupKind().Kind, tool.Binding.Server.Name, err)
		}
		modelRuntime.Environment = append(modelRuntime.Environment, credentialEnv...)
	}
	result := &Result{
		MCPTools: slices.Clone(input.MCPTools), Config: cfg, Templates: []*translator.TemplateConfiguration{input.Template},
		Environment: modelRuntime.Environment,
		Egress:      append(agentConfigDestinations(cfg, input.ResolvedModelConfig, modelRuntime.Model), plugins.Egress...),
		SkillImages: plugins.Images,
	}
	if modelConfig != nil {
		result.Models = []*translator.ResolvedModelConfig{input.ResolvedModelConfig}
	}
	for _, binding := range input.Shared {
		child, err := c.compileAgent(ctx, binding.Agent)
		if err != nil {
			return nil, err
		}
		child.Config.Name, child.Config.Description = binding.Name, binding.Description
		// Handoff is the default and stays unset, so existing revisions do not change.
		if binding.Mode == v1alpha3.SubAgentModeAsTool {
			child.Config.Mode = configv1.ADKAgentMode_ADK_AGENT_MODE_AS_TOOL
		}
		cfg.SubAgents = append(cfg.SubAgents, child.Config)
		result.MCPTools = append(result.MCPTools, child.MCPTools...)
		result.Models = append(result.Models, child.Models...)
		result.Templates = append(result.Templates, child.Templates...)
		result.Environment = append(result.Environment, child.Environment...)
		result.Egress = append(result.Egress, child.Egress...)
		result.SkillImages = append(result.SkillImages, child.SkillImages...)
	}
	return result, nil
}

// BuildProvenance records every Kubernetes input that can change the compiled
// runtime. Sorting makes the JSON stable across map iteration order.
func (c *Builder) BuildProvenance(ctx context.Context, harness *translator.HarnessConfiguration, compiled *Result) ([]byte, error) {
	templates, models := compiled.Templates, compiled.Models
	var entries []provenanceEntry
	// The Harness is always a standalone resource. Inline template configuration
	// is recorded by the enclosing Agent provenance below.
	entries = append(entries, objectProvenance(v1alpha3.GroupVersion.String(), "Harness", harness.Name, harness.Source.UID, harness.Source.Generation, harness.Spec))
	configMaps := map[string]struct{}{}
	for _, template := range templates {
		if template.Source != nil {
			entries = append(entries, objectProvenance(v1alpha3.GroupVersion.String(), "AgentTemplate", template.Name, template.Source.UID, template.Source.Generation, template.Spec))
		}
		if template.Spec.SystemPromptFrom != nil {
			configMaps[template.Spec.SystemPromptFrom.Name] = struct{}{}
		}
		if template.Spec.OutputSchemaFrom != nil {
			configMaps[template.Spec.OutputSchemaFrom.Name] = struct{}{}
		}
		if template.Spec.PromptTemplate != nil {
			for _, source := range template.Spec.PromptTemplate.DataSources {
				configMaps[source.Name] = struct{}{}
			}
		}
	}
	for _, resolved := range models {
		model := resolved.Config
		entries = append(entries, objectProvenance(v1alpha3.GroupVersion.String(), "ModelConfig", model.Namespace+"/"+model.Name, model.UID, model.Generation, model.Spec))
	}
	for name := range configMaps {
		fetched := krt.FetchOne(c.ctx, c.collections.ConfigMaps, krt.FilterObjectName(types.NamespacedName{Namespace: harness.Namespace, Name: name}))
		if fetched == nil {
			return nil, fmt.Errorf("config map %q not found", name)
		}
		configMap := *fetched
		entries = append(entries, objectProvenance("v1", "ConfigMap", name, configMap.UID, configMap.Generation, configMap.Data))
	}
	for _, tool := range compiled.MCPTools {
		server := tool.Server
		entries = append(entries, objectProvenance(v1alpha3.GroupVersion.String(), "RemoteMCPServer", server.Namespace+"/"+server.Name, server.UID, server.Generation, server.Spec))
		for _, header := range server.Spec.HeadersFrom {
			if header.ValueFrom == nil || header.ValueFrom.Type != v1alpha3.ConfigMapValueSource {
				continue
			}
			key := types.NamespacedName{Namespace: server.Namespace, Name: header.ValueFrom.Name}
			found := krt.FetchOne(c.ctx, c.collections.ConfigMaps, krt.FilterObjectName(key))
			if found == nil {
				return nil, fmt.Errorf("ConfigMap %q not found", key)
			}
			cm := *found
			entries = append(entries, objectProvenance("v1", "ConfigMap", key.String(), cm.UID, cm.Generation, cm.Data))
		}
	}
	slices.SortFunc(entries, func(a, b provenanceEntry) int {
		return strings.Compare(a.APIVersion+"\x00"+a.Kind+"\x00"+a.Name+"\x00"+a.Key, b.APIVersion+"\x00"+b.Kind+"\x00"+b.Name+"\x00"+b.Key)
	})
	entries = slices.Compact(entries)
	return json.Marshal(entries)
}

// objectProvenance hashes the relevant object content rather than relying
// on generation alone, which is not available or meaningful for every input.
func objectProvenance(apiVersion, kind, name string, uid types.UID, generation int64, content any) provenanceEntry {
	raw, _ := json.Marshal(content)
	hash := sha256.Sum256(raw)
	return provenanceEntry{APIVersion: apiVersion, Kind: kind, Name: name, UID: uid, Generation: generation, Hash: fmt.Sprintf("%x", hash[:])}
}

// resolveAgentTemplateHeaders keeps Secret values out of serialized agent
// config. The runtime expands __KAGENT_ENV[...]__ from the corresponding
// Secret-backed environment variable when it constructs the MCP request.
func (c *Builder) resolveAgentTemplateHeaders(ctx context.Context, namespace string, refs []v1alpha3.ValueRef) (map[string]string, []corev1.EnvVar, error) {
	headers := make(map[string]string, len(refs))
	var environment []corev1.EnvVar
	for _, ref := range refs {
		if ref.ValueFrom == nil || ref.ValueFrom.Type != v1alpha3.SecretValueSource {
			name, value, err := c.resolveValueRef(ctx, namespace, ref)
			if err != nil {
				return nil, nil, err
			}
			headers[name] = value
			continue
		}
		if err := translator.ValidateSecretKey(c.ctx, c.collections, namespace, ref.ValueFrom.Name, ref.ValueFrom.Key); err != nil {
			return nil, nil, err
		}
		selector := &corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: ref.ValueFrom.Name}, Key: ref.ValueFrom.Key}
		sum := sha256.Sum256([]byte(namespace + "\x00" + selector.Name + "\x00" + selector.Key))
		envName := "KAGENT_CREDENTIAL_" + strings.ToUpper(fmt.Sprintf("%x", sum[:8]))
		headers[ref.Name] = "__KAGENT_ENV[" + envName + "]__"
		environment = append(environment, corev1.EnvVar{Name: envName, ValueFrom: &corev1.EnvVarSource{SecretKeyRef: selector}})
	}
	return headers, environment, nil
}

func (c *Builder) resolveValueRef(ctx context.Context, namespace string, ref v1alpha3.ValueRef) (string, string, error) {
	if ref.ValueFrom == nil {
		return ref.Name, ref.Value, nil
	}
	if ref.ValueFrom.Type != v1alpha3.ConfigMapValueSource {
		return "", "", fmt.Errorf("unsupported value source type %q", ref.ValueFrom.Type)
	}
	fetched := krt.FetchOne(c.ctx, c.collections.ConfigMaps, krt.FilterObjectName(types.NamespacedName{Namespace: namespace, Name: ref.ValueFrom.Name}))
	if fetched == nil {
		return "", "", fmt.Errorf("config map %q not found", ref.ValueFrom.Name)
	}
	configMap := *fetched
	value, found := configMap.Data[ref.ValueFrom.Key]
	if !found {
		return "", "", fmt.Errorf("config map %q does not contain key %q", ref.ValueFrom.Name, ref.ValueFrom.Key)
	}
	return ref.Name, value, nil
}

// agentTemplateCard describes the runtime-local A2A server. Substrate routes
// DedupeEnv preserves first-seen ordering but gives the last value for a name
// precedence, matching how compiler layers are applied.
func DedupeEnv(values []corev1.EnvVar) []corev1.EnvVar {
	result := make([]corev1.EnvVar, 0, len(values))
	index := map[string]int{}
	for _, value := range values {
		if i, ok := index[value.Name]; ok {
			result[i] = value
			continue
		}
		index[value.Name] = len(result)
		result = append(result, value)
	}
	return result
}

// agentConfigDestinations extracts the network allowlist required by the
// resolved model and MCP configuration. Provider defaults are included when
// no explicit endpoint appears in the serialized model.
func agentConfigDestinations(cfg *configv1.ADKAgentConfig, resolved *translator.ResolvedModelConfig, model *configv1.ADKModelConfig) []string {
	destinations := make([]string, 0, len(cfg.HttpTools)+len(cfg.SseTools)+1)
	for _, tool := range cfg.HttpTools {
		destinations = appendURLOrigin(destinations, tool.Params.Url)
	}
	for _, tool := range cfg.SseTools {
		destinations = appendURLOrigin(destinations, tool.Params.Url)
	}
	modelJSON, _ := protojson.Marshal(model)
	var values any
	if json.Unmarshal(modelJSON, &values) == nil {
		destinations = appendURLValues(destinations, values)
	}
	// A catalog model is called only at the gateway's address, which the walk above
	// found. It borrows a provider's wire format, not the provider's own host.
	if resolved == nil || resolved.Config == nil || resolved.CatalogModel != "" {
		slices.Sort(destinations)
		return slices.Compact(destinations)
	}
	modelConfig := resolved.Config
	switch modelConfig.Spec.Provider {
	case v1alpha3.ModelProviderOpenAI:
		// The custom baseUrl (if configured) is already extracted from the
		// serialized model by appendURLValues above. Only add the public default
		// when no explicit baseUrl is configured.
		if modelConfig.Spec.OpenAI == nil || modelConfig.Spec.OpenAI.BaseURL == "" {
			destinations = append(destinations, "https://api.openai.com:443")
		}
	case v1alpha3.ModelProviderAnthropic:
		// The custom baseUrl (if configured) is already extracted from the
		// serialized model by appendURLValues above. Only add the public default
		// when no explicit baseUrl is configured.
		if modelConfig.Spec.Anthropic == nil || modelConfig.Spec.Anthropic.BaseURL == "" {
			destinations = append(destinations, "https://api.anthropic.com:443")
		}
	case v1alpha3.ModelProviderGemini:
		if modelConfig.Spec.Gemini == nil || ptr.Deref(modelConfig.Spec.Gemini.BaseURL, "") == "" {
			destinations = append(destinations, "https://generativelanguage.googleapis.com:443")
		}
	case v1alpha3.ModelProviderMistral:
		if mistral := modelConfig.Spec.Mistral; mistral == nil || mistral.BaseURL == nil || *mistral.BaseURL == "" {
			destinations = append(destinations, "https://api.mistral.ai:443")
		}
	case v1alpha3.ModelProviderBedrock:
		// Bedrock's endpoint is derived from the region, which is not part of
		// the serialized model, so the walk above never sees it. The bearer
		// token is bound to this origin in CompileCredentials; without the
		// matching allowlist entry CanonicalAccess rejects the credential and
		// the revision cannot be admitted.
		if bedrock := modelConfig.Spec.Bedrock; bedrock != nil {
			destinations = append(destinations, models.BedrockRuntimeOrigin(bedrock.Region)+":443")
		}
	case v1alpha3.ModelProviderOllama:
		// Ollama's endpoint is the provider's own field and is not part of the
		// serialized model, so the walk above never sees it. Unlike the
		// providers above there is no default to fall back on: the host is the
		// operator's, so it has to be read from the spec.
		if ollama := modelConfig.Spec.Ollama; ollama != nil {
			if ollama.Host != "" {
				destinations = appendURLOrigin(destinations, withDefaultScheme(ollama.Host))
			}
			// A cloud model with a key and no explicit host reaches
			// api.ollama.com, so the agent needs that host allowed or the call
			// is denied by egress policy. The condition is shared with the key
			// reference and credential binding (models.OllamaReachesCloud).
			//
			// This used to add the host whenever a cloud model had any key,
			// ignoring the operator's host. That over-allowed egress: with a
			// host set the request goes to that host, so api.ollama.com never
			// needs to be reachable.
			hasCredential := modelConfig.Spec.APIKeySecret != "" || ptr.Deref(modelConfig.Spec.TokenPassthrough, false) || translator.ModelGatewayCredential(modelConfig.Spec) != ""
			if models.OllamaReachesCloud(modelConfig.Spec.Model, ollama.Host, hasCredential) {
				destinations = append(destinations, "https://api.ollama.com:443")
			}
		}
	}
	slices.Sort(destinations)
	return slices.Compact(destinations)
}

// withDefaultScheme makes a bare host:port an absolute URL. The Ollama host
// field accepts either form, but net/url reads the bare one as a scheme, so a
// caller that wants a hostname from it has to normalize first.
//
// A bare host defaults to http, which is right for a daemon (host:port on a
// private address). It is wrong for ollama.com's API, which serves HTTPS only:
// Cloudflare answers the http form with a redirect, and Go turns a 301 into a
// GET, so the POST /api/chat that should carry the request comes back 405
// Method Not Allowed. The cloud endpoint therefore has to be normalized to
// https here, which is what the runtime's own copy of this does — the two
// disagreed, and the actor was pinned to http://api.ollama.com.
func withDefaultScheme(host string) string {
	if strings.HasPrefix(host, "http://") || strings.HasPrefix(host, "https://") {
		return host
	}
	if models.IsOllamaCloudEndpoint(host) {
		return "https://" + host
	}
	return "http://" + host
}

// appendURLValues walks serialized provider config because endpoint fields are
// provider-specific but all URLs reduce to HTTP(S) origins.
func appendURLValues(destinations []string, value any) []string {
	switch value := value.(type) {
	case string:
		return appendURLOrigin(destinations, value)
	case []any:
		for _, item := range value {
			destinations = appendURLValues(destinations, item)
		}
	case map[string]any:
		for _, item := range value {
			destinations = appendURLValues(destinations, item)
		}
	}
	return destinations
}

func appendURLOrigin(destinations []string, raw string) []string {
	parsed, err := url.Parse(raw)
	if err == nil && parsed.Hostname() != "" {
		return append(destinations, egress.Origin(parsed))
	}
	return destinations
}
