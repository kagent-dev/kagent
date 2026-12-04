package grpcserver

import (
	"context"
	"fmt"
	"net"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
	"github.com/kagent-dev/kagent/go/core/internal/database"
	"github.com/kagent-dev/kagent/go/core/internal/dbtest"
	authimpl "github.com/kagent-dev/kagent/go/core/internal/httpserver/auth"
	sessionsvc "github.com/kagent-dev/kagent/go/core/internal/service/session"
	"github.com/kagent-dev/kagent/go/core/pkg/auth"
)

// upgradeTestWorkflow records the upgrades the transport admits. The workflow's
// own behavior is covered where it lives.
type upgradeTestWorkflow struct {
	healthyRuntimeWorkflow
	targets []string
	err     error
}

func (w *upgradeTestWorkflow) Upgrade(_ context.Context, session *apiv1.Session, target string) (*apiv1.Session, error) {
	w.targets = append(w.targets, target)
	if w.err != nil {
		return nil, w.err
	}
	return session, nil
}

type upgradeGRPCFixture struct {
	client   apiv1.SessionServiceClient
	workflow *upgradeTestWorkflow
	session  *apiv1.Session
	owner    context.Context
	visitor  context.Context
}

func newUpgradeGRPCFixture(t *testing.T) *upgradeGRPCFixture {
	t.Helper()
	dsn := dbtest.StartT(context.WithoutCancel(t.Context()), t)
	dbtest.MigrateT(t, dsn, false)
	db, err := database.Connect(t.Context(), &database.PostgresConfig{Pool: dbtest.PoolConfig(dsn)})
	require.NoError(t, err)
	t.Cleanup(db.Close)
	store := database.NewClient(db, "public")
	workflow := &upgradeTestWorkflow{}
	listener := bufconn.Listen(DefaultMaxMessageSize)
	server, err := New(Config{
		Listener: listener, Authenticator: &authimpl.InsecureAuthenticator{},
		SystemService: testSystemService(), ShareStore: store,
		SessionService: sessionsvc.NewService(store, &auth.NoopAuthorizer{}, workflow),
	})
	require.NoError(t, err)
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- server.Start(ctx) }()
	t.Cleanup(func() { stop(); require.NoError(t, <-done) })
	connection, err := grpc.NewClient("passthrough:///bufnet", grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return listener.Dial() }))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, connection.Close()) })
	return &upgradeGRPCFixture{
		client: apiv1.NewSessionServiceClient(connection), workflow: workflow, session: createTaskStoreSession(t, store),
		owner:   metadata.NewOutgoingContext(t.Context(), metadata.Pairs("x-user-id", "alice")),
		visitor: metadata.NewOutgoingContext(t.Context(), metadata.Pairs("x-user-id", "bob")),
	}
}

func TestUpgradeSessionThroughGRPC(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	revision := strings.Repeat("ab", 32)

	for _, target := range []string{"", revision} {
		t.Run(fmt.Sprintf("Given the Session's creator, when they upgrade it to revision %q, assert that the workflow receives that target and the Session is returned", target), func(t *testing.T) {
			fixture := newUpgradeGRPCFixture(t)

			response, err := fixture.client.UpgradeSession(fixture.owner, &apiv1.UpgradeSessionRequest{SessionId: fixture.session.Id, TargetRevision: target})

			require.NoError(t, err)
			require.Equal(t, fixture.session.Id, response.GetSession().GetId())
			require.Equal(t, []string{target}, fixture.workflow.targets)
		})
	}

	for _, test := range []struct {
		name    string
		request *apiv1.UpgradeSessionRequest
	}{
		{name: "a malformed Session ID", request: &apiv1.UpgradeSessionRequest{SessionId: "invalid"}},
		{name: "a target that is not a revision digest", request: &apiv1.UpgradeSessionRequest{TargetRevision: "latest"}},
	} {
		t.Run("Given "+test.name+", when the upgrade is requested, assert that it is rejected as invalid before any upgrade starts", func(t *testing.T) {
			fixture := newUpgradeGRPCFixture(t)
			if test.request.SessionId == "" {
				test.request.SessionId = fixture.session.Id
			}

			_, err := fixture.client.UpgradeSession(fixture.owner, test.request)

			require.Equal(t, codes.InvalidArgument, status.Code(err))
			require.Empty(t, fixture.workflow.targets)
		})
	}

	t.Run("Given a read-only share of the Session, when its holder requests an upgrade, assert that permission is denied and nothing is upgraded", func(t *testing.T) {
		fixture := newUpgradeGRPCFixture(t)
		share, err := fixture.client.CreateSessionShare(fixture.owner, &apiv1.CreateSessionShareRequest{SessionId: fixture.session.Id})
		require.NoError(t, err)
		readOnly := metadata.AppendToOutgoingContext(fixture.visitor, "x-share-token", share.Token)

		_, err = fixture.client.UpgradeSession(readOnly, &apiv1.UpgradeSessionRequest{SessionId: fixture.session.Id})

		require.Equal(t, codes.PermissionDenied, status.Code(err))
		require.Empty(t, fixture.workflow.targets)
	})

	t.Run("Given another user's Session, when a user without access requests an upgrade, assert that the Session is not found and nothing is upgraded", func(t *testing.T) {
		fixture := newUpgradeGRPCFixture(t)

		_, err := fixture.client.UpgradeSession(fixture.visitor, &apiv1.UpgradeSessionRequest{SessionId: fixture.session.Id})

		require.Equal(t, codes.NotFound, status.Code(err))
		require.Empty(t, fixture.workflow.targets)
	})

	for _, test := range []struct {
		name string
		err  error
		code codes.Code
	}{
		{name: "an upgrade the Session cannot accept", err: database.ErrFailedPrecondition, code: codes.FailedPrecondition},
		{name: "other lifecycle work owning the Session", err: database.ErrConflict, code: codes.Aborted},
		{name: "an upgrade left pending by a runtime outage", err: fmt.Errorf("substrate unavailable"), code: codes.Unavailable},
	} {
		t.Run("Given "+test.name+", when the upgrade is requested, assert that the caller receives "+test.code.String(), func(t *testing.T) {
			fixture := newUpgradeGRPCFixture(t)
			fixture.workflow.err = fmt.Errorf("upgrade: %w", test.err)

			_, err := fixture.client.UpgradeSession(fixture.owner, &apiv1.UpgradeSessionRequest{SessionId: fixture.session.Id})

			require.Equal(t, test.code, status.Code(err))
		})
	}
}
