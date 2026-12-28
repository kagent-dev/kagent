package database

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/types/known/timestamppb"

	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
)

type sessionFeedbackRow struct {
	ID               uuid.UUID
	SessionID        uuid.UUID
	TaskID           *string
	UserID           string
	Rating           string
	Comment          string
	PreparedRevision *string
	CreatedAt        time.Time
	UpdatedAt        time.Time
}

// toSessionFeedback decodes a stored rating and rejects one this binary cannot
// represent rather than returning it as unspecified.
func toSessionFeedback(row sessionFeedbackRow) (*apiv1.Feedback, error) {
	rating, ok := apiv1.FeedbackRating_value[row.Rating]
	if !ok || rating == int32(apiv1.FeedbackRating_FEEDBACK_RATING_UNSPECIFIED) {
		return nil, fmt.Errorf("session feedback %s has invalid rating %q", row.ID, row.Rating)
	}
	return &apiv1.Feedback{
		Id:               row.ID.String(),
		SessionId:        row.SessionID.String(),
		TaskId:           derefStr(row.TaskID),
		Creator:          row.UserID,
		Rating:           apiv1.FeedbackRating(rating),
		Comment:          row.Comment,
		PreparedRevision: derefStr(row.PreparedRevision),
		CreatedAt:        timestamppb.New(row.CreatedAt),
		UpdatedAt:        timestamppb.New(row.UpdatedAt),
	}, nil
}

// UpsertSessionFeedback records the creator's rating of a live Session they own,
// or of one task in it, and returns the stored rating. Rating the same target
// again replaces the rating and comment and keeps the original ID and creation
// time. The Session's current prepared revision is recorded with the rating. A
// missing or unowned Session, or a task outside it, returns ErrNotFound.
// Insertion locks the Session so concurrent deletion either removes this rating
// or prevents it.
func (c *Client) UpsertSessionFeedback(ctx context.Context, feedback *apiv1.Feedback) (*apiv1.Feedback, error) {
	if feedback == nil {
		return nil, fmt.Errorf("missing Session feedback")
	}
	id, err := uuid.Parse(feedback.GetId())
	if err != nil {
		return nil, fmt.Errorf("invalid Session feedback ID: %w", err)
	}
	sessionID, err := uuid.Parse(feedback.GetSessionId())
	if err != nil {
		return nil, fmt.Errorf("invalid Session feedback session ID: %w", err)
	}
	if feedback.GetCreator() == "" {
		return nil, fmt.Errorf("session feedback requires a creator")
	}
	switch feedback.GetRating() {
	case apiv1.FeedbackRating_FEEDBACK_RATING_POSITIVE, apiv1.FeedbackRating_FEEDBACK_RATING_NEGATIVE:
	default:
		return nil, fmt.Errorf("invalid Session feedback rating %s", feedback.GetRating())
	}
	row, err := queryOne(ctx, c.db, `
		INSERT INTO session_feedback AS f (id, history_id, task_id, user_id, rating, comment, prepared_revision)
		SELECT $1, s.history_id, NULLIF($3::text, ''), $4, $5, $6, s.prepared_revision
		FROM session_record s
		WHERE s.id = $2 AND s.user_id = $4 AND s.state <> 'RUNTIME_STATE_DELETED'
		  AND (NULLIF($3::text, '') IS NULL OR EXISTS (
		      SELECT 1 FROM session_task t WHERE t.history_id = s.history_id AND t.id = $3::text))
		FOR UPDATE
		ON CONFLICT (history_id, user_id, (COALESCE(task_id, ''))) DO UPDATE
		SET rating = EXCLUDED.rating, comment = EXCLUDED.comment,
		    prepared_revision = EXCLUDED.prepared_revision, updated_at = clock_timestamp()
		RETURNING f.id, $2::uuid AS session_id, f.task_id, f.user_id, f.rating, f.comment,
		    f.prepared_revision, f.created_at, f.updated_at
	`,
		pgx.RowToStructByName[sessionFeedbackRow], id, sessionID, feedback.GetTaskId(),
		feedback.GetCreator(), feedback.GetRating().String(), feedback.GetComment(),
	)
	if err != nil {
		return nil, fmt.Errorf("upsert Session feedback: %w", notFoundOr(err))
	}
	return toSessionFeedback(row)
}

// ListSessionFeedback returns ratings only for a live Session owned by userID, in
// ascending ID order after afterID, up to limit. A missing or unowned Session
// yields an empty page.
func (c *Client) ListSessionFeedback(ctx context.Context, sessionID, userID, afterID string, limit int) ([]*apiv1.Feedback, error) {
	rows, err := queryMany(ctx, c.db, `
		SELECT f.id, s.id AS session_id, f.task_id, f.user_id, f.rating, f.comment,
		    f.prepared_revision, f.created_at, f.updated_at
		FROM session_feedback f
		JOIN session_record s ON s.history_id = f.history_id
		WHERE s.id = $1 AND s.user_id = $2 AND s.state <> 'RUNTIME_STATE_DELETED'
		  AND (NULLIF($3::text, '') IS NULL OR f.id > NULLIF($3::text, '')::uuid)
		ORDER BY f.id
		LIMIT $4
	`,
		pgx.RowToStructByName[sessionFeedbackRow], sessionID, userID, afterID, int32(limit),
	)
	if err != nil {
		return nil, fmt.Errorf("list Session feedback: %w", err)
	}
	result := make([]*apiv1.Feedback, 0, len(rows))
	for _, row := range rows {
		feedback, err := toSessionFeedback(row)
		if err != nil {
			return nil, err
		}
		result = append(result, feedback)
	}
	return result, nil
}

// DeleteSessionFeedback removes a rating only when userID created it on a
// Session they own. A missing or unowned rating returns ErrNotFound.
func (c *Client) DeleteSessionFeedback(ctx context.Context, id, userID string) error {
	count, err := c.db.Exec(ctx, `
		DELETE FROM session_feedback f
		USING session_record s
		WHERE f.id = $1 AND f.user_id = $2
		  AND s.history_id = f.history_id AND s.user_id = $2
	`, id, userID)
	if err != nil {
		return fmt.Errorf("delete Session feedback %s: %w", id, err)
	}
	if count.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}
