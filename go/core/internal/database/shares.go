package database

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
)

// toSessionShare decodes a share, rejects disagreement between its payload and
// indexed identity or session, and takes its expiry and fork checkpoint from
// their columns.
func toSessionShare(row sessionShareRow) (*apiv1.SessionShare, error) {
	share := &apiv1.SessionShare{}
	if err := proto.Unmarshal(row.Data, share); err != nil {
		return nil, fmt.Errorf("decode Session share %s: %w", row.ID, err)
	}
	if share.GetId() != row.ID.String() || share.GetSessionId() != row.SessionID.String() {
		return nil, fmt.Errorf("session share %s payload disagrees with indexed columns", row.ID)
	}
	share.ExpiresAt = optionalTimestamp(row.ExpiresAt)
	share.ForkCheckpointId = ""
	if row.ForkCheckpointID != nil {
		share.ForkCheckpointId = row.ForkCheckpointID.String()
	}
	return share, nil
}

// CreateSessionShare stores a share with the supplied ID, expiry, and token
// hash for a session owned by userID and sets its creation time. A missing or unowned
// session returns ErrNotFound. Callers authorize sharing and generate the token;
// the plaintext token is never stored. Insertion locks the live session so
// concurrent deletion either revokes this share or prevents its creation. IDs are
// canonicalized before serialization; invalid IDs fail before any write.
//
// A fork checkpoint lets readers fork from it. It must be the owner's READY
// volume checkpoint of this session, which the insert itself requires, or
// ErrFailedPrecondition is returned. It is not locked: a checkpoint deleted
// afterward leaves a share that reads as read-only.
func (c *Client) CreateSessionShare(ctx context.Context, share *apiv1.SessionShare, tokenHash []byte, userID string) (*apiv1.SessionShare, error) {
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
	value := proto.Clone(share).(*apiv1.SessionShare)
	value.Id, value.SessionId = id.String(), sessionID.String()
	value.CreatedAt = timestamppb.Now()
	var expiresAt *time.Time
	if value.ExpiresAt != nil {
		at := value.GetExpiresAt().AsTime()
		expiresAt = &at
	}
	value.ExpiresAt = nil
	// The column owns the fork checkpoint, so its deletion is not contradicted
	// by a stored copy.
	var forkCheckpointID *uuid.UUID
	if value.GetForkCheckpointId() != "" {
		parsed, err := uuid.Parse(value.GetForkCheckpointId())
		if err != nil {
			return nil, fmt.Errorf("invalid Session share fork checkpoint ID: %w", err)
		}
		forkCheckpointID = &parsed
	}
	value.ForkCheckpointId = ""
	data, err := proto.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("encode Session share: %w", err)
	}
	row, err := queryOne(ctx, c.db, `
		INSERT INTO session_share (id, session_id, token_hash, data, expires_at, fork_checkpoint_id)
		SELECT $1, id, $3, $4, $6, $7::uuid FROM session_record
		WHERE id = $2 AND user_id = $5 AND state <> 'RUNTIME_STATE_DELETED'
		  AND ($7::uuid IS NULL OR EXISTS (
		      SELECT 1 FROM session_checkpoint c
		      WHERE c.id = $7::uuid AND c.source_session_id = session_record.id AND c.user_id = $5
		        AND c.state = 'READY' AND c.snapshot_fidelity = 'SNAPSHOT_FIDELITY_VOLUMES'
		  ))
		FOR UPDATE
		RETURNING id, session_id, data, expires_at, fork_checkpoint_id
	`,
		pgx.RowToStructByNameLax[sessionShareRow], value.Id,
		value.SessionId,
		tokenHash, data, userID, expiresAt, forkCheckpointID,
	)
	if errors.Is(err, pgx.ErrNoRows) && forkCheckpointID != nil {
		// Either the session or the fork checkpoint did not qualify. Say which: a
		// caller told "not found" would look for a missing session.
		if _, sessionErr := c.GetSession(ctx, value.SessionId, userID); sessionErr == nil {
			return nil, fmt.Errorf("create Session share: fork checkpoint is not available: %w", ErrFailedPrecondition)
		}
	}
	if err != nil {
		return nil, fmt.Errorf("create Session share: %w", notFoundOr(err))
	}
	return toSessionShare(row)
}

// ResolvedSessionShare is a share as its token resolves it.
type ResolvedSessionShare struct {
	Share *apiv1.SessionShare
	// OwnerUserID owns the shared session and its checkpoints.
	OwnerUserID string
	// ForkCheckpoint is the checkpoint the reader may fork from, or nil for a
	// read-only share.
	ForkCheckpoint *apiv1.Checkpoint
}

// GetSessionShareByTokenHash resolves a token digest to its share, the session
// owner's ID and the checkpoint its reader may fork from, or ErrNotFound, which an
// expired share is too. Callers restrict access to reads of the shared session and
// forks of that checkpoint. A fork checkpoint that is no longer the owner's READY
// checkpoint of the shared session resolves as read-only.
func (c *Client) GetSessionShareByTokenHash(ctx context.Context, tokenHash []byte) (*ResolvedSessionShare, error) {
	row, err := queryOne(ctx, c.db, `
		SELECT s.id, s.session_id, s.data, s.expires_at, i.user_id AS owner_user_id,
		    c.id AS fork_checkpoint_id, c.head_task_id AS fork_head_task_id, c.data AS fork_checkpoint_data
		FROM session_share s
		JOIN session_record i ON i.id = s.session_id
		LEFT JOIN session_checkpoint c ON c.id = s.fork_checkpoint_id
		    AND c.source_session_id = s.session_id AND c.user_id = i.user_id AND c.state = 'READY'
		WHERE s.token_hash = $1 AND i.state <> 'RUNTIME_STATE_DELETED'
		  AND (s.expires_at IS NULL OR s.expires_at > now())
	`, pgx.RowToStructByName[resolvedSessionShareRow], tokenHash)
	if err != nil {
		return nil, fmt.Errorf("get Session share by token: %w", notFoundOr(err))
	}
	share, err := toSessionShare(row.sessionShareRow)
	if err != nil {
		return nil, err
	}
	resolved := &ResolvedSessionShare{Share: share, OwnerUserID: row.OwnerUserID}
	if row.ForkCheckpointID == nil {
		return resolved, nil
	}
	checkpoint := &apiv1.Checkpoint{}
	if err := proto.Unmarshal(row.ForkCheckpointData, checkpoint); err != nil {
		return nil, fmt.Errorf("decode checkpoint %s: %w", row.ForkCheckpointID, err)
	}
	if checkpoint.GetId() != row.ForkCheckpointID.String() || checkpoint.GetSessionId() != row.SessionID.String() ||
		checkpoint.GetHeadTaskId() != derefStr(row.ForkHeadTaskID) ||
		checkpoint.GetState() != apiv1.CheckpointState_CHECKPOINT_STATE_READY {
		return nil, fmt.Errorf("checkpoint %s payload disagrees with indexed columns", row.ForkCheckpointID)
	}
	resolved.ForkCheckpoint = checkpoint
	return resolved, nil
}

// ListSessionShares returns shares only for a session owned by userID, in
// ascending ID order after afterID, up to limit. A missing or unowned session yields an
// empty page. A share reports its fork checkpoint only while a reader could fork
// from it.
func (c *Client) ListSessionShares(ctx context.Context, sessionID, userID, afterID string, limit int) ([]*apiv1.SessionShare, error) {
	rows, err := queryMany(ctx, c.db, `
		SELECT s.id, s.session_id, s.data, s.expires_at, c.id AS fork_checkpoint_id FROM session_share s
		JOIN session_record i ON i.id = s.session_id
		LEFT JOIN session_checkpoint c ON c.id = s.fork_checkpoint_id
		    AND c.source_session_id = s.session_id AND c.user_id = i.user_id AND c.state = 'READY'
		WHERE s.session_id = $1 AND i.user_id = $2 AND i.state <> 'RUNTIME_STATE_DELETED'
		  AND (NULLIF($3::text, '') IS NULL OR s.id > NULLIF($3::text, '')::uuid)
		ORDER BY s.id
		LIMIT $4
	`,
		pgx.RowToStructByNameLax[sessionShareRow], sessionID, userID, afterID, int32(limit),
	)
	if err != nil {
		return nil, fmt.Errorf("list Session shares: %w", err)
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

// DeleteSessionShare revokes a share only when its session belongs to userID. A
// missing or unowned share returns ErrNotFound.
func (c *Client) DeleteSessionShare(ctx context.Context, id, userID string) error {
	count, err := c.db.Exec(ctx, `
		DELETE FROM session_share s
		USING session_record i
		WHERE s.id = $1
		  AND i.id = s.session_id AND i.user_id = $2
	`, id, userID)
	if err != nil {
		return fmt.Errorf("delete Session share %s: %w", id, err)
	}
	if count.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

type sessionShareRow struct {
	ID        uuid.UUID
	SessionID uuid.UUID
	Data      []byte
	ExpiresAt *time.Time
	// ForkCheckpointID is nil for a read-only share.
	ForkCheckpointID *uuid.UUID
}

// resolvedSessionShareRow adds what only token resolution joins.
type resolvedSessionShareRow struct {
	sessionShareRow
	OwnerUserID        string
	ForkHeadTaskID     *string
	ForkCheckpointData []byte
}
