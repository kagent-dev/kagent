package a2a

import (
	"time"

	a2atype "github.com/a2aproject/a2a-go/v2/a2a"
)

const (
	MetadataPrefix              = "kagent.dev/a2a/"
	TimelinePositionMetadataKey = MetadataPrefix + "timeline-position"
	TaskCreatedAtMetadataKey    = MetadataPrefix + "task-created-at"
	// MessageCreatedAtMetadataKey records when the control plane archived a history message.
	MessageCreatedAtMetadataKey = MetadataPrefix + "message-created-at"
	PartTypeMetadataKey         = MetadataPrefix + "part-type"
	UsageMetadataKey            = MetadataPrefix + "usage"
	// ThoughtMetadataKey marks a text part that summarizes the model's reasoning, not its answer.
	ThoughtMetadataKey = MetadataPrefix + "thought"
)

// IsThought reports whether a part summarizes the model's reasoning rather than answering.
func IsThought(part *a2atype.Part) bool {
	if part == nil {
		return false
	}
	thought, _ := part.Metadata[ThoughtMetadataKey].(bool)
	return thought
}

// SetTimelinePosition records the temporary task-timeline ordering key.
func SetTimelinePosition(carrier a2atype.MetadataCarrier, position time.Time) {
	carrier.SetMeta(TimelinePositionMetadataKey, position.UTC().Format(time.RFC3339Nano))
}

// TimelinePosition reads the temporary task-timeline ordering key.
func TimelinePosition(carrier a2atype.MetadataCarrier) (time.Time, bool) {
	if carrier == nil {
		return time.Time{}, false
	}
	value, ok := carrier.Meta()[TimelinePositionMetadataKey].(string)
	if !ok {
		return time.Time{}, false
	}
	position, err := time.Parse(time.RFC3339Nano, value)
	return position, err == nil
}

// SetTaskCreatedAt records the durable creation time used by task projections.
func SetTaskCreatedAt(task *a2atype.Task, createdAt time.Time) {
	if task != nil {
		task.SetMeta(TaskCreatedAtMetadataKey, createdAt.UTC().Format(time.RFC3339Nano))
	}
}

// TaskCreatedAt reads the durable task creation time.
func TaskCreatedAt(task *a2atype.Task) (time.Time, bool) {
	if task == nil {
		return time.Time{}, false
	}
	value, ok := task.Metadata[TaskCreatedAtMetadataKey].(string)
	if !ok {
		return time.Time{}, false
	}
	createdAt, err := time.Parse(time.RFC3339Nano, value)
	return createdAt, err == nil
}

// SetMessageCreatedAt records when the control plane archived a history message.
func SetMessageCreatedAt(message *a2atype.Message, createdAt time.Time) {
	if message != nil {
		message.SetMeta(MessageCreatedAtMetadataKey, createdAt.UTC().Format(time.RFC3339Nano))
	}
}

// MessageCreatedAt reads when the control plane archived a history message.
func MessageCreatedAt(message *a2atype.Message) (time.Time, bool) {
	if message == nil {
		return time.Time{}, false
	}
	value, ok := message.Metadata[MessageCreatedAtMetadataKey].(string)
	if !ok {
		return time.Time{}, false
	}
	createdAt, err := time.Parse(time.RFC3339Nano, value)
	return createdAt, err == nil
}

// SanitizeCallerRequest removes private state and metadata owned by the gateway.
func SanitizeCallerRequest(req *a2atype.SendMessageRequest) {
	if req == nil || req.Message == nil {
		return
	}
	clearGatewayMetadata(req.Metadata)
	clearGatewayMessageMetadata(req.Message)
}

func clearGatewayMessageMetadata(message *a2atype.Message) {
	if message == nil {
		return
	}
	clearGatewayMetadata(message.Metadata)
	for _, part := range message.Parts {
		if part != nil {
			clearGatewayMetadata(part.Metadata)
		}
	}
}

func clearGatewayMetadata(metadata map[string]any) {
	delete(metadata, TimelinePositionMetadataKey)
	delete(metadata, TaskCreatedAtMetadataKey)
	delete(metadata, MessageCreatedAtMetadataKey)
}
