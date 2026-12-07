// Package migrations embeds the SQL migration files for the kagent database schema
// and provides the runner that applies them at startup.
package migrations

import (
	"embed"

	"github.com/kagent-dev/kagent/go/core/pkg/consts"
)

//go:embed core vector anthropic
var FS embed.FS

// AnthropicSource returns the optional sandbox worker track in the main schema.
func AnthropicSource(schema string) Source {
	if schema == "" {
		schema = consts.DefaultPostgresTableSchema
	}
	return Source{
		Name: "anthropic sandbox adapter", Schema: schema, TrackingTable: "anthropic_schema_migrations",
		FS: FS, Dir: "anthropic",
	}
}
