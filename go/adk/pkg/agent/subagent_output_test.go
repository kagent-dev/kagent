package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	adkagent "google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/plugin"
	"google.golang.org/adk/v2/runner"
	"google.golang.org/adk/v2/session"
	"google.golang.org/adk/v2/tool"
	"google.golang.org/genai"

	"github.com/kagent-dev/kagent/go/adk/pkg/outputschema"
	configv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/config/v1"
	"github.com/kagent-dev/kagent/go/pkg/logging"
)

const (
	reviewerSchema = `{"type":"object","properties":{"verdict":{"type":"string","enum":["supported","refuted"]},"error":{"type":"string"}},"required":["verdict","error"],"additionalProperties":false}`
	validReview    = `{"verdict":"supported","error":"none"}`
)

func TestAsToolChildOutput(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "test-key")
	for _, tc := range []struct{ name, text, finish string }{
		{"an invalid enum", `{"verdict":"canary","error":"none"}`, "stop"},
		{"a wrong type", `{"verdict":["canary"],"error":"none"}`, "stop"},
		{"a duplicate", `{"verdict":"canary","verdict":"supported","error":"none"}`, "stop"},
		{"an empty answer", "", "stop"},
		{"a truncated generation", validReview, "length"},
		{"a provider error", "canary", ""},
	} {
		t.Run("Given parallel calls to one reviewer, when its first call returns "+tc.name+", assert that only that call fails and the parent continues", func(t *testing.T) {
			runParallelReviews(t, tc.text, tc.finish)
		})
	}
}

func TestStructuredToolFailure(t *testing.T) {
	// A missing request fails inside agenttool before any model or provider
	// validation. Only the parent context's cancellation should pass through.
	child, err := adkagent.New(adkagent.Config{Name: "reviewer"})
	require.NoError(t, err)
	contract, err := outputschema.NewChildContract([]byte(reviewerSchema))
	require.NoError(t, err)
	wrapped, err := newSubagentTool(child, contract)
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	call := adkagent.NewStrictContextMock(ctx)
	reviewer := wrapped.(nativeAgentTool)
	reply, err := reviewer.Run(&call, map[string]any{})
	require.Nil(t, reply)
	require.ErrorIs(t, err, outputschema.ErrInvalidChildOutput)
	cancel()
	_, err = reviewer.Run(&call, map[string]any{})
	require.ErrorIs(t, err, context.Canceled)
}

func runParallelReviews(t *testing.T, invalidText, invalidFinish string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	var logs bytes.Buffer
	ctx = logging.IntoContext(ctx, slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	firstStarted, secondReturned := make(chan struct{}), make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req chatRequest
		if !assert.NoError(t, json.NewDecoder(r.Body).Decode(&req)) || !assert.NotEmpty(t, req.Messages) {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		last := req.Messages[len(req.Messages)-1]
		if req.Model == "child-model" {
			// The second call can only finish while the first is running. The
			// first response waits for the second tool's actual completion.
			wait, text, finish := firstStarted, validReview, "stop"
			switch last.Content {
			case "first":
				close(firstStarted)
				wait, text, finish = secondReturned, invalidText, invalidFinish
			case "second":
			default:
				t.Errorf("unexpected reviewer request %v", last.Content)
				return
			}
			select {
			case <-wait:
			case <-ctx.Done():
				t.Error("reviewer calls did not overlap")
				return
			}
			if finish == "" {
				http.Error(w, text, http.StatusBadRequest)
				return
			}
			body, err := json.Marshal(text)
			if !assert.NoError(t, err) {
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			_, err = fmt.Fprintf(w, `data: {"id":"child","object":"chat.completion.chunk","created":1,"model":"child-model","choices":[{"index":0,"delta":{"role":"assistant","content":%s},"finish_reason":null}]}

data: {"id":"child","object":"chat.completion.chunk","created":1,"model":"child-model","choices":[{"index":0,"delta":{},"finish_reason":%q}]}

data: [DONE]

`, body, finish)
			assert.NoError(t, err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if last.Role != "tool" {
			_, err := io.WriteString(w, `{"id":"delegate","object":"chat.completion","model":"parent-model","choices":[{"index":0,"message":{"role":"assistant","tool_calls":[
				{"id":"review-a","type":"function","function":{"name":"reviewer","arguments":"{\"request\":\"first\"}"}},
				{"id":"review-b","type":"function","function":{"name":"reviewer","arguments":"{\"request\":\"second\"}"}}
			]},"finish_reason":"tool_calls"}]}`)
			assert.NoError(t, err)
			return
		}
		results := map[string]string{}
		for _, message := range req.Messages {
			if message.Role == "tool" {
				results[message.ToolCallID] = fmt.Sprint(message.Content)
			}
		}
		assert.JSONEq(t, `{"isError":true,"error":"Child output validation failed."}`, results["review-a"])
		assert.Equal(t, validReview, results["review-b"])
		_, err := io.WriteString(w, `{"id":"final","object":"chat.completion","model":"parent-model","choices":[{"index":0,"message":{"role":"assistant","content":"Complete."},"finish_reason":"stop"}]}`)
		assert.NoError(t, err)
	}))
	defer server.Close()

	config := modeConfig(server.URL, configv1.ADKAgentMode_ADK_AGENT_MODE_AS_TOOL)
	child := config.Agent.SubAgents[0]
	child.Output = &configv1.ADKOutputConfig{JsonSchema: []byte(reviewerSchema)}
	child.Model.GetOpenai().StrictOutputSchema = true
	root, err := CreateGoogleADKAgent(ctx, config, "parent", nil)
	require.NoError(t, err)
	observer, err := plugin.New(plugin.Config{
		Name: "observe-second-review",
		AfterToolCallback: func(call adkagent.Context, completed tool.Tool, _, _ map[string]any, _ error) (map[string]any, error) {
			if completed.Name() == "reviewer" && call.FunctionCallID() == "review-b" {
				close(secondReturned)
			}
			return nil, nil
		},
	})
	require.NoError(t, err)
	sessions := session.InMemoryService()
	run, err := runner.New(runner.Config{AppName: "test", Agent: root, SessionService: sessions,
		PluginConfig: runner.PluginConfig{Plugins: []*plugin.Plugin{observer}},
	})
	require.NoError(t, err)
	created, err := sessions.Create(ctx, &session.CreateRequest{AppName: "test", UserID: "user"})
	require.NoError(t, err)
	var final string
	replies := map[string]map[string]any{}
	for event, err := range run.Run(ctx, "user", created.Session.ID(), genai.NewContentFromText("delegate", genai.RoleUser), adkagent.RunConfig{}) {
		require.NoError(t, err)
		if event.Content == nil {
			continue
		}
		for _, part := range event.Content.Parts {
			if reply := part.FunctionResponse; reply != nil {
				require.Equal(t, "reviewer", reply.Name)
				require.NotContains(t, replies, reply.ID)
				replies[reply.ID] = reply.Response
			}
			if event.IsFinalResponse() {
				require.Equal(t, "parent", event.Author)
				final += part.Text
			}
		}
	}
	require.Equal(t, "Complete.", final)
	require.Equal(t, map[string]map[string]any{
		"review-a": {"isError": true, "error": "Child output validation failed."},
		"review-b": {"result": validReview},
	}, replies)
	require.Contains(t, logs.String(), "Child output validation failed.")
	require.NotContains(t, logs.String(), "canary")
}
