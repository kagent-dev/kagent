-- Copyright 2026 The Kagent Authors.
--
-- Licensed under the Apache License, Version 2.0 (the "License");
-- you may not use this file except in compliance with the License.
-- You may obtain a copy of the License at
--
--     http://www.apache.org/licenses/LICENSE-2.0
--
-- Unless required by applicable law or agreed to in writing, software
-- distributed under the License is distributed on an "AS IS" BASIS,
-- WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
-- See the License for the specific language governing permissions and
-- limitations under the License.

-- Prepares the egress gateway's catalog as a third tenant of the bundled
-- database, beside kagent and Substrate: one certificate login that owns one
-- schema. The gateway creates its own tables there; its search_path makes the
-- schema the target of unqualified names. Safe to run again.
DO $setup$
BEGIN
    IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'agentgateway_user') THEN
        CREATE ROLE agentgateway_user;
    END IF;
    EXECUTE format('GRANT CONNECT ON DATABASE %I TO agentgateway_user', current_database());
END
$setup$;
ALTER ROLE agentgateway_user WITH LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS PASSWORD NULL;
CREATE SCHEMA IF NOT EXISTS agentgateway AUTHORIZATION agentgateway_user;
ALTER SCHEMA agentgateway OWNER TO agentgateway_user;
REVOKE ALL ON SCHEMA agentgateway FROM PUBLIC;
GRANT USAGE, CREATE ON SCHEMA agentgateway TO agentgateway_user;
ALTER ROLE agentgateway_user SET search_path = agentgateway;
