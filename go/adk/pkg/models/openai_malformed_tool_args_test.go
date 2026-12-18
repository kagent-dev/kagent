package models

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/option"
	"github.com/stretchr/testify/require"
	"google.golang.org/adk/v2/model"
	"google.golang.org/genai"
)

func TestOpenAIModelGenerateContentRejectsMalformedToolArguments(t *testing.T) {
	tests := []struct {
		name         string
		content      string
		arguments    []string
		finishReason string
		wantArgs     []map[string]any
		wantErr      string
	}{
		{
			name:         "complete tool arguments",
			arguments:    []string{`{"query":"cpu"}`},
			finishReason: "tool_calls",
			wantArgs:     []map[string]any{{"query": "cpu"}},
		},
		{
			name:         "blank and null arguments",
			arguments:    []string{"", " ", "null"},
			finishReason: "tool_calls",
			wantArgs:     []map[string]any{nil, nil, nil},
		},
		{
			name:         "malformed JSON arguments",
			content:      "I will check that.",
			arguments:    []string{`{"query":"cp`},
			finishReason: "length",
			wantErr:      `"call_0"`,
		},
		{
			name:         "tool call cut off before its arguments",
			arguments:    []string{""},
			finishReason: "length",
			wantErr:      `"call_0"`,
		},
		{
			name:         "one parallel tool call has malformed arguments",
			arguments:    []string{`{"query":"cpu"}`, `{"query":"me`},
			finishReason: "length",
			wantErr:      `"call_1"`,
		},
		{
			name:         "JSON arguments are not an object",
			arguments:    []string{`["cpu"]`},
			finishReason: "tool_calls",
			wantErr:      `"call_0"`,
		},
	}

	for _, tt := range tests {
		for _, streaming := range []bool{false, true} {
			mode := "non-streaming"
			if streaming {
				mode = "streaming"
			}
			t.Run(fmt.Sprintf("Given %s, when the adapter receives it in %s mode, assert the result", tt.name, mode), func(t *testing.T) {
				calls := make([]any, 0, len(tt.arguments))
				for i, arguments := range tt.arguments {
					calls = append(calls, map[string]any{
						"index": i,
						"id":    fmt.Sprintf("call_%d", i),
						"type":  "function",
						"function": map[string]any{
							"name":      "search",
							"arguments": arguments,
						},
					})
				}

				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					if !streaming {
						w.Header().Set("Content-Type", "application/json")
						_ = json.NewEncoder(w).Encode(map[string]any{
							"id": "chatcmpl-1", "object": "chat.completion", "created": 1, "model": "gpt-4o",
							"choices": []any{map[string]any{
								"index": 0, "finish_reason": tt.finishReason,
								"message": map[string]any{"role": "assistant", "content": tt.content, "tool_calls": calls},
							}},
						})
						return
					}

					w.Header().Set("Content-Type", "text/event-stream")
					chunks := []map[string]any{
						{"index": 0, "delta": map[string]any{"role": "assistant", "content": tt.content}},
						{"index": 0, "delta": map[string]any{"tool_calls": calls}},
						{"index": 0, "delta": map[string]any{}, "finish_reason": tt.finishReason},
					}
					for _, choice := range chunks {
						chunk, err := json.Marshal(map[string]any{
							"id": "chatcmpl-1", "object": "chat.completion.chunk", "created": 1, "model": "gpt-4o",
							"choices": []any{choice},
						})
						if err != nil {
							t.Errorf("json.Marshal(stream chunk) error = %v", err)
							return
						}
						_, _ = io.WriteString(w, "data: "+string(chunk)+"\n\n")
					}
					_, _ = io.WriteString(w, "data: [DONE]\n\n")
				}))
				defer server.Close()

				llm := &OpenAIModel{
					Config: &OpenAIConfig{Model: "gpt-4o"},
					Client: openai.NewClient(
						option.WithAPIKey("test"),
						option.WithBaseURL(server.URL),
						option.WithHTTPClient(server.Client()),
					),
					Logger: slog.New(slog.DiscardHandler),
				}
				request := &model.LLMRequest{
					Contents: []*genai.Content{{Role: "user", Parts: []*genai.Part{{Text: "check cpu"}}}},
				}

				var final *model.LLMResponse
				for response, err := range llm.GenerateContent(t.Context(), request, streaming) {
					require.NoError(t, err)
					if !response.Partial {
						final = response
					}
				}
				require.NotNil(t, final)
				require.NotNil(t, final.Content)

				var text string
				var gotArgs []map[string]any
				for _, part := range final.Content.Parts {
					text += part.Text
					if part.FunctionCall != nil {
						gotArgs = append(gotArgs, part.FunctionCall.Args)
					}
				}
				require.Equal(t, tt.content, text)
				if tt.wantErr != "" {
					require.Empty(t, gotArgs, "no tool call from this response may run")
					require.Equal(t, string(genai.FinishReasonMalformedFunctionCall), final.ErrorCode)
					require.Contains(t, final.ErrorMessage, tt.wantErr)
					require.Equal(t, openAIFinishReasonToGenai(tt.finishReason), final.FinishReason)
					return
				}
				require.Empty(t, final.ErrorCode)
				require.Equal(t, tt.wantArgs, gotArgs)
			})
		}
	}
}
