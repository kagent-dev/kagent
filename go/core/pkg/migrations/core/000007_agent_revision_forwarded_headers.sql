-- +goose Up

-- The gateway copies only these caller headers to a revision's runtime. They
-- are lowercase, sorted and unique. Revisions recorded before this column were
-- compiled without MCP allowedHeaders, so they forward none.
ALTER TABLE agent_revision ADD COLUMN forwarded_headers TEXT[] NOT NULL DEFAULT '{}';
CREATE OR REPLACE VIEW agent_runtime_revision AS
    SELECT r.*, a.agent_name, a.agent_uid, a.agent_card, a.harness_type, a.forwarded_headers
    FROM runtime_revision r JOIN agent_revision a USING (revision) WHERE r.kind = 'agent';

-- +goose Down

DROP VIEW agent_runtime_revision;
CREATE VIEW agent_runtime_revision AS
    SELECT r.*, a.agent_name, a.agent_uid, a.agent_card, a.harness_type
    FROM runtime_revision r JOIN agent_revision a USING (revision) WHERE r.kind = 'agent';
ALTER TABLE agent_revision DROP COLUMN forwarded_headers;
