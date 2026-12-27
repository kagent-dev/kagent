package models

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/anthropics/anthropic-sdk-go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/adk/v2/model"
	"google.golang.org/genai"
)

// anthropicAgentLoopRequest is a typical agent-loop request: a system prompt,
// two tools, a completed tool call and a fresh user turn.
func anthropicAgentLoopRequest() *model.LLMRequest {
	return &model.LLMRequest{
		Model: "anthropic",
		Contents: []*genai.Content{
			{Role: "user", Parts: []*genai.Part{{Text: "list the pods"}}},
			{Role: "model", Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{ID: "call-1", Name: "list_pods", Args: map[string]any{}}}}},
			{Role: "user", Parts: []*genai.Part{{FunctionResponse: &genai.FunctionResponse{ID: "call-1", Name: "list_pods", Response: map[string]any{"result": "pod-a"}}}}},
			{Role: "user", Parts: []*genai.Part{{Text: "anything else?"}}},
		},
		Config: &genai.GenerateContentConfig{
			SystemInstruction: &genai.Content{Parts: []*genai.Part{{Text: "You are a Kubernetes assistant."}}},
			Tools: []*genai.Tool{{FunctionDeclarations: []*genai.FunctionDeclaration{
				{Name: "get_weather", Description: "lookup weather"},
				{Name: "list_pods", Description: "list pods"},
			}}},
		},
	}
}

// wireRequest is the Messages API body as the SDK serializes it, so the tests
// assert what Anthropic receives rather than SDK-internal field layout.
type wireRequest struct {
	System   []map[string]any `json:"system"`
	Tools    []map[string]any `json:"tools"`
	Messages []struct {
		Role    string           `json:"role"`
		Content []map[string]any `json:"content"`
	} `json:"messages"`
}

func decodeWireRequest(t *testing.T, body []byte) wireRequest {
	t.Helper()
	var req wireRequest
	require.NoError(t, json.Unmarshal(body, &req))
	return req
}

func marshalParams(t *testing.T, params anthropic.MessageNewParams) []byte {
	t.Helper()
	body, err := json.Marshal(params)
	require.NoError(t, err)
	return body
}

func lastBlock(t *testing.T, blocks []map[string]any) map[string]any {
	t.Helper()
	require.NotEmpty(t, blocks)
	return blocks[len(blocks)-1]
}

func TestBuildAnthropicParamsWithoutPromptCachingSendsNoBreakpoints(t *testing.T) {
	params, err := buildAnthropicParams(anthropicAgentLoopRequest(), &AnthropicConfig{Model: "claude-sonnet-4-6"})
	require.NoError(t, err)

	body := marshalParams(t, params)
	assert.NotContains(t, string(body), "cache_control")
	wire := decodeWireRequest(t, body)
	require.Len(t, wire.System, 1)
	require.Len(t, wire.Tools, 2)
	require.Len(t, wire.Messages, 4)
}

func TestBuildAnthropicParamsPromptCachingMarksToolsSystemAndLatestTurn(t *testing.T) {
	tests := []struct {
		name     string
		cacheTTL string
		want     map[string]any
	}{
		{name: "default TTL leaves ttl unset", cacheTTL: "", want: map[string]any{"type": "ephemeral"}},
		{name: `"5m" leaves ttl unset`, cacheTTL: "5m", want: map[string]any{"type": "ephemeral"}},
		{name: `"1h" requests the hour-long cache`, cacheTTL: "1h", want: map[string]any{"type": "ephemeral", "ttl": "1h"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			params, err := buildAnthropicParams(anthropicAgentLoopRequest(), &AnthropicConfig{Model: "claude-sonnet-4-6", PromptCaching: true, CacheTTL: tt.cacheTTL})
			require.NoError(t, err)

			body := marshalParams(t, params)
			assert.Equal(t, 3, strings.Count(string(body), `"cache_control"`), "one breakpoint each for tools, system and the latest turn: %s", body)
			wire := decodeWireRequest(t, body)

			// Tools render first: the marker sits on the last definition so the whole list is one cached prefix.
			assert.Equal(t, tt.want, lastBlock(t, wire.Tools)["cache_control"])
			assert.NotContains(t, wire.Tools[0], "cache_control", "earlier tools must stay unmarked")
			assert.Equal(t, "list_pods", lastBlock(t, wire.Tools)["name"], "tool order must be preserved")

			assert.Equal(t, tt.want, lastBlock(t, wire.System)["cache_control"])

			last := wire.Messages[len(wire.Messages)-1]
			assert.Equal(t, "user", last.Role)
			assert.Equal(t, tt.want, lastBlock(t, last.Content)["cache_control"])
			for _, message := range wire.Messages[:len(wire.Messages)-1] {
				for _, block := range message.Content {
					assert.NotContains(t, block, "cache_control", "only the latest turn carries the moving breakpoint")
				}
			}
		})
	}
}

func TestBuildAnthropicParamsPromptCachingMarksTrailingToolResult(t *testing.T) {
	req := anthropicAgentLoopRequest()
	req.Contents = req.Contents[:3] // the turn ends with the tool result

	params, err := buildAnthropicParams(req, &AnthropicConfig{Model: "claude-sonnet-4-6", PromptCaching: true})
	require.NoError(t, err)

	wire := decodeWireRequest(t, marshalParams(t, params))
	last := wire.Messages[len(wire.Messages)-1]
	block := lastBlock(t, last.Content)
	assert.Equal(t, "tool_result", block["type"])
	assert.Equal(t, map[string]any{"type": "ephemeral"}, block["cache_control"])
}

func TestBuildAnthropicParamsPromptCachingWithoutToolsOrSystem(t *testing.T) {
	req := &model.LLMRequest{Contents: []*genai.Content{{Role: "user", Parts: []*genai.Part{{Text: "hi"}}}}}

	params, err := buildAnthropicParams(req, &AnthropicConfig{Model: "claude-sonnet-4-6", PromptCaching: true})
	require.NoError(t, err)

	body := marshalParams(t, params)
	assert.Equal(t, 1, strings.Count(string(body), `"cache_control"`), "only the conversation breakpoint applies: %s", body)
	wire := decodeWireRequest(t, body)
	assert.Empty(t, wire.System)
	assert.Empty(t, wire.Tools)
	assert.Equal(t, map[string]any{"type": "ephemeral"}, lastBlock(t, wire.Messages[0].Content)["cache_control"])
}

func TestAnthropicUsageToGenai(t *testing.T) {
	tests := []struct {
		name  string
		usage anthropic.Usage
		want  *genai.GenerateContentResponseUsageMetadata
	}{
		{name: "no usage", usage: anthropic.Usage{}, want: nil},
		{
			name:  "uncached",
			usage: anthropic.Usage{InputTokens: 10, OutputTokens: 5},
			want:  &genai.GenerateContentResponseUsageMetadata{PromptTokenCount: 10, CandidatesTokenCount: 5},
		},
		{
			name:  "cache read and write fold into the prompt count",
			usage: anthropic.Usage{InputTokens: 4, CacheReadInputTokens: 900, CacheCreationInputTokens: 96, OutputTokens: 5},
			want:  &genai.GenerateContentResponseUsageMetadata{PromptTokenCount: 1000, CachedContentTokenCount: 900, CandidatesTokenCount: 5},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, anthropicUsageToGenai(tt.usage))
		})
	}
}

// anthropicTestServer serves canned Messages API responses and records the
// request body the SDK sent.
func anthropicTestServer(t *testing.T, handler func(w http.ResponseWriter)) (*AnthropicModel, *[]byte) {
	t.Helper()
	var captured []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		captured = body
		handler(w)
	}))
	t.Cleanup(server.Close)

	m, err := newAnthropicModelFromConfig(context.Background(), &AnthropicConfig{Model: "claude-sonnet-4-6", BaseUrl: server.URL, PromptCaching: true}, "test-key")
	require.NoError(t, err)
	return m, &captured
}

func finalResponse(t *testing.T, m *AnthropicModel, stream bool) *model.LLMResponse {
	t.Helper()
	var final *model.LLMResponse
	for resp, err := range m.GenerateContent(context.Background(), anthropicAgentLoopRequest(), stream) {
		require.NoError(t, err)
		require.Empty(t, resp.ErrorMessage)
		if resp.TurnComplete {
			final = resp
		}
	}
	require.NotNil(t, final, "no final response yielded")
	return final
}

func TestAnthropicNonStreamingCarriesBreakpointsAndCacheUsage(t *testing.T) {
	m, captured := anthropicTestServer(t, func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"msg_1","type":"message","role":"assistant","model":"claude-sonnet-4-6",
			"content":[{"type":"text","text":"pod-a"}],"stop_reason":"end_turn","stop_sequence":null,
			"usage":{"input_tokens":4,"cache_creation_input_tokens":96,"cache_read_input_tokens":900,"output_tokens":5}}`)
	})

	final := finalResponse(t, m, false)

	wire := decodeWireRequest(t, *captured)
	assert.Equal(t, map[string]any{"type": "ephemeral"}, lastBlock(t, wire.System)["cache_control"])
	assert.Equal(t, map[string]any{"type": "ephemeral"}, lastBlock(t, wire.Tools)["cache_control"])
	assert.Equal(t, map[string]any{"type": "ephemeral"}, lastBlock(t, wire.Messages[len(wire.Messages)-1].Content)["cache_control"])
	assert.Equal(t, &genai.GenerateContentResponseUsageMetadata{PromptTokenCount: 1000, CachedContentTokenCount: 900, CandidatesTokenCount: 5}, final.UsageMetadata)
	require.Len(t, final.Content.Parts, 1)
	assert.Equal(t, "pod-a", final.Content.Parts[0].Text)
}

func TestAnthropicStreamingCarriesBreakpointsAndCacheUsage(t *testing.T) {
	events := []string{
		`{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"claude-sonnet-4-6","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":4,"cache_creation_input_tokens":96,"cache_read_input_tokens":900,"output_tokens":1}}}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"pod-a"}}`,
		`{"type":"content_block_stop","index":0}`,
		`{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":5}}`,
		`{"type":"message_stop"}`,
	}
	m, captured := anthropicTestServer(t, func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "text/event-stream")
		for _, event := range events {
			var envelope struct {
				Type string `json:"type"`
			}
			require.NoError(t, json.Unmarshal([]byte(event), &envelope))
			_, _ = io.WriteString(w, "event: "+envelope.Type+"\ndata: "+event+"\n\n")
		}
	})

	final := finalResponse(t, m, true)

	wire := decodeWireRequest(t, *captured)
	assert.Equal(t, map[string]any{"type": "ephemeral"}, lastBlock(t, wire.System)["cache_control"])
	assert.Equal(t, map[string]any{"type": "ephemeral"}, lastBlock(t, wire.Tools)["cache_control"])
	assert.Equal(t, map[string]any{"type": "ephemeral"}, lastBlock(t, wire.Messages[len(wire.Messages)-1].Content)["cache_control"])
	assert.Equal(t, &genai.GenerateContentResponseUsageMetadata{PromptTokenCount: 1000, CachedContentTokenCount: 900, CandidatesTokenCount: 5}, final.UsageMetadata)
	require.Len(t, final.Content.Parts, 1)
	assert.Equal(t, "pod-a", final.Content.Parts[0].Text)
}

func TestAnthropicModelGenerateContentSendsStructuredOutputWithTools(t *testing.T) {
	var body map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		encoded, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(encoded, &body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{
			"id":"msg-1","type":"message","role":"assistant","model":"claude-sonnet-4-5",
			"content":[{"type":"text","text":"{\"answer\":4}"}],
			"stop_reason":"end_turn","stop_sequence":null,
			"usage":{"input_tokens":1,"output_tokens":1}
		}`)
	}))
	defer server.Close()

	llm, err := newAnthropicModelFromConfig(context.Background(), &AnthropicConfig{
		Model:   "claude-sonnet-4-5",
		BaseUrl: server.URL,
	}, "test-key")
	if err != nil {
		t.Fatal(err)
	}
	schema := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"answer": map[string]any{"type": "integer"},
			"due":    map[string]any{"type": "string", "format": "date-time", "pattern": "^2026-"},
		},
		"required":             []any{"answer"},
		"additionalProperties": false,
	}
	request := &model.LLMRequest{
		Contents: []*genai.Content{{Role: "user", Parts: []*genai.Part{{Text: "calculate"}}}},
		Config: &genai.GenerateContentConfig{
			ResponseJsonSchema: schema,
			Tools: []*genai.Tool{{FunctionDeclarations: []*genai.FunctionDeclaration{{
				Name: "calculator", ParametersJsonSchema: map[string]any{"type": "object", "properties": map[string]any{}},
			}}}},
		},
	}
	for _, generateErr := range llm.GenerateContent(context.Background(), request, false) {
		if generateErr != nil {
			t.Fatalf("GenerateContent error: %v", generateErr)
		}
	}

	outputConfig, ok := body["output_config"].(map[string]any)
	if !ok {
		t.Fatalf("output_config = %#v", body["output_config"])
	}
	format, ok := outputConfig["format"].(map[string]any)
	if !ok || format["type"] != "json_schema" {
		t.Fatalf("output_config.format = %#v", outputConfig["format"])
	}
	if gotSchema, ok := format["schema"].(map[string]any); !ok || gotSchema["additionalProperties"] != false {
		t.Fatalf("output_config.format.schema = %#v", format["schema"])
	}
	due := format["schema"].(map[string]any)["properties"].(map[string]any)["due"]
	if want := map[string]any{"type": "string", "format": "date-time", "pattern": "^2026-"}; !reflect.DeepEqual(due, want) {
		t.Fatalf("output_config.format.schema due = %#v, want %#v", due, want)
	}
	if tools, ok := body["tools"].([]any); !ok || len(tools) != 1 {
		t.Fatalf("tools = %#v, want one tool", body["tools"])
	}
}

// ADK's own tools, transfer_to_agent among them, declare their arguments as a
// genai.Schema in Parameters rather than as ParametersJsonSchema.
func TestGenaiToolsToAnthropicToolsReadsParameters(t *testing.T) {
	tools := genaiToolsToAnthropicTools([]*genai.Tool{{FunctionDeclarations: []*genai.FunctionDeclaration{{
		Name:        "transfer_to_agent",
		Description: "Transfer the question to another agent.",
		Parameters: &genai.Schema{
			Type: genai.TypeObject,
			Properties: map[string]*genai.Schema{
				"agent_name": {Type: genai.TypeString, Enum: []string{"child"}},
			},
			Required: []string{"agent_name"},
		},
	}}}})

	require.Len(t, tools, 1)
	schema := tools[0].OfTool.InputSchema
	require.Equal(t, []string{"agent_name"}, schema.Required)
	require.Equal(t, map[string]any{"type": "string", "enum": []any{"child"}}, schema.Properties.(map[string]any)["agent_name"])
}

func TestAnthropicStreamingToolCallsKeepBlockOrder(t *testing.T) {
	const n = 8
	events := []string{
		`{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"claude-sonnet-4-6","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":4,"output_tokens":1}}}`,
	}
	var wantIDs []string
	for i := range n {
		id := "call-" + string(rune('a'+i))
		wantIDs = append(wantIDs, id)
		events = append(events,
			`{"type":"content_block_start","index":`+string(rune('0'+i))+`,"content_block":{"type":"tool_use","id":"`+id+`","name":"tool_`+string(rune('a'+i))+`","input":{}}}`,
			`{"type":"content_block_delta","index":`+string(rune('0'+i))+`,"delta":{"type":"input_json_delta","partial_json":"{}"}}`,
			`{"type":"content_block_stop","index":`+string(rune('0'+i))+`}`,
		)
	}
	events = append(events,
		`{"type":"message_delta","delta":{"stop_reason":"tool_use","stop_sequence":null},"usage":{"output_tokens":5}}`,
		`{"type":"message_stop"}`,
	)
	m, _ := anthropicTestServer(t, func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "text/event-stream")
		for _, event := range events {
			var envelope struct {
				Type string `json:"type"`
			}
			require.NoError(t, json.Unmarshal([]byte(event), &envelope))
			_, _ = io.WriteString(w, "event: "+envelope.Type+"\ndata: "+event+"\n\n")
		}
	})

	final := finalResponse(t, m, true)

	var gotIDs []string
	for _, p := range final.Content.Parts {
		if p.FunctionCall != nil {
			gotIDs = append(gotIDs, p.FunctionCall.ID)
		}
	}
	assert.Equal(t, wantIDs, gotIDs)
}

func writeAnthropicSSE(t *testing.T, w http.ResponseWriter, events []string) {
	t.Helper()
	w.Header().Set("Content-Type", "text/event-stream")
	for _, event := range events {
		var envelope struct {
			Type string `json:"type"`
		}
		require.NoError(t, json.Unmarshal([]byte(event), &envelope))
		_, _ = io.WriteString(w, "event: "+envelope.Type+"\ndata: "+event+"\n\n")
	}
}

func roundTripContentJSON(t *testing.T, c *genai.Content) *genai.Content {
	t.Helper()
	raw, err := json.Marshal(c)
	require.NoError(t, err)
	var out genai.Content
	require.NoError(t, json.Unmarshal(raw, &out))
	return &out
}

func TestAnthropicNonStreamingPreservesThinkingAndRedactedThinking(t *testing.T) {
	tests := []struct {
		name        string
		response    string
		assertParts func(t *testing.T, parts []*genai.Part)
	}{
		{
			name: "thinking with text, redacted_thinking, text, and tool_use keep order",
			response: `{"id":"msg_1","type":"message","role":"assistant","model":"claude-sonnet-4-6",
				"content":[
					{"type":"thinking","thinking":"step one","signature":"sig_1"},
					{"type":"redacted_thinking","data":"enc_blob_1"},
					{"type":"text","text":"Calling tool now."},
					{"type":"tool_use","id":"call_1","name":"list_pods","input":{"ns":"default"}}
				],
				"stop_reason":"tool_use","stop_sequence":null,
				"usage":{"input_tokens":10,"output_tokens":20}}`,
			assertParts: func(t *testing.T, parts []*genai.Part) {
				require.Len(t, parts, 4)

				assert.True(t, parts[0].Thought)
				assert.Equal(t, "step one", parts[0].Text)
				assert.Equal(t, []byte("sig_1"), parts[0].ThoughtSignature)
				assert.False(t, isAnthropicRedactedThinking(parts[0]))

				assert.True(t, parts[1].Thought)
				assert.Empty(t, parts[1].Text)
				assert.Equal(t, []byte("enc_blob_1"), parts[1].ThoughtSignature)
				assert.True(t, isAnthropicRedactedThinking(parts[1]))

				assert.False(t, parts[2].Thought)
				assert.Equal(t, "Calling tool now.", parts[2].Text)

				require.NotNil(t, parts[3].FunctionCall)
				assert.Equal(t, "call_1", parts[3].FunctionCall.ID)
				assert.Equal(t, "list_pods", parts[3].FunctionCall.Name)
				assert.Equal(t, map[string]any{"ns": "default"}, parts[3].FunctionCall.Args)
			},
		},
		{
			name: "empty thinking text with signature (Haiku 5.5)",
			response: `{"id":"msg_2","type":"message","role":"assistant","model":"claude-haiku-5-5",
				"content":[
					{"type":"thinking","thinking":"","signature":"sig_haiku_only"},
					{"type":"tool_use","id":"call_2","name":"list_pods","input":{}}
				],
				"stop_reason":"tool_use","stop_sequence":null,
				"usage":{"input_tokens":10,"output_tokens":15}}`,
			assertParts: func(t *testing.T, parts []*genai.Part) {
				require.Len(t, parts, 2)

				assert.True(t, parts[0].Thought)
				assert.Empty(t, parts[0].Text)
				assert.Equal(t, []byte("sig_haiku_only"), parts[0].ThoughtSignature)
				assert.False(t, isAnthropicRedactedThinking(parts[0]))

				require.NotNil(t, parts[1].FunctionCall)
				assert.Equal(t, "call_2", parts[1].FunctionCall.ID)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m, _ := anthropicTestServer(t, func(w http.ResponseWriter) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, tt.response)
			})
			final := finalResponse(t, m, false)
			tt.assertParts(t, final.Content.Parts)
		})
	}
}

func TestAnthropicStreamingPreservesThinkingAndRedactedThinking(t *testing.T) {
	tests := []struct {
		name        string
		events      []string
		wantPartial []string
		assertParts func(t *testing.T, parts []*genai.Part)
	}{
		{
			name: "thinking deltas, signature delta, redacted_thinking, text, and tool_use preserve block order",
			events: []string{
				`{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"claude-sonnet-4-6","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":10,"output_tokens":1}}}`,
				`{"type":"content_block_start","index":0,"content_block":{"type":"redacted_thinking","data":"enc_stream_0"}}`,
				`{"type":"content_block_stop","index":0}`,
				`{"type":"content_block_start","index":1,"content_block":{"type":"thinking","thinking":""}}`,
				`{"type":"content_block_delta","index":1,"delta":{"type":"thinking_delta","thinking":"first "}}`,
				`{"type":"content_block_delta","index":1,"delta":{"type":"thinking_delta","thinking":"thought"}}`,
				`{"type":"content_block_delta","index":1,"delta":{"type":"signature_delta","signature":"sig_part_"}}`,
				`{"type":"content_block_delta","index":1,"delta":{"type":"signature_delta","signature":"1"}}`,
				`{"type":"content_block_stop","index":1}`,
				`{"type":"content_block_start","index":2,"content_block":{"type":"text","text":""}}`,
				`{"type":"content_block_delta","index":2,"delta":{"type":"text_delta","text":"Working "}}`,
				`{"type":"content_block_delta","index":2,"delta":{"type":"text_delta","text":"on it."}}`,
				`{"type":"content_block_stop","index":2}`,
				`{"type":"content_block_start","index":3,"content_block":{"type":"tool_use","id":"call_1","name":"list_pods","input":{}}}`,
				`{"type":"content_block_delta","index":3,"delta":{"type":"input_json_delta","partial_json":"{\"ns\":\"kube-system\"}"}}`,
				`{"type":"content_block_stop","index":3}`,
				`{"type":"message_delta","delta":{"stop_reason":"tool_use","stop_sequence":null},"usage":{"output_tokens":25}}`,
				`{"type":"message_stop"}`,
			},
			wantPartial: []string{"Working ", "on it."},
			assertParts: func(t *testing.T, parts []*genai.Part) {
				require.Len(t, parts, 4)

				assert.True(t, parts[0].Thought)
				assert.Empty(t, parts[0].Text)
				assert.Equal(t, []byte("enc_stream_0"), parts[0].ThoughtSignature)
				assert.True(t, isAnthropicRedactedThinking(parts[0]))

				assert.True(t, parts[1].Thought)
				assert.Equal(t, "first thought", parts[1].Text)
				assert.Equal(t, []byte("sig_part_1"), parts[1].ThoughtSignature)
				assert.False(t, isAnthropicRedactedThinking(parts[1]))

				assert.False(t, parts[2].Thought)
				assert.Equal(t, "Working on it.", parts[2].Text)

				require.NotNil(t, parts[3].FunctionCall)
				assert.Equal(t, "call_1", parts[3].FunctionCall.ID)
				assert.Equal(t, "list_pods", parts[3].FunctionCall.Name)
				assert.Equal(t, map[string]any{"ns": "kube-system"}, parts[3].FunctionCall.Args)
			},
		},
		{
			name: "empty thinking text with only signature_delta (Haiku 5.5)",
			events: []string{
				`{"type":"message_start","message":{"id":"msg_2","type":"message","role":"assistant","model":"claude-haiku-5-5","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":8,"output_tokens":1}}}`,
				`{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`,
				`{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"sig_haiku_stream"}}`,
				`{"type":"content_block_stop","index":0}`,
				`{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"call_haiku","name":"list_pods","input":{}}}`,
				`{"type":"content_block_stop","index":1}`,
				`{"type":"message_delta","delta":{"stop_reason":"tool_use","stop_sequence":null},"usage":{"output_tokens":12}}`,
				`{"type":"message_stop"}`,
			},
			assertParts: func(t *testing.T, parts []*genai.Part) {
				require.Len(t, parts, 2)

				assert.True(t, parts[0].Thought)
				assert.Empty(t, parts[0].Text)
				assert.Equal(t, []byte("sig_haiku_stream"), parts[0].ThoughtSignature)
				assert.False(t, isAnthropicRedactedThinking(parts[0]))

				require.NotNil(t, parts[1].FunctionCall)
				assert.Equal(t, "call_haiku", parts[1].FunctionCall.ID)
			},
		},
		{
			name: "interleaved thinking between multiple tool calls preserves block order",
			events: []string{
				`{"type":"message_start","message":{"id":"msg_3","type":"message","role":"assistant","model":"claude-sonnet-4-6","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":8,"output_tokens":1}}}`,
				`{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`,
				`{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"before first"}}`,
				`{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"sig_a"}}`,
				`{"type":"content_block_stop","index":0}`,
				`{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"call_a","name":"tool_a","input":{}}}`,
				`{"type":"content_block_stop","index":1}`,
				`{"type":"content_block_start","index":2,"content_block":{"type":"thinking","thinking":""}}`,
				`{"type":"content_block_delta","index":2,"delta":{"type":"thinking_delta","thinking":"before second"}}`,
				`{"type":"content_block_delta","index":2,"delta":{"type":"signature_delta","signature":"sig_b"}}`,
				`{"type":"content_block_stop","index":2}`,
				`{"type":"content_block_start","index":3,"content_block":{"type":"tool_use","id":"call_b","name":"tool_b","input":{}}}`,
				`{"type":"content_block_stop","index":3}`,
				`{"type":"message_delta","delta":{"stop_reason":"tool_use","stop_sequence":null},"usage":{"output_tokens":20}}`,
				`{"type":"message_stop"}`,
			},
			assertParts: func(t *testing.T, parts []*genai.Part) {
				require.Len(t, parts, 4)
				assert.Equal(t, "before first", parts[0].Text)
				assert.Equal(t, []byte("sig_a"), parts[0].ThoughtSignature)
				require.NotNil(t, parts[1].FunctionCall)
				assert.Equal(t, "call_a", parts[1].FunctionCall.ID)
				assert.Equal(t, "before second", parts[2].Text)
				assert.Equal(t, []byte("sig_b"), parts[2].ThoughtSignature)
				require.NotNil(t, parts[3].FunctionCall)
				assert.Equal(t, "call_b", parts[3].FunctionCall.ID)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m, _ := anthropicTestServer(t, func(w http.ResponseWriter) {
				writeAnthropicSSE(t, w, tt.events)
			})
			var partials []string
			var final *model.LLMResponse
			for resp, err := range m.GenerateContent(context.Background(), anthropicAgentLoopRequest(), true) {
				require.NoError(t, err)
				require.Empty(t, resp.ErrorMessage)
				if resp.Partial && resp.Content != nil {
					for _, p := range resp.Content.Parts {
						partials = append(partials, p.Text)
					}
				}
				if resp.TurnComplete {
					final = resp
				}
			}
			require.NotNil(t, final)
			assert.Equal(t, tt.wantPartial, partials)
			tt.assertParts(t, final.Content.Parts)
		})
	}
}

func TestGenaiContentsToAnthropicMessagesThinkingBlocks(t *testing.T) {
	t.Run("preserves thinking, empty thinking, and redacted_thinking across multiple turns in order", func(t *testing.T) {
		req := &model.LLMRequest{
			Contents: []*genai.Content{
				{Role: "user", Parts: []*genai.Part{{Text: "inspect cluster"}}},
				{Role: "model", Parts: []*genai.Part{
					newAnthropicThinkingPart("need pod list", "sig_1"),
					{Text: "Listing pods."},
					{FunctionCall: &genai.FunctionCall{ID: "call_1", Name: "list_pods", Args: map[string]any{"ns": "default"}}},
				}},
				{Role: "user", Parts: []*genai.Part{
					{FunctionResponse: &genai.FunctionResponse{ID: "call_1", Name: "list_pods", Response: map[string]any{"result": "pod-a"}}},
				}},
				{Role: "model", Parts: []*genai.Part{
					newAnthropicThinkingPart("", "sig_2_empty"),
					newAnthropicRedactedThinkingPart("enc_data_2"),
					{FunctionCall: &genai.FunctionCall{ID: "call_2", Name: "get_logs", Args: map[string]any{"pod": "pod-a"}}},
				}},
				{Role: "user", Parts: []*genai.Part{
					{FunctionResponse: &genai.FunctionResponse{ID: "call_2", Name: "get_logs", Response: map[string]any{"result": "healthy"}}},
				}},
			},
		}

		params, err := buildAnthropicParams(req, &AnthropicConfig{Model: "claude-haiku-5-5", PromptCaching: true})
		require.NoError(t, err)
		wire := decodeWireRequest(t, marshalParams(t, params))
		require.Len(t, wire.Messages, 5)

		assert.Equal(t, "assistant", wire.Messages[1].Role)
		assert.Equal(t, []map[string]any{
			{"type": "thinking", "thinking": "need pod list", "signature": "sig_1"},
			{"type": "text", "text": "Listing pods."},
			{"type": "tool_use", "id": "call_1", "name": "list_pods", "input": map[string]any{"ns": "default"}},
		}, wire.Messages[1].Content)

		assert.Equal(t, "assistant", wire.Messages[3].Role)
		assert.Equal(t, []map[string]any{
			{"type": "thinking", "thinking": "", "signature": "sig_2_empty"},
			{"type": "redacted_thinking", "data": "enc_data_2"},
			{"type": "tool_use", "id": "call_2", "name": "get_logs", "input": map[string]any{"pod": "pod-a"}},
		}, wire.Messages[3].Content)

		// Prompt caching breakpoint still lands on the trailing tool_result.
		assert.Equal(t, "tool_result", lastBlock(t, wire.Messages[4].Content)["type"])
		assert.Equal(t, map[string]any{"type": "ephemeral"}, lastBlock(t, wire.Messages[4].Content)["cache_control"])
	})

	t.Run("drops unsigned thoughts and never leaks thoughts as ordinary text", func(t *testing.T) {
		req := &model.LLMRequest{
			Contents: []*genai.Content{
				{Role: "user", Parts: []*genai.Part{{Text: "start"}}},
				{Role: "model", Parts: []*genai.Part{
					{Thought: true, Text: "thought from another provider without signature"},
					newAnthropicThinkingPart("signed thought", "sig_ok"),
					{FunctionCall: &genai.FunctionCall{ID: "call_1", Name: "list_pods", Args: map[string]any{}}},
				}},
				{Role: "user", Parts: []*genai.Part{
					{FunctionResponse: &genai.FunctionResponse{ID: "call_1", Name: "list_pods", Response: map[string]any{"result": "ok"}}},
				}},
				{Role: "model", Parts: []*genai.Part{
					newAnthropicThinkingPart("private reasoning on text-only turn", "sig_text_only"),
					{Text: "Final answer."},
				}},
			},
		}

		params, err := buildAnthropicParams(req, &AnthropicConfig{Model: "claude-sonnet-4-6"})
		require.NoError(t, err)
		body := marshalParams(t, params)
		assert.NotContains(t, string(body), "thought from another provider without signature")
		assert.NotContains(t, string(body), "private reasoning on text-only turn")

		wire := decodeWireRequest(t, body)
		require.Len(t, wire.Messages, 4)
		assert.Equal(t, []map[string]any{
			{"type": "thinking", "thinking": "signed thought", "signature": "sig_ok"},
			{"type": "tool_use", "id": "call_1", "name": "list_pods", "input": map[string]any{}},
		}, wire.Messages[1].Content)
		assert.Equal(t, []map[string]any{
			{"type": "text", "text": "Final answer."},
		}, wire.Messages[3].Content)
	})
}

func TestAnthropicMultiTurnToolCallThinkingRoundTrip(t *testing.T) {
	for _, stream := range []bool{false, true} {
		name := "non-streaming"
		if stream {
			name = "streaming"
		}
		t.Run(name, func(t *testing.T) {
			var capturedRequests []wireRequest
			turn := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				require.NoError(t, err)
				capturedRequests = append(capturedRequests, decodeWireRequest(t, body))
				turn++
				switch turn {
				case 1:
					if stream {
						writeAnthropicSSE(t, w, []string{
							`{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"claude-haiku-5-5","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":10,"output_tokens":1}}}`,
							`{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`,
							`{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"Checking pods first."}}`,
							`{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"sig_turn_1"}}`,
							`{"type":"content_block_stop","index":0}`,
							`{"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}`,
							`{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"Listing pods."}}`,
							`{"type":"content_block_stop","index":1}`,
							`{"type":"content_block_start","index":2,"content_block":{"type":"tool_use","id":"call_1","name":"list_pods","input":{}}}`,
							`{"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"{\"ns\":\"default\"}"}}`,
							`{"type":"content_block_stop","index":2}`,
							`{"type":"message_delta","delta":{"stop_reason":"tool_use","stop_sequence":null},"usage":{"output_tokens":15}}`,
							`{"type":"message_stop"}`,
						})
					} else {
						w.Header().Set("Content-Type", "application/json")
						_, _ = io.WriteString(w, `{"id":"msg_1","type":"message","role":"assistant","model":"claude-haiku-5-5",
							"content":[
								{"type":"thinking","thinking":"Checking pods first.","signature":"sig_turn_1"},
								{"type":"text","text":"Listing pods."},
								{"type":"tool_use","id":"call_1","name":"list_pods","input":{"ns":"default"}}
							],"stop_reason":"tool_use","stop_sequence":null,"usage":{"input_tokens":10,"output_tokens":15}}`)
					}
				case 2:
					if stream {
						writeAnthropicSSE(t, w, []string{
							`{"type":"message_start","message":{"id":"msg_2","type":"message","role":"assistant","model":"claude-haiku-5-5","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":20,"output_tokens":1}}}`,
							`{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`,
							`{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"sig_turn_2_empty"}}`,
							`{"type":"content_block_stop","index":0}`,
							`{"type":"content_block_start","index":1,"content_block":{"type":"redacted_thinking","data":"redacted_turn_2"}}`,
							`{"type":"content_block_stop","index":1}`,
							`{"type":"content_block_start","index":2,"content_block":{"type":"tool_use","id":"call_2","name":"get_logs","input":{}}}`,
							`{"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"{\"pod\":\"pod-a\"}"}}`,
							`{"type":"content_block_stop","index":2}`,
							`{"type":"message_delta","delta":{"stop_reason":"tool_use","stop_sequence":null},"usage":{"output_tokens":18}}`,
							`{"type":"message_stop"}`,
						})
					} else {
						w.Header().Set("Content-Type", "application/json")
						_, _ = io.WriteString(w, `{"id":"msg_2","type":"message","role":"assistant","model":"claude-haiku-5-5",
							"content":[
								{"type":"thinking","thinking":"","signature":"sig_turn_2_empty"},
								{"type":"redacted_thinking","data":"redacted_turn_2"},
								{"type":"tool_use","id":"call_2","name":"get_logs","input":{"pod":"pod-a"}}
							],"stop_reason":"tool_use","stop_sequence":null,"usage":{"input_tokens":20,"output_tokens":18}}`)
					}
				case 3:
					if stream {
						writeAnthropicSSE(t, w, []string{
							`{"type":"message_start","message":{"id":"msg_3","type":"message","role":"assistant","model":"claude-haiku-5-5","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":30,"output_tokens":1}}}`,
							`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
							`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"All pods healthy."}}`,
							`{"type":"content_block_stop","index":0}`,
							`{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":5}}`,
							`{"type":"message_stop"}`,
						})
					} else {
						w.Header().Set("Content-Type", "application/json")
						_, _ = io.WriteString(w, `{"id":"msg_3","type":"message","role":"assistant","model":"claude-haiku-5-5",
							"content":[{"type":"text","text":"All pods healthy."}],"stop_reason":"end_turn","stop_sequence":null,"usage":{"input_tokens":30,"output_tokens":5}}`)
					}
				default:
					t.Fatalf("unexpected turn %d", turn)
				}
			}))
			t.Cleanup(server.Close)

			m, err := newAnthropicModelFromConfig(context.Background(), &AnthropicConfig{
				Model:   "claude-haiku-5-5",
				BaseUrl: server.URL,
			}, "test-key")
			require.NoError(t, err)

			runTurn := func(history []*genai.Content) *genai.Content {
				t.Helper()
				var final *model.LLMResponse
				for resp, err := range m.GenerateContent(context.Background(), &model.LLMRequest{Contents: history}, stream) {
					require.NoError(t, err)
					require.Empty(t, resp.ErrorMessage)
					if resp.TurnComplete {
						final = resp
					}
				}
				require.NotNil(t, final)
				// Simulate session persistence JSON round-trip between turns.
				return roundTripContentJSON(t, final.Content)
			}

			history := []*genai.Content{
				{Role: "user", Parts: []*genai.Part{{Text: "check pod health"}}},
			}
			turn1Content := runTurn(history)
			history = append(history, turn1Content, &genai.Content{
				Role: "user",
				Parts: []*genai.Part{{
					FunctionResponse: &genai.FunctionResponse{ID: "call_1", Name: "list_pods", Response: map[string]any{"result": "pod-a"}},
				}},
			})

			turn2Content := runTurn(history)
			history = append(history, turn2Content, &genai.Content{
				Role: "user",
				Parts: []*genai.Part{{
					FunctionResponse: &genai.FunctionResponse{ID: "call_2", Name: "get_logs", Response: map[string]any{"result": "ready"}},
				}},
			})

			turn3Content := runTurn(history)
			require.Len(t, turn3Content.Parts, 1)
			assert.Equal(t, "All pods healthy.", turn3Content.Parts[0].Text)

			require.Len(t, capturedRequests, 3)

			// Request 2 must carry Turn 1's thinking, text, and tool_use blocks unchanged.
			req2 := capturedRequests[1]
			require.Len(t, req2.Messages, 3)
			assert.Equal(t, "assistant", req2.Messages[1].Role)
			assert.Equal(t, []map[string]any{
				{"type": "thinking", "thinking": "Checking pods first.", "signature": "sig_turn_1"},
				{"type": "text", "text": "Listing pods."},
				{"type": "tool_use", "id": "call_1", "name": "list_pods", "input": map[string]any{"ns": "default"}},
			}, req2.Messages[1].Content)

			// Request 3 must carry BOTH Turn 1 and Turn 2 assistant thinking/redacted_thinking blocks unchanged.
			req3 := capturedRequests[2]
			require.Len(t, req3.Messages, 5)
			assert.Equal(t, req2.Messages[1].Content, req3.Messages[1].Content)
			assert.Equal(t, "assistant", req3.Messages[3].Role)
			assert.Equal(t, []map[string]any{
				{"type": "thinking", "thinking": "", "signature": "sig_turn_2_empty"},
				{"type": "redacted_thinking", "data": "redacted_turn_2"},
				{"type": "tool_use", "id": "call_2", "name": "get_logs", "input": map[string]any{"pod": "pod-a"}},
			}, req3.Messages[3].Content)
		})
	}
}
