package a2a

import (
	"testing"
	"time"

	a2atype "github.com/a2aproject/a2a-go/v2/a2a"
)

func TestSanitizeCallerRequest(t *testing.T) {
	part := NewToolResultPart("call-1", "lookup", map[string]any{"result": "ok"})
	part.SetMeta(outputSchemaSHA256MetadataKey, "caller-controlled")
	message := a2atype.NewMessage(a2atype.MessageRoleUser, part)
	message.Metadata = map[string]any{
		HITLExtensionURI:            map[string]any{"type": HITLTypeToolApprovalResponse},
		TimelinePositionMetadataKey: "caller-controlled",
		MessageCreatedAtMetadataKey: "2000-01-01T00:00:00Z",
		"application.example/value": "preserved",
	}
	req := &a2atype.SendMessageRequest{Message: message, Metadata: map[string]any{
		TaskCreatedAtMetadataKey: "caller-controlled",
		"application.example/id": "preserved",
	}}

	SanitizeCallerRequest(req)

	if _, ok := message.Metadata[HITLExtensionURI]; !ok {
		t.Fatal("HITL metadata was removed")
	}
	for _, key := range []string{TimelinePositionMetadataKey, MessageCreatedAtMetadataKey} {
		if _, ok := message.Metadata[key]; ok {
			t.Fatalf("gateway-owned metadata %s remains: %#v", key, message.Metadata)
		}
	}
	if message.Metadata["application.example/value"] != "preserved" {
		t.Fatalf("application message metadata was removed: %#v", message.Metadata)
	}
	if req.Metadata["application.example/id"] != "preserved" {
		t.Fatalf("application metadata was removed: %#v", req.Metadata)
	}
	if part.Metadata[PartTypeMetadataKey] != string(ToolResultKind) {
		t.Fatalf("public part type was removed: %#v", part.Metadata)
	}
	if _, ok := part.Metadata[outputSchemaSHA256MetadataKey]; !ok {
		t.Fatalf("non-gateway metadata was removed: %#v", part.Metadata)
	}
}

func TestTimelineAndTaskCreatedAt(t *testing.T) {
	position := time.Date(2026, 9, 22, 12, 0, 0, 123, time.FixedZone("test", -4*60*60))
	message := a2atype.NewMessage(a2atype.MessageRoleAgent)
	SetTimelinePosition(message, position)
	gotPosition, ok := TimelinePosition(message)
	if !ok || !gotPosition.Equal(position) {
		t.Fatalf("timeline position = %v, %v", gotPosition, ok)
	}

	task := &a2atype.Task{}
	SetTaskCreatedAt(task, position)
	gotCreatedAt, ok := TaskCreatedAt(task)
	if !ok || !gotCreatedAt.Equal(position) {
		t.Fatalf("task creation time = %v, %v", gotCreatedAt, ok)
	}
}

func TestMessageCreatedAt(t *testing.T) {
	t.Run("Given a history message, when its archive time is recorded, assert that clients read it as UTC RFC 3339", func(t *testing.T) {
		archived := time.Date(2026, 9, 22, 12, 0, 0, 123, time.FixedZone("test", -4*60*60))
		message := a2atype.NewMessage(a2atype.MessageRoleUser)

		SetMessageCreatedAt(message, archived)

		if got := message.Metadata[MessageCreatedAtMetadataKey]; got != "2026-09-22T16:00:00.000000123Z" {
			t.Fatalf("message creation metadata = %#v", got)
		}
		got, ok := MessageCreatedAt(message)
		if !ok || !got.Equal(archived) {
			t.Fatalf("message creation time = %v, %v", got, ok)
		}
	})

	scenarios := []struct {
		name    string
		message *a2atype.Message
	}{
		{"no message", nil},
		{"a message without the key", a2atype.NewMessage(a2atype.MessageRoleAgent)},
		{"a malformed time", &a2atype.Message{Metadata: map[string]any{MessageCreatedAtMetadataKey: "yesterday"}}},
		{"a non-string time", &a2atype.Message{Metadata: map[string]any{MessageCreatedAtMetadataKey: 1767225600}}},
	}
	for _, scenario := range scenarios {
		t.Run("Given "+scenario.name+", when its archive time is read, assert that no time is reported", func(t *testing.T) {
			if got, ok := MessageCreatedAt(scenario.message); ok {
				t.Fatalf("message creation time = %v, want none", got)
			}
		})
	}
}
