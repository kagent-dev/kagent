package translator

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"

	"istio.io/istio/pkg/kube/krt"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"

	configv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/config/v1"
	"github.com/kagent-dev/kagent/go/api/v1alpha3"
)

// Compiler resolves public API objects into a complete, immutable runtime
// revision. It owns the translation boundary from API objects to runtime inputs.
type Compiler struct {
	ctx              krt.HandlerContext
	collections      Collections
	harnessCompilers map[HarnessType]HarnessCompiler
	images           *configv1.HarnessImagesConfig
	settings         *configv1.RuntimeDefaultsConfig
}

// HarnessType identifies the runtime selected by a Harness.
type HarnessType string

// Supported Harness runtime types.
const (
	HarnessTypeKagent HarnessType = "kagent"
	HarnessTypeCodex  HarnessType = "codex"
	HarnessTypeClaude HarnessType = "claude"
	HarnessTypeBYO    HarnessType = "byo"
)

// HarnessCompiler converts resolved, harness-neutral inputs into one runtime
// revision and its user-facing diagnostics.
type HarnessCompiler interface {
	Compile(context.Context, *HarnessInput) (*CompileResult, error)
}

// resolvedTemplateTree is the validated AgentTemplate topology for one Harness.
type resolvedTemplateTree struct {
	Harness *HarnessConfiguration
	Root    *resolvedTemplate
}

// resolvedTemplate is one template and its validated Shared children.
type resolvedTemplate struct {
	Template *TemplateConfiguration
	Shared   []resolvedTemplateBinding
}

// resolvedTemplateBinding preserves the parent-specific identity of a Shared child.
type resolvedTemplateBinding struct {
	Name        string
	Description string
	Mode        v1alpha3.SubAgentMode
	Agent       *resolvedTemplate
}

// HarnessInput contains the Kubernetes inputs needed by a harness compiler.
type HarnessInput struct {
	// AgentName is the runnable identity, independent of inline or referenced inputs.
	AgentName    string
	Harness      *HarnessConfiguration
	Root         *AgentInput
	OutputSchema *ResolvedOutputSchema
	Workspace    *configv1.GitWorkspaceConfig
}

// AgentInput contains resolved Kubernetes inputs for one agent.
type AgentInput struct {
	Template            *TemplateConfiguration
	ResolvedModelConfig *ResolvedModelConfig
	Instruction         string
	MCPTools            []ResolvedMCPTool
	Shared              []AgentInputBinding
}

// ResolvedMCPTool pairs an exact tool allowlist with its resolved server.
type ResolvedMCPTool struct {
	Binding v1alpha3.MCPToolBinding
	Server  *v1alpha3.RemoteMCPServer
}

// AgentInputBinding preserves the parent-specific identity of a compiled child.
type AgentInputBinding struct {
	Name        string
	Description string
	Mode        v1alpha3.SubAgentMode
	Agent       *AgentInput
}

// NewCompiler constructs the runtime compiler.
func NewCompiler(ctx krt.HandlerContext, collections Collections, harnessCompilers map[HarnessType]HarnessCompiler, images *configv1.HarnessImagesConfig, settings *configv1.RuntimeDefaultsConfig) *Compiler {
	return &Compiler{ctx: ctx, collections: collections, harnessCompilers: maps.Clone(harnessCompilers), images: images, settings: settings}
}

// CompileAgent resolves inline or referenced behavior with its referenced
// platform-managed Harness.
func (c *Compiler) CompileAgent(ctx context.Context, agent *v1alpha3.Agent) (*CompileResult, error) {
	if (agent.Spec.Template.Inline == nil) == (agent.Spec.Template.Ref == nil) {
		return nil, NewValidationError("Agent template requires exactly one of inline or ref")
	}
	if agent.Spec.Template.Ref != nil && agent.Spec.Template.Ref.Name == "" {
		return nil, NewValidationError("Agent template ref.name must not be empty")
	}
	if agent.Spec.HarnessRef.Name == "" {
		return nil, NewValidationError("Agent harnessRef.name must not be empty")
	}
	var template *TemplateConfiguration
	if agent.Spec.Template.Inline != nil {
		template = &TemplateConfiguration{Name: agent.Name, Namespace: agent.Namespace, Spec: *agent.Spec.Template.Inline.DeepCopy()}
	} else {
		key := types.NamespacedName{Namespace: agent.Namespace, Name: agent.Spec.Template.Ref.Name}
		found := krt.FetchOne(c.ctx, c.collections.AgentTemplates, krt.FilterObjectName(key))
		if found == nil {
			return nil, fmt.Errorf("resolve AgentTemplate %q: not found", key)
		}
		template = templateConfiguration(*found)
	}
	harnessKey := types.NamespacedName{Namespace: agent.Namespace, Name: agent.Spec.HarnessRef.Name}
	foundHarness := krt.FetchOne(c.ctx, c.collections.Harnesses, krt.FilterObjectName(harnessKey))
	if foundHarness == nil {
		return nil, fmt.Errorf("resolve Harness %q: not found", harnessKey)
	}
	harness := harnessConfiguration(*foundHarness)
	result, err := c.compileConfiguration(ctx, agent, harness, template)
	if err != nil {
		return nil, err
	}
	result.AgentUID = string(agent.UID)
	result.Provenance, err = json.Marshal(struct {
		AgentName string             `json:"agentName"`
		AgentUID  string             `json:"agentUID"`
		Spec      v1alpha3.AgentSpec `json:"spec"`
		Inputs    json.RawMessage    `json:"inputs"`
	}{agent.Name, string(agent.UID), agent.Spec, result.Provenance})
	if err != nil {
		return nil, fmt.Errorf("encode Agent provenance: %w", err)
	}
	return result, nil
}

// compileConfiguration resolves inputs and compiles configuration for the Agent.
// The Agent name owns runtime identity; template and Harness names are provenance.
func (c *Compiler) compileConfiguration(ctx context.Context, agent *v1alpha3.Agent, harness *HarnessConfiguration, template *TemplateConfiguration) (*CompileResult, error) {
	harnessCompiler := c.harnessCompilers[harnessType(harness)]
	if harnessCompiler == nil {
		return nil, NewValidationError("Harness runtime is not supported by any compiler")
	}
	tree, err := c.resolveTree(ctx, harness, template)
	if err != nil {
		return nil, err
	}
	toolImages, err := treeToolchains(tree)
	if err != nil {
		return nil, err
	}
	input, err := c.buildInputs(ctx, tree)
	if err != nil {
		return nil, err
	}
	input.AgentName = agent.Name
	selectedWorkspace := agent.Spec.Workspace
	if selectedWorkspace != nil && len(selectedWorkspace.Repositories) > 0 && harnessType(harness) == HarnessTypeBYO {
		return nil, NewValidationError("BYO Harnesses do not support workspace sources")
	}
	workspace, goldenAccess, err := CompileWorkspace(c.ctx, c.collections.Secrets, agent.Namespace, selectedWorkspace)
	if err != nil {
		return nil, err
	}
	input.Workspace = workspace
	image, err := harnessImage(harness, c.images)
	if err != nil {
		return nil, err
	}
	result, err := harnessCompiler.Compile(ctx, input)
	if err != nil {
		return nil, err
	}
	workerKey := types.NamespacedName{Namespace: harness.Namespace, Name: harness.Spec.Substrate.WorkerPoolRef.Name}
	workerPool := krt.FetchOne(c.ctx, c.collections.WorkerPools, krt.FilterObjectName(workerKey))
	if workerPool == nil {
		return nil, &WorkerPoolNotFoundError{WorkerPool: workerKey}
	}
	result.AgentName = agent.Name
	result.HarnessType = harnessType(harness)
	if workspace != nil {
		result.GoldenAccess = &goldenAccess
	}
	result.Image = image
	result.CPU, result.Memory = harnessLimits(harness, c.settings)
	result.AddCapabilities, result.DropCapabilities = actorCapabilities(harness)
	result.SandboxClass = (*workerPool).Spec.DefaultSandboxClass()
	// Shared agents and plugin selections can contribute the same image.
	// Normalize once after the complete harness configuration has been compiled.
	slices.Sort(result.SkillImages)
	result.SkillImages = slices.Compact(result.SkillImages)
	result.ToolImages = toolImages
	return result, nil
}

// treeToolchains collects the toolchains of the root template and its Shared
// children in declaration order. Shared children run in the parent's runtime,
// so an entry repeated with the same image is mounted once, and the same name
// with a different image has no single mount and is rejected.
func treeToolchains(tree *resolvedTemplateTree) ([]ToolImage, error) {
	var images []ToolImage
	byName := map[string]string{}
	var collect func(*resolvedTemplate) error
	collect = func(agent *resolvedTemplate) error {
		for _, toolchain := range agent.Template.Spec.Toolchains {
			if reference, ok := byName[toolchain.Name]; ok {
				if reference != toolchain.OCI {
					return NewValidationError("toolchain %q names two images: %q and %q", toolchain.Name, reference, toolchain.OCI)
				}
				continue
			}
			byName[toolchain.Name] = toolchain.OCI
			images = append(images, ToolImage{Name: toolchain.Name, Reference: toolchain.OCI})
		}
		for _, binding := range agent.Shared {
			if err := collect(binding.Agent); err != nil {
				return err
			}
		}
		return nil
	}
	if err := collect(tree.Root); err != nil {
		return nil, err
	}
	return images, nil
}

func harnessType(harness *HarnessConfiguration) HarnessType {
	switch {
	case harness.Spec.Kagent != nil:
		return HarnessTypeKagent
	case harness.Spec.Codex != nil:
		return HarnessTypeCodex
	case harness.Spec.Claude != nil:
		return HarnessTypeClaude
	case harness.Spec.BYO != nil:
		return HarnessTypeBYO
	default:
		return ""
	}
}

// actorCapabilities returns the capabilities a Harness adds and drops, each
// sorted and without repeats, so their order in the Harness does not change the
// revision.
func actorCapabilities(harness *HarnessConfiguration) (add, drop []string) {
	securityContext := harness.Spec.SecurityContext
	if securityContext == nil || securityContext.Capabilities == nil {
		return nil, nil
	}
	names := func(capabilities []corev1.Capability) []string {
		if len(capabilities) == 0 {
			return nil
		}
		result := make([]string, 0, len(capabilities))
		for _, capability := range capabilities {
			result = append(result, string(capability))
		}
		slices.Sort(result)
		return slices.Compact(result)
	}
	return names(securityContext.Capabilities.Add), names(securityContext.Capabilities.Drop)
}

// harnessLimits returns the runtime CPU and memory limits a Harness selects,
// using the runtime defaults for any limit it omits.
func harnessLimits(harness *HarnessConfiguration, defaults *configv1.RuntimeDefaultsConfig) (cpu, memory string) {
	cpu, memory = defaults.GetCpu(), defaults.GetMemory()
	if resources := harness.Spec.Resources; resources != nil {
		if resources.CPU != nil {
			cpu = resources.CPU.String()
		}
		if resources.Memory != nil {
			memory = resources.Memory.String()
		}
	}
	return cpu, memory
}

func (c *Compiler) resolveTree(ctx context.Context, harness *HarnessConfiguration, root *TemplateConfiguration) (*resolvedTemplateTree, error) {
	seen, path, names := map[string]struct{}{}, map[string]struct{}{}, map[string]struct{}{}
	var resolve func(*TemplateConfiguration, bool) (*resolvedTemplate, error)
	resolve = func(template *TemplateConfiguration, child bool) (*resolvedTemplate, error) {
		if template.Namespace != harness.Namespace {
			return nil, NewValidationError("Harness and AgentTemplate must be in the same namespace")
		}
		// Inline roots are not references and cannot participate in a resource cycle.
		if template.Source != nil {
			if _, ok := path[template.Name]; ok {
				return nil, NewValidationError("AgentTemplate tool cycle includes %q", template.Name)
			}
			if _, ok := seen[template.Name]; ok {
				return nil, NewValidationError("AgentTemplate %q is referenced more than once in the Shared tree", template.Name)
			}
			seen[template.Name], path[template.Name] = struct{}{}, struct{}{}
			defer delete(path, template.Name)
		}

		resolved := &resolvedTemplate{Template: template}
		for _, tool := range template.Spec.Tools {
			if tool.SubAgent == nil {
				continue
			}
			binding := tool.SubAgent
			if binding.TemplateRef == nil || binding.TemplateRef.Name == "" {
				return nil, NewValidationError("subagent %q requires templateRef.name", binding.Name)
			}
			if _, ok := names[binding.Name]; ok {
				return nil, NewValidationError("duplicate Shared AgentTemplate binding name %q", binding.Name)
			}
			names[binding.Name] = struct{}{}
			key := types.NamespacedName{Namespace: template.Namespace, Name: binding.TemplateRef.Name}
			childTemplate := krt.FetchOne(c.ctx, c.collections.AgentTemplates, krt.FilterObjectName(key))
			if childTemplate == nil {
				return nil, fmt.Errorf("resolve AgentTemplate %q: not found", binding.TemplateRef.Name)
			}
			agent, err := resolve(templateConfiguration(*childTemplate), true)
			if err != nil {
				return nil, err
			}
			if child {
				return nil, NewValidationError("consecutive Shared AgentTemplate tools exceed the kagent runtime boundary")
			}
			resolved.Shared = append(resolved.Shared, resolvedTemplateBinding{Name: binding.Name, Description: binding.Description, Mode: binding.Mode, Agent: agent})
		}
		return resolved, nil
	}

	resolved, err := resolve(root, false)
	if err != nil {
		return nil, err
	}
	return &resolvedTemplateTree{Harness: harness, Root: resolved}, nil
}

func (c *Compiler) buildInputs(ctx context.Context, tree *resolvedTemplateTree) (*HarnessInput, error) {
	var build func(*resolvedTemplate) (*AgentInput, error)
	build = func(agent *resolvedTemplate) (*AgentInput, error) {
		template := agent.Template
		input := &AgentInput{Template: template}
		if template.Spec.ModelConfig != nil {
			resolved, err := ResolveModelReference(c.ctx, c.collections, template.Namespace, *template.Spec.ModelConfig)
			if err != nil {
				return nil, err
			}
			input.ResolvedModelConfig = resolved
		}
		toolNames := make([]string, 0)
		for _, tool := range template.Spec.Tools {
			if tool.MCP == nil {
				if tool.SubAgent == nil {
					return nil, NewValidationError("tool binding must select an MCP server or AgentTemplate")
				}
				continue
			}
			key, server, err := fetchMCPServer(c.ctx, c.collections, template.Namespace, tool.MCP.Server)
			if err != nil {
				return nil, err
			}
			if server == nil {
				return nil, fmt.Errorf("resolve %s %q: not found", tool.MCP.Server.GroupKind().Kind, tool.MCP.Server.Name)
			}
			if err := authorizeReference(c.ctx, c.collections, template.Namespace, key, server.Spec.AllowedNamespaces); err != nil {
				return nil, fmt.Errorf("resolve RemoteMCPServer %q: %w", key, err)
			}
			input.MCPTools = append(input.MCPTools, ResolvedMCPTool{Binding: *tool.MCP.DeepCopy(), Server: server})
			toolNames = append(toolNames, tool.MCP.Tools...)
		}
		instruction, err := c.resolveAgentTemplatePrompt(ctx, template)
		if err != nil {
			return nil, err
		}
		input.Instruction = instruction
		if template.Spec.PromptTemplate != nil {
			refs := make([]promptSourceRef, 0, len(template.Spec.PromptTemplate.DataSources))
			for _, source := range template.Spec.PromptTemplate.DataSources {
				refs = append(refs, promptSourceRef{Name: source.Name, Alias: source.Alias})
			}
			lookup, err := resolvePromptSourceRefs(c.ctx, c.collections.ConfigMaps, template.Namespace, refs)
			if err != nil {
				return nil, fmt.Errorf("resolve prompt sources: %w", err)
			}
			input.Instruction, err = executeSystemMessageTemplate(input.Instruction, lookup, PromptTemplateContext{
				AgentTemplateName: template.Name, AgentTemplateNamespace: template.Namespace,
				Description: template.Spec.Description, ToolNames: toolNames,
			})
			if err != nil {
				return nil, err
			}
		}
		for _, binding := range agent.Shared {
			child, err := build(binding.Agent)
			if err != nil {
				return nil, err
			}
			if err := validateSubAgentMode(harnessType(tree.Harness), binding.Name, binding.Mode, input, child); err != nil {
				return nil, err
			}
			input.Shared = append(input.Shared, AgentInputBinding{Name: binding.Name, Description: binding.Description, Mode: binding.Mode, Agent: child})
		}
		return input, nil
	}

	root, err := build(tree.Root)
	if err != nil {
		return nil, err
	}
	outputSchema, err := c.resolveOutputSchema(ctx, tree.Root.Template)
	if err != nil {
		return nil, err
	}
	if outputSchema != nil && harnessType(tree.Harness) != HarnessTypeKagent {
		return nil, NewValidationError("Harness runtime %q does not support structured output", harnessType(tree.Harness))
	}
	return &HarnessInput{Harness: tree.Harness, Root: root, OutputSchema: outputSchema}, nil
}
