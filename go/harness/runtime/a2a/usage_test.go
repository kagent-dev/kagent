package a2a

import (
	"context"
	"iter"
	"testing"
	"time"

	a2atype "github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2asrv"
	"github.com/stretchr/testify/require"

	apia2a "github.com/kagent-dev/kagent/go/api/a2a"
	"github.com/kagent-dev/kagent/go/harness/runtime"
	"github.com/kagent-dev/kagent/go/pkg/tracing"
)

func TestTerminalStatusUsage(t *testing.T) {
	t.Run("Given a turn with direct, subagent and usage-only calls, when it completes, assert that the completed status carries the summed task usage per model", func(t *testing.T) {
		last, usage, ok := finalUsage(t, usageRunner(nil,
			runtime.ModelCall{ResponseModel: "kimi", InputTokens: 1000, CacheReadTokens: 800, CacheWriteTokens: 100, OutputTokens: 50, ReasoningOutputTokens: 20},
			runtime.ModelCall{InputTokens: 500, CacheReadTokens: 400, OutputTokens: 10, ParentToolID: "agent-1"},
			runtime.ModelCall{RequestModel: "kimi", OutputTokens: 5, UsageOnly: true},
		))
		require.Equal(t, a2atype.TaskStateCompleted, last.Status.State)
		require.True(t, ok)
		require.Equal(t, apia2a.TokenCounts{InputTokens: 1500, OutputTokens: 45, ReasoningTokens: 20, CachedInputTokens: 1200, TotalTokens: 1565}, usage.TokenCounts)
		require.Equal(t, []apia2a.ModelUsage{
			{Model: "claude-compiled", TokenCounts: apia2a.TokenCounts{InputTokens: 500, OutputTokens: 10, CachedInputTokens: 400, TotalTokens: 510}},
			{Model: "kimi", TokenCounts: apia2a.TokenCounts{InputTokens: 1000, OutputTokens: 35, ReasoningTokens: 20, CachedInputTokens: 800, TotalTokens: 1055}},
		}, usage.Models)
	})

	t.Run("Given a turn that made a model call, when the runtime reports a failure, assert that the failed status carries the task usage", func(t *testing.T) {
		last, usage, ok := finalUsage(t, usageRunner(&runtime.Failure{Message: "boom"}, runtime.ModelCall{InputTokens: 7, OutputTokens: 3}))
		require.Equal(t, a2atype.TaskStateFailed, last.Status.State)
		require.True(t, ok)
		require.Equal(t, int64(10), usage.TotalTokens)
	})

	t.Run("Given a turn whose only model call reports no tokens, when it completes, assert that the completed status carries no usage metadata", func(t *testing.T) {
		last, _, ok := finalUsage(t, usageRunner(nil, runtime.ModelCall{}))
		require.Equal(t, a2atype.TaskStateCompleted, last.Status.State)
		require.False(t, ok)
		require.Nil(t, last.Metadata)
	})

	t.Run("Given a model call reporting more reasoning tokens than output tokens, when the turn completes, assert that reasoning is capped at the output and the total is unchanged", func(t *testing.T) {
		_, usage, ok := finalUsage(t, usageRunner(nil, runtime.ModelCall{InputTokens: 4, OutputTokens: 2, ReasoningOutputTokens: 9}))
		require.True(t, ok)
		require.Equal(t, apia2a.TokenCounts{InputTokens: 4, ReasoningTokens: 2, TotalTokens: 6}, usage.TokenCounts)
	})
}

func TestResumedTaskUsage(t *testing.T) {
	t.Run("Given a task paused for approval with its usage stored, when the approval resumes it, assert that the input-required and completed statuses carry the task's lifetime usage", func(t *testing.T) {
		pending := &fakePendingTurn{
			request: &runtime.ApprovalRequest{ID: "7", CallID: "call-1", Name: "tools.write", Hint: "Allow tools.write?"},
			resume: func(_ context.Context, _ runtime.InputResponse, sink runtime.EventSink) (runtime.Outcome, error) {
				sink.ModelCall(runtime.ModelCall{ResponseModel: "kimi", InputTokens: 50, OutputTokens: 5})
				return runtime.Outcome{}, nil
			},
		}
		executor := usageExecutor(t, pausingRunner(pending, runtime.ModelCall{ResponseModel: "kimi", InputTokens: 100, OutputTokens: 10}))
		first := requestContext("task-paused", "write")
		paused, usage, ok := lastStatus(t, executor.Execute(t.Context(), first))
		require.Equal(t, a2atype.TaskStateInputRequired, paused.Status.State)
		require.True(t, ok)
		require.Equal(t, int64(110), usage.TotalTokens)

		decision := a2atype.NewMessage(a2atype.MessageRoleUser)
		decision.TaskID, decision.ContextID = first.TaskID, first.ContextID
		require.NoError(t, apia2a.AttachHITL(decision, apia2a.ToolApprovalResponse{Type: apia2a.HITLTypeToolApprovalResponse, Approvals: []apia2a.ToolApproval{{ID: "7", Approved: true}}}))
		second := &a2asrv.ExecutorContext{TaskID: first.TaskID, ContextID: first.ContextID, Message: decision, StoredTask: storedAfter(first, paused)}
		done, usage, ok := lastStatus(t, executor.Execute(t.Context(), second))
		require.Equal(t, a2atype.TaskStateCompleted, done.Status.State)
		require.True(t, ok)
		require.Equal(t, apia2a.TokenCounts{InputTokens: 150, OutputTokens: 15, TotalTokens: 165}, usage.TokenCounts)
		require.Equal(t, []apia2a.ModelUsage{{Model: "kimi", TokenCounts: usage.TokenCounts}}, usage.Models)
	})
}

func TestCanceledTaskUsage(t *testing.T) {
	t.Run("Given a task parked for approval with its usage stored, when it is canceled, assert that the canceled status carries the stored usage plus the cancel's own tokens", func(t *testing.T) {
		pending := &fakePendingTurn{
			request: &runtime.ApprovalRequest{ID: "approval-1", CallID: "call-1", Name: "protected.write", Hint: "Approve?"},
			cancel: func(_ context.Context, sink runtime.ModelCallSink) error {
				sink.ModelCall(runtime.ModelCall{OutputTokens: 4, UsageOnly: true})
				return nil
			},
		}
		executor := usageExecutor(t, pausingRunner(pending, runtime.ModelCall{InputTokens: 100, OutputTokens: 10}))
		first := requestContext("task-parked", "write")
		paused, _, _ := lastStatus(t, executor.Execute(t.Context(), first))

		cancel := requestContext(first.TaskID, "ignored")
		cancel.StoredTask = storedAfter(first, paused)
		canceled, usage, ok := lastStatus(t, executor.Cancel(t.Context(), cancel))
		require.Equal(t, a2atype.TaskStateCanceled, canceled.Status.State)
		require.True(t, ok)
		require.Equal(t, int64(114), usage.TotalTokens)
	})

	t.Run("Given a working turn that made a model call, when it is canceled, assert that the canceled status on the execution stream carries the turn's usage", func(t *testing.T) {
		started := make(chan struct{})
		executor := usageExecutor(t, workingRunner(started, runtime.ModelCall{InputTokens: 30, OutputTokens: 3}))
		type result struct {
			events []a2atype.Event
			errs   []error
		}
		executed := make(chan result, 1)
		go func() {
			events, errs := collect(executor.Execute(context.Background(), requestContext("task-working", "work")))
			executed <- result{events, errs}
		}()
		<-started
		_, cancelErrs := collect(executor.Cancel(t.Context(), requestContext("task-working", "ignored")))
		require.Empty(t, cancelErrs)
		got := <-executed
		canceled, usage, ok := statusOf(t, got.events, got.errs)
		require.Equal(t, a2atype.TaskStateCanceled, canceled.Status.State)
		require.True(t, ok)
		require.Equal(t, int64(33), usage.TotalTokens)
	})

	t.Run("Given a working turn that made a model call, when a caller cancels it through the SDK handler, assert that the canceled task returned to the caller carries the turn's usage", func(t *testing.T) {
		started := make(chan struct{})
		handler := a2asrv.NewHandler(submittedExecutor{usageExecutor(t, workingRunner(started, runtime.ModelCall{InputTokens: 30, OutputTokens: 3}))})
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		result, err := handler.SendMessage(ctx, &a2atype.SendMessageRequest{
			Message: a2atype.NewMessage(a2atype.MessageRoleUser, a2atype.NewTextPart("wait")),
			Config:  &a2atype.SendMessageConfig{ReturnImmediately: true},
		})
		require.NoError(t, err)
		select {
		case <-started:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		task, err := handler.CancelTask(ctx, &a2atype.CancelTaskRequest{ID: result.(*a2atype.Task).ID})
		require.NoError(t, err)
		require.Equal(t, a2atype.TaskStateCanceled, task.Status.State)
		usage, ok := apia2a.UsageFromMetadata(task.Metadata)
		require.True(t, ok)
		require.Equal(t, int64(33), usage.TotalTokens)
	})
}

func usageRunner(failure *runtime.Failure, calls ...runtime.ModelCall) fakeRunner {
	return fakeRunner{run: func(_ context.Context, _ runtime.Turn, sink runtime.EventSink) (runtime.Outcome, error) {
		if err := sink.SessionStarted(runtime.SessionStarted{ContinuationID: testSessionID}); err != nil {
			return runtime.Outcome{}, err
		}
		for _, call := range calls {
			sink.ModelCall(call)
		}
		return runtime.Outcome{Failure: failure}, nil
	}}
}

func usageExecutor(t *testing.T, runner Runner) *Executor {
	t.Helper()
	executor, err := New(runner, &fakeContinuation{data: testSessionID}, tracing.RuntimeTelemetry{Provider: "anthropic", Model: "claude-compiled"})
	require.NoError(t, err)
	return executor
}

func lastStatus(t *testing.T, seq iter.Seq2[a2atype.Event, error]) (*a2atype.TaskStatusUpdateEvent, apia2a.Usage, bool) {
	t.Helper()
	events, errs := collect(seq)
	return statusOf(t, events, errs)
}

func statusOf(t *testing.T, events []a2atype.Event, errs []error) (*a2atype.TaskStatusUpdateEvent, apia2a.Usage, bool) {
	t.Helper()
	require.Empty(t, errs)
	require.NotEmpty(t, events)
	last, ok := events[len(events)-1].(*a2atype.TaskStatusUpdateEvent)
	require.True(t, ok, "last event = %#v", events[len(events)-1])
	usage, found := apia2a.UsageFromMetadata(last.Metadata)
	return last, usage, found
}

func finalUsage(t *testing.T, runner fakeRunner) (*a2atype.TaskStatusUpdateEvent, apia2a.Usage, bool) {
	t.Helper()
	return lastStatus(t, usageExecutor(t, runner).Execute(t.Context(), requestContext("task-usage", "hello")))
}

func pausingRunner(pending *fakePendingTurn, call runtime.ModelCall) fakeRunner {
	return fakeRunner{run: func(_ context.Context, _ runtime.Turn, sink runtime.EventSink) (runtime.Outcome, error) {
		sink.ModelCall(call)
		return runtime.Outcome{Pending: pending}, nil
	}}
}

func storedAfter(request *a2asrv.ExecutorContext, paused *a2atype.TaskStatusUpdateEvent) *a2atype.Task {
	return &a2atype.Task{ID: request.TaskID, ContextID: request.ContextID, Status: paused.Status, Metadata: paused.Metadata}
}

func workingRunner(started chan<- struct{}, call runtime.ModelCall) fakeRunner {
	return fakeRunner{run: func(ctx context.Context, _ runtime.Turn, sink runtime.EventSink) (runtime.Outcome, error) {
		sink.ModelCall(call)
		close(started)
		<-ctx.Done()
		return runtime.Outcome{}, ctx.Err()
	}}
}
