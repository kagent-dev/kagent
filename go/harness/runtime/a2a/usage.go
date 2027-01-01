package a2a

import (
	"cmp"
	"slices"
	"strings"

	a2atype "github.com/a2aproject/a2a-go/v2/a2a"

	apia2a "github.com/kagent-dev/kagent/go/api/a2a"
	"github.com/kagent-dev/kagent/go/harness/runtime"
)

// callTokenCounts maps one model call onto the provider-neutral tally. Both
// drivers report InputTokens including cache reads and writes and OutputTokens
// including reasoning, while TokenCounts keeps reasoning out of OutputTokens.
func callTokenCounts(event runtime.ModelCall) apia2a.TokenCounts {
	reasoning := min(event.ReasoningOutputTokens, event.OutputTokens)
	return apia2a.TokenCounts{
		InputTokens:       event.InputTokens,
		OutputTokens:      event.OutputTokens - reasoning,
		ReasoningTokens:   reasoning,
		CachedInputTokens: event.CacheReadTokens,
		TotalTokens:       event.InputTokens + event.OutputTokens,
	}
}

// addUsage counts every model call of the segment, including subagent calls
// and the leftover tokens a driver reports as UsageOnly, so the task total
// matches the token metrics.
func (s *executionSink) addUsage(event runtime.ModelCall) {
	counts := callTokenCounts(event)
	if counts.IsZero() {
		return
	}
	s.usage.TokenCounts = s.usage.Add(counts)
	if model := cmp.Or(event.ResponseModel, event.RequestModel); model != "" {
		s.addModelUsage(model, counts)
	}
}

func (s *executionSink) addModelUsage(model string, counts apia2a.TokenCounts) {
	for i := range s.usage.Models {
		if s.usage.Models[i].Model == model {
			s.usage.Models[i].TokenCounts = s.usage.Models[i].Add(counts)
			return
		}
	}
	s.usage.Models = append(s.usage.Models, apia2a.ModelUsage{Model: model, TokenCounts: counts})
}

// seedUsage starts from the usage already persisted on the task, so a task
// resumed after input-required reports its lifetime total rather than the
// last segment only.
func (s *executionSink) seedUsage(task *a2atype.Task) {
	if task == nil {
		return
	}
	prior, ok := apia2a.UsageFromMetadata(task.Metadata)
	if !ok {
		return
	}
	s.usage.TokenCounts = s.usage.Add(prior.TokenCounts)
	for _, model := range prior.Models {
		if model.Model != "" {
			s.addModelUsage(model.Model, model.TokenCounts)
		}
	}
}

// withUsage attaches the task usage to a status update that ends a segment.
func (s *executionSink) withUsage(event *a2atype.TaskStatusUpdateEvent) *a2atype.TaskStatusUpdateEvent {
	if s == nil || event == nil || s.usage.IsZero() {
		return event
	}
	usage := s.usage
	usage.Models = slices.Clone(usage.Models)
	slices.SortFunc(usage.Models, func(a, b apia2a.ModelUsage) int { return strings.Compare(a.Model, b.Model) })
	if event.Metadata == nil {
		event.Metadata = map[string]any{}
	}
	// Encoding a struct of integers cannot fail.
	_ = apia2a.AttachUsage(event.Metadata, usage)
	return event
}
