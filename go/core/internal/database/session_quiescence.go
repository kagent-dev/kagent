package database

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
)

// SessionQuiescenceLease is how long a suspension claim lasts before another
// worker may take it over. Workers bound each suspension attempt well within it.
const SessionQuiescenceLease = 2 * time.Minute

// SessionQuiescence grants one worker a lease to suspend an idle session. TaskID
// and Version identify the latest settled task boundary whose snapshot fields
// follow the suspension. Both are empty when the session has no such boundary,
// for example a session that woke without ever receiving a turn.
type SessionQuiescence struct {
	Session           *apiv1.Session
	TaskID            string
	State             a2a.TaskState
	Version           int64
	ExecutorID        uuid.UUID
	ReconcileAttempts int
	// UpgradeTarget is the revision of a pending upgrade with no attempt in
	// flight. Its Actor may be on either the Session's revision or this one.
	UpgradeTarget string
}

// idleSuspendable reports whether idle suspension may act on a READY Session:
// no lifecycle operation owns it, or an upgrade is pending with no attempt in
// flight. An upgrade attempt that died can leave the Actor running, and nothing
// else suspends it until a caller repeats the upgrade.
func idleSuspendable(ctx context.Context, db dbExecutor, session sessionRow) (bool, error) {
	if session.State != apiv1.RuntimeState_RUNTIME_STATE_READY.String() {
		return false, nil
	}
	switch session.Operation {
	case apiv1.RuntimeOperation_RUNTIME_OPERATION_NONE.String():
		return true, nil
	case apiv1.RuntimeOperation_RUNTIME_OPERATION_UPGRADE.String():
		return queryOne(ctx, db, `
			SELECT executor_expires_at IS NULL OR executor_expires_at <= clock_timestamp()
			FROM runtime_instance WHERE id = $1
		`, pgx.RowTo[bool], session.ID)
	default:
		return false, nil
	}
}

// ReportSessionIdle records that the runtime woke without receiving work. It
// returns nil once suspension is durably requested, including when it already
// was. ErrConflict means a lifecycle operation owns the session, except an
// upgrade with no attempt in flight; ErrFailedPrecondition
// means a dispatch, a turn without a saved result, or a checkpoint is still in
// progress. Both are retryable while the runtime stays idle.
//
// The runtime reports idle only after all its work ended, so the report also
// acknowledges results it saved but never settled, for example after SettleTask
// failed or the runtime restarted. Publishing them here is what SettleTask would
// have done; otherwise they block sends and suspension indefinitely.
func (c *Client) ReportSessionIdle(ctx context.Context, sessionID string) error {
	return c.withTx(ctx, func(tx pgx.Tx) error {
		session, err := lockSession(ctx, tx, sessionID)
		if err != nil {
			return notFoundOr(err)
		}
		if session.State == apiv1.RuntimeState_RUNTIME_STATE_DELETED.String() {
			return ErrNotFound
		}
		suspendable, err := idleSuspendable(ctx, tx, session)
		if err != nil {
			return err
		}
		if !suspendable {
			return fmt.Errorf("session lifecycle operation in progress: %w", ErrConflict)
		}
		type admission struct {
			Requested, Busy bool
		}
		state, err := queryOne(ctx, tx, `
			SELECT s.quiescence_requested_at IS NOT NULL
			        OR EXISTS (SELECT 1 FROM session_task_event WHERE history_id = s.history_id
			            AND published AND quiescence_pending) AS requested,
			    COALESCE(s.dispatch_expires_at > clock_timestamp(), FALSE)
			        OR EXISTS (SELECT 1 FROM session_task t WHERE t.history_id = s.history_id
			            AND t.state IN ('TASK_STATE_SUBMITTED', 'TASK_STATE_WORKING')
			            AND NOT EXISTS (SELECT 1 FROM session_task_event e WHERE e.history_id = t.history_id
			                AND e.task_id = t.id AND NOT e.published
			                AND e.expected_version IS NOT NULL AND e.quiescence_pending IS NOT NULL))
			        OR EXISTS (SELECT 1 FROM session_checkpoint WHERE source_session_id = s.id AND state = 'CREATING') AS busy
			FROM session s WHERE s.id = $1
		`, pgx.RowToStructByName[admission], session.ID)
		if err != nil {
			return err
		}
		// An existing request is idempotent. Do not move its timestamp.
		if state.Requested {
			return nil
		}
		if state.Busy {
			return fmt.Errorf("session has unsettled work: %w", ErrFailedPrecondition)
		}
		if err := publishSavedSessionResults(ctx, tx, session); err != nil {
			return err
		}
		return requestSessionQuiescence(ctx, tx, session)
	})
}

// requestSessionQuiescence keeps the earliest request time for a session.
func requestSessionQuiescence(ctx context.Context, tx pgx.Tx, session sessionRow) error {
	return execSQL(ctx, tx, `
		UPDATE session SET quiescence_requested_at = COALESCE(quiescence_requested_at, clock_timestamp())
		WHERE id = $1
	`, session.ID)
}

// HasPendingSessionQuiescence includes ready sessions temporarily blocked by
// dispatch or checkpoint work, and claims whose lease expired. Unexpired claims
// are excluded so workers do not poll while another worker suspends.
// TODO(remove-legacy): see mirrorQuiescenceClaim for the task-event branch;
// removable in release v1.2.x.
func (c *Client) HasPendingSessionQuiescence(ctx context.Context) (bool, error) {
	return queryOne(ctx, c.db, `
		SELECT EXISTS (
			SELECT 1 FROM session_record i JOIN session s ON s.id = i.id
			WHERE s.quiescence_requested_at IS NOT NULL
			  AND (s.quiescence_executor_id IS NULL OR s.quiescence_executor_expires_at <= clock_timestamp())
			  AND i.state = 'RUNTIME_STATE_READY'
		) OR EXISTS (
			SELECT 1 FROM session_task_event e JOIN session_record i ON i.history_id = e.history_id
			WHERE e.published AND e.quiescence_pending = TRUE
			  AND e.quiescence_executor_id IS NULL
			  AND i.state = 'RUNTIME_STATE_READY'
		)
	`, pgx.RowTo[bool])
}

// ClaimSessionQuiescence leases one idle session for suspension. It honors
// session-level requests and legacy task-boundary markers written by older
// controllers, takes over expired leases, and never takes a claim held by an
// older controller. The claim is mirrored onto a pending task boundary so older
// controllers keep admission closed. ErrNotFound means no claimable work.
//
// A Session whose upgrade is pending with no attempt in flight is claimable:
// the suspension leaves the upgrade as it is for the next attempt to continue.
//
// TODO(remove-legacy): see mirrorQuiescenceClaim; removable in release v1.2.x.
func (c *Client) ClaimSessionQuiescence(ctx context.Context) (*SessionQuiescence, error) {
	for {
		var result *SessionQuiescence
		superseded := false
		err := c.withTx(ctx, func(tx pgx.Tx) error {
			sessionID, err := queryOne(ctx, tx, `
				SELECT i.id::text FROM session_record i JOIN session s ON s.id = i.id
				WHERE (
				    s.quiescence_requested_at IS NOT NULL
				    OR EXISTS (SELECT 1 FROM session_task_event e
				        WHERE e.history_id = i.history_id AND e.published
				          AND e.quiescence_pending = TRUE AND e.quiescence_executor_id IS NULL)
				  )
				  AND (s.quiescence_executor_id IS NULL OR s.quiescence_executor_expires_at <= clock_timestamp())
				  AND i.state = 'RUNTIME_STATE_READY'
				  AND (i.operation = 'RUNTIME_OPERATION_NONE' OR (i.operation = 'RUNTIME_OPERATION_UPGRADE'
				      AND EXISTS (SELECT 1 FROM runtime_instance r WHERE r.id = i.id
				          AND (r.executor_expires_at IS NULL OR r.executor_expires_at <= clock_timestamp()))))
				  AND (i.dispatch_expires_at IS NULL OR i.dispatch_expires_at <= clock_timestamp())
				  AND NOT EXISTS (SELECT 1 FROM session_checkpoint WHERE source_session_id = i.id AND state = 'CREATING')
				  AND NOT EXISTS (SELECT 1 FROM session_task_event WHERE history_id = i.history_id AND NOT published)
				  AND NOT EXISTS (SELECT 1 FROM session_task_event e WHERE e.history_id = i.history_id
				      AND e.quiescence_pending AND e.quiescence_executor_id IS NOT NULL
				      AND (s.quiescence_executor_id IS NULL OR e.quiescence_executor_id <> s.quiescence_executor_id))
				ORDER BY COALESCE(s.quiescence_requested_at, '-infinity'::timestamptz), i.id
				LIMIT 1 FOR UPDATE OF i SKIP LOCKED
			`, pgx.RowTo[string])
			if err != nil {
				return notFoundOr(err)
			}
			session, err := readSession(ctx, tx, sessionID)
			if err != nil {
				return err
			}
			suspendable, err := idleSuspendable(ctx, tx, session)
			if err != nil {
				return err
			}
			if !suspendable {
				return ErrNotFound
			}
			type eligibility struct {
				Requested, Leased, Active, Busy, Foreign bool
			}
			state, err := queryOne(ctx, tx, `
				SELECT s.quiescence_requested_at IS NOT NULL
				        OR EXISTS (SELECT 1 FROM session_task_event WHERE history_id = s.history_id
				            AND published AND quiescence_pending AND quiescence_executor_id IS NULL) AS requested,
				    COALESCE(s.quiescence_executor_expires_at > clock_timestamp(), FALSE) AS leased,
				    EXISTS (SELECT 1 FROM session_task WHERE history_id = s.history_id
				        AND state IN ('TASK_STATE_SUBMITTED', 'TASK_STATE_WORKING')) AS active,
				    COALESCE(s.dispatch_expires_at > clock_timestamp(), FALSE)
				        OR EXISTS (SELECT 1 FROM session_task_event WHERE history_id = s.history_id AND NOT published)
				        OR EXISTS (SELECT 1 FROM session_checkpoint WHERE source_session_id = s.id AND state = 'CREATING') AS busy,
				    EXISTS (SELECT 1 FROM session_task_event e WHERE e.history_id = s.history_id
				        AND e.quiescence_pending AND e.quiescence_executor_id IS NOT NULL
				        AND (s.quiescence_executor_id IS NULL OR e.quiescence_executor_id <> s.quiescence_executor_id)) AS foreign
				FROM session s WHERE s.id = $1
			`, pgx.RowToStructByName[eligibility], session.ID)
			if err != nil {
				return err
			}
			if !state.Requested || state.Leased || state.Busy || state.Foreign {
				return ErrNotFound
			}
			if state.Active {
				// The runtime is running a turn, so the request is stale. Clear it,
				// including an expired claim: during a rolling upgrade an older
				// replica can admit a turn it cannot see the claim for, and the
				// claim would otherwise block that turn's saves. The candidate query
				// skips unexpired claims, so no attempt is still in flight.
				superseded = true
				return clearSessionQuiescence(ctx, tx, session)
			}
			value, err := toSession(session)
			if err != nil {
				return err
			}
			work := &SessionQuiescence{Session: value, ExecutorID: uuid.New()}
			if session.Operation == apiv1.RuntimeOperation_RUNTIME_OPERATION_UPGRADE.String() {
				if work.UpgradeTarget, err = sessionUpgradeTarget(ctx, tx, session.ID); err != nil {
					return err
				}
			}
			if err := latestSettledBoundary(ctx, tx, session, work); err != nil {
				return err
			}
			attempts, err := queryOne(ctx, tx, `
				UPDATE session SET quiescence_requested_at = COALESCE(quiescence_requested_at, clock_timestamp()),
				    quiescence_executor_id = $2,
				    quiescence_executor_expires_at = clock_timestamp() + $3 * INTERVAL '1 millisecond',
				    quiescence_reconcile_attempts = CASE
				        WHEN quiescence_executor_id IS NOT NULL THEN quiescence_reconcile_attempts + 1
				        ELSE 0
				    END
				WHERE id = $1
				RETURNING quiescence_reconcile_attempts
			`, pgx.RowTo[int], session.ID, work.ExecutorID, SessionQuiescenceLease.Milliseconds())
			if err != nil {
				return err
			}
			work.ReconcileAttempts = attempts
			if err := mirrorQuiescenceClaim(ctx, tx, session, work); err != nil {
				return err
			}
			result = work
			return nil
		})
		if err == nil && superseded {
			continue
		}
		return result, err
	}
}

// mirrorQuiescenceClaim records the claim where older controllers look for it:
// a pending, claimed task event, which closes their send admission. It reuses
// a pending boundary, or marks the latest settled boundary when none is pending.
// A session without a settled boundary has no event to mark.
//
// TODO(remove-legacy): remove this mirror, the legacy task-event marker claims in
// ClaimSessionQuiescence, and the older-controller claim checks in session
// deletion, send admission, and HasPendingSessionQuiescence; removable in
// release v1.2.x.
func mirrorQuiescenceClaim(ctx context.Context, tx pgx.Tx, session sessionRow, work *SessionQuiescence) error {
	tag, err := tx.Exec(ctx, `
		UPDATE session_task_event SET quiescence_executor_id = $2
		WHERE history_id = $1 AND published AND quiescence_pending
	`, session.HistoryID, work.ExecutorID)
	if err != nil || tag.RowsAffected() != 0 || work.Version == 0 {
		return err
	}
	return execSQL(ctx, tx, `
		UPDATE session_task_event SET quiescence_pending = TRUE, quiescence_executor_id = $2
		WHERE sequence = $1 AND published AND quiescence_pending IS NOT NULL
	`, work.Version, work.ExecutorID)
}

// latestSettledBoundary selects the newest published task boundary, including
// boundaries copied by ForkSession or recorded by RevertSession. Any active or
// unpublished event, or no task at all, leaves work task-free.
func latestSettledBoundary(ctx context.Context, tx pgx.Tx, session sessionRow, work *SessionQuiescence) error {
	type latest struct {
		TaskID    string
		Sequence  int64
		Published bool
		State     string
	}
	row, err := queryOne(ctx, tx, `
		SELECT e.task_id, e.sequence, e.published, t.state
		FROM session_task_event e
		JOIN session_task t ON t.history_id = e.history_id AND t.id = e.task_id
		WHERE e.history_id = $1
		ORDER BY e.sequence DESC LIMIT 1
	`, pgx.RowToStructByName[latest], session.HistoryID)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && (!row.Published || !isSettledTaskState(a2a.TaskState(row.State)))) {
		return nil
	}
	if err != nil {
		return err
	}
	work.TaskID, work.Version, work.State = row.TaskID, row.Sequence, a2a.TaskState(row.State)
	return nil
}

func isSettledTaskState(state a2a.TaskState) bool {
	return state.Terminal() || state == a2a.TaskStateInputRequired || state == a2a.TaskStateAuthRequired
}

// FinishSessionQuiescence records a suspension outcome and releases the claim
// in one transaction. A durable snapshot updates the latest settled task boundary,
// so checkpoints and reverts restore the suspended state. A suspension claimed
// under a pending upgrade records no snapshot, because the runtime that took it
// may not be the Session's revision. A late finish of a
// claim that was taken over or retired is a no-op, and ErrNotFound means the
// session is gone.
func (c *Client) FinishSessionQuiescence(ctx context.Context, work *SessionQuiescence, snapshot *SessionTaskSnapshot) error {
	if work == nil || work.ExecutorID == uuid.Nil {
		return fmt.Errorf("claimed session quiescence is required")
	}
	if work.TaskID != "" && (snapshot == nil || snapshot.URI == "" || snapshot.Atespace == "" || snapshot.Fidelity == "") {
		return fmt.Errorf("task quiescence requires a runtime snapshot")
	}
	return c.withTx(ctx, func(tx pgx.Tx) error {
		session, err := lockSession(ctx, tx, work.Session.Id)
		if err != nil {
			return notFoundOr(err)
		}
		if session.State == apiv1.RuntimeState_RUNTIME_STATE_DELETED.String() {
			return ErrNotFound
		}
		claimed, err := queryOne(ctx, tx, `
			SELECT COALESCE(quiescence_executor_id = $2, FALSE) FROM session WHERE id = $1
		`, pgx.RowTo[bool], session.ID, work.ExecutorID)
		if err != nil {
			return err
		}
		if !claimed {
			// Recovery, deletion, a newer turn, or a takeover retired this claim.
			return nil
		}
		if work.TaskID != "" && work.UpgradeTarget == "" {
			if err := recordQuiescenceSnapshot(ctx, tx, session, work, snapshot); err != nil {
				return err
			}
		}
		return clearSessionQuiescence(ctx, tx, session)
	})
}

// recordQuiescenceSnapshot updates the claimed boundary only while it is still
// the newest event and its task state is unchanged.
func recordQuiescenceSnapshot(ctx context.Context, tx pgx.Tx, session sessionRow, work *SessionQuiescence, snapshot *SessionTaskSnapshot) error {
	latest, err := queryOne(ctx, tx, `
		SELECT MAX(sequence) = $2 FROM session_task_event WHERE history_id = $1
	`, pgx.RowTo[bool], session.HistoryID, work.Version)
	if err != nil || !latest {
		return err
	}
	stored, err := readSessionTask(ctx, tx, session.HistoryID, work.TaskID)
	if err != nil {
		return err
	}
	if stored.State != string(work.State) {
		return nil
	}
	if err := execSQL(ctx, tx, `
		UPDATE session_task SET snapshot_atespace = $3, snapshot_uri = $4,
		    snapshot_fidelity = $5, history_sequence = $6
		WHERE history_id = $1 AND id = $2
	`, session.HistoryID, work.TaskID, snapshot.Atespace, snapshot.URI, snapshot.Fidelity, work.Version); err != nil {
		return err
	}
	return execSQL(ctx, tx, `
		UPDATE session_task_event SET snapshot_atespace = $2, snapshot_uri = $3, snapshot_fidelity = $4
		WHERE sequence = $1
	`, work.Version, snapshot.Atespace, snapshot.URI, snapshot.Fidelity)
}

// RetireSessionQuiescence gives up a claim and clears the pending suspension
// without recording a snapshot, for an Actor that no longer exists or a
// suspension that failed across repeated lease takeovers. A late retire of a
// claim that was taken over or already cleared returns ErrNotFound.
func (c *Client) RetireSessionQuiescence(ctx context.Context, work *SessionQuiescence) error {
	if work == nil || work.ExecutorID == uuid.Nil {
		return fmt.Errorf("claimed session quiescence is required")
	}
	return c.withTx(ctx, func(tx pgx.Tx) error {
		session, err := lockSession(ctx, tx, work.Session.Id)
		if err != nil {
			return notFoundOr(err)
		}
		if session.State == apiv1.RuntimeState_RUNTIME_STATE_DELETED.String() {
			return ErrNotFound
		}
		claimed, err := queryOne(ctx, tx, `
			SELECT COALESCE(quiescence_executor_id = $2, FALSE) FROM session WHERE id = $1
		`, pgx.RowTo[bool], session.ID, work.ExecutorID)
		if err != nil {
			return err
		}
		if !claimed {
			return ErrNotFound
		}
		return clearSessionQuiescence(ctx, tx, session)
	})
}

// clearSessionQuiescence drops the session request, its lease, and legacy
// task-boundary markers. Callers hold the session lock.
func clearSessionQuiescence(ctx context.Context, tx pgx.Tx, session sessionRow) error {
	if err := execSQL(ctx, tx, `
		UPDATE session SET quiescence_requested_at = NULL, quiescence_executor_id = NULL,
		    quiescence_executor_expires_at = NULL, quiescence_reconcile_attempts = 0
		WHERE id = $1
	`, session.ID); err != nil {
		return err
	}
	return execSQL(ctx, tx, `
		UPDATE session_task_event SET quiescence_pending = FALSE WHERE history_id = $1 AND quiescence_pending
	`, session.HistoryID)
}
