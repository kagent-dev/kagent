package mcp

import (
	"cmp"
	"context"
	"encoding/base64"
	"fmt"
	"iter"
	"slices"
	"strings"
	"testing"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
	adkagent "google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/agent/llmagent"
	"google.golang.org/adk/v2/model"
	"google.golang.org/adk/v2/plugin"
	"google.golang.org/adk/v2/runner"
	"google.golang.org/adk/v2/session"
	"google.golang.org/adk/v2/tool"
	"google.golang.org/adk/v2/tool/mcptoolset"
	"google.golang.org/genai"

	localsession "github.com/kagent-dev/kagent/go/adk/pkg/session"
	kagenta2a "github.com/kagent-dev/kagent/go/api/a2a"
)

func TestCaptureImages(t *testing.T) {
	text := &mcpsdk.TextContent{Text: "chart"}
	image := &mcpsdk.ImageContent{MIMEType: "image/png", Data: []byte("png")}
	result := &mcpsdk.CallToolResult{}
	handler := captureImages(func(context.Context, string, mcpsdk.Request) (mcpsdk.Result, error) {
		return result, nil
	})
	withSink := func(sink *imageSink) context.Context {
		return context.WithValue(context.Background(), imageSinkKey{}, sink)
	}

	result.Content = []mcpsdk.Content{text, image}
	_, err := handler(context.Background(), "tools/call", nil)
	require.NoError(t, err)
	require.Equal(t, []mcpsdk.Content{text, image}, result.Content, "a call without a sink is passed through")

	result.IsError = true
	sink := &imageSink{store: &toolImages{}}
	_, err = handler(withSink(sink), "tools/call", nil)
	require.NoError(t, err)
	require.Equal(t, []mcpsdk.Content{text, image}, result.Content, "an error result keeps its content")
	require.Empty(t, sink.images)

	result.IsError = false
	_, err = handler(withSink(sink), "tools/call", nil)
	require.NoError(t, err)
	require.Equal(t, []mcpsdk.Content{text}, result.Content, "images are moved out of the result")
	require.Equal(t, []ToolImage{{MIMEType: "image/png", Data: "cG5n"}}, sink.images)
}

func newChartToolset(t *testing.T, handler mcpsdk.ToolHandler) (tool.Toolset, *mcpsdk.ServerSession) {
	t.Helper()
	server := mcpsdk.NewServer(&mcpsdk.Implementation{Name: "image-test", Version: "1.0.0"}, nil)
	server.AddTool(&mcpsdk.Tool{Name: "render_chart", InputSchema: map[string]any{"type": "object"}}, handler)
	clientTransport, serverTransport := mcpsdk.NewInMemoryTransports()
	serverSession, err := server.Connect(t.Context(), serverTransport, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = serverSession.Close() })

	inner, err := mcptoolset.New(mcptoolset.Config{Client: newMCPAppClient("image-test", nil, &mcpAppDiscovery{listedAppNames: map[string]bool{}, appToolNames: map[string]bool{}}), Transport: clientTransport})
	require.NoError(t, err)
	// Wrapped as addToolset wraps an approval-gated HTTP server.
	toolset := tool.WithConfirmation(withCallScope(withImages(inner)), false, nil)

	return toolset, serverSession
}

func TestImageToolReturnsMCPImages(t *testing.T) {
	var content []mcpsdk.Content
	toolset, serverSession := newChartToolset(t, func(context.Context, *mcpsdk.CallToolRequest) (*mcpsdk.CallToolResult, error) {
		return &mcpsdk.CallToolResult{Content: content}, nil
	})
	tools, err := toolset.Tools(readonlyContext{ctx: t.Context()})
	require.NoError(t, err)
	require.Len(t, tools, 1)

	// The outermost wrapper replaces the MCP tool in the request, so ADK runs
	// it and every wrapper inside it.
	req := &model.LLMRequest{}
	require.NoError(t, tools[0].(functionTool).ProcessRequest(nil, req))
	wrapped, ok := req.Tools["render_chart"].(functionTool)
	require.True(t, ok)
	require.Same(t, tools[0], wrapped, "the outermost wrapper is registered")

	ui := serverSession.InitializeParams().Capabilities.Extensions[mcpUIExtensionName]
	require.NotNil(t, ui, "the toolset client advertises MCP Apps support")

	text := func(s string) mcpsdk.Content { return &mcpsdk.TextContent{Text: s} }
	png := &mcpsdk.ImageContent{MIMEType: "image/png", Data: []byte("png")}
	captured := []ToolImage{{MIMEType: "image/png", Data: "cG5n"}}
	// A raw image of n bytes; 3/4 of maxToolImageBytes encodes to exactly the cap.
	image := func(n int) mcpsdk.Content {
		return &mcpsdk.ImageContent{MIMEType: "image/png", Data: make([]byte, n)}
	}
	encoded := func(n int) ToolImage {
		return ToolImage{MIMEType: "image/png", Data: base64.StdEncoding.EncodeToString(make([]byte, n))}
	}
	placeholder := func(n int) string { return fmt.Sprintf("[MCP image: mimeType=\"image/png\", size=%d bytes]", n) }
	// half is a raw image size that, with its overhead, counts exactly half the
	// call cap.
	half := (maxToolCallImageBytes/2 - toolImageOverheadBytes) * 3 / 4
	pngs := func(n int) []mcpsdk.Content {
		out := make([]mcpsdk.Content, n)
		for i := range out {
			out[i] = png
		}
		return out
	}
	// A task's context outlives its first case, so it derives from the test's.
	runCtx := t.Context()
	tasks := map[string]context.Context{}
	for _, tc := range []struct {
		name string
		// task defaults to the case name.
		task string
		// spent is the image bytes earlier executions added to the task.
		spent   int
		content []mcpsdk.Content
		output  string
		images  []ToolImage
	}{
		{name: "image between text", content: []mcpsdk.Content{text("chart"), png, text("https://example.test/panel")}, output: "chart\nhttps://example.test/panel", images: captured},
		{name: "image first", content: []mcpsdk.Content{png, text("https://example.test/panel")}, output: "https://example.test/panel", images: captured},
		{name: "image last", content: []mcpsdk.Content{text("chart"), png}, output: "chart", images: captured},
		{name: "text already ends the line", content: []mcpsdk.Content{text("chart\n"), png, text("url")}, output: "chart\nurl", images: captured},
		{name: "adjacent images", content: []mcpsdk.Content{text("a"), png, png, text("b")}, output: "a\nb", images: append(captured, captured...)},
		{name: "mime type case", content: []mcpsdk.Content{&mcpsdk.ImageContent{MIMEType: "IMAGE/PNG", Data: []byte("png")}}, output: "", images: []ToolImage{{MIMEType: "IMAGE/PNG", Data: "cG5n"}}},
		{
			name:    "unrenderable image keeps its placeholder",
			content: []mcpsdk.Content{text("chart"), &mcpsdk.ImageContent{MIMEType: "image/svg+xml", Data: []byte("svg")}},
			output:  "chart\n[MCP image: mimeType=\"image/svg+xml\", size=3 bytes]",
		},
		{
			name:    "image over the size cap keeps its placeholder",
			content: []mcpsdk.Content{image(maxToolImageBytes), png},
			output:  placeholder(maxToolImageBytes),
			images:  captured,
		},
		{
			name:    "images over the call cap keep their placeholder",
			content: []mcpsdk.Content{image(half), image(half), image(half)},
			output:  placeholder(half),
			images:  []ToolImage{encoded(half), encoded(half)},
		},
		{
			name:    "image overhead counts toward the call cap",
			content: []mcpsdk.Content{image(half + 24), image(half + 24)},
			output:  placeholder(half + 24),
			images:  []ToolImage{encoded(half + 24)},
		},
		{
			name:    "images over the count cap keep their placeholder",
			content: pngs(maxToolCallImages + 1),
			output:  placeholder(3),
			images:  slices.Repeat(captured, maxToolCallImages),
		},
		{
			name:    "empty image keeps its placeholder",
			content: []mcpsdk.Content{text("chart"), &mcpsdk.ImageContent{MIMEType: "image/png"}},
			output:  "chart\n" + placeholder(0),
		},
		{
			name:    "first call of a task",
			task:    "task-budget",
			content: []mcpsdk.Content{image(half), image(half)},
			output:  "",
			images:  []ToolImage{encoded(half), encoded(half)},
		},
		{
			name:    "images over the task cap keep their placeholder",
			task:    "task-budget",
			content: []mcpsdk.Content{image(half), image(half)},
			output:  placeholder(half),
			images:  []ToolImage{encoded(half)},
		},
		{
			name:    "another task has its own cap",
			content: []mcpsdk.Content{image(half), image(half)},
			output:  "",
			images:  []ToolImage{encoded(half), encoded(half)},
		},
		{
			name:    "a resumed task counts the images it already carries",
			spent:   maxTaskImageBytes - maxToolCallImageBytes/2,
			content: []mcpsdk.Content{image(half), image(half)},
			output:  placeholder(half),
			images:  []ToolImage{encoded(half)},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			content = tc.content
			call := ToolCallKey{InvocationID: tc.name, CallID: "call_0"}
			task := cmp.Or(tc.task, tc.name)
			if tasks[task] == nil {
				tasks[task] = WithToolImages(runCtx, tc.spent)
			}
			ctx := tasks[task]
			result, err := wrapped.Run(runContext{ContextMock: &adkagent.ContextMock{}, Context: ctx, invocationID: call.InvocationID, callID: call.CallID}, map[string]any{})
			require.NoError(t, err)
			require.Equal(t, tc.output, result["output"])
			// The tool result keeps only a note until ADK emits the response event.
			if tc.images == nil {
				require.NotContains(t, result, kagenta2a.ToolResultImagesKey)
			} else {
				require.Equal(t, fmt.Sprintf("%d image(s) returned for display", len(tc.images)), result[kagenta2a.ToolResultImagesKey])
			}

			response := &genai.FunctionResponse{ID: call.CallID, Name: "render_chart", Response: result}
			batch := &genai.Content{Parts: []*genai.Part{{FunctionResponse: response}}}
			event := &session.Event{InvocationID: call.InvocationID, LLMResponse: model.LLMResponse{Content: batch}}
			_, err = attachToolImages(runContext{Context: ctx}, event)
			require.NoError(t, err)
			require.Nil(t, TakeToolImages(ctx, call))
			request := &model.LLMRequest{Contents: []*genai.Content{batch}}
			_, err = AddToolImages(runContext{Context: ctx, invocationID: call.InvocationID}, request)
			require.NoError(t, err)
			require.Len(t, batch.Parts, 1)
			require.Len(t, response.Parts, len(tc.images))
			require.Empty(t, request.Contents[0].Parts[0].FunctionResponse.Parts)
			if len(tc.images) == 0 {
				require.Len(t, request.Contents, 1)
				return
			}
			require.Len(t, request.Contents, 2)
			input := request.Contents[1]
			require.Equal(t, "user", input.Role)
			require.Len(t, input.Parts, len(tc.images)+1)
			require.Contains(t, input.Parts[0].Text, call.CallID)
			for i, image := range tc.images {
				blob := input.Parts[i+1].InlineData
				require.NotNil(t, blob)
				require.Equal(t, strings.ToLower(image.MIMEType), blob.MIMEType)
				require.Equal(t, image.Data, base64.StdEncoding.EncodeToString(blob.Data))
			}
		})
	}
}

func TestParallelChartCallsWithoutProviderIDs(t *testing.T) {
	t.Run("Given an in-memory session, when parallel calls omit IDs, assert that both charts reach the model", func(t *testing.T) {
		assertParallelCharts(t, session.InMemoryService())
	})
	t.Run("Given a SQLite session, when parallel calls omit IDs, assert that both charts reach the model", func(t *testing.T) {
		svc, err := localsession.NewLocalSessionService("sqlite:///" + t.TempDir() + "/session.db")
		require.NoError(t, err)
		assertParallelCharts(t, svc)
	})
}

func assertParallelCharts(t *testing.T, svc session.Service) {
	t.Helper()
	toolset, _ := newChartToolset(t, func(_ context.Context, req *mcpsdk.CallToolRequest) (*mcpsdk.CallToolResult, error) {
		return &mcpsdk.CallToolResult{Content: []mcpsdk.Content{&mcpsdk.ImageContent{MIMEType: "image/png", Data: req.Params.Arguments}}}, nil
	})
	m := &chartModel{}
	root, err := llmagent.New(llmagent.Config{
		Name:                 "charts",
		Model:                m,
		Toolsets:             []tool.Toolset{toolset},
		BeforeModelCallbacks: []llmagent.BeforeModelCallback{AddToolImages},
	})
	require.NoError(t, err)
	_, err = svc.Create(t.Context(), &session.CreateRequest{AppName: "app", UserID: "user", SessionID: "session"})
	require.NoError(t, err)
	images, err := ToolImagePlugin()
	require.NoError(t, err)
	r, err := runner.New(runner.Config{AppName: "app", Agent: root, SessionService: svc, PluginConfig: runner.PluginConfig{Plugins: []*plugin.Plugin{images}}})
	require.NoError(t, err)
	ctx := WithToolImages(t.Context(), 0)
	for _, err := range r.Run(ctx, "user", "session", genai.NewContentFromText("plot", genai.RoleUser), adkagent.RunConfig{}) {
		require.NoError(t, err)
	}
	require.Len(t, m.requests, 2)
	// A new invocation reloads the session with an empty capture store.
	for _, err := range r.Run(WithToolImages(t.Context(), 0), "user", "session", genai.NewContentFromText("compare", genai.RoleUser), adkagent.RunConfig{}) {
		require.NoError(t, err)
	}
	require.Len(t, m.requests, 3)
	contents := m.requests[1].Contents
	replayed := m.requests[2].Contents
	require.Len(t, replayed, len(contents)+2)
	require.Equal(t, contents[len(contents)-2:], replayed[len(contents)-2:len(contents)])
	require.Equal(t, "compare", replayed[len(replayed)-1].Parts[0].Text)
	require.GreaterOrEqual(t, len(contents), 3)
	batch := contents[len(contents)-3]
	require.Len(t, batch.Parts, 2)
	var charts []string
	for i, input := range contents[len(contents)-2:] {
		response := batch.Parts[i].FunctionResponse
		require.NotNil(t, response)
		require.Empty(t, response.ID)
		require.Equal(t, "1 image(s) returned for display", response.Response[kagenta2a.ToolResultImagesKey])
		require.Len(t, input.Parts, 2)
		require.NotNil(t, input.Parts[1].InlineData)
		charts = append(charts, string(input.Parts[1].InlineData.Data))
	}
	require.ElementsMatch(t, []string{`{"chart":"a"}`, `{"chart":"b"}`}, charts)
}

type chartModel struct{ requests []*model.LLMRequest }

func (*chartModel) Name() string                     { return "chart" }
func (*chartModel) Capabilities() model.Capabilities { return model.Capabilities{} }
func (m *chartModel) GenerateContent(_ context.Context, req *model.LLMRequest, _ bool) iter.Seq2[*model.LLMResponse, error] {
	m.requests = append(m.requests, req)
	return func(yield func(*model.LLMResponse, error) bool) {
		content := genai.NewContentFromText("done", genai.RoleModel)
		if len(m.requests) == 1 {
			content = genai.NewContentFromParts([]*genai.Part{
				genai.NewPartFromFunctionCall("render_chart", map[string]any{"chart": "a"}),
				genai.NewPartFromFunctionCall("render_chart", map[string]any{"chart": "b"}),
			}, genai.RoleModel)
		}
		yield(&model.LLMResponse{Content: content, FinishReason: genai.FinishReasonStop}, nil)
	}
}

func TestTakeToolImages(t *testing.T) {
	first := []ToolImage{{MIMEType: "image/png", Data: "Zmlyc3Q="}}
	second := []ToolImage{{MIMEType: "image/png", Data: "c2Vjb25k"}}
	ctx := WithToolImages(t.Context(), 0)
	StashToolImages(ctx, ToolCallKey{InvocationID: "invocation-a", CallID: "call_0"}, first)
	StashToolImages(ctx, ToolCallKey{InvocationID: "invocation-b", CallID: "call_0"}, second)
	StashToolImages(ctx, ToolCallKey{InvocationID: "invocation-b", CallID: "call_0"}, first)
	require.Nil(t, TakeToolImages(WithToolImages(t.Context(), 0), ToolCallKey{InvocationID: "invocation-a", CallID: "call_0"}), "another execution's images are not taken")
	require.Nil(t, TakeToolImages(t.Context(), ToolCallKey{InvocationID: "invocation-a", CallID: "call_0"}), "a context without a store has no images")
	require.Equal(t, append(slices.Clone(second), first...), TakeToolImages(ctx, ToolCallKey{InvocationID: "invocation-b", CallID: "call_0"}), "images of a call are added to")
	require.Equal(t, first, TakeToolImages(ctx, ToolCallKey{InvocationID: "invocation-a", CallID: "call_0"}), "call IDs are scoped by invocation")
}

// runContext is an ADK tool context backed by a Go context, enough for ADK's
// MCP tool to run.
type runContext struct {
	*adkagent.ContextMock
	context.Context
	invocationID string
	callID       string
}

func (c runContext) InvocationID() string   { return c.invocationID }
func (c runContext) FunctionCallID() string { return c.callID }

func (c runContext) Deadline() (time.Time, bool) { return c.Context.Deadline() }
func (c runContext) Done() <-chan struct{}       { return c.Context.Done() }
func (c runContext) Err() error                  { return c.Context.Err() }
func (c runContext) Value(key any) any           { return c.Context.Value(key) }
