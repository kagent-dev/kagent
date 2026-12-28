package database

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
)

var (
	// ErrShareExists reports a Session that already has its one share.
	ErrShareExists = fmt.Errorf("session is already shared: %w", ErrConflict)
	// ErrShareBusy reports a conversation with a turn in progress, which has
	// no finished point to share yet.
	ErrShareBusy = fmt.Errorf("session has a turn in progress: %w", ErrFailedPrecondition)
	// ErrShareEmpty reports a conversation with nothing to share.
	ErrShareEmpty = fmt.Errorf("session has no finished turn: %w", ErrFailedPrecondition)
	// ErrShareOutOfDate reports a fork checkpoint taken at a different point
	// than the one the share shows.
	ErrShareOutOfDate = fmt.Errorf("share does not show the checkpoint's turn: %w", ErrFailedPrecondition)
)

type sessionShareRow struct {
	ID               uuid.UUID
	SessionID        uuid.UUID
	Data             []byte
	ExpiresAt        *time.Time
	Token            string
	HistoryID        uuid.UUID
	HistorySequence  int64
	SharedAt         time.Time
	ForkCheckpointID *uuid.UUID
	OutOfDate        bool
}

func toSessionShare(row sessionShareRow) (*apiv1.SessionShare, error) {
	share := &apiv1.SessionShare{}
	if err := proto.Unmarshal(row.Data, share); err != nil {
		return nil, fmt.Errorf("decode Session share %s: %w", row.ID, err)
	}
	if share.GetId() != row.ID.String() || share.GetSessionId() != row.SessionID.String() {
		return nil, fmt.Errorf("session share %s payload disagrees with indexed columns", row.ID)
	}
	share.ExpiresAt = optionalTimestamp(row.ExpiresAt)
	share.Token = row.Token
	share.SharedAt = timestamppb.New(row.SharedAt)
	share.AllowFork = row.ForkCheckpointID != nil
	share.OutOfDate = row.OutOfDate
	return share, nil
}

// CreateSessionShare captures the caller's Session as it stands and shares the
// copy. forkCheckpointID, when set, names a READY volume checkpoint of the
// Session that readers fork from; the copy then ends where it does, and it is
// hidden from the owner's checkpoints. ErrShareExists reports a Session that
// is already shared, ErrShareBusy one with a turn in progress.
func (c *Client) CreateSessionShare(ctx context.Context, share *apiv1.SessionShare, token string, tokenHash []byte, userID, forkCheckpointID string) (*apiv1.SessionShare, error) {
	if share == nil {
		return nil, fmt.Errorf("missing Session share")
	}
	id, err := uuid.Parse(share.GetId())
	if err != nil {
		return nil, fmt.Errorf("invalid Session share ID: %w", err)
	}
	sessionID, err := uuid.Parse(share.GetSessionId())
	if err != nil {
		return nil, fmt.Errorf("invalid Session share session ID: %w", err)
	}
	// Only identity and creation time are kept in the payload: the rest of a
	// share is read from its columns.
	value := proto.Clone(share).(*apiv1.SessionShare)
	value.Id, value.SessionId = id.String(), sessionID.String()
	value.CreatedAt = timestamppb.Now()
	var expiresAt *time.Time
	if value.ExpiresAt != nil {
		at := value.GetExpiresAt().AsTime()
		expiresAt = &at
	}
	value.ExpiresAt, value.Token, value.SharedAt, value.AllowFork, value.OutOfDate = nil, "", nil, false, false
	data, err := proto.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("encode Session share: %w", err)
	}
	err = c.withTx(ctx, func(tx pgx.Tx) error {
		session, err := lockOwnedSession(ctx, tx, value.SessionId, userID)
		if err != nil {
			return err
		}
		// An expired share opens nothing, so sharing again replaces it and its
		// link rather than being refused as a second share.
		if err := removeSessionShares(ctx, tx, session.ID, true); err != nil {
			return err
		}
		capture, err := captureShareHistory(ctx, tx, session, userID, forkCheckpointID)
		if err != nil {
			return err
		}
		inserted, err := tx.Exec(ctx, `
			INSERT INTO session_share (id, session_id, token_hash, data, expires_at, token,
			    history_id, history_sequence, shared_at, fork_checkpoint_id)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, now(), $9)
			ON CONFLICT (session_id) DO NOTHING
		`, id, sessionID, tokenHash, data, expiresAt, token, capture.historyID, capture.sequence, capture.checkpointID)
		if err != nil {
			return err
		}
		if inserted.RowsAffected() == 0 {
			return ErrShareExists
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("create Session share: %w", err)
	}
	return c.GetSessionShare(ctx, id.String(), userID)
}

// SessionShareChange is what UpdateSessionShare changes about a share.
type SessionShareChange struct {
	// Refresh captures the conversation again.
	Refresh bool
	// ForkCheckpointID, when not nil, replaces the checkpoint readers fork
	// from; empty makes the share read-only.
	ForkCheckpointID *string
}

// UpdateSessionShare applies change to a share the caller owns, keeping its
// link. A fork checkpoint the share no longer uses is left to cleanup. A fork
// checkpoint must sit where the share's copy ends, or ErrShareOutOfDate is
// returned.
func (c *Client) UpdateSessionShare(ctx context.Context, shareID, userID string, change SessionShareChange) (*apiv1.SessionShare, error) {
	err := c.withTx(ctx, func(tx pgx.Tx) error {
		sessionID, err := queryOne(ctx, tx, `
			SELECT s.session_id::text FROM session_share s
			JOIN session_record i ON i.id = s.session_id
			WHERE s.id = $1 AND i.user_id = $2 AND i.state <> 'RUNTIME_STATE_DELETED'
			  AND (s.expires_at IS NULL OR s.expires_at > now())
		`, pgx.RowTo[string], shareID, userID)
		if err != nil {
			return notFoundOr(err)
		}
		session, err := lockOwnedSession(ctx, tx, sessionID, userID)
		if err != nil {
			return err
		}
		type current struct {
			HistoryID        uuid.UUID
			HistorySequence  int64
			ForkCheckpointID *uuid.UUID
		}
		share, err := queryOne(ctx, tx, `
			SELECT history_id, history_sequence, fork_checkpoint_id FROM session_share WHERE id = $1 FOR UPDATE
		`, pgx.RowToStructByName[current], shareID)
		if err != nil {
			return notFoundOr(err)
		}
		forkCheckpointID := share.ForkCheckpointID
		if change.ForkCheckpointID != nil {
			forkCheckpointID = nil
			if *change.ForkCheckpointID != "" {
				parsed, err := uuid.Parse(*change.ForkCheckpointID)
				if err != nil {
					return fmt.Errorf("invalid fork checkpoint ID: %w", err)
				}
				forkCheckpointID = &parsed
			}
		}
		if share.ForkCheckpointID != nil && (forkCheckpointID == nil || *forkCheckpointID != *share.ForkCheckpointID) {
			if err := discardShareCheckpoint(ctx, tx, *share.ForkCheckpointID, userID); err != nil {
				return err
			}
		}
		if !change.Refresh {
			if forkCheckpointID != nil && change.ForkCheckpointID != nil {
				sequence, err := shareForkCheckpoint(ctx, tx, session, userID, *forkCheckpointID)
				if err != nil {
					return err
				}
				if sequence != share.HistorySequence {
					return ErrShareOutOfDate
				}
			}
			return execSQL(ctx, tx, `UPDATE session_share SET fork_checkpoint_id = $2 WHERE id = $1`, shareID, forkCheckpointID)
		}
		checkpoint := ""
		if forkCheckpointID != nil {
			if change.ForkCheckpointID == nil {
				// The old checkpoint is behind the refreshed copy; the caller names a new one.
				return ErrShareOutOfDate
			}
			checkpoint = forkCheckpointID.String()
		}
		capture, err := captureShareHistory(ctx, tx, session, userID, checkpoint)
		if err != nil {
			return err
		}
		if err := execSQL(ctx, tx, `
			UPDATE session_share SET history_id = $2, history_sequence = $3, shared_at = now(), fork_checkpoint_id = $4
			WHERE id = $1
		`, shareID, capture.historyID, capture.sequence, capture.checkpointID); err != nil {
			return err
		}
		return execSQL(ctx, tx, `DELETE FROM a2a_context WHERE id = $1`, share.HistoryID)
	})
	if err != nil {
		return nil, fmt.Errorf("update Session share %s: %w", shareID, err)
	}
	return c.GetSessionShare(ctx, shareID, userID)
}

// SessionShareHead returns the task of a Session's latest event, the turn a
// checkpoint taken now would save, or ErrShareEmpty when it has none.
func (c *Client) SessionShareHead(ctx context.Context, sessionID, userID string) (string, error) {
	taskID, err := queryOne(ctx, c.db, `
		SELECT e.task_id FROM session_task_event e
		JOIN session_record i ON i.history_id = e.history_id
		WHERE i.id = $1 AND i.user_id = $2 AND i.state <> 'RUNTIME_STATE_DELETED'
		ORDER BY e.sequence DESC LIMIT 1
	`, pgx.RowTo[string], sessionID, userID)
	if errors.Is(err, pgx.ErrNoRows) {
		if _, sessionErr := c.GetSession(ctx, sessionID, userID); sessionErr != nil {
			return "", sessionErr
		}
		return "", ErrShareEmpty
	}
	if err != nil {
		return "", fmt.Errorf("get Session head task: %w", err)
	}
	return taskID, nil
}

type shareCapture struct {
	historyID    uuid.UUID
	sequence     int64
	checkpointID *uuid.UUID
}

// captureShareHistory copies the session's history, as it stands or through
// forkCheckpointID's boundary, into a history of its own. The caller holds the
// session lock, so no turn begins while it reads.
func captureShareHistory(ctx context.Context, tx pgx.Tx, session sessionRow, userID, forkCheckpointID string) (shareCapture, error) {
	capture := shareCapture{historyID: uuid.New()}
	through := int64(-1)
	if forkCheckpointID != "" {
		id, err := uuid.Parse(forkCheckpointID)
		if err != nil {
			return capture, fmt.Errorf("invalid fork checkpoint ID: %w", err)
		}
		if through, err = shareForkCheckpoint(ctx, tx, session, userID, id); err != nil {
			return capture, err
		}
		capture.checkpointID = &id
	} else {
		active, err := queryOne(ctx, tx, `
			SELECT EXISTS (SELECT 1 FROM session_task WHERE history_id = $1 AND state IN ($2, $3))
			    OR EXISTS (SELECT 1 FROM session_task_event WHERE history_id = $1 AND NOT published)
		`, pgx.RowTo[bool], session.HistoryID, string(a2a.TaskStateSubmitted), string(a2a.TaskStateWorking))
		if err != nil {
			return capture, err
		}
		if active {
			return capture, ErrShareBusy
		}
	}
	events, err := queryMany(ctx, tx, `
		SELECT sequence, history_id, task_id, data, created_at, message_id, task_position,
		    NULL::text AS snapshot_atespace, NULL::text AS snapshot_uri, NULL::text AS snapshot_fidelity
		FROM session_task_event
		WHERE history_id = $1 AND ($2::bigint < 0 OR sequence <= $2)
		ORDER BY sequence
	`, pgx.RowToStructByName[sessionTaskEventRow], session.HistoryID, through)
	if err != nil {
		return capture, fmt.Errorf("list Session events: %w", err)
	}
	if len(events) == 0 {
		return capture, ErrShareEmpty
	}
	contextID := uuid.New()
	if err := execSQL(ctx, tx, `INSERT INTO a2a_context (id, context_id) VALUES ($1, $2)`, capture.historyID, contextID); err != nil {
		return capture, fmt.Errorf("insert share history: %w", err)
	}
	capture.sequence = events[len(events)-1].Sequence
	// Reject malformed history rather than share part of it.
	if _, err := replayTaskEvents(events, session.ContextID.String()); err != nil {
		return capture, fmt.Errorf("replay Session events: %w", err)
	}
	return capture, copyTaskHistory(ctx, tx, events, capture.historyID, contextID.String())
}

// shareForkCheckpoint hides a READY volume checkpoint of the session from its
// owner's checkpoints and returns the history position it was taken at.
func shareForkCheckpoint(ctx context.Context, tx pgx.Tx, session sessionRow, userID string, id uuid.UUID) (int64, error) {
	sequence, err := queryOne(ctx, tx, `
		SELECT history_sequence FROM session_checkpoint
		WHERE id = $1 AND source_session_id = $2 AND user_id = $3 AND hidden_at IS NOT NULL
		  AND state = 'READY' AND snapshot_fidelity = 'SNAPSHOT_FIDELITY_VOLUMES'
		FOR UPDATE
	`, pgx.RowTo[int64], id, session.ID, userID)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, fmt.Errorf("fork checkpoint is not available: %w", ErrFailedPrecondition)
	}
	return sequence, err
}

func lockOwnedSession(ctx context.Context, tx pgx.Tx, sessionID, userID string) (sessionRow, error) {
	session, err := lockSession(ctx, tx, sessionID)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && (session.UserID != userID || session.State == apiv1.RuntimeState_RUNTIME_STATE_DELETED.String())) {
		return sessionRow{}, ErrNotFound
	}
	if err != nil {
		return sessionRow{}, fmt.Errorf("lock Session %s: %w", sessionID, err)
	}
	return session, nil
}

// GetSessionShare returns a share the caller owns.
func (c *Client) GetSessionShare(ctx context.Context, shareID, userID string) (*apiv1.SessionShare, error) {
	shares, err := c.ownedSessionShares(ctx, &shareID, nil, userID)
	if err != nil {
		return nil, fmt.Errorf("get Session share %s: %w", shareID, err)
	}
	if len(shares) == 0 {
		return nil, fmt.Errorf("get Session share %s: %w", shareID, ErrNotFound)
	}
	return shares[0], nil
}

// ownedSessionShares reads userID's shares by share or by Session, each with
// whether its conversation has moved past it.
func (c *Client) ownedSessionShares(ctx context.Context, shareID, sessionID *string, userID string) ([]*apiv1.SessionShare, error) {
	rows, err := queryMany(ctx, c.db, `
		SELECT s.id, s.session_id, s.data, s.expires_at, s.token, s.history_id, s.history_sequence, s.shared_at,
		    s.fork_checkpoint_id,
		    EXISTS (SELECT 1 FROM session_task_event e
		        WHERE e.history_id = i.history_id AND e.sequence > s.history_sequence) AS out_of_date
		FROM session_share s JOIN session_record i ON i.id = s.session_id
		WHERE ($1::uuid IS NULL OR s.id = $1) AND ($2::uuid IS NULL OR s.session_id = $2)
		  AND i.user_id = $3 AND i.state <> 'RUNTIME_STATE_DELETED'
		  AND (s.expires_at IS NULL OR s.expires_at > now())
	`, pgx.RowToStructByName[sessionShareRow], shareID, sessionID, userID)
	if err != nil {
		return nil, err
	}
	result := make([]*apiv1.SessionShare, 0, len(rows))
	for _, row := range rows {
		share, err := toSessionShare(row)
		if err != nil {
			return nil, err
		}
		result = append(result, share)
	}
	return result, nil
}

// ResolvedSessionShare is a share found by its link, with what a reader needs
// to use it.
type ResolvedSessionShare struct {
	Share       *apiv1.SessionShare
	OwnerUserID string
	// HistoryID is the copy of the conversation the link reads.
	HistoryID string
	// ForkCheckpointID is the checkpoint a reader forks from, while it is READY.
	ForkCheckpointID string
}

func (c *Client) GetSessionShareByTokenHash(ctx context.Context, tokenHash []byte) (*ResolvedSessionShare, error) {
	type resolved struct {
		sessionShareRow
		OwnerUserID string
	}
	row, err := queryOne(ctx, c.db, `
		SELECT s.id, s.session_id, s.data, s.expires_at, s.token, s.history_id, s.history_sequence, s.shared_at,
		    c.id AS fork_checkpoint_id, false AS out_of_date, i.user_id AS owner_user_id
		FROM session_share s
		JOIN session_record i ON i.id = s.session_id
		LEFT JOIN session_checkpoint c ON c.id = s.fork_checkpoint_id
		    AND c.source_session_id = s.session_id AND c.user_id = i.user_id AND c.state = 'READY'
		WHERE s.token_hash = $1 AND i.state <> 'RUNTIME_STATE_DELETED'
		  AND (s.expires_at IS NULL OR s.expires_at > now())
	`, pgx.RowToStructByName[resolved], tokenHash)
	if err != nil {
		return nil, fmt.Errorf("get Session share by token: %w", notFoundOr(err))
	}
	share, err := toSessionShare(row.sessionShareRow)
	if err != nil {
		return nil, err
	}
	result := &ResolvedSessionShare{Share: share, OwnerUserID: row.OwnerUserID, HistoryID: row.HistoryID.String()}
	if row.ForkCheckpointID != nil {
		result.ForkCheckpointID = row.ForkCheckpointID.String()
	}
	return result, nil
}

// ListSessionShares returns the caller's share of a Session, if it has one.
func (c *Client) ListSessionShares(ctx context.Context, sessionID, userID string) ([]*apiv1.SessionShare, error) {
	shares, err := c.ownedSessionShares(ctx, nil, &sessionID, userID)
	if err != nil {
		return nil, fmt.Errorf("list Session shares: %w", err)
	}
	return shares, nil
}

// DeleteSessionShare removes a share the caller owns with its copy of the
// conversation. Its fork checkpoint is left to cleanup, which removes it once
// no fork starts from it.
func (c *Client) DeleteSessionShare(ctx context.Context, id, userID string) error {
	err := c.withTx(ctx, func(tx pgx.Tx) error {
		type removed struct {
			HistoryID        uuid.UUID
			ForkCheckpointID *uuid.UUID
		}
		row, err := queryOne(ctx, tx, `
			DELETE FROM session_share s
			USING session_record i
			WHERE s.id = $1 AND i.id = s.session_id AND i.user_id = $2
			RETURNING s.history_id, s.fork_checkpoint_id
		`, pgx.RowToStructByName[removed], id, userID)
		if err != nil {
			return notFoundOr(err)
		}
		if err := execSQL(ctx, tx, `DELETE FROM a2a_context WHERE id = $1`, row.HistoryID); err != nil {
			return err
		}
		if row.ForkCheckpointID == nil {
			return nil
		}
		return discardShareCheckpoint(ctx, tx, *row.ForkCheckpointID, userID)
	})
	if err != nil {
		return fmt.Errorf("delete Session share %s: %w", id, err)
	}
	return nil
}

// SessionShareForkCheckpoint returns the checkpoint a live share's holders fork
// from now, empty for a read-only share, or ErrNotFound when the share is
// removed or expired. A fork that failed uses it to say why.
func (c *Client) SessionShareForkCheckpoint(ctx context.Context, shareID string) (string, error) {
	checkpointID, err := queryOne(ctx, c.db, `
		SELECT COALESCE(s.fork_checkpoint_id::text, '') FROM session_share s
		JOIN session_record i ON i.id = s.session_id
		WHERE s.id = $1 AND i.state <> 'RUNTIME_STATE_DELETED'
		  AND (s.expires_at IS NULL OR s.expires_at > now())
	`, pgx.RowTo[string], shareID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("get Session share %s fork checkpoint: %w", shareID, err)
	}
	return checkpointID, nil
}

// discardShareCheckpoint leaves a checkpoint taken for a share to cleanup. One
// already gone is not an error.
func discardShareCheckpoint(ctx context.Context, tx pgx.Tx, id uuid.UUID, userID string) error {
	if _, err := markCheckpointDeleting(ctx, tx, id.String(), userID); err != nil && !errors.Is(err, ErrNotFound) {
		return err
	}
	return nil
}

// deleteSessionShares removes every share of a Session with it.
func deleteSessionShares(ctx context.Context, tx pgx.Tx, sessionID uuid.UUID) error {
	return removeSessionShares(ctx, tx, sessionID, false)
}

// removeSessionShares removes a Session's shares with their copies and leaves
// their fork checkpoints for cleanup. With expiredOnly it removes only
// shares that have expired.
func removeSessionShares(ctx context.Context, tx pgx.Tx, sessionID uuid.UUID, expiredOnly bool) error {
	type removed struct {
		HistoryID        uuid.UUID
		ForkCheckpointID *uuid.UUID
		UserID           string
	}
	rows, err := queryMany(ctx, tx, `
		DELETE FROM session_share s USING session_record i
		WHERE s.session_id = $1 AND i.id = s.session_id
		  AND (NOT $2::boolean OR s.expires_at <= now())
		RETURNING s.history_id, s.fork_checkpoint_id, i.user_id
	`, pgx.RowToStructByName[removed], sessionID, expiredOnly)
	if err != nil {
		return err
	}
	for _, row := range rows {
		if err := execSQL(ctx, tx, `DELETE FROM a2a_context WHERE id = $1`, row.HistoryID); err != nil {
			return err
		}
		if row.ForkCheckpointID == nil {
			continue
		}
		if err := discardShareCheckpoint(ctx, tx, *row.ForkCheckpointID, row.UserID); err != nil {
			return err
		}
	}
	return nil
}
