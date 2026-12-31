package e2e_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	a2atype "github.com/a2aproject/a2a-go/v2/a2a"
	a2apb "github.com/a2aproject/a2a-go/v2/a2apb/v1"
	"github.com/a2aproject/a2a-go/v2/a2apb/v1/pbconv"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	ateapipb "go.ate.dev/substrate/api/ateapi/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/durationpb"
	"k8s.io/apimachinery/pkg/util/wait"

	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
	"github.com/kagent-dev/kagent/go/core/test/e2efixture"
)

func TestScheduledRunCronAndManualExecution(t *testing.T) {
	t.Parallel()
	forEachHarness(t, func(t *testing.T, harness testHarness) {
		// Independent schedules can wait for the same cron tick.
		t.Parallel()
		target := interactionTarget(t)
		f := newScheduledFixture(t, harness, target, startInteractionMock(t), false, 2*time.Minute)
		var first *apiv1.ScheduledRunExecution
		require.NoError(t, wait.PollUntilContextTimeout(f.ctx, time.Second, 90*time.Second, true, func(ctx context.Context) (bool, error) {
			result, err := f.schedules.ListScheduledRunExecutions(ctx, &apiv1.ListScheduledRunExecutionsRequest{ScheduledRunId: f.schedule.GetId()})
			if err != nil {
				return false, err
			}
			if len(result.GetExecutions()) == 0 {
				return false, nil
			}
			first = result.GetExecutions()[0]
			return true, nil
		}), "wait for cron firing")
		require.NotNil(t, first.GetScheduledTime())
		require.True(t, first.GetScheduledTime().AsTime().Equal(f.schedule.GetNextExecutionTime().AsTime()))
		paused := proto.Clone(f.schedule.GetConfig()).(*apiv1.ScheduledRunConfig)
		paused.Paused = true
		updated, err := f.schedules.UpdateScheduledRun(f.ctx, &apiv1.UpdateScheduledRunRequest{ScheduledRunId: f.schedule.GetId(), Etag: f.schedule.GetEtag(), Config: paused})
		require.NoError(t, err)
		require.Nil(t, updated.GetScheduledRun().GetNextExecutionTime())
		first = f.waitExecution(t, first.GetId(), apiv1.ScheduledRunExecutionState_SCHEDULED_RUN_EXECUTION_STATE_SUCCEEDED)
		f.assertCompletedTask(t, first)

		// A manual trigger works while paused; retrying its request ID is one firing.
		request := &apiv1.TriggerScheduledRunRequest{ScheduledRunId: f.schedule.GetId(), RequestId: uuid.NewString()}
		manual, err := f.schedules.TriggerScheduledRun(f.ctx, request)
		require.NoError(t, err)
		retried, err := f.schedules.TriggerScheduledRun(f.ctx, request)
		require.NoError(t, err)
		require.Equal(t, manual.GetExecution().GetId(), retried.GetExecution().GetId())
		second := f.waitExecution(t, manual.GetExecution().GetId(), apiv1.ScheduledRunExecutionState_SCHEDULED_RUN_EXECUTION_STATE_SUCCEEDED)
		require.NotEqual(t, first.GetSessionId(), second.GetSessionId())
		f.assertCompletedTask(t, second)

		// Continuing the conversation does not replace the original execution's task.
		conversation := &interactionFixture{ctx: f.ctx, client: f.tasks, sessions: f.sessions, sessionID: second.GetSessionId(), contextID: second.GetSessionId(), tenant: f.schedule.GetAgent().GetNamespace() + "/" + f.schedule.GetAgent().GetName()}
		_, _, continued := conversation.send(t, "What is 2+2?")
		require.NotEqual(t, second.GetTaskId(), string(continued.ID))
		retained, err := f.schedules.GetScheduledRunExecution(f.ctx, &apiv1.GetScheduledRunExecutionRequest{ExecutionId: second.GetId()})
		require.NoError(t, err)
		require.Equal(t, second.GetTaskId(), retained.GetExecution().GetTaskId())

		_, err = f.schedules.DeleteScheduledRun(f.ctx, &apiv1.DeleteScheduledRunRequest{ScheduledRunId: f.schedule.GetId()})
		require.NoError(t, err)
		require.NoError(t, e2efixture.DeleteIdleSession(f.ctx, f.sessions, first.GetSessionId()))
		retained, err = f.schedules.GetScheduledRunExecution(f.ctx, &apiv1.GetScheduledRunExecutionRequest{ExecutionId: first.GetId()})
		require.NoError(t, err)
		require.Equal(t, first.GetSessionId(), retained.GetExecution().GetSessionId())
		require.Equal(t, first.GetState(), retained.GetExecution().GetState())
	})
}

func TestScheduledRunTimeout(t *testing.T) {
	t.Parallel()
	forEachHarness(t, func(t *testing.T, harness testHarness) {
		t.Parallel()
		target := interactionTarget(t)
		modelURL, started := startBlockingInteractionMock(t)
		// Template preparation finishes before triggering; leave time for the new
		// session to reach the blocking model while exercising a real deadline.
		f := newScheduledFixture(t, harness, target, modelURL, true, 20*time.Second)
		execution := f.trigger(t)
		select {
		case <-started:
		case <-time.After(45 * time.Second):
			t.Fatal("scheduled agent did not reach the blocking model")
		}
		execution = f.waitExecution(t, execution.GetId(), apiv1.ScheduledRunExecutionState_SCHEDULED_RUN_EXECUTION_STATE_TIMED_OUT)
		require.NotEmpty(t, execution.GetFailureReason())
		require.False(t, execution.GetCompletedAt().AsTime().Before(execution.GetDeadline().AsTime()))
		require.Equal(t, a2atype.TaskStateCanceled, f.task(t, execution).Status.State)
		f.assertQuiescent(t, execution)
	})
}

func TestScheduledRunTargetsSession(t *testing.T) {
	t.Parallel()
	forEachHarness(t, func(t *testing.T, harness testHarness) {
		t.Parallel()
		t.Run("Given a session with a conversation, when its schedule is triggered twice at once, assert that both prompts run in that session one after the other", func(t *testing.T) {
			target := interactionTarget(t)
			conversation := newInteractionFixture(t, harness, target, startInteractionMock(t))
			_, _, opening := conversation.send(t, "What is 2+2?")
			f := &scheduledFixture{ctx: conversation.ctx, schedules: apiv1.NewScheduledRunServiceClient(e2efixture.Conn(t, target)), sessions: conversation.sessions, system: conversation.system, tasks: conversation.client}
			created, err := f.schedules.CreateScheduledRun(f.ctx, &apiv1.CreateScheduledRunRequest{
				RequestId: uuid.NewString(), SessionId: conversation.sessionID,
				Config: &apiv1.ScheduledRunConfig{Name: harness.name, Schedule: "* * * * *", TimeZone: "UTC", Prompt: "What is 2+2?", Paused: true, ExecutionTimeout: durationpb.New(2 * time.Minute)},
			})
			require.NoError(t, err)
			f.schedule = created.GetScheduledRun()
			t.Cleanup(func() {
				cleanupCtx, cancel := context.WithTimeout(metadata.AppendToOutgoingContext(context.Background(), "x-user-id", e2efixture.UserID), time.Minute)
				defer cancel()
				if _, err := f.schedules.DeleteScheduledRun(cleanupCtx, &apiv1.DeleteScheduledRunRequest{ScheduledRunId: f.schedule.GetId()}); err != nil {
					t.Errorf("delete schedule: %v", err)
				}
			})
			require.Equal(t, conversation.sessionID, f.schedule.GetSessionId())
			require.Equal(t, conversation.tenant, f.schedule.GetAgent().GetNamespace()+"/"+f.schedule.GetAgent().GetName())

			// The second firing arrives while the first is pending or running, so
			// it has to wait its turn rather than be refused.
			first, second := f.trigger(t), f.trigger(t)
			first = f.waitExecution(t, first.GetId(), apiv1.ScheduledRunExecutionState_SCHEDULED_RUN_EXECUTION_STATE_SUCCEEDED)
			second = f.waitExecution(t, second.GetId(), apiv1.ScheduledRunExecutionState_SCHEDULED_RUN_EXECUTION_STATE_SUCCEEDED)

			require.Equal(t, conversation.sessionID, first.GetSessionId())
			require.Equal(t, conversation.sessionID, second.GetSessionId())
			require.NotEqual(t, first.GetTaskId(), second.GetTaskId())
			require.NotContains(t, []string{first.GetTaskId(), second.GetTaskId()}, string(opening.ID))
			require.False(t, second.GetCompletedAt().AsTime().Before(first.GetCompletedAt().AsTime()))
			for _, execution := range []*apiv1.ScheduledRunExecution{first, second} {
				task := f.task(t, execution)
				require.Equal(t, a2atype.TaskStateCompleted, task.Status.State)
				require.Contains(t, e2efixture.TaskText(task), "The answer is 4.")
			}
			// The owner can keep using the conversation afterwards.
			_, _, followUp := conversation.send(t, "What is 2+2?")
			require.Equal(t, a2atype.TaskStateCompleted, followUp.Status.State)
		})
	})
}

type scheduledFixture struct {
	ctx       context.Context
	schedules apiv1.ScheduledRunServiceClient
	sessions  apiv1.SessionServiceClient
	system    apiv1.SystemServiceClient
	tasks     a2apb.A2AServiceClient
	schedule  *apiv1.ScheduledRun
}

func newScheduledFixture(t *testing.T, harness testHarness, target, modelURL string, paused bool, timeout time.Duration) *scheduledFixture {
	t.Helper()
	template := createInteractionTemplate(t, harness, modelURL)
	conn := e2efixture.Conn(t, target)
	ctx, cancel := context.WithTimeout(metadata.AppendToOutgoingContext(t.Context(), "x-user-id", "e2e", a2atype.SvcParamVersion, string(a2atype.Version)), 5*time.Minute)
	t.Cleanup(cancel)
	f := &scheduledFixture{ctx: ctx, schedules: apiv1.NewScheduledRunServiceClient(conn), sessions: apiv1.NewSessionServiceClient(conn), system: apiv1.NewSystemServiceClient(conn), tasks: a2apb.NewA2AServiceClient(conn)}
	created, err := f.schedules.CreateScheduledRun(ctx, &apiv1.CreateScheduledRunRequest{
		RequestId: uuid.NewString(),
		Agent:     &apiv1.ResourceReference{Namespace: "kagent", Name: template},
		Config:    &apiv1.ScheduledRunConfig{Name: t.Name(), Schedule: "* * * * *", TimeZone: "UTC", Prompt: "What is 2+2?", Paused: paused, ExecutionTimeout: durationpb.New(timeout)},
	})
	require.NoError(t, err)
	f.schedule = created.GetScheduledRun()
	require.NotNil(t, f.schedule)
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(metadata.AppendToOutgoingContext(context.Background(), "x-user-id", "e2e"), 2*time.Minute)
		defer cleanupCancel()
		_, err := f.schedules.DeleteScheduledRun(cleanupCtx, &apiv1.DeleteScheduledRunRequest{ScheduledRunId: f.schedule.GetId()})
		if err != nil {
			t.Errorf("delete schedule: %v", err)
		}
		executions, err := f.schedules.ListScheduledRunExecutions(cleanupCtx, &apiv1.ListScheduledRunExecutionsRequest{ScheduledRunId: f.schedule.GetId(), Page: &apiv1.PageRequest{Limit: 100}})
		if err != nil {
			t.Errorf("list executions for cleanup: %v", err)
			return
		}
		for _, execution := range executions.GetExecutions() {
			if execution.GetSessionId() == "" {
				continue
			}
			if err := e2efixture.DeleteIdleSession(cleanupCtx, f.sessions, execution.GetSessionId()); err != nil {
				t.Errorf("delete scheduled session: %v", err)
			}
		}
	})
	return f
}

func (f *scheduledFixture) trigger(t *testing.T) *apiv1.ScheduledRunExecution {
	t.Helper()
	result, err := f.schedules.TriggerScheduledRun(f.ctx, &apiv1.TriggerScheduledRunRequest{ScheduledRunId: f.schedule.GetId(), RequestId: uuid.NewString()})
	require.NoError(t, err)
	return result.GetExecution()
}

func (f *scheduledFixture) waitExecution(t *testing.T, id string, want apiv1.ScheduledRunExecutionState) *apiv1.ScheduledRunExecution {
	t.Helper()
	var execution *apiv1.ScheduledRunExecution
	err := wait.PollUntilContextTimeout(f.ctx, time.Second, 3*time.Minute, true, func(ctx context.Context) (bool, error) {
		callCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		result, err := f.schedules.GetScheduledRunExecution(callCtx, &apiv1.GetScheduledRunExecutionRequest{ExecutionId: id})
		if status.Code(err) == codes.Unavailable || status.Code(err) == codes.DeadlineExceeded {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		execution = result.GetExecution()
		if execution.GetState() == want {
			return true, nil
		}
		if execution.GetCompletedAt() != nil {
			return false, fmt.Errorf("execution ended in %s: %s", execution.GetState(), execution.GetFailureReason())
		}
		return false, nil
	})
	require.NoError(t, err, "last execution: %v", execution)
	require.NotEmpty(t, execution.GetSessionId())
	require.Equal(t, "e2e", execution.GetCreator())
	return execution
}

func (f *scheduledFixture) task(t *testing.T, execution *apiv1.ScheduledRunExecution) *a2atype.Task {
	t.Helper()
	request, err := pbconv.ToProtoGetTaskRequest(&a2atype.GetTaskRequest{Tenant: f.schedule.GetAgent().GetNamespace() + "/" + f.schedule.GetAgent().GetName(), ID: a2atype.TaskID(execution.GetTaskId())})
	require.NoError(t, err)
	result, err := f.tasks.GetTask(f.ctx, request)
	require.NoError(t, err)
	task, err := pbconv.FromProtoTask(result)
	require.NoError(t, err)
	session, err := f.sessions.GetSession(f.ctx, &apiv1.GetSessionRequest{SessionId: execution.GetSessionId()})
	require.NoError(t, err)
	require.NotEmpty(t, session.GetSession().GetContextId())
	require.Equal(t, session.GetSession().GetContextId(), task.ContextID)
	return task
}

func (f *scheduledFixture) assertCompletedTask(t *testing.T, execution *apiv1.ScheduledRunExecution) {
	t.Helper()
	task := f.task(t, execution)
	require.Equal(t, a2atype.TaskStateCompleted, task.Status.State)
	require.Contains(t, e2efixture.TaskText(task), "The answer is 4.")
	f.assertQuiescent(t, execution)
}

func (f *scheduledFixture) assertQuiescent(t *testing.T, execution *apiv1.ScheduledRunExecution) {
	t.Helper()
	result, err := f.sessions.GetSession(f.ctx, &apiv1.GetSessionRequest{SessionId: execution.GetSessionId()})
	require.NoError(t, err)
	// The public A2A authority identifies the Actor without reading internal DB state.
	actorName, rest, _ := strings.Cut(result.GetSession().GetA2AAuthority(), ".")
	atespace, _, _ := strings.Cut(rest, ".")
	require.NotEmpty(t, atespace)
	require.NotEmpty(t, actorName)
	require.NoError(t, wait.PollUntilContextTimeout(f.ctx, time.Second, 30*time.Second, true, func(ctx context.Context) (bool, error) {
		for token := ""; ; {
			page, err := f.system.ListSubstrateActors(ctx, &apiv1.ListSubstrateActorsRequest{
				Atespace: atespace,
				Page:     &apiv1.PageRequest{Limit: 100, PageToken: token},
			})
			if err != nil {
				return false, err
			}
			if page.GetAteApiError() != "" {
				return false, fmt.Errorf("Substrate actors: %s", page.GetAteApiError())
			}
			for _, actor := range page.GetActors() {
				if actor.GetMetadata().GetName() == actorName && actor.GetMetadata().GetAtespace() == atespace {
					state := actor.GetStatus().GetState()
					return state == ateapipb.ActorState_ACTOR_STATE_SUSPENDED, nil
				}
			}
			token = page.GetPage().GetNextPageToken()
			if token == "" {
				return false, nil
			}
		}
	}), "scheduled Actor %s should release its worker", actorName)
}

func startScheduledRecoveryModel(t *testing.T) (string, <-chan struct{}, func(), *atomic.Int32) {
	t.Helper()
	// This proxy runs on the host, so its upstream must use the local mock URL.
	upstream, err := url.Parse(startMockLLMServer(t, interactionMocks, "mocks/invoke_agent.json"))
	require.NoError(t, err)
	proxy := httputil.NewSingleHostReverseProxy(upstream)
	started, release := make(chan struct{}), make(chan struct{})
	var startedOnce, releaseOnce sync.Once
	calls := &atomic.Int32{}
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		_ = r.Body.Close()
		r.Body = io.NopCloser(bytes.NewReader(body))
		// Match the complete JSON string value. Native clients also send probes
		// and title requests that embed the prompt in a longer instruction.
		if !bytes.Contains(body, []byte(`"What is 2+2?"`)) {
			proxy.ServeHTTP(w, r)
			return
		}
		calls.Add(1)
		startedOnce.Do(func() { close(started) })
		select {
		case <-r.Context().Done():
			return
		case <-release:
			proxy.ServeHTTP(w, r)
		}
	}))
	require.NoError(t, server.Listener.Close())
	server.Listener, err = net.Listen("tcp", "0.0.0.0:0")
	require.NoError(t, err)
	server.Start()
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(func() { unblock(); server.Close() })
	return e2efixture.ReachableModelURL(t, server.URL), started, unblock, calls
}
