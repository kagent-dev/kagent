package database

import (
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
)

func TestSessionFeedback(t *testing.T) {
	t.Run("Given a rated Session, when its owner rates the same target again, assert that the rating is replaced in place", func(t *testing.T) {
		client, session, taskID := newFeedbackFixture(t)
		first, err := client.UpsertSessionFeedback(t.Context(), newFeedback(session.Id, "", "alice", apiv1.FeedbackRating_FEEDBACK_RATING_POSITIVE, "worked"))
		require.NoError(t, err)
		onTask, err := client.UpsertSessionFeedback(t.Context(), newFeedback(session.Id, taskID, "alice", apiv1.FeedbackRating_FEEDBACK_RATING_NEGATIVE, "wrong file"))
		require.NoError(t, err)

		again, err := client.UpsertSessionFeedback(t.Context(), newFeedback(session.Id, "", "alice", apiv1.FeedbackRating_FEEDBACK_RATING_NEGATIVE, "changed my mind"))
		require.NoError(t, err)

		require.Equal(t, first.GetId(), again.GetId(), "the existing rating keeps its identity")
		require.Equal(t, apiv1.FeedbackRating_FEEDBACK_RATING_NEGATIVE, again.GetRating())
		require.Equal(t, "changed my mind", again.GetComment())
		require.Equal(t, first.GetCreatedAt().AsTime(), again.GetCreatedAt().AsTime())
		require.True(t, again.GetUpdatedAt().AsTime().After(first.GetUpdatedAt().AsTime()))
		require.Equal(t, session.GetPreparedRevision(), again.GetPreparedRevision())
		require.NotEmpty(t, again.GetPreparedRevision())
		listed, err := client.ListSessionFeedback(t.Context(), session.Id, "alice", "", 10)
		require.NoError(t, err)
		require.Len(t, listed, 2, "a Session rating and a task rating are separate targets")
		require.Equal(t, []string{first.GetId(), onTask.GetId()}, []string{listed[0].GetId(), listed[1].GetId()})
		require.Equal(t, taskID, listed[1].GetTaskId())
		require.Equal(t, "alice", listed[1].GetCreator())

		page, err := client.ListSessionFeedback(t.Context(), session.Id, "alice", first.GetId(), 10)
		require.NoError(t, err)
		require.Len(t, page, 1)
		require.Equal(t, onTask.GetId(), page[0].GetId())
	})

	t.Run("Given another user's Session, when a caller rates, lists, or deletes its feedback, assert that the Session is not found", func(t *testing.T) {
		client, session, _ := newFeedbackFixture(t)
		owned, err := client.UpsertSessionFeedback(t.Context(), newFeedback(session.Id, "", "alice", apiv1.FeedbackRating_FEEDBACK_RATING_POSITIVE, ""))
		require.NoError(t, err)

		_, err = client.UpsertSessionFeedback(t.Context(), newFeedback(session.Id, "", "bob", apiv1.FeedbackRating_FEEDBACK_RATING_NEGATIVE, ""))
		require.ErrorIs(t, err, ErrNotFound)
		listed, err := client.ListSessionFeedback(t.Context(), session.Id, "bob", "", 10)
		require.NoError(t, err)
		require.Empty(t, listed)
		require.ErrorIs(t, client.DeleteSessionFeedback(t.Context(), owned.GetId(), "bob"), ErrNotFound)

		listed, err = client.ListSessionFeedback(t.Context(), session.Id, "alice", "", 10)
		require.NoError(t, err)
		require.Len(t, listed, 1, "a refused caller changes nothing")
	})

	t.Run("Given a task outside the Session, when its owner rates that task, assert that the target is not found", func(t *testing.T) {
		client, session, _ := newFeedbackFixture(t)
		other, otherTask := waitingTaskFixture(t, client)
		require.NotEqual(t, session.Id, other.Id)

		for _, taskID := range []string{string(otherTask.ID), "missing-task"} {
			_, err := client.UpsertSessionFeedback(t.Context(), newFeedback(session.Id, taskID, "alice", apiv1.FeedbackRating_FEEDBACK_RATING_POSITIVE, ""))
			require.ErrorIs(t, err, ErrNotFound, taskID)
		}
	})

	t.Run("Given a deleted rating, when its owner rates the same target, assert that a new rating is created", func(t *testing.T) {
		client, session, _ := newFeedbackFixture(t)
		first, err := client.UpsertSessionFeedback(t.Context(), newFeedback(session.Id, "", "alice", apiv1.FeedbackRating_FEEDBACK_RATING_POSITIVE, ""))
		require.NoError(t, err)
		require.NoError(t, client.DeleteSessionFeedback(t.Context(), first.GetId(), "alice"))
		require.ErrorIs(t, client.DeleteSessionFeedback(t.Context(), first.GetId(), "alice"), ErrNotFound)

		second, err := client.UpsertSessionFeedback(t.Context(), newFeedback(session.Id, "", "alice", apiv1.FeedbackRating_FEEDBACK_RATING_POSITIVE, ""))
		require.NoError(t, err)

		require.NotEqual(t, first.GetId(), second.GetId())
	})

	t.Run("Given a rated Session, when its owner deletes the Session, assert that its feedback is removed", func(t *testing.T) {
		client, session, taskID := newFeedbackFixture(t)
		for _, target := range []string{"", taskID} {
			_, err := client.UpsertSessionFeedback(t.Context(), newFeedback(session.Id, target, "alice", apiv1.FeedbackRating_FEEDBACK_RATING_NEGATIVE, ""))
			require.NoError(t, err)
		}

		require.NoError(t, deleteSession(t.Context(), client, session.Id))

		require.Zero(t, countSessionFeedback(t, client), "the Session tombstone keeps no ratings")
		_, err := client.UpsertSessionFeedback(t.Context(), newFeedback(session.Id, "", "alice", apiv1.FeedbackRating_FEEDBACK_RATING_POSITIVE, ""))
		require.ErrorIs(t, err, ErrNotFound, "a deleted Session cannot be rated")
	})

	t.Run("Given concurrent rating and Session deletion, when both finish, assert that no rating survives", func(t *testing.T) {
		client, _, _ := newFeedbackFixture(t)
		for range 8 {
			session, _, err := client.CreateSession(t.Context(), newSessionRequest(uuid.NewString(), "assistant", "kagent", ""), uuid.NewString())
			require.NoError(t, err)
			start := make(chan struct{})
			rated, deleted := make(chan error, 1), make(chan error, 1)
			go func() {
				<-start
				_, err := client.UpsertSessionFeedback(t.Context(), newFeedback(session.Id, "", "alice", apiv1.FeedbackRating_FEEDBACK_RATING_POSITIVE, ""))
				rated <- err
			}()
			go func() {
				<-start
				deleted <- deleteSession(t.Context(), client, session.Id)
			}()
			close(start)
			rateErr, deleteErr := <-rated, <-deleted
			require.NoError(t, deleteErr)
			if rateErr != nil {
				require.ErrorIs(t, rateErr, ErrNotFound)
			}
		}

		require.Zero(t, countSessionFeedback(t, client))
	})

	t.Run("Given the feedback table, when a comment exceeds 2000 characters, assert that the database rejects it", func(t *testing.T) {
		client, session, _ := newFeedbackFixture(t)
		comment := strings.Repeat("é", 2000)
		_, err := client.UpsertSessionFeedback(t.Context(), newFeedback(session.Id, "", "alice", apiv1.FeedbackRating_FEEDBACK_RATING_POSITIVE, comment))
		require.NoError(t, err, "the limit counts characters, not bytes")

		_, err = client.UpsertSessionFeedback(t.Context(), newFeedback(session.Id, "", "alice", apiv1.FeedbackRating_FEEDBACK_RATING_POSITIVE, comment+"x"))

		require.ErrorContains(t, err, "session_feedback_comment_check")
	})
}

// newFeedbackFixture returns a ready Session owned by alice with one waiting task.
func newFeedbackFixture(t *testing.T) (*Client, *apiv1.Session, string) {
	t.Helper()
	client := NewClient(setupTestDB(t), "public")
	sessionFixture(t, client, t.Context(), "team-a", "revision", "assistant", "kagent")
	session, task := waitingTaskFixture(t, client)
	return client, session, string(task.ID)
}

// newFeedback uses time-ordered IDs, as the service does, so pages list in rating order.
func newFeedback(sessionID, taskID, creator string, rating apiv1.FeedbackRating, comment string) *apiv1.Feedback {
	return &apiv1.Feedback{
		Id: uuid.Must(uuid.NewV7()).String(), SessionId: sessionID, TaskId: taskID,
		Creator: creator, Rating: rating, Comment: comment,
	}
}

func countSessionFeedback(t *testing.T, client *Client) int64 {
	t.Helper()
	count, err := queryOne(t.Context(), client.db, `SELECT count(*) FROM session_feedback`, pgx.RowTo[int64])
	require.NoError(t, err)
	return count
}
