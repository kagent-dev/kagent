package agent

import (
	"fmt"

	"google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/model"
	"google.golang.org/adk/v2/tool"
	"google.golang.org/adk/v2/tool/agenttool"
	"google.golang.org/adk/v2/tool/toolutils"

	"github.com/kagent-dev/kagent/go/adk/pkg/models"
	"github.com/kagent-dev/kagent/go/adk/pkg/outputschema"
	configv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/config/v1"
)

func childOutputContract(child *configv1.ADKAgentConfig) (*outputschema.ChildContract, error) {
	if child.GetMode() != configv1.ADKAgentMode_ADK_AGENT_MODE_AS_TOOL || child.Output == nil {
		return nil, nil
	}
	cfg := child.GetModel().GetOpenai()
	if cfg == nil || (cfg.ApiFormat != "" && cfg.ApiFormat != models.OpenAIAPIFormatChatCompletions) {
		return nil, fmt.Errorf("structured AsTool output requires OpenAI Chat Completions")
	}
	if cfg.N != nil && *cfg.N != 1 {
		return nil, fmt.Errorf("structured AsTool output requires one completion")
	}
	return outputschema.NewChildContract(child.Output.JsonSchema)
}

// Keep ADK's native runner, session, budget and inherited plugin behavior.
type nativeAgentTool interface {
	tool.Tool
	toolutils.Tool
	DisplayResultOnSkipSummarization() bool
	Run(agent.Context, any) (map[string]any, error)
}

type structuredAgentTool struct {
	nativeAgentTool
	contract *outputschema.ChildContract
}

var _ nativeAgentTool = (*structuredAgentTool)(nil)

func newSubagentTool(child agent.Agent, contract *outputschema.ChildContract) (tool.Tool, error) {
	inner := agenttool.New(child, nil)
	if contract == nil {
		return inner, nil
	}
	native, ok := inner.(nativeAgentTool)
	if !ok {
		return nil, fmt.Errorf("subagent %q does not implement an ADK function tool", child.Name())
	}
	return &structuredAgentTool{nativeAgentTool: native, contract: contract}, nil
}

// ProcessRequest must register the wrapper itself so ADK invokes its Run.
func (s *structuredAgentTool) ProcessRequest(_ agent.Context, req *model.LLMRequest) error {
	return toolutils.PackTool(req, s)
}

func (s *structuredAgentTool) Run(ctx agent.Context, args any) (map[string]any, error) {
	reply, err := s.nativeAgentTool.Run(ctx, args)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	// The parent's error callback logs and forwards the error verbatim. Never
	// propagate provider diagnostics or rejected content across this boundary.
	raw, ok := reply["result"].(string)
	if err != nil || !ok || len(reply) != 1 || s.contract.Validate(raw) != nil {
		return nil, outputschema.ErrInvalidChildOutput
	}
	return reply, nil
}
