package upgradetest

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"sigs.k8s.io/yaml"

	kagentsetup "github.com/kagent-dev/kagent/go/core/pkg/postgressetup"
)

// migrator runs `kagent db migrate` of the release under test as the owner
// login. The CLI knows every migration track of its product, so the scenario
// needs no list of tracks.
type migrator struct {
	cli     string
	urlFile string
}

// sourceStatus is one track in `kagent db migrate status --output json`.
type sourceStatus struct {
	Name    string `json:"name"`
	Pending int    `json:"pending"`
	Version int64  `json:"version"`
}

func newMigrator(t *testing.T, cli, ownerURL string) *migrator {
	t.Helper()
	urlFile := filepath.Join(t.TempDir(), "owner-url")
	require.NoError(t, os.WriteFile(urlFile, []byte(ownerURL), 0o600))
	return &migrator{cli: cli, urlFile: urlFile}
}

// run runs a `db migrate` subcommand against the tables in schema.
func (m *migrator) run(t *testing.T, schema string, args ...string) string {
	t.Helper()
	config, err := yaml.Marshal(map[string]any{"database": map[string]any{
		"schema": schema,
		"owner":  map[string]string{"urlFile": m.urlFile, "role": kagentsetup.OwnerRole},
	}})
	require.NoError(t, err)
	path := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(path, config, 0o600))
	return run(t, 10*time.Minute, "", m.cli, append([]string{"--config", path, "db", "migrate"}, args...)...)
}

// status returns each track in registration order.
func (m *migrator) status(t *testing.T, schema string) []sourceStatus {
	t.Helper()
	sources, err := parseStatus(m.run(t, schema, "status", "--output", "json"))
	require.NoError(t, err)
	return sources
}

func parseStatus(out string) ([]sourceStatus, error) {
	var status struct {
		Sources []sourceStatus `json:"sources"`
	}
	if err := json.Unmarshal([]byte(out), &status); err != nil {
		return nil, fmt.Errorf("parse migrate status %q: %w", out, err)
	}
	if len(status.Sources) == 0 {
		return nil, fmt.Errorf("migrate status lists no tracks: %q", out)
	}
	return status.Sources, nil
}

// rollBack moves each track to its recorded version, latest registered track
// first, because later tracks can depend on earlier ones.
func (m *migrator) rollBack(t *testing.T, schema string, recorded []sourceStatus) {
	t.Helper()
	for _, source := range slices.Backward(recorded) {
		m.run(t, schema, "goto", strconv.FormatInt(source.Version, 10), "--source", source.Name)
	}
}
