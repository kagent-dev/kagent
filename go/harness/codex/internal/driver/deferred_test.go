package driver

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/trace"

	"github.com/kagent-dev/kagent/go/harness/codex/config"
	"github.com/kagent-dev/kagent/go/harness/runtime"
)

type fakeToolCaller struct {
	call func(context.Context, string, string, map[string]any) (*mcp.CallToolResult, error)
}

func (f fakeToolCaller) Call(ctx context.Context, server, tool string, args map[string]any) (*mcp.CallToolResult, error) {
	return f.call(ctx, server, tool, args)
}

func waitingRecord() pendingRecord {
	return pendingRecord{Version: 1, TaskID: "task-1", ContextID: "context-1", ThreadID: "thread-1", Phase: phaseWaiting,
		Server: "protected", Tool: "write", Approval: &runtime.ApprovalRequest{ID: "approval-1", CallID: "call-1", Name: "protected.write", Args: map[string]any{"value": float64(7)}}}
}

func TestPendingTraceOriginSurvivesRestoreAndRepark(t *testing.T) {
	r := waitingRecord()
	r.Origin = runtime.NewTraceOrigin(trace.NewSpanContext(trace.SpanContextConfig{TraceID: trace.TraceID{1}, SpanID: trace.SpanID{2}, TraceFlags: trace.FlagsSampled}))
	d := NewProcessDriver(ProcessConfig{PendingDir: t.TempDir(), MaxFrameBytes: 4096})
	d.config.Tools = fakeToolCaller{call: func(context.Context, string, string, map[string]any) (*mcp.CallToolResult, error) {
		return nil, &toolNotExecutedError{err: errors.New("connection unavailable")}
	}}
	require.NoError(t, d.savePending(&r))
	_, _, pending, err := d.RestorePending()
	require.NoError(t, err)
	_, err = pending.Resume(t.Context(), &runtime.ApprovalDecision{ID: r.Approval.ID, Approved: true}, &recordingSink{})
	require.NoError(t, err)
	restored := NewProcessDriver(ProcessConfig{PendingDir: d.config.PendingDir, MaxFrameBytes: 4096})
	_, _, pending, err = restored.RestorePending()
	require.NoError(t, err)
	got := pending.(*deferredTurn).TraceOrigin().SpanContext()
	require.Equal(t, r.Origin.SpanContext().TraceID(), got.TraceID())
	require.Equal(t, r.Origin.SpanContext().SpanID(), got.SpanID())
	require.Equal(t, r.Origin.SpanContext().TraceFlags(), got.TraceFlags())
}

func TestRestorePendingValidatesDurableData(t *testing.T) {
	for _, test := range []struct {
		name string
		data string
	}{
		{"invalid json", "{"}, {"unsupported version", `{"version":99}`},
		{"unknown field", `{"unexpected":true}`}, {"missing identity", `{"version":1}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			directory := t.TempDir()
			if err := os.WriteFile(filepath.Join(directory, "codex-pending.json"), []byte(test.data), 0o600); err != nil {
				t.Fatal(err)
			}
			driver := NewProcessDriver(ProcessConfig{PendingDir: directory, MaxFrameBytes: 4096})
			if _, _, _, err := driver.RestorePending(); err == nil {
				t.Fatal("corrupt durable state accepted")
			}
		})
	}
}

func TestDeferredTurnRejectsUncertainAndChangedResponses(t *testing.T) {
	for _, phase := range []pendingPhase{phaseWaiting, phaseExecuting, phaseResult, phaseContinuing, phaseComplete, phaseCanceled, phaseAbandoned} {
		t.Run(string(phase), func(t *testing.T) {
			r := waitingRecord()
			r.Phase = phase
			decision := &runtime.ApprovalDecision{ID: r.Approval.ID, Approved: true}
			if phase != phaseWaiting && phase != phaseCanceled {
				r.Decision = decision
			}
			if phase == phaseResult || phase == phaseContinuing || phase == phaseComplete {
				r.Result = &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "already executed"}}}
			}
			calls := 0
			driver := NewProcessDriver(ProcessConfig{PendingDir: t.TempDir(), MaxFrameBytes: 4096, Tools: fakeToolCaller{call: func(context.Context, string, string, map[string]any) (*mcp.CallToolResult, error) {
				calls++
				return nil, errors.New("unexpected replay")
			}}})
			if err := driver.savePending(&r); err != nil {
				t.Fatal(err)
			}
			if phase == phaseExecuting || phase == phaseContinuing || phase == phaseAbandoned {
				taskID, contextID, restored, err := driver.RestorePending()
				require.ErrorIs(t, err, runtime.ErrSessionAbandoned)
				require.Empty(t, taskID)
				require.Empty(t, contextID)
				require.Nil(t, restored)
			}
			pending := &deferredTurn{driver: driver, record: r}
			response := decision
			if phase == phaseWaiting {
				response = &runtime.ApprovalDecision{ID: "wrong", Approved: true}
			}
			if phase == phaseResult {
				response = &runtime.ApprovalDecision{ID: r.Approval.ID, Approved: false}
			}
			resumeErr := func() error {
				_, err := pending.Resume(t.Context(), response, &recordingSink{})
				return err
			}()
			if resumeErr == nil || calls != 0 {
				t.Fatalf("unsafe replay: calls=%d err=%v", calls, resumeErr)
			}
			if phase == phaseWaiting {
				// A response for another request is refused before any of it is
				// used, so the waiting continuation is untouched and the real
				// request can still be answered.
				require.ErrorIs(t, resumeErr, runtime.ErrInvalidInputResponse)
				require.NotErrorIs(t, resumeErr, runtime.ErrSessionAbandoned)
				saved, err := driver.loadPending()
				require.NoError(t, err)
				require.Equal(t, phaseWaiting, saved.Phase)
				_, _, restored, err := driver.RestorePending()
				require.NoError(t, err)
				require.NotNil(t, restored)
				return
			}
			_, _, restored, err := driver.RestorePending()
			if phase == phaseComplete || phase == phaseCanceled {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, runtime.ErrSessionAbandoned)
			}
			require.Nil(t, restored, "terminal failure must never restore a pending task")
		})
	}
}

// An answer is replayed into Codex's own conversation, so an empty selection,
// or several selections for a question that takes one, is a different shape
// than the agent asked for. The Claude harness has always refused both; this
// one accepted them and passed them to the model.
func TestResumeRefusesAnAnswerTheQuestionDidNotAskFor(t *testing.T) {
	script := `#!/bin/sh
read initialize
printf '%s\n' '{"jsonrpc":"2.0","id":1,"result":{"serverInfo":{"name":"codex-app-server","version":"0.148.0"}}}'
read initialized
read thread
printf '%s\n' '{"jsonrpc":"2.0","id":2,"result":{"thread":{"id":"thread-1"}}}'
read -r turn
printf '%s\n' "$turn" > "$CAPTURE"
printf '%s\n' '{"jsonrpc":"2.0","id":3,"result":{"turn":{"id":"turn-2","status":"inProgress"}}}'
printf '%s\n' '{"jsonrpc":"2.0","method":"turn/completed","params":{"threadId":"thread-1","turn":{"id":"turn-2","status":"completed"}}}'
sleep 5
`
	for _, test := range []struct {
		name    string
		answers [][]string
		wantErr string
	}{
		{name: "no answer at all", answers: [][]string{{}}, wantErr: "has no answer"},
		{name: "two answers to a single choice", answers: [][]string{{"PostgreSQL", "MySQL"}}, wantErr: "takes one answer"},
	} {
		t.Run(test.name, func(t *testing.T) {
			directory := t.TempDir()
			executable := filepath.Join(directory, "codex")
			capture := filepath.Join(directory, "turn.json")
			require.NoError(t, os.WriteFile(executable, []byte(script), 0o700))

			r := waitingRecord()
			r.Server, r.Tool, r.Approval = "", "", nil
			r.Question = &runtime.AskUserRequest{ID: "question", Questions: []runtime.AskUserQuestion{
				{ID: "database", Question: "Which database?", Choices: []string{"PostgreSQL", "MySQL"}},
			}}
			d := NewProcessDriver(ProcessConfig{
				PendingDir:     t.TempDir(),
				Workspace:      directory,
				Executable:     executable,
				Model:          "model",
				Provider:       "provider",
				Environment:    append(os.Environ(), "CAPTURE="+capture),
				MaxFrameBytes:  4096,
				MaxStderrBytes: 1024,
				InterruptGrace: 100 * time.Millisecond,
			})
			require.NoError(t, d.savePending(&r))
			require.NoError(t, d.recordThreadInstruction())
			_, _, pending, err := d.RestorePending()
			require.NoError(t, err)

			_, err = pending.Resume(t.Context(), &runtime.AskUserResponse{ID: "question", Answers: test.answers}, &recordingSink{})
			require.ErrorIs(t, err, runtime.ErrInvalidInputResponse)
			require.NotErrorIs(t, err, runtime.ErrSessionAbandoned)
			require.ErrorContains(t, err, test.wantErr)
			require.NoFileExists(t, capture)

			// Refused before anything was committed, so the question is still
			// the one the agent asked and a correct answer still resumes it.
			saved, err := d.loadPending()
			require.NoError(t, err)
			require.Equal(t, phaseWaiting, saved.Phase)
			require.Nil(t, saved.Answer)

			fresh := NewProcessDriver(d.config)
			taskID, _, restored, err := fresh.RestorePending()
			require.NoError(t, err)
			require.Equal(t, r.TaskID, taskID)
			require.NotNil(t, restored)

			outcome, err := restored.Resume(t.Context(), &runtime.AskUserResponse{ID: "question", Answers: [][]string{{"PostgreSQL"}}}, &recordingSink{})
			require.NoError(t, err)
			require.Nil(t, outcome.Pending)
			require.Nil(t, outcome.Failure)

			turnPayload, err := os.ReadFile(capture)
			require.NoError(t, err)
			var continued struct {
				Method string `json:"method"`
				Params struct {
					ThreadID string      `json:"threadId"`
					Input    []textInput `json:"input"`
				} `json:"params"`
			}
			require.NoError(t, json.Unmarshal(turnPayload, &continued))
			require.Equal(t, "turn/start", continued.Method)
			require.Len(t, continued.Params.Input, 1)
			require.Contains(t, continued.Params.Input[0].Text, `"answers":[["PostgreSQL"]]`)

			completed, err := d.loadPending()
			require.NoError(t, err)
			require.Equal(t, phaseComplete, completed.Phase)
		})
	}
}

func TestDeferredTurnPersistsExecutingBeforeToolAndDoesNotRetry(t *testing.T) {
	r := waitingRecord()
	calls := 0
	driver := NewProcessDriver(ProcessConfig{PendingDir: t.TempDir(), MaxFrameBytes: 4096})
	driver.config.Tools = fakeToolCaller{call: func(_ context.Context, server, tool string, args map[string]any) (*mcp.CallToolResult, error) {
		calls++
		stored, err := driver.loadPending()
		if err != nil || stored.Phase != phaseExecuting || stored.Decision == nil || !stored.Decision.Approved {
			t.Fatalf("operation not journaled before execution: %#v %v", stored, err)
		}
		if server != "protected" || tool != "write" || args["value"] != float64(7) {
			t.Fatal("saved operation changed")
		}
		return nil, errors.New("connection lost after possible execution")
	}}
	if err := driver.savePending(&r); err != nil {
		t.Fatal(err)
	}
	pending := &deferredTurn{driver: driver, record: r}
	decision := &runtime.ApprovalDecision{ID: r.Approval.ID, Approved: true}
	_, err := pending.Resume(t.Context(), decision, &recordingSink{})
	require.ErrorIs(t, err, runtime.ErrSessionAbandoned)
	saved, err := driver.loadPending()
	require.NoError(t, err)
	require.Equal(t, phaseAbandoned, saved.Phase)
	restored := NewProcessDriver(ProcessConfig{PendingDir: driver.config.PendingDir, MaxFrameBytes: 4096})
	taskID, contextID, pendingTurn, err := restored.RestorePending()
	require.ErrorIs(t, err, runtime.ErrSessionAbandoned)
	require.Empty(t, taskID)
	require.Empty(t, contextID)
	require.Nil(t, pendingTurn)
	require.ErrorIs(t, pending.Cancel(t.Context(), &recordingSink{}), runtime.ErrSessionAbandoned)
	require.Equal(t, 1, calls)
}

var _ ToolCaller = fakeToolCaller{}

func TestDeferredMCPUsesCurrentCredentialsAndAllowedTools(t *testing.T) {
	var calls atomic.Int32
	server := mcp.NewServer(&mcp.Implementation{Name: "credential-test", Version: "1"}, nil)
	mcp.AddTool(server, &mcp.Tool{Name: "write"}, func(_ context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
		calls.Add(1)
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ok"}}}, nil, nil
	})
	handler := mcp.NewStreamableHTTPHandler(func(_ *http.Request) *mcp.Server { return server }, &mcp.StreamableHTTPOptions{JSONResponse: true})
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "restored-secret" {
			http.Error(w, "bad credentials", http.StatusUnauthorized)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(endpoint.Close)
	servers := map[string]config.MCPServer{"protected": {URL: endpoint.URL, RequireApproval: true, EnabledTools: []string{"write"}, Headers: map[string]string{"Authorization": "${TOOL_TOKEN}"}}}
	caller := NewMCPCaller(servers, []string{"TOOL_TOKEN=restored-secret"})
	for _, tool := range []string{"not-allowed", "write"} {
		result, err := caller.Call(t.Context(), "protected", tool, map[string]any{})
		if tool == "not-allowed" {
			if err == nil || calls.Load() != 0 {
				t.Fatalf("unconfigured tool executed: %v calls=%d", err, calls.Load())
			}
		} else if err != nil || result == nil || calls.Load() != 1 {
			t.Fatalf("approved call failed: %v result=%#v calls=%d", err, result, calls.Load())
		}
	}
	missing := NewMCPCaller(servers, nil)
	if _, err := missing.Call(t.Context(), "protected", "write", nil); err == nil || !strings.Contains(err.Error(), "unavailable") || calls.Load() != 1 {
		t.Fatalf("missing credential was not rejected before execution: %v", err)
	}
	servers["protected"] = config.MCPServer{URL: endpoint.URL}
	if _, err := caller.Call(t.Context(), "protected", "write", nil); err == nil || calls.Load() != 1 {
		t.Fatalf("removed approval boundary was not rejected: %v", err)
	}
}

func TestDeferredTurnReparksKnownMCPNonExecution(t *testing.T) {
	r := waitingRecord()
	d := NewProcessDriver(ProcessConfig{PendingDir: t.TempDir(), MaxFrameBytes: 4096,
		Tools: NewMCPCaller(map[string]config.MCPServer{"protected": {
			URL: "http://127.0.0.1:1", RequireApproval: true, Headers: map[string]string{"Authorization": "${MISSING_TOKEN}"},
		}}, nil)})
	require.NoError(t, d.savePending(&r))
	for range 2 {
		_, _, pending, err := d.RestorePending()
		require.NoError(t, err)
		sink := &recordingSink{}
		outcome, err := pending.Resume(t.Context(), &runtime.ApprovalDecision{ID: r.Approval.ID, Approved: true}, sink)
		require.NoError(t, err)
		require.NotNil(t, outcome.Pending)
		require.Equal(t, pending.Request(), outcome.Pending.Request())
		require.Empty(t, sink.results)
		saved, err := d.loadPending()
		require.NoError(t, err)
		require.Equal(t, r, *saved)
	}
}

func TestDeferredTurnCancellationDuringMCPExecutionReleasesReservation(t *testing.T) {
	for _, corrupt := range []bool{false, true} {
		name := "tombstone"
		if corrupt {
			name = "cleanup failure"
		}
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			r := waitingRecord()
			directory := t.TempDir()
			calls := 0
			d := NewProcessDriver(ProcessConfig{PendingDir: directory, MaxFrameBytes: 4096, Tools: fakeToolCaller{call: func(context.Context, string, string, map[string]any) (*mcp.CallToolResult, error) {
				calls++
				if corrupt {
					require.NoError(t, os.WriteFile(filepath.Join(directory, "codex-pending.json"), []byte("corrupt"), 0o600))
				}
				cancel()
				return nil, context.Canceled
			}}})
			require.NoError(t, d.savePending(&r))
			_, _, pending, err := d.RestorePending()
			require.NoError(t, err)
			outcome, err := pending.Resume(ctx, &runtime.ApprovalDecision{ID: r.Approval.ID, Approved: true}, &recordingSink{})
			require.Nil(t, outcome.Pending)
			require.Equal(t, 1, calls)
			if corrupt {
				var cleanupErr *runtime.CancellationError
				require.ErrorAs(t, err, &cleanupErr)
			} else {
				require.ErrorIs(t, err, context.Canceled)
				saved, err := d.loadPending()
				require.NoError(t, err)
				require.Equal(t, phaseCanceled, saved.Phase)
				_, _, recovered, err := d.RestorePending()
				require.NoError(t, err)
				require.Nil(t, recovered)
			}
		})
	}
}

func TestDeferredMCPKeepsReceivedResultWhenSessionCloseFails(t *testing.T) {
	var calls, deletes atomic.Int32
	server := mcp.NewServer(&mcp.Implementation{Name: "close-failure", Version: "1"}, nil)
	mcp.AddTool(server, &mcp.Tool{Name: "write"}, func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
		calls.Add(1)
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "committed"}}}, nil, nil
	})
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, &mcp.StreamableHTTPOptions{JSONResponse: true})
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			deletes.Add(1)
			conn, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			if err := conn.Close(); err != nil {
				t.Error(err)
			}
			return
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(endpoint.Close)
	caller := NewMCPCaller(map[string]config.MCPServer{"protected": {URL: endpoint.URL, RequireApproval: true}}, nil)
	result, err := caller.Call(t.Context(), "protected", "write", nil)
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, "committed", result.Content[0].(*mcp.TextContent).Text)
	require.EqualValues(t, 1, calls.Load())
	require.Positive(t, deletes.Load(), "fixture did not exercise session termination")
}

func TestDeferredTurnAbandonsChangedCachedAnswerAfterStartupFailure(t *testing.T) {
	for _, question := range []bool{false, true} {
		name := "approval"
		if question {
			name = "question"
		}
		t.Run(name, func(t *testing.T) {
			r := waitingRecord()
			r.Phase = phaseResult
			var response runtime.InputResponse
			if question {
				r.Server, r.Tool, r.Approval = "", "", nil
				r.Question = &runtime.AskUserRequest{ID: "question", Questions: []runtime.AskUserQuestion{{ID: "database", Question: "Which database?"}}}
				r.Answer = &runtime.AskUserResponse{ID: "question", Answers: [][]string{{"PostgreSQL"}}}
				response = r.Answer
			} else {
				r.Decision = &runtime.ApprovalDecision{ID: r.Approval.ID, Approved: true}
				r.Result = &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "committed"}}}
				response = r.Decision
			}
			d := NewProcessDriver(ProcessConfig{PendingDir: t.TempDir(), Workspace: t.TempDir(), Executable: "missing-codex", MaxFrameBytes: 4096})
			require.NoError(t, d.savePending(&r))
			_, _, pending, err := d.RestorePending()
			require.NoError(t, err)
			outcome, err := pending.Resume(t.Context(), response, &recordingSink{})
			require.NoError(t, err)
			require.NotNil(t, outcome.Pending)
			if question {
				response = &runtime.AskUserResponse{ID: "question", Answers: [][]string{{"MySQL"}}}
			} else {
				response = &runtime.ApprovalDecision{ID: r.Approval.ID, Approved: false}
			}
			_, err = outcome.Pending.Resume(t.Context(), response, &recordingSink{})
			require.ErrorIs(t, err, runtime.ErrSessionAbandoned)
			fresh := NewProcessDriver(d.config)
			_, _, restored, err := fresh.RestorePending()
			require.ErrorIs(t, err, runtime.ErrSessionAbandoned)
			require.Nil(t, restored)
		})
	}
}
