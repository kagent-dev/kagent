package models

import (
	"context"
	"strings"

	"github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/shared"
	"google.golang.org/adk/v2/model"
	"google.golang.org/genai"

	"github.com/kagent-dev/kagent/go/adk/pkg/outputschema"
)

// WithChildOutput scopes validation to one AsTool child. Concurrent invocations
// share the immutable contract, never a response buffer.
func (m *OpenAIModel) WithChildOutput(contract *outputschema.ChildContract) *OpenAIModel {
	child := *m
	child.childOutput = contract
	return &child
}

const childAnswerTool = "set_model_response"

// Offer a final answer alongside evidence tools. A response_format on the
// request can prevent a constrained backend from choosing any tool at all.
// This function terminates the model turn inside the adapter, so ADK never
// dispatches it or asks the child to copy the checked result into another reply.
func (m *OpenAIModel) addChildAnswerTool(params *openai.ChatCompletionNewParams) error {
	for _, tool := range params.Tools {
		if f := tool.OfFunction; f != nil && f.Function.Name == childAnswerTool {
			return outputschema.ErrInvalidChildOutput
		}
	}
	strict := m.Config.StrictOutputSchema
	params.Tools = append(params.Tools, openai.ChatCompletionFunctionTool(shared.FunctionDefinitionParam{
		Name:        childAnswerTool,
		Description: openai.String("When all necessary tools have returned, call this function alone with your final answer."),
		Parameters:  m.childOutput.Schema(),
		Strict:      openai.Bool(strict != nil && *strict),
	}))
	return nil
}

// childCompletion keeps unvalidated answers out of the ADK event stream. The
// normal converter discards refusals and decodes function arguments into maps.
func (m *OpenAIModel) childCompletion(ctx context.Context, params openai.ChatCompletionNewParams, stream bool) (*model.LLMResponse, error) {
	if err := m.addChildAnswerTool(&params); err != nil {
		return nil, err
	}
	var completion *openai.ChatCompletion
	var err error
	signatures := make(map[int64][]byte)
	if stream {
		completion, err = m.collectChildStream(ctx, params, signatures)
	} else {
		completion, err = m.Client.Chat.Completions.New(ctx, params, openAIPassthroughOpts(ctx, m)...)
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil || completion == nil || len(completion.Choices) != 1 {
		return nil, outputschema.ErrInvalidChildOutput
	}
	choice := completion.Choices[0]
	msg := choice.Message
	// Some compatible servers send an empty legacy function_call object
	// alongside tool_calls. Only a populated legacy call is ambiguous.
	legacy := msg.FunctionCall //nolint:staticcheck // SA1019: reject legacy calls without dispatching them.
	if choice.Index != 0 || msg.Refusal != "" || legacy.Name != "" || legacy.Arguments != "" {
		return nil, outputschema.ErrInvalidChildOutput
	}
	switch choice.FinishReason {
	case "stop":
		if len(msg.ToolCalls) != 0 {
			return nil, outputschema.ErrInvalidChildOutput
		}
		return m.childAnswer(msg.Content, completion.Usage)
	case "tool_calls":
		if len(msg.ToolCalls) == 0 {
			return nil, outputschema.ErrInvalidChildOutput
		}
		ids := make(map[string]bool, len(msg.ToolCalls))
		parts := make([]*genai.Part, 0, len(msg.ToolCalls))
		for i, call := range msg.ToolCalls {
			if call.Type != openAIToolTypeFunction || call.ID == "" || ids[call.ID] || call.Function.Name == "" {
				return nil, outputschema.ErrInvalidChildOutput
			}
			ids[call.ID] = true
			if call.Function.Name == childAnswerTool {
				if len(msg.ToolCalls) != 1 {
					return nil, outputschema.ErrInvalidChildOutput
				}
				// Only the arguments supply the answer. Discard accompanying
				// assistant text just as we do for evidence calls.
				return m.childAnswer(call.Function.Arguments, completion.Usage)
			}
			args, err := outputschema.DecodeChildArguments(call.Function.Arguments)
			if err != nil {
				return nil, err
			}
			signature := signatures[int64(i)]
			if !stream {
				signature = extractThoughtSignatureFromExtraFields(call.AsFunction().JSON.ExtraFields)
			}
			parts = append(parts, newFunctionCallPart(call.Function.Name, args, call.ID, signature))
		}
		// Preserve ordinary tool calls without emitting intermediate prose.
		return childResponse(genai.NewContentFromParts(parts, genai.RoleModel), completion.Usage), nil
	default:
		return nil, outputschema.ErrInvalidChildOutput
	}
}

func (m *OpenAIModel) childAnswer(raw string, usage openai.CompletionUsage) (*model.LLMResponse, error) {
	if err := m.childOutput.Validate(raw); err != nil {
		return nil, outputschema.ErrInvalidChildOutput
	}
	return childResponse(genai.NewContentFromText(strings.TrimSpace(raw), genai.RoleModel), usage), nil
}

func childResponse(content *genai.Content, usage openai.CompletionUsage) *model.LLMResponse {
	return &model.LLMResponse{
		Content:       content,
		TurnComplete:  true,
		FinishReason:  genai.FinishReasonStop,
		UsageMetadata: chatUsageToGenai(usage),
	}
}

// A child may stream even when the root runs without streaming. Keep the raw
// argument fragments until the provider finishes, including a usage-only tail.
func (m *OpenAIModel) collectChildStream(ctx context.Context, params openai.ChatCompletionNewParams, signatures map[int64][]byte) (*openai.ChatCompletion, error) {
	params.StreamOptions = openai.ChatCompletionStreamOptionsParam{IncludeUsage: openai.Bool(true)}
	stream := m.Client.Chat.Completions.NewStreaming(ctx, params, openAIPassthroughOpts(ctx, m)...)
	defer stream.Close()
	var acc openai.ChatCompletionAccumulator
	finished := false
	for stream.Next() {
		chunk := stream.Current()
		if len(chunk.Choices) > 0 {
			legacy := chunk.Choices[0].Delta.FunctionCall //nolint:staticcheck // SA1019: reject legacy calls as above.
			if finished || len(chunk.Choices) != 1 || chunk.Choices[0].Index != 0 || legacy.Name != "" || legacy.Arguments != "" {
				return nil, outputschema.ErrInvalidChildOutput
			}
			// The SDK accumulator omits extra_content from tool deltas.
			for _, call := range chunk.Choices[0].Delta.ToolCalls {
				if signature := extractThoughtSignatureFromExtraFields(call.JSON.ExtraFields); len(signature) > 0 {
					signatures[call.Index] = signature
				}
			}
			finished = chunk.Choices[0].FinishReason != ""
		}
		if !acc.AddChunk(chunk) {
			return nil, outputschema.ErrInvalidChildOutput
		}
	}
	if stream.Err() != nil || !finished {
		return nil, outputschema.ErrInvalidChildOutput
	}
	return &acc.ChatCompletion, nil
}
