package e2e_test

import (
	"testing"

	a2atype "github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
)

func TestSessionFeedback(t *testing.T) {
	t.Parallel()
	forEachHarness(t, func(t *testing.T, harness testHarness) {
		t.Parallel()
		fixture := newInteractionFixture(t, harness, interactionTarget(t), startInteractionMock(t))
		_, _, task := fixture.send(t, "What is 2+2?")

		first, err := fixture.feedback.CreateFeedback(fixture.ctx, &apiv1.CreateFeedbackRequest{
			SessionId: fixture.sessionID, TaskId: string(task.ID), Rating: apiv1.FeedbackRating_FEEDBACK_RATING_POSITIVE,
		})
		require.NoError(t, err)
		require.NotEmpty(t, first.GetFeedback().GetPreparedRevision())
		rerated, err := fixture.feedback.CreateFeedback(fixture.ctx, &apiv1.CreateFeedbackRequest{
			SessionId: fixture.sessionID, TaskId: string(task.ID),
			Rating: apiv1.FeedbackRating_FEEDBACK_RATING_NEGATIVE, Comment: "changed my mind",
		})
		require.NoError(t, err)
		require.Equal(t, first.GetFeedback().GetId(), rerated.GetFeedback().GetId(), "re-rating replaces the earlier rating")
		listed, err := fixture.feedback.ListFeedback(fixture.ctx, &apiv1.ListFeedbackRequest{SessionId: fixture.sessionID})
		require.NoError(t, err)
		require.Len(t, listed.GetFeedback(), 1)
		require.Equal(t, apiv1.FeedbackRating_FEEDBACK_RATING_NEGATIVE, listed.GetFeedback()[0].GetRating())

		share, err := fixture.sessions.CreateSessionShare(fixture.ctx, &apiv1.CreateSessionShareRequest{SessionId: fixture.sessionID})
		require.NoError(t, err)
		visitor := metadata.NewOutgoingContext(fixture.ctx, metadata.Pairs("x-user-id", "share-reader", "x-share-token", share.Token, a2atype.SvcParamVersion, string(a2atype.Version)))
		_, err = fixture.feedback.CreateFeedback(visitor, &apiv1.CreateFeedbackRequest{
			SessionId: fixture.sessionID, Rating: apiv1.FeedbackRating_FEEDBACK_RATING_POSITIVE,
		})
		require.Equal(t, codes.PermissionDenied, status.Code(err), "a read-only share must not rate the Session")

		_, err = fixture.sessions.DeleteSession(fixture.ctx, &apiv1.DeleteSessionRequest{SessionId: fixture.sessionID})
		require.NoError(t, err)
		afterDelete, err := fixture.feedback.ListFeedback(fixture.ctx, &apiv1.ListFeedbackRequest{SessionId: fixture.sessionID})
		require.NoError(t, err)
		require.Empty(t, afterDelete.GetFeedback(), "feedback goes with its Session")
		_, err = fixture.feedback.CreateFeedback(fixture.ctx, &apiv1.CreateFeedbackRequest{
			SessionId: fixture.sessionID, Rating: apiv1.FeedbackRating_FEEDBACK_RATING_POSITIVE,
		})
		require.Equal(t, codes.NotFound, status.Code(err), "a deleted Session cannot be rated")
	})
}
