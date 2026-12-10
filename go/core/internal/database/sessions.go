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

// toSession decodes a session and uses indexed columns for its identity, owner,
// revision, and lifecycle. Malformed payloads or unknown lifecycle values return
// an error.
func toSession(row sessionRow) (*apiv1.Session, error) {
	session := &apiv1.Session{}
	if err := proto.Unmarshal(row.Data, session); err != nil {
		return nil, fmt.Errorf("decode Session %s: %w", row.ID, err)
	}
	state, operation, err := row.lifecycle()
	if err != nil {
		return nil, err
	}
	// Columns own identity, authorization, revision retention and lifecycle.
	// The full protobuf retains the remaining fields, including unknown fields.
	session.State = apiv1.RuntimeState(state)
	session.Operation = apiv1.RuntimeOperation(operation)
	session.Id = row.ID.String()
	session.ContextId = row.ContextID.String()
	session.Creator = row.UserID
	session.PreparedRevision = derefStr(row.PreparedRevision)
	// Derived on user-facing reads only; a stored copy would go stale.
	session.AvailableRevision = ""
	return session, nil
}

// marshalSession encodes a session for durable storage, preserving protobuf fields
// unknown to this binary.
func marshalSession(session *apiv1.Session) ([]byte, error) {
	data, err := proto.Marshal(session)
	if err != nil {
		return nil, fmt.Errorf("encode Session %s: %w", session.GetId(), err)
	}
	return data, nil
}

// sameSessionRequest reports whether two creation requests target the same Agent. Names and other mutable fields do not affect retry identity.
func sameSessionRequest(session, request *apiv1.Session) bool {
	return proto.Equal(session.GetAgent().GetRef(), request.GetAgent().GetRef())
}

// CreateSession atomically reserves a session, its conversation history, and the
// latest successful revision, or returns ErrNotFound if none is available. A repeated
// creator/requestID returns the existing session when the Agent matches, or
// ErrIdempotencyConflict otherwise. A deleted session returns ErrFailedPrecondition
// and keeps its request ID reserved. The boolean reports whether this call created
// the session; runtime provisioning belongs to the caller.
func (c *Client) CreateSession(ctx context.Context, request *apiv1.Session, requestID string) (*apiv1.Session, bool, error) {
	existing, err := readSessionRequest(ctx, c.db, request.GetCreator(), requestID)
	if err == nil {
		session, err := toSession(existing)
		if err == nil && (existing.SourceCheckpointID != nil || !sameSessionRequest(session, request)) {
			return nil, false, ErrIdempotencyConflict
		}
		if err == nil && session.State == apiv1.RuntimeState_RUNTIME_STATE_DELETED {
			return nil, false, ErrFailedPrecondition
		}
		return session, false, err
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return nil, false, fmt.Errorf("get Session request: %w", err)
	}

	var row sessionRow
	err = c.withTx(ctx, func(tx pgx.Tx) error {
		row, err = insertSession(ctx, tx, request, requestID)
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		existing, err = readSessionRequest(ctx, c.db, request.GetCreator(), requestID)
		if err != nil {
			return nil, false, fmt.Errorf("get concurrent Session request: %w", err)
		}
		session, err := toSession(existing)
		if err == nil && (existing.SourceCheckpointID != nil || !sameSessionRequest(session, request)) {
			return nil, false, ErrIdempotencyConflict
		}
		if err == nil && session.State == apiv1.RuntimeState_RUNTIME_STATE_DELETED {
			return nil, false, ErrFailedPrecondition
		}
		return session, false, err
	}
	if err != nil {
		return nil, false, fmt.Errorf("insert Session: %w", err)
	}
	session, err := toSession(row)
	return session, err == nil, err
}

// insertSession reserves a new conversation in CREATING/CREATE and pins the active
// Agent's latest successful revision, locking the definition and revision against cleanup. Callers must supply
// a transaction so the history and session commit together. A missing prepared target
// returns ErrNotFound; a duplicate creator/requestID returns pgx.ErrNoRows for the caller
// to resolve.
func insertSession(ctx context.Context, db pgx.Tx, request *apiv1.Session, requestID string) (sessionRow, error) {
	revision, err := getLatestSuccessfulRevisionForUpdate(ctx, db, request.GetAgent())
	if err != nil {
		return sessionRow{}, err
	}
	return insertPinnedSession(ctx, db, request, requestID, revision)
}

// getLatestSuccessfulRevisionForUpdate locks the active Agent definition so the
// selected revision stays latest until the caller's transaction ends.
func getLatestSuccessfulRevisionForUpdate(ctx context.Context, db pgx.Tx, agent *apiv1.AgentProvenance) (string, error) {
	revision, err := queryOne(ctx, db, `
		SELECT p.latest_successful_revision FROM agent_definition p
		WHERE p.namespace = $1 AND p.agent_name = $2 AND p.retired_at IS NULL
		    AND ($3::text = '' OR p.agent_uid = $3)
		    AND p.latest_successful_revision IS NOT NULL
		FOR UPDATE OF p
	`, pgx.RowTo[string], agent.GetRef().GetNamespace(), agent.GetRef().GetName(), agent.GetUid())
	if err != nil {
		return "", fmt.Errorf("get latest prepared runtime revision: %w", notFoundOr(err))
	}
	return revision, nil
}

// insertPinnedSession reserves the conversation and its revision reference in
// one transaction. Source deletion cannot change these accepted inputs.
func insertPinnedSession(ctx context.Context, db pgx.Tx, request *apiv1.Session, requestID, revisionID string) (sessionRow, error) {
	pinned, err := getAvailableRuntimeRevisionForUpdate(ctx, db, revisionID)
	if err != nil {
		return sessionRow{}, err
	}
	agent := request.GetAgent()
	if agent.GetRef().GetNamespace() != pinned.Namespace || agent.GetRef().GetName() != pinned.AgentName || (agent.GetUid() != "" && agent.GetUid() != pinned.AgentUID) {
		return sessionRow{}, fmt.Errorf("revision does not belong to the requested Agent: %w", ErrConflict)
	}
	now, err := queryOne(ctx, db, `SELECT statement_timestamp()::timestamptz`, pgx.RowTo[time.Time])
	if err != nil {
		return sessionRow{}, err
	}
	session := proto.CloneOf(request)
	session.Agent.Uid = pinned.AgentUID
	session.ContextId = session.Id
	session.PreparedRevision = revisionID
	session.State = apiv1.RuntimeState_RUNTIME_STATE_CREATING
	session.Operation = apiv1.RuntimeOperation_RUNTIME_OPERATION_CREATE
	session.CreatedAt = timestamppb.New(now)
	session.UpdatedAt = timestamppb.New(now)
	return insertSessionRecords(ctx, db, session, requestID, uuid.New(), nil)
}

// GetSessionByID returns a session without filtering by owner, or ErrNotFound if
// absent or deleted. Callers must authorize access; malformed UUIDs return an error.
func (c *Client) GetSessionByID(ctx context.Context, id string) (*apiv1.Session, error) {
	uid, err := uuid.Parse(id)
	if err != nil {
		return nil, fmt.Errorf("invalid Session ID: %w", err)
	}
	row, err := queryOne(ctx, c.db, `
		SELECT i.id, i.user_id, i.prepared_revision, i.state, i.data, i.operation, i.context_id,
		    i.source_checkpoint_id, i.history_id, i.operation_id, i.executor_id,
		    NULLIF(d.latest_successful_revision, i.prepared_revision) AS available_revision
		FROM session_record i
		LEFT JOIN agent_runtime_revision r ON r.revision = i.prepared_revision
		LEFT JOIN agent_definition d ON d.namespace = r.namespace AND d.agent_uid = r.agent_uid AND d.retired_at IS NULL
		WHERE i.id = $1 AND i.state <> 'RUNTIME_STATE_DELETED'
	`, pgx.RowToStructByName[sessionViewRow], uid.String())
	if err != nil {
		return nil, fmt.Errorf("get Session %s: %w", id, notFoundOr(err))
	}
	return toSessionView(row)
}

// GetSessionForRuntime binds a verified Substrate actor UID to the
// session created for it. Deleted sessions and obsolete actors cannot access
// retained task data. Actor identity is private and is never caller metadata.
func (c *Client) GetSessionForRuntime(ctx context.Context, id, actorUID string) (*apiv1.Session, error) {
	row, err := queryOne(ctx, c.db, `
		SELECT id, user_id, prepared_revision, state, data, operation, context_id,
		    source_checkpoint_id, history_id, operation_id, executor_id
		FROM session_record WHERE id = $1 AND actor_uid = $2
		    AND state <> 'RUNTIME_STATE_DELETED'
	`, pgx.RowToStructByName[sessionRow], id, actorUID)
	if err != nil {
		return nil, notFoundOr(err)
	}
	return toSession(row)
}

// GetSession returns a session only when it belongs to userID. Missing sessions
// and sessions owned by another user return ErrNotFound. Tombstones are hidden.
func (c *Client) GetSession(ctx context.Context, id, userID string) (*apiv1.Session, error) {
	row, err := queryOne(ctx, c.db, `
		SELECT i.id, i.user_id, i.prepared_revision, i.state, i.data, i.operation, i.context_id,
		    i.source_checkpoint_id, i.history_id, i.operation_id, i.executor_id,
		    NULLIF(d.latest_successful_revision, i.prepared_revision) AS available_revision
		FROM session_record i
		LEFT JOIN agent_runtime_revision r ON r.revision = i.prepared_revision
		LEFT JOIN agent_definition d ON d.namespace = r.namespace AND d.agent_uid = r.agent_uid AND d.retired_at IS NULL
		WHERE i.id = $1 AND i.user_id = $2 AND i.state <> 'RUNTIME_STATE_DELETED'
	`, pgx.RowToStructByName[sessionViewRow], id, userID)
	if err != nil {
		return nil, fmt.Errorf("get Session %s: %w", id, notFoundOr(err))
	}
	return toSessionView(row)
}

// ListSessions returns up to Limit sessions in ascending ID order after AfterID,
// filtered by optional Agent reference. It restricts results to
// UserID unless AllUsers is set; callers must authorize that broader access.
func (c *Client) ListSessions(ctx context.Context, query SessionQuery) ([]*apiv1.Session, error) {
	agent := query.Agent
	rows, err := queryMany(ctx, c.db, `
		SELECT i.id, i.user_id, i.prepared_revision, i.state, i.data, i.operation,
		    i.context_id, i.source_checkpoint_id, i.history_id, i.operation_id, i.executor_id,
		    NULLIF(d.latest_successful_revision, i.prepared_revision) AS available_revision
		FROM session_record i
		LEFT JOIN agent_runtime_revision r ON r.revision = i.prepared_revision
		LEFT JOIN agent_definition d ON d.namespace = r.namespace AND d.agent_uid = r.agent_uid AND d.retired_at IS NULL
		WHERE i.state <> 'RUNTIME_STATE_DELETED' AND ($1::boolean OR i.user_id = $2)
		  AND (NULLIF($3::text, '') IS NULL OR i.id > NULLIF($3::text, '')::uuid)
		  AND ($4::text = '' OR (r.agent_name = $4 AND r.namespace = $5))
		ORDER BY i.id
		LIMIT $6
	`,
		pgx.RowToStructByName[sessionViewRow], query.AllUsers, query.UserID, query.AfterID,
		agent.GetName(), agent.GetNamespace(), int32(query.Limit),
	)
	if err != nil {
		return nil, fmt.Errorf("list Sessions: %w", err)
	}
	result := make([]*apiv1.Session, 0, len(rows))
	for _, row := range rows {
		session, err := toSessionView(row)
		if err != nil {
			return nil, err
		}
		result = append(result, session)
	}
	return result, nil
}

// UpdateSessionName renames an owned session while preserving concurrent lifecycle
// changes. Missing sessions and sessions owned by another user return ErrNotFound.
func (c *Client) UpdateSessionName(ctx context.Context, id, userID, name string) (*apiv1.Session, error) {
	var result *apiv1.Session
	err := c.withTx(ctx, func(tx pgx.Tx) error {
		row, err := lockSession(ctx, tx, id)
		if err != nil {
			return notFoundOr(err)
		}
		if row.UserID != userID || row.State == apiv1.RuntimeState_RUNTIME_STATE_DELETED.String() {
			return ErrNotFound
		}
		session, err := toSession(row)
		if err != nil {
			return err
		}
		session.Name = name
		session.UpdatedAt = timestamppb.Now()
		data, err := marshalSession(session)
		if err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `
			UPDATE session SET data = $1 WHERE id = $2
		`, data, row.ID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrNotFound
		}
		result = session
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("rename Session %s: %w", id, err)
	}
	return result, nil
}

// SetSessionNameIfEmpty names an owned session only while it has no name and
// reports whether it did. Missing, deleted, and foreign sessions return ErrNotFound.
func (c *Client) SetSessionNameIfEmpty(ctx context.Context, id, userID, name string) (*apiv1.Session, bool, error) {
	var result *apiv1.Session
	applied := false
	err := c.withTx(ctx, func(tx pgx.Tx) error {
		row, err := lockSession(ctx, tx, id)
		if err != nil {
			return notFoundOr(err)
		}
		if row.UserID != userID || row.State == apiv1.RuntimeState_RUNTIME_STATE_DELETED.String() {
			return ErrNotFound
		}
		session, err := toSession(row)
		if err != nil {
			return err
		}
		result = session
		if session.Name != "" {
			return nil
		}
		session.Name = name
		session.UpdatedAt = timestamppb.Now()
		data, err := marshalSession(session)
		if err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `
			UPDATE session SET data = $1 WHERE id = $2
		`, data, row.ID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrNotFound
		}
		applied = true
		return nil
	})
	if err != nil {
		return nil, false, fmt.Errorf("name Session %s: %w", id, err)
	}
	return result, applied, nil
}

// SetSessionRecap stores the latest recap of an owned session. A write covering
// fewer turns than the stored recap is ignored. It leaves UpdatedAt alone so a
// recap never reorders the session list.
func (c *Client) SetSessionRecap(ctx context.Context, id, userID, text string, turnCount int32) (*apiv1.Session, error) {
	var result *apiv1.Session
	err := c.withTx(ctx, func(tx pgx.Tx) error {
		row, err := lockSession(ctx, tx, id)
		if err != nil {
			return notFoundOr(err)
		}
		if row.UserID != userID || row.State == apiv1.RuntimeState_RUNTIME_STATE_DELETED.String() {
			return ErrNotFound
		}
		session, err := toSession(row)
		if err != nil {
			return err
		}
		result = session
		if session.GetRecap().GetTurnCount() > turnCount {
			return nil
		}
		session.Recap = &apiv1.SessionRecap{Text: text, TurnCount: turnCount, GeneratedAt: timestamppb.Now()}
		data, err := marshalSession(session)
		if err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `
			UPDATE session SET data = $1 WHERE id = $2
		`, data, row.ID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrNotFound
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("set recap of Session %s: %w", id, err)
	}
	return result, nil
}

type sessionRow struct {
	runtimeInstanceRow
	Data               []byte
	ContextID          uuid.UUID
	SourceCheckpointID *uuid.UUID
	HistoryID          uuid.UUID
}

// sessionViewRow adds what user-facing reads derive from the Agent's current
// state. Lifecycle writes never read or store it.
type sessionViewRow struct {
	sessionRow
	// AvailableRevision is the Agent's latest successful revision when it differs
	// from the session's. It is nil once the Agent is retired or replaced.
	AvailableRevision *string
}

func toSessionView(row sessionViewRow) (*apiv1.Session, error) {
	session, err := toSession(row.sessionRow)
	if err != nil {
		return nil, err
	}
	session.AvailableRevision = derefStr(row.AvailableRevision)
	return session, nil
}

// lockSession returns a session locked against concurrent updates until the
// caller's transaction ends. It does not filter by owner and returns pgx.ErrNoRows if
// absent. Tombstones are included so lifecycle completion can observe deletion.
func lockSession(ctx context.Context, db pgx.Tx, id string) (sessionRow, error) {
	return queryOne(ctx, db, `
		SELECT id, user_id, prepared_revision, state, data, operation, context_id,
		    source_checkpoint_id, history_id, operation_id, executor_id FROM session_record WHERE id = $1 FOR UPDATE
	`, pgx.RowToStructByName[sessionRow], id)
}

// readSessionRequest looks up a creation request by owner and request ID, returning
// pgx.ErrNoRows if absent. Callers compare the stored request before treating it as an
// idempotent retry.
func readSessionRequest(ctx context.Context, db dbExecutor, userID, requestID string) (sessionRow, error) {
	return queryOne(ctx, db, `
		SELECT id, user_id, prepared_revision, state, data, operation, context_id,
		    source_checkpoint_id, history_id, operation_id, executor_id FROM session_record
		WHERE user_id = $1 AND request_id = $2
	`, pgx.RowToStructByName[sessionRow], userID, requestID)
}

// readSession reads a session without checking ownership or locking it. Missing
// or deleted sessions return pgx.ErrNoRows; callers authorize access.
func readSession(ctx context.Context, db dbExecutor, id string) (sessionRow, error) {
	return queryOne(ctx, db, `
		SELECT id, user_id, prepared_revision, state, data, operation, context_id,
		    source_checkpoint_id, history_id, operation_id, executor_id FROM session_record WHERE id = $1 AND state <> 'RUNTIME_STATE_DELETED'
	`, pgx.RowToStructByName[sessionRow], id)
}

// insertSessionRecords stores a new session and its independent history together.
// Callers supply a transaction and a prepared CREATING/CREATE session; a duplicate
// creator/requestID returns pgx.ErrNoRows so the caller can roll back and resolve it.
func insertSessionRecords(ctx context.Context, db pgx.Tx, session *apiv1.Session, requestID string, historyID uuid.UUID, sourceCheckpointID *uuid.UUID) (sessionRow, error) {
	data, err := marshalSession(session)
	if err != nil {
		return sessionRow{}, err
	}
	if err := execSQL(ctx, db, `
		INSERT INTO a2a_context (id, context_id) VALUES ($1, $2)
	`, historyID, session.ContextId); err != nil {
		return sessionRow{}, fmt.Errorf("insert A2A context: %w", err)
	}
	if _, err := queryOne(ctx, db, `
		INSERT INTO runtime_instance (id, kind, user_id, request_id, prepared_revision, state, operation)
		VALUES ($1, 'agent', $2, $3, $4, 'RUNTIME_STATE_CREATING', 'RUNTIME_OPERATION_CREATE')
		ON CONFLICT (kind, user_id, request_id) DO NOTHING RETURNING id
	`, pgx.RowTo[uuid.UUID], session.Id, session.Creator, requestID, session.PreparedRevision); err != nil {
		return sessionRow{}, err
	}
	if err := execSQL(ctx, db, `
		INSERT INTO session (id, context_id, history_id, source_checkpoint_id, pinned_checkpoint_id, data)
		VALUES ($1, $2, $3, $4, $4, $5)
	`, session.Id, session.ContextId, historyID, sourceCheckpointID, data); err != nil {
		return sessionRow{}, err
	}
	return readSession(ctx, db, session.Id)
}

func releaseAgentRuntimeReferences(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
	if err := execSQL(ctx, tx, `DELETE FROM session_push_registration WHERE history_id = (SELECT history_id FROM session WHERE id = $1)`, id); err != nil {
		return err
	}
	if err := execSQL(ctx, tx, `UPDATE session SET pinned_checkpoint_id = NULL WHERE id = $1`, id); err != nil {
		return err
	}
	return execSQL(ctx, tx, `DELETE FROM session_share WHERE session_id = $1`, id)
}
