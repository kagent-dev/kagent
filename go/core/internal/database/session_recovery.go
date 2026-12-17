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

	apia2a "github.com/kagent-dev/kagent/go/api/a2a"
	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
)

// SessionRuntimeCrashed is the failure reason set once Substrate confirms the
// recorded Actor crashed. Transport failures never set it.
const SessionRuntimeCrashed = "RuntimeCrashed"

// SessionRuntimeLost is the failure reason of a FAILED Session whose recorded
// Actor is missing or was replaced. Nothing can restore it; Delete still works.
const SessionRuntimeLost = "RuntimeLost"

// RuntimeLost reports a Session recorded as having lost its runtime.
func RuntimeLost(session *apiv1.Session) bool {
	return session.State == apiv1.RuntimeState_RUNTIME_STATE_FAILED &&
		session.Operation == apiv1.RuntimeOperation_RUNTIME_OPERATION_NONE &&
		session.GetFailure().GetReason() == SessionRuntimeLost
}

// LifecycleIdle reports a READY Session that no lifecycle operation owns.
func LifecycleIdle(session *apiv1.Session) bool {
	return session.State == apiv1.RuntimeState_RUNTIME_STATE_READY && session.Operation == apiv1.RuntimeOperation_RUNTIME_OPERATION_NONE
}

// CrashRecoveryAdmitted reports an admitted, unfinished crash recovery. Only
// BeginCrashedSessionRecovery starts a REVERT, so the operation alone identifies it.
func CrashRecoveryAdmitted(session *apiv1.Session) bool {
	return session.Operation == apiv1.RuntimeOperation_RUNTIME_OPERATION_REVERT
}

// SessionGeneration is read before crash recovery observes Substrate. OperationID
// is uuid.Nil when none is recorded; every operation replaces it and completion
// keeps it. ActorUID is "" when none is recorded.
type SessionGeneration struct {
	SessionID        string
	OperationID      uuid.UUID
	ActorUID         string
	TemplateAtespace string
	TemplateName     string
}

// GetSessionGeneration returns ErrNotFound for deleted Sessions. Callers authorize
// access. The read takes no lock; admission re-checks it under the Session lock.
func (c *Client) GetSessionGeneration(ctx context.Context, id string) (*SessionGeneration, error) {
	type generationRow struct {
		OperationID           *uuid.UUID
		ActorUID              *string
		ActorTemplateAtespace string
		ActorTemplateName     string
	}
	row, err := queryOne(ctx, c.db, `
		SELECT i.operation_id, i.actor_uid, r.actor_template_atespace, r.actor_template_name
		FROM session_record i JOIN runtime_revision r ON r.revision = i.prepared_revision
		WHERE i.id = $1 AND i.state <> 'RUNTIME_STATE_DELETED'
	`, pgx.RowToStructByName[generationRow], id)
	if err != nil {
		return nil, fmt.Errorf("read Session %s generation: %w", id, notFoundOr(err))
	}
	generation := &SessionGeneration{SessionID: id, TemplateAtespace: row.ActorTemplateAtespace, TemplateName: row.ActorTemplateName}
	if row.OperationID != nil {
		generation.OperationID = *row.OperationID
	}
	if row.ActorUID != nil {
		generation.ActorUID = *row.ActorUID
	}
	return generation, nil
}

// BeginCrashedSessionRecovery admits recovery of a confirmed crash and preserves
// durable results. generation must be read before the crash was observed: a
// concurrent revert keeps the Actor UID and returns to READY, so only a newer
// lifecycle operation shows that the observation is stale.
func (c *Client) BeginCrashedSessionRecovery(ctx context.Context, generation *SessionGeneration, snapshot SessionTaskSnapshot) (*SessionOperation, error) {
	var operation *SessionOperation
	err := c.withTx(ctx, func(tx pgx.Tx) error {
		row, err := lockSession(ctx, tx, generation.SessionID)
		if err != nil {
			return notFoundOr(err)
		}
		session, err := toSession(row)
		if err != nil {
			return err
		}
		if CrashRecoveryAdmitted(session) {
			operation, err = toSessionOperation(row)
			return err
		}
		if session.State != apiv1.RuntimeState_RUNTIME_STATE_READY || session.Operation != apiv1.RuntimeOperation_RUNTIME_OPERATION_NONE {
			return ErrConflict
		}
		current := uuid.Nil
		if row.OperationID != nil {
			current = *row.OperationID
		}
		if current != generation.OperationID {
			return ErrConflict
		}
		// An issued idle suspension does not block recovery. It cannot finish against
		// the crashed Actor and its worker keeps the claim when suspension fails, so
		// waiting would block forever. Settlement below retires the claim; a late
		// finish changes nothing.
		busy, err := queryOne(ctx, tx, `
			SELECT EXISTS (SELECT 1 FROM session_checkpoint WHERE source_session_id = $1 AND state = 'CREATING')
		`, pgx.RowTo[bool], row.ID)
		if err != nil {
			return err
		}
		if busy {
			return ErrConflict
		}
		row.State = apiv1.RuntimeState_RUNTIME_STATE_FAILED.String()
		row.runtimeInstanceRow, err = beginRuntimeOperation(ctx, tx, row.runtimeInstanceRow, runtimeKindAgent, apiv1.RuntimeOperation_RUNTIME_OPERATION_REVERT)
		if err != nil {
			return err
		}
		session.State, session.Operation = apiv1.RuntimeState_RUNTIME_STATE_FAILED, apiv1.RuntimeOperation_RUNTIME_OPERATION_REVERT
		session.Failure = &apiv1.Failure{Reason: SessionRuntimeCrashed, Message: "Runtime crashed; recovery to its last snapshot is pending"}
		session.UpdatedAt = timestamppb.Now()
		row.Data, err = marshalSession(session)
		if err != nil {
			return err
		}
		if err := execSQL(ctx, tx, `UPDATE session SET data = $2, dispatch_id = NULL, dispatch_expires_at = NULL WHERE id = $1`, row.ID, row.Data); err != nil {
			return err
		}
		if err := settleCrashedSessionTasks(ctx, tx, row, snapshot, "The runtime crashed before this turn completed. Send a new message to continue."); err != nil {
			return err
		}
		operation, err = toSessionOperation(row)
		return err
	})
	return operation, err
}

// RecordLostSessionRuntime fails a Session whose recorded Actor is missing or was
// replaced, so later sends and reverts answer from PostgreSQL instead of asking
// Substrate again. operationID is the generation the loss was observed under: the
// last completed operation of a READY Session, or its admitted REVERT. A newer
// generation returns ErrConflict, because the observation may predate it.
//
// Every open task is failed, including waits a snapshot captured: no runtime
// remains to answer them. Saved results are published first.
func (c *Client) RecordLostSessionRuntime(ctx context.Context, sessionID string, operationID uuid.UUID, message string) (*apiv1.Session, error) {
	var session *apiv1.Session
	err := c.withTx(ctx, func(tx pgx.Tx) error {
		row, err := lockSession(ctx, tx, sessionID)
		if err != nil {
			return notFoundOr(err)
		}
		session, err = toSession(row)
		if err != nil {
			return err
		}
		if RuntimeLost(session) {
			return nil
		}
		current := uuid.Nil
		if row.OperationID != nil {
			current = *row.OperationID
		}
		if current != operationID || (!LifecycleIdle(session) && !CrashRecoveryAdmitted(session)) {
			return ErrConflict
		}
		row.State, row.Operation = apiv1.RuntimeState_RUNTIME_STATE_FAILED.String(), apiv1.RuntimeOperation_RUNTIME_OPERATION_NONE.String()
		// A new generation tells an attempt still executing the REVERT that it was
		// superseded, as Delete does.
		row.OperationID, row.ExecutorID = new(uuid.New()), nil
		if err := saveRuntimeLifecycle(ctx, tx, row.runtimeInstanceRow, runtimeKindAgent); err != nil {
			return err
		}
		session.State, session.Operation = apiv1.RuntimeState_RUNTIME_STATE_FAILED, apiv1.RuntimeOperation_RUNTIME_OPERATION_NONE
		session.Failure = &apiv1.Failure{Reason: SessionRuntimeLost, Message: message}
		session.UpdatedAt = timestamppb.Now()
		row.Data, err = marshalSession(session)
		if err != nil {
			return err
		}
		if err := execSQL(ctx, tx, `UPDATE session SET data = $2, dispatch_id = NULL, dispatch_expires_at = NULL WHERE id = $1`, row.ID, row.Data); err != nil {
			return err
		}
		return settleCrashedSessionTasks(ctx, tx, row, SessionTaskSnapshot{}, "The runtime was lost before this turn completed. Start another conversation to continue.")
	})
	if err != nil {
		return nil, fmt.Errorf("record lost Session %s runtime: %w", sessionID, err)
	}
	return session, nil
}

// settleCrashedSessionTasks publishes saved results, keeps waits the snapshot
// captured, and fails the rest of the open work the revert discards.
func settleCrashedSessionTasks(ctx context.Context, tx pgx.Tx, session sessionRow, snapshot SessionTaskSnapshot, reason string) error {
	if err := publishSavedSessionResults(ctx, tx, session); err != nil {
		return err
	}
	type interruptedTask struct {
		ID      string
		Data    []byte
		Version *int64
		Pending [][]byte
	}
	// A wait is captured when an event recording the snapshot follows the task's
	// latest event.
	tasks, err := queryMany(ctx, tx, `
		SELECT t.id, t.data, latest.sequence AS version,
		    ARRAY(SELECT e.data FROM session_task_event e
		      WHERE e.history_id = t.history_id AND e.task_id = t.id AND e.sequence > t.projected_sequence
		        AND e.message_id IS NULL AND e.published ORDER BY e.sequence) AS pending
		FROM session_task t
		LEFT JOIN LATERAL (SELECT MAX(sequence) AS sequence FROM session_task_event e
		    WHERE e.history_id = t.history_id AND e.task_id = t.id) latest ON TRUE
		WHERE t.history_id = $1
		    AND (t.state IN ('TASK_STATE_SUBMITTED', 'TASK_STATE_WORKING')
		      OR (t.state IN ('TASK_STATE_INPUT_REQUIRED', 'TASK_STATE_AUTH_REQUIRED')
		        AND NOT EXISTS (SELECT 1 FROM session_task_event captured
		          WHERE captured.history_id = t.history_id AND $2::text <> ''
		            AND captured.snapshot_uri = $2 AND captured.snapshot_fidelity = $3
		            AND captured.snapshot_atespace = $4
		            AND captured.sequence >= latest.sequence)))
	`, pgx.RowToStructByName[interruptedTask], session.HistoryID, snapshot.URI, snapshot.Fidelity, snapshot.Atespace)
	if err != nil {
		return fmt.Errorf("read interrupted Session tasks: %w", err)
	}
	for _, interrupted := range tasks {
		if interrupted.Version == nil {
			return fmt.Errorf("interrupted Session task %s has no events", interrupted.ID)
		}
		task, err := currentSessionTask(interrupted.Data, interrupted.Pending)
		if err != nil {
			return err
		}
		task.Status = a2a.TaskStatus{State: a2a.TaskStateFailed, Timestamp: new(time.Now().UTC()),
			Message: a2a.NewMessage(a2a.MessageRoleAgent, a2a.NewTextPart(reason))}
		apia2a.SetItemTimestamps(task.Status.Message, *task.Status.Timestamp, *task.Status.Timestamp)
		event := &a2a.TaskStatusUpdateEvent{TaskID: task.ID, ContextID: task.ContextID, Status: task.Status}
		if err := storeSessionTaskEvent(ctx, tx, session, task, event, false); err != nil {
			return err
		}
		version, err := taskVersion(ctx, tx, session.HistoryID, interrupted.ID)
		if err != nil {
			return err
		}
		if err := publishPushBoundary(ctx, tx, session.HistoryID, interrupted.ID, version, task); err != nil {
			return err
		}
	}
	return clearSessionQuiescence(ctx, tx, session)
}

// ResumeRecoveryYields reports whether resume recovery must leave the session's
// Actor alone: the session was deleted, no longer uses actorUID, has a lifecycle
// operation, or has a live send dispatch, which resumes the Actor itself.
func (c *Client) ResumeRecoveryYields(ctx context.Context, sessionID, actorUID string) (bool, error) {
	yields, err := queryOne(ctx, c.db, `
		SELECT state <> 'RUNTIME_STATE_READY' OR operation <> 'RUNTIME_OPERATION_NONE'
		    OR COALESCE(dispatch_expires_at > clock_timestamp(), FALSE)
		FROM session_record WHERE id = $1 AND actor_uid = $2 AND state <> 'RUNTIME_STATE_DELETED'
	`, pgx.RowTo[bool], sessionID, actorUID)
	if errors.Is(err, pgx.ErrNoRows) {
		return true, nil
	}
	return yields, err
}

// ListCrashSweepSessions pages through the Sessions a crashed runtime could
// leave stuck, ordered by ID: a READY Session with open work (an active task, an
// unpublished result, or a held suspension claim), and any Session whose crash
// recovery is admitted but unfinished. Most are healthy; the caller asks
// Substrate. It takes no lock, so admission re-checks every candidate.
func (c *Client) ListCrashSweepSessions(ctx context.Context, afterID string, limit int) ([]string, error) {
	return queryMany(ctx, c.db, `
		SELECT r.id::text FROM runtime_instance r JOIN session s USING (id)
		WHERE r.kind = 'agent' AND ($1::text = '' OR r.id > $1::uuid)
		  AND (r.operation = 'RUNTIME_OPERATION_REVERT'
		    OR (r.state = 'RUNTIME_STATE_READY' AND r.operation = 'RUNTIME_OPERATION_NONE'
		      AND (s.quiescence_executor_id IS NOT NULL
		        OR EXISTS (SELECT 1 FROM session_task t WHERE t.history_id = s.history_id
		            AND t.state NOT IN ('TASK_STATE_COMPLETED', 'TASK_STATE_CANCELED', 'TASK_STATE_FAILED',
		                'TASK_STATE_REJECTED', 'TASK_STATE_INPUT_REQUIRED', 'TASK_STATE_AUTH_REQUIRED'))
		        OR EXISTS (SELECT 1 FROM session_task_event e WHERE e.history_id = s.history_id
		            AND (NOT e.published OR (e.quiescence_pending AND e.quiescence_executor_id IS NOT NULL))))))
		ORDER BY r.id LIMIT $2
	`, pgx.RowTo[string], afterID, limit)
}
