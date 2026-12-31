-- +goose Up
-- A session's blocked report_blocker call on one key, such as an origin.
CREATE TABLE access_request (
    id         UUID PRIMARY KEY,
    session_id UUID NOT NULL REFERENCES session(id) ON DELETE CASCADE,
    kind       TEXT NOT NULL CHECK (kind <> ''),
    key        TEXT NOT NULL CHECK (key <> ''),
    -- Agent-written; only the session creator reads them.
    target     TEXT NOT NULL,
    reason     TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    -- The session's later reports on the key join this request.
    UNIQUE (session_id, kind, key)
);

-- +goose Down
DROP TABLE access_request;
