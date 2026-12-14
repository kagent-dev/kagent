-- +goose Up

-- A share may let its reader fork the conversation from one checkpoint. The
-- token lookup and share creation both require the checkpoint to belong to the
-- shared session. Removing the checkpoint returns the share to read-only.
ALTER TABLE session_share
    ADD COLUMN fork_checkpoint_id UUID REFERENCES session_checkpoint(id) ON DELETE SET NULL;

-- Removing a checkpoint row clears the shares that name it; without this the
-- foreign key would scan every share for each checkpoint removed.
CREATE INDEX session_share_fork_checkpoint_idx
    ON session_share (fork_checkpoint_id)
    WHERE fork_checkpoint_id IS NOT NULL;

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
DROP INDEX session_share_fork_checkpoint_idx;
ALTER TABLE session_share DROP COLUMN fork_checkpoint_id;
