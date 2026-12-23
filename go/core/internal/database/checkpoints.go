package database

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
)

var (
	// ErrCheckpointAdvanced requires the caller to select a new terminal task.
	ErrCheckpointAdvanced = fmt.Errorf("conversation advanced beyond the expected task: %w", ErrFailedPrecondition)
	// ErrSnapshotPending permits retrying the same checkpoint request and task.
	ErrSnapshotPending = fmt.Errorf("snapshot for the expected task is not ready: %w", ErrFailedPrecondition)
	// ErrCheckpointDeleted reports a request whose checkpoint its owner deleted.
	// The row can outlive the deletion while a fork starts from it; the request
	// must not answer with it as though it were saved.
	ErrCheckpointDeleted = fmt.Errorf("request_id belongs to a deleted checkpoint: %w", ErrFailedPrecondition)
	// ErrShareRevoked reports a share that no longer lets its reader fork the
	// checkpoint: it was revoked, expired, or lost its fork checkpoint.
	ErrShareRevoked = errors.New("share no longer allows forking this checkpoint")
)

// checkpointStateDeleting is the state column of a checkpoint its owner deleted.
const checkpointStateDeleting = "DELETING"

// sessionFork identifies one fork request. shareID is empty when the fork owner
// also owns the checkpoint.
type sessionFork struct {
	checkpointID, forkOwner, requestID, sessionID, shareID string
}

// ForkSession atomically creates a session and independent history from an owned
// READY checkpoint, replaying only events through its saved boundary. The fork retains the
// source revision and snapshot, with fresh context and task IDs. A repeated owner/requestID returns
// the existing fork for the same checkpoint, or ErrIdempotencyConflict otherwise. The
// boolean reports creation; callers provision the runtime separately. A deleted
// fork returns ErrFailedPrecondition and retains its request identity.
func (c *Client) ForkSession(ctx context.Context, checkpointID, userID, requestID, sessionID string) (*apiv1.Session, bool, error) {
	return c.forkSession(ctx, sessionFork{checkpointID: checkpointID, forkOwner: userID, requestID: requestID, sessionID: sessionID})
}

// ForkSessionFromShare is ForkSession for a reader of a share: forkOwner owns the
// new session, while the checkpoint belongs to the shared session's owner. The
// share is checked in the fork's transaction and must still be unexpired and name
// this checkpoint, or ErrShareRevoked is returned. Request identity is the fork
// owner's, so a retry returns the fork it already made even after revocation.
func (c *Client) ForkSessionFromShare(ctx context.Context, checkpointID, shareID, forkOwner, requestID, sessionID string) (*apiv1.Session, bool, error) {
	if _, err := uuid.Parse(shareID); err != nil {
		return nil, false, fmt.Errorf("invalid Session share ID: %w", err)
	}
	return c.forkSession(ctx, sessionFork{checkpointID: checkpointID, forkOwner: forkOwner, requestID: requestID, sessionID: sessionID, shareID: shareID})
}

// GetSessionForkRequest returns the fork a caller already reserved under
// requestID and the checkpoint it was taken from. A missing request, or one that
// created a session rather than a fork, returns ErrNotFound. Deleted forks are
// returned so callers can refuse to reuse their request.
func (c *Client) GetSessionForkRequest(ctx context.Context, forkOwner, requestID string) (*apiv1.Session, string, error) {
	row, err := readSessionRequest(ctx, c.db, forkOwner, requestID)
	if err != nil {
		return nil, "", fmt.Errorf("get fork request: %w", notFoundOr(err))
	}
	if row.SourceCheckpointID == nil {
		return nil, "", fmt.Errorf("get fork request: %w", ErrNotFound)
	}
	session, err := toSession(row)
	if err != nil {
		return nil, "", err
	}
	return session, row.SourceCheckpointID.String(), nil
}

func (c *Client) forkSession(ctx context.Context, fork sessionFork) (*apiv1.Session, bool, error) {
	checkpointID, userID, requestID, sessionID := fork.checkpointID, fork.forkOwner, fork.requestID, fork.sessionID
	checkpointUUID, err := uuid.Parse(checkpointID)
	if err != nil {
		return nil, false, fmt.Errorf("invalid checkpoint ID: %w", err)
	}

	existing, err := readSessionRequest(ctx, c.db, userID, requestID)
	if err == nil {
		if existing.SourceCheckpointID == nil || *existing.SourceCheckpointID != checkpointUUID {
			return nil, false, ErrIdempotencyConflict
		}
		session, err := toSession(existing)
		if err == nil && session.State == apiv1.RuntimeState_RUNTIME_STATE_DELETED {
			return nil, false, ErrFailedPrecondition
		}
		return session, false, err
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return nil, false, fmt.Errorf("get fork request: %w", err)
	}

	var row sessionRow
	err = c.withTx(ctx, func(tx pgx.Tx) error {
		// A share reader forks the owner's checkpoint; the share row below proves
		// the grant. The checkpoint is locked first, as its deletion locks it
		// before clearing the share.
		checkpoint, err := lockCheckpoint(ctx, tx, checkpointID, fork.shareID != "", userID, new("READY"))
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("lock checkpoint: %w", err)
		}
		if fork.shareID != "" {
			_, err := queryOne(ctx, tx, `
				SELECT s.id FROM session_share s
				JOIN session_record i ON i.id = s.session_id
				WHERE s.id = $1 AND s.fork_checkpoint_id = $2 AND s.session_id = $3 AND i.user_id = $4
				  AND i.state <> 'RUNTIME_STATE_DELETED'
				  AND (s.expires_at IS NULL OR s.expires_at > now())
				FOR SHARE OF s
			`, pgx.RowTo[uuid.UUID], fork.shareID, checkpoint.ID, checkpoint.SourceSessionID, checkpoint.UserID)
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrShareRevoked
			}
			if err != nil {
				return fmt.Errorf("lock Session share: %w", err)
			}
		}
		source, err := toSessionCheckpoint(checkpoint)
		if err != nil {
			return err
		}
		if checkpoint.PreparedRevision == nil {
			return fmt.Errorf("checkpoint %s has no fork source", checkpointID)
		}

		revision, err := getAvailableRuntimeRevisionForUpdate(ctx, tx, *checkpoint.PreparedRevision)
		if err != nil {
			return fmt.Errorf("get checkpoint runtime revision: %w", err)
		}
		sourceContextID, err := queryOne(ctx, tx, `
			SELECT context_id FROM a2a_context WHERE id = $1
		`, pgx.RowTo[uuid.UUID], checkpoint.SourceHistoryID)
		if err != nil {
			return fmt.Errorf("get checkpoint context: %w", err)
		}
		historyID := uuid.New()
		now := timestamppb.Now()
		session := &apiv1.Session{
			Id: sessionID, Creator: userID, ContextId: sessionID,
			Name: source.GetName(),
			Agent: &apiv1.AgentProvenance{
				Ref: &apiv1.ResourceReference{Namespace: revision.Namespace, Name: revision.AgentName},
				Uid: revision.AgentUID,
			},
			PreparedRevision: *checkpoint.PreparedRevision,
			State:            apiv1.RuntimeState_RUNTIME_STATE_CREATING,
			Operation:        apiv1.RuntimeOperation_RUNTIME_OPERATION_CREATE,
			CreatedAt:        now, UpdatedAt: now,
		}
		row, err = insertSessionRecords(ctx, tx, session, requestID, historyID, &checkpoint.ID)
		if err != nil {
			return err
		}

		events, err := readCheckpointEvents(ctx, tx, checkpoint.ID)
		if err != nil {
			return fmt.Errorf("list checkpoint events: %w", err)
		}
		if len(events) == 0 || events[len(events)-1].Sequence != checkpoint.HistorySequence {
			return fmt.Errorf("checkpoint history boundary is missing")
		}
		// The fork owns the retained Tag, not the source's replaceable snapshot.
		boundaryEvent := &events[len(events)-1]
		if boundaryEvent.TaskID != checkpoint.HeadTaskID || boundaryEvent.SnapshotURI == nil {
			return fmt.Errorf("checkpoint runtime boundary is inconsistent")
		}
		boundaryEvent.SnapshotAtespace = &checkpoint.SnapshotAtespace
		boundaryEvent.SnapshotURI = &checkpoint.SnapshotURI
		boundaryEvent.SnapshotFidelity = &checkpoint.SnapshotFidelity
		tasks, err := replayTaskEvents(events, sourceContextID.String())
		if err != nil {
			return fmt.Errorf("replay checkpoint events: %w", err)
		}
		if !slices.ContainsFunc(tasks, func(task sessionTaskRow) bool { return task.ID == checkpoint.HeadTaskID }) {
			return fmt.Errorf("checkpoint has no head task in its events")
		}
		if err := copyTaskHistory(ctx, tx, events, historyID, sessionID); err != nil {
			return err
		}
		return nil
	})
	if errors.Is(err, pgx.ErrNoRows) {
		existing, err = readSessionRequest(ctx, c.db, userID, requestID)
		if err != nil {
			return nil, false, fmt.Errorf("get concurrent fork request: %w", err)
		}
		if existing.SourceCheckpointID == nil || *existing.SourceCheckpointID != checkpointUUID {
			return nil, false, ErrIdempotencyConflict
		}
		session, err := toSession(existing)
		if err == nil && session.State == apiv1.RuntimeState_RUNTIME_STATE_DELETED {
			return nil, false, ErrFailedPrecondition
		}
		return session, false, err
	}
	if err != nil {
		return nil, false, fmt.Errorf("fork Session: %w", err)
	}
	session, err := toSession(row)
	return session, err == nil, err
}

// ReserveSessionCheckpoint captures the terminal task named by HeadTaskId,
// provided it is still the latest boundary. ErrSnapshotPending permits retry;
// ErrCheckpointAdvanced requires a new selection. The session must be READY.
// A repeated owner/requestID returns the same reservation for the same source
// and task, ErrIdempotencyConflict otherwise, or ErrCheckpointDeleted once the
// checkpoint is deleted. A
// CREATING reservation blocks new task writes and lifecycle operations while the caller
// retains the external snapshot.
func (c *Client) ReserveSessionCheckpoint(ctx context.Context, checkpoint *apiv1.Checkpoint, userID, requestID string) (*apiv1.Checkpoint, *SessionTaskSnapshot, error) {
	return c.reserveCheckpoint(ctx, checkpoint, userID, requestID, false)
}

// ReserveShareCheckpoint is ReserveSessionCheckpoint for the state a share's
// readers fork from. The checkpoint is hidden from its owner's checkpoints from
// the start, and is removed by DiscardUnsharedCheckpoints unless a share comes
// to name it.
func (c *Client) ReserveShareCheckpoint(ctx context.Context, checkpoint *apiv1.Checkpoint, userID, requestID string) (*apiv1.Checkpoint, *SessionTaskSnapshot, error) {
	return c.reserveCheckpoint(ctx, checkpoint, userID, requestID, true)
}

func (c *Client) reserveCheckpoint(ctx context.Context, checkpoint *apiv1.Checkpoint, userID, requestID string, hidden bool) (*apiv1.Checkpoint, *SessionTaskSnapshot, error) {
	if checkpoint == nil {
		return nil, nil, fmt.Errorf("missing checkpoint")
	}
	sourceID, err := uuid.Parse(checkpoint.GetSessionId())
	if err != nil {
		return nil, nil, fmt.Errorf("invalid source session ID: %w", err)
	}
	var result *apiv1.Checkpoint
	var snapshot *SessionTaskSnapshot
	err = c.withTx(ctx, func(tx pgx.Tx) error {
		existing, err := readCheckpointRequest(ctx, tx, userID, requestID)
		if err == nil {
			if existing.SourceSessionID != sourceID || existing.HeadTaskID != checkpoint.HeadTaskId {
				return ErrIdempotencyConflict
			}
			if existing.State == checkpointStateDeleting {
				return ErrCheckpointDeleted
			}
			snapshot = checkpointSnapshot(existing)
			result, err = toSessionCheckpoint(existing)
			return err
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("get Session checkpoint by request: %w", err)
		}

		session, err := lockSession(ctx, tx, checkpoint.GetSessionId())
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && (session.UserID != userID || session.State == apiv1.RuntimeState_RUNTIME_STATE_DELETED.String())) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("lock Session %s: %w", checkpoint.GetSessionId(), err)
		}
		// Decoding rejects a corrupt stored session before it becomes a checkpoint source.
		if _, err := toSession(session); err != nil {
			return err
		}
		if session.State != apiv1.RuntimeState_RUNTIME_STATE_READY.String() || session.Operation != apiv1.RuntimeOperation_RUNTIME_OPERATION_NONE.String() {
			return fmt.Errorf("session %s cannot checkpoint in state %s with operation %s: %w", checkpoint.GetSessionId(), session.State, session.Operation, ErrConflict)
		}
		type head struct {
			TaskID   string
			State    string
			Sequence int64
		}
		current, err := queryOne(ctx, tx, `
			SELECT e.task_id, t.state, e.sequence FROM session_task_event e
			JOIN session_task t ON t.history_id = e.history_id AND t.id = e.task_id
			WHERE e.history_id = $1 ORDER BY e.sequence DESC LIMIT 1
		`, pgx.RowToStructByName[head], session.HistoryID)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrFailedPrecondition
		}
		if err != nil {
			return err
		}
		if current.TaskID != checkpoint.HeadTaskId {
			return ErrCheckpointAdvanced
		}
		if !a2a.TaskState(current.State).Terminal() {
			return fmt.Errorf("checkpoint requires a terminal task: %w", ErrFailedPrecondition)
		}
		pending, err := queryOne(ctx, tx, `
            SELECT EXISTS (SELECT 1 FROM session_task WHERE history_id = $1
                AND state NOT IN ('TASK_STATE_COMPLETED', 'TASK_STATE_FAILED', 'TASK_STATE_CANCELED', 'TASK_STATE_REJECTED'))
        `, pgx.RowTo[bool], session.HistoryID)
		if err != nil {
			return err
		}
		if pending {
			return fmt.Errorf("checkpoint requires all tasks to be terminal: %w", ErrFailedPrecondition)
		}
		if err := requireSettledRuntime(ctx, tx, session.HistoryID, ""); err != nil {
			if errors.Is(err, ErrFailedPrecondition) {
				return ErrSnapshotPending
			}
			return err
		}
		if session.PreparedRevision != nil {
			if _, err := getAvailableRuntimeRevisionForUpdate(ctx, tx, *session.PreparedRevision); err != nil {
				return err
			}
		}
		boundary, err := readSessionTask(ctx, tx, session.HistoryID, current.TaskID)
		if err != nil {
			return fmt.Errorf("get latest Session task boundary: %w", err)
		}
		if boundary.SnapshotAtespace == nil || boundary.SnapshotURI == nil ||
			boundary.SnapshotFidelity == nil || boundary.HistorySequence == nil || *boundary.HistorySequence != current.Sequence {
			return ErrSnapshotPending
		}

		value := proto.Clone(checkpoint).(*apiv1.Checkpoint)
		value.HeadTaskId = boundary.ID
		value.HistorySequence = uint64(*boundary.HistorySequence)
		value.State = apiv1.CheckpointState_CHECKPOINT_STATE_CREATING
		value.CreatedAt = timestamppb.Now()
		value.Failure = nil
		value.Name = defaultCheckpointName(sourceID, boundary.ID)
		data, err := proto.Marshal(value)
		if err != nil {
			return fmt.Errorf("encode checkpoint: %w", err)
		}
		row, err := queryOne(ctx, tx, `
			INSERT INTO session_checkpoint (id, source_session_id, user_id, request_id, head_task_id,
			    history_sequence, snapshot_atespace, snapshot_uri, snapshot_fidelity, source_history_id,
			    prepared_revision, data, state, hidden_at) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9,
			    $10, $11, $12, 'CREATING', CASE WHEN $13::boolean THEN now() END)
			ON CONFLICT DO NOTHING
			RETURNING id, source_session_id, user_id, request_id, head_task_id, history_sequence, snapshot_atespace,
			    snapshot_uri, snapshot_fidelity, tag_uid, state, data, source_history_id, prepared_revision
		`,
			pgx.RowToStructByName[sessionCheckpointRow], checkpoint.GetId(),
			checkpoint.GetSessionId(), userID, requestID, boundary.ID, *boundary.HistorySequence,
			*boundary.SnapshotAtespace, *boundary.SnapshotURI, *boundary.SnapshotFidelity, session.HistoryID,
			session.PreparedRevision, data, hidden,
		)
		if errors.Is(err, pgx.ErrNoRows) {
			existing, existingErr := readCheckpointRequest(ctx, tx, userID, requestID)
			if existingErr == nil {
				if existing.SourceSessionID != sourceID {
					return ErrIdempotencyConflict
				}
				snapshot = checkpointSnapshot(existing)
				result, existingErr = toSessionCheckpoint(existing)
				return existingErr
			}
			if errors.Is(existingErr, pgx.ErrNoRows) {
				return fmt.Errorf("session %s has a checkpoint being created: %w", checkpoint.GetSessionId(), ErrConflict)
			}
			return fmt.Errorf("get conflicting Session checkpoint request: %w", existingErr)
		}
		if err != nil {
			return fmt.Errorf("insert Session checkpoint: %w", err)
		}
		snapshot = checkpointSnapshot(row)
		result, err = toSessionCheckpoint(row)
		return err
	})
	if err != nil {
		return nil, nil, fmt.Errorf("reserve Session checkpoint: %w", err)
	}
	return result, snapshot, nil
}

// FinalizeSessionCheckpoint records either a retained tag UID and snapshot URI as
// READY, or a failure as FAILED. An identical terminal retry returns the existing
// checkpoint; a different terminal result returns ErrNotFound. This internal operation
// does not check ownership or create the external snapshot.
func (c *Client) FinalizeSessionCheckpoint(ctx context.Context, id, tagUID, snapshotURI, failure string) (*apiv1.Checkpoint, error) {
	if (tagUID == "") == (failure == "") || (tagUID == "") != (snapshotURI == "") {
		return nil, fmt.Errorf("finalize Session checkpoint requires tag UID and snapshot URI, or failure")
	}
	var result *apiv1.Checkpoint
	err := c.withTx(ctx, func(tx pgx.Tx) error {
		row, err := lockCheckpoint(ctx, tx, id, true, "", nil)
		if err != nil {
			return notFoundOr(err)
		}
		result, err = toSessionCheckpoint(row)
		if err != nil {
			return err
		}
		if row.State != "CREATING" {
			if (row.State == "READY" && row.TagUID == tagUID && row.SnapshotURI == snapshotURI && failure == "") ||
				(row.State == "FAILED" && tagUID == "" && result.GetFailure().GetMessage() == failure) {
				return nil
			}
			return ErrNotFound
		}
		result.State = apiv1.CheckpointState_CHECKPOINT_STATE_READY
		if failure != "" {
			result.State = apiv1.CheckpointState_CHECKPOINT_STATE_FAILED
			result.Failure = &apiv1.Failure{Reason: "SnapshotTagFailed", Message: failure}
		}
		data, err := proto.Marshal(result)
		if err != nil {
			return fmt.Errorf("encode checkpoint: %w", err)
		}
		tag, err := tx.Exec(ctx, `
			UPDATE session_checkpoint
			SET state = CASE WHEN $2::text <> '' THEN 'READY' ELSE 'FAILED' END,
			    tag_uid = $2,
			    snapshot_uri = CASE WHEN $2::text <> '' THEN $3::text ELSE snapshot_uri END,
			    data = $4
			WHERE id = $1
			  AND state = 'CREATING'
		`, row.ID, tagUID, snapshotURI, data)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrNotFound
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("finalize Session checkpoint: %w", err)
	}
	return result, nil
}

// GetSessionCheckpoint returns an owned READY checkpoint. Missing checkpoints, other
// owners, and other lifecycle states return ErrNotFound.
func (c *Client) GetSessionCheckpoint(ctx context.Context, id, userID string) (*apiv1.Checkpoint, error) {
	row, err := readCheckpoint(ctx, c.db, id, userID, new("READY"))
	if err != nil {
		return nil, fmt.Errorf("get Session checkpoint: %w", notFoundOr(err))
	}
	return toSessionCheckpoint(row)
}

// SessionCheckpointForkSource contains an owned checkpoint's retained fork inputs.
type SessionCheckpointForkSource struct {
	Checkpoint *apiv1.Checkpoint
	Agent      *apiv1.ResourceReference
	Snapshot   *SessionTaskSnapshot
	TagUID     string
}

// GetSessionCheckpointForkSource reads an owned READY checkpoint once and resolves
// its target Agent from the retained revision, independently of the source Session.
// Missing checkpoints, other owners, and other lifecycle states return ErrNotFound.
// The caller must authorize access before reading; this does not lock the records.
func (c *Client) GetSessionCheckpointForkSource(ctx context.Context, id, userID string) (*SessionCheckpointForkSource, error) {
	row, err := readCheckpoint(ctx, c.db, id, userID, new("READY"))
	if err != nil {
		return nil, fmt.Errorf("get checkpoint fork source: %w", notFoundOr(err))
	}
	checkpoint, err := toSessionCheckpoint(row)
	if err != nil {
		return nil, err
	}
	if row.PreparedRevision == nil {
		return nil, fmt.Errorf("checkpoint %s has no fork source", id)
	}
	revision, err := c.GetRuntimeRevision(ctx, *row.PreparedRevision)
	if err != nil {
		return nil, fmt.Errorf("get checkpoint Agent revision: %w", err)
	}
	return &SessionCheckpointForkSource{
		Checkpoint: checkpoint,
		Agent:      &apiv1.ResourceReference{Namespace: revision.Namespace, Name: revision.AgentName},
		Snapshot:   checkpointSnapshot(row), TagUID: row.TagUID,
	}, nil
}

// GetSessionForkSnapshot returns the snapshot reference of the checkpoint a fork
// was created from, in any lifecycle state, so a fork still starts after its
// checkpoint is deleted. The fork's own record names the checkpoint, so the
// caller need not own it. A session that is not a fork returns ErrNotFound.
func (c *Client) GetSessionForkSnapshot(ctx context.Context, sessionID string) (*SessionTaskSnapshot, error) {
	row, err := queryOne(ctx, c.db, `
		SELECT c.id, c.source_session_id, c.user_id, c.request_id, c.head_task_id, c.history_sequence,
		    c.snapshot_atespace, c.snapshot_uri, c.snapshot_fidelity, c.tag_uid, c.state, c.data,
		    c.source_history_id, c.prepared_revision
		FROM session a
		JOIN session_checkpoint c ON c.id = a.source_checkpoint_id
		WHERE a.id = $1
	`, pgx.RowToStructByName[sessionCheckpointRow], sessionID)
	if err != nil {
		return nil, fmt.Errorf("get fork snapshot: %w", notFoundOr(err))
	}
	if _, err := toSessionCheckpoint(row); err != nil {
		return nil, err
	}
	return checkpointSnapshot(row), nil
}

// checkpointSnapshot extracts the external snapshot reference without reading or
// validating the external snapshot.
func checkpointSnapshot(row sessionCheckpointRow) *SessionTaskSnapshot {
	return &SessionTaskSnapshot{
		Atespace: row.SnapshotAtespace, URI: row.SnapshotURI, Fidelity: row.SnapshotFidelity,
	}
}

// ListSessionCheckpoints returns an owner's READY checkpoints for the source
// session in ascending ID order after afterID, up to limit. Retained checkpoints remain
// listable after the source session is deleted.
func (c *Client) ListSessionCheckpoints(ctx context.Context, sessionID, userID, afterID string, limit int) ([]*apiv1.Checkpoint, error) {
	rows, err := queryMany(ctx, c.db, `
		SELECT id, source_session_id, user_id, request_id, head_task_id, history_sequence, snapshot_atespace,
		    snapshot_uri, snapshot_fidelity, tag_uid, state, data, source_history_id, prepared_revision
		FROM session_checkpoint
		WHERE source_session_id = $1
		  AND user_id = $2
		  AND state = 'READY'
		  -- One taken for a share is managed with the share.
		  AND hidden_at IS NULL
		  AND (NULLIF($3::text, '') IS NULL OR id > NULLIF($3::text, '')::uuid)
		ORDER BY id
		LIMIT $4
	`,
		pgx.RowToStructByName[sessionCheckpointRow], sessionID, userID, afterID, int32(limit),
	)
	if err != nil {
		return nil, fmt.Errorf("list Session checkpoints: %w", err)
	}
	result := make([]*apiv1.Checkpoint, len(rows))
	for i := range rows {
		checkpoint, err := toSessionCheckpoint(rows[i])
		if err != nil {
			return nil, err
		}
		result[i] = checkpoint
	}
	return result, nil
}

// BeginDeleteSessionCheckpoint marks an owned READY or FAILED checkpoint DELETING and returns
// the snapshot and tag identity for external cleanup. Retrying a DELETING checkpoint is
// allowed. Another lifecycle state, or a missing/unowned checkpoint, returns
// ErrNotFound. A checkpoint a fork still pins is marked too, which hides it and
// stops new forks; its tag and row must stay until SessionCheckpointPinned
// reports false.
func (c *Client) BeginDeleteSessionCheckpoint(ctx context.Context, id, userID string) (*SessionTaskSnapshot, string, error) {
	var snapshot *SessionTaskSnapshot
	var tagUID string
	err := c.withTx(ctx, func(tx pgx.Tx) error {
		row, err := markCheckpointDeleting(ctx, tx, id, userID)
		if err != nil {
			return err
		}
		snapshot, tagUID = checkpointSnapshot(row), row.TagUID
		return nil
	})
	if err != nil {
		return nil, "", fmt.Errorf("begin delete Session checkpoint: %w", err)
	}
	return snapshot, tagUID, nil
}

// markCheckpointDeleting hides an owned checkpoint and leaves its tag and row
// to the caller or to cleanup. A missing checkpoint returns ErrNotFound.
func markCheckpointDeleting(ctx context.Context, tx pgx.Tx, id, userID string) (sessionCheckpointRow, error) {
	row, err := lockCheckpoint(ctx, tx, id, false, userID, nil)
	if err != nil {
		return row, notFoundOr(err)
	}
	checkpoint, err := toSessionCheckpoint(row)
	if err != nil {
		return row, err
	}
	checkpoint.State = apiv1.CheckpointState_CHECKPOINT_STATE_DELETING
	data, err := proto.Marshal(checkpoint)
	if err != nil {
		return row, fmt.Errorf("encode checkpoint: %w", err)
	}
	tag, err := tx.Exec(ctx, `
		UPDATE session_checkpoint
		SET state = 'DELETING', data = $3
		WHERE session_checkpoint.id = $1 AND session_checkpoint.user_id = $2
		  AND session_checkpoint.state IN ('READY', 'FAILED', 'DELETING')
	`, row.ID, userID, data)
	if err != nil {
		return row, err
	}
	if tag.RowsAffected() != 1 {
		return row, ErrNotFound
	}
	return row, nil
}

// DeleteSessionCheckpoint removes an owned DELETING checkpoint after the caller
// cleans up its external tag. No matching row is a successful no-op, and so is a
// checkpoint a fork still pins: its row outlives the fork.
func (c *Client) DeleteSessionCheckpoint(ctx context.Context, id, userID string) error {
	_, err := c.db.Exec(ctx, `
		DELETE FROM session_checkpoint
		WHERE id = $1 AND user_id = $2 AND state = 'DELETING'
		  AND NOT EXISTS (
		      SELECT 1 FROM session i WHERE i.pinned_checkpoint_id = session_checkpoint.id
		  )
	`, id, userID)
	if err != nil {
		return fmt.Errorf("delete Session checkpoint: %w", err)
	}
	return nil
}

// SessionCheckpointPinned reports whether a fork still starts from the
// checkpoint. Only a READY checkpoint gains pins, so false is final for a
// DELETING one. It does not check ownership; callers authorize first.
func (c *Client) SessionCheckpointPinned(ctx context.Context, id string) (bool, error) {
	pinned, err := queryOne(ctx, c.db, `
		SELECT EXISTS (SELECT 1 FROM session i WHERE i.pinned_checkpoint_id = $1)
	`, pgx.RowTo[bool], id)
	if err != nil {
		return false, fmt.Errorf("get checkpoint pin: %w", err)
	}
	return pinned, nil
}

// DeletingSessionCheckpoint is a deleted checkpoint whose external tag and row
// are ready to be removed.
type DeletingSessionCheckpoint struct {
	ID       string
	UserID   string
	Snapshot *SessionTaskSnapshot
	TagUID   string
}

// ListDeletingSessionCheckpoints returns DELETING checkpoints of every owner that
// no fork pins, in ascending ID order after afterID, up to limit. It serves
// background cleanup, not users, and reads without locking: removal is
// idempotent and re-checks the pin.
func (c *Client) ListDeletingSessionCheckpoints(ctx context.Context, afterID string, limit int) ([]DeletingSessionCheckpoint, error) {
	rows, err := queryMany(ctx, c.db, `
		SELECT c.id, c.source_session_id, c.user_id, c.request_id, c.head_task_id, c.history_sequence,
		    c.snapshot_atespace, c.snapshot_uri, c.snapshot_fidelity, c.tag_uid, c.state, c.data,
		    c.source_history_id, c.prepared_revision
		FROM session_checkpoint c
		WHERE c.state = 'DELETING'
		  AND NOT EXISTS (SELECT 1 FROM session i WHERE i.pinned_checkpoint_id = c.id)
		  AND (NULLIF($1::text, '') IS NULL OR c.id > NULLIF($1::text, '')::uuid)
		ORDER BY c.id
		LIMIT $2
	`, pgx.RowToStructByName[sessionCheckpointRow], afterID, int32(limit))
	if err != nil {
		return nil, fmt.Errorf("list deleting Session checkpoints: %w", err)
	}
	result := make([]DeletingSessionCheckpoint, len(rows))
	for i, row := range rows {
		result[i] = DeletingSessionCheckpoint{
			ID: row.ID.String(), UserID: row.UserID, Snapshot: checkpointSnapshot(row), TagUID: row.TagUID,
		}
	}
	return result, nil
}

// AbandonedShareCheckpoint is a checkpoint saved for a share whose saving was
// never finished.
type AbandonedShareCheckpoint struct {
	ID       string
	Atespace string
}

// ListAbandonedShareCheckpoints returns the checkpoints saved for a share that
// are still CREATING after grace, oldest first, up to limit: the controller that
// reserved them stopped before recording how the save ended. Each blocks its
// Session until it is finalized, and no caller holds its request to retry it.
// grace must outlast a save.
func (c *Client) ListAbandonedShareCheckpoints(ctx context.Context, grace time.Duration, limit int) ([]AbandonedShareCheckpoint, error) {
	rows, err := queryMany(ctx, c.db, `
		SELECT c.id::text AS id, c.snapshot_atespace AS atespace FROM session_checkpoint c
		WHERE c.hidden_at < now() - make_interval(secs => $1) AND c.state = 'CREATING'
		ORDER BY c.hidden_at
		LIMIT $2
	`, pgx.RowToStructByName[AbandonedShareCheckpoint], grace.Seconds(), int32(limit))
	if err != nil {
		return nil, fmt.Errorf("list abandoned share checkpoints: %w", err)
	}
	return rows, nil
}

// DiscardUnsharedCheckpoints leaves for cleanup the checkpoints saved for a
// share that no share names, once they are older than grace: a share that
// failed, or a controller that stopped, between saving one and storing the
// share. grace must outlast the making of a share. It returns how many it found.
func (c *Client) DiscardUnsharedCheckpoints(ctx context.Context, grace time.Duration, limit int) (int, error) {
	discarded := 0
	err := c.withTx(ctx, func(tx pgx.Tx) error {
		type unshared struct {
			ID     uuid.UUID
			UserID string
		}
		rows, err := queryMany(ctx, tx, `
			SELECT c.id, c.user_id FROM session_checkpoint c
			WHERE c.hidden_at < now() - make_interval(secs => $1) AND c.state IN ('READY', 'FAILED')
			  AND NOT EXISTS (SELECT 1 FROM session_share s WHERE s.fork_checkpoint_id = c.id)
			ORDER BY c.hidden_at
			LIMIT $2
			FOR UPDATE OF c SKIP LOCKED
		`, pgx.RowToStructByName[unshared], grace.Seconds(), int32(limit))
		if err != nil {
			return err
		}
		for _, row := range rows {
			if _, err := markCheckpointDeleting(ctx, tx, row.ID.String(), row.UserID); err != nil && !errors.Is(err, ErrNotFound) {
				return err
			}
		}
		discarded = len(rows)
		return nil
	})
	if err != nil {
		return 0, fmt.Errorf("discard unshared checkpoints: %w", err)
	}
	return discarded, nil
}

// defaultCheckpointName names a boundary by the conversation it was taken from and the
// turn it sits at, the two things that tell two boundaries apart.
func defaultCheckpointName(sessionID uuid.UUID, headTaskID string) string {
	return fmt.Sprintf("%s-%s", sessionID, headTaskID)
}

// UpdateCheckpointName renames an owned, ready checkpoint, and with it the name its forks
// are given. An empty name restores the generated default rather than leaving the
// checkpoint nameless. Missing, unowned and not-yet-ready checkpoints return ErrNotFound:
// a checkpoint Get and List will not show is not one a caller may rename, or read back
// through the rename's response.
func (c *Client) UpdateCheckpointName(ctx context.Context, id, userID, name string) (*apiv1.Checkpoint, error) {
	var result *apiv1.Checkpoint
	err := c.withTx(ctx, func(tx pgx.Tx) error {
		ready := "READY"
		row, err := lockCheckpoint(ctx, tx, id, false, userID, &ready)
		if err != nil {
			return notFoundOr(err)
		}
		checkpoint, err := toSessionCheckpoint(row)
		if err != nil {
			return err
		}
		if name == "" {
			name = defaultCheckpointName(row.SourceSessionID, row.HeadTaskID)
		}
		checkpoint.Name = name
		data, err := proto.Marshal(checkpoint)
		if err != nil {
			return fmt.Errorf("encode checkpoint: %w", err)
		}
		tag, err := tx.Exec(ctx, `
			UPDATE session_checkpoint
			SET data = $1
			WHERE id = $2 AND user_id = $3
		`, data, row.ID, userID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrNotFound
		}
		result = checkpoint
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("rename checkpoint %s: %w", id, err)
	}
	return result, nil
}

// toSessionCheckpoint decodes a checkpoint and rejects disagreement between its
// payload and indexed identity, history boundary, or lifecycle state.
func toSessionCheckpoint(row sessionCheckpointRow) (*apiv1.Checkpoint, error) {
	checkpoint := &apiv1.Checkpoint{}
	if err := proto.Unmarshal(row.Data, checkpoint); err != nil {
		return nil, fmt.Errorf("decode checkpoint %s: %w", row.ID, err)
	}
	if checkpoint.GetId() != row.ID.String() || checkpoint.GetSessionId() != row.SourceSessionID.String() ||
		checkpoint.GetHeadTaskId() != row.HeadTaskID || checkpoint.GetHistorySequence() != uint64(row.HistorySequence) ||
		strings.TrimPrefix(checkpoint.GetState().String(), "CHECKPOINT_STATE_") != row.State {
		return nil, fmt.Errorf("checkpoint %s payload disagrees with indexed columns", row.ID)
	}
	return checkpoint, nil
}

type sessionCheckpointRow struct {
	ID               uuid.UUID
	SourceSessionID  uuid.UUID
	UserID           string
	RequestID        string
	HeadTaskID       string
	HistorySequence  int64
	SnapshotAtespace string
	SnapshotURI      string
	SnapshotFidelity string
	TagUID           string
	State            string
	Data             []byte
	SourceHistoryID  uuid.UUID
	PreparedRevision *string
}

// lockCheckpoint locks a checkpoint until the caller's transaction ends, optionally
// filtering by state. Ownership is required unless internal finalization explicitly sets
// allUsers; no match returns pgx.ErrNoRows.
func lockCheckpoint(ctx context.Context, db pgx.Tx, id string, allUsers bool, userID string, state *string) (sessionCheckpointRow, error) {
	return queryOne(ctx, db, `
		SELECT id, source_session_id, user_id, request_id, head_task_id, history_sequence, snapshot_atespace,
		    snapshot_uri, snapshot_fidelity, tag_uid, state, data, source_history_id, prepared_revision
		FROM session_checkpoint
		WHERE id = $1
		  -- Only internal finalization explicitly opts out of owner filtering.
		  AND ($2::boolean OR user_id = $3)
		  AND ($4::text IS NULL OR state = $4)
		FOR UPDATE
	`, pgx.RowToStructByName[sessionCheckpointRow], id, allUsers, userID, state)
}

// copyTaskHistory writes events, and the tasks they replay to, into the history
// historyID under fresh identities derived from contextID. Callers validate the
// source events, create the destination history, and hold the transaction.
func copyTaskHistory(ctx context.Context, tx pgx.Tx, events []sessionTaskEventRow, historyID uuid.UUID, contextID string) error {
	events, err := forkTaskEvents(events, contextID)
	if err != nil {
		return fmt.Errorf("assign copied identities: %w", err)
	}
	tasks, err := replayTaskEvents(events, contextID)
	if err != nil {
		return fmt.Errorf("replay copied events: %w", err)
	}
	sequences := make(map[int64]int64, len(events))
	for _, source := range events {
		copied, err := insertTaskEvent(ctx, tx, taskEventWrite{
			HistoryID:        historyID,
			TaskID:           source.TaskID,
			MessageID:        source.MessageID,
			Data:             source.Data,
			SnapshotAtespace: source.SnapshotAtespace,
			SnapshotURI:      source.SnapshotURI,
			SnapshotFidelity: source.SnapshotFidelity,
			TaskPosition:     source.TaskPosition,
			CreatedAt:        &source.CreatedAt,
		})
		if err != nil {
			return fmt.Errorf("copy event %d: %w", source.Sequence, err)
		}
		sequences[source.Sequence] = copied
	}
	for _, task := range tasks {
		task.HistoryID = historyID
		if task.HistorySequence != nil {
			sequence := sequences[*task.HistorySequence]
			task.HistorySequence = &sequence
		}
		if err := insertReplayedTask(ctx, tx, task); err != nil {
			return fmt.Errorf("rebuild copied task %s: %w", task.ID, err)
		}
	}
	return nil
}

// readCheckpointEvents returns the immutable events through a checkpoint's saved history
// boundary in sequence order. Callers authorize access and hold the checkpoint lock when
// forking.
func readCheckpointEvents(ctx context.Context, db dbExecutor, checkpointID uuid.UUID) ([]sessionTaskEventRow, error) {
	return queryMany(ctx, db, `
		SELECT e.sequence, e.history_id, e.task_id, e.data, e.created_at, e.message_id, e.task_position,
		    e.snapshot_atespace, e.snapshot_uri, e.snapshot_fidelity
		FROM session_checkpoint c
		JOIN session_task_event e
		  ON e.history_id = c.source_history_id
		 AND e.sequence <= c.history_sequence
		WHERE c.id = $1
		ORDER BY e.sequence
	`, pgx.RowToStructByName[sessionTaskEventRow], checkpointID)
}

// insertReplayedTask restores a task projection with its original ordering, timestamps,
// and snapshot boundary. Callers provide the destination history and
// transaction after validating the replay.
func insertReplayedTask(ctx context.Context, db dbExecutor, task sessionTaskRow) error {
	return execSQL(ctx, db, `
		INSERT INTO session_task (
		    history_id, id, state, status_timestamp, data, created_at,
		    snapshot_atespace, snapshot_uri,
		    snapshot_fidelity, history_sequence, position
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
	`,
		task.HistoryID, task.ID, task.State, task.StatusTimestamp, task.Data, task.CreatedAt,
		task.SnapshotAtespace, task.SnapshotURI,
		task.SnapshotFidelity, task.HistorySequence, task.Position,
	)
}

// readCheckpoint reads an owned checkpoint, optionally restricted to one lifecycle state.
// Missing or unowned checkpoints return pgx.ErrNoRows; the read does not lock the row.
func readCheckpoint(ctx context.Context, db dbExecutor, id, userID string, state *string) (sessionCheckpointRow, error) {
	return queryOne(ctx, db, `
		SELECT id, source_session_id, user_id, request_id, head_task_id, history_sequence, snapshot_atespace,
		    snapshot_uri, snapshot_fidelity, tag_uid, state, data, source_history_id, prepared_revision
		FROM session_checkpoint
		WHERE id = $1 AND user_id = $2
		  -- Lifecycle work also reads creating and deleting checkpoints.
		  AND ($3::text IS NULL OR state = $3)
	`, pgx.RowToStructByName[sessionCheckpointRow], id, userID, state)
}

// readCheckpointRequest returns a checkpoint reserved by the owner/requestID pair, in
// any lifecycle state, or pgx.ErrNoRows. Callers check its source before accepting a retry.
func readCheckpointRequest(ctx context.Context, db dbExecutor, userID, requestID string) (sessionCheckpointRow, error) {
	return queryOne(ctx, db, `
		SELECT id, source_session_id, user_id, request_id, head_task_id, history_sequence, snapshot_atespace,
		    snapshot_uri, snapshot_fidelity, tag_uid, state, data, source_history_id, prepared_revision
		FROM session_checkpoint
		WHERE user_id = $1 AND request_id = $2
	`, pgx.RowToStructByName[sessionCheckpointRow], userID, requestID)
}
