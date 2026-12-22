package upgradetest

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestNormalizeSchemaDump(t *testing.T) {
	dump := func(schema, token string) string {
		return `--
-- PostgreSQL database dump
--
\restrict ` + token + `
SET statement_timeout = 0;
SELECT pg_catalog.set_config('search_path', '', false);

CREATE SCHEMA ` + schema + `;
CREATE TABLE ` + schema + `.session (
    id text NOT NULL
);
\unrestrict ` + token + `
`
	}
	t.Run("Given dumps of one structure in two schemas, when normalizing them, assert that they compare equal", func(t *testing.T) {
		require.Equal(t, normalizeSchemaDump(dump("kagent", "a1"), "kagent"), normalizeSchemaDump(dump("upgrade_clean_install", "b2"), "upgrade_clean_install"))
		require.Equal(t, "CREATE SCHEMA <schema>;\nCREATE TABLE <schema>.session (\n    id text NOT NULL\n);", normalizeSchemaDump(dump("kagent", "a1"), "kagent"))
	})
	t.Run("Given a literal that contains the schema name, when normalizing, assert that only qualified names change", func(t *testing.T) {
		require.Equal(t, "COMMENT ON TABLE <schema>.agent IS 'api.kagent.dev';", normalizeSchemaDump("COMMENT ON TABLE kagent.agent IS 'api.kagent.dev';", "kagent"))
	})
	t.Run("Given dumps that differ in a column, when normalizing them, assert that they differ", func(t *testing.T) {
		changed := normalizeSchemaDump(dump("kagent", "a1")+"ALTER TABLE kagent.session ADD COLUMN name text;\n", "kagent")
		require.NotEqual(t, normalizeSchemaDump(dump("kagent", "a1"), "kagent"), changed)
	})
}

func TestParseStatus(t *testing.T) {
	t.Run("Given migrate status JSON, when parsing it, assert that tracks keep registration order", func(t *testing.T) {
		sources, err := parseStatus(`{"applied":5,"pending":1,"sources":[{"name":"core","applied":4,"pending":1,"version":4},{"name":"vector","applied":1,"version":1}]}`)
		require.NoError(t, err)
		require.Equal(t, []sourceStatus{{Name: "core", Pending: 1, Version: 4}, {Name: "vector", Version: 1}}, sources)
	})
	t.Run("Given output without tracks, when parsing it, assert that parsing fails", func(t *testing.T) {
		_, err := parseStatus(`{"sources":[]}`)
		require.ErrorContains(t, err, "lists no tracks")
	})
}
