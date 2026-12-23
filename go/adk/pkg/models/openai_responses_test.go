package models

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/option"
	"github.com/openai/openai-go/v3/responses"
	"github.com/stretchr/testify/require"
	"google.golang.org/adk/v2/model"
	"google.golang.org/genai"
)

func TestGenaiContentsToResponsesInput(t *testing.T) {
	t.Run("user text and system instruction", func(t *testing.T) {
		input, instructions, _ := genaiContentsToResponsesInput([]*genai.Content{
			{Role: "user", Parts: []*genai.Part{{Text: "hello"}}},
		}, &genai.GenerateContentConfig{
			SystemInstruction: &genai.Content{Parts: []*genai.Part{{Text: "be helpful"}}},
		})
		if instructions != "be helpful" {
			t.Fatalf("instructions = %q, want be helpful", instructions)
		}
		if len(input) != 1 || input[0].OfMessage == nil {
			t.Fatalf("input = %#v, want 1 message", input)
		}
		if input[0].OfMessage.Role != responses.EasyInputMessageRoleUser {
			t.Fatalf("role = %q, want user", input[0].OfMessage.Role)
		}
	})

	t.Run("function call and output paired", func(t *testing.T) {
		fc := genai.NewPartFromFunctionCall("add", map[string]any{"a": 1, "b": 2})
		fc.FunctionCall.ID = "call_1"
		fr := genai.NewPartFromFunctionResponse("add", map[string]any{"result": "3"})
		fr.FunctionResponse.ID = "call_1"

		input, _, _ := genaiContentsToResponsesInput([]*genai.Content{
			{Role: "model", Parts: []*genai.Part{fc}},
			{Role: "user", Parts: []*genai.Part{fr}},
		}, nil)
		if len(input) != 2 {
			t.Fatalf("len(input) = %d, want 2", len(input))
		}
		if input[0].OfFunctionCall == nil || input[0].OfFunctionCall.CallID != "call_1" {
			t.Fatalf("function_call = %#v", input[0].OfFunctionCall)
		}
		if input[1].OfFunctionCallOutput == nil || input[1].OfFunctionCallOutput.CallID.Value != "call_1" {
			t.Fatalf("function_call_output = %#v", input[1].OfFunctionCallOutput)
		}
		if got := input[1].OfFunctionCallOutput.Output.OfString.Value; got != "3" {
			t.Fatalf("output = %q, want 3", got)
		}
		outputJSON, err := json.Marshal(input[1])
		require.NoError(t, err)
		require.JSONEq(t, `{"type":"function_call_output","call_id":"call_1","output":"3"}`, string(outputJSON))
	})

	t.Run("nil args (replay regression) encode as empty object", func(t *testing.T) {
		contents := []*genai.Content{
			{Role: "model", Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{ID: "call_1", Name: "ping", Args: nil}}}},
		}
		input, _, _ := genaiContentsToResponsesInput(contents, nil)
		if len(input) == 0 || input[0].OfFunctionCall == nil {
			t.Fatalf("input = %#v, want function_call item", input)
		}
		if got := input[0].OfFunctionCall.Arguments; got != `{}` {
			t.Errorf("arguments = %q, want {}", got)
		}
	})
}

func TestGenaiToolsToResponsesTools(t *testing.T) {
	out := genaiToolsToResponsesTools([]*genai.Tool{{
		FunctionDeclarations: []*genai.FunctionDeclaration{{
			Name:        "get_weather",
			Description: "weather",
			ParametersJsonSchema: map[string]any{
				"type":       "object",
				"properties": map[string]any{"city": map[string]any{"type": "string"}},
			},
		}},
	}})
	if len(out) != 1 || out[0].OfFunction == nil {
		t.Fatalf("out = %#v, want 1 function tool", out)
	}
	if out[0].OfFunction.Name != "get_weather" {
		t.Fatalf("name = %q", out[0].OfFunction.Name)
	}
	if out[0].OfFunction.Parameters["type"] != "object" {
		t.Fatalf("parameters = %#v", out[0].OfFunction.Parameters)
	}
}

func TestApplyOpenAIResponsesConfig(t *testing.T) {
	temp := 0.5
	mct := int64(128)
	effort := "low"
	var params responses.ResponseNewParams
	applyOpenAIResponsesConfig(&params, &OpenAIConfig{
		Temperature:         &temp,
		MaxCompletionTokens: &mct,
		ReasoningEffort:     &effort,
	})
	if !params.Temperature.Valid() || params.Temperature.Value != 0.5 {
		t.Fatalf("Temperature = %#v", params.Temperature)
	}
	if !params.MaxOutputTokens.Valid() || params.MaxOutputTokens.Value != 128 {
		t.Fatalf("MaxOutputTokens = %#v", params.MaxOutputTokens)
	}
	if params.Reasoning.Effort != "low" {
		t.Fatalf("Reasoning.Effort = %q", params.Reasoning.Effort)
	}
}

func TestResponseToLLMResponse(t *testing.T) {
	raw := []byte(`{
		"id":"resp_1",
		"object":"response",
		"created_at":1,
		"status":"completed",
		"model":"gpt-4o",
		"output":[
			{
				"type":"message",
				"id":"msg_1",
				"role":"assistant",
				"status":"completed",
				"content":[{"type":"output_text","text":"hi","annotations":[]}]
			},
			{
				"type":"function_call",
				"id":"fc_1",
				"call_id":"call_1",
				"name":"add",
				"arguments":"{\"a\":1}",
				"status":"completed"
			}
		],
		"usage":{"input_tokens":10,"output_tokens":5,"total_tokens":15,"input_tokens_details":{"cached_tokens":0},"output_tokens_details":{"reasoning_tokens":0}}
	}`)
	var resp responses.Response
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	out := responseToLLMResponse(&resp)
	if out.Content == nil || len(out.Content.Parts) != 2 {
		t.Fatalf("parts = %#v", out.Content)
	}
	if out.Content.Parts[0].Text != "hi" {
		t.Fatalf("text = %q", out.Content.Parts[0].Text)
	}
	if out.Content.Parts[1].FunctionCall == nil || out.Content.Parts[1].FunctionCall.ID != "call_1" {
		t.Fatalf("function call = %#v", out.Content.Parts[1].FunctionCall)
	}
	if out.UsageMetadata == nil || out.UsageMetadata.PromptTokenCount != 10 {
		t.Fatalf("usage = %#v", out.UsageMetadata)
	}
}

func TestOpenAIModel_GenerateContent_Responses(t *testing.T) {
	var gotPath string
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &gotBody)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"id":"resp_1","object":"response","created_at":1,"status":"completed","model":"gpt-4o",
			"output":[{"type":"message","id":"msg_1","role":"assistant","status":"completed",
				"content":[{"type":"output_text","text":"pong","annotations":[]}]}],
			"usage":{"input_tokens":3,"output_tokens":1,"total_tokens":4,"input_tokens_details":{"cached_tokens":0},"output_tokens_details":{"reasoning_tokens":0}}
		}`))
	}))
	defer srv.Close()

	client := openai.NewClient(
		option.WithAPIKey("test"),
		option.WithBaseURL(srv.URL),
		option.WithHTTPClient(srv.Client()),
	)
	m := &OpenAIModel{
		Config: &OpenAIConfig{Model: "gpt-4o", APIFormat: OpenAIAPIFormatResponses},
		Client: client,
		Logger: slog.New(slog.DiscardHandler),
	}

	var got *model.LLMResponse
	schema := map[string]any{
		"type":       "object",
		"properties": map[string]any{"answer": map[string]any{"type": "integer"}},
	}
	for resp, err := range m.GenerateContent(context.Background(), &model.LLMRequest{
		Contents: []*genai.Content{{Role: "user", Parts: []*genai.Part{{Text: "ping"}}}},
		Config: &genai.GenerateContentConfig{
			ResponseJsonSchema: schema,
			Tools: []*genai.Tool{{FunctionDeclarations: []*genai.FunctionDeclaration{{
				Name: "calculator", ParametersJsonSchema: map[string]any{"type": "object", "properties": map[string]any{}},
			}}}},
		},
	}, false) {
		if err != nil {
			t.Fatalf("GenerateContent error: %v", err)
		}
		got = resp
	}
	if !strings.HasSuffix(gotPath, "/responses") {
		t.Fatalf("path = %q, want .../responses", gotPath)
	}
	if gotBody["model"] != "gpt-4o" {
		t.Fatalf("body model = %#v", gotBody["model"])
	}
	textConfig, ok := gotBody["text"].(map[string]any)
	if !ok {
		t.Fatalf("body text = %#v", gotBody["text"])
	}
	format, ok := textConfig["format"].(map[string]any)
	if !ok || format["type"] != "json_schema" {
		t.Fatalf("body text.format = %#v", textConfig["format"])
	}
	if _, present := format["strict"]; present {
		t.Fatalf("body text.format.strict must be omitted: %#v", format)
	}
	if gotSchema, ok := format["schema"].(map[string]any); !ok || gotSchema["type"] != "object" {
		t.Fatalf("body text.format.schema = %#v", format["schema"])
	}
	if tools, ok := gotBody["tools"].([]any); !ok || len(tools) != 1 {
		t.Fatalf("body tools = %#v, want one tool", gotBody["tools"])
	}
	if got == nil || got.Content == nil || len(got.Content.Parts) != 1 || got.Content.Parts[0].Text != "pong" {
		t.Fatalf("response = %#v", got)
	}
}

func TestOpenAIModel_GenerateContent_ResponsesStreaming(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		write := func(payload string) {
			_, _ = io.WriteString(w, "data: "+payload+"\n\n")
			if flusher != nil {
				flusher.Flush()
			}
		}
		write(`{"type":"response.output_text.delta","content_index":0,"delta":"hel","item_id":"msg_1","output_index":0,"sequence_number":1,"logprobs":[]}`)
		write(`{"type":"response.output_text.delta","content_index":0,"delta":"lo","item_id":"msg_1","output_index":0,"sequence_number":2,"logprobs":[]}`)
		write(`{"type":"response.completed","sequence_number":3,"response":{"id":"resp_1","object":"response","created_at":1,"status":"completed","model":"gpt-4o","output":[],"usage":{"input_tokens":1,"output_tokens":2,"total_tokens":3,"input_tokens_details":{"cached_tokens":0},"output_tokens_details":{"reasoning_tokens":0}}}}`)
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	client := openai.NewClient(
		option.WithAPIKey("test"),
		option.WithBaseURL(srv.URL),
		option.WithHTTPClient(srv.Client()),
	)
	m := &OpenAIModel{
		Config: &OpenAIConfig{Model: "gpt-4o", APIFormat: OpenAIAPIFormatResponses},
		Client: client,
		Logger: slog.New(slog.DiscardHandler),
	}

	var partials []string
	var final *model.LLMResponse
	for resp, err := range m.GenerateContent(context.Background(), &model.LLMRequest{
		Contents: []*genai.Content{{Role: "user", Parts: []*genai.Part{{Text: "hi"}}}},
	}, true) {
		if err != nil {
			t.Fatalf("GenerateContent error: %v", err)
		}
		if resp.Partial {
			partials = append(partials, resp.Content.Parts[0].Text)
		} else {
			final = resp
		}
	}
	if strings.Join(partials, "") != "hello" {
		t.Fatalf("partials = %#v", partials)
	}
	if final == nil || final.Content.Parts[0].Text != "hello" {
		t.Fatalf("final = %#v", final)
	}
}

func TestOpenAIModel_GenerateContent_ResponsesStreamingFailure(t *testing.T) {
	tests := []struct {
		name    string
		event   string
		message string
	}{
		{
			name:    "response.failed",
			event:   `{"type":"response.failed","sequence_number":2,"response":{"id":"resp_1","object":"response","status":"failed","error":{"code":"server_error","message":"the model failed"}}}`,
			message: "server_error: the model failed",
		},
		{
			name:    "error",
			event:   `{"type":"error","sequence_number":2,"code":"rate_limit_exceeded","message":"slow down","param":null}`,
			message: "rate_limit_exceeded: slow down",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, `data: {"type":"response.output_text.delta","content_index":0,"delta":"hel","item_id":"msg_1","output_index":0,"sequence_number":1,"logprobs":[]}`+"\n\n")
				_, _ = io.WriteString(w, "data: "+tt.event+"\n\n")
			}))
			defer srv.Close()

			m := &OpenAIModel{
				Config: &OpenAIConfig{Model: "gpt-4o", APIFormat: OpenAIAPIFormatResponses},
				Client: openai.NewClient(
					option.WithAPIKey("test"),
					option.WithBaseURL(srv.URL),
					option.WithHTTPClient(srv.Client()),
				),
				Logger: slog.New(slog.DiscardHandler),
			}

			var final *model.LLMResponse
			for resp, err := range m.GenerateContent(context.Background(), &model.LLMRequest{
				Contents: []*genai.Content{{Role: "user", Parts: []*genai.Part{{Text: "hi"}}}},
			}, true) {
				require.NoError(t, err)
				if !resp.Partial {
					require.Nil(t, final, "more than one final response")
					final = resp
				}
			}
			require.NotNil(t, final)
			require.Equal(t, "STREAM_ERROR", final.ErrorCode)
			require.Contains(t, final.ErrorMessage, tt.message)
		})
	}
}

func TestGenaiContentsToResponsesInput_Image(t *testing.T) {
	input, _, _ := genaiContentsToResponsesInput([]*genai.Content{{
		Role: "user",
		Parts: []*genai.Part{
			{Text: "what is this?"},
			{InlineData: &genai.Blob{MIMEType: "image/png", Data: []byte{0x89, 0x50}}},
		},
	}}, nil)
	if len(input) != 1 || input[0].OfMessage == nil {
		t.Fatalf("input = %#v", input)
	}
	// Content is a union; ensure image URL made it into marshaled JSON.
	b, err := json.Marshal(input[0].OfMessage)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if !strings.Contains(string(b), "input_image") || !strings.Contains(string(b), "data:image/png;base64,") {
		t.Fatalf("marshaled message missing image: %s", b)
	}
}

func TestGenaiContentsToResponsesInput_DocumentBytes(t *testing.T) {
	input, _, err := genaiContentsToResponsesInput([]*genai.Content{{
		Role: "user",
		Parts: []*genai.Part{
			{Text: "summarize"},
			{InlineData: &genai.Blob{MIMEType: "Application/PDF; name=report.pdf", Data: []byte("%PDF-"), DisplayName: "report.pdf"}},
		},
	}}, nil)
	require.NoError(t, err)
	b, err := json.Marshal(input[0].OfMessage)
	require.NoError(t, err)
	require.JSONEq(t, `{"role":"user","content":[
		{"type":"input_text","text":"summarize"},
		{"type":"input_text","text":"File: report.pdf"},
		{"type":"input_file","file_data":"data:application/pdf;base64,JVBERi0=","filename":"report.pdf"}
	]}`, string(b))
}

func TestOpenAIModelProviderAccepts(t *testing.T) {
	pdf := &genai.Part{InlineData: &genai.Blob{MIMEType: "application/pdf", Data: []byte("%PDF-1.7")}}
	pdfWithParams := &genai.Part{InlineData: &genai.Blob{MIMEType: "Application/PDF; name=a.pdf", Data: []byte("%PDF-1.7")}}
	textAsPDF := &genai.Part{InlineData: &genai.Blob{MIMEType: "application/pdf", Data: []byte("hello, not a pdf")}}
	const docxType = "application/vnd.openxmlformats-officedocument.wordprocessingml.document"
	docx := &genai.Part{InlineData: &genai.Blob{MIMEType: docxType, Data: []byte("PK\x03\x04rest of a zip")}}
	textAsDocx := &genai.Part{InlineData: &genai.Blob{MIMEType: docxType, Data: []byte("hello, not a docx")}}
	pdfAsDocx := &genai.Part{InlineData: &genai.Blob{MIMEType: docxType, Data: []byte("%PDF-1.7")}}
	csv := &genai.Part{InlineData: &genai.Blob{MIMEType: "text/csv"}}
	link := &genai.Part{FileData: &genai.FileData{FileURI: "https://files.example.com/report.pdf"}}
	text := genai.NewPartFromText("hi")

	responsesModel := &OpenAIModel{Config: &OpenAIConfig{APIFormat: OpenAIAPIFormatResponses}}
	chatModel := &OpenAIModel{Config: &OpenAIConfig{}}
	for _, tc := range []struct {
		name string
		m    *OpenAIModel
		part *genai.Part
		want bool
	}{
		{"responses pdf bytes", responsesModel, pdf, true},
		{"responses pdf bytes with params", responsesModel, pdfWithParams, true},
		{"responses text labelled pdf", responsesModel, textAsPDF, false},
		{"responses docx bytes", responsesModel, docx, true},
		{"responses text labelled docx", responsesModel, textAsDocx, false},
		{"responses pdf labelled docx", responsesModel, pdfAsDocx, false},
		{"responses link", responsesModel, link, true},
		{"responses csv stays text", responsesModel, csv, false},
		{"responses text part", responsesModel, text, false},
		{"chat completions pdf bytes", chatModel, pdf, false},
		{"chat completions link", chatModel, link, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, tc.m.ProviderAccepts(tc.part))
		})
	}
}

func TestGenaiContentsToResponsesInput_FileCap(t *testing.T) {
	const mb = 1_000_000
	pdfBytes := make([]byte, 51*mb)
	copy(pdfBytes, "%PDF-")
	type file struct {
		name string
		size int
	}
	user := func(files ...file) *genai.Content {
		c := &genai.Content{Role: genai.RoleUser, Parts: []*genai.Part{genai.NewPartFromText("read")}}
		for _, f := range files {
			c.Parts = append(c.Parts, &genai.Part{InlineData: &genai.Blob{MIMEType: "application/pdf", Data: pdfBytes[:f.size], DisplayName: f.name}})
		}
		return c
	}
	reply := &genai.Content{Role: genai.RoleModel, Parts: []*genai.Part{genai.NewPartFromText("ok")}}

	for _, tc := range []struct {
		name               string
		contents           []*genai.Content
		wantSent, wantNote []string
	}{
		{"all fit", []*genai.Content{user(file{"a.pdf", 10 * mb}), reply, user(file{"b.pdf", 10 * mb})}, []string{"a.pdf", "b.pdf"}, nil},
		{"exactly the cap fits", []*genai.Content{user(file{"a.pdf", 25 * mb}), reply, user(file{"b.pdf", 25 * mb})}, []string{"a.pdf", "b.pdf"}, nil},
		{"older file over the cap becomes a note", []*genai.Content{user(file{"a.pdf", 30 * mb}), reply, user(file{"b.pdf", 30 * mb})}, []string{"b.pdf"}, []string{"a.pdf"}},
		{
			"newest first: files older than the first that does not fit are notes too",
			[]*genai.Content{user(file{"small.pdf", 1 * mb}), reply, user(file{"a.pdf", 30 * mb}), reply, user(file{"b.pdf", 30 * mb})},
			[]string{"b.pdf"}, []string{"a.pdf", "small.pdf"},
		},
		{"later file in a turn is newer", []*genai.Content{user(file{"a.pdf", 30 * mb}, file{"b.pdf", 30 * mb})}, []string{"b.pdf"}, []string{"a.pdf"}},
		{"newest file over the cap alone", []*genai.Content{user(file{"big.pdf", 51 * mb})}, nil, []string{"big.pdf"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input, _, err := genaiContentsToResponsesInput(tc.contents, nil)
			require.NoError(t, err)
			var sent, notes []string
			for _, item := range input {
				if item.OfMessage == nil {
					continue
				}
				// A message with no file left is one text string.
				texts := strings.Split(item.OfMessage.Content.OfString.Value, "\n")
				for _, c := range item.OfMessage.Content.OfInputItemContentList {
					if c.OfInputFile != nil {
						sent = append(sent, c.OfInputFile.Filename.Value)
					} else if c.OfInputText != nil {
						texts = append(texts, c.OfInputText.Text)
					}
				}
				for _, text := range texts {
					if strings.HasPrefix(text, "[File ") {
						require.Contains(t, text, "was not sent: the files in this chat are over the 50 MB limit")
						notes = append(notes, text)
					}
				}
			}
			require.ElementsMatch(t, tc.wantSent, sent)
			require.Len(t, notes, len(tc.wantNote))
			for _, name := range tc.wantNote {
				require.True(t, slices.ContainsFunc(notes, func(n string) bool { return strings.Contains(n, `"`+name+`"`) }), "no note for %s in %q", name, notes)
			}
		})
	}
}

func TestResponsesUsageToGenai(t *testing.T) {
	t.Run("nil when no tokens", func(t *testing.T) {
		if got := responsesUsageToGenai(responses.ResponseUsage{}); got != nil {
			t.Fatalf("expected nil for empty usage, got %+v", got)
		}
	})

	t.Run("splits reasoning out of output tokens and keeps the provider total", func(t *testing.T) {
		usage := responses.ResponseUsage{
			InputTokens:  100,
			OutputTokens: 50,
			TotalTokens:  150,
			InputTokensDetails: responses.ResponseUsageInputTokensDetails{
				CachedTokens: 80,
			},
			OutputTokensDetails: responses.ResponseUsageOutputTokensDetails{
				ReasoningTokens: 30,
			},
		}

		got := responsesUsageToGenai(usage)
		if got == nil {
			t.Fatal("expected non-nil usage metadata")
		}
		if got.PromptTokenCount != 100 {
			t.Errorf("PromptTokenCount = %d, want 100", got.PromptTokenCount)
		}
		if got.CandidatesTokenCount != 20 {
			t.Errorf("CandidatesTokenCount = %d, want 20", got.CandidatesTokenCount)
		}
		if got.TotalTokenCount != 150 {
			t.Errorf("TotalTokenCount = %d, want 150", got.TotalTokenCount)
		}
		if got.CachedContentTokenCount != 80 {
			t.Errorf("CachedContentTokenCount = %d, want 80", got.CachedContentTokenCount)
		}
		if got.ThoughtsTokenCount != 30 {
			t.Errorf("ThoughtsTokenCount = %d, want 30", got.ThoughtsTokenCount)
		}
	})

	t.Run("caps reasoning at output tokens", func(t *testing.T) {
		got := responsesUsageToGenai(responses.ResponseUsage{
			InputTokens:  100,
			OutputTokens: 50,
			TotalTokens:  150,
			OutputTokensDetails: responses.ResponseUsageOutputTokensDetails{
				ReasoningTokens: 300,
			},
		})
		if got == nil {
			t.Fatal("expected non-nil usage metadata")
		}
		if got.CandidatesTokenCount != 0 || got.ThoughtsTokenCount != 50 {
			t.Errorf("CandidatesTokenCount = %d, ThoughtsTokenCount = %d, want 0 and 50", got.CandidatesTokenCount, got.ThoughtsTokenCount)
		}
	})
}

func TestGenaiContentsToResponsesInput_Links(t *testing.T) {
	const pdf = "https://files.example.com/report.pdf?sv=2024&sig=abc"
	const image = "https://files.example.com/photo.png"
	user := func(parts ...*genai.Part) *genai.Content { return &genai.Content{Role: "user", Parts: parts} }
	link := func(uri, mime, name string) *genai.Part {
		return &genai.Part{FileData: &genai.FileData{FileURI: uri, MIMEType: mime, DisplayName: name}}
	}
	userContent := func(t *testing.T, item responses.ResponseInputItemUnionParam) string {
		t.Helper()
		b, err := json.Marshal(item.OfMessage)
		require.NoError(t, err)
		return string(b)
	}

	t.Run("http links become input_file and input_image parts", func(t *testing.T) {
		input, _, err := genaiContentsToResponsesInput([]*genai.Content{user(
			genai.NewPartFromText("read these"),
			link(pdf, "application/pdf", "report.pdf"),
			link(image, "image/png", ""),
			link("http://files.example.com/notes.txt", "text/plain", ""),
			link("https://files.example.com/blob", "", ""),
		)}, nil)
		require.NoError(t, err)
		require.Len(t, input, 1)
		require.JSONEq(t, `{"role":"user","content":[
			{"type":"input_text","text":"read these"},
			{"type":"input_text","text":"File: report.pdf"},
			{"type":"input_file","file_url":"`+pdf+`"},
			{"type":"input_image","image_url":"`+image+`","detail":"auto"},
			{"type":"input_file","file_url":"http://files.example.com/notes.txt"},
			{"type":"input_file","file_url":"https://files.example.com/blob"}
		]}`, userContent(t, input[0]))
	})

	t.Run("text and file parts keep their order", func(t *testing.T) {
		input, _, err := genaiContentsToResponsesInput([]*genai.Content{user(
			genai.NewPartFromText("Contract:"),
			link(pdf, "application/pdf", ""),
			genai.NewPartFromText("Amendment:"),
			link("https://files.example.com/amendment.pdf", "application/pdf", ""),
		)}, nil)
		require.NoError(t, err)
		require.JSONEq(t, `{"role":"user","content":[
			{"type":"input_text","text":"Contract:"},
			{"type":"input_file","file_url":"`+pdf+`"},
			{"type":"input_text","text":"Amendment:"},
			{"type":"input_file","file_url":"https://files.example.com/amendment.pdf"}
		]}`, userContent(t, input[0]))
	})

	t.Run("links on older turns are replayed", func(t *testing.T) {
		input, _, err := genaiContentsToResponsesInput([]*genai.Content{
			user(genai.NewPartFromText("read this"), link(pdf, "application/pdf", "")),
			{Role: "model", Parts: []*genai.Part{genai.NewPartFromText("done")}},
			user(genai.NewPartFromText("and page 2?")),
		}, nil)
		require.NoError(t, err)
		require.Len(t, input, 3)
		require.JSONEq(t, `{"role":"user","content":[{"type":"input_text","text":"read this"},{"type":"input_file","file_url":"`+pdf+`"}]}`, userContent(t, input[0]))
		require.JSONEq(t, `{"role":"user","content":"and page 2?"}`, userContent(t, input[2]))
	})

	t.Run("non-http link in the newest user turn fails the request", func(t *testing.T) {
		_, _, err := genaiContentsToResponsesInput([]*genai.Content{
			user(genai.NewPartFromText("read this"), link("gs://bucket/report.pdf", "application/pdf", "")),
		}, nil)
		require.ErrorContains(t, err, `cannot send link "gs://bucket/report.pdf"`)
	})
}

func TestNewAzureOpenAIModel_ResponsesPath(t *testing.T) {
	var gotPath, gotQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotQuery = r.URL.Path, r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"resp_1","object":"response","status":"completed","model":"dep",
			"output":[{"type":"message","id":"msg_1","role":"assistant","status":"completed",
				"content":[{"type":"output_text","text":"pong","annotations":[]}]}]}`))
	}))
	defer srv.Close()
	t.Setenv("AZURE_OPENAI_API_KEY", "test-key")

	m, err := NewAzureOpenAIModel(context.Background(), &AzureOpenAIConfig{
		Model: "dep", Endpoint: srv.URL, APIVersion: "2024-10-21", APIFormat: OpenAIAPIFormatResponses,
	})
	require.NoError(t, err)
	m.Logger = slog.New(slog.DiscardHandler)
	for _, err := range m.GenerateContent(context.Background(), &model.LLMRequest{
		Contents: []*genai.Content{{Role: "user", Parts: []*genai.Part{{Text: "ping"}}}},
	}, false) {
		require.NoError(t, err)
	}
	require.Equal(t, "/openai/v1/responses", gotPath)
	require.Empty(t, gotQuery)
}
