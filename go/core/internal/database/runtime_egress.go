package database

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
	"github.com/kagent-dev/kagent/go/core/internal/egress"
	"github.com/kagent-dev/kagent/go/core/pkg/egresspolicy"
)

// canonicalStoredGrants validates and normalizes source grants for NOT NULL storage.
func canonicalStoredGrants(grants egress.Access) (egress.Access, error) {
	canonical, err := egress.CanonicalAccess(grants.Destinations, grants.Credentials, nil)
	if err != nil {
		return egress.Access{}, err
	}
	if canonical.Destinations == nil {
		canonical.Destinations = []string{}
	}
	if canonical.Credentials == nil {
		canonical.Credentials = []egress.Credential{}
	}
	return canonical, nil
}

// GetRuntimeEgressPolicy merges revision's base, its source's grants and the instance's unrevoked
// session grants. Once the Agent identity is retired, the session grants are listed as dropped. The
// instance must pin revision as prepared or upgrade target. Missing or malformed inputs fail closed.
func (c *Client) GetRuntimeEgressPolicy(ctx context.Context, instanceID, revision string) (egress.Access, []egress.SessionGrantStatus, error) {
	type policyInputs struct {
		EgressDestinations      []string
		Credentials             []egress.Credential
		TokenPassthroughTargets []egresspolicy.GatewayTarget
		GrantDestinations       []string
		GrantCredentials        []egress.Credential
		SessionGrants           []string
		AgentActive             bool
	}
	row, err := queryOne(ctx, c.db, `
  SELECT r.egress_destinations, r.credentials, r.token_passthrough_targets,
    COALESCE(ad.grant_destinations, sd.grant_destinations, '{}') AS grant_destinations,
    COALESCE(ad.grant_credentials, sd.grant_credentials, '[]') AS grant_credentials,
    ARRAY(
      SELECT d.origin FROM session_egress_grant d
      WHERE d.session_id = i.id AND d.revoked_at IS NULL ORDER BY d.origin
    ) AS session_grants,
    ad.agent_uid IS NOT NULL AS agent_active
  FROM runtime_instance i
  JOIN runtime_revision r ON r.revision = $2
  LEFT JOIN agent_revision a ON r.kind = 'agent' AND a.revision = r.revision
  LEFT JOIN sandbox_revision s ON r.kind = 'sandbox' AND s.revision = r.revision
  LEFT JOIN agent_definition ad ON ad.namespace = r.namespace AND ad.agent_uid = a.agent_uid AND ad.retired_at IS NULL
  LEFT JOIN sandbox_template_definition sd ON sd.namespace = r.namespace AND sd.sandbox_template_uid = s.sandbox_template_uid AND sd.retired_at IS NULL
  WHERE i.id = $1 AND r.deleted_at IS NULL
    AND (i.prepared_revision = $2 OR i.target_revision = $2)
    AND (a.revision IS NOT NULL OR s.revision IS NOT NULL)
 `, pgx.RowToStructByName[policyInputs], instanceID, revision)
	if err != nil {
		return egress.Access{}, nil, fmt.Errorf("get runtime egress policy for %s at %s: %w", instanceID, revision, notFoundOr(err))
	}
	base, err := egress.CanonicalAccess(row.EgressDestinations, row.Credentials, row.TokenPassthroughTargets)
	if err != nil {
		return egress.Access{}, nil, fmt.Errorf("decode runtime egress base for %s at %s: %w", instanceID, revision, err)
	}
	grants, err := egress.CanonicalAccess(row.GrantDestinations, row.GrantCredentials, nil)
	if err != nil {
		return egress.Access{}, nil, fmt.Errorf("decode runtime egress grants for %s at %s: %w", instanceID, revision, err)
	}
	if !row.AgentActive {
		access, _, err := egress.EffectiveAccess(base, grants, nil)
		return access, egress.RetiredSessionGrants(row.SessionGrants), err
	}
	return egress.EffectiveAccess(base, grants, row.SessionGrants)
}

// ErrAgentRetired reports a session grant refused because the session's Agent was deleted or recreated.
var ErrAgentRetired = fmt.Errorf("agent identity is retired: %w", ErrFailedPrecondition)

// AddSessionEgressGrant grants an origin to a live session and returns its actor target. Granting
// a revoked origin cancels its removal. Errors: ErrNotFound when the session is missing or deleted,
// ErrAgentRetired when its Agent identity is retired.
func (c *Client) AddSessionEgressGrant(ctx context.Context, sessionID, origin string) (RuntimeEgressTarget, error) {
	parsed, err := egress.ParseOrigin(origin)
	if err != nil {
		return RuntimeEgressTarget{}, err
	}
	var target RuntimeEgressTarget
	err = c.withTx(ctx, func(tx pgx.Tx) error {
		// Orders the write against deletion, which removes the session's grants.
		session, err := lockSession(ctx, tx, sessionID)
		if err != nil {
			return notFoundOr(err)
		}
		if session.State == apiv1.RuntimeState_RUNTIME_STATE_DELETED.String() {
			return ErrNotFound
		}
		active, err := queryOne(ctx, tx, `
            SELECT EXISTS (
                SELECT 1 FROM runtime_instance i
                JOIN runtime_revision r ON r.revision = COALESCE(i.target_revision, i.prepared_revision)
                JOIN agent_revision a ON r.kind = 'agent' AND a.revision = r.revision
                JOIN agent_definition ad ON ad.namespace = r.namespace AND ad.agent_uid = a.agent_uid AND ad.retired_at IS NULL
                WHERE i.id = $1
            )
        `, pgx.RowTo[bool], sessionID)
		if err != nil {
			return err
		}
		if !active {
			return ErrAgentRetired
		}
		if err := execSQL(ctx, tx, `
            INSERT INTO session_egress_grant (session_id, origin)
            VALUES ($1, $2) ON CONFLICT (session_id, origin) DO UPDATE SET revoked_at = NULL
            WHERE session_egress_grant.revoked_at IS NOT NULL
        `, sessionID, parsed.String()); err != nil {
			return err
		}
		target, err = sessionEgressTarget(ctx, tx, sessionID)
		return err
	})
	if err != nil {
		return RuntimeEgressTarget{}, fmt.Errorf("failed to add egress grant to session %s: %w", sessionID, err)
	}
	return target, nil
}

// SessionEgressGrant is an origin granted to one session. Revoked grants no longer apply,
// but their removal has not reached the actor yet.
type SessionEgressGrant struct {
	Origin    string
	CreatedAt time.Time
	Revoked   bool
}

// ListSessionEgressGrants returns a session's granted origins in origin order, revoked ones included.
func (c *Client) ListSessionEgressGrants(ctx context.Context, sessionID string) ([]SessionEgressGrant, error) {
	rows, err := queryMany(ctx, c.db, `
        SELECT origin, created_at, revoked_at IS NOT NULL AS revoked FROM session_egress_grant
        WHERE session_id = $1 ORDER BY origin
    `, pgx.RowToStructByName[SessionEgressGrant], sessionID)
	if err != nil {
		return nil, fmt.Errorf("failed to list egress grants of session %s: %w", sessionID, err)
	}
	return rows, nil
}

// RevokeSessionEgressGrant marks an origin revoked, which drops it from the policy, and returns the
// actor target. It takes no session lock: removing access needs no ordering against deletion.
func (c *Client) RevokeSessionEgressGrant(ctx context.Context, sessionID, origin string) (RuntimeEgressTarget, error) {
	if err := execSQL(ctx, c.db, `
        UPDATE session_egress_grant SET revoked_at = COALESCE(revoked_at, NOW())
        WHERE session_id = $1 AND origin = $2
    `, sessionID, origin); err != nil {
		return RuntimeEgressTarget{}, fmt.Errorf("failed to revoke egress grant of session %s: %w", sessionID, err)
	}
	target, err := sessionEgressTarget(ctx, c.db, sessionID)
	if err != nil {
		return RuntimeEgressTarget{}, fmt.Errorf("failed to revoke egress grant of session %s: %w", sessionID, notFoundOr(err))
	}
	return target, nil
}

// DeleteRevokedSessionEgressGrant deletes a revoked origin once the actor applied its removal.
// It keeps a grant that was granted again since the revoke.
func (c *Client) DeleteRevokedSessionEgressGrant(ctx context.Context, sessionID, origin string) error {
	if err := execSQL(ctx, c.db, `
        DELETE FROM session_egress_grant
        WHERE session_id = $1 AND origin = $2 AND revoked_at IS NOT NULL
    `, sessionID, origin); err != nil {
		return fmt.Errorf("failed to delete egress grant from session %s: %w", sessionID, err)
	}
	return nil
}

// GetSessionEgressTarget reads the actor and revision that a session's egress policy applies to.
func (c *Client) GetSessionEgressTarget(ctx context.Context, sessionID string) (RuntimeEgressTarget, error) {
	target, err := sessionEgressTarget(ctx, c.db, sessionID)
	if err != nil {
		return RuntimeEgressTarget{}, fmt.Errorf("failed to get egress target of session %s: %w", sessionID, notFoundOr(err))
	}
	return target, nil
}

// sessionEgressTarget reads the actor target that a session's egress policy applies to.
// Like ListRuntimeEgressSourceTargets, an upgrading session is read at its target revision.
func sessionEgressTarget(ctx context.Context, db dbExecutor, sessionID string) (RuntimeEgressTarget, error) {
	return queryOne(ctx, db, `
  SELECT i.id::text AS id, r.revision, r.namespace, r.actor_template_atespace AS atespace,
    r.actor_template_name AS template_name, COALESCE(s.actor_uid, '') AS actor_uid
  FROM runtime_instance i
  JOIN runtime_revision r ON r.revision = COALESCE(i.target_revision, i.prepared_revision)
  JOIN session s ON s.id = i.id
  WHERE i.id = $1
 `, pgx.RowToStructByName[RuntimeEgressTarget], sessionID)
}

var _ egress.PolicyStore = (*Client)(nil)

// RuntimeEgressSourceKind identifies a Kubernetes owner of runtime instances.
type RuntimeEgressSourceKind string

const (
	RuntimeEgressAgent   RuntimeEgressSourceKind = runtimeKindAgent
	RuntimeEgressSandbox RuntimeEgressSourceKind = runtimeKindSandbox
)

// RuntimeEgressSource includes former UIDs whose grants must be revoked on recreation.
type RuntimeEgressSource struct {
	Kind      RuntimeEgressSourceKind
	Namespace string
	Name      string
}

// RuntimeEgressTarget identifies allocated instances, including suspended actors.
type RuntimeEgressTarget struct {
	ID           string
	Revision     string
	Namespace    string
	Atespace     string
	TemplateName string
	ActorUID     string
}

// ListRuntimeEgressSourceTargets pages allocated instances across a source's UIDs
// in ID order, excluding deletions and unissued creations. A Session being
// upgraded is listed under its target revision, whose template its Actor moves
// to; the upgrade applies the final policy itself on either outcome. Invalid
// sources return an error; a missing source yields an empty page.
func (c *Client) ListRuntimeEgressSourceTargets(ctx context.Context, source RuntimeEgressSource, afterID string, limit int) ([]RuntimeEgressTarget, error) {
	if source.Namespace == "" || source.Name == "" {
		return nil, fmt.Errorf("runtime egress source requires namespace and name")
	}
	switch source.Kind {
	case RuntimeEgressAgent:
		return queryMany(ctx, c.db, `
  SELECT i.id::text AS id, r.revision, r.namespace,
    r.actor_template_atespace AS atespace, r.actor_template_name AS template_name,
    COALESCE(s.actor_uid, '') AS actor_uid
  FROM runtime_instance i
  JOIN runtime_revision r ON r.revision = COALESCE(i.target_revision, i.prepared_revision)
  JOIN agent_revision a ON a.revision = r.revision
  JOIN session s ON s.id = i.id
  WHERE i.kind = 'agent' AND r.kind = 'agent' AND r.namespace = $1 AND a.agent_name = $2
    AND (i.operation <> 'RUNTIME_OPERATION_CREATE' OR i.executor_id IS NOT NULL)
    AND i.state <> 'RUNTIME_STATE_DELETED' AND i.operation <> 'RUNTIME_OPERATION_DELETE'
    AND i.id > COALESCE(NULLIF($3, '')::uuid, '00000000-0000-0000-0000-000000000000'::uuid)
  ORDER BY i.id LIMIT $4
 `, pgx.RowToStructByName[RuntimeEgressTarget], source.Namespace, source.Name, afterID, limit)
	case RuntimeEgressSandbox:
		return queryMany(ctx, c.db, `
  SELECT i.id::text AS id, i.prepared_revision AS revision, r.namespace,
    r.actor_template_atespace AS atespace, r.actor_template_name AS template_name,
    '' AS actor_uid
  FROM runtime_instance i
  JOIN runtime_revision r ON r.revision = i.prepared_revision
  JOIN sandbox_revision s ON s.revision = r.revision
  WHERE i.kind = 'sandbox' AND r.kind = 'sandbox' AND r.namespace = $1 AND s.sandbox_template_name = $2
    AND (i.operation <> 'RUNTIME_OPERATION_CREATE' OR i.executor_id IS NOT NULL)
    AND i.state <> 'RUNTIME_STATE_DELETED' AND i.operation <> 'RUNTIME_OPERATION_DELETE'
    AND i.id > COALESCE(NULLIF($3, '')::uuid, '00000000-0000-0000-0000-000000000000'::uuid)
  ORDER BY i.id LIMIT $4
 `, pgx.RowToStructByName[RuntimeEgressTarget], source.Namespace, source.Name, afterID, limit)
	default:
		return nil, fmt.Errorf("unknown runtime egress source kind %q", source.Kind)
	}
}

// decodeEgressGrant treats absent definitions as empty grants and rejects invalid
// durable rules. Callers scope the read to an active Kubernetes source identity.
func decodeEgressGrant(grants egress.Access, err error) (egress.Access, error) {
	if errors.Is(err, pgx.ErrNoRows) {
		return egress.Access{}, nil
	}
	if err != nil {
		return egress.Access{}, err
	}
	canonical, err := egress.CanonicalAccess(grants.Destinations, grants.Credentials, nil)
	if err != nil {
		return egress.Access{}, fmt.Errorf("decode source egress grants: %w", err)
	}
	return canonical, nil
}
