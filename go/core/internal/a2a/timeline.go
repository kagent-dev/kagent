package a2a

import (
	"slices"
	"time"

	a2atype "github.com/a2aproject/a2a-go/v2/a2a"

	apia2a "github.com/kagent-dev/kagent/go/api/a2a"
)

// TaskEntry is one message or one artifact of a task: exactly one is set.
type TaskEntry struct {
	Message  *a2atype.Message
	Artifact *a2atype.Artifact
}

func (e TaskEntry) Parts() a2atype.ContentParts {
	if e.Artifact != nil {
		return e.Artifact.Parts
	}
	return e.Message.Parts
}

func (e TaskEntry) Meta() a2atype.MetadataCarrier {
	if e.Artifact != nil {
		return e.Artifact
	}
	return e.Message
}

// TaskTimeline is a task's messages and artifacts in timeline order. Runtimes
// record tool activity as artifacts and the gateway answers artifacts apart
// from the history, so only the timeline position interleaves them. When an
// entry has none, the messages come first, then the artifacts.
func TaskTimeline(task *a2atype.Task) []TaskEntry {
	messages := taskMessages(task)
	entries := make([]TaskEntry, 0, len(messages)+len(task.Artifacts))
	for _, message := range messages {
		if message != nil {
			entries = append(entries, TaskEntry{Message: message})
		}
	}
	for _, artifact := range task.Artifacts {
		if artifact != nil {
			entries = append(entries, TaskEntry{Artifact: artifact})
		}
	}
	positions := make([]time.Time, len(entries))
	for i, e := range entries {
		position, ok := apia2a.TimelinePosition(e.Meta())
		if !ok {
			return entries
		}
		positions[i] = position
	}
	order := make([]int, len(entries))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int { return positions[a].Compare(positions[b]) })
	sorted := make([]TaskEntry, len(entries))
	for i, at := range order {
		sorted[i] = entries[at]
	}
	return sorted
}

// taskMessages is a task's history and, unless the history already holds it,
// its status message.
func taskMessages(task *a2atype.Task) []*a2atype.Message {
	status := task.Status.Message
	if status == nil {
		return task.History
	}
	for _, message := range task.History {
		if message == status || (message != nil && status.ID != "" && message.ID == status.ID) {
			return task.History
		}
	}
	return append(slices.Clone(task.History), status)
}
