-- +goose Up

-- A schedule may target one existing Session instead of creating a Session per
-- execution. The target is historical provenance once the Session is deleted,
-- so it has no foreign key, like scheduled_run_execution.session_id.
ALTER TABLE scheduled_run ADD COLUMN session_id UUID;

-- Idle expiration skips Sessions that a live schedule targets.
CREATE INDEX scheduled_run_session_idx ON scheduled_run (session_id)
    WHERE session_id IS NOT NULL AND deleted_at IS NULL;

-- Unfinished executions of one Session run in the order they were accepted.
CREATE INDEX scheduled_run_execution_session_queue_idx
    ON scheduled_run_execution (session_id, created_at, id)
    WHERE completed_at IS NULL AND session_id IS NOT NULL;

-- +goose Down

-- Older controllers create a Session per execution and ignore the target, so
-- schedules that had one keep firing into fresh Sessions. They also treat an
-- execution's Session as their own and suspend it at the deadline, so unfinished
-- executions of a targeted Session are removed before they can reach one.
DELETE FROM scheduled_run_execution e USING scheduled_run r
    WHERE e.scheduled_run_id = r.id AND r.session_id IS NOT NULL AND e.completed_at IS NULL;
DROP INDEX scheduled_run_execution_session_queue_idx;
DROP INDEX scheduled_run_session_idx;
ALTER TABLE scheduled_run DROP COLUMN session_id;
