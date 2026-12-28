-- +goose Up

-- A reader's rating of a whole Session (task_id NULL) or of one of its tasks.
-- Each creator keeps one rating per target; rating it again replaces it.
CREATE TABLE session_feedback (
    id                UUID        PRIMARY KEY,
    history_id        UUID        NOT NULL REFERENCES session(history_id) ON DELETE CASCADE,
    task_id           TEXT        CHECK (task_id <> ''),
    user_id           TEXT        NOT NULL CHECK (user_id <> ''),
    rating            TEXT        NOT NULL CHECK (rating IN ('FEEDBACK_RATING_POSITIVE', 'FEEDBACK_RATING_NEGATIVE')),
    comment           TEXT        NOT NULL DEFAULT '' CHECK (char_length(comment) <= 2000),
    -- The Session's revision when rated. A label rather than a reference, so a
    -- rating never keeps a retired revision or its ActorTemplate alive.
    prepared_revision TEXT        CHECK (prepared_revision <> ''),
    created_at        TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    updated_at        TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    FOREIGN KEY (history_id, task_id) REFERENCES session_task(history_id, id) ON DELETE CASCADE
);
-- task_id is never empty, so '' stands for the whole Session in the key.
CREATE UNIQUE INDEX session_feedback_target_idx
    ON session_feedback (history_id, user_id, (COALESCE(task_id, '')));
CREATE INDEX session_feedback_list_idx
    ON session_feedback (history_id, id);

-- +goose Down

DROP TABLE session_feedback;
