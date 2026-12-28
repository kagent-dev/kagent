-- +goose Up

-- Queued title and recap work. Results go in the session's data blob; this
-- table only holds the job, its retry budget, and the claim that fences workers.
CREATE TABLE session_summary_work (
    session_id UUID NOT NULL REFERENCES session(id) ON DELETE CASCADE,
    kind TEXT NOT NULL CHECK (kind IN ('title', 'recap')),
    requested_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    attempt_count INTEGER NOT NULL DEFAULT 0 CHECK (attempt_count >= 0),
    next_attempt_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    claim_token UUID,
    lease_until TIMESTAMPTZ,
    PRIMARY KEY (session_id, kind),
    CHECK ((claim_token IS NULL AND lease_until IS NULL)
        OR (claim_token IS NOT NULL AND lease_until IS NOT NULL AND attempt_count > 0))
);
CREATE INDEX session_summary_work_due_idx ON session_summary_work (next_attempt_at, session_id, kind);

-- +goose Down

DROP TABLE session_summary_work;
