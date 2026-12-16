package database

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/types/known/timestamppb"

	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
)

// SessionUpgrade is an admitted move of a Session to another revision of its
// Agent. TargetRevision is empty exactly when the Session already runs the
// Agent's latest successful revision, in which case no operation was started.
type SessionUpgrade struct {
	SessionOperation
	TargetRevision string
}

// sameHarness reports whether an Actor's durable state can move between two
// revisions. A revision recorded before harness types were stored has none, and
// its Session may run for as long as its user keeps it, so an unknown type is
// accepted: the Harness API already forbids changing the type in place, and the
// upgraded runtime must still start on the Actor's volumes before the upgrade
// commits.
func sameHarness(source, target string) bool {
	return source == "" || target == "" || source == target
}

// BeginSessionUpgrade admits or joins an upgrade under the session lock and pins
// the target revision until the upgrade commits or aborts. The target is the
// Agent's latest successful revision when the upgrade is admitted; a repeated
// call joins the admitted upgrade and keeps its target.
//
// ErrFailedPrecondition means the upgrade cannot start until the caller changes
// something: the Agent has no usable revision, its latest revision runs on
// another harness, or a turn is running or waiting for input. ErrConflict means other lifecycle work owns the Session. Callers
// authorize access.
func (c *Client) BeginSessionUpgrade(ctx context.Context, sessionID string) (*SessionUpgrade, error) {
	var upgrade *SessionUpgrade
	err := c.withTx(ctx, func(tx pgx.Tx) error {
		row, err := lockSession(ctx, tx, sessionID)
		if err != nil {
			return notFoundOr(err)
		}
		if row.State == apiv1.RuntimeState_RUNTIME_STATE_DELETED.String() {
			return ErrNotFound
		}
		if row.Operation == apiv1.RuntimeOperation_RUNTIME_OPERATION_UPGRADE.String() {
			pinned, err := sessionUpgradeTarget(ctx, tx, row.ID)
			if err != nil {
				return err
			}
			upgrade, err = toSessionUpgrade(row, pinned)
			return err
		}
		session, err := toSession(row)
		if err != nil {
			return err
		}
		if !LifecycleIdle(session) {
			return fmt.Errorf("session lifecycle operation in progress: %w", ErrConflict)
		}
		target, err := getLatestSuccessfulRevisionForUpdate(ctx, tx, c.localCluster, session.GetAgent())
		if errors.Is(err, ErrNotFound) {
			return fmt.Errorf("agent has no ready revision to upgrade to: %w", ErrFailedPrecondition)
		}
		if err != nil {
			return err
		}
		if target == derefStr(row.PreparedRevision) {
			upgrade, err = toSessionUpgrade(row, "")
			return err
		}
		targetRevision, err := getAvailableRuntimeRevisionForUpdate(ctx, tx, target)
		if err = notFoundOr(err); errors.Is(err, ErrNotFound) || errors.Is(err, ErrObjectDeleting) || errors.Is(err, ErrConflict) {
			return fmt.Errorf("revision %s is not an available Agent revision: %w", target, ErrFailedPrecondition)
		}
		if err != nil {
			return err
		}
		sourceHarness, err := queryOne(ctx, tx, `SELECT harness_type FROM agent_revision WHERE revision = $1`,
			pgx.RowTo[string], derefStr(row.PreparedRevision))
		if err != nil {
			return fmt.Errorf("get prepared revision harness: %w", err)
		}
		if !sameHarness(sourceHarness, targetRevision.HarnessType) {
			return fmt.Errorf("session runs on the %s harness and revision %s uses %s; its state cannot move between harnesses: %w",
				sourceHarness, target, targetRevision.HarnessType, ErrFailedPrecondition)
		}
		if err := admitSessionUpgrade(ctx, tx, row); err != nil {
			return err
		}
		// The upgrade suspends the Actor itself, so an unclaimed idle request is moot.
		if err := clearSessionQuiescence(ctx, tx, row); err != nil {
			return err
		}
		// The operation and its target change in one statement because the schema
		// requires a target exactly while an upgrade is recorded.
		row.Operation, row.OperationID, row.ExecutorID = apiv1.RuntimeOperation_RUNTIME_OPERATION_UPGRADE.String(), new(uuid.New()), nil
		tag, err := tx.Exec(ctx, `
			UPDATE runtime_instance SET operation = 'RUNTIME_OPERATION_UPGRADE', operation_id = $2,
			    executor_id = NULL, executor_expires_at = NULL, target_revision = $3
			WHERE id = $1 AND kind = 'agent'
		`, row.ID, row.OperationID, target)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrConflict
		}
		upgrade, err = toSessionUpgrade(row, target)
		if err != nil {
			return err
		}
		upgrade.Instance.UpdatedAt = timestamppb.Now()
		data, err := marshalSession(upgrade.Instance)
		if err != nil {
			return err
		}
		return execSQL(ctx, tx, `UPDATE session SET data = $2 WHERE id = $1`, row.ID, data)
	})
	if err != nil {
		return nil, fmt.Errorf("begin Session %s upgrade: %w", sessionID, err)
	}
	return upgrade, nil
}

// admitSessionUpgrade requires a conversation with nothing in flight. A turn
// waiting for input or approval holds state in the running process that the new
// revision's process cannot answer, so it blocks the upgrade as well.
func admitSessionUpgrade(ctx context.Context, tx pgx.Tx, row sessionRow) error {
	if err := requireSettledRuntime(ctx, tx, row.HistoryID, ""); err != nil {
		return err
	}
	type blockers struct {
		Checkpointing, Waiting, Active bool
	}
	state, err := queryOne(ctx, tx, `
		SELECT EXISTS (SELECT 1 FROM session_checkpoint WHERE source_session_id = $1 AND state = 'CREATING') AS checkpointing,
		    EXISTS (SELECT 1 FROM session_task WHERE history_id = $2
		        AND state IN ('TASK_STATE_INPUT_REQUIRED', 'TASK_STATE_AUTH_REQUIRED')) AS waiting,
		    EXISTS (SELECT 1 FROM session_task WHERE history_id = $2
		        AND state IN ('TASK_STATE_SUBMITTED', 'TASK_STATE_WORKING')) AS active
	`, pgx.RowToStructByName[blockers], row.ID, row.HistoryID)
	if err != nil {
		return err
	}
	switch {
	case state.Checkpointing:
		return fmt.Errorf("session has a checkpoint in progress: %w", ErrConflict)
	case state.Active:
		return fmt.Errorf("session has a turn in progress: %w", ErrFailedPrecondition)
	case state.Waiting:
		return fmt.Errorf("session has a turn waiting for input or approval; answer or cancel it first: %w", ErrFailedPrecondition)
	}
	return nil
}

// FinishSessionUpgrade commits the upgrade for the claiming executor: the Session
// moves to its target revision and the pin on the previous one is released in the
// same transaction. snapshot is the suspension that followed the upgraded
// runtime's start; it replaces the latest settled task boundary's snapshot so
// checkpoints and crash recovery restore the upgraded state. A stale generation
// or executor returns ErrConflict.
func (c *Client) FinishSessionUpgrade(ctx context.Context, sessionID string, id, executorID uuid.UUID, snapshot SessionTaskSnapshot) (*apiv1.Session, error) {
	if snapshot.URI == "" || snapshot.Atespace == "" || snapshot.Fidelity == "" {
		return nil, fmt.Errorf("finish Session %s upgrade: a runtime snapshot is required", sessionID)
	}
	var result *apiv1.Session
	err := c.withTx(ctx, func(tx pgx.Tx) error {
		row, err := lockIssuedSessionUpgrade(ctx, tx, sessionID, id, executorID)
		if err != nil {
			return err
		}
		target, err := sessionUpgradeTarget(ctx, tx, row.ID)
		if err != nil {
			return err
		}
		row.PreparedRevision, row.ExecutorID = &target, nil
		row.Operation = apiv1.RuntimeOperation_RUNTIME_OPERATION_NONE.String()
		if err := saveRuntimeLifecycle(ctx, tx, row.runtimeInstanceRow, runtimeKindAgent); err != nil {
			return err
		}
		boundary := &SessionQuiescence{}
		if err := latestSettledBoundary(ctx, tx, row, boundary); err != nil {
			return err
		}
		if boundary.TaskID != "" {
			if err := recordQuiescenceSnapshot(ctx, tx, row, boundary, &snapshot); err != nil {
				return err
			}
		}
		result, err = saveSessionAfterUpgrade(ctx, tx, row)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("finish Session %s upgrade: %w", sessionID, err)
	}
	return result, nil
}

// AbortSessionUpgrade ends an upgrade that left the Session on its original
// revision and releases the target pin. A nil executorID releases preparation
// that issued no runtime work; otherwise the claiming executor reports that it
// restored the original runtime. A stale generation or executor returns
// ErrConflict. Uncertain issued work must stay pending instead.
func (c *Client) AbortSessionUpgrade(ctx context.Context, sessionID string, id, executorID uuid.UUID) (*apiv1.Session, error) {
	var result *apiv1.Session
	err := c.withTx(ctx, func(tx pgx.Tx) error {
		row, err := lockIssuedSessionUpgrade(ctx, tx, sessionID, id, executorID)
		if err != nil {
			return err
		}
		if executorID == uuid.Nil {
			// Unissued preparation invalidates its generation, as other operations do.
			row.OperationID = nil
		}
		row.ExecutorID = nil
		row.Operation = apiv1.RuntimeOperation_RUNTIME_OPERATION_NONE.String()
		if err := saveRuntimeLifecycle(ctx, tx, row.runtimeInstanceRow, runtimeKindAgent); err != nil {
			return err
		}
		result, err = saveSessionAfterUpgrade(ctx, tx, row)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("abort Session %s upgrade: %w", sessionID, err)
	}
	return result, nil
}

// lockIssuedSessionUpgrade locks the Session and requires that this generation's
// upgrade is still current and held by executorID. uuid.Nil matches an upgrade
// no attempt has claimed.
func lockIssuedSessionUpgrade(ctx context.Context, tx pgx.Tx, sessionID string, id, executorID uuid.UUID) (sessionRow, error) {
	row, err := lockSession(ctx, tx, sessionID)
	if errors.Is(err, pgx.ErrNoRows) {
		return row, ErrConflict
	}
	if err != nil {
		return row, err
	}
	holder := uuid.Nil
	if row.ExecutorID != nil {
		holder = *row.ExecutorID
	}
	if row.Operation != apiv1.RuntimeOperation_RUNTIME_OPERATION_UPGRADE.String() ||
		id == uuid.Nil || row.OperationID == nil || *row.OperationID != id || holder != executorID {
		return row, fmt.Errorf("upgrade was superseded: %w", ErrConflict)
	}
	return row, nil
}

// saveSessionAfterUpgrade stores the Session payload for lifecycle columns the
// caller already wrote. The Session stays READY either way.
func saveSessionAfterUpgrade(ctx context.Context, tx pgx.Tx, row sessionRow) (*apiv1.Session, error) {
	session, err := toSession(row)
	if err != nil {
		return nil, err
	}
	session.Failure = nil
	session.UpdatedAt = timestamppb.Now()
	data, err := marshalSession(session)
	if err != nil {
		return nil, err
	}
	if err := execSQL(ctx, tx, `UPDATE session SET data = $2 WHERE id = $1`, row.ID, data); err != nil {
		return nil, err
	}
	return session, nil
}

// sessionUpgradeTarget reads the revision pinned by the Session's upgrade.
func sessionUpgradeTarget(ctx context.Context, db dbExecutor, id uuid.UUID) (string, error) {
	target, err := queryOne(ctx, db, `
		SELECT target_revision FROM runtime_instance WHERE id = $1 AND target_revision IS NOT NULL
	`, pgx.RowTo[string], id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", fmt.Errorf("session %s upgrade has no target revision", id)
	}
	return target, err
}

func toSessionUpgrade(row sessionRow, target string) (*SessionUpgrade, error) {
	operation, err := toSessionOperation(row)
	if err != nil {
		return nil, err
	}
	return &SessionUpgrade{SessionOperation: *operation, TargetRevision: target}, nil
}
