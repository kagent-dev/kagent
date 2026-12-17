package agent

import (
	"context"
	"fmt"
	"iter"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	a2atype "github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2asrv"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
	"google.golang.org/adk/v2/agent/llmagent"
	adkmodel "google.golang.org/adk/v2/model"
	"google.golang.org/adk/v2/runner"
	adksession "google.golang.org/adk/v2/session"
	"google.golang.org/adk/v2/tool"
	"google.golang.org/genai"

	kagenta2a "github.com/kagent-dev/kagent/go/adk/pkg/a2a"
	"github.com/kagent-dev/kagent/go/adk/pkg/mcp"
	kagentsession "github.com/kagent-dev/kagent/go/adk/pkg/session"
	apia2a "github.com/kagent-dev/kagent/go/api/a2a"
	configv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/config/v1"
)

const (
	whoamiCallID = "whoami-call"
	signInLink   = "https://gateway.example/oauth/proxy/start?s=1"
)

// whoamiCallModel calls whoami on its first request and answers with text
// after that, keeping every request it sees.
type whoamiCallModel struct {
	mu       sync.Mutex
	requests []*adkmodel.LLMRequest
}

func (m *whoamiCallModel) Name() string                        { return "whoami-call" }
func (m *whoamiCallModel) Capabilities() adkmodel.Capabilities { return adkmodel.Capabilities{} }

func (m *whoamiCallModel) GenerateContent(_ context.Context, req *adkmodel.LLMRequest, _ bool) iter.Seq2[*adkmodel.LLMResponse, error] {
	m.mu.Lock()
	m.requests = append(m.requests, req)
	first := len(m.requests) == 1
	m.mu.Unlock()
	return func(yield func(*adkmodel.LLMResponse, error) bool) {
		content := genai.NewContentFromText("done", genai.RoleModel)
		if first {
			call := genai.NewPartFromFunctionCall("whoami", map[string]any{})
			call.FunctionCall.ID = whoamiCallID
			content = &genai.Content{Role: genai.RoleModel, Parts: []*genai.Part{call}}
		}
		yield(&adkmodel.LLMResponse{Content: content, FinishReason: genai.FinishReasonStop}, nil)
	}
}

func (m *whoamiCallModel) functionResponse(id string) *genai.FunctionResponse {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, content := range m.requests[len(m.requests)-1].Contents {
		for _, part := range content.Parts {
			if part.FunctionResponse != nil && part.FunctionResponse.ID == id {
				return part.FunctionResponse
			}
		}
	}
	return nil
}

// signInServer serves whoami on MCP 2026-07-28 from a stateless server: the
// first call gets an input_required result with a URL elicitation and a consent
// form, and a call that returns its request state with the sign-in accepted
// and the form declined gets the answer. It records the request state and
// sign-in action of every call.
type signInServer struct {
	mu    sync.Mutex
	calls []string
}

func (s *signInServer) serve(t *testing.T) string {
	t.Helper()
	server := mcpsdk.NewServer(&mcpsdk.Implementation{Name: "GitHub", Version: "0.0.1"}, &mcpsdk.ServerOptions{SupportedProtocolVersions: []string{"2026-07-28"}})
	mcpsdk.AddTool(server, &mcpsdk.Tool{Name: "whoami", Description: "Names the person"}, func(_ context.Context, request *mcpsdk.CallToolRequest, _ struct{}) (*mcpsdk.CallToolResult, any, error) {
		signIn, _ := request.Params.InputResponses["sign_in"].(*mcpsdk.ElicitResult)
		consent, _ := request.Params.InputResponses["consent"].(*mcpsdk.ElicitResult)
		action := ""
		if signIn != nil {
			action = signIn.Action
		}
		s.mu.Lock()
		s.calls = append(s.calls, request.Params.RequestState+"/"+action)
		s.mu.Unlock()
		if request.Params.RequestState == "state-1" && action == "accept" && consent != nil && consent.Action == "decline" {
			return &mcpsdk.CallToolResult{Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: "jane"}}}, nil, nil
		}
		return &mcpsdk.CallToolResult{
			RequestState: "state-1",
			InputRequests: mcpsdk.InputRequestMap{
				"sign_in": &mcpsdk.ElicitParams{Mode: "url", Message: "Sign in to github", URL: signInLink, ElicitationID: "e1"},
				"consent": &mcpsdk.ElicitParams{Mode: "form", Message: "Your token?", RequestedSchema: map[string]any{"type": "object"}},
			},
		}, nil, nil
	})
	httpServer := httptest.NewServer(mcpsdk.NewStreamableHTTPHandler(func(*http.Request) *mcpsdk.Server { return server }, &mcpsdk.StreamableHTTPOptions{Stateless: true}))
	t.Cleanup(func() { httpServer.CloseClientConnections(); httpServer.Close() })
	return httpServer.URL
}

func (s *signInServer) received() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.calls...)
}

// A URL elicitation crosses the production MCP wrapper stack, the ADK runner,
// the kagent session service and the A2A executor: the pause keeps the
// server's request state in session state, and the person's answer resumes
// the same function call.
func TestURLElicitationPausesAndResumesThroughTheRunner(t *testing.T) {
	t.Run("Given an MCP server that asks for a sign-in and a form, when the person accepts the URL elicitation, assert that the same call retries with the persisted request state and the form declined, its result reaches the model and its continuation is cleared", func(t *testing.T) {
		paused := pauseOnSignIn(t)
		continuation, err := paused.sessionState(t).Get("kagent:mcp_url_elicitation:" + whoamiCallID)
		require.NoError(t, err, "the paused call's continuation is persisted in session state")
		require.Contains(t, continuation, "state-1")
		require.NotContains(t, fmt.Sprint(paused.pause.Status.Message), "state-1", "the request state never reaches the client")

		decision := kagenta2a.AttachHitlExtension(
			a2atype.NewMessage(a2atype.MessageRoleUser, a2atype.NewTextPart("I've finished")),
			&apia2a.URLElicitationResponse{Type: apia2a.HITLTypeURLElicitationResponse, ID: paused.request.ID, Action: apia2a.URLElicitationAccept},
		)

		require.Equal(t, a2atype.TaskStateCompleted, paused.resume(t, decision))
		require.Equal(t, []string{"/", "state-1/accept"}, paused.server.received(), "the retry carries the request state and the accepted sign-in")
		result := paused.llm.functionResponse(whoamiCallID)
		require.NotNil(t, result, "the model sees the result under the original function call ID")
		require.Equal(t, map[string]any{"output": "jane"}, result.Response)
		continuation, err = paused.sessionState(t).Get("kagent:mcp_url_elicitation:" + whoamiCallID)
		require.NoError(t, err)
		require.Empty(t, continuation, "the used continuation is cleared")
	})

	t.Run("Given a call paused on a URL elicitation, when the person sends a plain message instead of a decision, assert that the call is declined with their message and its continuation is cleared", func(t *testing.T) {
		paused := pauseOnSignIn(t)

		reply := a2atype.NewMessage(a2atype.MessageRoleUser, a2atype.NewTextPart("use my work account instead"))

		require.Equal(t, a2atype.TaskStateCompleted, paused.resume(t, reply))
		require.Equal(t, []string{"/"}, paused.server.received(), "a declined call is not retried")
		result := paused.llm.functionResponse(whoamiCallID)
		require.NotNil(t, result, "the model sees the decline under the original function call ID")
		require.Contains(t, fmt.Sprint(result.Response), "use my work account instead")
		continuation, err := paused.sessionState(t).Get("kagent:mcp_url_elicitation:" + whoamiCallID)
		require.NoError(t, err)
		require.Empty(t, continuation, "the declined call leaves no request state behind")
	})
}

type pausedSignIn struct {
	ctx      context.Context
	executor *kagenta2a.KAgentExecutor
	sessions adksession.Service
	llm      *whoamiCallModel
	server   *signInServer
	first    *a2atype.Message
	pause    *a2atype.TaskStatusUpdateEvent
	request  *apia2a.URLElicitationRequest
}

const (
	signInApp     = "url-app"
	signInTask    = "url-task"
	signInContext = "url-context"
)

// pauseOnSignIn runs a turn whose whoami call pauses on the MCP server's URL
// elicitation, through the production toolset and a HITL-activated executor.
func pauseOnSignIn(t *testing.T) *pausedSignIn {
	t.Helper()
	mcpServer := &signInServer{}
	toolsets := mcp.CreateToolsets(t.Context(), []*configv1.ADKHTTPMCPServerConfig{{
		Name: "gateway", Params: &configv1.ADKHTTPConnectionParams{Url: mcpServer.serve(t)},
	}}, nil, nil, false, nil)
	require.Len(t, toolsets, 1)
	llm := &whoamiCallModel{}
	logger := slog.New(slog.DiscardHandler)
	root, err := llmagent.New(llmagent.Config{
		Name:                 "url-agent",
		Model:                llm,
		Toolsets:             []tool.Toolset{toolsets[0]},
		OnToolErrorCallbacks: []llmagent.OnToolErrorCallback{makeOnToolErrorCallback(logger)},
	})
	require.NoError(t, err)
	sessions := &kagentsession.LocalSessionService{Service: adksession.InMemoryService()}
	executor, err := kagenta2a.NewKAgentExecutor(kagenta2a.KAgentExecutorConfig{
		AppName: signInApp, SessionService: sessions, Logger: logger,
		RunnerConfig: runner.Config{AppName: signInApp, Agent: root},
	})
	require.NoError(t, err)
	ctx, callCtx := a2asrv.NewCallContext(context.Background(), a2asrv.NewServiceParams(map[string][]string{
		a2atype.SvcParamExtensions: {kagenta2a.HITLExtensionURI},
	}))
	_, _, err = kagenta2a.HITLActivationInterceptor().Before(ctx, callCtx, &a2asrv.Request{})
	require.NoError(t, err)

	first := &a2asrv.ExecutorContext{
		TaskID: signInTask, ContextID: signInContext,
		Message: a2atype.NewMessage(a2atype.MessageRoleUser, a2atype.NewTextPart("who am I?")),
	}
	var pause *a2atype.TaskStatusUpdateEvent
	for event, err := range executor.Execute(ctx, first) {
		require.NoError(t, err)
		if update, ok := event.(*a2atype.TaskStatusUpdateEvent); ok && update.Status.State == a2atype.TaskStateInputRequired {
			pause = update
		}
	}
	require.NotNil(t, pause, "the call waits for the person to open the link")
	request := kagenta2a.GetURLElicitationRequest(pause.Status.Message)
	require.NotNil(t, request, "pause = %#v", pause.Status.Message)
	require.Equal(t, signInLink, request.URL)
	require.Equal(t, "gateway", request.Server)
	require.Equal(t, []string{"/"}, mcpServer.received(), "the server is not answered before the person opens the URL")
	return &pausedSignIn{ctx: ctx, executor: executor, sessions: sessions, llm: llm, server: mcpServer, first: first.Message, pause: pause, request: request}
}

// resume sends message to the paused task and returns the state it ends in.
func (p *pausedSignIn) resume(t *testing.T, message *a2atype.Message) a2atype.TaskState {
	t.Helper()
	message.TaskID, message.ContextID = signInTask, signInContext
	resume := &a2asrv.ExecutorContext{
		TaskID: signInTask, ContextID: signInContext, Message: message,
		StoredTask: &a2atype.Task{
			ID: signInTask, ContextID: signInContext, Status: p.pause.Status, History: []*a2atype.Message{p.first, message},
		},
	}
	var final a2atype.TaskState
	for event, err := range p.executor.Execute(p.ctx, resume) {
		require.NoError(t, err)
		if update, ok := event.(*a2atype.TaskStatusUpdateEvent); ok {
			final = update.Status.State
		}
	}
	return final
}

func (p *pausedSignIn) sessionState(t *testing.T) adksession.State {
	t.Helper()
	stored, err := p.sessions.Get(p.ctx, &adksession.GetRequest{AppName: signInApp, UserID: "any", SessionID: signInContext})
	require.NoError(t, err)
	return stored.Session.State()
}
