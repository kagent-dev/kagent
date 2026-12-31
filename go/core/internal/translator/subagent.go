package translator

import (
	"slices"

	"github.com/kagent-dev/kagent/go/api/v1alpha3"
)

// validateSubAgentMode rejects an AsTool subagent that the selected
// runtime cannot run as intended.
//
// An AsTool subagent runs as a tool call in a session of its own, inside the
// parent's runtime. Only runtimes that build subagents from the shared ADK
// configuration can do that. The subagent also has no way to reach a person:
// its session ends with the tool call, so a tool that waits for human approval
// cannot be resumed.
func validateSubAgentMode(runtime HarnessType, name string, mode v1alpha3.SubAgentMode, parent, child *AgentInput) error {
	if mode != v1alpha3.SubAgentModeAsTool {
		return nil
	}
	if runtime != HarnessTypeKagent && runtime != HarnessTypeBYO {
		return NewValidationError("subagent %q uses AsTool mode, which Harness runtime %q does not support", name, runtime)
	}
	for _, tool := range parent.MCPTools {
		if slices.Contains(tool.Binding.Tools, name) {
			return NewValidationError("subagent %q conflicts with tool %q selected from MCP server %q on the parent", name, name, tool.Server.Name)
		}
	}
	for _, tool := range child.MCPTools {
		if tool.Binding.RequireApproval {
			return NewValidationError("subagent %q uses AsTool mode and cannot pause for human approval, but its binding to %s %q requires it",
				name, tool.Binding.Server.GroupKind().Kind, tool.Binding.Server.Name)
		}
	}
	if child.Template.Spec.OutputSchema != nil || child.Template.Spec.OutputSchemaFrom != nil {
		return validateSubAgentOutput(runtime, name, child.ResolvedModelConfig)
	}
	return nil
}

// The child returns a single structured tool result. Only the kagent
// runtime's OpenAI Chat Completions path implements that contract.
func validateSubAgentOutput(runtime HarnessType, name string, model *ResolvedModelConfig) error {
	if runtime != HarnessTypeKagent {
		return NewValidationError("Harness runtime %q does not support structured output for AsTool subagent %q", runtime, name)
	}
	if model == nil || model.Config == nil {
		return NewValidationError("subagent %q: kagent ModelConfig is required", name)
	}
	openai := model.Config.Spec.OpenAI
	if model.Config.Spec.Provider != v1alpha3.ModelProviderOpenAI ||
		(openai != nil && openai.APIFormat != nil && *openai.APIFormat != v1alpha3.OpenAIAPIFormatChatCompletions) {
		return NewValidationError("AsTool subagent %q requires OpenAI Chat Completions for structured output", name)
	}
	if openai != nil && openai.N != nil && *openai.N != 1 {
		return NewValidationError("AsTool subagent %q requires n=1 or omitted for structured output", name)
	}
	return nil
}
