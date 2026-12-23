package session

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	a2atype "github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/types"

	apia2a "github.com/kagent-dev/kagent/go/api/a2a"
	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
	"github.com/kagent-dev/kagent/go/api/v1alpha3"
	"github.com/kagent-dev/kagent/go/core/internal/database"
	"github.com/kagent-dev/kagent/go/core/internal/scheduling"
	"github.com/kagent-dev/kagent/go/core/pkg/auth"
	"github.com/kagent-dev/kagent/go/pkg/telemetry/conv"
)

// Only task reads are implemented. Any dispatch or runtime access in these
// permission tests fails immediately through the nil dependencies.
type interactionTestStore struct {
	*database.Client
	task        *a2atype.Task
	taskLookups int
	taskReads   int
	dispatchErr error
	reservedIDs []string
	// shareHistoryIDs records each read of a share's copy of a conversation.
	shareHistoryIDs []string
}

func (s *interactionTestStore) ReserveSessionDispatch(_ context.Context, _ string, _ uuid.UUID, initialMessageID string, _ *database.TurnSender) error {
	s.reservedIDs = append(s.reservedIDs, initialMessageID)
	return s.dispatchErr
}

func TestPrepareSendStampsInboundTimeline(t *testing.T) {
	for _, test := range []struct {
		name     string
		taskID   a2atype.TaskID
		accepted bool
	}{
		{name: "opening"},
		{name: "reply", taskID: "task"},
		{name: "accepted retry", accepted: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			id := uuid.NewString()
			agent := types.NamespacedName{Namespace: "team-a", Name: "assistant"}
			stored := &apiv1.Session{Id: id, ContextId: id, State: apiv1.RuntimeState_RUNTIME_STATE_READY,
				Operation: apiv1.RuntimeOperation_RUNTIME_OPERATION_NONE,
				Agent:     &apiv1.AgentProvenance{Ref: &apiv1.ResourceReference{Namespace: agent.Namespace, Name: agent.Name}}}
			original := a2atype.NewMessage(a2atype.MessageRoleUser, a2atype.NewTextPart("Approved"))
			originalPosition := time.Now().Add(-time.Hour).UTC()
			apia2a.SetTimelinePosition(original, originalPosition)
			tasks := &interactionTestStore{task: &a2atype.Task{ID: "task", ContextID: id,
				Status: a2atype.TaskStatus{State: a2atype.TaskStateInputRequired}, History: []*a2atype.Message{original}}}
			if test.accepted {
				tasks.dispatchErr = database.ErrMessageAccepted
			}
			service := NewInteractionService(tasks, nil, NewService(&serviceTestStore{getResult: stored}, serviceTestAuthorizer{}, nil), nil, false, false)
			message := a2atype.NewMessage(a2atype.MessageRoleUser, a2atype.NewTextPart("Approved"))
			message.ID, message.ContextID, message.TaskID = original.ID, id, test.taskID
			apia2a.SetTimelinePosition(message, time.Unix(1, 0))
			before := time.Now().UTC()
			prepared, err := service.PrepareSend(serviceTestContext("alice"), agent, &a2atype.SendMessageRequest{Message: message})
			if err != nil {
				t.Fatal(err)
			}
			if test.accepted {
				position, ok := apia2a.TimelinePosition(prepared.AcceptedTask.History[0])
				if !ok || !position.Equal(originalPosition) || prepared.DispatchID != uuid.Nil {
					t.Fatal("accepted retry changed the original timeline or granted dispatch")
				}
				return
			}
			position, ok := apia2a.TimelinePosition(message)
			if !ok || position.Before(before) || position.After(time.Now().UTC()) || prepared.DispatchID == uuid.Nil {
				t.Fatalf("dispatched input position = %v, want server time after %v", position, before)
			}
		})
	}
}

func TestPrepareSendRetriesAcceptedOpening(t *testing.T) {
	for _, scenario := range []struct {
		name        string
		withContext bool
	}{{"with context", true}, {"without context", false}} {
		t.Run(scenario.name, func(t *testing.T) {
			t.Run("Given an accepted opening, when the caller repeats it, assert that only the saved task is returned", func(t *testing.T) {
				prepared, task, err := retryAcceptedOpening(t, scenario.withContext, "hello")
				require.NoError(t, err)
				require.Equal(t, task.ContextID, prepared.Session.ContextId)
				require.Equal(t, task, prepared.AcceptedTask)
				require.Equal(t, uuid.Nil, prepared.DispatchID)
			})
			t.Run("Given an accepted opening, when the caller changes its text under the same ID, assert that the retry is rejected", func(t *testing.T) {
				prepared, _, err := retryAcceptedOpening(t, scenario.withContext, "different")
				require.ErrorIs(t, err, a2atype.ErrInvalidRequest)
				require.Nil(t, prepared)
			})
		})
	}
}

func retryAcceptedOpening(t *testing.T, withContext bool, retryText string) (*PreparedSend, *a2atype.Task, error) {
	t.Helper()
	ctx := serviceTestContext("alice")
	agent := types.NamespacedName{Namespace: "team-a", Name: "assistant"}
	store := &retrySessionStore{serviceTestStore: &serviceTestStore{}}
	tasks := &interactionTestStore{}
	service := NewInteractionService(tasks, retryAgentService{}, NewService(store, serviceTestAuthorizer{}, serviceTestWorkflow{}), nil, false, false)
	original := a2atype.NewMessage(a2atype.MessageRoleUser, a2atype.NewTextPart("hello"))
	first, err := service.PrepareSend(ctx, agent, &a2atype.SendMessageRequest{Message: original})
	require.NoError(t, err)
	require.NotEqual(t, uuid.Nil, first.DispatchID)
	require.NotEmpty(t, original.ContextID)
	tasks.task = a2atype.NewSubmittedTask(original, original)
	tasks.dispatchErr = database.ErrMessageAccepted
	retry := a2atype.NewMessage(a2atype.MessageRoleUser, a2atype.NewTextPart(retryText))
	retry.ID = original.ID
	if withContext {
		retry.ContextID = original.ContextID
	}
	prepared, err := service.PrepareSend(ctx, agent, &a2atype.SendMessageRequest{Message: retry})
	return prepared, tasks.task, err
}

type retrySessionStore struct{ *serviceTestStore }

func (s *retrySessionStore) CreateSession(ctx context.Context, session *apiv1.Session, requestID string) (*apiv1.Session, bool, error) {
	if s.getResult != nil && requestID == s.requestID {
		return s.getResult, false, nil
	}
	session.ContextId = session.Id
	s.getResult = session
	return s.serviceTestStore.CreateSession(ctx, session, requestID)
}

type retryAgentService struct{}

func (retryAgentService) Get(context.Context, types.NamespacedName) (*v1alpha3.Agent, error) {
	return &v1alpha3.Agent{}, nil
}

func TestPrepareSendReservesTaskOpeningMessages(t *testing.T) {
	for _, test := range []struct {
		name   string
		taskID a2atype.TaskID
		want   string
	}{
		{name: "opening a task in an existing conversation", want: "opening"},
		{name: "continuing a task", taskID: "task"},
	} {
		t.Run(test.name, func(t *testing.T) {
			id := uuid.NewString()
			agent := types.NamespacedName{Namespace: "team-a", Name: "assistant"}
			stored := &apiv1.Session{Id: id, ContextId: id, State: apiv1.RuntimeState_RUNTIME_STATE_READY,
				Operation: apiv1.RuntimeOperation_RUNTIME_OPERATION_NONE,
				Agent:     &apiv1.AgentProvenance{Ref: &apiv1.ResourceReference{Namespace: agent.Namespace, Name: agent.Name}}}
			tasks := &interactionTestStore{task: &a2atype.Task{ID: "task", ContextID: id, Status: a2atype.TaskStatus{State: a2atype.TaskStateInputRequired}}}
			service := NewInteractionService(tasks, nil, NewService(&serviceTestStore{getResult: stored}, serviceTestAuthorizer{}, nil), nil, false, false)
			message := a2atype.NewMessage(a2atype.MessageRoleUser, a2atype.NewTextPart("hello"))
			message.ID, message.ContextID, message.TaskID = "opening", id, test.taskID
			_, err := service.PrepareSend(serviceTestContext("alice"), agent, &a2atype.SendMessageRequest{Message: message})
			require.NoError(t, err)
			require.Equal(t, []string{test.want}, tasks.reservedIDs)
		})
	}
}

func (s *interactionTestStore) SessionForTask(context.Context, string) (string, error) {
	s.taskLookups++
	return s.task.ContextID, nil
}

func (s *interactionTestStore) GetSessionTask(context.Context, string, string, *int) (*a2atype.Task, error) {
	s.taskReads++
	return s.task, nil
}

// A share's holder reads the share's copy of the conversation.
func (s *interactionTestStore) GetSessionShareTask(_ context.Context, historyID, _ string, _ *int) (*a2atype.Task, error) {
	s.taskReads++
	s.shareHistoryIDs = append(s.shareHistoryIDs, historyID)
	return s.task, nil
}

func (s *interactionTestStore) ListSessionShareTasks(_ context.Context, historyID, _ string, _ a2atype.TaskState, _ *time.Time, _ int, _ *int) ([]*a2atype.Task, int, error) {
	s.taskReads++
	s.shareHistoryIDs = append(s.shareHistoryIDs, historyID)
	return []*a2atype.Task{s.task}, 1, nil
}

func (s *interactionTestStore) ListAgentTasks(context.Context, []string, string, a2atype.TaskState, *time.Time, int, *int) ([]*a2atype.Task, int, error) {
	s.taskReads++
	return []*a2atype.Task{s.task}, 1, nil
}

func (s *interactionTestStore) GetSettledSessionTask(context.Context, string, string, *int) (*a2atype.Task, error) {
	s.taskReads++
	return s.task, nil
}

func (s *interactionTestStore) GetAcceptedMessage(_ context.Context, _, messageID string) (string, *a2atype.Message, error) {
	for _, message := range s.task.History {
		if message.ID == messageID {
			return string(s.task.ID), message, nil
		}
	}
	return "", nil, database.ErrNotFound
}

func (s *interactionTestStore) GetSessionTaskByMessage(context.Context, string, string, string) (*a2atype.Task, error) {
	s.taskReads++
	return s.task, nil
}

func (s *interactionTestStore) GetTaskPushConfig(context.Context, string, string, string) (*database.TaskPushConfig, error) {
	s.taskReads++
	return &database.TaskPushConfig{ID: "callback", URL: "https://receiver.example/callback"}, nil
}

func (s *interactionTestStore) ListTaskPushConfigs(context.Context, string, string, string, int) ([]database.TaskPushConfig, error) {
	s.taskReads++
	return []database.TaskPushConfig{{ID: "callback", URL: "https://receiver.example/callback"}}, nil
}

func TestTaskPageTokenRejectsInvalidUTF8(t *testing.T) {
	_, err := decodeTaskPageToken("invalid")
	if err == nil {
		t.Fatal("invalid UTF-8 page token was accepted")
	}
}

func TestInteractionsEnforcePermissionsWithoutGateway(t *testing.T) {
	id := uuid.NewString()
	agent := types.NamespacedName{Namespace: "team-a", Name: "assistant"}
	for _, operation := range []struct {
		name string
		verb auth.Verb
		// live marks a read of the conversation as it is now, which a share's
		// holder never gets: they read it as it was shared.
		live bool
		call func(context.Context, *InteractionService, types.NamespacedName) error
	}{
		{name: "settled task", verb: auth.VerbGet, call: func(ctx context.Context, s *InteractionService, agent types.NamespacedName) error {
			_, err := s.GetSettledTask(ctx, agent, id, "task", nil)
			return err
		}},
		{name: "send result", verb: auth.VerbCreate, call: func(ctx context.Context, s *InteractionService, agent types.NamespacedName) error {
			_, err := s.GetSendResult(ctx, agent, &a2atype.Message{ID: "input", ContextID: id}, "task", nil)
			return err
		}},
		{name: "cancel result", verb: auth.VerbUpdate, call: func(ctx context.Context, s *InteractionService, agent types.NamespacedName) error {
			_, err := s.GetCancelResult(ctx, agent, "task")
			return err
		}},
		{name: "accepted message", verb: auth.VerbCreate, call: func(ctx context.Context, s *InteractionService, agent types.NamespacedName) error {
			_, err := s.GetTaskByMessage(ctx, agent, &a2atype.Message{ID: "input", ContextID: id})
			return err
		}},
		{name: "revoke send", verb: auth.VerbCreate, call: func(ctx context.Context, s *InteractionService, agent types.NamespacedName) error {
			_, err := s.RevokeSend(ctx, agent, &a2atype.Message{ID: "input", ContextID: id}, uuid.New(), false)
			return err
		}},
		{name: "get", verb: auth.VerbGet, call: func(ctx context.Context, s *InteractionService, agent types.NamespacedName) error {
			_, err := s.GetTask(ctx, agent, &a2atype.GetTaskRequest{ID: "task"})
			return err
		}},
		{name: "list", verb: auth.VerbGet, call: func(ctx context.Context, s *InteractionService, agent types.NamespacedName) error {
			_, err := s.ListTasks(ctx, agent, &a2atype.ListTasksRequest{ContextID: id})
			return err
		}},
		{name: "push create", verb: auth.VerbCreate, call: func(ctx context.Context, s *InteractionService, agent types.NamespacedName) error {
			_, err := s.CreateTaskPushConfig(ctx, agent, &a2atype.PushConfig{TaskID: "task", ID: "callback", URL: "https://receiver.example/callback", Auth: &a2atype.PushAuthInfo{Scheme: "Bearer"}})
			return err
		}},
		{name: "push get", verb: auth.VerbGet, live: true, call: func(ctx context.Context, s *InteractionService, agent types.NamespacedName) error {
			_, err := s.GetTaskPushConfig(ctx, agent, &a2atype.GetTaskPushConfigRequest{TaskID: "task", ID: "callback"})
			return err
		}},
		{name: "push list", verb: auth.VerbGet, live: true, call: func(ctx context.Context, s *InteractionService, agent types.NamespacedName) error {
			_, err := s.ListTaskPushConfigs(ctx, agent, &a2atype.ListTaskPushConfigRequest{TaskID: "task"})
			return err
		}},
		{name: "push delete", verb: auth.VerbDelete, call: func(ctx context.Context, s *InteractionService, agent types.NamespacedName) error {
			return s.DeleteTaskPushConfig(ctx, agent, &a2atype.DeleteTaskPushConfigRequest{TaskID: "task", ID: "callback"})
		}},
		{name: "subscribe", verb: auth.VerbGet, live: true, call: func(ctx context.Context, s *InteractionService, agent types.NamespacedName) error {
			_, _, err := s.PrepareTaskSubscription(ctx, agent, &a2atype.SubscribeToTaskRequest{ID: "task"})
			return err
		}},
		{name: "cancel", verb: auth.VerbUpdate, call: func(ctx context.Context, s *InteractionService, agent types.NamespacedName) error {
			_, _, err := s.PrepareCancelTask(ctx, agent, &a2atype.CancelTaskRequest{ID: "task"})
			return err
		}},
		{name: "send", verb: auth.VerbCreate, call: func(ctx context.Context, s *InteractionService, agent types.NamespacedName) error {
			_, err := s.PrepareSend(ctx, agent, &a2atype.SendMessageRequest{Message: &a2atype.Message{ID: "input", ContextID: id}})
			return err
		}},
		{name: "reply", verb: auth.VerbUpdate, call: func(ctx context.Context, s *InteractionService, agent types.NamespacedName) error {
			_, err := s.PrepareSend(ctx, agent, &a2atype.SendMessageRequest{Message: &a2atype.Message{ID: "input", TaskID: "task"}})
			return err
		}},
	} {
		for _, test := range []struct {
			name   string
			ctx    context.Context
			agent  types.NamespacedName
			denied bool
			getErr error
			want   error
		}{
			{name: "unauthenticated", ctx: context.Background(), agent: agent, want: a2atype.ErrUnauthenticated},
			{name: "missing Agent", ctx: serviceTestContext("visitor"), want: a2atype.ErrInvalidRequest},
			{name: "denied caller", ctx: serviceTestContext("visitor"), agent: agent, denied: true, want: a2atype.ErrUnauthorized},
			{name: "missing session", ctx: serviceTestContext("visitor"), agent: agent, getErr: database.ErrNotFound, want: a2atype.ErrTaskNotFound},
			{name: "read-only share", ctx: auth.ShareContextTo(serviceTestContext("visitor"), &auth.ShareContext{SessionID: id, UserID: "owner"}), agent: agent},
			{name: "denied share recipient", ctx: auth.ShareContextTo(serviceTestContext("visitor"), &auth.ShareContext{SessionID: id, UserID: "owner"}), agent: agent, denied: true, want: a2atype.ErrUnauthorized},
			{name: "other Agent", ctx: auth.ShareContextTo(serviceTestContext("visitor"), &auth.ShareContext{SessionID: id, UserID: "owner"}), agent: types.NamespacedName{Namespace: "team-a", Name: "other"}, denied: true, want: a2atype.ErrUnauthorized},
		} {
			t.Run(operation.name+"/"+test.name, func(t *testing.T) {
				stored := &apiv1.Session{Id: id, ContextId: id, State: apiv1.RuntimeState_RUNTIME_STATE_SUSPENDED,
					Agent: &apiv1.AgentProvenance{Ref: &apiv1.ResourceReference{Namespace: agent.Namespace, Name: agent.Name}}}
				sessionStore := &serviceTestStore{getResult: stored, getErr: test.getErr}
				authorizer := &recordingAuthorizer{denied: map[string]bool{id: test.denied}}
				if test.getErr != nil {
					sessionStore.getResult = nil
				}
				tasks := &interactionTestStore{task: &a2atype.Task{ID: "task", ContextID: id, Status: a2atype.TaskStatus{State: a2atype.TaskStateCompleted}}}
				service := NewInteractionService(tasks, nil, NewService(sessionStore, authorizer, nil), nil, false, false)
				want := test.want
				_, shared := auth.ShareContextFrom(test.ctx)
				if shared && (operation.verb != auth.VerbGet || operation.live) {
					want = a2atype.ErrUnauthorized
				}
				// No A2A SDK tenant or interceptor is installed for this call.
				err := operation.call(test.ctx, service, test.agent)
				if !errors.Is(err, want) {
					t.Fatalf("operation error = %v, want %v", err, want)
				}
				if want != nil && tasks.taskReads != 0 {
					t.Fatal("unauthorized operation read task content")
				}
				if want == nil && (tasks.taskReads != 1 || sessionStore.getCreator != "owner") {
					t.Fatal("shared history was not read through its owner")
				}
				if _, authenticated := auth.AuthSessionFrom(test.ctx); !authenticated && tasks.taskLookups != 0 {
					t.Fatal("unauthenticated operation looked up a task")
				}
				if test.denied && !shared && (authorizer.verb != operation.verb || authorizer.resource.Type != "Session" || authorizer.resource.Name != id) {
					t.Fatalf("operation used the wrong permission: %+v", authorizer)
				}
			})
		}
	}
}

func TestInteractionsRequireAgentForUnfilteredTaskList(t *testing.T) {
	service := NewInteractionService(nil, nil, nil, nil, false, false)
	for _, agent := range []types.NamespacedName{
		{},
		{Namespace: "team-a"},
		{Name: "assistant"},
		{Namespace: "team-a", Name: "INVALID"},
	} {
		_, err := service.ListTasks(serviceTestContext("alice"), agent, nil)
		if !errors.Is(err, a2atype.ErrInvalidRequest) {
			t.Fatalf("ListTasks(%v) = %v, want invalid Agent before storage", agent, err)
		}
	}
}

func TestExistingConversationDoesNotRequireCurrentAgentGrant(t *testing.T) {
	for _, denySession := range []bool{false, true} {
		t.Run(fmt.Sprintf("session-denied=%v", denySession), func(t *testing.T) {
			id := uuid.NewString()
			agent := types.NamespacedName{Namespace: "team-a", Name: "assistant"}
			stored := &apiv1.Session{Id: id, ContextId: id, Creator: "alice", Agent: &apiv1.AgentProvenance{Ref: &apiv1.ResourceReference{Namespace: agent.Namespace, Name: agent.Name}}, State: apiv1.RuntimeState_RUNTIME_STATE_READY}
			policy := &recordingAuthorizer{deniedTypes: map[string]bool{"Agent": true, "Session": denySession}}
			sessions := NewService(&serviceTestStore{getResult: stored}, policy, serviceTestWorkflow{})
			ctx := serviceTestContext("alice")
			message := a2atype.NewMessage(a2atype.MessageRoleUser, a2atype.NewTextPart("continue"))
			message.ContextID = id
			_, err := NewInteractionService(nil, nil, sessions, nil, false, false).messageSession(ctx, agent, message)
			if denySession {
				if !errors.Is(err, a2atype.ErrUnauthorized) {
					t.Fatalf("error = %v, want Session denial", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if len(policy.resources) != 1 || policy.resources[0] != (auth.Resource{Type: "Session", Name: id}) {
				t.Fatalf("unexpected authorization: %+v", policy.resources)
			}
		})
	}
}

func TestScheduledMessageIDPrefixIsReserved(t *testing.T) {
	id := uuid.NewString()
	agent := types.NamespacedName{Namespace: "team-a", Name: "assistant"}
	stored := &apiv1.Session{
		Id: id, ContextId: id, Creator: "alice", State: apiv1.RuntimeState_RUNTIME_STATE_READY,
		Agent: &apiv1.AgentProvenance{Ref: &apiv1.ResourceReference{Namespace: agent.Namespace, Name: agent.Name}},
	}
	for _, test := range []struct {
		name   string
		ctx    context.Context
		id     string
		wantOK bool
	}{
		{name: "reserved", ctx: serviceTestContext("alice"), id: scheduling.MessageIDPrefix + uuid.NewString()},
		{name: "ordinary", ctx: serviceTestContext("alice"), id: "ordinary", wantOK: true},
		{name: "control plane", ctx: auth.AuthSessionTo(context.Background(), auth.ControlPlaneSession{}), id: scheduling.MessageIDPrefix + uuid.NewString(), wantOK: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			sessions := NewService(&serviceTestStore{getResult: stored}, &recordingAuthorizer{}, serviceTestWorkflow{})
			message := a2atype.NewMessage(a2atype.MessageRoleUser, a2atype.NewTextPart("continue"))
			message.ID, message.ContextID = test.id, id
			_, err := NewInteractionService(nil, nil, sessions, nil, false, false).messageSession(test.ctx, agent, message)
			if test.wantOK {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, a2atype.ErrInvalidParams)
			}
		})
	}
}

func TestScheduledMessageIDPrefixCannotStartAConversation(t *testing.T) {
	store := &serviceTestStore{}
	sessions := NewService(store, &recordingAuthorizer{}, serviceTestWorkflow{})
	message := a2atype.NewMessage(a2atype.MessageRoleUser, a2atype.NewTextPart("hello"))
	message.ID = scheduling.MessageIDPrefix + uuid.NewString()
	agent := types.NamespacedName{Namespace: "team-a", Name: "assistant"}
	_, err := NewInteractionService(nil, nil, sessions, nil, false, false).PrepareSend(serviceTestContext("alice"), agent, &a2atype.SendMessageRequest{Message: message})
	require.ErrorIs(t, err, a2atype.ErrInvalidParams)
	require.Nil(t, store.createInput)
}

type pagedInteractionStore struct {
	*interactionTestStore
	tasks []*a2atype.Task
}

func (s *pagedInteractionStore) ListAgentTasks(_ context.Context, _ []string, afterID string, _ a2atype.TaskState, _ *time.Time, limit int, _ *int) ([]*a2atype.Task, int, error) {
	var page []*a2atype.Task
	for _, task := range s.tasks {
		if string(task.ID) > afterID && len(page) < limit {
			page = append(page, task)
		}
	}
	return page, len(s.tasks), nil
}

func TestListTasksEndsPageBySize(t *testing.T) {
	id := uuid.NewString()
	agent := types.NamespacedName{Namespace: "team-a", Name: "assistant"}
	stored := &apiv1.Session{Id: id, ContextId: id, Creator: "alice", State: apiv1.RuntimeState_RUNTIME_STATE_READY,
		Agent: &apiv1.AgentProvenance{Ref: &apiv1.ResourceReference{Namespace: agent.Namespace, Name: agent.Name}}}
	// Three 5 MiB tasks: two fit under MaxTaskPageBytes, the third does not.
	big := strings.Repeat("x", 5<<20)
	var tasks []*a2atype.Task
	for _, taskID := range []a2atype.TaskID{"task-1", "task-2", "task-3"} {
		tasks = append(tasks, &a2atype.Task{ID: taskID, ContextID: id, Artifacts: []*a2atype.Artifact{{ID: "a", Parts: a2atype.ContentParts{a2atype.NewTextPart(big)}}}})
	}
	service := NewInteractionService(&pagedInteractionStore{interactionTestStore: &interactionTestStore{}, tasks: tasks}, nil,
		NewService(&serviceTestStore{getResult: stored}, serviceTestAuthorizer{}, nil), nil, false, false)
	list := func(token string) *a2atype.ListTasksResponse {
		response, err := service.ListTasks(serviceTestContext("alice"), agent, &a2atype.ListTasksRequest{ContextID: id, IncludeArtifacts: true, PageToken: token})
		require.NoError(t, err)
		return response
	}

	first := list("")
	require.Len(t, first.Tasks, 2)
	require.Equal(t, base64.RawURLEncoding.EncodeToString([]byte("task-2")), first.NextPageToken)

	second := list(first.NextPageToken)
	require.Len(t, second.Tasks, 1)
	require.Equal(t, a2atype.TaskID("task-3"), second.Tasks[0].ID)
	require.Empty(t, second.NextPageToken)
}

type principalSession auth.Principal

func (s principalSession) Principal() auth.Principal { return auth.Principal(s) }

func TestTurnSenderNamesTheAuthenticatedPrincipal(t *testing.T) {
	session := &apiv1.Session{Id: "session", Creator: "owner"}
	for _, tt := range []struct {
		name string
		auth auth.Session
		want *database.TurnSender
	}{
		{name: "person", auth: principalSession(auth.Principal{ID: "alice"}), want: &database.TurnSender{Kind: conv.KagentTurnSenderPrincipal, PrincipalID: "alice"}},
		{name: "service account", auth: principalSession(auth.Principal{ID: auth.PrincipalID("kubernetes:cluster", "uid"), Claims: map[string]any{"username": "system:serviceaccount:team-a:bot"}}), want: &database.TurnSender{Kind: conv.KagentTurnSenderPrincipal, PrincipalID: auth.PrincipalID("kubernetes:cluster", "uid")}},
		{name: "runtime on its creator's behalf", auth: principalSession(auth.Principal{ID: "actor", RuntimeBinding: &auth.RuntimeBinding{SessionID: "caller", CreatorID: "alice"}}), want: &database.TurnSender{Kind: conv.KagentTurnSenderActor, PrincipalID: "alice", CallerSessionID: "caller"}},
		{name: "controller on the session creator's behalf", auth: auth.ControlPlaneSession{}, want: &database.TurnSender{Kind: conv.KagentTurnSenderController, PrincipalID: "owner"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, turnSender(auth.AuthSessionTo(t.Context(), tt.auth), session))
		})
	}
	require.Nil(t, turnSender(t.Context(), session), "an unauthenticated context has no sender")
}
