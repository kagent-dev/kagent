-- +goose Up

-- Counts expired-lease takeovers of a session's quiescence claim so a
-- permanently stuck suspension (for example a SUSPENDING Actor that never
-- completes) can be retired after a bounded number of attempts instead of
-- keeping cancellation and deletion blocked forever.
ALTER TABLE session
    ADD COLUMN quiescence_reconcile_attempts INTEGER NOT NULL DEFAULT 0;

-- +goose Down

ALTER TABLE session
    DROP COLUMN quiescence_reconcile_attempts;
