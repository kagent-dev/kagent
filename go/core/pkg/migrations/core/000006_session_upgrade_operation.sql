-- +goose Up

-- Moving a Session to a newer revision of its Agent is its own lifecycle
-- operation. The target is pinned at admission so every retry adopts the same
-- revision, and so cleanup keeps it until the upgrade commits or rolls back.
ALTER TABLE runtime_instance DROP CONSTRAINT runtime_instance_operation_check;
ALTER TABLE runtime_instance ADD CONSTRAINT runtime_instance_operation_check
    CHECK (operation IN ('RUNTIME_OPERATION_NONE', 'RUNTIME_OPERATION_CREATE', 'RUNTIME_OPERATION_SUSPEND',
        'RUNTIME_OPERATION_RESUME', 'RUNTIME_OPERATION_DELETE', 'RUNTIME_OPERATION_REVERT',
        'RUNTIME_OPERATION_UPGRADE'));
ALTER TABLE runtime_instance
    ADD COLUMN target_revision TEXT REFERENCES runtime_revision(revision) ON DELETE RESTRICT,
    ADD CONSTRAINT runtime_instance_target_revision_check
        CHECK ((target_revision IS NOT NULL) = (operation = 'RUNTIME_OPERATION_UPGRADE')),
    ADD CONSTRAINT runtime_instance_target_differs_check
        CHECK (target_revision IS DISTINCT FROM prepared_revision OR target_revision IS NULL);
CREATE INDEX runtime_instance_target_revision_idx ON runtime_instance (target_revision)
    WHERE target_revision IS NOT NULL;

CREATE OR REPLACE VIEW unreferenced_runtime_revision AS
SELECT r.revision FROM runtime_revision r
WHERE NOT EXISTS (SELECT 1 FROM agent_definition p WHERE p.retired_at IS NULL
    AND (p.desired_revision = r.revision OR p.latest_successful_revision = r.revision))
AND NOT EXISTS (SELECT 1 FROM sandbox_template_definition p WHERE p.retired_at IS NULL
    AND (p.desired_revision = r.revision OR p.latest_successful_revision = r.revision))
AND NOT EXISTS (SELECT 1 FROM runtime_instance i
    WHERE i.prepared_revision = r.revision OR i.target_revision = r.revision)
AND NOT EXISTS (SELECT 1 FROM session_checkpoint c WHERE c.prepared_revision = r.revision);

-- +goose Down

-- Fails while any upgrade is still in flight, rather than rewriting its
-- operation into one the older binary would execute differently.
CREATE OR REPLACE VIEW unreferenced_runtime_revision AS
SELECT r.revision FROM runtime_revision r
WHERE NOT EXISTS (SELECT 1 FROM agent_definition p WHERE p.retired_at IS NULL
    AND (p.desired_revision = r.revision OR p.latest_successful_revision = r.revision))
AND NOT EXISTS (SELECT 1 FROM sandbox_template_definition p WHERE p.retired_at IS NULL
    AND (p.desired_revision = r.revision OR p.latest_successful_revision = r.revision))
AND NOT EXISTS (SELECT 1 FROM runtime_instance i WHERE i.prepared_revision = r.revision)
AND NOT EXISTS (SELECT 1 FROM session_checkpoint c WHERE c.prepared_revision = r.revision);

DROP INDEX runtime_instance_target_revision_idx;
ALTER TABLE runtime_instance
    DROP CONSTRAINT runtime_instance_target_differs_check,
    DROP CONSTRAINT runtime_instance_target_revision_check,
    DROP COLUMN target_revision;
ALTER TABLE runtime_instance DROP CONSTRAINT runtime_instance_operation_check;
ALTER TABLE runtime_instance ADD CONSTRAINT runtime_instance_operation_check
    CHECK (operation IN ('RUNTIME_OPERATION_NONE', 'RUNTIME_OPERATION_CREATE', 'RUNTIME_OPERATION_SUSPEND',
        'RUNTIME_OPERATION_RESUME', 'RUNTIME_OPERATION_DELETE', 'RUNTIME_OPERATION_REVERT'));
