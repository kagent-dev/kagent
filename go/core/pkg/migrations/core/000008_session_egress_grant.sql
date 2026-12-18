-- +goose Up
-- Origins granted to one session, merged after the Agent's grants.
CREATE TABLE session_egress_grant (
    session_id UUID        NOT NULL REFERENCES session(id) ON DELETE CASCADE,
    origin     TEXT        NOT NULL CHECK (origin <> ''),
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    -- Set when a removal is stored but not yet applied to the actor.
    revoked_at TIMESTAMPTZ,
    PRIMARY KEY (session_id, origin)
);

-- +goose Down
DROP TABLE session_egress_grant;
