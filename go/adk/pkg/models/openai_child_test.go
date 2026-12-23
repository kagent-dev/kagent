package models

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/adk/v2/model"
	"google.golang.org/genai"

	"github.com/kagent-dev/kagent/go/adk/pkg/outputschema"
)

const childSchema = `{"type":"object","properties":{"answer":{"type":"string","enum":["blue"]}},"required":["answer"],"additionalProperties":false}`

func TestChildFinalAnswer(t *testing.T) {
	const answer = `{"answer":"blue"}`
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("Given stream=%t, when a child sends prose with its final call, assert that only the checked arguments come back", stream), func(t *testing.T) {
			serve := func(w http.ResponseWriter, r *http.Request) {
				var request struct {
					Format json.RawMessage `json:"response_format"`
					Tools  []struct {
						Function struct {
							Name       string
							Parameters json.RawMessage
							Strict     *bool
						}
					}
				}
				if !assert.NoError(t, json.NewDecoder(r.Body).Decode(&request)) || !assert.Len(t, request.Tools, 2) {
					return
				}
				assert.Nil(t, request.Format)
				assert.Equal(t, "read", request.Tools[0].Function.Name)
				assert.Nil(t, request.Tools[0].Function.Strict)
				last := request.Tools[1].Function
				assert.Equal(t, "set_model_response", last.Name)
				assert.JSONEq(t, childSchema, string(last.Parameters))
				assert.Equal(t, new(true), last.Strict)
				if stream {
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = io.WriteString(w, `data: {"id":"child","choices":[{"index":0,"delta":{"content":"I think it is red."}}]}

data: {"id":"child","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"end","type":"function","function":{"name":"set_model_response","arguments":"{\"answer\":"}}]}}]}

data: {"id":"child","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"blue\"}"}}]},"finish_reason":"tool_calls"}]}

data: {"id":"child","choices":[],"usage":{"completion_tokens":4}}

data: [DONE]

`)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprintf(w, `{"choices":[{"index":0,"finish_reason":"tool_calls","message":{"content":"I think it is red.","tool_calls":[%s]}}],"usage":{"completion_tokens":4}}`, testFunction("end", "set_model_response", answer))
			}
			reply, err := requestChild(t, serve, stream, "read")
			require.NoError(t, err)
			require.Equal(t, int32(4), reply.UsageMetadata.CandidatesTokenCount)
			require.Len(t, reply.Content.Parts, 1)
			require.Equal(t, answer, reply.Content.Parts[0].Text)
			require.Nil(t, reply.Content.Parts[0].FunctionCall)
		})
	}
}

func TestChildEvidenceCall(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("Given stream=%t, when the child asks for evidence, assert that ADK receives the signed call alone", stream), func(t *testing.T) {
			reply, err := requestChild(t, func(w http.ResponseWriter, r *http.Request) {
				const call = `{"index":0,"type":"function","id":"r","function":{"name":"read","arguments":"{\"key\":\"sample\"}"},"extra_content":{"google":{"thought_signature":"YWJj"}}}`
				if stream {
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", `{"id":"c","choices":[{"index":0,"delta":{"content":"draft","function_call":{"name":"","arguments":""},"tool_calls":[`+call+`]},"finish_reason":"tool_calls"}]}`)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"choices":[{"index":0,"message":{"content":"draft","function_call":{"name":"","arguments":""},"tool_calls":[`+call+`]},"finish_reason":"tool_calls"}]}`)
			}, stream, "read")
			require.NoError(t, err)
			require.Len(t, reply.Content.Parts, 1)
			part := reply.Content.Parts[0]
			require.Equal(t, []byte("abc"), part.ThoughtSignature)
			require.NotNil(t, part.FunctionCall)
			require.Equal(t, "r", part.FunctionCall.ID)
			require.Equal(t, "read", part.FunctionCall.Name)
			require.Equal(t, map[string]any{"key": "sample"}, part.FunctionCall.Args)
		})
	}
}

func TestChildEvidenceWithoutArguments(t *testing.T) {
	for _, mode := range toolCallResponseModes {
		t.Run("Given a structured child, when a "+mode.name+" reply sends empty, blank and null arguments, assert that each evidence call runs without arguments", func(t *testing.T) {
			serve := toolCallReply(mode.stream, "", []string{"", " ", "null"}, "tool_calls")
			reply, err := requestChild(t, serve, mode.stream, "search")
			require.NoError(t, err)
			require.Equal(t, []map[string]any{nil, nil, nil}, functionCallArgsOf(reply))
		})
	}
}

func TestChildRejectsAmbiguousAnswers(t *testing.T) {
	final := testFunction("end", "set_model_response", `{"answer":"blue"}`)
	evidence := testFunction("lookup", "read", `{}`)
	badBatch := evidence + `,{"index":1,"type":"function","id":"next","function":{"name":"read","arguments":"{"}}`
	calls := func(tools string) string {
		return `{"choices":[{"index":0,"finish_reason":"tool_calls","message":{"tool_calls":[` + tools + `]}}]}`
	}
	withProse := func(field, tools string) string {
		return `{"choices":[{"index":0,"finish_reason":"tool_calls","` + field + `":{"content":"The answer is blue.","tool_calls":[` + tools + `]}}]}`
	}
	invalid := testFunction("end", "set_model_response", `{"answer":"secret"}`)
	for _, tc := range []struct {
		name, body string
		stream     bool
	}{
		{"a truncated tool call", `{"choices":[{"index":0,"message":{"tool_calls":[` + final + `]},"finish_reason":"length"}]}`, false},
		{"a legacy function with an answer", `{"choices":[{"message":{"function_call":{"name":"read","arguments":"{}"},"content":"{\"answer\":\"blue\"}"},"finish_reason":"stop"}]}`, false},
		{"a streamed legacy fragment", `{"choices":[{"index":0,"delta":{"function_call":{"arguments":"{}"},"content":"{\"answer\":\"blue\"}"},"finish_reason":"stop"}]}`, true},
		{"multiple streamed choices", `{"choices":[{"index":0,"delta":{"content":"{\"answer\":\"blue\"}"},"finish_reason":"stop"},{"index":1,"delta":{}}]}`, true},
		{"null final arguments", calls(testFunction("end", "set_model_response", "null")), false},
		{"empty streamed final arguments", withProse("delta", testFunction("end", "set_model_response", "")), true},
		{"array evidence arguments", calls(testFunction("read", "read", "[]")), false},
		{"duplicate evidence arguments", calls(testFunction("read", "read", `{"q":"secret","q":"other"}`)), false},
		{"a valid read followed by malformed arguments", calls(badBatch), false},
		{"a streamed valid read followed by malformed arguments", withProse("delta", badBatch), true},
		{"mixed evidence and final calls", calls(evidence + "," + final), false},
		{"prose and mixed calls", withProse("message", final+","+evidence), false},
		{"streamed prose and mixed calls", withProse("delta", final+`,{"index":1,"type":"function","id":"lookup","function":{"name":"read","arguments":"{}"}}`), true},
		{"prose with invalid arguments", withProse("message", invalid), false},
		{"streamed prose with invalid arguments", withProse("delta", invalid), true},
		{"two final calls", calls(final + "," + testFunction("again", "set_model_response", `{"answer":"blue"}`)), false},
		{"duplicate arguments", calls(testFunction("end", "set_model_response", `{"answer":"secret","answer":"blue"}`)), false},
		{"invalid enum", calls(testFunction("end", "set_model_response", `{"answer":"secret"}`)), false},
		{"a malformed argument", calls(testFunction("end", "set_model_response", `{"answer":"blue"`)), false},
		{"a refusal with JSON", `{"choices":[{"message":{"refusal":"secret","content":"{\"answer\":\"blue\"}"},"finish_reason":"stop"}]}`, false},
		{"two choices", `{"choices":[{"message":{"content":"{\"answer\":\"blue\"}"},"finish_reason":"stop"},{"index":1}]}`, false},
		{"no finish", `{"choices":[{"index":0,"delta":{"content":"{\"answer\":\"blue\"}"}}]}`, true},
		{"a filtered answer", `{"choices":[{"index":0,"delta":{"content":"secret"},"finish_reason":"content_filter"}]}`, true},
		{"a refused answer", `{"choices":[{"index":0,"delta":{"refusal":"secret","content":"{\"answer\":\"blue\"}"},"finish_reason":"stop"}]}`, true},
		{"an interrupted stream", "broken event", true},
	} {
		t.Run("Given an AsTool child, when the provider returns "+tc.name+", assert that no answer or partial text is published", func(t *testing.T) {
			reply, err := requestChild(t, func(w http.ResponseWriter, r *http.Request) {
				if tc.stream {
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = fmt.Fprintf(w, "data: %s\n\n", tc.body)
				} else {
					w.Header().Set("Content-Type", "application/json")
					_, _ = io.WriteString(w, tc.body)
				}
			}, tc.stream, "read")
			require.ErrorIs(t, err, outputschema.ErrInvalidChildOutput)
			require.Nil(t, reply)
		})
	}
	t.Run("Given an existing final tool name, when preparing the child request, assert that the provider is never called", func(t *testing.T) {
		_, err := requestChild(t, func(http.ResponseWriter, *http.Request) { t.Error("unexpected provider request") }, false, "set_model_response")
		require.ErrorIs(t, err, outputschema.ErrInvalidChildOutput)
	})
}

func testFunction(id, name, args string) string {
	return fmt.Sprintf(`{"type":"function","id":%q,"function":{"name":%q,"arguments":%q}}`, id, name, args)
}

func requestChild(t *testing.T, serve http.HandlerFunc, stream bool, toolName string) (*model.LLMResponse, error) {
	t.Helper()
	server := httptest.NewServer(serve)
	defer server.Close()
	ctx := t.Context()
	llm, err := NewOpenAIModel(ctx, &OpenAIConfig{Model: "reviewer", APIKey: "test", BaseUrl: server.URL, StrictOutputSchema: new(true)})
	require.NoError(t, err)
	contract, err := outputschema.NewChildContract([]byte(childSchema))
	require.NoError(t, err)
	request := &model.LLMRequest{Config: &genai.GenerateContentConfig{Tools: []*genai.Tool{{FunctionDeclarations: []*genai.FunctionDeclaration{{Name: toolName}}}}}}
	var reply *model.LLMResponse
	var failure error
	count := 0
	for value, err := range llm.WithChildOutput(contract).GenerateContent(ctx, request, stream) {
		count++
		reply, failure = value, err
	}
	require.Equal(t, 1, count)
	return reply, failure
}
