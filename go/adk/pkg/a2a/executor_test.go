package a2a

import (
	"context"
	"iter"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	a2atype "github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2asrv"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	adkagent "google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/model"
	"google.golang.org/adk/v2/runner"
	adksession "google.golang.org/adk/v2/session"
	"google.golang.org/adk/v2/tool/toolconfirmation"
	"google.golang.org/genai"

	"github.com/kagent-dev/kagent/go/adk/pkg/auth"
	apia2a "github.com/kagent-dev/kagent/go/api/a2a"
	configv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/config/v1"
)

func TestUserIDCallInterceptorPropagatesUserID(t *testing.T) {
	_, callCtx := a2asrv.NewCallContext(t.Context(), a2asrv.NewServiceParams(map[string][]string{"x-user-id": {"alice"}}))
	ctx, _, err := UserIDCallInterceptor().Before(t.Context(), callCtx, nil)
	if err != nil || auth.UserIDFromContext(ctx) != "alice" || callCtx.User.Name != "alice" {
		t.Fatalf("user ID = %q, authenticated user = %#v, error = %v", auth.UserIDFromContext(ctx), callCtx.User, err)
	}
}

type recordingExecutor struct {
	message       *a2atype.Message
	userID        string
	cleanupCalled bool
	events        []a2atype.Event
	onExecute     func(context.Context)
	// span, when set, is a span the turn emits, the way ADK does.
	span string
}

func (e *recordingExecutor) Execute(ctx context.Context, reqCtx *a2asrv.ExecutorContext) iter.Seq2[a2atype.Event, error] {
	return func(yield func(a2atype.Event, error) bool) {
		e.message = reqCtx.Message
		e.userID = auth.UserIDFromContext(ctx)
		if e.onExecute != nil {
			e.onExecute(ctx)
		}
		if e.span != "" {
			_, span := otel.Tracer("adk-test").Start(ctx, e.span)
			span.End()
		}
		if e.events != nil {
			for _, event := range e.events {
				if !yield(event, nil) {
					return
				}
			}
			return
		}
		yield(a2atype.NewStatusUpdateEvent(reqCtx, a2atype.TaskStateWorking, nil), nil)
	}
}

func TestKAgentExecutorOnlyPropagatesCallerIdentity(t *testing.T) {
	for _, caller := range []string{"", "alice"} {
		t.Run(caller, func(t *testing.T) {
			ctx, callCtx := a2asrv.NewCallContext(auth.WithUserID(t.Context(), "stale-caller"), nil)
			if caller != "" {
				callCtx.User = a2asrv.NewAuthenticatedUser(caller, nil)
			}
			builtin := &recordingExecutor{}
			executor := &KAgentExecutor{builtin: builtin, logger: slog.New(slog.DiscardHandler)}
			request := &a2asrv.ExecutorContext{
				ContextID: "context-1", TaskID: "task-1",
				Message: a2atype.NewMessage(a2atype.MessageRoleUser, a2atype.NewTextPart("hello")),
			}
			for _, err := range executor.Execute(ctx, request) {
				if err != nil {
					t.Fatal(err)
				}
			}
			if builtin.userID != caller {
				t.Fatalf("propagated user ID = %q, want %q", builtin.userID, caller)
			}
		})
	}
}

func (e *recordingExecutor) Cancel(_ context.Context, reqCtx *a2asrv.ExecutorContext) iter.Seq2[a2atype.Event, error] {
	return func(yield func(a2atype.Event, error) bool) {
		yield(a2atype.NewStatusUpdateEvent(reqCtx, a2atype.TaskStateCanceled, nil), nil)
	}
}

func (e *recordingExecutor) Cleanup(context.Context, *a2asrv.ExecutorContext, a2atype.SendMessageResult, error) {
	e.cleanupCalled = true
}

func TestKAgentExecutor_TransformsHITLDecisionBeforeDelegating(t *testing.T) {
	const appName = "test-app"
	decision := hitlDecisionMessage(&apia2a.ToolApprovalResponse{
		Type:      HITLTypeToolApprovalResponse,
		Approvals: []apia2a.ToolApproval{{ID: "confirm-1", Approved: true}},
	})
	storedTask := &a2atype.Task{
		ID:        "task-1",
		ContextID: "ctx-1",
		Status: a2atype.TaskStatus{
			State: a2atype.TaskStateInputRequired,
			Message: AttachHitlExtension(a2atype.NewMessage(a2atype.MessageRoleAgent, a2atype.NewTextPart("Approval required")), &apia2a.ToolApprovalRequest{
				Type: HITLTypeToolApprovalRequest,
				Tools: []apia2a.HITLTool{{
					ID: "confirm-1", CallID: "call-1", Name: "delete_file",
					Args: map[string]any{"path": "/tmp/x"},
				}},
			}),
		},
		History: []*a2atype.Message{decision},
	}
	reqCtx := &a2asrv.ExecutorContext{
		TaskID:     "task-1",
		ContextID:  "ctx-1",
		Message:    decision,
		StoredTask: storedTask,
	}
	builtin := &recordingExecutor{}
	executor := &KAgentExecutor{builtin: builtin, appName: appName, logger: slog.New(slog.DiscardHandler)}

	ctx, callCtx := a2asrv.NewCallContext(context.Background(), a2asrv.NewServiceParams(map[string][]string{
		a2atype.SvcParamExtensions: {HITLExtensionURI},
	}))
	if _, _, err := HITLActivationInterceptor().Before(ctx, callCtx, &a2asrv.Request{}); err != nil {
		t.Fatalf("activate HITL: %v", err)
	}

	var events []a2atype.Event
	for event, err := range executor.Execute(ctx, reqCtx) {
		if err != nil {
			t.Fatalf("Execute() error = %v", err)
		}
		events = append(events, event)
	}

	if len(events) != 2 {
		t.Fatalf("Execute() emitted %d events, want decision acknowledgement and delegated event", len(events))
	}
	decisionAck, ok := events[0].(*a2atype.TaskStatusUpdateEvent)
	if !ok || decisionAck.Status.State != a2atype.TaskStateWorking || decisionAck.Status.Message != decision {
		t.Fatalf("first event = %#v, want original decision acknowledgement", events[0])
	}
	working, ok := events[1].(*a2atype.TaskStatusUpdateEvent)
	if !ok || working.Status.State != a2atype.TaskStateWorking || working.Status.Message != nil {
		t.Fatalf("delegated event = %#v, want content-free working status", events[1])
	}
	if len(storedTask.History) != 0 {
		t.Fatalf("stored task history len = %d, want pre-appended decision removed", len(storedTask.History))
	}
	if builtin.message == nil || len(builtin.message.Parts) != 1 {
		t.Fatalf("delegated message = %#v, want one FunctionResponse", builtin.message)
	}
	part := builtin.message.Parts[0]
	if got := part.Metadata[apia2a.PartTypeMetadataKey]; got != A2ADataPartMetadataTypeFunctionResponse {
		t.Fatalf("delegated part type = %#v, want function_response", got)
	}
	if got := asDataPart(part)[PartKeyID]; got != "confirm-1" {
		t.Fatalf("delegated FunctionResponse id = %#v, want confirm-1", got)
	}
}

func TestKAgentExecutor_ForwardsCleanup(t *testing.T) {
	builtin := &recordingExecutor{}
	executor := &KAgentExecutor{builtin: builtin}
	executor.Cleanup(context.Background(), &a2asrv.ExecutorContext{}, nil, nil)
	if !builtin.cleanupCalled {
		t.Fatal("Cleanup() was not forwarded to the upstream executor")
	}
}

func TestKAgentExecutor_TranslatesADKPauseAtA2ABoundary(t *testing.T) {
	reqCtx := &a2asrv.ExecutorContext{
		TaskID: "task-1", ContextID: "ctx-1",
		Message: a2atype.NewMessage(a2atype.MessageRoleUser, a2atype.NewTextPart("delete it")),
	}
	internalMessage := a2atype.NewMessage(a2atype.MessageRoleAgent,
		confirmationPart("confirm-1", "delete_file", "call-1", map[string]any{"path": "/tmp/x"}, nil))
	builtin := &recordingExecutor{events: []a2atype.Event{
		a2atype.NewStatusUpdateEvent(reqCtx, a2atype.TaskStateInputRequired, internalMessage),
	}}
	executor := &KAgentExecutor{builtin: builtin, logger: slog.New(slog.DiscardHandler)}

	ctx, callCtx := a2asrv.NewCallContext(context.Background(), a2asrv.NewServiceParams(map[string][]string{
		a2atype.SvcParamExtensions: {HITLExtensionURI},
	}))
	if _, _, err := HITLActivationInterceptor().Before(ctx, callCtx, &a2asrv.Request{}); err != nil {
		t.Fatalf("activate HITL: %v", err)
	}

	var got *a2atype.TaskStatusUpdateEvent
	for event, err := range executor.Execute(ctx, reqCtx) {
		if err != nil {
			t.Fatalf("Execute() error = %v", err)
		}
		got, _ = event.(*a2atype.TaskStatusUpdateEvent)
	}
	if got == nil || got.Status.State != a2atype.TaskStateInputRequired {
		t.Fatalf("status update = %#v", got)
	}
	payload := GetToolApprovalRequest(got.Status.Message)
	if payload == nil {
		t.Fatalf("HITL payload missing on status message")
	}
	if len(got.Status.Message.Parts) != 1 || got.Status.Message.Parts[0].Text() == "" {
		t.Fatalf("public pause leaked non-text parts: %#v", got.Status.Message.Parts)
	}
}

func TestKAgentExecutor_StampsStructuredOutputFailureMessage(t *testing.T) {
	reqCtx := &a2asrv.ExecutorContext{
		TaskID: "task-1", ContextID: "ctx-1",
		Message: a2atype.NewMessage(a2atype.MessageRoleUser, a2atype.NewTextPart("answer")),
	}
	timestamp := time.Date(2026, time.September, 23, 12, 34, 56, 789, time.UTC)
	completed := a2atype.NewStatusUpdateEvent(reqCtx, a2atype.TaskStateCompleted, nil)
	completed.Status.Timestamp = &timestamp
	builtin := &recordingExecutor{events: []a2atype.Event{completed}}
	executor := &KAgentExecutor{
		builtin:                 builtin,
		logger:                  slog.New(slog.DiscardHandler),
		structuredOutputEnabled: true,
	}

	var got *a2atype.TaskStatusUpdateEvent
	for event, err := range executor.Execute(context.Background(), reqCtx) {
		if err != nil {
			t.Fatalf("Execute() error = %v", err)
		}
		got, _ = event.(*a2atype.TaskStatusUpdateEvent)
	}

	if got == nil || got.Status.State != a2atype.TaskStateFailed || got.Status.Message == nil {
		t.Fatalf("status update = %#v, want failed status with validation message", got)
	}
	position, ok := apia2a.TimelinePosition(got.Status.Message)
	if !ok || !position.Equal(timestamp) {
		t.Fatalf("timeline position = %v, %v; want %v", position, ok, timestamp)
	}
}

func TestKAgentExecutor_PreservesContentBearingLastChunk(t *testing.T) {
	reqCtx := &a2asrv.ExecutorContext{TaskID: "task-1", ContextID: "ctx-1"}
	reqCtx.Message = a2atype.NewMessage(a2atype.MessageRoleUser, a2atype.NewTextPart("hi"))
	final := a2atype.NewArtifactEvent(reqCtx, a2atype.NewTextPart("hello"))
	final.LastChunk = true
	builtin := &recordingExecutor{events: []a2atype.Event{final}}
	executor := &KAgentExecutor{builtin: builtin, logger: slog.New(slog.DiscardHandler)}

	var got []a2atype.Event
	for event, err := range executor.Execute(context.Background(), reqCtx) {
		if err != nil {
			t.Fatalf("Execute() error = %v", err)
		}
		got = append(got, event)
	}

	if len(got) != 1 || got[0] != final {
		t.Fatalf("Execute() events = %#v, want the original final artifact only", got)
	}
	update, ok := got[0].(*a2atype.TaskArtifactUpdateEvent)
	if !ok || !update.LastChunk || len(update.Artifact.Parts) != 1 || update.Artifact.Parts[0].Text() != "hello" {
		t.Fatalf("final artifact = %#v, want content-bearing lastChunk event", got[0])
	}
}

func TestTransformStructuredOutputParsesFinalTextWhenADKOutputIsUnset(t *testing.T) {
	output, err := resolveStructuredOutput(&configv1.ADKOutputConfig{
		JsonSchema: []byte(`{"type":"object","properties":{"answer":{"type":"integer"}},"required":["answer"],"additionalProperties":false}`),
		Sha256:     "schema-digest",
	})
	if err != nil {
		t.Fatal(err)
	}
	event := &adksession.Event{
		Author: "root",
		LLMResponse: model.LLMResponse{
			Content:      genai.NewContentFromText(`{"answer":4}`, genai.RoleModel),
			FinishReason: genai.FinishReasonStop,
		},
	}
	update := a2atype.NewArtifactEvent(&a2asrv.ExecutorContext{TaskID: "task-1", ContextID: "context-1"}, a2atype.NewTextPart(`{"answer":4}`))
	err = transformStructuredOutput(output, "root", event, update)
	if err != nil {
		t.Fatalf("transformStructuredOutput() error = %v", err)
	}
	if len(update.Artifact.Parts) != 1 || update.Artifact.Parts[0].MediaType != "application/json" {
		t.Fatalf("structured artifact = %#v", update.Artifact)
	}
	want := map[string]any{"answer": float64(4)}
	if got := update.Artifact.Parts[0].Data(); !maps.Equal(got.(map[string]any), want) {
		t.Fatalf("structured data = %#v, want %#v", got, want)
	}
	if got, ok := apia2a.StructuredOutputSchemaSHA256(update.Artifact.Parts[0]); !ok || got != "schema-digest" {
		t.Fatalf("schema digest = %#v", got)
	}
}

func TestNewKAgentExecutorRejectsInvalidOutputSchema(t *testing.T) {
	executor, err := NewKAgentExecutor(KAgentExecutorConfig{
		Logger: slog.New(slog.DiscardHandler),
		Output: &configv1.ADKOutputConfig{JsonSchema: []byte(`{`)},
	})
	if err == nil || executor != nil {
		t.Fatalf("NewKAgentExecutor() = %#v, %v; want a construction error", executor, err)
	}
}

func TestNewKAgentExecutorRequiresRootAgent(t *testing.T) {
	executor, err := NewKAgentExecutor(KAgentExecutorConfig{Logger: slog.New(slog.DiscardHandler)})
	if err == nil || executor != nil {
		t.Fatalf("NewKAgentExecutor() = %#v, %v; want a construction error", executor, err)
	}
}

func TestStructuredOutputPartConverterDropsOnlyRootPartials(t *testing.T) {
	converter := structuredOutputPartConverter(&structuredOutput{}, "root")
	partial := &adksession.Event{
		Author:      "root",
		LLMResponse: model.LLMResponse{Partial: true},
	}
	got, err := converter(context.Background(), partial, genai.NewPartFromText("partial JSON"))
	if err != nil || got != nil {
		t.Fatalf("root partial conversion = %#v, error %v; want nil", got, err)
	}

	partial.Author = "tool-agent"
	got, err = converter(context.Background(), partial, genai.NewPartFromText("tool progress"))
	if err != nil || got == nil || got.Text() != "tool progress" {
		t.Fatalf("non-root partial conversion = %#v, error %v", got, err)
	}
}

func TestTransformStructuredOutputRejectsInvalidValueWithoutLeakingIt(t *testing.T) {
	output, err := resolveStructuredOutput(&configv1.ADKOutputConfig{
		JsonSchema: []byte(`{"type":"object","properties":{"secret":{"type":"integer"}},"required":["secret"]}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	event := &adksession.Event{
		Author: "root",
		LLMResponse: model.LLMResponse{
			Content:      genai.NewContentFromText(`{"secret":"do-not-log"}`, genai.RoleModel),
			FinishReason: genai.FinishReasonStop,
		},
	}
	update := a2atype.NewArtifactEvent(&a2asrv.ExecutorContext{TaskID: "task-1", ContextID: "context-1"})
	err = transformStructuredOutput(output, "root", event, update)
	if err == nil || strings.Contains(err.Error(), "do-not-log") {
		t.Fatalf("validation error = %v", err)
	}
}

func TestTransformStructuredOutputRejectsIncompleteResponse(t *testing.T) {
	output, err := resolveStructuredOutput(&configv1.ADKOutputConfig{
		JsonSchema: []byte(`{"type":"object","properties":{"answer":{"type":"integer"}},"required":["answer"]}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	event := &adksession.Event{
		Author: "root",
		LLMResponse: model.LLMResponse{
			Content:      genai.NewContentFromText(`{"answer":4}`, genai.RoleModel),
			FinishReason: genai.FinishReasonMaxTokens,
		},
	}
	update := a2atype.NewArtifactEvent(&a2asrv.ExecutorContext{TaskID: "task-1", ContextID: "context-1"}, a2atype.NewTextPart(`{"answer":4}`))
	err = transformStructuredOutput(output, "root", event, update)
	if err == nil || !strings.Contains(err.Error(), "did not complete") {
		t.Fatalf("transformStructuredOutput() error = %v, want incomplete-output error", err)
	}
}

func TestTransformStructuredOutputAcceptsNormalFinishReasons(t *testing.T) {
	output, err := resolveStructuredOutput(&configv1.ADKOutputConfig{
		JsonSchema: []byte(`{"type":"object","properties":{"answer":{"type":"integer"}},"required":["answer"]}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name   string
		reason genai.FinishReason
	}{
		{name: "empty", reason: ""},
		{name: "unspecified", reason: genai.FinishReasonUnspecified},
		{name: "stop", reason: genai.FinishReasonStop},
	} {
		t.Run(test.name, func(t *testing.T) {
			event := &adksession.Event{
				Author: "root",
				LLMResponse: model.LLMResponse{
					Content:      genai.NewContentFromText(`{"answer":4}`, genai.RoleModel),
					FinishReason: test.reason,
				},
			}
			update := a2atype.NewArtifactEvent(&a2asrv.ExecutorContext{}, a2atype.NewTextPart(`{"answer":4}`))
			if err := transformStructuredOutput(output, "root", event, update); err != nil {
				t.Fatalf("transformStructuredOutput() error = %v", err)
			}
			if len(update.Artifact.Parts) != 1 || !apia2a.IsStructuredOutputPart(update.Artifact.Parts[0]) {
				t.Fatalf("artifact parts = %#v, want structured output", update.Artifact.Parts)
			}
		})
	}
}

func TestTransformStructuredOutputIgnoresSkipSummarizationEvent(t *testing.T) {
	output, err := resolveStructuredOutput(&configv1.ADKOutputConfig{JsonSchema: []byte(`{"type":"object"}`)})
	if err != nil {
		t.Fatal(err)
	}
	event := &adksession.Event{
		Author:  "root",
		Actions: adksession.EventActions{SkipSummarization: true},
		LLMResponse: model.LLMResponse{
			Content: genai.NewContentFromText("not a structured result", genai.RoleModel),
		},
	}
	update := a2atype.NewArtifactEvent(&a2asrv.ExecutorContext{}, a2atype.NewTextPart("not a structured result"))
	if err := transformStructuredOutput(output, "root", event, update); err != nil {
		t.Fatalf("transformStructuredOutput() error = %v", err)
	}
	if update.Artifact.Parts[0].Text() != "not a structured result" {
		t.Fatalf("artifact was transformed: %#v", update.Artifact.Parts)
	}
}

func TestKAgentExecutorStructuredOutputAllowsHITLPause(t *testing.T) {
	tests := []struct {
		name     string
		toolName string
		toolArgs map[string]any
		isAsk    bool
	}{
		{
			name:     "tool approval",
			toolName: "delete_file",
			toolArgs: map[string]any{"path": "/tmp/x"},
		},
		{
			name:     "ask user",
			toolName: "ask_user",
			toolArgs: map[string]any{"questions": []any{map[string]any{"question": "Which namespace?"}}},
			isAsk:    true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			agent, err := adkagent.New(adkagent.Config{
				Name: "structured-agent",
				Run: func(ic adkagent.InvocationContext) iter.Seq2[*adksession.Event, error] {
					return func(yield func(*adksession.Event, error) bool) {
						call := genai.NewPartFromFunctionCall(toolconfirmation.FunctionCallName, map[string]any{
							"originalFunctionCall": map[string]any{
								"name": test.toolName,
								"id":   "tool-call",
								"args": test.toolArgs,
							},
							"toolConfirmation": map[string]any{
								"hint":      "Human input required",
								"confirmed": false,
							},
						})
						call.FunctionCall.ID = "confirmation-call"
						yield(&adksession.Event{
							Author:             ic.Agent().Name(),
							InvocationID:       ic.InvocationID(),
							LLMResponse:        model.LLMResponse{Content: &genai.Content{Role: genai.RoleModel, Parts: []*genai.Part{call}}},
							LongRunningToolIDs: []string{"confirmation-call"},
						}, nil)
					}
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			executor, err := NewKAgentExecutor(KAgentExecutorConfig{
				AppName:        "test-app",
				SessionService: adksession.InMemoryService(),
				Logger:         slog.New(slog.DiscardHandler),
				RunnerConfig:   runner.Config{AppName: "test-app", Agent: agent},
				Output: &configv1.ADKOutputConfig{
					JsonSchema: []byte(`{"type":"object","properties":{"answer":{"type":"string"}},"required":["answer"]}`),
					Sha256:     "schema-digest",
				},
			})
			if err != nil {
				t.Fatal(err)
			}

			ctx, callCtx := a2asrv.NewCallContext(t.Context(), a2asrv.NewServiceParams(map[string][]string{
				a2atype.SvcParamExtensions: {HITLExtensionURI},
			}))
			if _, _, err := HITLActivationInterceptor().Before(ctx, callCtx, &a2asrv.Request{}); err != nil {
				t.Fatal(err)
			}
			reqCtx := &a2asrv.ExecutorContext{
				TaskID:    "task-1",
				ContextID: "context-1",
				Message:   a2atype.NewMessage(a2atype.MessageRoleUser, a2atype.NewTextPart("continue")),
			}

			var pause *a2atype.TaskStatusUpdateEvent
			for event, err := range executor.Execute(ctx, reqCtx) {
				if err != nil {
					t.Fatalf("Execute() error = %v", err)
				}
				if update, ok := event.(*a2atype.TaskStatusUpdateEvent); ok {
					if update.Status.State == a2atype.TaskStateFailed {
						t.Fatalf("structured HITL pause failed: %#v", update.Status.Message)
					}
					if update.Status.State == a2atype.TaskStateInputRequired {
						pause = update
					}
				}
			}
			if pause == nil || pause.Status.Message == nil {
				t.Fatalf("pause = %#v, want input-required status", pause)
			}
			if test.isAsk {
				if request := GetAskUserRequest(pause.Status.Message); request == nil || len(request.Questions) != 1 {
					t.Fatalf("ask-user request = %#v", request)
				}
			} else if request := GetToolApprovalRequest(pause.Status.Message); request == nil || len(request.Tools) != 1 {
				t.Fatalf("tool-approval request = %#v", request)
			}
		})
	}
}

func TestKAgentExecutorFailsCompletedStructuredOutputWithoutResult(t *testing.T) {
	agent, err := adkagent.New(adkagent.Config{
		Name: "structured-agent",
		Run: func(ic adkagent.InvocationContext) iter.Seq2[*adksession.Event, error] {
			return func(yield func(*adksession.Event, error) bool) {
				yield(&adksession.Event{
					Author:       ic.Agent().Name(),
					InvocationID: ic.InvocationID(),
					LLMResponse: model.LLMResponse{
						Content:      &genai.Content{Role: genai.RoleModel},
						FinishReason: genai.FinishReasonStop,
					},
				}, nil)
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	sessionService := adksession.InMemoryService()
	executor, err := NewKAgentExecutor(KAgentExecutorConfig{
		AppName:        "test-app",
		SessionService: sessionService,
		Logger:         slog.New(slog.DiscardHandler),
		RunnerConfig:   runner.Config{AppName: "test-app", Agent: agent},
		Output: &configv1.ADKOutputConfig{
			JsonSchema: []byte(`{"type":"object"}`),
			Sha256:     "schema-digest",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	reqCtx := &a2asrv.ExecutorContext{
		TaskID: "task-1", ContextID: "context-1",
		Message: a2atype.NewMessage(a2atype.MessageRoleUser, a2atype.NewTextPart("answer")),
	}

	var terminal *a2atype.TaskStatusUpdateEvent
	for event, err := range executor.Execute(t.Context(), reqCtx) {
		if err != nil {
			t.Fatal(err)
		}
		if update, ok := event.(*a2atype.TaskStatusUpdateEvent); ok && update.Status.State.Terminal() {
			terminal = update
		}
	}
	if terminal == nil || terminal.Status.State != a2atype.TaskStateFailed || terminal.Status.Message == nil {
		t.Fatalf("terminal status = %#v, want failed status with an error message", terminal)
	}
}

func TestKAgentExecutor_StreamsArtifactsThroughUpstreamExecutor(t *testing.T) {
	const (
		appName   = "test-app"
		contextID = "context-1"
	)

	agent, err := adkagent.New(adkagent.Config{
		Name: "streaming-agent",
		Run: func(ic adkagent.InvocationContext) iter.Seq2[*adksession.Event, error] {
			return func(yield func(*adksession.Event, error) bool) {
				partial := &adksession.Event{
					Author:       ic.Agent().Name(),
					InvocationID: ic.InvocationID(),
					Branch:       ic.Branch(),
					LLMResponse: model.LLMResponse{
						Content: genai.NewContentFromText("hel", genai.RoleModel),
						Partial: true,
					},
				}
				if !yield(partial, nil) {
					return
				}

				final := &adksession.Event{
					Author:       ic.Agent().Name(),
					InvocationID: ic.InvocationID(),
					Branch:       ic.Branch(),
					LLMResponse: model.LLMResponse{
						Content: genai.NewContentFromText("hello", genai.RoleModel),
					},
				}
				yield(final, nil)
			}
		},
	})
	if err != nil {
		t.Fatalf("agent.New() error = %v", err)
	}

	sessionService := adksession.InMemoryService()
	executor, err := NewKAgentExecutor(KAgentExecutorConfig{
		AppName:        appName,
		SessionService: sessionService,
		Logger:         slog.New(slog.DiscardHandler),
		RunnerConfig: runner.Config{
			AppName: appName,
			Agent:   agent,
		},
	})
	if err != nil {
		t.Fatalf("NewKAgentExecutor() error = %v", err)
	}
	reqCtx := &a2asrv.ExecutorContext{
		TaskID:    "task-1",
		ContextID: contextID,
		Message:   a2atype.NewMessage(a2atype.MessageRoleUser, a2atype.NewTextPart("hi")),
	}

	var updates []*a2atype.TaskArtifactUpdateEvent
	var completed *a2atype.TaskStatusUpdateEvent
	for event, err := range executor.Execute(context.Background(), reqCtx) {
		if err != nil {
			t.Fatalf("Execute() error = %v", err)
		}
		switch event := event.(type) {
		case *a2atype.TaskArtifactUpdateEvent:
			updates = append(updates, event)
		case *a2atype.TaskStatusUpdateEvent:
			if event.Status.State == a2atype.TaskStateCompleted {
				completed = event
			}
		}
	}

	if len(updates) != 2 {
		t.Fatalf("artifact updates = %d, want 2", len(updates))
	}
	if updates[0].Append || updates[0].LastChunk || updates[0].Artifact.Parts[0].Text() != "hel" {
		t.Fatalf("first artifact update = %#v, want opening partial artifact", updates[0])
	}
	if updates[1].Append || !updates[1].LastChunk || updates[1].Artifact.ID != updates[0].Artifact.ID || updates[1].Artifact.Parts[0].Text() != "hello" {
		t.Fatalf("second artifact update = %#v, want content-bearing final replacement", updates[1])
	}
	for index, update := range updates {
		if _, ok := update.Artifact.Metadata[apia2a.TimelinePositionMetadataKey].(string); !ok {
			t.Fatalf("artifact update %d metadata = %#v, want timeline position", index, update.Artifact.Metadata)
		}
	}
	if completed == nil || completed.Status.Message != nil {
		t.Fatalf("completed status = %#v, want content-free completion", completed)
	}
}

func TestKAgentExecutor_HITLPauseAndResumeFlow(t *testing.T) {
	const (
		appName   = "hitl-app"
		contextID = "hitl-context"
	)
	invocations := 0
	agent, err := adkagent.New(adkagent.Config{
		Name: "hitl-agent",
		Run: func(ic adkagent.InvocationContext) iter.Seq2[*adksession.Event, error] {
			return func(yield func(*adksession.Event, error) bool) {
				invocations++
				if invocations == 1 {
					call := genai.NewPartFromFunctionCall("adk_request_confirmation", map[string]any{
						"originalFunctionCall": map[string]any{"name": "delete_file", "id": "tool-call", "args": map[string]any{"path": "/tmp/x"}},
						"toolConfirmation":     map[string]any{"hint": "Delete /tmp/x?", "confirmed": false, "payload": nil},
					})
					call.FunctionCall.ID = "confirmation-call"
					yield(&adksession.Event{
						Author: ic.Agent().Name(), InvocationID: ic.InvocationID(), Branch: ic.Branch(),
						LLMResponse:        model.LLMResponse{Content: &genai.Content{Role: genai.RoleModel, Parts: []*genai.Part{call}}},
						LongRunningToolIDs: []string{"confirmation-call"},
					}, nil)
					return
				}
				yield(&adksession.Event{
					Author: ic.Agent().Name(), InvocationID: ic.InvocationID(), Branch: ic.Branch(),
					LLMResponse: model.LLMResponse{
						Content:      genai.NewContentFromText(`{"answer":"resumed"}`, genai.RoleModel),
						FinishReason: genai.FinishReasonStop,
					},
				}, nil)
			}
		},
	})
	if err != nil {
		t.Fatalf("agent.New() error = %v", err)
	}
	sessionService := adksession.InMemoryService()
	executor, err := NewKAgentExecutor(KAgentExecutorConfig{
		AppName: appName, SessionService: sessionService, Logger: slog.New(slog.DiscardHandler),
		RunnerConfig: runner.Config{AppName: appName, Agent: agent},
		Output: &configv1.ADKOutputConfig{
			JsonSchema: []byte(`{"type":"object","properties":{"answer":{"type":"string"}},"required":["answer"]}`),
			Sha256:     "schema-digest",
		},
	})
	if err != nil {
		t.Fatalf("NewKAgentExecutor() error = %v", err)
	}
	ctx, callCtx := a2asrv.NewCallContext(context.Background(), a2asrv.NewServiceParams(map[string][]string{
		a2atype.SvcParamExtensions: {HITLExtensionURI},
	}))
	if _, _, err := HITLActivationInterceptor().Before(ctx, callCtx, &a2asrv.Request{}); err != nil {
		t.Fatalf("activate HITL: %v", err)
	}

	first := &a2asrv.ExecutorContext{
		TaskID: "hitl-task", ContextID: contextID,
		Message: a2atype.NewMessage(a2atype.MessageRoleUser, a2atype.NewTextPart("delete it")),
	}
	var pause *a2atype.TaskStatusUpdateEvent
	for event, err := range executor.Execute(ctx, first) {
		if err != nil {
			t.Fatalf("pause Execute() error = %v", err)
		}
		if update, ok := event.(*a2atype.TaskStatusUpdateEvent); ok && update.Status.State == a2atype.TaskStateInputRequired {
			pause = update
		}
	}
	if pause == nil {
		t.Fatalf("pause = %#v, want extension input-required", pause)
	}
	req := GetToolApprovalRequest(pause.Status.Message)
	if req == nil {
		t.Fatalf("pause = %#v, want extension input-required", pause)
	}
	if _, ok := pause.Status.Message.Metadata[apia2a.TimelinePositionMetadataKey].(string); !ok {
		t.Fatalf("pause metadata = %#v, want timeline position", pause.Status.Message.Metadata)
	}
	if len(req.Tools) != 1 || req.Tools[0].ID != "confirmation-call" {
		t.Fatalf("pause tools = %#v, want per-approval correlation", req.Tools)
	}

	decision := hitlDecisionMessage(&apia2a.ToolApprovalResponse{
		Type:      HITLTypeToolApprovalResponse,
		Approvals: []apia2a.ToolApproval{{ID: "confirmation-call", Approved: true}},
	})
	decision.TaskID, decision.ContextID = "hitl-task", contextID
	stored := &a2atype.Task{
		ID: "hitl-task", ContextID: contextID, Status: pause.Status, History: []*a2atype.Message{first.Message, decision},
	}
	resume := &a2asrv.ExecutorContext{
		TaskID: "hitl-task", ContextID: contextID, Message: decision, StoredTask: stored,
	}
	var resumedJSON string
	for event, err := range executor.Execute(ctx, resume) {
		if err != nil {
			t.Fatalf("resume Execute() error = %v", err)
		}
		if artifact, ok := event.(*a2atype.TaskArtifactUpdateEvent); ok && len(artifact.Artifact.Parts) > 0 {
			for _, part := range artifact.Artifact.Parts {
				if !apia2a.IsStructuredOutputPart(part) {
					continue
				}
				resumedJSON, err = apia2a.StructuredOutputJSON(part)
				if err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	if resumedJSON != `{"answer":"resumed"}` || invocations != 2 {
		t.Fatalf("resumed output = %q, invocations = %d", resumedJSON, invocations)
	}
}

// installRecordingTracer routes the global tracer through a batch processor into
// an in-memory exporter, so a test can tell "buffered" from "exported": only a
// flush moves spans from the one to the other within the test's lifetime.
func installRecordingTracer(t *testing.T) (*tracetest.InMemoryExporter, func(context.Context) error) {
	t.Helper()
	exporter := tracetest.NewInMemoryExporter()
	tp := sdktrace.NewTracerProvider(sdktrace.WithBatcher(exporter))
	prev := otel.GetTracerProvider()
	otel.SetTracerProvider(tp)
	t.Cleanup(func() {
		otel.SetTracerProvider(prev)
		_ = tp.Shutdown(context.Background())
	})
	return exporter, tp.ForceFlush
}

// exportedByState runs one two-event turn and records how many spans the
// exporter held at the moment each event reached the consumer.
func exportedByState(t *testing.T, exporter *tracetest.InMemoryExporter, flush func(context.Context) error) map[a2atype.TaskState]int {
	t.Helper()
	reqCtx := &a2asrv.ExecutorContext{
		TaskID: "task-1", ContextID: "ctx-1",
		Message: a2atype.NewMessage(a2atype.MessageRoleUser, a2atype.NewTextPart("hello")),
	}
	builtin := &recordingExecutor{span: "invoke_agent root", events: []a2atype.Event{
		a2atype.NewStatusUpdateEvent(reqCtx, a2atype.TaskStateWorking, nil),
		a2atype.NewStatusUpdateEvent(reqCtx, a2atype.TaskStateCompleted, nil),
	}}
	executor := &KAgentExecutor{builtin: builtin, logger: slog.New(slog.DiscardHandler), flush: flush}

	seen := map[a2atype.TaskState]int{}
	for event, err := range executor.Execute(context.Background(), reqCtx) {
		if err != nil {
			t.Fatalf("Execute() error = %v", err)
		}
		update, ok := event.(*a2atype.TaskStatusUpdateEvent)
		if !ok {
			t.Fatalf("event = %T, want *TaskStatusUpdateEvent", event)
		}
		seen[update.Status.State] = len(exporter.GetSpans())
	}
	return seen
}

// On a checkpoint/suspend runtime the consumer of the terminal event is the
// gateway, which closes its stream on receipt, and the actor is frozen right
// after. Whatever is still buffered at that moment never reaches the collector,
// so the spans the turn emitted must already be exported when the terminal
// event is yielded.
func TestKAgentExecutor_ExportsSpansBeforeYieldingTheTerminalEvent(t *testing.T) {
	exporter, flush := installRecordingTracer(t)

	seen := exportedByState(t, exporter, flush)

	if seen[a2atype.TaskStateWorking] != 0 {
		t.Fatalf("spans exported before a working update = %d, want 0 (a mid-turn flush is churn)", seen[a2atype.TaskStateWorking])
	}
	if seen[a2atype.TaskStateCompleted] == 0 {
		t.Fatal("no span exported before the terminal event was yielded; a checkpoint at that point freezes them in the snapshot")
	}
	var names []string
	for _, span := range exporter.GetSpans() {
		names = append(names, span.Name)
	}
	if !slices.Contains(names, "invoke_agent root") {
		t.Fatalf("exported spans = %v, want the turn's span among them", names)
	}
}

func TestKAgentExecutor_LeavesSpansToTheBatcherWithoutAFlusher(t *testing.T) {
	exporter, _ := installRecordingTracer(t)

	seen := exportedByState(t, exporter, nil)

	if seen[a2atype.TaskStateCompleted] != 0 {
		t.Fatalf("spans exported before the terminal event = %d, want 0 without a flusher", seen[a2atype.TaskStateCompleted])
	}
}

func TestRequestSpanAttributesCarryOnlyATrustedUser(t *testing.T) {
	tests := []struct {
		name   string
		userID string
		want   map[string]string
	}{
		{
			name:   "trusted user",
			userID: "alice",
			want:   map[string]string{"gen_ai.conversation.id": "ctx-1", "a2a.task.id": "task-1", "user.id": "alice"},
		},
		{
			name: "no trusted user",
			want: map[string]string{"gen_ai.conversation.id": "ctx-1", "a2a.task.id": "task-1"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := map[string]string{}
			for _, attr := range requestSpanAttributes("ctx-1", "task-1", tt.userID) {
				got[string(attr.Key)] = attr.Value.AsString()
			}
			if !maps.Equal(got, tt.want) {
				t.Fatalf("attributes = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestKAgentExecutor_RejectsAnInvalidHITLDecisionBeforeWorking(t *testing.T) {
	for name, payload := range map[string]map[string]any{
		"without an action": {"type": apia2a.HITLTypeURLElicitationResponse, "id": "confirm-1"},
		"to another pause":  {"type": apia2a.HITLTypeURLElicitationResponse, "id": "confirm-2", "action": "accept"},
	} {
		t.Run("Given a URL elicitation response "+name+", when the executor runs it, assert that it fails without publishing working or reaching ADK", func(t *testing.T) {
			decision := hitlDecisionMessage(payload)
			reqCtx := &a2asrv.ExecutorContext{
				TaskID: "task-1", ContextID: "ctx-1", Message: decision,
				StoredTask: &a2atype.Task{ID: "task-1", ContextID: "ctx-1", Status: a2atype.TaskStatus{
					State:   a2atype.TaskStateInputRequired,
					Message: BuildHITLStatusMessage(urlElicitationConfirmationMessage(), true),
				}},
			}
			builtin := &recordingExecutor{}
			executor := &KAgentExecutor{builtin: builtin, logger: slog.New(slog.DiscardHandler)}
			ctx, _ := hitlCall(t, true)

			var events []a2atype.Event
			var failure error
			for event, err := range executor.Execute(ctx, reqCtx) {
				if err != nil {
					failure = err
					break
				}
				events = append(events, event)
			}

			require.Error(t, failure)
			require.Empty(t, events)
			require.Nil(t, builtin.message)
		})
	}
}

func TestKAgentExecutor_WaitsOnAccessAndContinues(t *testing.T) {
	t.Run("Given a turn whose blocker report is pending, when it ends and the person then sends a plain message, assert that it waits on access and the message continues the task", func(t *testing.T) {
		var prompts []string
		executor := newReportingADKExecutor(t, func(ic adkagent.InvocationContext, yield func(*adksession.Event, error) bool) {
			prompts = append(prompts, ic.UserContent().Parts[0].Text)
			if len(prompts) == 1 && !yieldReportBlocker(ic, yield, "pending") {
				return
			}
			yield(textEvent(ic, "done"), nil)
		})
		first := &a2asrv.ExecutorContext{TaskID: "task-1", ContextID: "ctx-1",
			Message: a2atype.NewMessage(a2atype.MessageRoleUser, a2atype.NewTextPart("fetch"))}

		waiting := lastStatus(t, executor.Execute(t.Context(), first))

		require.Equal(t, a2atype.TaskStateAuthRequired, waiting.Status.State)
		require.Equal(t, &apia2a.AccessRequestWait{Type: apia2a.HITLTypeAccessRequest, Requests: []apia2a.AccessRequest{{ID: "req-1", Kind: "egress", Key: "https://api.github.com:443"}}},
			apia2a.ParseAccessRequestWait(waiting.Status.Message))
		_, ok := apia2a.TimelinePosition(waiting.Status.Message)
		require.True(t, ok, "the waiting status is a timeline item")

		reply := a2atype.NewMessage(a2atype.MessageRoleUser, a2atype.NewTextPart("Skip it."))
		reply.TaskID, reply.ContextID = first.TaskID, first.ContextID
		next := &a2asrv.ExecutorContext{TaskID: first.TaskID, ContextID: first.ContextID, Message: reply,
			StoredTask: &a2atype.Task{ID: first.TaskID, ContextID: first.ContextID, Status: waiting.Status}}
		completed := lastStatus(t, executor.Execute(t.Context(), next))

		require.Equal(t, a2atype.TaskStateCompleted, completed.Status.State)
		require.Equal(t, []string{"fetch", "Skip it."}, prompts)
	})
	t.Run("Given a turn whose blocker report found no block, when it ends, assert that it completes", func(t *testing.T) {
		executor := newReportingADKExecutor(t, func(ic adkagent.InvocationContext, yield func(*adksession.Event, error) bool) {
			if yieldReportBlocker(ic, yield, "no_block_found") {
				yield(textEvent(ic, "done"), nil)
			}
		})
		request := &a2asrv.ExecutorContext{TaskID: "task-1", ContextID: "ctx-1",
			Message: a2atype.NewMessage(a2atype.MessageRoleUser, a2atype.NewTextPart("fetch"))}

		require.Equal(t, a2atype.TaskStateCompleted, lastStatus(t, executor.Execute(t.Context(), request)).Status.State)
	})
	t.Run("Given structured output and a turn whose blocker report is pending, when it ends without a result, assert that it waits on access instead of failing", func(t *testing.T) {
		executor := newReportingADKExecutor(t, func(ic adkagent.InvocationContext, yield func(*adksession.Event, error) bool) {
			if yieldReportBlocker(ic, yield, "pending") {
				yield(textEvent(ic, "done"), nil)
			}
		})
		executor.structuredOutputEnabled = true
		request := &a2asrv.ExecutorContext{TaskID: "task-1", ContextID: "ctx-1",
			Message: a2atype.NewMessage(a2atype.MessageRoleUser, a2atype.NewTextPart("fetch"))}

		require.Equal(t, a2atype.TaskStateAuthRequired, lastStatus(t, executor.Execute(t.Context(), request)).Status.State)
	})
}

func newReportingADKExecutor(t *testing.T, run func(adkagent.InvocationContext, func(*adksession.Event, error) bool)) *KAgentExecutor {
	t.Helper()
	agent, err := adkagent.New(adkagent.Config{Name: "reporting-agent", Run: func(ic adkagent.InvocationContext) iter.Seq2[*adksession.Event, error] {
		return func(yield func(*adksession.Event, error) bool) { run(ic, yield) }
	}})
	require.NoError(t, err)
	executor, err := NewKAgentExecutor(KAgentExecutorConfig{
		AppName: "access-app", SessionService: adksession.InMemoryService(), Logger: slog.New(slog.DiscardHandler),
		RunnerConfig: runner.Config{AppName: "access-app", Agent: agent},
	})
	require.NoError(t, err)
	return executor
}

// yieldReportBlocker emits a report_blocker call and its MCP result with status.
func yieldReportBlocker(ic adkagent.InvocationContext, yield func(*adksession.Event, error) bool, status string) bool {
	call := genai.NewPartFromFunctionCall("report_blocker", map[string]any{"target": "https://api.github.com"})
	call.FunctionCall.ID = "call-1"
	output := map[string]any{"id": "req-1", "kind": "egress", "key": "https://api.github.com:443", "status": status, "message": "m"}
	response := genai.NewPartFromFunctionResponse("report_blocker", map[string]any{"output": output})
	response.FunctionResponse.ID = "call-1"
	for _, part := range []*genai.Part{call, response} {
		event := &adksession.Event{Author: ic.Agent().Name(), InvocationID: ic.InvocationID(), Branch: ic.Branch(),
			LLMResponse: model.LLMResponse{Content: &genai.Content{Role: genai.RoleModel, Parts: []*genai.Part{part}}}}
		if !yield(event, nil) {
			return false
		}
	}
	return true
}

func textEvent(ic adkagent.InvocationContext, text string) *adksession.Event {
	return &adksession.Event{Author: ic.Agent().Name(), InvocationID: ic.InvocationID(), Branch: ic.Branch(),
		LLMResponse: model.LLMResponse{Content: genai.NewContentFromText(text, genai.RoleModel), FinishReason: genai.FinishReasonStop}}
}

func lastStatus(t *testing.T, events iter.Seq2[a2atype.Event, error]) *a2atype.TaskStatusUpdateEvent {
	t.Helper()
	var last *a2atype.TaskStatusUpdateEvent
	for event, err := range events {
		require.NoError(t, err)
		if update, ok := event.(*a2atype.TaskStatusUpdateEvent); ok {
			last = update
		}
	}
	require.NotNil(t, last)
	return last
}
