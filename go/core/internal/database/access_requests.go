package database

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
)

// ErrAccessRequestLimit means a session has opened its maximum number of access requests.
var ErrAccessRequestLimit = errors.New("session reached its access request limit")

// BlockerReport is a blocked report_blocker call. SessionID comes from the authenticated
// session, Kind and Key from triage; Target and Reason are agent-written.
type BlockerReport struct {
	SessionID, Kind, Key string
	Target, Reason       string
}

// AccessRequest is a stored access request.
type AccessRequest struct {
	ID        string
	Kind, Key string
}

// StoredAccessRequest is an access request as its session creator reads it.
type StoredAccessRequest struct {
	AccessRequest
	SessionID, Target, Reason string
	// The session's Agent.
	AgentNamespace, AgentName string
}

// AddBlockerReport returns the session's access request for the report's key, opening it
// with the report's text unless the session already has one. Errors: ErrNotFound, ErrAccessRequestLimit.
func (c *Client) AddBlockerReport(ctx context.Context, report BlockerReport, limit int) (*AccessRequest, error) {
	var result *AccessRequest
	err := c.withTx(ctx, func(tx pgx.Tx) error {
		// Serializes the session's reports so the limit count sees the others.
		session, err := lockSession(ctx, tx, report.SessionID)
		if err != nil {
			return notFoundOr(err)
		}
		if session.State == apiv1.RuntimeState_RUNTIME_STATE_DELETED.String() {
			return ErrNotFound
		}
		// The no-op update returns the key's existing row; xmax = 0 marks a fresh insert.
		row, err := queryOne(ctx, tx, `
            INSERT INTO access_request (id, session_id, kind, key, target, reason)
            VALUES ($1, $2, $3, $4, $5, $6)
            ON CONFLICT (session_id, kind, key) DO UPDATE SET key = EXCLUDED.key
            RETURNING id::text AS id, xmax = 0 AS created
        `, pgx.RowToStructByName[struct {
			ID      string
			Created bool
		}], uuid.Must(uuid.NewV7()), report.SessionID, report.Kind, report.Key, report.Target, report.Reason)
		if err != nil {
			return err
		}
		if row.Created {
			count, err := queryOne(ctx, tx, `SELECT count(*)::int FROM access_request WHERE session_id = $1`, pgx.RowTo[int], report.SessionID)
			if err != nil {
				return err
			}
			if count > limit {
				return ErrAccessRequestLimit
			}
		}
		result = &AccessRequest{ID: row.ID, Kind: report.Kind, Key: report.Key}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("failed to add access report for session %s: %w", report.SessionID, err)
	}
	return result, nil
}

// GetAccessRequest returns a request of a live session that creator created, or ErrNotFound.
func (c *Client) GetAccessRequest(ctx context.Context, id, creator string) (*StoredAccessRequest, error) {
	request, err := queryOne(ctx, c.db, `
        SELECT a.id::text AS id, a.kind, a.key, a.session_id::text AS session_id, a.target, a.reason,
            r.namespace AS agent_namespace, r.agent_name
        FROM access_request a
        JOIN session_record i ON i.id = a.session_id
        JOIN agent_runtime_revision r ON r.revision = i.prepared_revision
        WHERE a.id = $1 AND i.user_id = $2 AND i.state <> 'RUNTIME_STATE_DELETED'
    `, pgx.RowToStructByName[StoredAccessRequest], id, creator)
	if err != nil {
		return nil, fmt.Errorf("failed to get access request %s: %w", id, notFoundOr(err))
	}
	return &request, nil
}
