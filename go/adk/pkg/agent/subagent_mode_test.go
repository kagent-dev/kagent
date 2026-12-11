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
	"sync"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2asrv"
	"github.com/kagent-dev/mockllm"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	adkagent "google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/plugin"
	"google.golang.org/adk/v2/runner"
	adksession "google.golang.org/adk/v2/session"
	"google.golang.org/adk/v2/tool"
	"google.golang.org/genai"

	"github.com/kagent-dev/kagent/go/adk/pkg/sts"
	configv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/config/v1"
)

type chatRequest struct {
	Model    string `json:"model"`
	Messages []struct {
		ToolCallID string `json:"tool_call_id"`
		Role       string `json:"role"`
		Content    any    `json:"content"`
	} `json:"messages"`
	Tools []struct {
		Function struct {
			Name string `json:"name"`
		} `json:"function"`
	} `json:"tools"`
}

func openAIModel(url, name string) *configv1.ADKModelConfig {
	return &configv1.ADKModelConfig{Model: name, Provider: &configv1.ADKModelConfig_Openai{Openai: &configv1.ADKOpenAI{BaseUrl: url}}}
}

func modeConfig(url string, mode configv1.ADKAgentMode) *configv1.ADKConfig {
	return &configv1.ADKConfig{Agent: &configv1.ADKAgentConfig{
		Model: openAIModel(url, "parent-model"), Instruction: "coordinate", Stream: new(false),
		SubAgents: []*configv1.ADKAgentConfig{{
			Name: "reviewer", Description: "reviews work", Model: openAIModel(url, "child-model"),
			Instruction: "review", Stream: new(false), Mode: mode,
		}},
	}}
}

func runParent(t *testing.T, ctx context.Context, root adkagent.Agent, input string, plugins ...*plugin.Plugin) {
	t.Helper()
	sessions := adksession.InMemoryService()
	r, err := runner.New(runner.Config{AppName: "test", Agent: root, SessionService: sessions, PluginConfig: runner.PluginConfig{Plugins: plugins}})
	require.NoError(t, err)
	created, err := sessions.Create(t.Context(), &adksession.CreateRequest{AppName: "test", UserID: "user"})
	require.NoError(t, err)
	for _, err := range r.Run(ctx, "user", created.Session.ID(), genai.NewContentFromText(input, genai.RoleUser), adkagent.RunConfig{}) {
		require.NoError(t, err)
	}
}

func TestHandoffSubAgent(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "test-key")
	const url = "http://127.0.0.1:1"
	for _, mode := range []configv1.ADKAgentMode{
		configv1.ADKAgentMode_ADK_AGENT_MODE_UNSPECIFIED,
		configv1.ADKAgentMode_ADK_AGENT_MODE_HANDOFF,
	} {
		t.Run("Given a subagent with mode "+mode.String()+", when the parent is built, assert that the subagent stays a transfer target", func(t *testing.T) {
			root, err := CreateGoogleADKAgent(t.Context(), modeConfig(url, mode), "parent", nil)
			require.NoError(t, err)
			require.Len(t, root.SubAgents(), 1)
			require.Equal(t, "reviewer", root.SubAgents()[0].Name())
		})
	}
}

func TestAsToolSubAgentRejection(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "test-key")
	const url = "http://127.0.0.1:1"
	tests := []struct {
		name   string
		mutate func(*configv1.ADKConfig)
		want   string
	}{
		{"Given a root agent, when it selects AsTool mode, assert that the build is rejected", func(c *configv1.ADKConfig) {
			c.Agent.Mode = configv1.ADKAgentMode_ADK_AGENT_MODE_AS_TOOL
		}, "the root agent sets a subagent mode"},
		{"Given an AsTool subagent, when its MCP server requires approval, assert that the build is rejected", func(c *configv1.ADKConfig) {
			c.Agent.SubAgents[0].HttpTools = []*configv1.ADKHTTPMCPServerConfig{{
				Params: &configv1.ADKHTTPConnectionParams{Url: "http://tools.example.com/mcp"}, RequireApproval: true,
			}}
		}, `subagent "reviewer" runs in its own session and cannot pause for approval`},
		{"Given a Handoff child of an AsTool subagent, when its MCP server requires approval, assert that the build is rejected", func(c *configv1.ADKConfig) {
			c.Agent.SubAgents[0].SubAgents = []*configv1.ADKAgentConfig{{
				Name: "checker", Description: "checks work", Model: openAIModel("http://127.0.0.1:1", "child-model"), Instruction: "check",
				HttpTools: []*configv1.ADKHTTPMCPServerConfig{{
					Params: &configv1.ADKHTTPConnectionParams{Url: "http://tools.example.com/mcp"}, RequireApproval: true,
				}},
			}}
		}, `subagent "checker" runs in its own session and cannot pause for approval`},
		{"Given an enabled built-in tool, when an AsTool binding uses its name, assert that construction identifies the conflict", func(c *configv1.ADKConfig) {
			c.Agent.SubAgents[0].Name = "ask_user"
		}, `subagent binding "ask_user" conflicts with an enabled tool on parent "parent"`},
		{"Given STS token exchange, when a subagent selects AsTool mode, assert that the build is rejected", func(c *configv1.ADKConfig) {
			c.Runtime = &configv1.ADKRuntimeConfig{TokenPropagation: &configv1.TokenPropagationConfig{
				Enabled: true, StsWellKnownUri: new("https://sts.example.com/.well-known/oauth-authorization-server"),
			}}
		}, "cannot be combined with in-process STS token exchange"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			config := modeConfig(url, configv1.ADKAgentMode_ADK_AGENT_MODE_AS_TOOL)
			tt.mutate(config)
			_, err := CreateGoogleADKAgent(t.Context(), config, "parent", nil)
			require.ErrorContains(t, err, tt.want)
		})
	}
}

func TestUndefinedModeValue(t *testing.T) {
	// Given a subagent with a mode the enum does not define, when the agent
	// is built, assert that protovalidate rejects it.
	t.Setenv("OPENAI_API_KEY", "test-key")
	config := modeConfig("http://127.0.0.1:1", configv1.ADKAgentMode(99))
	_, err := CreateGoogleADKAgent(t.Context(), config, "parent", nil)
	require.ErrorContains(t, err, "agent.sub_agents[0].mode: value must be one of the defined enum values")
}

func TestParentContinuesAfterParallelDelegation(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "test-key")
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	reviewerStarted := make(chan struct{})
	estimateReturned := make(chan struct{})
	cfg, err := mockllm.LoadConfigFromFile("testdata/mock_parallel_subagents.json", testdata)
	require.NoError(t, err)
	provider := mockllm.NewOpenAIProvider(cfg.OpenAI)
	var firstReviewer sync.Once
	var mu sync.Mutex
	var tasks []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req chatRequest
		var body bytes.Buffer
		if err := json.NewDecoder(io.TeeReader(r.Body, &body)).Decode(&req); err != nil {
			t.Errorf("decode model request: %v", err)
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		var names []string
		for _, tool := range req.Tools {
			names = append(names, tool.Function.Name)
		}
		switch req.Model {
		case "reviewer", "estimator":
			var inputs []string
			for _, m := range req.Messages {
				if m.Role == "user" {
					inputs = append(inputs, fmt.Sprint(m.Content))
				}
			}
			assert.Len(t, inputs, 1, "each child should see only its own task")
			assert.NotContains(t, body.String(), "private rollout plan")
			assert.NotContains(t, names, "ask_user")
			mu.Lock()
			tasks = append(tasks, inputs...)
			mu.Unlock()
			wait := reviewerStarted
			if req.Model == "reviewer" {
				firstReviewer.Do(func() { close(reviewerStarted) })
				wait = estimateReturned
			}
			select {
			case <-wait:
			case <-ctx.Done():
				t.Error("reviewer and estimator did not run concurrently")
				return
			}
		case "parent-model":
			assert.Subset(t, names, []string{"reviewer", "estimator", "ask_user"})
			if req.Messages[len(req.Messages)-1].Role == "tool" {
				results := map[string]string{}
				for _, m := range req.Messages {
					if m.Role == "tool" {
						results[m.ToolCallID] = fmt.Sprint(m.Content)
					}
				}
				assert.Equal(t, map[string]string{"review-a": "add a readiness check", "review-b": "keep the old release", "estimate": "two minutes"}, results)
			}
		}
		r.Body = io.NopCloser(&body)
		provider.Handle(w, r)
	}))
	defer server.Close()
	config := modeConfig(server.URL, configv1.ADKAgentMode_ADK_AGENT_MODE_AS_TOOL)
	reviewer := config.Agent.SubAgents[0]
	reviewer.Model = openAIModel(server.URL, "reviewer")
	config.Agent.SubAgents = append(config.Agent.SubAgents, &configv1.ADKAgentConfig{
		Name: "estimator", Description: "estimates downtime", Instruction: "estimate",
		Model: openAIModel(server.URL, "estimator"), Stream: new(false), Mode: reviewer.Mode,
	})
	root, err := CreateGoogleADKAgent(ctx, config, "parent", nil)
	require.NoError(t, err)
	require.Empty(t, root.SubAgents())
	sessions := adksession.InMemoryService()
	// Release the reviewer only after the estimator tool has returned to the parent.
	observer, err := plugin.New(plugin.Config{
		Name: "observe-estimate",
		AfterToolCallback: func(_ adkagent.Context, completed tool.Tool, _, _ map[string]any, _ error) (map[string]any, error) {
			if completed.Name() == "estimator" {
				close(estimateReturned)
			}
			return nil, nil
		},
	})
	require.NoError(t, err)
	r, err := runner.New(runner.Config{AppName: "test", Agent: root, SessionService: sessions,
		PluginConfig: runner.PluginConfig{Plugins: []*plugin.Plugin{observer}},
	})
	require.NoError(t, err)
	created, err := sessions.Create(ctx, &adksession.CreateRequest{AppName: "test", UserID: "user"})
	require.NoError(t, err)
	turn := func(input string) string {
		t.Helper()
		var answer string
		for event, err := range r.Run(ctx, "user", created.Session.ID(), genai.NewContentFromText(input, genai.RoleUser), adkagent.RunConfig{}) {
			require.NoError(t, err)
			if event.IsFinalResponse() && event.Content != nil {
				require.Equal(t, "parent", event.Author)
				for _, part := range event.Content.Parts {
					answer += part.Text
				}
			}
		}
		return answer
	}
	require.Equal(t, "The review is complete.", turn("Delegate the private rollout plan."))
	require.Equal(t, "The coordinator is handling this.", turn("Who is handling this?"))
	mu.Lock()
	defer mu.Unlock()
	require.ElementsMatch(t, []string{"review rollout", "review rollback", "estimate downtime"}, tasks)
}

func TestCalledSubagentPropagatesCallerToMCP(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "test-key")
	received := make(chan string, 1)
	server := mcpsdk.NewServer(&mcpsdk.Implementation{Name: "identity", Version: "1"}, &mcpsdk.ServerOptions{SupportedProtocolVersions: []string{"2025-11-25"}})
	mcpsdk.AddTool(server, &mcpsdk.Tool{Name: "identity"}, func(_ context.Context, req *mcpsdk.CallToolRequest, _ struct{}) (*mcpsdk.CallToolResult, string, error) {
		received <- req.Extra.Header.Get("Authorization")
		return nil, "ok", nil
	})
	handler := mcpsdk.NewStreamableHTTPHandler(func(*http.Request) *mcpsdk.Server { return server }, &mcpsdk.StreamableHTTPOptions{Stateless: true})
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	defer endpoint.Close()
	defer endpoint.CloseClientConnections()
	url := startMock(t, "testdata/mock_subagent_identity.json") + "/v1"
	config := modeConfig(url, configv1.ADKAgentMode_ADK_AGENT_MODE_AS_TOOL)
	config.Runtime = &configv1.ADKRuntimeConfig{TokenPropagation: &configv1.TokenPropagationConfig{Enabled: true}}
	config.Agent.SubAgents[0].HttpTools = []*configv1.ADKHTTPMCPServerConfig{{Params: &configv1.ADKHTTPConnectionParams{Url: endpoint.URL}}}
	var warnings bytes.Buffer
	propagation := sts.NewTokenPropagationPlugin(nil, slog.New(slog.NewTextHandler(&warnings, &slog.HandlerOptions{Level: slog.LevelWarn})), nil, nil)
	root, err := CreateGoogleADKAgent(t.Context(), config, "parent", propagation)
	require.NoError(t, err)
	callbacks, err := propagation.ADKPlugin()
	require.NoError(t, err)
	ctx, _ := a2asrv.NewCallContext(t.Context(), a2asrv.NewServiceParams(map[string][]string{"Authorization": {"Bearer test-caller"}}))
	runParent(t, ctx, root, "delegate identity check", callbacks)
	select {
	case header := <-received:
		require.Equal(t, "Bearer test-caller", header)
	default:
		t.Fatal("child did not invoke the MCP tool")
	}
	require.NotContains(t, warnings.String(), "no valid cached STS token")
}
