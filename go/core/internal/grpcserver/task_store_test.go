package grpcserver

import (
	"context"
	"encoding/json"
	"fmt"
	"iter"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2aclient"
	a2agrpc "github.com/a2aproject/a2a-go/v2/a2agrpc/v1"
	a2apb "github.com/a2aproject/a2a-go/v2/a2apb/v1"
	"github.com/a2aproject/a2a-go/v2/a2apb/v1/pbconv"
	"github.com/a2aproject/a2a-go/v2/a2asrv"
	"github.com/a2aproject/a2a-go/v2/a2asrv/push"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/metric/noop"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/proto"
	"k8s.io/apimachinery/pkg/types"

	"github.com/kagent-dev/kagent/go/adk/pkg/controllerclient"
	runtimetaskstore "github.com/kagent-dev/kagent/go/adk/pkg/taskstore"
	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
	runtimev1 "github.com/kagent-dev/kagent/go/api/gen/kagent/runtime/v1"
	"github.com/kagent-dev/kagent/go/core/internal/a2agateway"
	"github.com/kagent-dev/kagent/go/core/internal/database"
	"github.com/kagent-dev/kagent/go/core/internal/dbtest"
	authimpl "github.com/kagent-dev/kagent/go/core/internal/httpserver/auth"
	"github.com/kagent-dev/kagent/go/core/internal/jwttest"
	"github.com/kagent-dev/kagent/go/core/internal/runtimeauth"
	memoryservice "github.com/kagent-dev/kagent/go/core/internal/service/memory"
	sessionsvc "github.com/kagent-dev/kagent/go/core/internal/service/session"
	"github.com/kagent-dev/kagent/go/core/internal/service/taskstore"
	"github.com/kagent-dev/kagent/go/core/internal/substrate"
	"github.com/kagent-dev/kagent/go/core/pkg/auth"
	kagentenv "github.com/kagent-dev/kagent/go/core/pkg/env"
)

type lostRuntimeSaveResponse struct {
	*database.Client
	lost          atomic.Bool
	lostCreate    atomic.Bool
	delayedCreate chan string
	releaseCreate chan struct{}
}

func (s *lostRuntimeSaveResponse) UpdateSessionTask(ctx context.Context, id string, version int64, hash []byte, task *a2a.Task, event a2a.Event, dispatchID string) (int64, error) {
	next, err := s.Client.UpdateSessionTask(ctx, id, version, hash, task, event, dispatchID)
	if err == nil && s.lost.CompareAndSwap(false, true) {
		return 0, status.Error(codes.Unavailable, "lost response after committing runtime save")
	}
	return next, err
}

func (s *lostRuntimeSaveResponse) CreateRuntimeTask(ctx context.Context, id string, hash []byte, task *a2a.Task, dispatchID string) (int64, error) {
	if len(task.History) > 0 && task.History[0].Parts[0].Text() == "reject-create" {
		return 0, status.Error(codes.FailedPrecondition, "injected initial-save failure")
	}
	version, err := s.Client.CreateRuntimeTask(ctx, id, hash, task, dispatchID)
	if err == nil && len(task.History) > 0 && task.History[0].Parts[0].Text() == "late" {
		s.delayedCreate <- string(task.ID)
		<-s.releaseCreate
	}
	if err == nil && s.lostCreate.CompareAndSwap(false, true) {
		return 0, status.Error(codes.Unavailable, "create response lost after commit")
	}
	return version, err
}

type taskStoreRuntimeDialer struct{ listener *bufconn.Listener }

type runtimeMemoryStore struct {
	*database.Client
	agentName, userID string
}

func (s *runtimeMemoryStore) ListAgentMemories(_ context.Context, agentName, userID string) ([]database.Memory, error) {
	s.agentName, s.userID = agentName, userID
	return nil, nil
}

func (d taskStoreRuntimeDialer) Dial(ctx context.Context, _ *apiv1.Session) (*a2aclient.Client, error) {
	return a2aclient.NewFromEndpoints(ctx, []*a2a.AgentInterface{{
		URL: "127.0.0.1:1234", ProtocolBinding: a2a.TransportProtocolGRPC, ProtocolVersion: a2a.Version,
	}}, a2agrpc.WithGRPCTransport(grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return d.listener.Dial() })))
}

type runtimeCancelableExecutor struct {
	a2asrv.AgentExecutor
	cleanupStarted chan struct{}
	cleanupRelease chan struct{}
	cleanupOnce    sync.Once
	cancelStarted  chan a2a.TaskID
}

func (e *runtimeCancelableExecutor) Cancel(_ context.Context, input *a2asrv.ExecutorContext) iter.Seq2[a2a.Event, error] {
	return func(yield func(a2a.Event, error) bool) {
		e.cancelStarted <- input.TaskID
		yield(a2a.NewStatusUpdateEvent(input, a2a.TaskStateCanceled, nil), nil)
	}
}

func (e *runtimeCancelableExecutor) Cleanup(_ context.Context, input *a2asrv.ExecutorContext, _ a2a.SendMessageResult, _ error) {
	if input.Message == nil {
		e.cleanupOnce.Do(func() { close(e.cleanupStarted) })
		<-e.cleanupRelease
	}
}

// Exercise the real SDK -> controller gRPC -> PostgreSQL path. The public observer
// is disconnected before completion, and a successful save response is lost.
// Neither fault may cause execution or artifact appends to repeat.
func TestRuntimeTaskStoreThroughGRPC(t *testing.T) {
	dsn := dbtest.StartT(context.WithoutCancel(t.Context()), t)
	dbtest.MigrateT(t, dsn, false)
	db, err := database.Connect(t.Context(), &database.PostgresConfig{Pool: dbtest.PoolConfig(dsn)})
	require.NoError(t, err)
	t.Cleanup(db.Close)
	store := &lostRuntimeSaveResponse{Client: database.NewClient(db, "public"), delayedCreate: make(chan string, 1), releaseCreate: make(chan struct{})}
	session := createTaskStoreSession(t, store.Client)
	id := session.Id
	listener := bufconn.Listen(DefaultMaxMessageSize)
	pushWake := make(chan struct{}, 1)
	tasks := taskstore.NewService(store, nil, pushWake)
	issuer := jwttest.New(t)
	verifier, err := substrate.NewActorJWTVerifier(t.Context(), issuer.URL, issuer.CAFile, substrate.RuntimeJWTAudience)
	require.NoError(t, err)
	runtimeToken := "Bearer " + issuer.Token(t, issuer.Claims("team-a", substrate.ActorName(id), "actor-uid"))
	memories := &runtimeMemoryStore{Client: store.Client}
	policy := runtimeauth.NewAuthorizer(auth.NoopAuthorizer{}, store)
	server, err := New(Config{
		Listener: listener, SystemService: testSystemService(),
		Authenticator:    runtimeauth.NewProvider(&authimpl.InsecureAuthenticator{}, verifier, store, issuer.URL),
		TaskStoreService: tasks,
		MemoryService:    memoryservice.NewService(memories, policy),
		SessionService:   sessionsvc.NewService(store, policy, nil),
	})
	require.NoError(t, err)
	serverCtx, stopServer := context.WithCancel(t.Context())
	t.Cleanup(stopServer)
	done := make(chan error, 1)
	go func() { done <- server.Start(serverCtx) }()
	t.Cleanup(func() {
		stopServer()
		require.NoError(t, <-done)
	})
	controller, err := controllerclient.New(controllerclient.Config{
		APIURL: "http://api.test", DialOptions: []grpc.DialOption{
			grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return listener.Dial() }),
		},
	})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, controller.Close()) })
	private := controller.TaskStoreService()
	read := &runtimev1.TaskStoreServiceGetTaskRequest{SessionId: id, TaskId: "absent"}
	_, err = private.GetTask(t.Context(), read)
	require.Equal(t, codes.PermissionDenied, status.Code(err))
	forged := metadata.NewOutgoingContext(t.Context(), metadata.Pairs("x-user-id", "alice", "x-agent-name", id))
	_, err = private.GetTask(forged, read)
	require.Equal(t, codes.PermissionDenied, status.Code(err))
	unsigned := metadata.NewOutgoingContext(t.Context(), metadata.Pairs("x-kagent-insecure-runtime-identity", "team-a/session-"+id+"/actor-uid"))
	_, err = private.GetTask(unsigned, read)
	require.Equal(t, codes.PermissionDenied, status.Code(err))
	authenticated := metadata.NewOutgoingContext(t.Context(), metadata.Pairs("authorization", runtimeToken))
	publicConn, err := grpc.NewClient("passthrough:///sessions", grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return listener.Dial() }))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, publicConn.Close()) })
	publicSessions := apiv1.NewSessionServiceClient(publicConn)
	_, err = publicSessions.GetSession(authenticated, &apiv1.GetSessionRequest{SessionId: id})
	require.NoError(t, err)
	_, err = publicSessions.GetSession(authenticated, &apiv1.GetSessionRequest{SessionId: uuid.NewString()})
	require.Equal(t, codes.PermissionDenied, status.Code(err))
	_, err = controller.MemoryService().List(authenticated, &runtimev1.MemoryServiceListRequest{AgentName: "forged/agent"})
	require.NoError(t, err)
	require.Equal(t, "team-a/assistant", memories.agentName)
	require.Equal(t, session.Creator, memories.userID)
	_, err = private.GetTask(authenticated, &runtimev1.TaskStoreServiceGetTaskRequest{SessionId: uuid.NewString(), TaskId: "absent"})
	require.Equal(t, codes.PermissionDenied, status.Code(err))
	_, err = private.GetTask(metadata.AppendToOutgoingContext(authenticated, "x-share-token", "share"), read)
	require.Equal(t, codes.Unauthenticated, status.Code(err))
	for _, test := range []struct {
		name     string
		atespace string
		actorUID string
		want     codes.Code
	}{
		{"replaced actor", "team-a", "replacement-uid", codes.Unauthenticated},
		{"wrong atespace", "another-team", "actor-uid", codes.Unauthenticated},
	} {
		t.Run(test.name, func(t *testing.T) {
			token := issuer.Token(t, issuer.Claims(test.atespace, substrate.ActorName(id), test.actorUID))
			badIdentity := metadata.NewOutgoingContext(t.Context(), metadata.Pairs("authorization", "Bearer "+token))
			_, err = private.GetTask(badIdentity, read)
			require.Equal(t, test.want, status.Code(err))
		})
	}
	_, err = private.CreateTask(authenticated, &runtimev1.TaskStoreServiceCreateTaskRequest{SessionId: id, Task: &a2apb.Task{}})
	require.Equal(t, codes.InvalidArgument, status.Code(err))

	identityPath := filepath.Join(t.TempDir(), "name")
	require.NoError(t, os.WriteFile(identityPath, []byte("session-"+id), 0o600))
	// Model the external egress boundary: only the runtime client's placeholder
	// is replaced, before the real gRPC authenticator verifies the signed JWT.
	runtimeController, err := controllerclient.New(controllerclient.Config{
		APIURL: "http://api.test", DialOptions: []grpc.DialOption{
			grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return listener.Dial() }),
			grpc.WithUnaryInterceptor(func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoke grpc.UnaryInvoker, opts ...grpc.CallOption) error {
				md, _ := metadata.FromOutgoingContext(ctx)
				require.Equal(t, []string{"Bearer placeholder"}, md.Get("authorization"))
				md = md.Copy()
				md.Set("authorization", runtimeToken)
				return invoke(metadata.NewOutgoingContext(ctx, md), method, req, reply, cc, opts...)
			}),
		},
	})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, runtimeController.Close()) })
	runtimeStore := runtimetaskstore.New(runtimeController, identityPath)
	release := make(chan struct{})
	var executions atomic.Int32
	executor := a2asrv.AgentExecutorFunc(func(ctx context.Context, exec *a2asrv.ExecutorContext) iter.Seq2[a2a.Event, error] {
		return func(yield func(a2a.Event, error) bool) {
			if exec.Message.TaskID != "" && (exec.StoredTask == nil || exec.StoredTask.Status.State != a2a.TaskStateInputRequired) {
				yield(nil, fmt.Errorf("native continuation lost its waiting state"))
				return
			}
			executions.Add(1)
			if !yield(a2a.NewStatusUpdateEvent(exec, a2a.TaskStateWorking, nil), nil) {
				return
			}
			if exec.Message.Parts[0].Text() == "cancel" {
				<-ctx.Done()
				return
			}
			if exec.Message.Parts[0].Text() == "park" {
				yield(a2a.NewStatusUpdateEvent(exec, a2a.TaskStateInputRequired,
					a2a.NewMessageForTask(a2a.MessageRoleAgent, exec, a2a.NewTextPart("continue?"))), nil)
				return
			}
			artifact := a2a.NewArtifactEvent(exec, a2a.NewTextPart("before"))
			if !yield(artifact, nil) {
				return
			}
			select {
			case <-release:
			case <-ctx.Done():
				return
			}
			appendEvent := a2a.NewArtifactEvent(exec, a2a.NewTextPart("after"))
			appendEvent.Artifact.ID, appendEvent.Append = artifact.Artifact.ID, true
			if !yield(appendEvent, nil) {
				return
			}
			yield(a2a.NewStatusUpdateEvent(exec, a2a.TaskStateCompleted, nil), nil)
		}
	})
	native := &runtimeCancelableExecutor{AgentExecutor: executor, cleanupStarted: make(chan struct{}), cleanupRelease: make(chan struct{}), cancelStarted: make(chan a2a.TaskID, 2)}
	wrapped := runtimeStore.WrapExecutor(native, "", nil)
	handler := a2asrv.NewHandler(wrapped, a2asrv.WithTaskStore(runtimeStore), a2asrv.WithCallInterceptors(wrapped))
	runtimeListener := bufconn.Listen(DefaultMaxMessageSize)
	runtimeServer := grpc.NewServer()
	a2agrpc.NewHandler(handler).RegisterWith(runtimeServer)
	go func() { _ = runtimeServer.Serve(runtimeListener) }()
	t.Cleanup(runtimeServer.Stop)
	// Independent public gateways share only PostgreSQL and the runtime. Each
	// observer owns a separate upstream connection; neither gateway ingests events.
	gateways := make([]*grpc.ClientConn, 2)
	var httpTransport a2aclient.Transport
	for i := range gateways {
		publicListener := bufconn.Listen(DefaultMaxMessageSize)
		interactions := sessionsvc.NewInteractionService(store, nil, sessionsvc.NewService(store, &auth.NoopAuthorizer{}, healthyRuntimeWorkflow{}), true, false)
		gateway := a2agateway.New(interactions, taskStoreRuntimeDialer{runtimeListener}, "http://gateway.test")
		public, err := New(Config{
			Listener: publicListener, SystemService: testSystemService(),
			Authenticator: &authimpl.InsecureAuthenticator{},
			A2AHandler:    gateway,
			HTTPHandler:   a2agateway.NewHTTPHandler(gateway, &authimpl.InsecureAuthenticator{}, store),
		})
		require.NoError(t, err)
		publicCtx, stop := context.WithCancel(t.Context())
		publicDone := make(chan error, 1)
		go func() { publicDone <- public.Start(publicCtx) }()
		t.Cleanup(func() { stop(); require.NoError(t, <-publicDone) })
		gateways[i], err = grpc.NewClient("passthrough:///gateway", grpc.WithTransportCredentials(insecure.NewCredentials()),
			grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return publicListener.Dial() }))
		require.NoError(t, err)
		t.Cleanup(func() { _ = gateways[i].Close() })
		if i == 1 {
			httpClient := &http.Client{Transport: &http.Transport{
				DialContext: func(context.Context, string, string) (net.Conn, error) { return publicListener.Dial() },
			}}
			t.Cleanup(httpClient.CloseIdleConnections)
			httpTransport = a2aclient.NewJSONRPCTransport("http://gateway.test"+a2agateway.HTTPPathPrefix+"team-a/assistant", httpClient)
			t.Cleanup(func() { require.NoError(t, httpTransport.Destroy()) })
		}
	}
	publicCtx := metadata.NewOutgoingContext(t.Context(), metadata.Pairs("x-user-id", "alice", a2a.SvcParamVersion, string(a2a.Version)))
	observer, stopObserver := context.WithTimeout(publicCtx, 10*time.Second)
	defer stopObserver()
	input := &a2apb.SendMessageRequest{Tenant: "team-a/assistant", Message: &a2apb.Message{
		MessageId: "input-1", ContextId: id, Role: a2apb.Role_ROLE_USER,
		Parts: []*a2apb.Part{{Content: &a2apb.Part_Text{Text: "work"}}},
	}}
	callbacks := make(chan *a2a.TaskStatusUpdateEvent, 4)
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		var envelope struct {
			StatusUpdate *a2a.TaskStatusUpdateEvent `json:"statusUpdate"`
		}
		if err := json.NewDecoder(r.Body).Decode(&envelope); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		callbacks <- envelope.StatusUpdate
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(receiver.Close)
	// This fixture exercises private TaskStore publication. Public embedded
	// registration and validation are covered by the gateway transport tests.
	require.NoError(t, store.RegisterSessionPushNotification(t.Context(), id, input.Message.MessageId, "", &a2a.PushConfig{ID: "default", URL: receiver.URL}))
	workerCtx, stopWorker := context.WithCancel(t.Context())
	workerDone := make(chan error, 1)
	keyPath := filepath.Join(t.TempDir(), "push-private-key.pem")
	require.NoError(t, os.WriteFile(keyPath, []byte("-----BEGIN PRIVATE KEY-----\nMC4CAQAwBQYDK2VwBCIEIHNzc3Nzc3Nzc3Nzc3Nzc3Nzc3Nzc3Nzc3Nzc3Nzc3Nz\n-----END PRIVATE KEY-----\n"), 0o600))
	pushSigner, err := sessionsvc.NewPushJWTSigner(t.Context(), database.NewClient(db, "public"), sessionsvc.PushJWTSignerConfig{
		PrivateKeyFile: keyPath, Issuer: "https://kagent.example", ActivationDelay: 5 * time.Minute,
	})

	require.NoError(t, err)
	worker := sessionsvc.NewPushWorker(database.NewClient(db, "public"), push.NewHTTPPushSender(&push.HTTPSenderConfig{Timeout: time.Second, AllowPrivateNetworks: true, FailOnError: true}), pushSigner, pushWake, sessionsvc.PushWorkerConfig{RecoveryInterval: time.Minute, MaxConcurrency: 10, SendTimeout: time.Second}, noop.NewMeterProvider())
	go func() { workerDone <- worker.Start(workerCtx) }()
	t.Cleanup(func() { stopWorker(); require.NoError(t, <-workerDone) })
	stream, err := a2apb.NewA2AServiceClient(gateways[0]).SendStreamingMessage(observer, input)
	require.NoError(t, err)
	var taskID string
	for {
		event, err := stream.Recv()
		require.NoError(t, err)
		if update := event.GetArtifactUpdate(); update != nil {
			taskID = update.TaskId
			break
		}
	}
	require.NoError(t, gateways[0].Close())
	// A subscription through another replica recovers the committed artifact
	// before following updates. Public sends are not replay operations.
	second := a2apb.NewA2AServiceClient(gateways[1])
	concurrent := proto.CloneOf(input)
	concurrent.Message.MessageId = "concurrent-input"
	_, err = second.SendMessage(publicCtx, concurrent)
	require.Equal(t, codes.FailedPrecondition, status.Code(err), "active work returns a protocol-level busy response")
	readActive, err := second.GetTask(publicCtx, &a2apb.GetTaskRequest{Tenant: "team-a/assistant", Id: taskID})
	require.NoError(t, err)
	require.Equal(t, taskID, readActive.Id)
	visitor := metadata.NewOutgoingContext(t.Context(), metadata.Pairs("x-user-id", "bob", a2a.SvcParamVersion, string(a2a.Version)))
	for _, scenario := range []struct {
		name      string
		ctx       context.Context
		tenant    string
		taskID    string
		contextID string
	}{
		{"missing conversation", publicCtx, "team-a/assistant", uuid.NewString(), uuid.NewString()},
		{"another user's conversation", visitor, "team-a/assistant", taskID, id},
		{"conversation on another Agent", publicCtx, "team-a/other", taskID, id},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			_, err := second.GetTask(scenario.ctx, &a2apb.GetTaskRequest{Tenant: scenario.tenant, Id: scenario.taskID})
			require.Equal(t, codes.NotFound, status.Code(err), "GetTask: %v", err)
			_, err = second.ListTasks(scenario.ctx, &a2apb.ListTasksRequest{Tenant: scenario.tenant, ContextId: scenario.contextID})
			require.Equal(t, codes.NotFound, status.Code(err), "ListTasks: %v", err)
		})
	}
	resumed, err := second.SubscribeToTask(publicCtx, &a2apb.SubscribeToTaskRequest{Tenant: "team-a/assistant", Id: taskID})
	require.NoError(t, err)
	initial, err := resumed.Recv()
	require.NoError(t, err)
	require.Equal(t, taskID, initial.GetTask().GetId())
	require.Len(t, initial.GetTask().GetArtifacts(), 1)
	close(release)
	for {
		event, err := resumed.Recv()
		require.NoError(t, err)
		if event.GetTask().GetStatus().GetState() == a2apb.TaskState_TASK_STATE_COMPLETED {
			break
		}
	}
	require.Eventually(t, func() bool {
		task, err := store.GetSessionTask(t.Context(), id, taskID, nil)
		return err == nil && task.Status.State == a2a.TaskStateCompleted
	}, 5*time.Second, 10*time.Millisecond)
	stored, _, err := store.GetVersionedSessionTask(t.Context(), id, taskID)
	require.NoError(t, err)
	require.Len(t, stored.Artifacts, 1)
	var output string
	for _, part := range stored.Artifacts[0].Parts {
		output += string(part.Content.(a2a.Text))
	}
	require.Equal(t, "beforeafter", output)
	require.EqualValues(t, 1, executions.Load())
	readBack, err := second.GetTask(publicCtx, &a2apb.GetTaskRequest{Tenant: "team-a/assistant", Id: taskID})
	require.NoError(t, err)
	require.Equal(t, a2apb.TaskState_TASK_STATE_COMPLETED, readBack.Status.State)
	select {
	case callback := <-callbacks:
		require.NotNil(t, callback)
		require.Equal(t, a2a.TaskID(taskID), callback.TaskID)
		require.Equal(t, id, callback.ContextID)
		require.Equal(t, a2a.TaskStateCompleted, callback.Status.State)
	case <-time.After(5 * time.Second):
		t.Fatal("missing callback after observer disconnect")
	}
	require.True(t, store.lost.Load())
	require.True(t, store.lostCreate.Load())
	parkInput := proto.CloneOf(input)
	parkInput.Message.MessageId = "input-park"
	parkInput.Message.Parts[0].Content = &a2apb.Part_Text{Text: "park"}
	parked, err := second.SendMessage(publicCtx, parkInput)
	require.NoError(t, err)
	require.Equal(t, a2apb.TaskState_TASK_STATE_INPUT_REQUIRED, parked.GetTask().GetStatus().GetState())
	parkedID := parked.GetTask().GetId()
	grpcConfig, err := second.CreateTaskPushNotificationConfig(publicCtx, &a2apb.TaskPushNotificationConfig{
		Tenant: "team-a/assistant", TaskId: parkedID, Id: "managed-grpc", Url: receiver.URL,
	})
	require.NoError(t, err)
	require.Equal(t, "managed-grpc", grpcConfig.GetId())
	require.Empty(t, grpcConfig.GetToken())
	require.Nil(t, grpcConfig.GetAuthentication())
	params := a2aclient.ServiceParams{"x-user-id": {"alice"}, a2a.SvcParamVersion: {string(a2a.Version)}}
	jsonConfig, err := httpTransport.CreateTaskPushConfig(publicCtx, params, &a2a.PushConfig{
		TaskID: a2a.TaskID(parkedID), ID: "managed-json", URL: receiver.URL,
	})
	require.NoError(t, err)
	require.Equal(t, "managed-json", jsonConfig.ID)
	require.Empty(t, jsonConfig.Token)
	require.Nil(t, jsonConfig.Auth)
	gotJSON, err := httpTransport.GetTaskPushConfig(publicCtx, params, &a2a.GetTaskPushConfigRequest{
		TaskID: a2a.TaskID(parkedID), ID: "managed-grpc",
	})
	require.NoError(t, err)
	require.Equal(t, receiver.URL, gotJSON.URL)
	require.Empty(t, gotJSON.Token)
	require.Nil(t, gotJSON.Auth)
	storedConfigs, err := store.ListTaskPushConfigs(t.Context(), id, parkedID, "", 10)
	require.NoError(t, err)
	require.Len(t, storedConfigs, 2, "stored configs: %+v", storedConfigs)
	managedService := sessionsvc.NewInteractionService(store, nil, sessionsvc.NewService(store, &auth.NoopAuthorizer{}, healthyRuntimeWorkflow{}), true, false)
	serviceCtx := auth.AuthSessionTo(publicCtx, &authimpl.SimpleSession{P: auth.Principal{ID: "alice"}})
	servicePage, err := managedService.ListTaskPushConfigs(serviceCtx, types.NamespacedName{Namespace: "team-a", Name: "assistant"},
		&a2a.ListTaskPushConfigRequest{TaskID: a2a.TaskID(parkedID), PageSize: 1})
	require.NoError(t, err)
	require.Len(t, servicePage.Configs, 1)
	require.NotEmpty(t, servicePage.NextPageToken)
	serviceNext, err := managedService.ListTaskPushConfigs(serviceCtx, types.NamespacedName{Namespace: "team-a", Name: "assistant"},
		&a2a.ListTaskPushConfigRequest{TaskID: a2a.TaskID(parkedID), PageSize: 1, PageToken: servicePage.NextPageToken})
	require.NoError(t, err)
	require.Len(t, serviceNext.Configs, 1)
	require.Empty(t, serviceNext.NextPageToken)
	firstPage, err := second.ListTaskPushNotificationConfigs(publicCtx, &a2apb.ListTaskPushNotificationConfigsRequest{
		Tenant: "team-a/assistant", TaskId: parkedID, PageSize: 1,
	})
	require.NoError(t, err)
	require.Len(t, firstPage.GetConfigs(), 1)
	require.Empty(t, firstPage.GetConfigs()[0].GetToken())
	require.Nil(t, firstPage.GetConfigs()[0].GetAuthentication())
	require.NotEmpty(t, firstPage.GetNextPageToken())
	secondPage, err := second.ListTaskPushNotificationConfigs(publicCtx, &a2apb.ListTaskPushNotificationConfigsRequest{
		Tenant: "team-a/assistant", TaskId: parkedID, PageSize: 1, PageToken: firstPage.GetNextPageToken(),
	})
	require.NoError(t, err)
	require.Len(t, secondPage.GetConfigs(), 1)
	require.Empty(t, secondPage.GetNextPageToken())
	_, err = second.ListTaskPushNotificationConfigs(publicCtx, &a2apb.ListTaskPushNotificationConfigsRequest{
		Tenant: "team-a/assistant", TaskId: parkedID, PageToken: "invalid",
	})
	require.Equal(t, codes.InvalidArgument, status.Code(err))
	listedJSON, err := httpTransport.ListTaskPushConfigs(publicCtx, params, &a2a.ListTaskPushConfigRequest{TaskID: a2a.TaskID(parkedID)})
	require.NoError(t, err)
	require.Len(t, listedJSON, 2)
	for _, config := range listedJSON {
		require.Empty(t, config.Token)
		require.Nil(t, config.Auth)
	}
	gotGRPC, err := second.GetTaskPushNotificationConfig(publicCtx, &a2apb.GetTaskPushNotificationConfigRequest{
		Tenant: "team-a/assistant", TaskId: parkedID, Id: "managed-json",
	})
	require.NoError(t, err)
	require.Empty(t, gotGRPC.GetToken())
	require.Nil(t, gotGRPC.GetAuthentication())
	_, err = second.DeleteTaskPushNotificationConfig(publicCtx, &a2apb.DeleteTaskPushNotificationConfigRequest{
		Tenant: "team-a/assistant", TaskId: parkedID, Id: "managed-grpc",
	})
	require.NoError(t, err)
	replyInput := proto.CloneOf(input)
	replyInput.Message.MessageId = "input-reply"
	replyInput.Message.TaskId = parked.GetTask().GetId()
	reply, err := second.SendStreamingMessage(publicCtx, replyInput)
	require.NoError(t, err)
	var replyCompleted bool
	for !replyCompleted {
		event, err := reply.Recv()
		require.NoError(t, err)
		replyCompleted = event.GetTask().GetStatus().GetState() == a2apb.TaskState_TASK_STATE_COMPLETED
	}
	require.Eventually(t, func() bool {
		select {
		case callback := <-callbacks:
			return callback != nil && callback.TaskID == a2a.TaskID(parkedID) && callback.Status.State == a2a.TaskStateCompleted
		default:
			return false
		}
	}, 5*time.Second, 10*time.Millisecond, "missing managed task callback")
	require.NoError(t, httpTransport.DeleteTaskPushConfig(publicCtx, params, &a2a.DeleteTaskPushConfigRequest{
		TaskID: a2a.TaskID(parkedID), ID: "managed-json",
	}))
	beforeReplyRetry := executions.Load()
	_, err = second.SendMessage(publicCtx, replyInput)
	require.Error(t, err, "a completed task cannot be continued")
	require.Equal(t, beforeReplyRetry, executions.Load())

	// Cancellation's native cleanup runs after the execution cleanup in the
	// pinned SDK. Neither observer may expose CANCELED before both finish.
	cancelInput := proto.CloneOf(input)
	cancelInput.Message.MessageId = "input-cancel"
	cancelInput.Message.Parts[0].Content = &a2apb.Part_Text{Text: "cancel"}
	cancelStream, err := second.SendStreamingMessage(publicCtx, cancelInput)
	require.NoError(t, err)
	working, err := cancelStream.Recv()
	require.NoError(t, err)
	cancelID := working.GetTask().GetId()
	require.NotEmpty(t, cancelID)
	result := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(publicCtx, 5*time.Second)
		defer cancel()
		_, err := second.CancelTask(ctx, &a2apb.CancelTaskRequest{Tenant: "team-a/assistant", Id: cancelID})
		result <- err
	}()
	select {
	case <-native.cleanupStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("native cancellation cleanup did not run")
	}
	require.Never(t, func() bool {
		visible, err := second.GetTask(publicCtx, &a2apb.GetTaskRequest{Tenant: "team-a/assistant", Id: cancelID})
		require.NoError(t, err)
		return visible.Status.State == a2apb.TaskState_TASK_STATE_CANCELED
	}, 150*time.Millisecond, 10*time.Millisecond)
	close(native.cleanupRelease)
	require.NoError(t, <-result)
	canceled, err := second.GetTask(publicCtx, &a2apb.GetTaskRequest{Tenant: "team-a/assistant", Id: cancelID})
	require.NoError(t, err)
	require.Equal(t, a2apb.TaskState_TASK_STATE_CANCELED, canceled.Status.State)

	// Cancellation after Create commits but before its response reaches the SDK
	// must prevent native work from starting.
	lateInput := proto.CloneOf(input)
	lateInput.Message.MessageId = "input-late"
	lateInput.Message.Parts[0].Content = &a2apb.Part_Text{Text: "late"}
	beforeLate := executions.Load()
	lateResult := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(publicCtx, 5*time.Second)
		defer cancel()
		_, err := second.SendMessage(ctx, lateInput)
		lateResult <- err
	}()
	var lateID string
	select {
	case lateID = <-store.delayedCreate:
	case <-time.After(5 * time.Second):
		t.Fatal("initial Create did not commit")
	}
	go func() {
		ctx, cancel := context.WithTimeout(publicCtx, 5*time.Second)
		defer cancel()
		_, err := second.CancelTask(ctx, &a2apb.CancelTaskRequest{Tenant: "team-a/assistant", Id: lateID})
		result <- err
	}()
	for canceled := range native.cancelStarted {
		if string(canceled) == lateID {
			break
		}
	}
	require.Equal(t, beforeLate, executions.Load())
	close(store.releaseCreate)
	require.NoError(t, <-result)
	<-lateResult // The interrupted send must not execute.
	require.Equal(t, beforeLate, executions.Load())
	failed := proto.CloneOf(input)
	failed.Message.MessageId = "input-rejected-create"
	failed.Message.Parts[0].Content = &a2apb.Part_Text{Text: "reject-create"}
	beforeFailed := executions.Load()
	_, err = second.SendMessage(publicCtx, failed)
	require.Error(t, err)
	require.Equal(t, beforeFailed, executions.Load(), "a failed Create must not start native work")
	t.Run("HTTP and gRPC share durable tasks", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		params := a2aclient.ServiceParams{"x-user-id": {"alice"}, a2a.SvcParamVersion: {string(a2a.Version)}}
		message := a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("work"))
		message.ContextID = id
		result, err := httpTransport.SendMessage(ctx, params, &a2a.SendMessageRequest{Message: message})
		require.NoError(t, err)
		task, ok := result.(*a2a.Task)
		require.True(t, ok)
		require.Equal(t, a2a.TaskStateCompleted, task.Status.State)
		stored, err := second.GetTask(publicCtx, &a2apb.GetTaskRequest{Tenant: "team-a/assistant", Id: string(task.ID)})
		require.NoError(t, err)
		expected, err := pbconv.ToProtoTask(task)
		require.NoError(t, err)
		require.True(t, proto.Equal(expected, stored))

		request := proto.CloneOf(input)
		request.Message.MessageId = "input-grpc-to-http"
		response, err := second.SendMessage(publicCtx, request)
		require.NoError(t, err)
		require.Equal(t, a2apb.TaskState_TASK_STATE_COMPLETED, response.GetTask().GetStatus().GetState())
		read, err := httpTransport.GetTask(ctx, params, &a2a.GetTaskRequest{ID: a2a.TaskID(response.GetTask().GetId())})
		require.NoError(t, err)
		actual, err := pbconv.ToProtoTask(read)
		require.NoError(t, err)
		require.True(t, proto.Equal(response.GetTask(), actual))
	})
	runtimeServer.Stop()
	_, err = second.GetTask(publicCtx, &a2apb.GetTaskRequest{Tenant: "team-a/assistant", Id: taskID})
	require.NoError(t, err)
	if python := kagentenv.TestPython.Get(); python != "" {
		t.Run("python SDK with PostgreSQL", func(t *testing.T) {
			// Run the Python adapter against this same API and PostgreSQL session.
			// Only native work is a controlled fixture. Enable with the repository
			// venv's interpreter.
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			require.NoError(t, err)
			protocols := new(http.Protocols)
			protocols.SetUnencryptedHTTP2(true)
			egress := &http.Server{Protocols: protocols, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("authorization") != "Bearer placeholder" {
					http.Error(w, "runtime placeholder required", http.StatusUnauthorized)
					return
				}
				r.Header.Set("authorization", runtimeToken)
				server.server.ServeHTTP(w, r)
			})}
			go func() { _ = egress.Serve(listener) }()
			t.Cleanup(func() { require.NoError(t, egress.Close()) })
			root, err := filepath.Abs("../../../..")
			require.NoError(t, err)
			paths, err := filepath.Glob(filepath.Join(root, "python/packages/*/src"))
			require.NoError(t, err)
			store.lost.Store(false)
			store.lostCreate.Store(false)
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			command := exec.CommandContext(ctx, python, filepath.Join(root, "python/packages/kagent-core/tests/task_store_postgres_probe.py"))
			command.Env = append(os.Environ(),
				"PYTHONPATH="+strings.Join(paths, string(os.PathListSeparator)),
				"KAGENT_TASKSTORE_TEST_ENDPOINT="+listener.Addr().String(),
				"KAGENT_TASKSTORE_TEST_IDENTITY="+identityPath,
				"KAGENT_TASKSTORE_TEST_CONTEXT="+session.ContextId,
			)
			output, err := command.CombinedOutput()
			require.NoError(t, err, "%s", output)
			t.Logf("%s", output)
			require.True(t, store.lost.Load())
			require.True(t, store.lostCreate.Load())
		})
	}
	t.Run("settlement publishes without a lifecycle worker", func(t *testing.T) {
		finished := &a2apb.Task{Id: uuid.NewString(), ContextId: session.ContextId, Status: &a2apb.TaskStatus{State: a2apb.TaskState_TASK_STATE_SUBMITTED}}
		created, err := private.CreateTask(authenticated, &runtimev1.TaskStoreServiceCreateTaskRequest{SessionId: id, Task: finished})
		require.NoError(t, err)
		finished.Status.State = a2apb.TaskState_TASK_STATE_COMPLETED
		saved, err := private.UpdateTask(authenticated, &runtimev1.TaskStoreServiceUpdateTaskRequest{
			SessionId: id, Task: finished, ExpectedVersion: created.Version,
		})
		require.NoError(t, err)
		_, err = private.SettleTask(authenticated, &runtimev1.TaskStoreServiceSettleTaskRequest{
			SessionId: id, TaskId: finished.Id, Version: saved.Version,
		})
		require.NoError(t, err)
		visible, err := store.GetSettledSessionTask(t.Context(), id, finished.Id, nil)
		require.NoError(t, err)
		require.Equal(t, a2a.TaskStateCompleted, visible.Status.State)
		_, err = private.SettleTask(authenticated, &runtimev1.TaskStoreServiceSettleTaskRequest{
			SessionId: id, TaskId: finished.Id, Version: saved.Version,
		})
		require.NoError(t, err)
	})
	t.Run("Given a session runtime, when ReportIdle is called, assert that only the session's actor identity can enqueue quiescence", func(t *testing.T) {
		if existing, err := store.ClaimSessionQuiescence(t.Context()); err == nil {
			require.NoError(t, store.FinishSessionQuiescence(t.Context(), existing, &database.SessionTaskSnapshot{
				Atespace: "team-a", URI: "s3://snapshots/prior", Fidelity: "SNAPSHOT_FIDELITY_VOLUMES",
			}))
		}
		_, err := store.ClaimSessionQuiescence(t.Context())
		require.ErrorIs(t, err, database.ErrNotFound)

		userCtx := metadata.NewOutgoingContext(t.Context(), metadata.Pairs("x-user-id", "alice"))
		_, err = private.ReportIdle(userCtx, &runtimev1.TaskStoreServiceReportIdleRequest{SessionId: id})
		require.Equal(t, codes.PermissionDenied, status.Code(err))

		_, err = private.ReportIdle(metadata.AppendToOutgoingContext(authenticated, "x-share-token", "share"),
			&runtimev1.TaskStoreServiceReportIdleRequest{SessionId: id})
		require.Equal(t, codes.Unauthenticated, status.Code(err))

		_, err = private.ReportIdle(authenticated, &runtimev1.TaskStoreServiceReportIdleRequest{SessionId: uuid.NewString()})
		require.Equal(t, codes.PermissionDenied, status.Code(err))

		_, err = private.ReportIdle(authenticated, &runtimev1.TaskStoreServiceReportIdleRequest{SessionId: "not-a-uuid"})
		require.Equal(t, codes.InvalidArgument, status.Code(err))

		_, err = private.ReportIdle(authenticated, &runtimev1.TaskStoreServiceReportIdleRequest{SessionId: id})
		require.NoError(t, err)
		work, err := store.ClaimSessionQuiescence(t.Context())
		require.NoError(t, err)
		require.Equal(t, id, work.Session.Id)
		require.NoError(t, store.FinishSessionQuiescence(t.Context(), work, &database.SessionTaskSnapshot{
			Atespace: "team-a", URI: "s3://snapshots/grpc-idle", Fidelity: "SNAPSHOT_FIDELITY_VOLUMES",
		}))
	})
	t.Run("runtime failures settle after cleanup", func(t *testing.T) {
		testRuntimeFailuresSettle(t, store.Client, runtimeStore, id)
	})
}

// Create through the lifecycle store so the fixture exercises the same resource
// pins, authority and actor identity invariants as a real runtime session.
func createTaskStoreSession(t *testing.T, store *database.Client) *apiv1.Session {
	t.Helper()
	revision := database.RuntimeRevision{Namespace: "team-a", AgentName: "assistant", AgentUID: "template-uid", Revision: "revision-1",
		SourceSnapshot: []byte("{}"),
		AgentCard:      &a2apb.AgentCard{Name: "assistant"}, EgressDestinations: []string{},
		ActorTemplateAtespace: "team-a", ActorTemplateName: "assistant-kagent-revision", ActorTemplateUID: "actor-template-uid",
	}
	upsertErr := store.UpsertAgentDefinition(t.Context(), database.AgentDefinition{Namespace: revision.Namespace, AgentName: revision.AgentName, AgentUID: revision.AgentUID, DesiredRevision: revision.Revision})
	require.NoError(t, upsertErr)
	_, err := store.RecordRuntimeRevision(t.Context(), revision, database.RecordRevisionOptions{Ready: true})
	require.NoError(t, err)
	session, _, err := store.CreateSession(t.Context(), &apiv1.Session{
		Id: uuid.NewString(), Creator: "alice", Agent: &apiv1.AgentProvenance{Ref: &apiv1.ResourceReference{Namespace: "team-a", Name: "assistant"}},
	}, uuid.NewString())
	require.NoError(t, err)
	operation, err := store.BeginSessionOperation(t.Context(), session.Id, apiv1.RuntimeOperation_RUNTIME_OPERATION_CREATE, false)
	require.NoError(t, err)
	executor := uuid.New()
	claimed, err := store.ClaimSessionOperation(t.Context(), session.Id, operation.ID, executor)
	require.NoError(t, err)
	require.True(t, claimed)
	session, err = store.FinishSessionOperation(t.Context(), session.Id, operation.ID, executor,
		substrate.ActorHost("team-a", substrate.ActorName(session.Id), ""), "actor-uid", "")
	require.NoError(t, err)
	return session
}

// healthyRuntimeWorkflow stands in for Substrate when a send refused for active
// work checks whether the runtime crashed: the runtime is healthy, so Revert
// returns the Session unchanged and the send is refused as before.
type healthyRuntimeWorkflow struct{}

func (healthyRuntimeWorkflow) Create(_ context.Context, session *apiv1.Session) (*apiv1.Session, error) {
	return session, nil
}

func (healthyRuntimeWorkflow) Revert(_ context.Context, session *apiv1.Session) (*apiv1.Session, error) {
	return session, nil
}

func (healthyRuntimeWorkflow) Delete(_ context.Context, session *apiv1.Session, _ bool) (*apiv1.Session, error) {
	return session, nil
}

func (healthyRuntimeWorkflow) QueueResumeRecovery(context.Context, string) {}
