package a2a

import (
	"context"
	"strings"

	a2atype "github.com/a2aproject/a2a-go/v2/a2a"
	"google.golang.org/adk/v2/server/adka2a/v2"
	adksession "google.golang.org/adk/v2/session"
	"google.golang.org/genai"

	"github.com/kagent-dev/kagent/go/adk/pkg/fileextract"
	"github.com/kagent-dev/kagent/go/adk/pkg/mcp"
	kagenta2a "github.com/kagent-dev/kagent/go/api/a2a"
)

// isEmptyDataPart returns true if the part is a DataPart with nil or empty Data.
// The ADK processor emits such parts as cleanup signals for streaming partial
// artifacts and as a fallback for unrecognized GenAI part types.
func isEmptyDataPart(part *a2atype.Part) bool {
	dp := asDataPart(part)
	return dp != nil && len(dp) == 0
}

// a2aPartConverter converts inbound A2A parts to GenAI parts.
func a2aPartConverter(_ context.Context, _ a2atype.Event, part *a2atype.Part) (*genai.Part, error) {
	dp := asDataPart(part)
	if dp == nil {
		// Text and file parts: delegate to ADK default.
		converted, err := adka2a.ToGenAIPart(part)
		if err != nil {
			return nil, err
		}
		keepFileName(converted)
		return converted, nil
	}

	// DataPart using kagent's public metadata contract: convert explicitly.
	if part != nil && part.Metadata != nil {
		if _, has := part.Metadata[kagenta2a.PartTypeMetadataKey]; has {
			return convertDataPartToGenAI(dp, part.Metadata, kagenta2a.PartTypeMetadataKey)
		}
	}

	// DataPart with no recognised type metadata (e.g. {decision_type: "approve"}).
	// Drop it — returning nil excludes it from the GenAI content, matching Python.
	return nil, nil
}

// keepFileName copies a non-image file's name into PartMetadata, which survives ADK blanking DisplayName.
// Vertex rejects PartMetadata, but Gemini never gets these parts: the file wrapper turns them into text.
func keepFileName(p *genai.Part) {
	if p == nil || p.InlineData == nil || p.InlineData.DisplayName == "" || strings.HasPrefix(p.InlineData.MIMEType, "image/") {
		return
	}
	if p.PartMetadata == nil {
		p.PartMetadata = map[string]any{}
	}
	p.PartMetadata[fileextract.FilenameMetadataKey] = p.InlineData.DisplayName
}

// genAIPartConverter lets the upstream executor own artifact construction
// while preserving kagent's part filtering and long-running-tool metadata.
func genAIPartConverter(ctx context.Context, event *adksession.Event, part *genai.Part) (*a2atype.Part, error) {
	// Omit thoughts with no visible text (for example signature-only thinking
	// or redacted_thinking blocks) so opaque signatures and encrypted blobs
	// do not fall through into an A2A DataPart sent to clients.
	if part != nil && part.Thought && part.Text == "" {
		return nil, nil
	}
	converted, err := adka2a.ToA2APart(part, event.LongRunningToolIDs)
	if err != nil {
		return nil, err
	}
	if isEmptyDataPart(converted) {
		return nil, nil
	}
	if part.FunctionResponse != nil {
		addToolImages(ctx, converted, mcp.ToolCallKey{InvocationID: event.InvocationID, CallID: part.FunctionResponse.ID})
	}
	return converted, nil
}

// addToolImages replaces the session's image note with the call's images.
func addToolImages(ctx context.Context, converted *a2atype.Part, call mcp.ToolCallKey) {
	images := mcp.TakeToolImages(ctx, call)
	response, ok := asDataPart(converted)[PartKeyResponse].(map[string]any)
	if len(images) == 0 || !ok {
		return
	}
	list := make([]any, len(images))
	for i, image := range images {
		list[i] = map[string]any{"mimeType": image.MIMEType, "data": image.Data}
	}
	response[kagenta2a.ToolResultImagesKey] = list
}

// storedToolImageBytes returns the bytes the task's stored images count toward its cap.
func storedToolImageBytes(task *a2atype.Task) int {
	if task == nil {
		return 0
	}
	var parts []*a2atype.Part
	if task.Status.Message != nil {
		parts = append(parts, task.Status.Message.Parts...)
	}
	for _, artifact := range task.Artifacts {
		parts = append(parts, artifact.Parts...)
	}
	for _, message := range task.History {
		parts = append(parts, message.Parts...)
	}
	total := 0
	for _, part := range parts {
		response, _ := asDataPart(part)[PartKeyResponse].(map[string]any)
		images, _ := response[kagenta2a.ToolResultImagesKey].([]any)
		for _, image := range images {
			if image, ok := image.(map[string]any); ok {
				data, _ := image["data"].(string)
				total += mcp.ToolImageCost(data)
			}
		}
	}
	return total
}

// convertDataPartToGenAI converts a typed DataPart back to GenAI.
func convertDataPartToGenAI(data map[string]any, metadata map[string]any, typeKey string) (*genai.Part, error) {
	if data == nil {
		return nil, nil
	}
	partType, _ := metadata[typeKey].(string)
	switch partType {
	case A2ADataPartMetadataTypeFunctionCall:
		name, _ := data[PartKeyName].(string)
		funcArgs, _ := data[PartKeyArgs].(map[string]any)
		if name != "" {
			genaiPart := genai.NewPartFromFunctionCall(name, funcArgs)
			if id, ok := data[PartKeyID].(string); ok && id != "" {
				genaiPart.FunctionCall.ID = id
			}
			return genaiPart, nil
		}
	case A2ADataPartMetadataTypeFunctionResponse:
		name, _ := data[PartKeyName].(string)
		response, _ := data[PartKeyResponse].(map[string]any)
		if name != "" {
			genaiPart := genai.NewPartFromFunctionResponse(name, response)
			if id, ok := data[PartKeyID].(string); ok && id != "" {
				genaiPart.FunctionResponse.ID = id
			}
			return genaiPart, nil
		}
	}
	return adka2a.ToGenAIPart(a2atype.NewDataPart(data))
}
