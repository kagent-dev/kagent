-- +goose Up

-- A share now shows the conversation as it was when shared, read from a copy
-- of its history that the share owns, and a Session has at most one. Shares
-- made before this showed the live conversation and have no copy, so they are
-- removed: their links stop opening.
DELETE FROM session_share;
ALTER TABLE session_share
    -- The link's secret, kept so the owner can copy the link again.
    ADD COLUMN token TEXT NOT NULL,
    -- The copy of the conversation's history that the link reads.
    ADD COLUMN history_id UUID NOT NULL REFERENCES a2a_context(id),
    -- The last event of the source history the copy holds.
    ADD COLUMN history_sequence BIGINT NOT NULL,
    ADD COLUMN shared_at TIMESTAMPTZ NOT NULL,
    -- The checkpoint a reader forks from, taken for the share at the same point.
    -- Without one the share is read-only.
    ADD COLUMN fork_checkpoint_id UUID REFERENCES session_checkpoint(id) ON DELETE SET NULL;

-- One share per Session, which replaces the index that allowed several.
DROP INDEX session_share_session_idx;
CREATE UNIQUE INDEX session_share_one_idx ON session_share (session_id);
CREATE UNIQUE INDEX session_share_history_idx ON session_share (history_id);

-- Removing a checkpoint row clears the share that names it; without this the
-- foreign key would scan every share for each checkpoint removed.
CREATE INDEX session_share_fork_checkpoint_idx
    ON session_share (fork_checkpoint_id)
    WHERE fork_checkpoint_id IS NOT NULL;

-- A checkpoint taken for a share is managed with the share, not by its owner,
-- and is left out of the owner's checkpoints from the moment it is reserved.
-- One that no share came to name is removed once it is old enough that no
-- share is still being made with it.
ALTER TABLE session_checkpoint
    ADD COLUMN hidden_at TIMESTAMPTZ;
CREATE INDEX session_checkpoint_hidden_idx
    ON session_checkpoint (hidden_at)
    WHERE hidden_at IS NOT NULL AND state <> 'DELETING';

-- A checkpoint deleted while a fork still starts from it stays DELETING until
-- the fork is gone. Cleanup lists those rows and asks, for each, whether a
-- session still pins it; both would otherwise scan their whole table.
CREATE INDEX session_checkpoint_deleting_idx
    ON session_checkpoint (id)
    WHERE state = 'DELETING';
CREATE INDEX session_pinned_checkpoint_idx
    ON session (pinned_checkpoint_id)
    WHERE pinned_checkpoint_id IS NOT NULL;

-- +goose Down

DROP INDEX session_pinned_checkpoint_idx;
DROP INDEX session_checkpoint_deleting_idx;
DROP INDEX session_checkpoint_hidden_idx;
ALTER TABLE session_checkpoint DROP COLUMN hidden_at;
DROP INDEX session_share_fork_checkpoint_idx;
DROP INDEX session_share_history_idx;
DROP INDEX session_share_one_idx;
-- Shares go with their copies: an older binary reads the live conversation
-- and holds only a digest of each link.
CREATE TEMPORARY TABLE removed_share_history ON COMMIT DROP AS
    SELECT history_id FROM session_share;
DELETE FROM session_share;
DELETE FROM a2a_context WHERE id IN (SELECT history_id FROM removed_share_history);
ALTER TABLE session_share
    DROP COLUMN fork_checkpoint_id,
    DROP COLUMN shared_at,
    DROP COLUMN history_sequence,
    DROP COLUMN history_id,
    DROP COLUMN token;
CREATE INDEX session_share_session_idx
    ON session_share (session_id, id);
