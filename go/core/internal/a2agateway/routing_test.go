package a2agateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	a2a "github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2asrv"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
	"github.com/kagent-dev/kagent/go/api/v1alpha3"
	"github.com/kagent-dev/kagent/go/core/internal/database"
	"github.com/kagent-dev/kagent/go/core/internal/service/serviceerrors"
	sessionsvc "github.com/kagent-dev/kagent/go/core/internal/service/session"
	"github.com/kagent-dev/kagent/go/core/pkg/auth"
)

const gatewayTestAgent = "team-a/assistant"

type gatewayTestAgents struct {
	store      *gatewayTestStore
	authorizer auth.Authorizer
}

func (s gatewayTestAgents) Get(ctx context.Context, ref types.NamespacedName) (*v1alpha3.Agent, error) {
	authSession, ok := auth.AuthSessionFrom(ctx)
	if !ok {
		return nil, serviceerrors.NewUnauthenticated("authentication required", nil)
	}
	if err := s.authorizer.Check(ctx, authSession.Principal(), auth.VerbGet, auth.Resource{Type: "Agent", Namespace: ref.Namespace, Name: ref.Name}); err != nil {
		return nil, serviceerrors.NewPermissionDenied("not authorized", err)
	}
	if s.store.err != nil {
		if s.store.err == database.ErrNotFound {
			return nil, serviceerrors.NewNotFound("Agent not found", s.store.err)
		}
		return nil, s.store.err
	}
	return &v1alpha3.Agent{ObjectMeta: metav1.ObjectMeta{Namespace: ref.Namespace, Name: ref.Name}, Status: v1alpha3.AgentStatus{LatestSuccessfulRevision: "revision-1"}}, nil
}

type gatewayTestWorkflow struct {
	*sessionsvc.ActorWorkflow
	store *gatewayTestStore
}

func (w gatewayTestWorkflow) QueueResumeRecovery(_ context.Context, sessionID string) {
	w.store.queuedResumes = append(w.store.queuedResumes, sessionID)
}

func (gatewayTestWorkflow) Upgrade(_ context.Context, session *apiv1.Session) (*apiv1.Session, error) {
	return session, nil
}

func (w gatewayTestWorkflow) Revert(_ context.Context, session *apiv1.Session) (*apiv1.Session, error) {
	w.store.reverts++
	if w.store.revertErr != nil {
		return nil, w.store.revertErr
	}
	if w.store.onRevert != nil {
		w.store.onRevert()
	}
	return session, nil
}

func (w gatewayTestWorkflow) RuntimeCrashed(context.Context, *apiv1.Session) (bool, error) {
	w.store.crashChecks++
	return w.store.crashed, w.store.crashErr
}

func (gatewayTestWorkflow) Create(_ context.Context, session *apiv1.Session) (*apiv1.Session, error) {
	return session, nil
}

func newTestSessions(store *gatewayTestStore, authorizer auth.Authorizer) *sessionsvc.Service {
	return sessionsvc.NewService(store, authorizer, gatewayTestWorkflow{store: store})
}

func newTestGateway(store *gatewayTestStore, authorizer auth.Authorizer, dialer *gatewayTestDialer, url string) a2asrv.RequestHandler {
	interactions := sessionsvc.NewInteractionService(store, gatewayTestAgents{store, authorizer}, newTestSessions(store, authorizer), gatewayTestWorkflow{store: store}, false, true)
	return New(interactions, dialer, url)
}

func (s *gatewayTestStore) SessionForTask(context.Context, string) (string, error) {
	if s.taskErr != nil {
		return "", s.taskErr
	}
	if s.session == nil {
		return "", database.ErrNotFound
	}
	return s.session.Id, nil
}

func TestGatewayTaskRoutingAndAgentIsolation(t *testing.T) {
	for _, tc := range []struct {
		name, tenant, contextID string
		want                    error
	}{
		{"task only", gatewayTestAgent, "", nil},
		{"matching context", gatewayTestAgent, gatewayTestID, nil},
		{"conflicting context", gatewayTestAgent, uuid.NewString(), a2a.ErrInvalidRequest},
		{"different Agent", "team-a/other", "", a2a.ErrUnauthorized},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &gatewayTestStore{session: gatewayTestSession()}
			runtime := &gatewayTestRuntime{}
			gateway := newTestGateway(store, &gatewayTestAuthorizer{}, &gatewayTestDialer{client: gatewayTestClient(t, runtime)}, "")
			req := gatewayTestRequest()
			req.Tenant, req.Message.ContextID, req.Message.TaskID = tc.tenant, tc.contextID, "task"
			result, err := gateway.SendMessage(gatewayTestContext(), req)
			if tc.want != nil {
				require.ErrorIs(t, err, tc.want)
				require.False(t, runtime.sent)
				return
			}
			require.NoError(t, err)
			require.Equal(t, gatewayTestID, result.(*a2a.Task).ContextID)
			require.Equal(t, a2a.TaskID("task"), runtime.sentTaskID)
		})
	}
}

func TestShareCannotCreateConversation(t *testing.T) {
	ctx := auth.ShareContextTo(gatewayTestContext(), &auth.ShareContext{SessionID: gatewayTestID, UserID: "alice"})
	gateway := newTestGateway(&gatewayTestStore{session: gatewayTestSession()}, &gatewayTestAuthorizer{}, &gatewayTestDialer{}, "")
	req := gatewayTestRequest()
	req.Message.ContextID = ""
	_, err := gateway.SendMessage(ctx, req)
	require.ErrorIs(t, err, a2a.ErrUnauthorized)
}

func TestInitialStreamingRetrySubscribesWithoutRedispatch(t *testing.T) {
	opening := gatewayTestRequest().Message
	task := &a2a.Task{ID: "accepted-task", ContextID: gatewayTestID, Status: a2a.TaskStatus{State: a2a.TaskStateWorking}, History: []*a2a.Message{opening}}
	store := &gatewayTestStore{session: gatewayTestSession(), task: task, replay: task, reserveErr: database.ErrMessageAccepted}
	runtime := &gatewayTestRuntime{subscribeEvent: task}
	gateway := newTestGateway(store, &gatewayTestAuthorizer{}, &gatewayTestDialer{client: gatewayTestClient(t, runtime)}, "")
	req := gatewayTestRequest()
	req.Message.ID = opening.ID
	req.Message.ContextID = ""
	events := gateway.SendStreamingMessage(gatewayTestContext(), req)
	for event, err := range events {
		require.NoError(t, err)
		require.Equal(t, task.ID, event.TaskInfo().TaskID)
		break
	}
	require.Equal(t, 1, runtime.subscribeCalls)
	require.False(t, runtime.sent)
}

func TestListWithoutContextRestrictsShareToOneConversation(t *testing.T) {
	store := &gatewayTestStore{session: gatewayTestSession()}
	gateway := newTestGateway(store, &gatewayTestAuthorizer{}, &gatewayTestDialer{}, "")
	ctx := auth.ShareContextTo(gatewayTestContext(), &auth.ShareContext{SessionID: gatewayTestID, UserID: "alice", HistoryID: gatewayTestShareHistoryID})
	_, err := gateway.ListTasks(ctx, &a2a.ListTasksRequest{Tenant: gatewayTestAgent})
	require.NoError(t, err)
	require.Equal(t, gatewayTestID, store.id, "the share is checked against its own Session")
	require.Equal(t, gatewayTestShareHistoryID, store.shareHistoryID)
	require.Nil(t, store.listedIDs, "a share's holder reads no live conversation")
}

func TestSendRecoveryDisabled(t *testing.T) {
	for _, scenario := range []struct {
		name             string
		pending, refused bool
		reserveErr       error
		want             error
		reason           string
	}{
		{name: "an admitted recovery", pending: true, want: a2a.ErrUnsupportedOperation},
		{name: "an open turn", reserveErr: database.ErrActiveTurn, want: a2a.ErrUnsupportedOperation, reason: "KAGENT_TURN_ACTIVE"},
		{name: "a checkpoint in progress", reserveErr: database.ErrConflict, want: a2a.ErrUnsupportedOperation},
		{name: "a runtime refusal", refused: true, want: sessionsvc.ErrSendNotAccepted, reason: "KAGENT_SEND_NOT_ACCEPTED"},
	} {
		t.Run("Given automatic recovery is disabled, when a send encounters "+scenario.name+", assert that it refuses without reverting", func(t *testing.T) {
			session := gatewayTestSession()
			if scenario.pending {
				session.State, session.Operation = apiv1.RuntimeState_RUNTIME_STATE_FAILED, apiv1.RuntimeOperation_RUNTIME_OPERATION_REVERT
			}
			store := &gatewayTestStore{session: session, revoked: scenario.refused, taskErr: database.ErrNotFound, reserveErr: scenario.reserveErr}
			runtime := &gatewayTestRuntime{}
			if scenario.refused {
				runtime.onSend = func() error { return a2a.ErrInternalError }
			}
			authorizer := &gatewayTestAuthorizer{}
			interactions := sessionsvc.NewInteractionService(store, gatewayTestAgents{store, authorizer}, newTestSessions(store, authorizer), gatewayTestWorkflow{store: store}, false, false)
			gateway := New(interactions, &gatewayTestDialer{client: gatewayTestClient(t, runtime)}, gatewayTestURL)
			_, err := gateway.SendMessage(gatewayTestContext(), gatewayTestRequest())
			require.ErrorIs(t, err, scenario.want)
			require.Equal(t, scenario.reason, errorInfoReason(err))
			require.Zero(t, store.reverts)
			if scenario.reserveErr != nil {
				require.Equal(t, 1, store.reserveCalls)
			}
		})
	}
}

// errorInfoReason is the kagent reason a refusal carries in its ErrorInfo metadata.
func errorInfoReason(err error) string {
	refusal, ok := errors.AsType[*a2a.Error](err)
	if !ok {
		return ""
	}
	meta, _ := refusal.ErrorInfo().Value["metadata"].(map[string]string)
	return meta["reason"]
}

func TestFreshUnarySendCanSettleAfterReplayBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		task := &a2a.Task{ID: "fresh-task", ContextID: gatewayTestID, Status: a2a.TaskStatus{State: a2a.TaskStateCompleted}}
		start := time.Now()
		store := &gatewayTestStore{session: gatewayTestSession(), task: task, settledRead: func() error {
			if time.Since(start) < blockingReplayWait+time.Second {
				return database.ErrConflict
			}
			return nil
		}}
		runtime := &gatewayTestRuntime{task: task}
		gateway := newTestGateway(store, &gatewayTestAuthorizer{}, &gatewayTestDialer{client: gatewayTestClient(t, runtime)}, "")
		result, err := gateway.SendMessage(gatewayTestContext(), gatewayTestRequest())
		require.NoError(t, err)
		require.Equal(t, task, result)
		require.Equal(t, 1, runtime.sendCalls)
	})
}

func TestBlockingReplayWireError(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		opening := gatewayTestRequest()
		task := &a2a.Task{ID: "accepted-task", ContextID: gatewayTestID, Status: a2a.TaskStatus{State: a2a.TaskStateWorking}, History: []*a2a.Message{opening.Message}}
		store := &gatewayTestStore{session: gatewayTestSession(), task: task, replay: task, reserveErr: database.ErrMessageAccepted}
		handler := NewHTTPHandler(newTestGateway(store, &gatewayTestAuthorizer{}, nil, ""), httpTestAuthenticator{}, nil)
		body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": "retry", "method": "SendMessage", "params": opening})
		require.NoError(t, err)
		req := httptest.NewRequest(http.MethodPost, HTTPPathPrefix+gatewayTestAgent, bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer valid")
		req.Header.Set(a2a.SvcParamVersion, string(a2a.Version))
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		var reply struct {
			Result json.RawMessage
			Error  struct {
				Code int
				Data []struct {
					Metadata map[string]string
				}
			}
		}
		require.Equal(t, http.StatusOK, res.Code)
		require.NoError(t, json.Unmarshal(res.Body.Bytes(), &reply))
		require.Empty(t, reply.Result)
		require.Equal(t, -32603, reply.Error.Code)
		require.NotEmpty(t, reply.Error.Data)
		require.Equal(t, "KAGENT_REPLAY_WAIT_EXPIRED", reply.Error.Data[0].Metadata["reason"])
		require.Equal(t, string(task.ID), reply.Error.Data[0].Metadata["taskId"])
	})
}

func TestBlockingReplayPreservesErrors(t *testing.T) {
	for _, sc := range []struct {
		name          string
		readErr, want error
	}{
		{"Given a shorter caller deadline, when the caller replays the opening, assert that the replay returns the caller deadline error", database.ErrConflict, context.DeadlineExceeded},
		{"Given a missing task at settlement, when the caller replays the opening, assert that the replay returns task not found", database.ErrNotFound, a2a.ErrTaskNotFound},
	} {
		t.Run(sc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				opening := gatewayTestRequest()
				task := &a2a.Task{ID: "accepted-task", ContextID: gatewayTestID, Status: a2a.TaskStatus{State: a2a.TaskStateWorking}, History: []*a2a.Message{opening.Message}}
				store := &gatewayTestStore{session: gatewayTestSession(), task: task, replay: task, reserveErr: database.ErrMessageAccepted, settledRead: func() error { return sc.readErr }}
				gateway := newTestGateway(store, &gatewayTestAuthorizer{}, nil, "")
				ctx, cancel := context.WithTimeout(gatewayTestContext(), time.Second)
				defer cancel()
				result, err := gateway.SendMessage(ctx, opening)
				require.ErrorIs(t, err, sc.want)
				require.Nil(t, result)
				require.Zero(t, store.revokeCalls)
			})
		})
	}
}

func TestBlockingReplayBudget(t *testing.T) {
	for _, sc := range []struct {
		name    string
		readErr error
	}{
		{"Given a task that stays working, when the caller replays the opening, assert that the replay wait expires before the caller deadline", nil},
		{"Given an unpublished task event, when the caller replays the opening, assert that the replay wait expires before the caller deadline", database.ErrConflict},
	} {
		t.Run(sc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				opening := gatewayTestRequest()
				task := &a2a.Task{ID: "accepted-task", ContextID: gatewayTestID, Status: a2a.TaskStatus{State: a2a.TaskStateWorking}, History: []*a2a.Message{opening.Message}}
				store := &gatewayTestStore{session: gatewayTestSession(), task: task, replay: task, reserveErr: database.ErrMessageAccepted, settledRead: func() error { return sc.readErr }}
				gateway := newTestGateway(store, &gatewayTestAuthorizer{}, &gatewayTestDialer{}, "")
				ctx, cancel := context.WithTimeout(gatewayTestContext(), 2*blockingReplayWait)
				defer cancel()
				start := time.Now()
				result, err := gateway.SendMessage(ctx, opening)
				require.ErrorIs(t, err, a2a.ErrInternalError)
				require.Equal(t, "KAGENT_REPLAY_WAIT_EXPIRED", errorInfoReason(err))
				require.Nil(t, result)
				require.Equal(t, blockingReplayWait, time.Since(start))
				require.NoError(t, ctx.Err())
				require.Zero(t, store.revokeCalls)
			})
		})
	}
}
