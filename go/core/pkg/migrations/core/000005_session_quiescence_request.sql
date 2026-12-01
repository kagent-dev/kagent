-- +goose Up

-- Idle suspension requested by a settled turn or by a runtime that woke without
-- work. A session may need suspension without a task boundary, so the request
-- and its claim live on the session. The claim is a lease: an expired executor
-- can be replaced, because synchronous suspension is reentrant. Older binaries
-- ignore these columns and keep using session_task_event.quiescence_pending.
ALTER TABLE session
    ADD COLUMN quiescence_requested_at TIMESTAMPTZ,
    ADD COLUMN quiescence_executor_id UUID,
    ADD COLUMN quiescence_executor_expires_at TIMESTAMPTZ,
    ADD CONSTRAINT session_quiescence_lease_check
        CHECK ((quiescence_executor_id IS NULL) = (quiescence_executor_expires_at IS NULL)),
    ADD CONSTRAINT session_quiescence_claim_check
        CHECK (quiescence_executor_id IS NULL OR quiescence_requested_at IS NOT NULL);
CREATE INDEX session_quiescence_request_idx
    ON session (quiescence_requested_at) WHERE quiescence_requested_at IS NOT NULL;

-- +goose Down

DROP INDEX session_quiescence_request_idx;
ALTER TABLE session
    DROP CONSTRAINT session_quiescence_claim_check,
    DROP CONSTRAINT session_quiescence_lease_check,
    DROP COLUMN quiescence_executor_expires_at,
    DROP COLUMN quiescence_executor_id,
    DROP COLUMN quiescence_requested_at;
