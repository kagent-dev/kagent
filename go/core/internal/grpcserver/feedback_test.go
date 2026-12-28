package grpcserver

import (
	"context"
	"net"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
	"github.com/kagent-dev/kagent/go/core/internal/database"
	authimpl "github.com/kagent-dev/kagent/go/core/internal/httpserver/auth"
	"github.com/kagent-dev/kagent/go/core/internal/service/feedback"
	pkgauth "github.com/kagent-dev/kagent/go/core/pkg/auth"
)

func TestFeedbackServicePoliciesMatchTheirEffect(t *testing.T) {
	policies := DefaultMethodPolicies()
	for method, want := range map[string]pkgauth.AccessMode{
		apiv1.FeedbackService_CreateFeedback_FullMethodName: pkgauth.AccessCreate,
		apiv1.FeedbackService_ListFeedback_FullMethodName:   pkgauth.AccessRead,
		apiv1.FeedbackService_DeleteFeedback_FullMethodName: pkgauth.AccessDelete,
	} {
		t.Run(method, func(t *testing.T) {
			got, ok := policies[method]
			require.True(t, ok, "an unconfigured method is denied outright")
			require.Equal(t, want, got)
		})
	}
}

func TestFeedbackRPCs(t *testing.T) {
	sessionID := uuid.NewString()

	t.Run("Given a Session owner, when they rate, list, and delete feedback over gRPC, assert that each call reaches the store as them", func(t *testing.T) {
		store := &feedbackRPCStore{}
		client := newFeedbackRPCClient(t, store)
		owner := metadata.NewOutgoingContext(t.Context(), metadata.Pairs("x-user-id", "alice"))

		created, err := client.CreateFeedback(owner, &apiv1.CreateFeedbackRequest{
			SessionId: sessionID, TaskId: "task-1",
			Rating: apiv1.FeedbackRating_FEEDBACK_RATING_NEGATIVE, Comment: "wrong answer",
		})
		require.NoError(t, err)
		listed, err := client.ListFeedback(owner, &apiv1.ListFeedbackRequest{SessionId: sessionID, Page: &apiv1.PageRequest{Limit: 1}})
		require.NoError(t, err)
		_, err = client.DeleteFeedback(owner, &apiv1.DeleteFeedbackRequest{FeedbackId: created.GetFeedback().GetId()})
		require.NoError(t, err)

		require.Equal(t, "alice", created.GetFeedback().GetCreator())
		require.Equal(t, "task-1", created.GetFeedback().GetTaskId())
		require.Equal(t, "wrong answer", created.GetFeedback().GetComment())
		require.Len(t, listed.GetFeedback(), 1)
		require.Empty(t, listed.GetPage().GetNextPageToken())
		require.Equal(t, []string{"alice", "alice", "alice"}, store.owners)
		require.Equal(t, []string{created.GetFeedback().GetId()}, store.deleted)
	})

	t.Run("Given the server, when a caller rates without choosing thumbs up or down, assert that validation rejects it before the store", func(t *testing.T) {
		store := &feedbackRPCStore{}
		client := newFeedbackRPCClient(t, store)
		owner := metadata.NewOutgoingContext(t.Context(), metadata.Pairs("x-user-id", "alice"))

		_, err := client.CreateFeedback(owner, &apiv1.CreateFeedbackRequest{SessionId: sessionID})

		require.Equal(t, codes.InvalidArgument, status.Code(err))
		require.Empty(t, store.owners)
	})

	t.Run("Given a Session the store cannot find for the caller, when they rate it, assert that the caller gets NotFound", func(t *testing.T) {
		client := newFeedbackRPCClient(t, &feedbackRPCStore{err: database.ErrNotFound})
		visitor := metadata.NewOutgoingContext(t.Context(), metadata.Pairs("x-user-id", "bob"))

		_, err := client.CreateFeedback(visitor, &apiv1.CreateFeedbackRequest{
			SessionId: sessionID, Rating: apiv1.FeedbackRating_FEEDBACK_RATING_POSITIVE,
		})

		require.Equal(t, codes.NotFound, status.Code(err))
	})

	t.Run("Given a read-only share link, when its visitor rates or lists feedback, assert that both are denied before the store", func(t *testing.T) {
		store := &feedbackRPCStore{}
		client := newFeedbackRPCClient(t, store)
		visitor := metadata.NewOutgoingContext(t.Context(), metadata.Pairs("x-user-id", "visitor", "x-share-token", "token"))

		_, createErr := client.CreateFeedback(visitor, &apiv1.CreateFeedbackRequest{
			SessionId: sessionID, Rating: apiv1.FeedbackRating_FEEDBACK_RATING_POSITIVE,
		})
		_, listErr := client.ListFeedback(visitor, &apiv1.ListFeedbackRequest{SessionId: sessionID})

		require.Equal(t, codes.PermissionDenied, status.Code(createErr))
		require.Equal(t, codes.PermissionDenied, status.Code(listErr))
		require.Empty(t, store.owners)
	})
}

func newFeedbackRPCClient(t *testing.T, store *feedbackRPCStore) apiv1.FeedbackServiceClient {
	t.Helper()
	listener := bufconn.Listen(DefaultMaxMessageSize)
	server, err := New(Config{
		Listener: listener, Authenticator: &authimpl.InsecureAuthenticator{},
		SystemService: testSystemService(),
		ShareStore: &testShareStore{
			sessionShare: &apiv1.SessionShare{SessionId: uuid.NewString()}, ownerUserID: "alice",
		},
		FeedbackService: feedback.NewService(store, &pkgauth.NoopAuthorizer{}),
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
	return apiv1.NewFeedbackServiceClient(connection)
}

// feedbackRPCStore keeps ratings in memory and records the owner of each call.
type feedbackRPCStore struct {
	err     error
	owners  []string
	rows    []*apiv1.Feedback
	deleted []string
}

func (s *feedbackRPCStore) UpsertSessionFeedback(_ context.Context, value *apiv1.Feedback) (*apiv1.Feedback, error) {
	s.owners = append(s.owners, value.GetCreator())
	if s.err != nil {
		return nil, s.err
	}
	s.rows = append(s.rows, value)
	return value, nil
}

func (s *feedbackRPCStore) ListSessionFeedback(_ context.Context, _, owner, _ string, limit int) ([]*apiv1.Feedback, error) {
	s.owners = append(s.owners, owner)
	return s.rows[:min(len(s.rows), limit)], s.err
}

func (s *feedbackRPCStore) DeleteSessionFeedback(_ context.Context, id, owner string) error {
	s.owners = append(s.owners, owner)
	s.deleted = append(s.deleted, id)
	return s.err
}
