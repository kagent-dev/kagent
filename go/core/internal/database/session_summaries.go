package database

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/types/known/timestamppb"

	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
	corea2a "github.com/kagent-dev/kagent/go/core/internal/a2a"
)

// SessionSummaryKind names the summary a session_summary_work row produces.
type SessionSummaryKind string

const (
	SessionSummaryTitle SessionSummaryKind = "title"
	SessionSummaryRecap SessionSummaryKind = "recap"
)

const (
	// sessionSummaryMaxAttempts bounds each job; an exhausted job is deleted and
	// a later trigger queues a new one.
	sessionSummaryMaxAttempts = 10
	// Failed attempts wait sessionSummaryRetryInitialDelay, doubling up to the max.
	sessionSummaryRetryInitialDelay = 5 * time.Second
	sessionSummaryRetryMaxDelay     = 5 * time.Minute
)

// WithSessionSummaries queues a title when a session's first turn settles.
func WithSessionSummaries() ClientOption {
	return func(c *Client) { c.sessionSummaries = true }
}

// SessionSummaryJob is one claimed attempt. ClaimToken fences expired and
// superseded workers; ClaimedAt is when the worker's transcript starts to count.
type SessionSummaryJob struct {
	SessionID  string
	Kind       SessionSummaryKind
	ClaimToken uuid.UUID
	ClaimedAt  time.Time
	// Attempt counts this claim, starting at 1.
	Attempt int
}

// enqueueSessionTitle queues a title for an unnamed session in the caller's
// transaction. Existing work is kept.
func enqueueSessionTitle(ctx context.Context, tx pgx.Tx, row sessionRow) error {
	session, err := toSession(row)
	if err != nil || session.GetName() != "" {
		return err
	}
	return execSQL(ctx, tx, `
		INSERT INTO session_summary_work (session_id, kind) VALUES ($1, 'title')
		ON CONFLICT DO NOTHING
	`, row.ID)
}

// RequestSessionRecap queues a recap when the stored one is stale and reports
// whether recap work is pending. It writes only work state, never the session.
func (c *Client) RequestSessionRecap(ctx context.Context, sessionID string) (bool, error) {
	var pending bool
	err := c.withTx(ctx, func(tx pgx.Tx) error {
		row, err := readSession(ctx, tx, sessionID)
		if err != nil {
			return notFoundOr(err)
		}
		session, err := toSession(row)
		if err != nil {
			return err
		}
		type history struct {
			Settled int64
			Newest  *time.Time
		}
		// Only settled turns count, so a streaming turn never makes the recap stale.
		// Event times come from the DB clock, unlike the runtime's status timestamp.
		stats, err := queryOne(ctx, tx, `
			WITH settled AS (
			    SELECT id FROM session_task WHERE history_id = $1 AND state IN (
			        'TASK_STATE_COMPLETED', 'TASK_STATE_CANCELED', 'TASK_STATE_FAILED',
			        'TASK_STATE_REJECTED', 'TASK_STATE_INPUT_REQUIRED', 'TASK_STATE_AUTH_REQUIRED'))
			SELECT (SELECT COUNT(*) FROM settled) AS settled,
			    (SELECT MAX(e.created_at) FROM session_task_event e JOIN settled s ON s.id = e.task_id
			     WHERE e.history_id = $1 AND e.published) AS newest
		`, pgx.RowToStructByName[history], row.HistoryID)
		if err != nil {
			return err
		}
		if recapStale(session.GetRecap(), stats.Settled, stats.Newest) {
			if err := execSQL(ctx, tx, `
				INSERT INTO session_summary_work (session_id, kind) VALUES ($1, 'recap')
				ON CONFLICT DO NOTHING
			`, row.ID); err != nil {
				return err
			}
		}
		pending, err = queryOne(ctx, tx, `
			SELECT EXISTS (SELECT 1 FROM session_summary_work WHERE session_id = $1 AND kind = 'recap')
		`, pgx.RowTo[bool], row.ID)
		return err
	})
	if err != nil {
		return false, fmt.Errorf("request recap of Session %s: %w", sessionID, err)
	}
	return pending, nil
}

// recapStale reports whether a session with at least two settled turns has one
// settled after its recap, or no recap at all.
func recapStale(recap *apiv1.SessionRecap, settled int64, newest *time.Time) bool {
	if settled < 2 || newest == nil {
		return false
	}
	return recap == nil || recap.GetGeneratedAt().AsTime().Before(*newest)
}

// HasPendingSessionSummary includes future retries and leases awaiting recovery.
func (c *Client) HasPendingSessionSummary(ctx context.Context) (bool, error) {
	return queryOne(ctx, c.db, `
		SELECT EXISTS (
		    SELECT 1 FROM session_summary_work w JOIN session_record s ON s.id = w.session_id
		    WHERE s.state <> 'RUNTIME_STATE_DELETED'
		)
	`, pgx.RowTo[bool])
}

// ClaimDueSessionSummary claims one due or abandoned job, charging an attempt.
// It first deletes abandoned final attempts and work of deleted sessions.
func (c *Client) ClaimDueSessionSummary(ctx context.Context, lease time.Duration) (*SessionSummaryJob, error) {
	var job *SessionSummaryJob
	err := c.withTx(ctx, func(tx pgx.Tx) error {
		if err := execSQL(ctx, tx, `
			DELETE FROM session_summary_work WHERE (session_id, kind) IN (
			    SELECT w.session_id, w.kind FROM session_summary_work w
			    JOIN session_record s ON s.id = w.session_id
			    WHERE s.state = 'RUNTIME_STATE_DELETED'
			       OR (w.claim_token IS NOT NULL AND w.attempt_count >= $1 AND w.lease_until <= clock_timestamp())
			    ORDER BY w.session_id, w.kind LIMIT 100 FOR UPDATE OF w SKIP LOCKED)
		`, sessionSummaryMaxAttempts); err != nil {
			return err
		}
		type row struct {
			SessionID uuid.UUID
			Kind      string
		}
		candidate, err := queryOne(ctx, tx, `
			SELECT w.session_id, w.kind FROM session_summary_work w
			JOIN session_record s ON s.id = w.session_id
			WHERE s.state <> 'RUNTIME_STATE_DELETED' AND w.attempt_count < $1
			  AND ((w.claim_token IS NULL AND w.next_attempt_at <= clock_timestamp())
			    OR (w.claim_token IS NOT NULL AND w.lease_until <= clock_timestamp()))
			ORDER BY w.next_attempt_at, w.session_id, w.kind LIMIT 1
			FOR UPDATE OF w SKIP LOCKED
		`, pgx.RowToStructByName[row], sessionSummaryMaxAttempts)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		token := uuid.New()
		type claim struct {
			ClaimedAt    time.Time
			AttemptCount int
		}
		claimed, err := queryOne(ctx, tx, `
			UPDATE session_summary_work SET attempt_count = attempt_count + 1, claim_token = $3,
			    lease_until = clock_timestamp() + $4 * interval '1 second'
			WHERE session_id = $1 AND kind = $2
			RETURNING clock_timestamp() AS claimed_at, attempt_count
		`, pgx.RowToStructByName[claim], candidate.SessionID, candidate.Kind, token, lease.Seconds())
		if err != nil {
			return err
		}
		job = &SessionSummaryJob{SessionID: candidate.SessionID.String(), Kind: SessionSummaryKind(candidate.Kind),
			ClaimToken: token, ClaimedAt: claimed.ClaimedAt, Attempt: claimed.AttemptCount}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("claim session summary: %w", err)
	}
	return job, nil
}

// ListSessionMessages returns the latest limit messages of a session's published
// tasks in timeline order. Agent replies stored as artifacts come back as agent
// messages. Callers authorize access.
func (c *Client) ListSessionMessages(ctx context.Context, sessionID string, limit int) ([]*a2a.Message, error) {
	session, err := readSession(ctx, c.db, sessionID)
	if err != nil {
		return nil, fmt.Errorf("list messages of Session %s: %w", sessionID, notFoundOr(err))
	}
	rows, err := queryMany(ctx, c.db, `
		SELECT data FROM (
		    SELECT data, position FROM session_task WHERE history_id = $1
		    ORDER BY position DESC LIMIT $2) t
		ORDER BY position
	`, pgx.RowTo[[]byte], session.HistoryID, int32(limit))
	if err != nil {
		return nil, fmt.Errorf("list messages of Session %s: %w", sessionID, err)
	}
	tasks := make([]*a2a.Task, 0, len(rows))
	for _, data := range rows {
		task, err := unmarshalSessionTask(data)
		if err != nil {
			return nil, err
		}
		tasks = append(tasks, task)
	}
	if err := loadSessionTaskHistories(ctx, c.db, session.HistoryID, tasks, &limit, false); err != nil {
		return nil, err
	}
	var messages []*a2a.Message
	for _, task := range tasks {
		for _, entry := range corea2a.TaskTimeline(task) {
			message := entry.Message
			if artifact := entry.Artifact; artifact != nil {
				message = &a2a.Message{ID: string(artifact.ID), Role: a2a.MessageRoleAgent, Parts: artifact.Parts, TaskID: task.ID}
			}
			messages = append(messages, message)
		}
	}
	return messages[max(0, len(messages)-limit):], nil
}

// FinishSessionSummary stores a job's result and clears its work. A title only
// names an unnamed session, so a person's name wins. A superseded or expired
// claim returns ErrConflict and stores nothing.
func (c *Client) FinishSessionSummary(ctx context.Context, job SessionSummaryJob, text string) error {
	err := c.withTx(ctx, func(tx pgx.Tx) error {
		row, err := lockSession(ctx, tx, job.SessionID)
		if err != nil {
			return notFoundOr(err)
		}
		claimed, err := queryOne(ctx, tx, `
			WITH claimed AS (DELETE FROM session_summary_work
			    WHERE session_id = $1 AND kind = $2 AND claim_token = $3 RETURNING 1)
			SELECT EXISTS (SELECT 1 FROM claimed)
		`, pgx.RowTo[bool], row.ID, string(job.Kind), job.ClaimToken)
		if err != nil {
			return err
		}
		if !claimed {
			return ErrConflict
		}
		if row.State == apiv1.RuntimeState_RUNTIME_STATE_DELETED.String() {
			return nil
		}
		session, err := toSession(row)
		if err != nil {
			return err
		}
		switch job.Kind {
		case SessionSummaryTitle:
			if session.Name != "" {
				return nil
			}
			session.Name = text
			session.UpdatedAt = timestamppb.Now()
		case SessionSummaryRecap:
			// UpdatedAt stays, so a recap never reorders the session list.
			session.Recap = &apiv1.SessionRecap{Text: text, GeneratedAt: timestamppb.New(job.ClaimedAt)}
		default:
			return fmt.Errorf("unknown session summary kind %q", job.Kind)
		}
		data, err := marshalSession(session)
		if err != nil {
			return err
		}
		return execSQL(ctx, tx, `UPDATE session SET data = $1 WHERE id = $2`, data, row.ID)
	})
	if err != nil {
		return fmt.Errorf("finish %s of Session %s: %w", job.Kind, job.SessionID, err)
	}
	return nil
}

// RetrySessionSummary records a failed attempt of a current claim: it backs off,
// or deletes the job once its attempts are spent and reports it retired.
func (c *Client) RetrySessionSummary(ctx context.Context, job SessionSummaryJob) (bool, error) {
	return queryOne(ctx, c.db, `
		WITH retired AS (
		    DELETE FROM session_summary_work
		    WHERE session_id = $1 AND kind = $2 AND claim_token = $3 AND attempt_count >= $4
		    RETURNING 1
		), backoff AS (
		    UPDATE session_summary_work SET claim_token = NULL, lease_until = NULL,
		        next_attempt_at = clock_timestamp() + LEAST($5 * interval '1 second',
		            $6 * interval '1 second' * power(2::double precision, LEAST(attempt_count - 1, 10)))
		    WHERE session_id = $1 AND kind = $2 AND claim_token = $3 AND attempt_count < $4
		)
		SELECT EXISTS (SELECT 1 FROM retired)
	`, pgx.RowTo[bool], job.SessionID, string(job.Kind), job.ClaimToken, sessionSummaryMaxAttempts,
		sessionSummaryRetryMaxDelay.Seconds(), sessionSummaryRetryInitialDelay.Seconds())
}

// ReleaseSessionSummary makes a shutdown-interrupted attempt due again without
// charging it against the retry budget.
func (c *Client) ReleaseSessionSummary(ctx context.Context, job SessionSummaryJob) error {
	return execSQL(ctx, c.db, `
		UPDATE session_summary_work SET attempt_count = attempt_count - 1,
		    next_attempt_at = clock_timestamp(), claim_token = NULL, lease_until = NULL
		WHERE session_id = $1 AND kind = $2 AND claim_token = $3
	`, job.SessionID, string(job.Kind), job.ClaimToken)
}
