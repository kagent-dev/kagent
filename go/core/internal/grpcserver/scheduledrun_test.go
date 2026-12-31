package grpcserver

import (
	"context"
	"net"
	"testing"
	"time"

	a2apb "github.com/a2aproject/a2a-go/v2/a2apb/v1"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/durationpb"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
	"github.com/kagent-dev/kagent/go/api/v1alpha3"
	"github.com/kagent-dev/kagent/go/core/internal/database"
	"github.com/kagent-dev/kagent/go/core/internal/dbtest"
	authimpl "github.com/kagent-dev/kagent/go/core/internal/httpserver/auth"
	"github.com/kagent-dev/kagent/go/core/internal/service/scheduledrun"
	sessionsvc "github.com/kagent-dev/kagent/go/core/internal/service/session"
	pkgauth "github.com/kagent-dev/kagent/go/core/pkg/auth"
)

// Uses the generated client, actual interceptors, and PostgreSQL. Kubernetes
// target lookup is faked; runtime execution is outside this reservation slice.
func TestScheduledRunServicePersistence(t *testing.T) {
	store, client, sessions, owner := scheduledRunTestServer(t)
	visitor := metadata.NewOutgoingContext(t.Context(), metadata.Pairs("x-user-id", "bob"))
	request := &apiv1.CreateScheduledRunRequest{
		Agent: &apiv1.ResourceReference{Namespace: "team", Name: "report"}, RequestId: "create",
		Config: &apiv1.ScheduledRunConfig{Schedule: "* * * * *", Prompt: "original"},
	}
	created, err := client.CreateScheduledRun(owner, request)
	require.NoError(t, err)
	schedule := created.ScheduledRun
	require.Equal(t, "alice", schedule.Creator)
	require.Equal(t, "UTC", schedule.Config.TimeZone)
	require.Equal(t, 15*time.Minute, schedule.Config.ExecutionTimeout.AsDuration())
	require.NotNil(t, schedule.NextExecutionTime)
	_, err = uuid.Parse(schedule.Id)
	require.NoError(t, err)
	_, err = client.GetScheduledRun(visitor, &apiv1.GetScheduledRunRequest{ScheduledRunId: schedule.Id})
	require.Equal(t, codes.NotFound, status.Code(err))
	listed, err := client.ListScheduledRuns(visitor, &apiv1.ListScheduledRunsRequest{})
	require.NoError(t, err)
	require.Empty(t, listed.ScheduledRuns)

	config := proto.CloneOf(schedule.Config)
	config.Paused = true
	updated, err := client.UpdateScheduledRun(owner, &apiv1.UpdateScheduledRunRequest{ScheduledRunId: schedule.Id, Etag: schedule.Etag, Config: config})
	require.NoError(t, err)
	require.Nil(t, updated.ScheduledRun.NextExecutionTime)
	_, err = client.UpdateScheduledRun(owner, &apiv1.UpdateScheduledRunRequest{ScheduledRunId: schedule.Id, Etag: schedule.Etag, Config: config})
	require.Equal(t, codes.Aborted, status.Code(err))
	trigger := &apiv1.TriggerScheduledRunRequest{ScheduledRunId: schedule.Id, RequestId: "manual"}
	reserved, err := client.TriggerScheduledRun(owner, trigger)
	require.NoError(t, err)
	require.NotEmpty(t, reserved.Execution.Id)
	require.Equal(t, apiv1.ScheduledRunExecutionState_SCHEDULED_RUN_EXECUTION_STATE_PENDING, reserved.Execution.State)
	require.Equal(t, "original", reserved.Execution.Prompt)
	_, err = client.TriggerScheduledRun(visitor, trigger)
	require.Equal(t, codes.NotFound, status.Code(err))
	_, err = client.GetScheduledRunExecution(visitor, &apiv1.GetScheduledRunExecutionRequest{ExecutionId: reserved.Execution.Id})
	require.Equal(t, codes.NotFound, status.Code(err))
	second, err := client.TriggerScheduledRun(owner, &apiv1.TriggerScheduledRunRequest{ScheduledRunId: schedule.Id, RequestId: "second"})
	require.NoError(t, err)
	firstPage, err := client.ListScheduledRunExecutions(owner, &apiv1.ListScheduledRunExecutionsRequest{ScheduledRunId: schedule.Id, Page: &apiv1.PageRequest{Limit: 1}})
	require.NoError(t, err)
	require.Len(t, firstPage.Executions, 1)
	require.Equal(t, second.Execution.Id, firstPage.Executions[0].Id, "newest firing is visible without paging through history")
	require.NotEmpty(t, firstPage.Page.NextPageToken)
	secondPage, err := client.ListScheduledRunExecutions(owner, &apiv1.ListScheduledRunExecutionsRequest{ScheduledRunId: schedule.Id, Page: &apiv1.PageRequest{Limit: 1, PageToken: firstPage.Page.NextPageToken}})
	require.NoError(t, err)
	require.Len(t, secondPage.Executions, 1)
	require.Equal(t, reserved.Execution.Id, secondPage.Executions[0].Id)
	require.Empty(t, secondPage.Page.NextPageToken)
	_, err = client.DeleteScheduledRun(owner, &apiv1.DeleteScheduledRunRequest{ScheduledRunId: schedule.Id})
	require.NoError(t, err)
	replayed, err := client.TriggerScheduledRun(owner, trigger)
	require.NoError(t, err)
	require.True(t, proto.Equal(reserved, replayed))
	trigger.RequestId = "after-delete"
	_, err = client.TriggerScheduledRun(owner, trigger)
	require.Equal(t, codes.FailedPrecondition, status.Code(err))
	history, err := client.ListScheduledRunExecutions(owner, &apiv1.ListScheduledRunExecutionsRequest{ScheduledRunId: schedule.Id})
	require.NoError(t, err)
	require.Len(t, history.Executions, 2)
	require.True(t, proto.Equal(reserved.Execution, history.Executions[1]))
	privateHistory, err := client.ListScheduledRunExecutions(visitor, &apiv1.ListScheduledRunExecutionsRequest{ScheduledRunId: schedule.Id})
	require.NoError(t, err)
	require.Empty(t, privateHistory.Executions)
	// The interceptor must reject malformed IDs before handlers convert to UUIDs.
	for _, id := range []string{"", "invalid"} {
		_, err = client.GetScheduledRun(owner, &apiv1.GetScheduledRunRequest{ScheduledRunId: id})
		require.Equal(t, codes.InvalidArgument, status.Code(err), "get schedule: %v", err)
		_, err = client.UpdateScheduledRun(owner, &apiv1.UpdateScheduledRunRequest{ScheduledRunId: id, Etag: schedule.Etag, Config: config})
		require.Equal(t, codes.InvalidArgument, status.Code(err), "update schedule: %v", err)
		_, err = client.DeleteScheduledRun(owner, &apiv1.DeleteScheduledRunRequest{ScheduledRunId: id})
		require.Equal(t, codes.InvalidArgument, status.Code(err), "delete schedule: %v", err)
		_, err = client.TriggerScheduledRun(owner, &apiv1.TriggerScheduledRunRequest{ScheduledRunId: id, RequestId: "invalid-id"})
		require.Equal(t, codes.InvalidArgument, status.Code(err), "trigger schedule: %v", err)
		_, err = client.GetScheduledRunExecution(owner, &apiv1.GetScheduledRunExecutionRequest{ExecutionId: id})
		require.Equal(t, codes.InvalidArgument, status.Code(err), "get execution: %v", err)
		_, err = client.ListScheduledRunExecutions(owner, &apiv1.ListScheduledRunExecutionsRequest{ScheduledRunId: id})
		require.Equal(t, codes.InvalidArgument, status.Code(err), "list executions: %v", err)
	}
	// Execution history survives deleting the linked conversation and schedule.
	linked, err := store.ReserveScheduledRunExecutionSession(t.Context(), uuid.MustParse(reserved.Execution.Id), "alice")
	require.NoError(t, err)
	require.NotEmpty(t, linked.SessionId)
	_, err = (&scheduledControllerWorkflow{store: store}).finish(t.Context(), linked.SessionId, apiv1.RuntimeOperation_RUNTIME_OPERATION_DELETE, "")
	require.NoError(t, err)
	_, err = sessions.GetSession(owner, &apiv1.GetSessionRequest{SessionId: linked.SessionId})
	require.Equal(t, codes.NotFound, status.Code(err))
	loaded, err := client.GetScheduledRunExecution(owner, &apiv1.GetScheduledRunExecutionRequest{ExecutionId: linked.Id})
	require.NoError(t, err)
	require.True(t, proto.Equal(linked, loaded.Execution))
	trigger.RequestId = "manual"
	replayed, err = client.TriggerScheduledRun(owner, trigger)
	require.NoError(t, err)
	require.True(t, proto.Equal(linked, replayed.Execution))
	creationRetry, err := client.CreateScheduledRun(owner, request)
	require.NoError(t, err)
	require.Equal(t, schedule.Id, creationRetry.ScheduledRun.Id)
	require.NotNil(t, creationRetry.ScheduledRun.DeletedAt)
	changed := proto.CloneOf(request)
	changed.Config.Prompt = "different"
	_, err = client.CreateScheduledRun(owner, changed)
	require.Equal(t, codes.AlreadyExists, status.Code(err))

	for _, tc := range []struct {
		name   string
		change func(*apiv1.CreateScheduledRunRequest)
	}{
		{"invalid namespace", func(r *apiv1.CreateScheduledRunRequest) { r.Agent.Namespace = "Bad/Namespace" }},
		{"missing config", func(r *apiv1.CreateScheduledRunRequest) { r.Config = nil }},
		{"blank prompt", func(r *apiv1.CreateScheduledRunRequest) { r.Config.Prompt = " \n\t" }},
		{"negative duration", func(r *apiv1.CreateScheduledRunRequest) {
			r.Config.ExecutionTimeout = durationpb.New(-time.Second)
		}},
		{"sub-microsecond duration", func(r *apiv1.CreateScheduledRunRequest) {
			r.Config.ExecutionTimeout = durationpb.New(time.Nanosecond)
		}},
		{"overflow duration", func(r *apiv1.CreateScheduledRunRequest) {
			r.Config.ExecutionTimeout = &durationpb.Duration{Seconds: 10000000000}
		}},
		{"invalid cron", func(r *apiv1.CreateScheduledRunRequest) { r.Config.Schedule = "@hourly" }},
		{"invalid zone", func(r *apiv1.CreateScheduledRunRequest) { r.Config.TimeZone = "Bad/Zone" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			invalid := proto.CloneOf(request)
			invalid.RequestId = tc.name
			tc.change(invalid)
			_, err := client.CreateScheduledRun(owner, invalid)
			require.Equal(t, codes.InvalidArgument, status.Code(err), "%v", err)
		})
	}
}

func scheduledRunTestServer(t *testing.T) (*database.Client, apiv1.ScheduledRunServiceClient, apiv1.SessionServiceClient, context.Context) {
	t.Helper()
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	dsn := dbtest.StartT(t.Context(), t)
	dbtest.MigrateT(t, dsn, false)
	db, err := database.Connect(t.Context(), &database.PostgresConfig{Pool: dbtest.PoolConfig(dsn)})
	require.NoError(t, err)
	t.Cleanup(db.Close)
	store := database.NewClient(db, "public")
	pair := database.AgentDefinition{Namespace: "team", AgentName: "report", AgentUID: "template-uid", DesiredRevision: "scheduled-revision"}
	upsertErr := store.UpsertAgentDefinition(t.Context(), pair)
	require.NoError(t, upsertErr)
	_, err = store.RecordRuntimeRevision(t.Context(), database.RuntimeRevision{
		Revision: pair.DesiredRevision, Namespace: pair.Namespace, AgentName: pair.AgentName, AgentUID: pair.AgentUID,
		SourceSnapshot: []byte("{}"), AgentCard: &a2apb.AgentCard{}, EgressDestinations: []string{},
		ActorTemplateAtespace: "team", ActorTemplateName: "runtime", ActorTemplateUID: "runtime-uid",
	}, database.RecordRevisionOptions{Ready: true})
	require.NoError(t, err)
	scheme := runtime.NewScheme()
	require.NoError(t, v1alpha3.AddToScheme(scheme))
	agent := &v1alpha3.Agent{ObjectMeta: metav1.ObjectMeta{Namespace: "team", Name: "report"}, Spec: v1alpha3.AgentSpec{
		Template:   v1alpha3.AgentTemplateSource{Ref: &corev1.LocalObjectReference{Name: "report"}},
		HarnessRef: corev1.LocalObjectReference{Name: "runtime"},
	}}
	kube := fake.NewClientBuilder().WithScheme(scheme).WithObjects(agent).Build()
	listener := bufconn.Listen(DefaultMaxMessageSize)
	server, err := New(Config{
		Listener: listener, Authenticator: &authimpl.InsecureAuthenticator{},
		SystemService:       testSystemService(),
		ScheduledRunService: scheduledrun.NewService(store, kube, &pkgauth.NoopAuthorizer{}),
		SessionService:      sessionsvc.NewService(store, &pkgauth.NoopAuthorizer{}, nil),
	})
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- server.Start(ctx) }()
	t.Cleanup(func() { cancel(); require.NoError(t, <-done) })
	connection, err := grpc.NewClient("passthrough:///bufnet", grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return listener.Dial() }))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, connection.Close()) })
	client := apiv1.NewScheduledRunServiceClient(connection)
	sessions := apiv1.NewSessionServiceClient(connection)
	owner := metadata.NewOutgoingContext(t.Context(), metadata.Pairs("x-user-id", "alice"))
	return store, client, sessions, owner
}

func TestScheduledRunServiceDeletesMalformedConfig(t *testing.T) {
	store, client, _, owner := scheduledRunTestServer(t)
	created, err := client.CreateScheduledRun(owner, &apiv1.CreateScheduledRunRequest{

		Agent: &apiv1.ResourceReference{Namespace: "team", Name: "report"}, RequestId: "create",
		Config: &apiv1.ScheduledRunConfig{Schedule: "* * * * *", Prompt: "original"},
	})
	require.NoError(t, err)
	schedule := created.ScheduledRun
	execution, err := client.TriggerScheduledRun(owner, &apiv1.TriggerScheduledRunRequest{ScheduledRunId: schedule.Id, RequestId: "manual"})
	require.NoError(t, err)
	// Inject a persisted config that public request validation would reject.
	// The internal write commits, then its response decoder rejects the payload.
	invalid := proto.CloneOf(schedule.Config)
	invalid.Prompt = " "
	_, err = store.UpdateScheduledRun(t.Context(), uuid.MustParse(schedule.Id), schedule.Creator, schedule.Etag, invalid)
	require.Error(t, err)
	_, err = client.GetScheduledRun(owner, &apiv1.GetScheduledRunRequest{ScheduledRunId: schedule.Id})
	require.Equal(t, codes.Internal, status.Code(err))
	visitor := metadata.NewOutgoingContext(t.Context(), metadata.Pairs("x-user-id", "bob"))
	request := &apiv1.DeleteScheduledRunRequest{ScheduledRunId: schedule.Id}
	_, err = client.DeleteScheduledRun(visitor, request)
	require.Equal(t, codes.NotFound, status.Code(err))
	deleted, err := client.DeleteScheduledRun(owner, request)
	require.NoError(t, err)
	require.Equal(t, schedule.Id, deleted.ScheduledRun.Id)
	require.Equal(t, schedule.Creator, deleted.ScheduledRun.Creator)
	require.NotNil(t, deleted.ScheduledRun.DeletedAt)
	require.Nil(t, deleted.ScheduledRun.Config)
	again, err := client.DeleteScheduledRun(owner, request)
	require.NoError(t, err)
	require.True(t, proto.Equal(deleted, again))
	listed, err := client.ListScheduledRuns(owner, &apiv1.ListScheduledRunsRequest{})
	require.NoError(t, err)
	require.Empty(t, listed.ScheduledRuns)
	history, err := client.GetScheduledRunExecution(owner, &apiv1.GetScheduledRunExecutionRequest{ExecutionId: execution.Execution.Id})
	require.NoError(t, err)
	require.True(t, proto.Equal(execution.Execution, history.Execution))
}

func TestScheduledRunTargetsSession(t *testing.T) {
	agent := &apiv1.ResourceReference{Namespace: "team", Name: "report"}
	config := &apiv1.ScheduledRunConfig{Schedule: "* * * * *", Prompt: "check in"}
	sessionFixture := func(t *testing.T) (apiv1.ScheduledRunServiceClient, context.Context, string) {
		t.Helper()
		store, client, _, owner := scheduledRunTestServer(t)
		created, _, err := store.CreateSession(t.Context(), &apiv1.Session{
			Id: uuid.NewString(), Creator: "alice", Agent: &apiv1.AgentProvenance{Ref: agent},
		}, "session")
		require.NoError(t, err)
		return client, owner, created.Id
	}

	t.Run("Given a caller's session, when they create a schedule for it, assert that the schedule and its executions use that session and its agent", func(t *testing.T) {
		client, owner, sessionID := sessionFixture(t)
		created, err := client.CreateScheduledRun(owner, &apiv1.CreateScheduledRunRequest{SessionId: sessionID, RequestId: "create", Config: config})
		require.NoError(t, err)
		require.Equal(t, sessionID, created.ScheduledRun.SessionId)
		require.True(t, proto.Equal(agent, created.ScheduledRun.Agent))

		triggered, err := client.TriggerScheduledRun(owner, &apiv1.TriggerScheduledRunRequest{ScheduledRunId: created.ScheduledRun.Id, RequestId: "manual"})
		require.NoError(t, err)
		require.Equal(t, sessionID, triggered.Execution.SessionId)
	})

	t.Run("Given another user's session, when a caller creates a schedule for it, assert that the request fails a precondition", func(t *testing.T) {
		client, _, sessionID := sessionFixture(t)
		visitor := metadata.NewOutgoingContext(t.Context(), metadata.Pairs("x-user-id", "bob"))
		_, err := client.CreateScheduledRun(visitor, &apiv1.CreateScheduledRunRequest{SessionId: sessionID, RequestId: "create", Config: config})
		require.Equal(t, codes.FailedPrecondition, status.Code(err))
	})

	scenarios := map[string]func(sessionID string) *apiv1.CreateScheduledRunRequest{
		"Given a caller's session, when they create a schedule naming both it and an agent, assert that the request is invalid": func(sessionID string) *apiv1.CreateScheduledRunRequest {
			return &apiv1.CreateScheduledRunRequest{Agent: agent, SessionId: sessionID, RequestId: "create", Config: config}
		},
		"Given a caller's session, when they create a schedule naming no target, assert that the request is invalid": func(string) *apiv1.CreateScheduledRunRequest {
			return &apiv1.CreateScheduledRunRequest{RequestId: "create", Config: config}
		},
	}
	for name, request := range scenarios {
		t.Run(name, func(t *testing.T) {
			client, owner, sessionID := sessionFixture(t)
			_, err := client.CreateScheduledRun(owner, request(sessionID))
			require.Equal(t, codes.InvalidArgument, status.Code(err))
		})
	}
}
