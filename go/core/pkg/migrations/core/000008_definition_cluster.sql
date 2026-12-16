-- +goose Up

-- When multiple clusters share this database, each keeps its own definitions.
-- '' marks a definition stored by a controller without a cluster name.
ALTER TABLE agent_definition ADD COLUMN cluster TEXT NOT NULL DEFAULT '';
DROP INDEX agent_definition_active_name_idx;
CREATE UNIQUE INDEX agent_definition_active_name_idx
    ON agent_definition (cluster, namespace, agent_name) WHERE retired_at IS NULL;

ALTER TABLE sandbox_template_definition ADD COLUMN cluster TEXT NOT NULL DEFAULT '';
DROP INDEX sandbox_template_definition_active_name_idx;
CREATE UNIQUE INDEX sandbox_template_definition_active_name_idx
    ON sandbox_template_definition (cluster, namespace, sandbox_template_name) WHERE retired_at IS NULL;

-- +goose Down

-- Fails while two clusters each have an active definition at one name.
DROP INDEX agent_definition_active_name_idx;
CREATE UNIQUE INDEX agent_definition_active_name_idx
    ON agent_definition (namespace, agent_name) WHERE retired_at IS NULL;
ALTER TABLE agent_definition DROP COLUMN cluster;

DROP INDEX sandbox_template_definition_active_name_idx;
CREATE UNIQUE INDEX sandbox_template_definition_active_name_idx
    ON sandbox_template_definition (namespace, sandbox_template_name) WHERE retired_at IS NULL;
ALTER TABLE sandbox_template_definition DROP COLUMN cluster;
