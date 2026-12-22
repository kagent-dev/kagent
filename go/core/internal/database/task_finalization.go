package database

import (
	"context"
	"errors"

	a2apb "github.com/a2aproject/a2a-go/v2/a2apb/v1"
	"github.com/a2aproject/a2a-go/v2/a2apb/v1/pbconv"
	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/proto"
)

// SettleSessionTask publishes a saved terminal/waiting task and its history
// atomically after native cleanup. It does not wait for runtime pause or snapshots.
// Retries cannot republish an old state over a later turn. Callers authenticate
// runtime authority; a missing or deleted session returns ErrNotFound.
func (c *Client) SettleSessionTask(ctx context.Context, sessionID, taskID string, version int64) error {
	return c.withTx(ctx, func(tx pgx.Tx) error {
		session, err := lockSession(ctx, tx, sessionID)
		if err != nil {
			return notFoundOr(err)
		}
		if session.State == "RUNTIME_STATE_DELETED" {
			return ErrNotFound
		}
		published, err := settleSessionTask(ctx, tx, session, taskID, version)
		if err != nil || !published {
			return err
		}
		if c.sessionSummaries {
			if err := enqueueSessionTitle(ctx, tx, session); err != nil {
				return err
			}
		}
		// Request post-turn suspension unless a newer turn already superseded
		// this boundary. Retries of an already published boundary request nothing.
		pending, err := queryOne(ctx, tx, `
			SELECT COALESCE(quiescence_pending, FALSE) FROM session_task_event WHERE sequence = $1
		`, pgx.RowTo[bool], version)
		if err != nil || !pending {
			return err
		}
		return requestSessionQuiescence(ctx, tx, session)
	})
}

// publishSavedSessionResults publishes every result the runtime saved whose
// cleanup acknowledgement was lost, so ending or suspending the runtime
// preserves them.
func publishSavedSessionResults(ctx context.Context, tx pgx.Tx, session sessionRow) error {
	type boundary struct {
		TaskID   string
		Sequence int64
	}
	boundaries, err := queryMany(ctx, tx, `
		SELECT task_id, sequence FROM session_task_event
		WHERE history_id = $1 AND NOT published
		    AND expected_version IS NOT NULL AND quiescence_pending IS NOT NULL
		ORDER BY sequence
	`, pgx.RowToStructByName[boundary], session.HistoryID)
	if err != nil {
		return err
	}
	for _, saved := range boundaries {
		if _, err := settleSessionTask(ctx, tx, session, saved.TaskID, saved.Sequence); err != nil {
			return err
		}
	}
	return nil
}

// settleSessionTask publishes one saved boundary under the session lock. Runtime
// acknowledgement (SettleTask or an idle report), confirmed actor deletion, or a
// confirmed crash must establish cleanup first. It reports whether this call published the boundary.
func settleSessionTask(ctx context.Context, tx pgx.Tx, session sessionRow, taskID string, version int64) (bool, error) {
	type boundary struct {
		Data            []byte
		ExpectedVersion int64
		Published       bool
	}
	row, err := queryOne(ctx, tx, `
		SELECT data, expected_version, published FROM session_task_event
		WHERE history_id = $1 AND task_id = $2 AND sequence = $3
		  AND expected_version IS NOT NULL AND quiescence_pending IS NOT NULL
	`, pgx.RowToStructByName[boundary], session.HistoryID, taskID, version)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, ErrConflict
	}
	if err != nil {
		return false, err
	}
	if row.Published {
		return false, nil
	}
	stored, err := readSessionTask(ctx, tx, session.HistoryID, taskID)
	if err != nil {
		return false, err
	}
	wire, err := applyStoredBoundary(stored.Data, stored.Pending, row.Data)
	if err != nil {
		return false, err
	}
	task, err := pbconv.FromProtoTask(wire)
	if err != nil {
		return false, err
	}
	data, err := proto.Marshal(wire)
	if err != nil {
		return false, err
	}
	if _, err := saveTaskProjection(ctx, tx, session.HistoryID, taskID, string(task.Status.State), task.Status.Timestamp, data); err != nil {
		return false, err
	}
	if err := execSQL(ctx, tx, `
		UPDATE session_task_event SET published = TRUE
		WHERE history_id = $1 AND task_id = $2 AND sequence > $3 AND sequence <= $4
	`, session.HistoryID, taskID, row.ExpectedVersion, version); err != nil {
		return false, err
	}
	return true, publishPushBoundary(ctx, tx, session.HistoryID, taskID, version, task)
}

func applyStoredBoundary(data []byte, pending [][]byte, eventData []byte) (*a2apb.Task, error) {
	task, err := currentTask(data, pending)
	if err != nil {
		return nil, err
	}
	event := &a2apb.StreamResponse{}
	if err := proto.Unmarshal(eventData, event); err != nil {
		return nil, err
	}
	return applyTaskEvent(task, event)
}
