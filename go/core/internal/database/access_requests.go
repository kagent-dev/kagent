package database

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
)

var (
	// ErrOpenRequestLimit means a session hit ReportLimits.Open.
	ErrOpenRequestLimit = errors.New("session reached its open access request limit")
	// ErrReportLimit means a session has sent its maximum number of access reports.
	ErrReportLimit = errors.New("session reached its access report limit")
)

// BlockerReport is one report_blocker call. Identity and agent fields come from the
// authenticated session; Target, Action, Error, and Reason are agent-written.
type BlockerReport struct {
	SessionID, Creator                  string
	AgentUID, AgentNamespace, AgentName string
	Target, Action, Error, Reason       string
	// Kind and Key are set only when triage found the target blocked.
	Kind, Key string
}

// AccessRequest is a stored access request.
type AccessRequest struct {
	ID                        string
	AgentNamespace, AgentName string
	Kind, Key                 string
}

// StoredBlockerReport is a report as its session creator reads it.
type StoredBlockerReport struct {
	ID, SessionID, Target, Reason string
}

// ReportLimits bounds one session's access reports. Open counts the requests
// it opened plus its reports without a request; Total counts all of its reports.
type ReportLimits struct{ Open, Total int }

// AddBlockerReport stores a report and returns the access request it joined or opened, or nil if unclaimed.
// Errors: ErrNotFound, ErrReportLimit, ErrOpenRequestLimit.
func (c *Client) AddBlockerReport(ctx context.Context, report BlockerReport, limits ReportLimits) (*AccessRequest, error) {
	var result *AccessRequest
	err := c.withTx(ctx, func(tx pgx.Tx) error {
		// Serializes the session's reports so each limit count sees the others.
		session, err := lockSession(ctx, tx, report.SessionID)
		if err != nil {
			return notFoundOr(err)
		}
		if session.State == apiv1.RuntimeState_RUNTIME_STATE_DELETED.String() {
			return ErrNotFound
		}
		opened := true
		var requestID *string
		if report.Kind != "" {
			request, created, err := claimAccessRequest(ctx, tx, report)
			if err != nil {
				return err
			}
			result, requestID, opened = &request, &request.ID, created
		}
		if _, err := tx.Exec(ctx, `
            INSERT INTO blocker_report (id, access_request_id, session_id, creator, target, action, error, reason)
            VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
        `, uuid.Must(uuid.NewV7()), requestID, report.SessionID, report.Creator, report.Target, report.Action, report.Error, report.Reason); err != nil {
			return err
		}
		counts, err := queryOne(ctx, tx, `
            SELECT count(*)::int AS total,
                (count(*) FILTER (WHERE access_request_id IS NULL)
                    + (SELECT count(*) FROM access_request WHERE opening_session_id = $1))::int AS open
            FROM blocker_report WHERE session_id = $1
        `, pgx.RowToStructByName[struct{ Total, Open int }], report.SessionID)
		if err != nil {
			return err
		}
		if counts.Total > limits.Total {
			return ErrReportLimit
		}
		if opened && counts.Open > limits.Open {
			return ErrOpenRequestLimit
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("failed to add access report for session %s: %w", report.SessionID, err)
	}
	return result, nil
}

// claimAccessRequest returns the request a report joins, and whether this call created it.
func claimAccessRequest(ctx context.Context, tx pgx.Tx, report BlockerReport) (AccessRequest, bool, error) {
	// The no-op update returns the key's existing row; xmax = 0 marks a fresh insert.
	row, err := queryOne(ctx, tx, `
        INSERT INTO access_request (id, agent_uid, agent_namespace, agent_name, kind, key, opening_session_id)
        VALUES ($1, $2, $3, $4, $5, $6, $7)
        ON CONFLICT (agent_uid, kind, key) DO UPDATE SET key = EXCLUDED.key
        RETURNING id::text AS id, xmax = 0 AS created
    `, pgx.RowToStructByName[struct {
		ID      string
		Created bool
	}], uuid.Must(uuid.NewV7()), report.AgentUID, report.AgentNamespace, report.AgentName, report.Kind, report.Key, report.SessionID)
	if err != nil {
		return AccessRequest{}, false, err
	}
	return AccessRequest{
		ID: row.ID, AgentNamespace: report.AgentNamespace, AgentName: report.AgentName, Kind: report.Kind, Key: report.Key,
	}, row.Created, nil
}

// GetAccessRequest returns a request and the viewer's newest 100 reports on it.
// Callers decide visibility. A missing request fails with ErrNotFound.
func (c *Client) GetAccessRequest(ctx context.Context, id, viewer string) (*AccessRequest, []StoredBlockerReport, error) {
	request, err := queryOne(ctx, c.db, `
        SELECT id::text AS id, agent_namespace, agent_name, kind, key
        FROM access_request WHERE id = $1
    `, pgx.RowToStructByName[AccessRequest], id)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to get access request %s: %w", id, notFoundOr(err))
	}
	reports, err := queryMany(ctx, c.db, `
        SELECT id::text AS id, session_id::text AS session_id, target, reason
        FROM blocker_report WHERE access_request_id = $1 AND creator = $2
        ORDER BY id DESC LIMIT 100
    `, pgx.RowToStructByName[StoredBlockerReport], id, viewer)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to get reports for access request %s: %w", id, err)
	}
	return &request, reports, nil
}

// HasBlockerReport reports whether creator reported in the session on the access request,
// over all of their reports. Callers decide visibility.
func (c *Client) HasBlockerReport(ctx context.Context, id, sessionID, creator string) (bool, error) {
	found, err := queryOne(ctx, c.db, `
        SELECT EXISTS (
            SELECT 1 FROM blocker_report
            WHERE access_request_id = $1 AND session_id = $2 AND creator = $3
        )
    `, pgx.RowTo[bool], id, sessionID, creator)
	if err != nil {
		return false, fmt.Errorf("failed to check reports of session %s on access request %s: %w", sessionID, id, err)
	}
	return found, nil
}
