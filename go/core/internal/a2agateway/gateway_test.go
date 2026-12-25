package a2agateway

import (
	"context"
	"encoding/json"
	"errors"
	"iter"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	a2atype "github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2aclient"
	a2agrpc "github.com/a2aproject/a2a-go/v2/a2agrpc/v1"
	a2apb "github.com/a2aproject/a2a-go/v2/a2apb/v1"
	"github.com/a2aproject/a2a-go/v2/a2apb/v1/pbconv"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/proto"

	apia2a "github.com/kagent-dev/kagent/go/api/a2a"
	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
	"github.com/kagent-dev/kagent/go/core/internal/database"
	sessionsvc "github.com/kagent-dev/kagent/go/core/internal/service/session"
	"github.com/kagent-dev/kagent/go/core/pkg/auth"
)

const (
	gatewayTestID        = "8bd650a8-9775-488f-8bc1-0d52bf7bdcab"
	gatewayTestContextID = gatewayTestID
	gatewayTestURL       = "https://gateway.example"
)

type gatewayTestAuthSession struct{}

func (gatewayTestAuthSession) Principal() auth.Principal {
	return auth.Principal{ID: "alice"}
}

type gatewayTestStore struct {
	*database.Client
	pushConfig       *a2atype.PushConfig
	pushErr          error
	pushSessionID    string
	pushMessageID    string
	reserveCalls     int
	revokeCalls      int
	revokeContextErr error
	reserveErr       error
	initialID        string
	listedIDs        []string
	shareHistoryID   string
	revoked          bool
	queuedResumes    []string
	onRevoke         func()
	reverts          int
	onRevert         func()
	revertErr        error
	crashed          bool
	crashErr         error
	crashChecks      int
	session          *apiv1.Session
	revision         *database.RuntimeRevision
	err              error
	task             *a2atype.Task
	tasks            []*a2atype.Task
	total            int
	historyLength    *int
	taskErr          error
	replay           *a2atype.Task
	stored           []a2atype.Event
	id, userID       string
	unscoped         bool
	settledRead      func() error
	created          map[string]*apiv1.Session
}

func (s *gatewayTestStore) RegisterSessionPushNotification(_ context.Context, sessionID, messageID, taskID string, config *a2atype.PushConfig) error {
	s.pushConfig, s.pushSessionID, s.pushMessageID = config, sessionID, messageID
	return s.pushErr
}

func (s *gatewayTestStore) ReserveSessionDispatch(_ context.Context, _ string, _ uuid.UUID, initialID string) error {
	s.reserveCalls++
	s.initialID = initialID
	return s.reserveErr
}

func (s *gatewayTestStore) RevokeSessionDispatch(ctx context.Context, _ string, _ uuid.UUID, _ string) (bool, error) {
	if s.onRevoke != nil {
		s.onRevoke()
	}
	s.revokeCalls++
	s.revokeContextErr = ctx.Err()
	return s.revoked, nil
}

func (s *gatewayTestStore) GetSessionByID(_ context.Context, id string) (*apiv1.Session, error) {
	s.id, s.userID = id, ""
	s.unscoped = true
	return s.session, s.err
}

func (s *gatewayTestStore) GetSession(_ context.Context, id, userID string) (*apiv1.Session, error) {
	s.id, s.userID = id, userID
	if s.err == nil && (s.session == nil || id != s.session.Id) {
		return nil, database.ErrNotFound
	}
	return s.session, s.err
}

func (s *gatewayTestStore) CreateSession(_ context.Context, request *apiv1.Session, requestID string) (*apiv1.Session, bool, error) {
	if s.created == nil {
		return s.session, true, s.err
	}
	key := request.Creator + "/" + requestID
	if existing := s.created[key]; existing != nil {
		return existing, false, nil
	}
	session := gatewayTestSession()
	session.Id, session.ContextId, session.Agent, session.Creator = request.Id, request.Id, request.Agent, request.Creator
	s.created[key], s.session = session, session
	return session, true, nil
}

func (s *gatewayTestStore) ListSessions(_ context.Context, query database.SessionQuery) ([]*apiv1.Session, error) {
	if s.err != nil {
		return nil, s.err
	}
	if s.session == nil || s.session.Id <= query.AfterID {
		return nil, nil
	}
	if query.Agent != nil && (query.Agent.Namespace != s.session.GetAgent().GetRef().GetNamespace() || query.Agent.Name != s.session.GetAgent().GetRef().GetName()) {
		return nil, nil
	}
	return []*apiv1.Session{s.session}, nil
}

func (s *gatewayTestStore) GetRuntimeRevision(context.Context, string) (*database.RuntimeRevision, error) {
	return s.revision, nil
}

func (s *gatewayTestStore) GetSessionTask(_ context.Context, _ string, taskID string, historyLength *int) (*a2atype.Task, error) {
	s.historyLength = historyLength
	if s.taskErr != nil {
		return nil, s.taskErr
	}
	if s.task == nil || string(s.task.ID) != taskID {
		return nil, database.ErrNotFound
	}
	return s.task, nil
}

// A share's holder reads the share's copy of the conversation, addressed by
// its history and never by the live Session.
func (s *gatewayTestStore) GetSessionShareTask(ctx context.Context, historyID, taskID string, historyLength *int) (*a2atype.Task, error) {
	s.shareHistoryID = historyID
	return s.GetSessionTask(ctx, "", taskID, historyLength)
}

func (s *gatewayTestStore) ListSessionShareTasks(_ context.Context, historyID, _ string, _ a2atype.TaskState, _ *time.Time, _ int, historyLength *int) ([]*a2atype.Task, int, error) {
	s.shareHistoryID = historyID
	s.historyLength = historyLength
	return s.tasks, s.total, s.taskErr
}

func (s *gatewayTestStore) ListAgentTasks(_ context.Context, ids []string, _ string, _ a2atype.TaskState, _ *time.Time, _ int, historyLength *int) ([]*a2atype.Task, int, error) {
	s.listedIDs = ids
	s.historyLength = historyLength
	return s.tasks, s.total, s.taskErr
}

func (s *gatewayTestStore) GetSettledSessionTask(ctx context.Context, sessionID, taskID string, historyLength *int) (*a2atype.Task, error) {
	if s.settledRead != nil {
		if err := s.settledRead(); err != nil {
			return nil, err
		}
	}
	return s.GetSessionTask(ctx, sessionID, taskID, historyLength)
}

type gatewayTestAuthorizer struct {
	principal auth.Principal
	err       error
	verb      auth.Verb
	resource  auth.Resource
}

func (a *gatewayTestAuthorizer) Check(_ context.Context, principal auth.Principal, verb auth.Verb, resource auth.Resource) error {
	a.principal, a.verb, a.resource = principal, verb, resource
	return a.err
}

type gatewayTestDialer struct {
	client  *a2aclient.Client
	session *apiv1.Session
	err     error
}

func (d *gatewayTestDialer) Dial(_ context.Context, session *apiv1.Session) (*a2aclient.Client, error) {
	d.session = session
	return d.client, d.err
}

type gatewayTestRuntime struct {
	a2aclient.Transport
	sent           bool
	destroyed      bool
	task           *a2atype.Task
	taskErr        error
	taskResults    []*a2atype.Task
	getTaskCalls   int
	subscribeEvent a2atype.Event
	streamState    a2atype.TaskState
	streamErr      error
	subscribeErr   error
	subscribeCalls int
	cancelErr      error
	sendCalls      int
	sentTaskID     a2atype.TaskID
	sentConfig     *a2atype.SendMessageConfig
	onSend         func() error
	onStream       func(*a2atype.SendMessageRequest)
}

func (r *gatewayTestRuntime) CancelTask(context.Context, a2aclient.ServiceParams, *a2atype.CancelTaskRequest) (*a2atype.Task, error) {
	if r.cancelErr != nil {
		return nil, r.cancelErr
	}
	return r.task, nil
}

func (r *gatewayTestRuntime) GetTask(context.Context, a2aclient.ServiceParams, *a2atype.GetTaskRequest) (*a2atype.Task, error) {
	call := r.getTaskCalls
	r.getTaskCalls++
	if call < len(r.taskResults) {
		return r.taskResults[call], nil
	}
	return r.task, r.taskErr
}

func (r *gatewayTestRuntime) SubscribeToTask(context.Context, a2aclient.ServiceParams, *a2atype.SubscribeToTaskRequest) iter.Seq2[a2atype.Event, error] {
	r.subscribeCalls++
	return func(yield func(a2atype.Event, error) bool) {
		if r.subscribeEvent != nil || r.subscribeErr != nil {
			yield(r.subscribeEvent, r.subscribeErr)
		}
	}
}

func (r *gatewayTestRuntime) SendMessage(_ context.Context, _ a2aclient.ServiceParams, req *a2atype.SendMessageRequest) (a2atype.SendMessageResult, error) {
	r.sent = true
	r.sendCalls++
	r.sentTaskID = req.Message.TaskID
	r.sentConfig = req.Config
	if r.onSend != nil {
		if err := r.onSend(); err != nil {
			return nil, err
		}
	}
	if r.task != nil {
		return r.task, nil
	}
	return &a2atype.Task{ID: "runtime-task", ContextID: req.Message.ContextID, Status: a2atype.TaskStatus{State: a2atype.TaskStateWorking}}, nil
}

func (r *gatewayTestRuntime) SendStreamingMessage(_ context.Context, _ a2aclient.ServiceParams, req *a2atype.SendMessageRequest) iter.Seq2[a2atype.Event, error] {
	r.sentConfig = req.Config
	if r.onStream != nil {
		r.onStream(req)
	}
	return func(yield func(a2atype.Event, error) bool) {
		if r.streamErr != nil {
			yield(nil, r.streamErr)
			return
		}
		if r.task != nil {
			yield(r.task, nil)
			return
		}
		if r.streamState != a2atype.TaskStateUnspecified {
			task := &a2atype.Task{ID: req.Message.TaskID, ContextID: req.Message.ContextID}
			yield(a2atype.NewStatusUpdateEvent(task, r.streamState, a2atype.NewMessage(a2atype.MessageRoleAgent, a2atype.NewTextPart("approve?"))), nil)
			return
		}
		taskID := req.Message.TaskID
		if taskID == "" {
			taskID = "runtime-task"
		}
		yield(&a2atype.Task{ID: taskID, ContextID: req.Message.ContextID, Status: a2atype.TaskStatus{State: a2atype.TaskStateCompleted}}, nil)
	}
}

func (r *gatewayTestRuntime) Destroy() error {
	r.destroyed = true
	return nil
}

func gatewayTestClient(t *testing.T, runtime a2aclient.Transport) *a2aclient.Client {
	t.Helper()
	client, err := a2aclient.NewFromEndpoints(t.Context(), []*a2atype.AgentInterface{{
		URL:             "runtime.test",
		ProtocolBinding: a2atype.TransportProtocolGRPC,
		ProtocolVersion: a2atype.Version,
	}},
		a2aclient.WithDefaultsDisabled(),
		a2aclient.WithTransport(a2atype.TransportProtocolGRPC, a2aclient.TransportFactoryFn(func(context.Context, *a2atype.AgentCard, *a2atype.AgentInterface) (a2aclient.Transport, error) {
			return runtime, nil
		})),
	)
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func gatewayTestContext() context.Context {
	return gatewayTestContextWithRoute("team-a", gatewayTestID)
}

func gatewayTestContextWithRoute(namespace, id string) context.Context {
	ctx := auth.AuthSessionTo(context.Background(), gatewayTestAuthSession{})
	return a2atype.AttachTenant(ctx, namespace+"/assistant")
}

func gatewayTestSession() *apiv1.Session {
	return &apiv1.Session{
		Id: gatewayTestID, ContextId: gatewayTestContextID, Creator: "alice",
		PreparedRevision: "revision-1",
		Agent:            &apiv1.AgentProvenance{Ref: &apiv1.ResourceReference{Namespace: "team-a", Name: "assistant"}},
		A2AAuthority:     "private-runtime-authority",
		State:            apiv1.RuntimeState_RUNTIME_STATE_READY,
		Operation:        apiv1.RuntimeOperation_RUNTIME_OPERATION_NONE,
	}
}

func gatewayTestRequest() *a2atype.SendMessageRequest {
	message := a2atype.NewMessage(a2atype.MessageRoleUser, a2atype.NewTextPart("hello"))
	message.ContextID = gatewayTestID
	return &a2atype.SendMessageRequest{Tenant: gatewayTestAgent, Message: message}
}

// endingRuntime reports whether its stream ran to its end before the gateway
// destroyed the client. With hold set it keeps the stream open until destroyed.
type endingRuntime struct {
	gatewayTestRuntime
	hold   bool
	closed chan struct{}

	mu             sync.Mutex
	endedBeforeEnd bool
}

func (r *endingRuntime) SendStreamingMessage(_ context.Context, _ a2aclient.ServiceParams, req *a2atype.SendMessageRequest) iter.Seq2[a2atype.Event, error] {
	return func(yield func(a2atype.Event, error) bool) {
		if !yield(&a2atype.Task{ID: "runtime-task", ContextID: req.Message.ContextID, Status: a2atype.TaskStatus{State: a2atype.TaskStateCompleted}}, nil) {
			return
		}
		if r.hold {
			<-r.closed
			return
		}
		r.mu.Lock()
		r.endedBeforeEnd = !r.destroyed
		r.mu.Unlock()
	}
}

func (r *endingRuntime) Destroy() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.destroyed {
		r.destroyed = true
		close(r.closed)
	}
	return nil
}

func TestGatewayDrainsTheRuntimeStreamBeforeClosingATerminalTurn(t *testing.T) {
	tests := []struct {
		name      string
		hold      bool
		wantEnded bool
	}{
		{name: "runtime ends its stream", wantEnded: true},
		{name: "runtime keeps its stream open", hold: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			session := gatewayTestSession()
			runtime := &endingRuntime{hold: tt.hold, closed: make(chan struct{})}
			gateway := newTestGateway(&gatewayTestStore{session: session, task: &a2atype.Task{ID: "runtime-task", ContextID: gatewayTestContextID, Status: a2atype.TaskStatus{State: a2atype.TaskStateCompleted}}}, &gatewayTestAuthorizer{}, &gatewayTestDialer{client: gatewayTestClient(t, runtime)}, gatewayTestURL)
			for _, err := range gateway.SendStreamingMessage(gatewayTestContext(), gatewayTestRequest()) {
				if err != nil {
					t.Fatal(err)
				}
			}
			runtime.mu.Lock()
			defer runtime.mu.Unlock()
			if runtime.endedBeforeEnd != tt.wantEnded || !runtime.destroyed {
				t.Fatalf("stream ended before destroy = %v, destroyed = %v", runtime.endedBeforeEnd, runtime.destroyed)
			}
		})
	}
}

func TestGatewayRequiresValidAgentTenant(t *testing.T) {
	gateway := newTestGateway(&gatewayTestStore{session: gatewayTestSession()}, &gatewayTestAuthorizer{}, &gatewayTestDialer{}, gatewayTestURL)
	for _, tenant := range []string{"", "assistant", "INVALID/assistant", "team-a/INVALID", "team-a/assistant/extra"} {
		t.Run(tenant, func(t *testing.T) {
			ctx := auth.AuthSessionTo(t.Context(), gatewayTestAuthSession{})
			request := gatewayTestRequest()
			request.Tenant = tenant
			_, err := gateway.SendMessage(ctx, request)
			require.ErrorIs(t, err, a2atype.ErrInvalidRequest)
		})
	}
}

func TestGatewayHidesInternalErrors(t *testing.T) {
	session := gatewayTestSession()
	for _, test := range []struct {
		name    string
		store   *gatewayTestStore
		dialer  *gatewayTestDialer
		message string
	}{
		{name: "store", store: &gatewayTestStore{err: errors.New("password=secret")}, dialer: &gatewayTestDialer{}, message: a2atype.ErrInternalError.Error()},
		{name: "dialer", store: &gatewayTestStore{session: session}, dialer: &gatewayTestDialer{err: errors.New("internal.host:1234")}, message: "failed to connect to Session runtime"},
	} {
		t.Run(test.name, func(t *testing.T) {
			gateway := newTestGateway(test.store, &gatewayTestAuthorizer{}, test.dialer, gatewayTestURL)
			_, err := gateway.SendMessage(gatewayTestContext(), gatewayTestRequest())
			if err == nil || !strings.Contains(err.Error(), test.message) {
				t.Fatalf("SendMessage() error = %v, want %q", err, test.message)
			}
			if strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), "internal.host") {
				t.Fatalf("SendMessage() leaked internal error: %v", err)
			}
		})
	}
}

func TestGatewayRoutesByGRPCTenant(t *testing.T) {
	session := gatewayTestSession()
	runtime := &gatewayTestRuntime{}
	gateway := newTestGateway(&gatewayTestStore{session: session}, &gatewayTestAuthorizer{}, &gatewayTestDialer{client: gatewayTestClient(t, runtime)}, gatewayTestURL)
	listener := bufconn.Listen(1024 * 1024)
	server := grpc.NewServer(grpc.UnaryInterceptor(func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		return handler(auth.AuthSessionTo(ctx, gatewayTestAuthSession{}), req)
	}))
	a2agrpc.NewHandler(gateway).RegisterWith(server)
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)

	connection, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return listener.Dial() }),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = connection.Close() })
	request, err := pbconv.ToProtoSendMessageRequest(gatewayTestRequest())
	if err != nil {
		t.Fatal(err)
	}
	ctx := metadata.NewOutgoingContext(t.Context(), metadata.Pairs(a2atype.SvcParamVersion, string(a2atype.Version)))
	if _, err := a2apb.NewA2AServiceClient(connection).SendMessage(ctx, request); err != nil {
		t.Fatal(err)
	}
	if !runtime.sent {
		t.Fatal("gRPC request did not reach the Session runtime")
	}
}

func TestRuntimeDialerRequiresAuthority(t *testing.T) {
	if _, err := (&RuntimeDialer{}).Dial(t.Context(), &apiv1.Session{}); err == nil {
		t.Fatal("Dial() accepted an empty runtime authority")
	}
}

func TestGatewayReadsTasksWithoutDialingRuntime(t *testing.T) {
	for _, state := range []a2atype.TaskState{
		a2atype.TaskStateSubmitted, a2atype.TaskStateWorking,
		a2atype.TaskStateInputRequired, a2atype.TaskStateAuthRequired,
		a2atype.TaskStateCompleted, a2atype.TaskStateFailed,
		a2atype.TaskStateCanceled, a2atype.TaskStateRejected,
	} {
		t.Run(string(state), func(t *testing.T) {
			task := &a2atype.Task{
				ID: gatewayTestID, ContextID: gatewayTestContextID,
				Status:    a2atype.TaskStatus{State: state},
				History:   []*a2atype.Message{{ID: "one"}, {ID: "two"}},
				Artifacts: []*a2atype.Artifact{{Name: "result"}},
			}
			store := &gatewayTestStore{session: gatewayTestSession(), task: task, tasks: []*a2atype.Task{task}, total: 1}
			dialer := &gatewayTestDialer{}
			gateway := newTestGateway(store, &gatewayTestAuthorizer{}, dialer, gatewayTestURL)
			historyLength := 1

			got, err := gateway.GetTask(gatewayTestContext(), &a2atype.GetTaskRequest{ID: task.ID, HistoryLength: &historyLength})
			if err != nil || len(got.History) != 1 || len(got.Artifacts) != 1 {
				t.Fatalf("GetTask() = %#v, %v", got, err)
			}
			if store.historyLength == nil || *store.historyLength != historyLength {
				t.Fatal("GetTask did not pass the history limit to persistence")
			}
			store.historyLength = nil
			listed, err := gateway.ListTasks(gatewayTestContext(), &a2atype.ListTasksRequest{HistoryLength: &historyLength})
			if err != nil || len(listed.Tasks) != 1 || len(listed.Tasks[0].History) != 1 || listed.Tasks[0].Artifacts != nil {
				t.Fatalf("ListTasks() = %#v, %v", listed, err)
			}
			if store.historyLength == nil || *store.historyLength != historyLength {
				t.Fatal("ListTasks did not pass the history limit to persistence")
			}
			if dialer.session != nil {
				t.Fatal("task reads dialed the private runtime")
			}
			if len(store.stored) != 0 {
				t.Fatal("task reads persisted runtime state")
			}
		})
	}
}

/*
 * A suspended conversation is still readable, and sending to it is still refused.
 *
 * Both halves matter and they used to be one rule. Every RPC resolved the session
 * through a helper that insisted on READY, which is right for anything needing the
 * worker and wrong for a task list — that comes out of the store, which does not care
 * whether a worker is attached.
 *
 * It became a real fault once conversations started giving their workers back at the
 * end of every turn: opening one to re-read what was said reported "Session is
 * SUSPENDED" as though the transcript had been lost. Resuming on
 * open would have claimed a worker every time somebody glanced at one, which is the
 * thing suspending them exists to avoid.
 */
func TestGatewayReadsTasksWhileSuspended(t *testing.T) {
	session := gatewayTestSession()
	session.State = apiv1.RuntimeState_RUNTIME_STATE_SUSPENDED
	task := &a2atype.Task{ID: gatewayTestID, ContextID: gatewayTestContextID}
	store := &gatewayTestStore{session: session, task: task, tasks: []*a2atype.Task{task}, total: 1}
	gateway := newTestGateway(store, &gatewayTestAuthorizer{}, &gatewayTestDialer{}, gatewayTestURL)

	if _, err := gateway.ListTasks(gatewayTestContext(), &a2atype.ListTasksRequest{Tenant: gatewayTestAgent, ContextID: gatewayTestID}); err != nil {
		t.Fatalf("ListTasks() on a suspended session = %v, want the stored transcript", err)
	}
	if _, err := gateway.GetTask(gatewayTestContext(), &a2atype.GetTaskRequest{ID: task.ID}); err != nil {
		t.Fatalf("GetTask() on a suspended session = %v, want the stored task", err)
	}

	// The other half: what needs the worker is still refused, naming the state. Without
	// this the change would read as "suspended no longer means anything".
	if _, err := gateway.SendMessage(gatewayTestContext(), gatewayTestRequest()); err == nil {
		t.Fatal("SendMessage() to a suspended session succeeded, want a refusal naming the state")
	}
}

func TestGatewayBuildsAgentCardFromAgentRevision(t *testing.T) {
	store := &gatewayTestStore{
		revision: &database.RuntimeRevision{
			Revision: "revision-1",
			AgentCard: &a2apb.AgentCard{
				Name: "assistant", Description: "pinned description", Version: "v1",
				SupportedInterfaces: []*a2apb.AgentInterface{{Url: "http://127.0.0.1:80", ProtocolBinding: "GRPC", ProtocolVersion: "1.0"}},
				Capabilities:        &a2apb.AgentCapabilities{PushNotifications: new(true), Extensions: []*a2apb.AgentExtension{{Uri: "https://kagent.dev/extensions/hitl/v1"}}},
				DefaultInputModes:   []string{"text"}, DefaultOutputModes: []string{"text"},
			},
		},
	}
	authorizer := &gatewayTestAuthorizer{}
	dialer := &gatewayTestDialer{}
	gateway := newTestGateway(store, authorizer, dialer, gatewayTestURL)

	card, err := gateway.GetExtendedAgentCard(gatewayTestContext(), &a2atype.GetExtendedAgentCardRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if card.Name != "assistant" || card.Description != "pinned description" || card.Version != "v1" {
		t.Fatalf("template metadata = %#v", card)
	}
	if len(card.SupportedInterfaces) != 2 ||
		card.SupportedInterfaces[0].URL != gatewayTestURL+HTTPPathPrefix+gatewayTestAgent ||
		card.SupportedInterfaces[0].ProtocolBinding != a2atype.TransportProtocolJSONRPC ||
		card.SupportedInterfaces[1].URL != gatewayTestURL ||
		card.SupportedInterfaces[1].ProtocolBinding != a2atype.TransportProtocolGRPC {
		t.Fatalf("public interfaces = %#v", card.SupportedInterfaces)
	}
	if !card.Capabilities.Streaming || !card.Capabilities.ExtendedAgentCard || !card.Capabilities.PushNotifications {
		t.Fatalf("gateway capabilities = %#v", card.Capabilities)
	}
	// Transport and streaming are the gateway's to state, but extensions describe
	// what the runtime can negotiate. Replacing the whole struct used to drop them,
	// which left a client no way to discover that an agent's question is answerable
	// while the card still looked complete.
	if len(card.Capabilities.Extensions) != 1 || card.Capabilities.Extensions[0].URI != "https://kagent.dev/extensions/hitl/v1" {
		t.Fatalf("runtime extensions = %#v, want the runtime's own preserved", card.Capabilities.Extensions)
	}
	if authorizer.verb != auth.VerbGet || dialer.session != nil {
		t.Fatalf("authorization verb = %q, runtime dialed = %v", authorizer.verb, dialer.session != nil)
	}
}

// A share selects its stored owner only after the recipient passes policy checks.
// A token for another Session must fail even when ordinary policy permits access.
// gatewayTestShareHistoryID names a share's copy of the test conversation.
const gatewayTestShareHistoryID = "55555555-5555-4555-8555-555555555555"

func TestGatewayHonoursSessionShare(t *testing.T) {
	session := gatewayTestSession()
	store := &gatewayTestStore{session: session}
	authorizer := &gatewayTestAuthorizer{}
	runtime := &gatewayTestRuntime{}
	gateway := newTestGateway(store, authorizer, &gatewayTestDialer{client: gatewayTestClient(t, runtime)}, gatewayTestURL)

	ctx := auth.AuthSessionTo(t.Context(), gatewayTestAuthSession{})
	ctx = auth.ShareContextTo(ctx, &auth.ShareContext{
		Token:     "share",
		UserID:    "the-owner",
		SessionID: session.GetId(),
		HistoryID: gatewayTestShareHistoryID,
	})
	ctx = metadata.NewIncomingContext(ctx, metadata.Pairs())

	if _, err := gateway.ListTasks(ctx, &a2atype.ListTasksRequest{Tenant: gatewayTestAgent, ContextID: gatewayTestID}); err != nil {
		t.Fatalf("ListTasks() with a share for this session = %v", err)
	}
	// Read as the owner: the visitor is somebody else, and a session is scoped to
	// its creator.
	if store.userID != "the-owner" {
		t.Fatalf("session read as %q, want the share's owner", store.userID)
	}
	// And from the share's copy: the live conversation has moved on since.
	if store.shareHistoryID != gatewayTestShareHistoryID || store.listedIDs != nil {
		t.Fatalf("tasks read from history %q and sessions %v, want only the share's copy", store.shareHistoryID, store.listedIDs)
	}
	if authorizer.principal.ID != (gatewayTestAuthSession{}).Principal().ID {
		t.Fatal("policy did not use the authenticated recipient")
	}
}

func TestGatewayRefusesAShareForADifferentSession(t *testing.T) {
	session := gatewayTestSession()
	store := &gatewayTestStore{session: session}
	authorizer := &gatewayTestAuthorizer{}
	gateway := newTestGateway(store, authorizer, &gatewayTestDialer{}, gatewayTestURL)

	ctx := auth.AuthSessionTo(t.Context(), gatewayTestAuthSession{})
	// A perfectly valid share — for something else.
	ctx = auth.ShareContextTo(ctx, &auth.ShareContext{
		Token:     "share",
		UserID:    "the-owner",
		SessionID: "00000000-0000-0000-0000-000000000000",
	})
	ctx = metadata.NewIncomingContext(ctx, metadata.Pairs())

	if _, err := gateway.ListTasks(ctx, &a2atype.ListTasksRequest{Tenant: gatewayTestAgent, ContextID: gatewayTestID}); err == nil {
		t.Fatal("a share for another session opened this one")
	}
	if store.userID != "" {
		t.Fatal("a non-matching share reached session storage")
	}
}

// TestGatewayRefusesButPreservesAParkedTurn is the reproduced defect and the
// decision about it. A turn that ends INPUT_REQUIRED holds the session's single
// active-task slot, so every later send was refused as "already has an active
// task" — which reads as a broken agent. But that turn is a *valid pending
// question* (`ask_user` is a long-running call), so the send must be refused with
// a reason the reader can act on, and the question must survive: only the reader
// may give it up.

func TestRuntimeAgentCardAfterBinaryRoundTrip(t *testing.T) {
	for _, description := range []string{"", "description"} {
		t.Run(description, func(t *testing.T) {
			source := &a2apb.AgentCard{Name: "assistant", Description: description, Version: "v1",
				SupportedInterfaces: []*a2apb.AgentInterface{{Url: "http://runtime", ProtocolBinding: "GRPC", ProtocolVersion: "1.0"}},
				Capabilities:        &a2apb.AgentCapabilities{}, DefaultInputModes: []string{"text"}, DefaultOutputModes: []string{"text"}, Skills: []*a2apb.AgentSkill{},
			}
			data, err := proto.Marshal(source)
			if err != nil {
				t.Fatal(err)
			}
			stored := &a2apb.AgentCard{}
			if err := proto.Unmarshal(data, stored); err != nil {
				t.Fatal(err)
			}
			card, err := apia2a.FromProtoAgentCard(stored)
			if err != nil {
				t.Fatal(err)
			}
			if card.Description != description || card.Skills == nil || len(card.Skills) != 0 {
				t.Fatalf("card = %#v", card)
			}
			encoded, err := json.Marshal(card)
			if err != nil {
				t.Fatal(err)
			}
			var response a2atype.AgentCard
			if err := json.Unmarshal(encoded, &response); err != nil {
				t.Fatal(err)
			}
			if response.Name != source.Name || response.Description != description {
				t.Fatalf("protocol response = %s", encoded)
			}
			if stored.Skills != nil || stored.Description != description {
				t.Fatal("conversion changed persisted card")
			}
		})
	}
}

func TestGatewayContextMatchesSessionAndTask(t *testing.T) {
	session := gatewayTestSession()
	store := &gatewayTestStore{session: session, tasks: []*a2atype.Task{{ID: "task", ContextID: session.Id}}}
	runtime := &gatewayTestRuntime{}
	gateway := newTestGateway(store, &gatewayTestAuthorizer{}, &gatewayTestDialer{client: gatewayTestClient(t, runtime)}, "")
	for _, contextID := range []string{"", session.Id} {
		listed, err := gateway.ListTasks(gatewayTestContext(), &a2atype.ListTasksRequest{ContextID: contextID})
		require.NoError(t, err)
		require.Len(t, listed.Tasks, 1)
	}
	request := gatewayTestRequest()
	request.Message.TaskID = "task"
	request.Message.ContextID = uuid.NewString()
	_, err := gateway.SendMessage(gatewayTestContext(), request)
	require.ErrorIs(t, err, a2atype.ErrInvalidRequest)
	request.Message.ContextID = ""
	prepared, err := gateway.SendMessage(gatewayTestContext(), request)
	require.NoError(t, err)
	require.Equal(t, session.Id, prepared.(*a2atype.Task).ContextID)
	require.Equal(t, session.Id, request.Message.ContextID)
}

func TestGatewayObservesPublicationAfterAnotherContinuation(t *testing.T) {
	session := gatewayTestSession()
	current := &a2atype.Task{ID: "task", ContextID: session.ContextId, Status: a2atype.TaskStatus{State: a2atype.TaskStateWorking}}
	runtime := &gatewayTestRuntime{streamState: a2atype.TaskStateInputRequired}
	reads := 0
	store := &gatewayTestStore{session: session, task: current, settledRead: func() error {
		if !runtime.destroyed {
			t.Fatal("publication polling retained the runtime observer connection")
		}
		reads++
		if reads == 1 {
			return database.ErrConflict
		}
		// The waiting boundary was published and another client continued it.
		// The original observer must not wait for INPUT_REQUIRED to recur.
		return nil
	}}
	gateway := newTestGateway(store, &gatewayTestAuthorizer{}, &gatewayTestDialer{client: gatewayTestClient(t, runtime)}, gatewayTestURL)
	request := gatewayTestRequest()
	request.Message.TaskID = current.ID
	request.Config = &a2atype.SendMessageConfig{HistoryLength: new(0)}
	ctx, cancel := context.WithTimeout(gatewayTestContext(), time.Second)
	defer cancel()
	var events int
	for event, err := range gateway.SendStreamingMessage(ctx, request) {
		if err != nil || event != current {
			t.Fatalf("published task = %#v, error = %v", event, err)
		}
		events++
	}
	if events != 1 || reads != 2 || store.historyLength == nil || *store.historyLength != 0 {
		t.Fatalf("events = %d, publication reads = %d, history length = %v", events, reads, store.historyLength)
	}
}

func TestGatewayRecoversUnaryResponseLostDuringFinalization(t *testing.T) {
	for _, failure := range []struct {
		name    string
		err     error
		recover bool
	}{
		{"connection lost", errors.New("runtime connection closed during snapshot"), true},
		// The A2A gRPC transport converts Substrate proxy failures to InternalError.
		{"proxy error", a2atype.NewError(a2atype.ErrInternalError, "upstream call failed: broken pipe"), true},
		{"invalid input", a2atype.ErrInvalidParams, false},
		{"permission denied", a2atype.ErrUnauthorized, false},
	} {
		t.Run(failure.name, func(t *testing.T) {
			for _, state := range []a2atype.TaskState{a2atype.TaskStateCompleted, a2atype.TaskStateInputRequired, a2atype.TaskStateWorking} {
				t.Run(string(state), func(t *testing.T) {
					session := gatewayTestSession()
					current := &a2atype.Task{ID: "task", ContextID: session.ContextId, Status: a2atype.TaskStatus{State: state}}
					lost := failure.err
					store := &gatewayTestStore{session: session, task: current}
					runtime := &gatewayTestRuntime{onSend: func() error {
						store.replay = current
						return lost
					}}
					reads := 0
					store.settledRead = func() error {
						if !runtime.destroyed {
							t.Fatal("recovery retained the runtime connection")
						}
						reads++
						if state != a2atype.TaskStateWorking && reads == 1 {
							return database.ErrConflict
						}
						return nil
					}
					gateway := newTestGateway(store, &gatewayTestAuthorizer{}, &gatewayTestDialer{client: gatewayTestClient(t, runtime)}, gatewayTestURL)
					result, err := gateway.SendMessage(gatewayTestContext(), gatewayTestRequest())
					if failure.recover && state != a2atype.TaskStateWorking {
						if err != nil || result != current || reads != 2 {
							t.Fatalf("recovery = %v, %v; reads = %d", result, err, reads)
						}
					} else if !errors.Is(err, lost) || result != nil {
						t.Fatalf("incomplete task became successful response: %v, %v", result, err)
					}
				})
			}
		})
	}
}

func TestGatewayReportsOnlyRevokedAttemptsAsNotAccepted(t *testing.T) {
	for _, revoked := range []bool{false, true} {
		store := &gatewayTestStore{session: gatewayTestSession(), revoked: revoked, taskErr: database.ErrNotFound}
		failure := a2atype.NewError(a2atype.ErrInternalError, "connection lost before response")
		runtime := &gatewayTestRuntime{onSend: func() error { return failure }}
		gateway := newTestGateway(store, &gatewayTestAuthorizer{}, &gatewayTestDialer{client: gatewayTestClient(t, runtime)}, gatewayTestURL)
		_, err := gateway.SendMessage(gatewayTestContext(), gatewayTestRequest())
		var protocolError *a2atype.Error
		if !errors.As(err, &protocolError) {
			t.Fatalf("unexpected error: %v", err)
		}
		if revoked {
			meta := protocolError.ErrorInfo().Value["metadata"].(map[string]string)
			if meta["reason"] != "KAGENT_SEND_NOT_ACCEPTED" {
				t.Fatalf("missing retry contract: %v", protocolError)
			}
		} else if !errors.Is(err, a2atype.ErrInternalError) {
			t.Fatalf("ambiguous send became retryable: %v", err)
		}
		if runtime.sendCalls != 1 {
			t.Fatalf("retried a transport failure: %d sends", runtime.sendCalls)
		}
		if want := map[bool]int{false: 0, true: 1}[revoked]; store.reverts != want {
			t.Fatalf("reverts = %d, want %d: only a refused send checks for a crashed runtime", store.reverts, want)
		}
	}
}

// A send the runtime may have accepted is not retryable, so a connection lost
// mid-turn must say whether the runtime crashed. A timeout without a confirmed
// crash keeps its status, and an error the runtime itself returned is passed on.
func TestGatewayNamesALostRuntimeForAnAcceptedSend(t *testing.T) {
	connectionLost := func() error {
		failure := a2atype.NewError(a2atype.ErrInternalError, "upstream connection failed")
		failure.TransportCode = "UNAVAILABLE"
		return failure
	}
	routerTimeout := func() error {
		failure := a2atype.NewError(context.DeadlineExceeded, "upstream connection failed")
		failure.TransportCode = "DEADLINE_EXCEEDED"
		return failure
	}
	runtimeError := func() error { return a2atype.NewError(a2atype.ErrInternalError, "model call failed") }
	scenarios := []struct {
		name     string
		failure  func() error
		crashed  bool
		crashErr error
		reason   string
		checks   int
		// want is the error the caller sees; nil means an A2A internal error.
		want error
	}{
		{name: "Given a crashed runtime, when the connection is lost, assert that the send reports the crash",
			failure: connectionLost, crashed: true, reason: sessionsvc.ReasonRuntimeCrashed, checks: 1},
		{name: "Given a running runtime, when the connection is lost, assert that the send reports an unknown outcome",
			failure: connectionLost, reason: sessionsvc.ReasonRuntimeUnavailable, checks: 1},
		{name: "Given an unreadable runtime, when the connection is lost, assert that the send reports an unknown outcome",
			failure: connectionLost, crashErr: status.Error(codes.Unavailable, "control plane unavailable"), reason: sessionsvc.ReasonRuntimeUnavailable, checks: 1},
		{name: "Given a crashed runtime, when the router times out while the caller still waits, assert that the send reports the crash",
			failure: routerTimeout, crashed: true, reason: sessionsvc.ReasonRuntimeCrashed, checks: 1},
		{name: "Given a running runtime, when the router times out while the caller still waits, assert that the timeout is passed on unchanged",
			failure: routerTimeout, checks: 1, want: context.DeadlineExceeded},
		{name: "Given a crashed runtime, when the runtime returned its own error, assert that the error is passed on unchanged",
			failure: runtimeError, crashed: true},
	}
	for _, scenario := range scenarios {
		for _, streaming := range []bool{false, true} {
			name := scenario.name
			if streaming {
				name += " to a streaming caller"
			}
			t.Run(name, func(t *testing.T) {
				store := &gatewayTestStore{session: gatewayTestSession(), taskErr: database.ErrNotFound, crashed: scenario.crashed, crashErr: scenario.crashErr}
				runtime := &gatewayTestRuntime{onSend: scenario.failure, streamErr: scenario.failure()}
				gateway := newTestGateway(store, &gatewayTestAuthorizer{}, &gatewayTestDialer{client: gatewayTestClient(t, runtime)}, gatewayTestURL)

				var err error
				if streaming {
					for _, err = range gateway.SendStreamingMessage(gatewayTestContext(), gatewayTestRequest()) {
					}
				} else {
					_, err = gateway.SendMessage(gatewayTestContext(), gatewayTestRequest())
				}

				want := scenario.want
				if want == nil {
					want = a2atype.ErrInternalError
				}
				require.ErrorIs(t, err, want, "a send the runtime may have accepted must not become retryable")
				require.Equal(t, scenario.reason, errorInfoReason(err))
				require.Equal(t, scenario.checks, store.crashChecks)
				require.Zero(t, store.reverts, "naming the failure must not recover the runtime")
				if scenario.reason == sessionsvc.ReasonRuntimeUnavailable {
					require.ErrorContains(t, err, "upstream connection failed", "the cause is kept for an unconfirmed crash")
				}
			})
		}
	}
}

// A caller that gives up on a healthy turn must not cost a Substrate read, and a
// transport status that says something else must keep its meaning.
func TestGatewayDoesNotProbeTheRuntimeForACanceledSend(t *testing.T) {
	transportError := func(base error, code string) error {
		failure := a2atype.NewError(base, "transport status")
		failure.TransportCode = code
		return failure
	}
	for _, scenario := range []struct {
		name       string
		failure    error
		callerGone bool
		want       error
	}{
		{name: "Given a crashed runtime, when the send was canceled, assert that the cancellation is passed on without a runtime read",
			failure: transportError(context.Canceled, "CANCELLED"), want: context.Canceled},
		{name: "Given a crashed runtime, when the caller's own deadline ended the send, assert that the deadline is passed on without a runtime read",
			failure: transportError(context.DeadlineExceeded, "DEADLINE_EXCEEDED"), callerGone: true, want: context.DeadlineExceeded},
		{name: "Given a crashed runtime, when the transport reports invalid arguments, assert that the error is passed on without a runtime read",
			failure: transportError(a2atype.ErrInvalidParams, "INVALID_ARGUMENT"), want: a2atype.ErrInvalidParams},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			store := &gatewayTestStore{session: gatewayTestSession(), taskErr: database.ErrNotFound, crashed: true}
			ctx, cancel := context.WithCancel(gatewayTestContext())
			defer cancel()
			runtime := &gatewayTestRuntime{onSend: func() error {
				if scenario.callerGone {
					cancel()
				}
				return scenario.failure
			}}
			gateway := newTestGateway(store, &gatewayTestAuthorizer{}, &gatewayTestDialer{client: gatewayTestClient(t, runtime)}, gatewayTestURL)

			_, err := gateway.SendMessage(ctx, gatewayTestRequest())

			require.ErrorIs(t, err, scenario.want)
			require.Empty(t, errorInfoReason(err))
			require.Zero(t, store.crashChecks)
		})
	}
}

func TestGatewayAnswersADrainingRuntimeAsNotAccepted(t *testing.T) {
	for _, scenario := range []struct {
		name    string
		message string
		want    error
		reason  string
	}{
		{name: "the runtime refuses it while draining for shutdown", message: apia2a.RuntimeDrainingReason, want: sessionsvc.ErrSendNotAccepted, reason: "KAGENT_SEND_NOT_ACCEPTED"},
		{name: "the runtime refuses it as busy", message: "session already has active work", want: a2atype.ErrUnsupportedOperation},
	} {
		t.Run("Given a send the runtime never persisted, when "+scenario.name+", assert that the refusal is answered without crash recovery", func(t *testing.T) {
			store := &gatewayTestStore{session: gatewayTestSession(), revoked: true, taskErr: database.ErrNotFound}
			runtime := &gatewayTestRuntime{onSend: func() error {
				return a2atype.NewError(a2atype.ErrUnsupportedOperation, scenario.message)
			}}
			gateway := newTestGateway(store, &gatewayTestAuthorizer{}, &gatewayTestDialer{client: gatewayTestClient(t, runtime)}, gatewayTestURL)

			_, err := gateway.SendMessage(gatewayTestContext(), gatewayTestRequest())

			require.ErrorIs(t, err, scenario.want)
			require.Equal(t, scenario.reason, errorInfoReason(err))
			require.Zero(t, store.reverts, "a healthy runtime must not be reverted")
			require.Equal(t, 1, runtime.sendCalls)
		})
	}
}

func TestGatewaySendJoinsAnAdmittedCrashRecovery(t *testing.T) {
	session := gatewayTestSession()
	session.State, session.Operation = apiv1.RuntimeState_RUNTIME_STATE_FAILED, apiv1.RuntimeOperation_RUNTIME_OPERATION_REVERT
	store := &gatewayTestStore{session: session}
	runtime := &gatewayTestRuntime{}
	gateway := newTestGateway(store, &gatewayTestAuthorizer{}, &gatewayTestDialer{client: gatewayTestClient(t, runtime)}, gatewayTestURL)
	_, err := gateway.SendMessage(gatewayTestContext(), gatewayTestRequest())
	var protocolError *a2atype.Error
	if !errors.As(err, &protocolError) || protocolError.ErrorInfo().Value["metadata"].(map[string]string)["reason"] != "KAGENT_SEND_NOT_ACCEPTED" {
		t.Fatalf("error = %v, want a retryable send", err)
	}
	if store.reverts != 1 || runtime.sendCalls != 0 {
		t.Fatalf("reverts = %d, sends = %d: the send must join the recovery, not reach the runtime", store.reverts, runtime.sendCalls)
	}
}

// A crash during a turn leaves it open, so a send refused for an open turn probes
// the runtime once. Other conflicts, and a probe that cannot run, keep the refusal.
func TestGatewayBusySendRecoversACrashedTurn(t *testing.T) {
	for _, test := range []struct {
		name          string
		reserveErr    error
		crashed       bool
		revertErr     error
		reverts, sent int
		reason        string
	}{
		{name: "a busy healthy runtime", reserveErr: database.ErrActiveTurn, reverts: 1, reason: "KAGENT_TURN_ACTIVE"},
		{name: "a crashed turn", reserveErr: database.ErrActiveTurn, crashed: true, reverts: 1, sent: 1},
		{name: "a revert that Substrate cannot run", reserveErr: database.ErrActiveTurn,
			revertErr: status.Error(codes.Unavailable, "control plane unavailable"), reverts: 1, reason: "KAGENT_TURN_ACTIVE"},
		{name: "a checkpoint in progress", reserveErr: database.ErrConflict},
	} {
		t.Run("Given "+test.name+", when a send is refused, assert that recovery runs only for an open turn", func(t *testing.T) {
			store := &gatewayTestStore{session: gatewayTestSession(), reserveErr: test.reserveErr, taskErr: database.ErrNotFound, revertErr: test.revertErr}
			if test.crashed {
				store.onRevert = func() { store.reserveErr = nil }
			}
			runtime := &gatewayTestRuntime{}
			gateway := newTestGateway(store, &gatewayTestAuthorizer{}, &gatewayTestDialer{client: gatewayTestClient(t, runtime)}, gatewayTestURL)
			_, err := gateway.SendMessage(gatewayTestContext(), gatewayTestRequest())
			require.Equal(t, test.reverts, store.reverts)
			require.Equal(t, test.sent, runtime.sendCalls)
			if test.sent == 1 {
				return
			}
			require.ErrorIs(t, err, a2atype.ErrUnsupportedOperation)
			require.Equal(t, test.reason, errorInfoReason(err), "a refusal that is not a crash must not invite a retry loop")
			require.True(t, sessionsvc.IsUnacceptedSend(err), "nothing was dispatched, so a schedule may send the prompt again")
		})
	}
}

func TestGatewaySendToLostRuntimeFailsFromStoredState(t *testing.T) {
	session := gatewayTestSession()
	session.State, session.Operation = apiv1.RuntimeState_RUNTIME_STATE_FAILED, apiv1.RuntimeOperation_RUNTIME_OPERATION_NONE
	session.Failure = &apiv1.Failure{Reason: database.SessionRuntimeLost, Message: "Runtime cannot be recovered"}
	store := &gatewayTestStore{session: session}
	runtime := &gatewayTestRuntime{}
	gateway := newTestGateway(store, &gatewayTestAuthorizer{}, &gatewayTestDialer{client: gatewayTestClient(t, runtime)}, gatewayTestURL)
	_, err := gateway.SendMessage(gatewayTestContext(), gatewayTestRequest())
	var protocolError *a2atype.Error
	if !errors.As(err, &protocolError) || !errors.Is(err, a2atype.ErrUnsupportedOperation) {
		t.Fatalf("error = %v, want a non-retryable refusal", err)
	}
	if meta, _ := protocolError.ErrorInfo().Value["metadata"].(map[string]string); meta["reason"] == "KAGENT_SEND_NOT_ACCEPTED" {
		t.Fatalf("a lost runtime must not invite a retry: %v", err)
	}
	if store.reverts != 0 || runtime.sendCalls != 0 {
		t.Fatalf("reverts = %d, sends = %d: a recorded loss is answered from PostgreSQL", store.reverts, runtime.sendCalls)
	}
}

func TestGatewayDoesNotRecoverAnUnacceptedInput(t *testing.T) {
	session := gatewayTestSession()
	// An earlier completed task cannot stand in for an input the runtime never saved.
	current := &a2atype.Task{ID: "task", ContextID: session.ContextId, Status: a2atype.TaskStatus{State: a2atype.TaskStateCompleted}}
	lost := a2atype.NewError(a2atype.ErrInternalError, "upstream call failed: broken pipe")
	store := &gatewayTestStore{session: session, task: current}
	runtime := &gatewayTestRuntime{onSend: func() error { return lost }}
	gateway := newTestGateway(store, &gatewayTestAuthorizer{}, &gatewayTestDialer{client: gatewayTestClient(t, runtime)}, gatewayTestURL)
	result, err := gateway.SendMessage(gatewayTestContext(), gatewayTestRequest())
	if result != nil || !errors.Is(err, lost) {
		t.Fatalf("unaccepted input recovered an unrelated task: %v, %v", result, err)
	}
}

func TestGatewayRecoversCompletionDuringSubscriptionAttach(t *testing.T) {
	session := gatewayTestSession()
	current := &a2atype.Task{ID: "task", ContextID: session.ContextId, Status: a2atype.TaskStatus{State: a2atype.TaskStateWorking}}
	runtime := &gatewayTestRuntime{subscribeErr: a2atype.ErrTaskNotFound}
	store := &gatewayTestStore{session: session, task: current, settledRead: func() error {
		current.Status.State = a2atype.TaskStateCompleted
		return nil
	}}
	gateway := newTestGateway(store, &gatewayTestAuthorizer{}, &gatewayTestDialer{client: gatewayTestClient(t, runtime)}, gatewayTestURL)
	var events int
	for event, err := range gateway.SubscribeToTask(gatewayTestContext(), &a2atype.SubscribeToTaskRequest{ID: current.ID}) {
		if err != nil || event != current || current.Status.State != a2atype.TaskStateCompleted {
			t.Fatalf("recovered task = %#v, error = %v", event, err)
		}
		events++
	}
	if events != 1 || runtime.subscribeCalls != 1 || !runtime.destroyed {
		t.Fatalf("events = %d, runtime = %+v", events, runtime)
	}
}

func TestGatewayRecoversLostCancelOnlyAfterTerminalState(t *testing.T) {
	for _, state := range []a2atype.TaskState{a2atype.TaskStateCanceled, a2atype.TaskStateInputRequired} {
		t.Run(string(state), func(t *testing.T) {
			session := gatewayTestSession()
			current := &a2atype.Task{ID: "task", ContextID: session.ContextId, Status: a2atype.TaskStatus{State: a2atype.TaskStateWorking}}
			lost := errors.New("runtime connection closed during snapshot")
			runtime := &gatewayTestRuntime{cancelErr: lost}
			store := &gatewayTestStore{session: session, task: current, settledRead: func() error {
				current.Status.State = state
				return nil
			}}
			gateway := newTestGateway(store, &gatewayTestAuthorizer{}, &gatewayTestDialer{client: gatewayTestClient(t, runtime)}, gatewayTestURL)
			result, err := gateway.CancelTask(gatewayTestContext(), &a2atype.CancelTaskRequest{ID: current.ID})
			if state.Terminal() {
				if err != nil || result != current {
					t.Fatalf("cancel recovery = %v, %v", result, err)
				}
			} else if !errors.Is(err, lost) || result != nil {
				t.Fatalf("uncanceled task became successful cancel response: %v, %v", result, err)
			}
		})
	}
}

func (s *gatewayTestStore) GetAcceptedMessage(_ context.Context, _, messageID string) (string, *a2atype.Message, error) {
	for _, message := range s.replay.History {
		if message.ID == messageID {
			return string(s.replay.ID), message, nil
		}
	}
	return "", nil, database.ErrNotFound
}

func (s *gatewayTestStore) GetSessionTaskByMessage(context.Context, string, string, string) (*a2atype.Task, error) {
	if s.replay != nil {
		return s.replay, nil
	}
	return nil, database.ErrNotFound
}

func TestQuiescentTaskStates(t *testing.T) {
	for _, state := range []a2atype.TaskState{
		a2atype.TaskStateCompleted,
		a2atype.TaskStateCanceled,
		a2atype.TaskStateFailed,
		a2atype.TaskStateRejected,
		a2atype.TaskStateInputRequired,
		a2atype.TaskStateAuthRequired,
	} {
		if !isQuiescent(state) {
			t.Errorf("isQuiescent(%s) = false", state)
		}
	}
	if isQuiescent(a2atype.TaskStateWorking) {
		t.Error("working task is quiescent")
	}
}

// A denying authorizer, so "the share is what let this through" is provable rather
// than merely consistent with the result.

// A successful send/cancel may need persisted results after its actor connection
// closes. That recovery must not silently add Get or Update permission to a send.
type gatewayOperationAuthorizer struct{ verb auth.Verb }

func (a gatewayOperationAuthorizer) Check(_ context.Context, _ auth.Principal, verb auth.Verb, resource auth.Resource) error {
	if resource.Type == "Agent" && verb == auth.VerbGet {
		return nil
	}
	if verb != a.verb {
		return errors.New("operation not permitted")
	}
	return nil
}

func TestGatewayRecoveryUsesOriginalOperationPermission(t *testing.T) {
	for _, operation := range []string{"send", "stream", "cancel"} {
		t.Run(operation, func(t *testing.T) {
			task := &a2atype.Task{ID: "task", ContextID: gatewayTestID, Status: a2atype.TaskStatus{State: a2atype.TaskStateCompleted}}
			store := &gatewayTestStore{session: gatewayTestSession(), task: task, replay: task}
			runtime := &gatewayTestRuntime{task: task}
			verb := auth.VerbCreate
			if operation == "cancel" {
				verb = auth.VerbUpdate
				task.Status.State = a2atype.TaskStateWorking
				runtime.cancelErr = a2atype.ErrInternalError
				store.settledRead = func() error { task.Status.State = a2atype.TaskStateCanceled; return nil }
			} else {
				runtime.onSend = func() error { return a2atype.ErrInternalError }
			}
			gateway := newTestGateway(store, gatewayOperationAuthorizer{verb}, &gatewayTestDialer{client: gatewayTestClient(t, runtime)}, "")
			ctx := gatewayTestContext()
			switch operation {
			case "send":
				result, err := gateway.SendMessage(ctx, gatewayTestRequest())
				require.NoError(t, err)
				require.Equal(t, task, result)
			case "stream":
				count := 0
				for event, err := range gateway.SendStreamingMessage(ctx, gatewayTestRequest()) {
					require.NoError(t, err)
					require.Equal(t, task, event)
					count++
				}
				require.Equal(t, 1, count)
			case "cancel":
				result, err := gateway.CancelTask(ctx, &a2atype.CancelTaskRequest{ID: task.ID})
				require.NoError(t, err)
				require.Equal(t, a2atype.TaskStateCanceled, result.Status.State)
			}
			require.True(t, runtime.destroyed)
		})
	}
}

func TestGatewayReleasesDispatchAfterCallerDisconnects(t *testing.T) {
	ctx, cancel := context.WithCancel(gatewayTestContext())
	defer cancel()
	store := &gatewayTestStore{session: gatewayTestSession()}
	runtime := &gatewayTestRuntime{onSend: func() error { cancel(); return context.Canceled }}
	gateway := newTestGateway(store, &gatewayTestAuthorizer{}, &gatewayTestDialer{client: gatewayTestClient(t, runtime)}, "")
	_, err := gateway.SendMessage(ctx, gatewayTestRequest())
	require.Error(t, err)
	require.Positive(t, store.revokeCalls)
	require.NoError(t, store.revokeContextErr)
}

func TestGatewayUnusedStreamDoesNotReserveDispatch(t *testing.T) {
	store := &gatewayTestStore{session: gatewayTestSession()}
	dialer := &gatewayTestDialer{}
	gateway := newTestGateway(store, &gatewayTestAuthorizer{}, dialer, "")
	_ = gateway.SendStreamingMessage(gatewayTestContext(), gatewayTestRequest())
	require.Zero(t, store.reserveCalls)
	require.Nil(t, dialer.session)
}

func TestGatewayClosesRouterBeforeRevokingDispatch(t *testing.T) {
	for _, streaming := range []bool{false, true} {
		name := "Given a failed unary send, when revoking dispatch, assert that the router connection is closed"
		if streaming {
			name = "Given a failed streaming send, when revoking dispatch, assert that the router connection is closed"
		}
		t.Run(name, func(t *testing.T) {
			runtime := &gatewayTestRuntime{onSend: func() error { return context.Canceled }, streamErr: context.Canceled}
			store := &gatewayTestStore{session: gatewayTestSession(), revoked: true, onRevoke: func() {
				require.True(t, runtime.destroyed, "revocation must not begin before closing the failed request")
			}}
			gateway := newTestGateway(store, &gatewayTestAuthorizer{}, &gatewayTestDialer{client: gatewayTestClient(t, runtime)}, "")
			if streaming {
				for _, err := range gateway.SendStreamingMessage(gatewayTestContext(), gatewayTestRequest()) {
					require.Error(t, err)
				}
			} else {
				_, err := gateway.SendMessage(gatewayTestContext(), gatewayTestRequest())
				require.Error(t, err)
			}
			require.Equal(t, 1, store.revokeCalls)
		})
	}
}

func TestGatewaySuccessfulSendDoesNotQueueResumeRecovery(t *testing.T) {
	for _, streaming := range []bool{false, true} {
		for _, state := range []a2atype.TaskState{
			a2atype.TaskStateInputRequired, a2atype.TaskStateAuthRequired,
			a2atype.TaskStateCompleted, a2atype.TaskStateFailed,
		} {
			mode := "unary"
			if streaming {
				mode = "streaming"
			}
			t.Run("Given an unused dispatch, when a "+mode+" send returns "+string(state)+", assert that resume recovery is not queued", func(t *testing.T) {
				task := &a2atype.Task{ID: "task", ContextID: gatewayTestID, Status: a2atype.TaskStatus{State: state}}
				runtime := &gatewayTestRuntime{task: task}
				store := &gatewayTestStore{session: gatewayTestSession(), task: task, revoked: true, onRevoke: func() {
					require.True(t, runtime.destroyed)
				}}
				gateway := newTestGateway(store, &gatewayTestAuthorizer{}, &gatewayTestDialer{client: gatewayTestClient(t, runtime)}, "")
				req := gatewayTestRequest()
				req.Message.TaskID = task.ID
				if streaming {
					count := 0
					for event, err := range gateway.SendStreamingMessage(gatewayTestContext(), req) {
						require.NoError(t, err)
						require.Equal(t, task, event)
						count++
						break // A caller can stop as soon as it receives its result.
					}
					require.Equal(t, 1, count)
				} else {
					result, err := gateway.SendMessage(gatewayTestContext(), req)
					require.NoError(t, err)
					require.Equal(t, task, result)
				}
				require.Equal(t, 1, store.revokeCalls, "successful sends still revoke unused dispatches")
				require.Empty(t, store.queuedResumes, "successful waiting or terminal replies use normal post-turn suspension")
			})
		}
	}
}

func TestGatewayFailedDeliveryQueuesResumeRecoveryOnlyForUnacceptedInput(t *testing.T) {
	for _, scenario := range []struct {
		name      string
		streaming bool
		dialFails bool
		sendErr   error
		stopEarly bool
		accepted  bool
	}{
		{name: "unary cancellation", sendErr: context.Canceled},
		{name: "unary timeout", sendErr: context.DeadlineExceeded},
		{name: "unary router failure", sendErr: a2atype.ErrInternalError},
		{name: "unary dial failure", dialFails: true},
		{name: "streaming cancellation", streaming: true, sendErr: context.Canceled},
		{name: "streaming router failure", streaming: true, sendErr: a2atype.ErrInternalError},
		{name: "streaming dial failure", streaming: true, dialFails: true},
		{name: "premature stream end", streaming: true},
		{name: "stopped observation", streaming: true, stopEarly: true},
		{name: "unary failure after acceptance", sendErr: context.Canceled, accepted: true},
		{name: "streaming failure after acceptance", streaming: true, sendErr: context.Canceled, accepted: true},
	} {
		t.Run("Given a "+scenario.name+", when the send ends, assert that only unaccepted input queues resume recovery", func(t *testing.T) {
			task := &a2atype.Task{ID: "task", ContextID: gatewayTestID, Status: a2atype.TaskStatus{State: a2atype.TaskStateWorking}}
			runtime := &gatewayTestRuntime{task: task, streamErr: scenario.sendErr, onSend: func() error { return scenario.sendErr }}
			store := &gatewayTestStore{session: gatewayTestSession(), task: task, revoked: !scenario.accepted, onRevoke: func() {
				if !scenario.dialFails {
					require.True(t, runtime.destroyed, "close the router before queueing recovery")
				}
			}}
			dialer := &gatewayTestDialer{client: gatewayTestClient(t, runtime)}
			if scenario.dialFails {
				dialer.err = errors.New("dial failed")
			}
			gateway := newTestGateway(store, &gatewayTestAuthorizer{}, dialer, "")
			var sendErr error
			if scenario.streaming {
				for event, err := range gateway.SendStreamingMessage(gatewayTestContext(), gatewayTestRequest()) {
					sendErr = err
					if scenario.stopEarly {
						require.NoError(t, err)
						require.Equal(t, task, event)
						break
					}
				}
			} else {
				_, sendErr = gateway.SendMessage(gatewayTestContext(), gatewayTestRequest())
			}
			if !scenario.stopEarly {
				require.Error(t, sendErr)
			}
			require.Equal(t, 1, store.revokeCalls)
			require.NoError(t, store.revokeContextErr)
			if scenario.accepted || scenario.dialFails {
				require.Empty(t, store.queuedResumes, "accepted input and local dial failures never queue recovery")
			} else {
				require.Equal(t, []string{gatewayTestID}, store.queuedResumes)
			}
		})
	}
}

func TestGatewayFailedCancelQueuesResumeRecovery(t *testing.T) {
	for _, scenario := range []struct {
		name      string
		dialFails bool
		terminal  bool
		cancelErr error
		want      []string
	}{
		{name: "canceled CancelTask", cancelErr: context.Canceled, want: []string{gatewayTestID}},
		{name: "router failure", cancelErr: a2atype.ErrInternalError, want: []string{gatewayTestID}},
		{name: "dial failure", dialFails: true},
		{name: "terminal task", terminal: true},
		{name: "successful cancel"},
	} {
		t.Run("Given a "+scenario.name+", when canceling a task, assert that resume recovery follows only failures after dialing", func(t *testing.T) {
			state := a2atype.TaskStateInputRequired
			if scenario.terminal {
				state = a2atype.TaskStateCompleted
			}
			task := &a2atype.Task{ID: "task", ContextID: gatewayTestID, Status: a2atype.TaskStatus{State: state}}
			runtime := &gatewayTestRuntime{task: task, cancelErr: scenario.cancelErr}
			store := &gatewayTestStore{session: gatewayTestSession(), task: task}
			dialer := &gatewayTestDialer{client: gatewayTestClient(t, runtime)}
			if scenario.dialFails {
				dialer.err = errors.New("dial failed")
			}
			gateway := newTestGateway(store, &gatewayTestAuthorizer{}, dialer, "")

			_, _ = gateway.CancelTask(gatewayTestContext(), &a2atype.CancelTaskRequest{ID: task.ID})

			require.Equal(t, scenario.want, store.queuedResumes)
		})
	}
}
