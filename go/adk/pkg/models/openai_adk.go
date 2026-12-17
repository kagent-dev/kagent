// Package models: OpenAI model implementing Google ADK model.LLM using genai types only.
package models

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"iter"
	"maps"
	"slices"
	"strings"

	"github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/packages/param"
	"github.com/openai/openai-go/v3/packages/respjson"
	"github.com/openai/openai-go/v3/shared"
	"github.com/openai/openai-go/v3/shared/constant"
	"google.golang.org/adk/v2/model"
	"google.golang.org/genai"
)

// OpenAI API role and finish-reason values (for clarity and to avoid typos).
const (
	openAIRoleSystem          = "system"
	openAIRoleAssistant       = "assistant"
	openAIRoleModel           = "model"
	openAIFinishLength        = "length"
	openAIFinishContentFilter = "content_filter"
	openAIToolTypeFunction    = "function"
	openAIExtraContentKey     = "extra_content"
)

// openAIFinishReasonToGenai maps OpenAI finish_reason to genai.FinishReason.
func openAIFinishReasonToGenai(reason string) genai.FinishReason {
	switch reason {
	case openAIFinishLength:
		return genai.FinishReasonMaxTokens
	case openAIFinishContentFilter:
		return genai.FinishReasonSafety
	default:
		return genai.FinishReasonStop // includes "stop", "tool_calls", and empty
	}
}

type openAIThoughtSignatureExtra struct {
	Google struct {
		ThoughtSignature string `json:"thought_signature"`
	} `json:"google"`
}

func extractThoughtSignatureFromRaw(raw string) []byte {
	if raw == "" {
		return nil
	}

	var extra openAIThoughtSignatureExtra
	if err := json.Unmarshal([]byte(raw), &extra); err != nil {
		return nil
	}
	if extra.Google.ThoughtSignature == "" {
		return nil
	}

	decoded, err := base64.StdEncoding.DecodeString(extra.Google.ThoughtSignature)
	if err != nil {
		return nil
	}
	return decoded
}

func extractThoughtSignatureFromExtraFields(extraFields map[string]respjson.Field) []byte {
	if len(extraFields) == 0 {
		return nil
	}
	field, ok := extraFields[openAIExtraContentKey]
	if !ok {
		return nil
	}
	return extractThoughtSignatureFromRaw(field.Raw())
}

func openAIExtraContentForThoughtSignature(thoughtSignature []byte) map[string]any {
	if len(thoughtSignature) == 0 {
		return nil
	}

	return map[string]any{
		"google": map[string]any{
			"thought_signature": base64.StdEncoding.EncodeToString(thoughtSignature),
		},
	}
}

func thoughtSignaturesByToolCallID(contents []*genai.Content) map[string][]byte {
	thoughtSignatures := make(map[string][]byte)
	for _, content := range contents {
		if content == nil || content.Parts == nil {
			continue
		}
		for _, part := range content.Parts {
			if part == nil || part.FunctionCall == nil || len(part.ThoughtSignature) == 0 {
				continue
			}
			thoughtSignatures[part.FunctionCall.ID] = part.ThoughtSignature
		}
	}
	return thoughtSignatures
}

func newFunctionCallPart(name string, args map[string]any, id string, thoughtSignature []byte) *genai.Part {
	part := genai.NewPartFromFunctionCall(name, args)
	if part.FunctionCall != nil {
		part.FunctionCall.ID = id
	}
	if len(thoughtSignature) > 0 {
		part.ThoughtSignature = thoughtSignature
	}
	return part
}

// openAIContentTextItem is one text item inside a thinking chunk.
type openAIContentTextItem struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// openAIContentChunk is one element of the typed chunk list that reasoning
// models return in place of a plain content string.
// https://docs.mistral.ai/capabilities/reasoning/
type openAIContentChunk struct {
	Type     string                  `json:"type"`
	Text     string                  `json:"text"`
	Thinking []openAIContentTextItem `json:"thinking"`
}

// openAIMessageParts converts a provider's message content into genai parts.
// Most OpenAI-compatible providers return a plain string, which the SDK surfaces
// in the string field with the JSON metadata marked valid. Reasoning models such
// as Mistral's return a list of typed chunks instead; the SDK types the field as
// string and stores that payload as raw JSON, so it would otherwise be yielded
// verbatim — the JSON array itself — as the model's answer.
func openAIMessageParts(content string, field respjson.Field) []*genai.Part {
	if field.Valid() {
		if content == "" {
			return nil
		}
		return []*genai.Part{{Text: content}}
	}
	return openAIContentChunkParts(content)
}

// openAIContentChunkParts parses the chunk-list form of message content: text
// chunks become text parts and thinking chunks become thought parts. A payload
// that is not a chunk list falls back to a single text part so nothing is
// silently dropped.
func openAIContentChunkParts(content string) []*genai.Part {
	trimmed := strings.TrimSpace(content)
	if trimmed == "" {
		return nil
	}
	if !strings.HasPrefix(trimmed, "[") {
		return []*genai.Part{{Text: content}}
	}
	var chunks []openAIContentChunk
	if err := json.Unmarshal([]byte(trimmed), &chunks); err != nil {
		return []*genai.Part{{Text: content}}
	}
	parts := make([]*genai.Part, 0, len(chunks))
	for _, chunk := range chunks {
		switch chunk.Type {
		case "text":
			if chunk.Text != "" {
				parts = append(parts, &genai.Part{Text: chunk.Text})
			}
		case "thinking":
			if text := openAIThinkingText(chunk.Thinking); text != "" {
				parts = append(parts, &genai.Part{Text: text, Thought: true})
			}
		}
	}
	return parts
}

// openAIThinkingText concatenates the text items of a thinking chunk.
func openAIThinkingText(items []openAIContentTextItem) string {
	var b strings.Builder
	for _, item := range items {
		if item.Type == "text" || item.Type == "" {
			b.WriteString(item.Text)
		}
	}
	return b.String()
}

// Name implements model.LLM.
func (m *OpenAIModel) Name() string {
	return m.Config.Model
}

func (m *OpenAIModel) Capabilities() model.Capabilities {
	return capabilitiesFor(m.Name())
}

func (m *OpenAIModel) apiFormat() string {
	if m.Config != nil && m.Config.APIFormat != "" {
		return m.Config.APIFormat
	}
	return OpenAIAPIFormatChatCompletions
}

// GenerateContent implements model.LLM. Uses only ADK/genai types.
func (m *OpenAIModel) GenerateContent(ctx context.Context, req *model.LLMRequest, stream bool) iter.Seq2[*model.LLMResponse, error] {
	return func(yield func(*model.LLMResponse, error) bool) {
		modelName := req.Model
		if modelName == "" {
			modelName = m.Config.Model
		}
		if m.IsAzure && m.Config.Model != "" {
			modelName = m.Config.Model
		}

		switch m.apiFormat() {
		case OpenAIAPIFormatResponses:
			generateContentResponses(ctx, m, req, modelName, stream, yield)
		default:
			generateContentChatCompletions(ctx, m, req, modelName, stream, yield)
		}
	}
}

func generateContentChatCompletions(
	ctx context.Context,
	m *OpenAIModel,
	req *model.LLMRequest,
	modelName string,
	stream bool,
	yield func(*model.LLMResponse, error) bool,
) {
	messages, systemInstruction := genaiContentsToOpenAIMessages(req.Contents, req.Config)
	params := openai.ChatCompletionNewParams{
		Model:    shared.ChatModel(modelName),
		Messages: messages,
	}
	if systemInstruction != "" {
		params.Messages = append([]openai.ChatCompletionMessageParamUnion{
			openai.SystemMessage(systemInstruction),
		}, params.Messages...)
	}
	applyOpenAIConfig(&params, m.Config)
	if schema, err := structuredOutputSchema(req.Config); err != nil {
		yield(nil, err)
		return
	} else if schema != nil {
		jsonSchema := shared.ResponseFormatJSONSchemaJSONSchemaParam{Name: structuredOutputName, Schema: schema}
		if m.Config.StrictOutputSchema != nil {
			jsonSchema.Strict = param.NewOpt(*m.Config.StrictOutputSchema)
		}
		params.ResponseFormat = openai.ChatCompletionNewParamsResponseFormatUnion{
			OfJSONSchema: &shared.ResponseFormatJSONSchemaParam{JSONSchema: jsonSchema},
		}
	}

	if req.Config != nil && len(req.Config.Tools) > 0 {
		params.Tools = genaiToolsToOpenAITools(req.Config.Tools)
		params.ToolChoice = openai.ChatCompletionToolChoiceOptionUnionParam{
			OfAuto: openai.String("auto"),
		}
	}

	if stream {
		runStreaming(ctx, m, params, yield)
	} else {
		runNonStreaming(ctx, m, params, yield)
	}
}

func applyOpenAIConfig(params *openai.ChatCompletionNewParams, cfg *OpenAIConfig) {
	if cfg == nil {
		return
	}
	if cfg.Temperature != nil {
		params.Temperature = openai.Float(*cfg.Temperature)
	}
	// max_tokens and max_completion_tokens are mutually exclusive on the OpenAI
	// API: reasoning models (GPT-5 / o-series) reject max_tokens, while some
	// OpenAI-compatible endpoints only accept max_tokens. Never send both;
	// max_completion_tokens (the modern, superset parameter) takes precedence
	// when both are configured.
	if cfg.MaxCompletionTokens != nil {
		params.MaxCompletionTokens = openai.Int(*cfg.MaxCompletionTokens)
	} else if cfg.MaxTokens != nil {
		params.MaxTokens = openai.Int(*cfg.MaxTokens)
	}
	if cfg.TopP != nil {
		params.TopP = openai.Float(*cfg.TopP)
	}
	if cfg.FrequencyPenalty != nil {
		params.FrequencyPenalty = openai.Float(*cfg.FrequencyPenalty)
	}
	if cfg.PresencePenalty != nil {
		params.PresencePenalty = openai.Float(*cfg.PresencePenalty)
	}
	if cfg.Seed != nil {
		params.Seed = openai.Int(*cfg.Seed)
	}
	if cfg.N != nil {
		params.N = openai.Int(*cfg.N)
	}
	if cfg.ReasoningEffort != nil {
		params.ReasoningEffort = shared.ReasoningEffort(*cfg.ReasoningEffort)
	}
}

func genaiContentsToOpenAIMessages(contents []*genai.Content, config *genai.GenerateContentConfig) ([]openai.ChatCompletionMessageParamUnion, string) {
	systemInstruction := mergeSystemInstructionFromConfig("", config)

	functionResponses := make(map[string]*genai.FunctionResponse)
	thoughtSignatures := thoughtSignaturesByToolCallID(contents)
	for _, c := range contents {
		if c == nil || c.Parts == nil {
			continue
		}
		for _, p := range c.Parts {
			if p != nil && p.FunctionResponse != nil {
				functionResponses[p.FunctionResponse.ID] = p.FunctionResponse
			}
		}
	}

	var messages []openai.ChatCompletionMessageParamUnion
	for _, content := range contents {
		if content == nil || strings.TrimSpace(content.Role) == openAIRoleSystem {
			continue
		}
		role := strings.TrimSpace(content.Role)
		var textParts []string
		var functionCalls []*genai.FunctionCall
		var imageParts []openai.ChatCompletionContentPartImageImageURLParam

		for _, part := range content.Parts {
			if part == nil {
				continue
			}
			// Reasoning is output-only: the chat completions API has no field to
			// send it back, so replaying a thought part as text would surface the
			// model's reasoning to the next turn as ordinary content.
			if part.Thought {
				continue
			}
			if part.Text != "" {
				textParts = append(textParts, part.Text)
			} else if part.FunctionCall != nil {
				functionCalls = append(functionCalls, part.FunctionCall)
			} else if part.InlineData != nil && strings.HasPrefix(part.InlineData.MIMEType, "image/") {
				imageParts = append(imageParts, openai.ChatCompletionContentPartImageImageURLParam{
					URL: dataURL(part.InlineData.MIMEType, part.InlineData.Data),
				})
			}
		}

		if len(functionCalls) > 0 && (role == openAIRoleModel || role == openAIRoleAssistant) {
			toolCalls := make([]openai.ChatCompletionMessageToolCallUnionParam, 0, len(functionCalls))
			var toolResponseMessages []openai.ChatCompletionMessageParamUnion
			for _, fc := range functionCalls {
				argsJSON, _ := json.Marshal(nonNilFunctionCallArgs(fc.Args))
				toolCall := openai.ChatCompletionMessageFunctionToolCallParam{
					ID:   fc.ID,
					Type: constant.Function(openAIToolTypeFunction),
					Function: openai.ChatCompletionMessageFunctionToolCallFunctionParam{
						Name:      fc.Name,
						Arguments: string(argsJSON),
					},
				}
				if extraContent := openAIExtraContentForThoughtSignature(thoughtSignatures[fc.ID]); extraContent != nil {
					toolCall.SetExtraFields(map[string]any{openAIExtraContentKey: extraContent})
				}
				toolCalls = append(toolCalls, openai.ChatCompletionMessageToolCallUnionParam{
					OfFunction: &toolCall,
				})
				contentStr := "No response available for this function call."
				if fr := functionResponses[fc.ID]; fr != nil {
					contentStr = extractFunctionResponseContent(fr.Response)
				}
				toolMessage := openai.ChatCompletionToolMessageParam{
					Content: openai.ChatCompletionToolMessageParamContentUnion{
						OfString: param.NewOpt(contentStr),
					},
					ToolCallID: fc.ID,
					Role:       constant.Tool("tool"),
				}
				if extraContent := openAIExtraContentForThoughtSignature(thoughtSignatures[fc.ID]); extraContent != nil {
					toolMessage.SetExtraFields(map[string]any{openAIExtraContentKey: extraContent})
				}
				toolResponseMessages = append(toolResponseMessages, openai.ChatCompletionMessageParamUnion{OfTool: &toolMessage})
			}
			textContent := strings.Join(textParts, "\n")
			asst := openai.ChatCompletionAssistantMessageParam{
				Role:      constant.Assistant("assistant"),
				ToolCalls: toolCalls,
			}
			if len(textParts) > 0 {
				asst.Content.OfString = param.NewOpt(textContent)
			}
			messages = append(messages, openai.ChatCompletionMessageParamUnion{OfAssistant: &asst})
			messages = append(messages, toolResponseMessages...)
		} else {
			if len(imageParts) > 0 {
				parts := make([]openai.ChatCompletionContentPartUnionParam, 0, len(textParts)+len(imageParts))
				for _, t := range textParts {
					parts = append(parts, openai.TextContentPart(t))
				}
				for _, img := range imageParts {
					parts = append(parts, openai.ImageContentPart(img))
				}
				messages = append(messages, openai.UserMessage(parts))
			} else if len(textParts) > 0 {
				messages = append(messages, openai.UserMessage(strings.Join(textParts, "\n")))
			}
		}
	}
	return messages, systemInstruction
}

func genaiToolsToOpenAITools(tools []*genai.Tool) []openai.ChatCompletionToolUnionParam {
	var out []openai.ChatCompletionToolUnionParam
	for _, t := range tools {
		if t == nil || t.FunctionDeclarations == nil {
			continue
		}
		for _, fd := range t.FunctionDeclarations {
			if fd == nil {
				continue
			}
			paramsMap := make(shared.FunctionParameters)
			if fd.ParametersJsonSchema != nil {
				if m := parametersJsonSchemaToMap(fd.ParametersJsonSchema); m != nil {
					maps.Copy(paramsMap, m)
				}
			} else if fd.Parameters != nil {
				if m := genaiSchemaToMap(fd.Parameters); m != nil {
					maps.Copy(paramsMap, m)
				}
			}
			// OpenAI requires object schemas to have a "properties" field.
			if _, ok := paramsMap["type"]; !ok {
				paramsMap["type"] = "object"
			}
			if paramsMap["type"] == "object" {
				if _, ok := paramsMap["properties"]; !ok {
					paramsMap["properties"] = map[string]any{}
				}
			}
			def := shared.FunctionDefinitionParam{
				Name:        fd.Name,
				Parameters:  paramsMap,
				Description: openai.String(fd.Description),
			}
			out = append(out, openai.ChatCompletionFunctionTool(def))
		}
	}
	return out
}

func runStreaming(ctx context.Context, m *OpenAIModel, params openai.ChatCompletionNewParams, yield func(*model.LLMResponse, error) bool) {
	params.StreamOptions = openai.ChatCompletionStreamOptionsParam{
		IncludeUsage: param.NewOpt(true),
	}
	stream := m.Client.Chat.Completions.NewStreaming(ctx, params, openAIPassthroughOpts(ctx, m)...)
	defer stream.Close()

	var aggregatedText strings.Builder
	var aggregatedThought strings.Builder
	toolCallsAcc := make(map[int64]map[string]any)
	var finishReason string
	var streamUsage openai.CompletionUsage

	for stream.Next() {
		chunk := stream.Current()
		if chunk.Usage.PromptTokens > 0 || chunk.Usage.CompletionTokens > 0 {
			streamUsage = chunk.Usage
		}
		if len(chunk.Choices) == 0 {
			continue
		}
		choice := chunk.Choices[0]
		delta := choice.Delta
		// Reasoning models stream their content as typed chunks rather than a
		// plain string; each chunk is yielded as it arrives.
		for _, part := range openAIMessageParts(delta.Content, delta.JSON.Content) {
			if part.Thought {
				aggregatedThought.WriteString(part.Text)
			} else {
				aggregatedText.WriteString(part.Text)
			}
			if !yield(&model.LLMResponse{
				Partial:      true,
				TurnComplete: choice.FinishReason != "",
				Content:      &genai.Content{Role: string(genai.RoleModel), Parts: []*genai.Part{part}},
			}, nil) {
				return
			}
		}
		for _, tc := range delta.ToolCalls {
			idx := tc.Index
			if toolCallsAcc[idx] == nil {
				toolCallsAcc[idx] = map[string]any{"id": "", "name": "", "arguments": "", "thought_signature": []byte(nil)}
			}
			if tc.ID != "" {
				toolCallsAcc[idx]["id"] = tc.ID
			}
			if tc.Function.Name != "" {
				toolCallsAcc[idx]["name"] = tc.Function.Name
			}
			if tc.Function.Arguments != "" {
				prev, _ := toolCallsAcc[idx]["arguments"].(string)
				toolCallsAcc[idx]["arguments"] = prev + tc.Function.Arguments
			}
			if thoughtSignature := extractThoughtSignatureFromExtraFields(tc.JSON.ExtraFields); len(thoughtSignature) > 0 {
				toolCallsAcc[idx]["thought_signature"] = thoughtSignature
			}
		}
		if choice.FinishReason != "" {
			finishReason = choice.FinishReason
		}
	}

	if err := stream.Err(); err != nil {
		if ctx.Err() == context.Canceled {
			return
		}
		_ = yield(&model.LLMResponse{ErrorCode: "STREAM_ERROR", ErrorMessage: err.Error()}, nil)
		return
	}

	// Final response: build parts in index order
	nToolCalls := len(toolCallsAcc)
	indices := make([]int64, 0, nToolCalls)
	for k := range toolCallsAcc {
		indices = append(indices, k)
	}
	slices.Sort(indices)
	finalParts := make([]*genai.Part, 0, 2+nToolCalls)
	if thought := aggregatedThought.String(); thought != "" {
		finalParts = append(finalParts, &genai.Part{Text: thought, Thought: true})
	}
	text := aggregatedText.String()
	if text != "" {
		finalParts = append(finalParts, &genai.Part{Text: text})
	}
	for _, idx := range indices {
		tc := toolCallsAcc[idx]
		argsStr, _ := tc["arguments"].(string)
		var args map[string]any
		if argsStr != "" {
			_ = json.Unmarshal([]byte(argsStr), &args)
		}
		name, _ := tc["name"].(string)
		id, _ := tc["id"].(string)
		if name != "" || id != "" {
			thoughtSignature, _ := tc["thought_signature"].([]byte)
			p := newFunctionCallPart(name, args, id, thoughtSignature)
			finalParts = append(finalParts, p)
		}
	}

	usage := chatUsageToGenai(streamUsage)
	resp := &model.LLMResponse{
		Partial:       false,
		TurnComplete:  true,
		FinishReason:  openAIFinishReasonToGenai(finishReason),
		UsageMetadata: usage,
		Content:       &genai.Content{Role: string(genai.RoleModel), Parts: finalParts},
	}
	_ = yield(resp, nil)
}

func runNonStreaming(ctx context.Context, m *OpenAIModel, params openai.ChatCompletionNewParams, yield func(*model.LLMResponse, error) bool) {
	completion, err := m.Client.Chat.Completions.New(ctx, params, openAIPassthroughOpts(ctx, m)...)
	if err != nil {
		yield(nil, fmt.Errorf("OpenAI chat completion request failed: %w", err))
		return
	}
	if len(completion.Choices) == 0 {
		yield(&model.LLMResponse{ErrorCode: "API_ERROR", ErrorMessage: "No choices in response"}, nil)
		return
	}
	resp := chatCompletionToLLMResponse(completion)
	yield(resp, nil)
}

func chatCompletionToLLMResponse(completion *openai.ChatCompletion) *model.LLMResponse {
	choice := completion.Choices[0]
	msg := choice.Message
	contentParts := openAIMessageParts(msg.Content, msg.JSON.Content)
	parts := make([]*genai.Part, 0, len(contentParts)+len(msg.ToolCalls))
	parts = append(parts, contentParts...)
	for _, tc := range msg.ToolCalls {
		if tc.Type == openAIToolTypeFunction && tc.Function.Name != "" {
			var args map[string]any
			if tc.Function.Arguments != "" {
				_ = json.Unmarshal([]byte(tc.Function.Arguments), &args)
			}
			functionToolCall := tc.AsFunction()
			p := newFunctionCallPart(
				tc.Function.Name,
				args,
				tc.ID,
				extractThoughtSignatureFromExtraFields(functionToolCall.JSON.ExtraFields),
			)
			parts = append(parts, p)
		}
	}
	usage := chatUsageToGenai(completion.Usage)
	return &model.LLMResponse{
		Partial:       false,
		TurnComplete:  true,
		FinishReason:  openAIFinishReasonToGenai(choice.FinishReason),
		UsageMetadata: usage,
		Content:       &genai.Content{Role: string(genai.RoleModel), Parts: parts},
	}
}

// dataURL is data as a base64 data: URL of the given media type.
func dataURL(mimeType string, data []byte) string {
	return fmt.Sprintf("data:%s;base64,%s", mimeType, base64.StdEncoding.EncodeToString(data))
}

// chatUsageToGenai follows the genai convention, where candidates exclude
// thoughts. OpenAI counts reasoning inside completion_tokens. Some endpoints,
// such as xAI, count it apart, and then total_tokens adds all three counts.
func chatUsageToGenai(u openai.CompletionUsage) *genai.GenerateContentResponseUsageMetadata {
	if u.PromptTokens == 0 && u.CompletionTokens == 0 {
		return nil
	}
	reasoning := u.CompletionTokensDetails.ReasoningTokens
	candidates := u.CompletionTokens
	if reasoning <= 0 || u.TotalTokens != u.PromptTokens+u.CompletionTokens+reasoning {
		reasoning = min(reasoning, u.CompletionTokens)
		candidates -= reasoning
	}
	return &genai.GenerateContentResponseUsageMetadata{
		PromptTokenCount:        int32(u.PromptTokens),
		CandidatesTokenCount:    int32(candidates),
		CachedContentTokenCount: int32(u.PromptTokensDetails.CachedTokens),
		ThoughtsTokenCount:      int32(reasoning),
		TotalTokenCount:         int32(u.TotalTokens),
	}
}
