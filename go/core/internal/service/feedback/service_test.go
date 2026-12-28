package feedback

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
	"github.com/kagent-dev/kagent/go/core/internal/database"
	"github.com/kagent-dev/kagent/go/core/internal/service/serviceerrors"
	"github.com/kagent-dev/kagent/go/core/pkg/auth"
)

func TestFeedbackService(t *testing.T) {
	sessionID := uuid.NewString()

	t.Run("Given an authorized caller, when they rate a task, assert that the rating is stored under their identity", func(t *testing.T) {
		store := &fakeStore{}
		authorizer := &recordingAuthorizer{}
		service := NewService(store, authorizer)

		created, err := service.Create(callerContext("alice"), CreateRequest{
			SessionID: sessionID, TaskID: "task-1",
			Rating: apiv1.FeedbackRating_FEEDBACK_RATING_NEGATIVE, Comment: "wrong answer",
		})

		require.NoError(t, err)
		require.Equal(t, "alice", created.GetCreator())
		require.Equal(t, sessionID, created.GetSessionId())
		require.Equal(t, "task-1", created.GetTaskId())
		require.Equal(t, uuid.Version(7), uuid.MustParse(created.GetId()).Version(), "IDs list in creation order")
		require.Equal(t, []string{"create Feedback/", "get Session/" + sessionID}, authorizer.checks)
	})

	t.Run("Given a share link, when its visitor calls any feedback operation, assert that it is denied before the store", func(t *testing.T) {
		store := &fakeStore{}
		service := NewService(store, &recordingAuthorizer{})
		ctx := auth.ShareContextTo(callerContext("visitor"), &auth.ShareContext{UserID: "alice", SessionID: sessionID})

		_, createErr := service.Create(ctx, CreateRequest{SessionID: sessionID, Rating: apiv1.FeedbackRating_FEEDBACK_RATING_POSITIVE})
		_, listErr := service.List(ctx, ListRequest{SessionID: sessionID})
		deleteErr := service.Delete(ctx, uuid.NewString())

		for _, err := range []error{createErr, listErr, deleteErr} {
			require.Equal(t, serviceerrors.CodePermissionDenied, serviceerrors.CodeOf(err))
		}
		require.Zero(t, store.calls)
	})

	t.Run("Given a caller without read access to the Session, when they rate it, assert that it is denied before the store", func(t *testing.T) {
		store := &fakeStore{}
		service := NewService(store, &recordingAuthorizer{deny: "get Session/" + sessionID})

		_, err := service.Create(callerContext("alice"), CreateRequest{SessionID: sessionID, Rating: apiv1.FeedbackRating_FEEDBACK_RATING_POSITIVE})

		require.Equal(t, serviceerrors.CodePermissionDenied, serviceerrors.CodeOf(err))
		require.Zero(t, store.calls)
	})

	t.Run("Given no authenticated principal, when a caller rates a Session, assert that it is unauthenticated", func(t *testing.T) {
		service := NewService(&fakeStore{}, &recordingAuthorizer{})

		_, err := service.Create(context.Background(), CreateRequest{SessionID: sessionID, Rating: apiv1.FeedbackRating_FEEDBACK_RATING_POSITIVE})

		require.Equal(t, serviceerrors.CodeUnauthenticated, serviceerrors.CodeOf(err))
	})

	invalid := []struct {
		name    string
		request CreateRequest
	}{
		{name: "an unspecified rating", request: CreateRequest{SessionID: sessionID}},
		{name: "an unknown rating", request: CreateRequest{SessionID: sessionID, Rating: apiv1.FeedbackRating(9)}},
		{name: "a malformed Session ID", request: CreateRequest{SessionID: "not-a-uuid", Rating: apiv1.FeedbackRating_FEEDBACK_RATING_POSITIVE}},
	}
	for _, scenario := range invalid {
		t.Run(fmt.Sprintf("Given a direct service caller, when they rate with %s, assert that the request is invalid", scenario.name), func(t *testing.T) {
			store := &fakeStore{}
			service := NewService(store, &recordingAuthorizer{})

			_, err := service.Create(callerContext("alice"), scenario.request)

			require.Equal(t, serviceerrors.CodeInvalidArgument, serviceerrors.CodeOf(err))
			require.Zero(t, store.calls)
		})
	}

	t.Run("Given a Session the store cannot find for the caller, when they rate it, assert that it is not found", func(t *testing.T) {
		service := NewService(&fakeStore{err: fmt.Errorf("upsert: %w", database.ErrNotFound)}, &recordingAuthorizer{})

		_, err := service.Create(callerContext("alice"), CreateRequest{SessionID: sessionID, Rating: apiv1.FeedbackRating_FEEDBACK_RATING_POSITIVE})

		require.Equal(t, serviceerrors.CodeNotFound, serviceerrors.CodeOf(err))
	})

	t.Run("Given more ratings than one page, when the caller lists them, assert that the next page starts after the last returned rating", func(t *testing.T) {
		store := &fakeStore{}
		for range 3 {
			store.rows = append(store.rows, &apiv1.Feedback{Id: uuid.Must(uuid.NewV7()).String(), SessionId: sessionID})
		}
		service := NewService(store, &recordingAuthorizer{})

		first, err := service.List(callerContext("alice"), ListRequest{SessionID: sessionID, PageSize: 2})
		require.NoError(t, err)
		second, err := service.List(callerContext("alice"), ListRequest{SessionID: sessionID, PageSize: 2, PageToken: first.NextPageToken})

		require.NoError(t, err)
		require.Len(t, first.Feedback, 2)
		require.NotEmpty(t, first.NextPageToken)
		require.Equal(t, store.rows[1].GetId(), store.afterIDs[1])
		require.Len(t, second.Feedback, 1)
		require.Empty(t, second.NextPageToken)
		require.Equal(t, "alice", store.owner)
	})

	pages := []struct {
		name    string
		request ListRequest
	}{
		{name: "a page limit above the maximum", request: ListRequest{SessionID: sessionID, PageSize: maxPageSize + 1}},
		{name: "a negative page limit", request: ListRequest{SessionID: sessionID, PageSize: -1}},
		{name: "a malformed page token", request: ListRequest{SessionID: sessionID, PageToken: "%%%"}},
	}
	for _, scenario := range pages {
		t.Run(fmt.Sprintf("Given a direct service caller, when they list with %s, assert that the request is invalid", scenario.name), func(t *testing.T) {
			service := NewService(&fakeStore{}, &recordingAuthorizer{})

			_, err := service.List(callerContext("alice"), scenario.request)

			require.Equal(t, serviceerrors.CodeInvalidArgument, serviceerrors.CodeOf(err))
		})
	}

	t.Run("Given a rating the caller does not own, when they delete it, assert that it is not found", func(t *testing.T) {
		store := &fakeStore{err: database.ErrNotFound}
		authorizer := &recordingAuthorizer{}
		id := uuid.NewString()

		err := NewService(store, authorizer).Delete(callerContext("bob"), id)

		require.Equal(t, serviceerrors.CodeNotFound, serviceerrors.CodeOf(err))
		require.Equal(t, "bob", store.owner)
		require.Equal(t, []string{"delete Feedback/" + id}, authorizer.checks)
	})
}

type testSession struct{ userID string }

func (s testSession) Principal() auth.Principal { return auth.Principal{ID: s.userID} }

func callerContext(userID string) context.Context {
	return auth.AuthSessionTo(context.Background(), testSession{userID: userID})
}

// recordingAuthorizer records each check as "verb Type/Name" and denies the one named.
type recordingAuthorizer struct {
	checks []string
	deny   string
}

func (a *recordingAuthorizer) Check(_ context.Context, _ auth.Principal, verb auth.Verb, resource auth.Resource) error {
	check := fmt.Sprintf("%s %s/%s", verb, resource.Type, resource.Name)
	a.checks = append(a.checks, check)
	if check == a.deny {
		return errors.New("denied")
	}
	return nil
}

type fakeStore struct {
	calls    int
	err      error
	owner    string
	rows     []*apiv1.Feedback
	afterIDs []string
}

func (s *fakeStore) UpsertSessionFeedback(_ context.Context, feedback *apiv1.Feedback) (*apiv1.Feedback, error) {
	s.calls++
	if s.err != nil {
		return nil, s.err
	}
	s.owner = feedback.GetCreator()
	return feedback, nil
}

func (s *fakeStore) ListSessionFeedback(_ context.Context, _, owner, afterID string, limit int) ([]*apiv1.Feedback, error) {
	s.calls++
	s.owner = owner
	s.afterIDs = append(s.afterIDs, afterID)
	start := 0
	for i, row := range s.rows {
		if row.GetId() == afterID {
			start = i + 1
		}
	}
	return s.rows[start:min(len(s.rows), start+limit)], nil
}

func (s *fakeStore) DeleteSessionFeedback(_ context.Context, _, owner string) error {
	s.calls++
	s.owner = owner
	return s.err
}
