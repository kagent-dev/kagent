// Package models: Anthropic model implementing Google ADK model.LLM using genai types.
package models

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"iter"
	"slices"
	"strings"

	"github.com/anthropics/anthropic-sdk-go"
	"google.golang.org/adk/v2/model"
	"google.golang.org/genai"
)

// Default max tokens for Anthropic (required parameter)
const defaultAnthropicMaxTokens = 8192

// anthropicRedactedThinkingMetadataKey marks a Thought part whose
// ThoughtSignature carries Anthropic's encrypted redacted_thinking data rather
// than a thinking block's signature.
const anthropicRedactedThinkingMetadataKey = "kagent_anthropic_redacted_thinking"

func newAnthropicThinkingPart(thinking, signature string) *genai.Part {
	p := &genai.Part{
		Thought: true,
		Text:    thinking,
	}
	if signature != "" {
		p.ThoughtSignature = []byte(signature)
	}
	return p
}

func newAnthropicRedactedThinkingPart(data string) *genai.Part {
	return &genai.Part{
		Thought:          true,
		ThoughtSignature: []byte(data),
		PartMetadata:     map[string]any{anthropicRedactedThinkingMetadataKey: true},
	}
}

func isAnthropicRedactedThinking(part *genai.Part) bool {
	if part == nil || !part.Thought {
		return false
	}
	redacted, _ := part.PartMetadata[anthropicRedactedThinkingMetadataKey].(bool)
	return redacted
}

func anthropicThoughtBlockParam(part *genai.Part) (anthropic.ContentBlockParamUnion, bool) {
	if part == nil || !part.Thought || len(part.ThoughtSignature) == 0 {
		return anthropic.ContentBlockParamUnion{}, false
	}
	if isAnthropicRedactedThinking(part) {
		return anthropic.NewRedactedThinkingBlock(string(part.ThoughtSignature)), true
	}
	return anthropic.NewThinkingBlock(string(part.ThoughtSignature), part.Text), true
}

// anthropicStopReasonToGenai maps Anthropic stop_reason to genai.FinishReason.
func anthropicStopReasonToGenai(reason anthropic.StopReason) genai.FinishReason {
	switch reason {
	case anthropic.StopReasonMaxTokens:
		return genai.FinishReasonMaxTokens
	case anthropic.StopReasonEndTurn:
		return genai.FinishReasonStop
	case anthropic.StopReasonToolUse:
		return genai.FinishReasonStop
	default:
		return genai.FinishReasonStop
	}
}

// Name implements model.LLM.
func (m *AnthropicModel) Name() string {
	return m.Config.Model
}

func (m *AnthropicModel) Capabilities() model.Capabilities {
	return capabilitiesFor(m.Name())
}

// GenerateContent implements model.LLM. Uses only ADK/genai types.
func (m *AnthropicModel) GenerateContent(ctx context.Context, req *model.LLMRequest, stream bool) iter.Seq2[*model.LLMResponse, error] {
	return func(yield func(*model.LLMResponse, error) bool) {
		params, err := buildAnthropicParams(req, m.Config)
		if err != nil {
			yield(nil, err)
			return
		}

		if stream {
			runAnthropicStreaming(ctx, m, params, yield)
		} else {
			runAnthropicNonStreaming(ctx, m, params, yield)
		}
	}
}

// buildAnthropicParams translates an ADK request into a Messages API request:
// model, system prompt, conversation, sampling options and tools, plus the
// prompt-cache breakpoints when cfg enables them.
func buildAnthropicParams(req *model.LLMRequest, cfg *AnthropicConfig) (anthropic.MessageNewParams, error) {
	if cfg == nil {
		cfg = &AnthropicConfig{}
	}
	messages, systemPrompt := genaiContentsToAnthropicMessages(req.Contents, req.Config)

	// Always prefer config model - req.Model may contain the model type ("anthropic") instead of model name
	modelName := cfg.Model
	if modelName == "" {
		modelName = req.Model
	}
	if modelName == "" || modelName == "anthropic" {
		modelName = "claude-sonnet-4-6"
	}

	params := anthropic.MessageNewParams{
		Model:     anthropic.Model(modelName),
		Messages:  messages,
		MaxTokens: defaultAnthropicMaxTokens, // required by the Messages API
	}
	if cfg.MaxTokens != nil {
		params.MaxTokens = *cfg.MaxTokens
	}
	if systemPrompt != "" {
		params.System = []anthropic.TextBlockParam{{Text: systemPrompt}}
	}
	applyAnthropicConfig(&params, cfg)
	schema, err := structuredOutputSchema(req.Config)
	if err != nil {
		return anthropic.MessageNewParams{}, err
	}
	if schema != nil {
		params.OutputConfig.Format = anthropic.JSONOutputFormatParam{Schema: schema}
	}
	if req.Config != nil && len(req.Config.Tools) > 0 {
		params.Tools = genaiToolsToAnthropicTools(req.Config.Tools)
	}
	if cfg.PromptCaching {
		markAnthropicCacheBreakpoints(&params, anthropicCacheControl(cfg.CacheTTL))
	}
	return params, nil
}

func applyAnthropicConfig(params *anthropic.MessageNewParams, cfg *AnthropicConfig) {
	if cfg.Temperature != nil {
		params.Temperature = anthropic.Float(*cfg.Temperature)
	}
	if cfg.TopP != nil {
		params.TopP = anthropic.Float(*cfg.TopP)
	}
	if cfg.TopK != nil {
		params.TopK = anthropic.Int(*cfg.TopK)
	}
}

// anthropicCacheControl builds the cache_control marker for the configured
// retention window. "" or "5m" leaves the TTL unset, which is the API's default
// 5-minute cache; "1h" opts into the 1-hour cache, which is billed at a higher
// cache-write rate (see v1alpha3.AnthropicConfig.CacheTTL for the trade-off).
func anthropicCacheControl(cacheTTL string) anthropic.CacheControlEphemeralParam {
	control := anthropic.NewCacheControlEphemeralParam()
	if cacheTTL == string(anthropic.CacheControlEphemeralTTLTTL1h) {
		control.TTL = anthropic.CacheControlEphemeralTTLTTL1h
	}
	return control
}

// markAnthropicCacheBreakpoints places the prompt-cache breakpoints on a request.
//
// The Messages API renders tools, then system, then messages, and caches the
// prefix up to each breakpoint, so marking the last tool definition, the last
// system block and the last block of the latest turn keeps the stable head of
// an agent loop cached while the conversation grows: each call reads the
// previous prefix from the cache and writes only the new turn. That uses three
// of the four breakpoints Anthropic allows per request.
//
// The conversation breakpoint walks back from the end because a turn can end
// in a block Anthropic refuses to cache (a thinking block, for which the SDK
// reports no cache_control slot).
func markAnthropicCacheBreakpoints(params *anthropic.MessageNewParams, control anthropic.CacheControlEphemeralParam) {
	if n := len(params.Tools); n > 0 {
		if slot := params.Tools[n-1].GetCacheControl(); slot != nil {
			*slot = control
		}
	}
	if n := len(params.System); n > 0 {
		params.System[n-1].CacheControl = control
	}
	for _, message := range slices.Backward(params.Messages) {
		for _, block := range slices.Backward(message.Content) {
			if slot := block.GetCacheControl(); slot != nil {
				*slot = control
				return
			}
		}
	}
}

// anthropicUsageToGenai folds Anthropic usage into the GenAI shape.
//
// Anthropic reports tokens served from the prompt cache and tokens written to
// it in their own fields, disjoint from input_tokens, whereas GenAI expects one
// prompt count with the cached portion as a breakdown of it. Folding them in
// keeps PromptTokenCount equal to the prompt the model actually saw whether or
// not caching is on, and CachedContentTokenCount says how much of it was a
// cache read.
func anthropicUsageToGenai(usage anthropic.Usage) *genai.GenerateContentResponseUsageMetadata {
	prompt := usage.InputTokens + usage.CacheReadInputTokens + usage.CacheCreationInputTokens
	if prompt == 0 && usage.OutputTokens == 0 {
		return nil
	}
	return &genai.GenerateContentResponseUsageMetadata{
		PromptTokenCount:        int32(prompt),
		CachedContentTokenCount: int32(usage.CacheReadInputTokens),
		CandidatesTokenCount:    int32(usage.OutputTokens),
	}
}

func genaiContentsToAnthropicMessages(contents []*genai.Content, config *genai.GenerateContentConfig) ([]anthropic.MessageParam, string) {
	systemPrompt := mergeSystemInstructionFromConfig("", config)

	// Collect function responses for matching with function calls
	functionResponses := make(map[string]*genai.FunctionResponse)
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

	var messages []anthropic.MessageParam
	for _, content := range contents {
		if content == nil {
			continue
		}
		role := strings.TrimSpace(content.Role)
		if role == "system" {
			continue // System messages handled separately
		}

		var textParts []string
		var functionCalls []*genai.FunctionCall
		var imageParts []struct {
			mimeType string
			data     []byte
		}

		for _, part := range content.Parts {
			if part == nil || part.Thought {
				continue
			}
			if part.Text != "" {
				textParts = append(textParts, part.Text)
			} else if part.FunctionCall != nil {
				functionCalls = append(functionCalls, part.FunctionCall)
			} else if part.InlineData != nil && strings.HasPrefix(part.InlineData.MIMEType, "image/") {
				imageParts = append(imageParts, struct {
					mimeType string
					data     []byte
				}{part.InlineData.MIMEType, part.InlineData.Data})
			}
		}

		// Handle assistant messages with tool use
		if len(functionCalls) > 0 && (role == "model" || role == "assistant") {
			// Rebuild assistant blocks in their original order so thinking and
			// redacted_thinking blocks reach Anthropic unmodified alongside tool_use.
			contentBlocks := make([]anthropic.ContentBlockParamUnion, 0, len(content.Parts))
			for _, part := range content.Parts {
				if part == nil {
					continue
				}
				if part.Thought {
					if block, ok := anthropicThoughtBlockParam(part); ok {
						contentBlocks = append(contentBlocks, block)
					}
					continue
				}
				if part.Text != "" {
					contentBlocks = append(contentBlocks, anthropic.NewTextBlock(part.Text))
				} else if part.FunctionCall != nil {
					fc := part.FunctionCall
					argsJSON, _ := json.Marshal(fc.Args)
					var inputMap map[string]any
					_ = json.Unmarshal(argsJSON, &inputMap)
					if inputMap == nil {
						inputMap = make(map[string]any)
					}
					contentBlocks = append(contentBlocks, anthropic.NewToolUseBlock(fc.ID, inputMap, fc.Name))
				}
			}
			messages = append(messages, anthropic.MessageParam{
				Role:    anthropic.MessageParamRoleAssistant,
				Content: contentBlocks,
			})

			// Add tool results as user message
			var toolResultBlocks []anthropic.ContentBlockParamUnion
			for _, fc := range functionCalls {
				contentStr := "No response available for this function call."
				if fr := functionResponses[fc.ID]; fr != nil {
					contentStr = extractFunctionResponseContent(fr.Response)
				}
				toolResultBlocks = append(toolResultBlocks, anthropic.NewToolResultBlock(fc.ID, contentStr, false))
			}
			messages = append(messages, anthropic.MessageParam{
				Role:    anthropic.MessageParamRoleUser,
				Content: toolResultBlocks,
			})
		} else {
			// Regular user message
			var contentBlocks []anthropic.ContentBlockParamUnion

			// Add images first
			for _, img := range imageParts {
				contentBlocks = append(contentBlocks, anthropic.NewImageBlockBase64(img.mimeType, base64.StdEncoding.EncodeToString(img.data)))
			}

			// Add text
			if len(textParts) > 0 {
				contentBlocks = append(contentBlocks, anthropic.NewTextBlock(strings.Join(textParts, "\n")))
			}

			if len(contentBlocks) > 0 {
				messages = append(messages, anthropic.MessageParam{
					Role:    anthropic.MessageParamRoleUser,
					Content: contentBlocks,
				})
			}
		}
	}

	return messages, systemPrompt
}

func genaiToolsToAnthropicTools(tools []*genai.Tool) []anthropic.ToolUnionParam {
	var out []anthropic.ToolUnionParam
	for _, t := range tools {
		if t == nil || t.FunctionDeclarations == nil {
			continue
		}
		for _, fd := range t.FunctionDeclarations {
			if fd == nil {
				continue
			}
			// Build input schema
			inputSchema := anthropic.ToolInputSchemaParam{
				Properties: make(map[string]any),
			}
			var m map[string]any
			if fd.ParametersJsonSchema != nil {
				m = parametersJsonSchemaToMap(fd.ParametersJsonSchema)
			} else if fd.Parameters != nil {
				m = genaiSchemaToMap(fd.Parameters)
			}
			if props, ok := m["properties"].(map[string]any); ok {
				inputSchema.Properties = props
			}
			if required, ok := m["required"].([]any); ok {
				reqStrings := make([]string, 0, len(required))
				for _, r := range required {
					if s, ok := r.(string); ok {
						reqStrings = append(reqStrings, s)
					}
				}
				inputSchema.Required = reqStrings
			}

			tool := anthropic.ToolParam{
				Name:        fd.Name,
				Description: anthropic.String(fd.Description),
				InputSchema: inputSchema,
			}
			out = append(out, anthropic.ToolUnionParam{OfTool: &tool})
		}
	}
	return out
}

type anthropicStreamBlockKind uint8

const (
	anthropicBlockText anthropicStreamBlockKind = iota + 1
	anthropicBlockThinking
	anthropicBlockRedactedThinking
	anthropicBlockToolUse
)

type anthropicStreamBlock struct {
	kind      anthropicStreamBlockKind
	text      strings.Builder
	thinking  strings.Builder
	signature strings.Builder
	data      string
	id        string
	name      string
	inputJSON strings.Builder
}

func (b *anthropicStreamBlock) toGenAIPart() *genai.Part {
	switch b.kind {
	case anthropicBlockThinking:
		thinking := b.thinking.String()
		signature := b.signature.String()
		if thinking == "" && signature == "" {
			return nil
		}
		return newAnthropicThinkingPart(thinking, signature)
	case anthropicBlockRedactedThinking:
		if b.data == "" {
			return nil
		}
		return newAnthropicRedactedThinkingPart(b.data)
	case anthropicBlockText:
		text := b.text.String()
		if text == "" {
			return nil
		}
		return &genai.Part{Text: text}
	case anthropicBlockToolUse:
		var args map[string]any
		if raw := b.inputJSON.String(); raw != "" {
			_ = json.Unmarshal([]byte(raw), &args)
		}
		if b.name == "" && b.id == "" {
			return nil
		}
		p := genai.NewPartFromFunctionCall(b.name, args)
		p.FunctionCall.ID = b.id
		return p
	default:
		return nil
	}
}

func runAnthropicStreaming(ctx context.Context, m *AnthropicModel, params anthropic.MessageNewParams, yield func(*model.LLMResponse, error) bool) {
	stream := m.Client.Messages.NewStreaming(ctx, params, anthropicPassthroughOpts(ctx, m.Config)...)
	defer stream.Close()

	blocks := make(map[int]*anthropicStreamBlock)
	var stopReason anthropic.StopReason
	// message_start carries the input-side counts (including the prompt-cache
	// breakdown); message_delta carries the final output count.
	var usage anthropic.Usage

	for stream.Next() {
		event := stream.Current()

		switch e := event.AsAny().(type) {
		case anthropic.MessageStartEvent:
			usage = e.Message.Usage
		case anthropic.ContentBlockStartEvent:
			idx := int(e.Index)
			switch b := e.ContentBlock.AsAny().(type) {
			case anthropic.TextBlock:
				block := &anthropicStreamBlock{kind: anthropicBlockText}
				block.text.WriteString(b.Text)
				blocks[idx] = block
			case anthropic.ThinkingBlock:
				block := &anthropicStreamBlock{kind: anthropicBlockThinking}
				block.thinking.WriteString(b.Thinking)
				block.signature.WriteString(b.Signature)
				blocks[idx] = block
			case anthropic.RedactedThinkingBlock:
				blocks[idx] = &anthropicStreamBlock{
					kind: anthropicBlockRedactedThinking,
					data: b.Data,
				}
			case anthropic.ToolUseBlock:
				blocks[idx] = &anthropicStreamBlock{
					kind: anthropicBlockToolUse,
					id:   b.ID,
					name: b.Name,
				}
			}
		case anthropic.ContentBlockDeltaEvent:
			idx := int(e.Index)
			switch d := e.Delta.AsAny().(type) {
			case anthropic.TextDelta:
				block := blocks[idx]
				if block == nil {
					block = &anthropicStreamBlock{kind: anthropicBlockText}
					blocks[idx] = block
				}
				block.text.WriteString(d.Text)
				if !yield(&model.LLMResponse{
					Partial:      true,
					TurnComplete: false,
					Content:      &genai.Content{Role: string(genai.RoleModel), Parts: []*genai.Part{{Text: d.Text}}},
				}, nil) {
					return
				}
			case anthropic.ThinkingDelta:
				block := blocks[idx]
				if block == nil {
					block = &anthropicStreamBlock{kind: anthropicBlockThinking}
					blocks[idx] = block
				}
				block.thinking.WriteString(d.Thinking)
			case anthropic.SignatureDelta:
				block := blocks[idx]
				if block == nil {
					block = &anthropicStreamBlock{kind: anthropicBlockThinking}
					blocks[idx] = block
				}
				block.signature.WriteString(d.Signature)
			case anthropic.InputJSONDelta:
				if block := blocks[idx]; block != nil && block.kind == anthropicBlockToolUse {
					block.inputJSON.WriteString(d.PartialJSON)
				}
			}
		case anthropic.MessageDeltaEvent:
			stopReason = e.Delta.StopReason
			usage.OutputTokens = e.Usage.OutputTokens
		}
	}

	if err := stream.Err(); err != nil {
		if ctx.Err() == context.Canceled {
			return
		}
		_ = yield(&model.LLMResponse{ErrorCode: "STREAM_ERROR", ErrorMessage: err.Error()}, nil)
		return
	}

	indices := make([]int, 0, len(blocks))
	for idx := range blocks {
		indices = append(indices, idx)
	}
	slices.Sort(indices)

	finalParts := make([]*genai.Part, 0, len(indices))
	for _, idx := range indices {
		if part := blocks[idx].toGenAIPart(); part != nil {
			finalParts = append(finalParts, part)
		}
	}

	resp := &model.LLMResponse{
		Partial:       false,
		TurnComplete:  true,
		FinishReason:  anthropicStopReasonToGenai(stopReason),
		UsageMetadata: anthropicUsageToGenai(usage),
		Content:       &genai.Content{Role: string(genai.RoleModel), Parts: finalParts},
	}
	_ = yield(resp, nil)
}

func runAnthropicNonStreaming(ctx context.Context, m *AnthropicModel, params anthropic.MessageNewParams, yield func(*model.LLMResponse, error) bool) {
	message, err := m.Client.Messages.New(ctx, params, anthropicPassthroughOpts(ctx, m.Config)...)
	if err != nil {
		yield(nil, fmt.Errorf("anthropic API error: %w", err))
		return
	}

	// Build parts from response content
	parts := make([]*genai.Part, 0, len(message.Content))
	for _, block := range message.Content {
		switch b := block.AsAny().(type) {
		case anthropic.ThinkingBlock:
			if b.Thinking != "" || b.Signature != "" {
				parts = append(parts, newAnthropicThinkingPart(b.Thinking, b.Signature))
			}
		case anthropic.RedactedThinkingBlock:
			if b.Data != "" {
				parts = append(parts, newAnthropicRedactedThinkingPart(b.Data))
			}
		case anthropic.TextBlock:
			parts = append(parts, &genai.Part{Text: b.Text})
		case anthropic.ToolUseBlock:
			// Convert input to map[string]interface{}
			var args map[string]any
			inputBytes, _ := json.Marshal(b.Input)
			_ = json.Unmarshal(inputBytes, &args)
			p := genai.NewPartFromFunctionCall(b.Name, args)
			p.FunctionCall.ID = b.ID
			parts = append(parts, p)
		}
	}

	resp := &model.LLMResponse{
		Partial:       false,
		TurnComplete:  true,
		FinishReason:  anthropicStopReasonToGenai(message.StopReason),
		UsageMetadata: anthropicUsageToGenai(message.Usage),
		Content:       &genai.Content{Role: string(genai.RoleModel), Parts: parts},
	}
	yield(resp, nil)
}
