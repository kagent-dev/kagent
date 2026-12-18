-- +goose Up
CREATE TABLE access_request (
    id              UUID PRIMARY KEY,
    -- Keyed on the Agent's UID, so a recreated Agent never inherits a request.
    agent_uid       TEXT NOT NULL CHECK (agent_uid <> ''),
    agent_namespace TEXT NOT NULL CHECK (agent_namespace <> ''),
    agent_name      TEXT NOT NULL CHECK (agent_name <> ''),
    kind            TEXT NOT NULL CHECK (kind <> ''),
    key             TEXT NOT NULL CHECK (key <> ''),
    -- The session whose report opened the request; counts toward its limit.
    opening_session_id UUID NOT NULL,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    -- One request per key: later reports join it.
    UNIQUE (agent_uid, kind, key)
);
CREATE INDEX access_request_opening_session ON access_request (opening_session_id);

-- access_request_id is NULL when the report opened no request.
CREATE TABLE blocker_report (
    id                UUID PRIMARY KEY,
    access_request_id UUID REFERENCES access_request(id) ON DELETE CASCADE,
    session_id        UUID NOT NULL,   -- no FK: reports outlive the session
    creator           TEXT NOT NULL,   -- copied: the session row may be deleted
    target            TEXT NOT NULL,
    action            TEXT NOT NULL,   -- empty when the agent gave none
    error             TEXT NOT NULL,
    reason            TEXT NOT NULL,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX blocker_report_session ON blocker_report (session_id);
-- Visibility checks and report reads filter a request's reports by creator.
CREATE INDEX blocker_report_request ON blocker_report (access_request_id, creator);

-- +goose Down
DROP TABLE blocker_report;
DROP TABLE access_request;
