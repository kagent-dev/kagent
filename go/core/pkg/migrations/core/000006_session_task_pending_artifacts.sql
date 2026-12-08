-- +goose Up

-- A streamed artifact update is stored as its event alone, so a chunk costs its
-- own size rather than a rewrite of the task. While projected_sequence is set,
-- data holds the task as of that event sequence and the task's later artifact
-- update events are still to be applied to it; artifact_ids then names the
-- artifacts of the resulting task, which is what the next update is checked
-- against. Saving the task clears both.
ALTER TABLE session_task
    ADD COLUMN projected_sequence BIGINT,
    ADD COLUMN artifact_ids TEXT[],
    ADD CONSTRAINT session_task_pending_artifacts_check
        CHECK ((projected_sequence IS NULL) = (artifact_ids IS NULL));

-- +goose Down

-- Older controllers read data alone. A task that still has artifact updates to
-- apply loses them from its stored copy; its events keep them.
ALTER TABLE session_task
    DROP CONSTRAINT session_task_pending_artifacts_check,
    DROP COLUMN artifact_ids,
    DROP COLUMN projected_sequence;
