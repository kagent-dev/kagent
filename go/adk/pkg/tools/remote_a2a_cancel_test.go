package tools

import (
	"context"
	"errors"
	"iter"
	"strings"
	"testing"
	"time"

	a2atype "github.com/a2aproject/a2a-go/v2/a2a"
)

// fakeRemote stands in for the remote agent's A2A client.
type fakeRemote struct {
	stream    func(ctx context.Context) iter.Seq2[a2atype.Event, error]
	getTask   *a2atype.Task
	cancelErr error

	cancelled     []a2atype.TaskID
	cancelCtxLive bool
}

func (f *fakeRemote) SendStreamingMessage(ctx context.Context, _ *a2atype.SendMessageRequest) iter.Seq2[a2atype.Event, error] {
	return f.stream(ctx)
}

func (f *fakeRemote) GetTask(context.Context, *a2atype.GetTaskRequest) (*a2atype.Task, error) {
	return f.getTask, nil
}

func (f *fakeRemote) CancelTask(ctx context.Context, req *a2atype.CancelTaskRequest) (*a2atype.Task, error) {
	f.cancelled = append(f.cancelled, req.ID)
	f.cancelCtxLive = ctx.Err() == nil
	return nil, f.cancelErr
}

func events(evs ...a2atype.Event) func(context.Context) iter.Seq2[a2atype.Event, error] {
	return func(context.Context) iter.Seq2[a2atype.Event, error] {
		return func(yield func(a2atype.Event, error) bool) {
			for _, e := range evs {
				if !yield(e, nil) {
					return
				}
			}
		}
	}
}

// hangsAfter yields evs, then blocks until ctx ends and reports its error, like a stream whose
// remote task keeps running.
func hangsAfter(evs ...a2atype.Event) func(context.Context) iter.Seq2[a2atype.Event, error] {
	return func(ctx context.Context) iter.Seq2[a2atype.Event, error] {
		return func(yield func(a2atype.Event, error) bool) {
			for _, e := range evs {
				if !yield(e, nil) {
					return
				}
			}
			<-ctx.Done()
			yield(nil, ctx.Err())
		}
	}
}

func taskIn(state a2atype.TaskState) *a2atype.Task {
	return &a2atype.Task{ID: "task-1", ContextID: "ctx-1", Status: a2atype.TaskStatus{State: state}}
}

func sendReq() *a2atype.SendMessageRequest {
	return &a2atype.SendMessageRequest{Message: a2atype.NewMessage(a2atype.MessageRoleUser, a2atype.NewTextPart("go"))}
}

func TestSendAndWait_Results(t *testing.T) {
	reply := a2atype.NewMessage(a2atype.MessageRoleAgent, a2atype.NewTextPart("hi"))
	settled := taskIn(a2atype.TaskStateCompleted)
	statusUpdate := a2atype.NewStatusUpdateEvent(taskIn(a2atype.TaskStateWorking), a2atype.TaskStateCompleted, nil)

	tests := []struct {
		name      string
		remote    *fakeRemote
		wantState a2atype.TaskState
		wantMsg   bool
		wantNil   bool
		wantErr   string
	}{
		{name: "direct message", remote: &fakeRemote{stream: events(reply)}, wantMsg: true},
		{name: "terminal task is returned as is", remote: &fakeRemote{stream: events(taskIn(a2atype.TaskStateWorking), settled)}, wantState: a2atype.TaskStateCompleted},
		{name: "input-required task is a boundary", remote: &fakeRemote{stream: events(taskIn(a2atype.TaskStateInputRequired))}, wantState: a2atype.TaskStateInputRequired},
		{name: "stream ending on a status update fetches the task", remote: &fakeRemote{stream: events(taskIn(a2atype.TaskStateWorking), statusUpdate), getTask: settled}, wantState: a2atype.TaskStateCompleted},
		{name: "stream ending with the task still running is an error", remote: &fakeRemote{stream: events(taskIn(a2atype.TaskStateWorking)), getTask: taskIn(a2atype.TaskStateWorking)}, wantErr: "still"},
		{name: "no events and no task", remote: &fakeRemote{stream: events()}, wantNil: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := &remoteA2AState{name: "worker"}
			got, err := s.sendAndWait(context.Background(), tt.remote, sendReq())
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want it to contain %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			switch r := got.(type) {
			case nil:
				if !tt.wantNil {
					t.Fatal("got nil result")
				}
			case *a2atype.Message:
				if !tt.wantMsg {
					t.Fatalf("got a message, want task in %s", tt.wantState)
				}
			case *a2atype.Task:
				if r.Status.State != tt.wantState {
					t.Fatalf("state = %s, want %s", r.Status.State, tt.wantState)
				}
			}
			if len(tt.remote.cancelled) != 0 {
				t.Fatalf("cancelled %v, want no cancel on a delegation that finished", tt.remote.cancelled)
			}
		})
	}
}

func TestSendAndWait_CancelsRemoteTaskWhenCallEndsEarly(t *testing.T) {
	cancelledByCaller := func() (context.Context, context.CancelFunc) {
		ctx, cancel := context.WithCancel(context.Background())
		time.AfterFunc(20*time.Millisecond, cancel)
		return ctx, cancel
	}
	timedOut := func() (context.Context, context.CancelFunc) {
		return context.WithTimeout(context.Background(), 20*time.Millisecond)
	}

	tests := []struct {
		name       string
		newCtx     func() (context.Context, context.CancelFunc)
		stream     func(context.Context) iter.Seq2[a2atype.Event, error]
		cancelErr  error
		wantCancel []a2atype.TaskID
		wantInErr  []string
	}{
		{name: "timeout cancels the running task", newCtx: timedOut, stream: hangsAfter(taskIn(a2atype.TaskStateWorking)),
			wantCancel: []a2atype.TaskID{"task-1"}, wantInErr: []string{"no result within", "task-1 cancelled"}},
		{name: "caller cancellation cancels the running task", newCtx: cancelledByCaller, stream: hangsAfter(taskIn(a2atype.TaskStateWorking)),
			wantCancel: []a2atype.TaskID{"task-1"}, wantInErr: []string{"cancelled by its caller", "task-1 cancelled"}},
		{name: "timeout before the task is known has nothing to cancel", newCtx: timedOut, stream: hangsAfter(),
			wantInErr: []string{"no result within"}},
		{name: "a failed cancel is reported but the call still fails", newCtx: timedOut, stream: hangsAfter(taskIn(a2atype.TaskStateWorking)),
			cancelErr: errors.New("boom"), wantCancel: []a2atype.TaskID{"task-1"}, wantInErr: []string{"no result within", "cancelling remote task task-1 failed", "boom"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx, stop := tt.newCtx()
			defer stop()
			remote := &fakeRemote{stream: tt.stream, cancelErr: tt.cancelErr}
			s := &remoteA2AState{name: "worker", callTimeout: 20 * time.Millisecond}

			got, err := s.sendAndWait(ctx, remote, sendReq())

			if err == nil || got != nil {
				t.Fatalf("got (%v, %v), want an error and no result", got, err)
			}
			for _, want := range tt.wantInErr {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q does not contain %q", err, want)
				}
			}
			if len(remote.cancelled) != len(tt.wantCancel) || (len(tt.wantCancel) > 0 && remote.cancelled[0] != tt.wantCancel[0]) {
				t.Errorf("cancelled = %v, want %v", remote.cancelled, tt.wantCancel)
			}
			if len(tt.wantCancel) > 0 && !remote.cancelCtxLive {
				t.Error("tasks/cancel was sent on the already-ended call context")
			}
		})
	}
}

func TestSendAndWait_ResumeCancelsTheKnownTask(t *testing.T) {
	// A HITL resume names the task up front, so it can be cancelled even if the stream never yields.
	req := sendReq()
	req.Message.TaskID = "task-9"
	remote := &fakeRemote{stream: hangsAfter()}
	s := &remoteA2AState{name: "worker"}
	ctx, stop := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer stop()

	if _, err := s.sendAndWait(ctx, remote, req); err == nil {
		t.Fatal("want an error")
	}
	if len(remote.cancelled) != 1 || remote.cancelled[0] != "task-9" {
		t.Fatalf("cancelled = %v, want [task-9]", remote.cancelled)
	}
}

func TestWithCallTimeout(t *testing.T) {
	ctx, cancel := (&remoteA2AState{}).withCallTimeout(context.Background())
	defer cancel()
	if _, ok := ctx.Deadline(); ok {
		t.Error("no callTimeout must not add a deadline")
	}
	ctx, cancel = (&remoteA2AState{callTimeout: time.Minute}).withCallTimeout(context.Background())
	defer cancel()
	if _, ok := ctx.Deadline(); !ok {
		t.Error("callTimeout must add a deadline")
	}
}
