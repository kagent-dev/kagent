package mcp

import (
	"context"
	"encoding/base64"
	"fmt"
	"slices"
	"strings"
	"sync"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	adkagent "google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/model"
	"google.golang.org/adk/v2/plugin"
	"google.golang.org/adk/v2/session"
	"google.golang.org/adk/v2/tool"
	"google.golang.org/genai"

	kagenta2a "github.com/kagent-dev/kagent/go/api/a2a"
)

// ADK drops MCP image bytes. They are captured per call, stashed by call ID, and
// attached to the function response before ADK persists and publishes the event.

const (
	// Base64 caps for an image, a call and an A2A task (the task is resent under a 16 MiB gRPC limit).
	maxToolImageBytes      = 2 << 20
	maxToolCallImageBytes  = 4 << 20
	maxTaskImageBytes      = 6 << 20
	toolImageOverheadBytes = 64
	maxToolCallImages      = 16
)

// ToolCallKey scopes call IDs, which some providers reuse, by invocation.
type ToolCallKey struct {
	InvocationID string
	CallID       string
}

type toolImages struct {
	sync.Mutex
	spent int
	calls map[ToolCallKey][]ToolImage
}

type toolImagesKey struct{}

// WithToolImages returns ctx with an image store; spent is the bytes earlier runs added to the task.
func WithToolImages(ctx context.Context, spent int) context.Context {
	return context.WithValue(ctx, toolImagesKey{}, &toolImages{spent: spent, calls: map[ToolCallKey][]ToolImage{}})
}

func toolImagesFrom(ctx context.Context) *toolImages {
	s, _ := ctx.Value(toolImagesKey{}).(*toolImages)
	return s
}

func ToolImageCost(data string) int {
	return len(data) + toolImageOverheadBytes
}

func (s *toolImages) reserve(n int) bool {
	s.Lock()
	defer s.Unlock()
	if s.spent+n > maxTaskImageBytes {
		return false
	}
	s.spent += n
	return true
}

func StashToolImages(ctx context.Context, call ToolCallKey, images []ToolImage) {
	s := toolImagesFrom(ctx)
	if s == nil {
		return
	}
	s.Lock()
	defer s.Unlock()
	s.calls[call] = append(s.calls[call], images...)
}

func TakeToolImages(ctx context.Context, call ToolCallKey) []ToolImage {
	s := toolImagesFrom(ctx)
	if s == nil {
		return nil
	}
	s.Lock()
	defer s.Unlock()
	images := s.calls[call]
	delete(s.calls, call)
	return images
}

type ToolImage struct {
	MIMEType string `json:"mimeType"`
	Data     string `json:"data"`
}

type imageSinkKey struct{}

type imageSink struct {
	store  *toolImages
	images []ToolImage
}

// captureImages moves renderable images of a successful result into the call's
// sink. Errors and images over a cap keep their placeholder. A removed image
// between two blocks leaves a newline, as ADK would have around its placeholder.
func captureImages(next mcpsdk.MethodHandler) mcpsdk.MethodHandler {
	return func(ctx context.Context, method string, req mcpsdk.Request) (mcpsdk.Result, error) {
		result, err := next(ctx, method, req)
		sink, _ := ctx.Value(imageSinkKey{}).(*imageSink)
		res, ok := result.(*mcpsdk.CallToolResult)
		if err != nil || sink == nil || !ok || res == nil || res.IsError {
			return result, err
		}
		kept := make([]mcpsdk.Content, 0, len(res.Content))
		var previous mcpsdk.Content
		removed := false
		captured := 0
		for _, content := range res.Content {
			if image, cost := capturableImage(content, captured, len(sink.images)); image != nil && sink.store.reserve(cost) {
				captured += cost
				sink.images = append(sink.images, ToolImage{
					MIMEType: image.MIMEType,
					Data:     base64.StdEncoding.EncodeToString(image.Data),
				})
				removed = previous != nil
				continue
			}
			text, isText := content.(*mcpsdk.TextContent)
			if isText && text != nil && text.Text == "" {
				kept = append(kept, content)
				continue
			}
			if removed && !strings.HasSuffix(contentText(previous), "\n") && !strings.HasPrefix(contentText(content), "\n") {
				kept = append(kept, &mcpsdk.TextContent{Text: "\n"})
			}
			removed = false
			kept = append(kept, content)
			previous = content
		}
		res.Content = kept
		return result, nil
	}
}

func capturableImage(content mcpsdk.Content, captured, count int) (*mcpsdk.ImageContent, int) {
	image, ok := content.(*mcpsdk.ImageContent)
	if !ok || image == nil || len(image.Data) == 0 || count >= maxToolCallImages || !isRenderableImage(image.MIMEType) {
		return nil, 0
	}
	size := base64.StdEncoding.EncodedLen(len(image.Data))
	cost := size + toolImageOverheadBytes
	if size > maxToolImageBytes || captured+cost > maxToolCallImageBytes {
		return nil, 0
	}
	return image, cost
}

// isRenderableImage mirrors RENDERABLE_IMAGE in ui/src/components/conversation/toolImages.ts.
func isRenderableImage(mimeType string) bool {
	switch strings.ToLower(mimeType) {
	case "image/png", "image/jpeg", "image/gif", "image/webp":
		return true
	}
	return false
}

func contentText(content mcpsdk.Content) string {
	if text, ok := content.(*mcpsdk.TextContent); ok && text != nil {
		return text.Text
	}
	return ""
}

func withImages(ts tool.Toolset) tool.Toolset {
	return imageToolset{ts}
}

type imageToolset struct {
	tool.Toolset
}

func (s imageToolset) Tools(ctx adkagent.ReadonlyContext) ([]tool.Tool, error) {
	tools, err := s.Toolset.Tools(ctx)
	if err != nil {
		return nil, err
	}
	wrapped := make([]tool.Tool, len(tools))
	for i, t := range tools {
		if fn, ok := t.(functionTool); ok {
			wrapped[i] = imageTool{functionTool: fn}
		} else {
			wrapped[i] = t
		}
	}
	return wrapped, nil
}

type imageTool struct {
	functionTool
}

// ProcessRequest declares the inner tool, then registers the wrapper in its place.
func (t imageTool) ProcessRequest(ctx adkagent.Context, req *model.LLMRequest) error {
	if err := t.functionTool.ProcessRequest(ctx, req); err != nil {
		return err
	}
	if _, ok := req.Tools[t.Name()]; ok {
		req.Tools[t.Name()] = t
	}
	return nil
}

func (t imageTool) Run(ctx adkagent.Context, args any) (map[string]any, error) {
	store := toolImagesFrom(ctx)
	if store == nil {
		return t.functionTool.Run(ctx, args)
	}
	call := ToolCallKey{InvocationID: ctx.InvocationID(), CallID: ctx.FunctionCallID()}
	if call.InvocationID == "" || call.CallID == "" {
		return t.functionTool.Run(ctx, args)
	}
	sink := &imageSink{store: store}
	result, err := t.functionTool.Run(valuesContext{Context: ctx, values: context.WithValue(ctx, imageSinkKey{}, sink)}, args)
	if err != nil || len(sink.images) == 0 {
		return result, err
	}
	if result == nil {
		result = map[string]any{}
	}
	StashToolImages(ctx, call, sink.images)
	result[kagenta2a.ToolResultImagesKey] = fmt.Sprintf("%d image(s) returned for display", len(sink.images))
	return result, nil
}

// ToolImagePlugin attaches captured images while the original call IDs are
// still present. ADK can strip generated IDs when preparing model requests.
func ToolImagePlugin() (*plugin.Plugin, error) {
	return plugin.New(plugin.Config{Name: "kagent_tool_images", OnEventCallback: attachToolImages})
}

func attachToolImages(ctx adkagent.InvocationContext, event *session.Event) (*session.Event, error) {
	if event.Partial || event.Content == nil {
		return nil, nil
	}
	for _, p := range event.Content.Parts {
		if p == nil || p.FunctionResponse == nil {
			continue
		}
		fr := p.FunctionResponse
		call := ToolCallKey{InvocationID: event.InvocationID, CallID: fr.ID}
		for _, image := range TakeToolImages(ctx, call) {
			data, err := base64.StdEncoding.DecodeString(image.Data)
			if err != nil {
				return nil, fmt.Errorf("decode MCP tool image: %w", err)
			}
			fr.Parts = append(fr.Parts, genai.NewFunctionResponsePartFromBytes(data, strings.ToLower(image.MIMEType)))
		}
	}
	return nil, nil
}

// SplitToolImages separates MCP images from a copy of a function response.
// The session keeps the original parts for subsequent turns.
func SplitToolImages(fr *genai.FunctionResponse) (*genai.FunctionResponse, []*genai.FunctionResponseBlob) {
	if fr == nil || len(fr.Parts) == 0 {
		return fr, nil
	}
	if _, ok := fr.Response[kagenta2a.ToolResultImagesKey]; !ok {
		return fr, nil
	}
	var images []*genai.FunctionResponseBlob
	clean := *fr
	clean.Parts = nil
	for _, part := range fr.Parts {
		if part != nil && part.InlineData != nil && isRenderableImage(part.InlineData.MIMEType) {
			images = append(images, part.InlineData)
		} else {
			clean.Parts = append(clean.Parts, part)
		}
	}
	return &clean, images
}

// AddToolImages gives adapters without native tool images a user message
// immediately after each complete response batch, including historical batches.
func AddToolImages(_ adkagent.Context, req *model.LLMRequest) (*model.LLMResponse, error) {
	contents := make([]*genai.Content, 0, len(req.Contents))
	for _, c := range req.Contents {
		index := len(contents)
		contents = append(contents, c)
		if c == nil {
			continue
		}
		var batch *genai.Content
		for j, p := range c.Parts {
			if p == nil {
				continue
			}
			fr, images := SplitToolImages(p.FunctionResponse)
			if len(images) == 0 {
				continue
			}
			if batch == nil {
				copyContent := *c
				copyContent.Parts = slices.Clone(c.Parts)
				batch = &copyContent
				contents[index] = batch
			}
			part := *p
			part.FunctionResponse = fr
			batch.Parts[j] = &part
			label := fmt.Sprintf("Images from MCP tool %q", fr.Name)
			if fr.ID != "" {
				label += fmt.Sprintf(" (call %q)", fr.ID)
			}
			parts := []*genai.Part{genai.NewPartFromText(label + ":")}
			for _, image := range images {
				parts = append(parts, genai.NewPartFromBytes(image.Data, image.MIMEType))
			}
			contents = append(contents, genai.NewContentFromParts(parts, genai.RoleUser))
		}
	}
	req.Contents = contents
	return nil, nil
}
