package telemetry

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/agent/llmagent"
	"google.golang.org/adk/v2/runner"
	adksession "google.golang.org/adk/v2/session"
	"google.golang.org/adk/v2/session/compaction"
	"google.golang.org/adk/v2/tool"
	"google.golang.org/adk/v2/tool/functiontool"
	"google.golang.org/adk/v2/tool/toolconfirmation"
	"google.golang.org/genai"

	"github.com/kagent-dev/kagent/go/adk/pkg/session"
	"github.com/kagent-dev/kagent/go/pkg/tracing"
)

func TestADKConversationIDOnLocalSessionStore(t *testing.T) {
	t.Run("Given the local session store, when a turn pauses for approval, resumes and compacts, assert that every span reports the public context ID", func(t *testing.T) {
		if rerunInFreshProcess(t) {
			return
		}
		const contextID = "public-context"
		collector := initWithCollector(t, false)
		add, err := functiontool.New(functiontool.Config{Name: "add", Description: "Adds two numbers.", RequireConfirmation: true},
			func(_ agent.Context, args addArgs) (map[string]int, error) {
				return map[string]int{"sum": args.A + args.B}, nil
			})
		require.NoError(t, err)
		root, err := llmagent.New(llmagent.Config{Name: "capture_test", Model: toolModel{}, Tools: []tool.Tool{add}})
		require.NoError(t, err)
		store, err := session.NewLocalSessionService("sqlite:///" + filepath.Join(t.TempDir(), "sessions.db"))
		require.NoError(t, err)
		run, err := runner.New(runner.Config{
			AppName: "app", Agent: root, SessionService: store,
			Compaction: &compaction.Config{CompactionInterval: 1, Summarizer: fixedSummarizer{}},
		})
		require.NoError(t, err)

		ctx := WithRequestAttributes(t.Context(), attribute.String(tracing.AttributeConversationID, contextID))
		_, err = store.Create(ctx, &adksession.CreateRequest{AppName: "app", UserID: "user", SessionID: contextID})
		require.NoError(t, err)

		var confirmationID string
		for event, err := range run.Run(ctx, "user", contextID, genai.NewContentFromText("What is 2+2?", genai.RoleUser), agent.RunConfig{}) {
			require.NoError(t, err)
			for _, call := range event.Content.Parts {
				if call.FunctionCall != nil && call.FunctionCall.Name == toolconfirmation.FunctionCallName {
					confirmationID = call.FunctionCall.ID
				}
			}
		}
		require.NotEmpty(t, confirmationID, "the turn must pause for approval")

		approval := &genai.Content{Role: genai.RoleUser, Parts: []*genai.Part{{FunctionResponse: &genai.FunctionResponse{
			ID: confirmationID, Name: toolconfirmation.FunctionCallName, Response: map[string]any{"confirmed": true},
		}}}}
		for _, err := range run.Run(ctx, "user", contextID, approval, agent.RunConfig{}) {
			require.NoError(t, err)
		}
		require.NoError(t, collector.providers.ForceFlush(t.Context()))
		collector.mu.Lock()
		defer collector.mu.Unlock()

		var roots, compactions []*tracepb.Span
		for _, span := range collector.spans {
			if len(span.ParentSpanId) == 0 && span.Name == "invoke_workflow capture_test" {
				roots = append(roots, span)
			}
			if span.Name == "compact_events sliding_window" {
				compactions = append(compactions, span)
			}
			if value := spanAttribute(span, tracing.AttributeConversationID); value != nil {
				require.Equal(t, contextID, value.GetStringValue(), "span %s", span.Name)
			}
		}
		require.Len(t, roots, 2, "the paused and the resumed segment each have a root span")
		for _, root := range roots {
			require.Equal(t, contextID, spanAttribute(root, tracing.AttributeConversationID).GetStringValue())
		}
		require.NotEmpty(t, compactions, "compaction must run so its spans are checked too")
	})
}

type fixedSummarizer struct{}

func (fixedSummarizer) SummarizeEvents(context.Context, []*adksession.Event) (compaction.SummarizeResult, error) {
	return compaction.SummarizeResult{Content: genai.NewContentFromText("summary", genai.RoleModel)}, nil
}
