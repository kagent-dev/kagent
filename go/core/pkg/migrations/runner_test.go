package migrations

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	testcontainers "github.com/testcontainers/testcontainers-go"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/kagent-dev/kagent/go/core/pkg/postgres"
)

var twoMigrationFS = fstest.MapFS{
	"migrations/000001_create.sql": {Data: migrationSQL(
		"CREATE TABLE migration_test (id bigint PRIMARY KEY);",
		"DROP TABLE IF EXISTS migration_test;",
	)},
	"migrations/000002_alter.sql": {Data: migrationSQL(
		"ALTER TABLE migration_test ADD COLUMN name text;",
		"ALTER TABLE migration_test DROP COLUMN IF EXISTS name;",
	)},
}

func migrationSQL(up, down string) []byte {
	return []byte("-- +goose Up\n" + up + "\n\n-- +goose Down\n" + down + "\n")
}

func testSource(fsys fstest.MapFS) Source {
	return Source{
		Name:          "test",
		Schema:        "public",
		TrackingTable: "test_schema_migrations",
		FS:            fsys,
		Dir:           "migrations",
	}
}

// startTestDB returns the URL of a new PostgreSQL database and a pool
// configuration that connects to it as the superuser.
func startTestDB(t *testing.T) (string, *pgxpool.Config) {
	t.Helper()
	if testing.Short() {
		t.Skip("skip the PostgreSQL test in short mode")
	}
	ctx := context.Background()
	container, err := tcpostgres.Run(ctx,
		"pgvector/pgvector:pg18-trixie",
		tcpostgres.WithDatabase("kagent_test"),
		tcpostgres.WithUsername("postgres"),
		tcpostgres.WithPassword("kagent"),
		testcontainers.WithWaitStrategy(
			wait.ForLog("database system is ready to accept connections").
				WithOccurrence(2).
				WithStartupTimeout(60*time.Second),
		),
	)
	if err != nil {
		t.Fatalf("start PostgreSQL: %v", err)
	}
	t.Cleanup(func() {
		if err := container.Terminate(ctx); err != nil {
			t.Logf("terminate PostgreSQL: %v", err)
		}
	})
	dsn, err := container.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		t.Fatalf("get PostgreSQL URL: %v", err)
	}
	execSQL(t, dsn, "CREATE EXTENSION vector WITH SCHEMA public")
	return dsn, testConfig(t, dsn, "postgres")
}

func testConfig(t *testing.T, dsn, role string) *pgxpool.Config {
	t.Helper()
	config, err := postgres.PoolConfig(dsn, role)
	if err != nil {
		t.Fatal(err)
	}
	return config
}

func execSQL(t *testing.T, dsn, statement string, args ...any) {
	t.Helper()
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(context.Background(), statement, args...); err != nil {
		t.Fatalf("execute SQL: %v", err)
	}
}

func testTableExists(t *testing.T, dsn, table string) bool {
	t.Helper()
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var exists bool
	if err := db.QueryRowContext(context.Background(), "SELECT to_regclass($1) IS NOT NULL", table).Scan(&exists); err != nil {
		t.Fatal(err)
	}
	return exists
}

func testExtensionExists(t *testing.T, dsn, extension string) bool {
	t.Helper()
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var exists bool
	if err := db.QueryRowContext(context.Background(), "SELECT EXISTS(SELECT 1 FROM pg_extension WHERE extname = $1)", extension).Scan(&exists); err != nil {
		t.Fatal(err)
	}
	return exists
}

func testColumnExists(t *testing.T, dsn, table, column string) bool {
	t.Helper()
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var exists bool
	err = db.QueryRowContext(context.Background(), `
		SELECT EXISTS(
			SELECT 1 FROM information_schema.columns
			WHERE table_schema = current_schema() AND table_name = $1 AND column_name = $2
		)`, table, column).Scan(&exists)
	if err != nil {
		t.Fatal(err)
	}
	return exists
}

// testRowCount counts the rows of a table the test names itself.
func testRowCount(t *testing.T, dsn, table string) int {
	t.Helper()
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var count int
	if err := db.QueryRowContext(context.Background(), "SELECT count(*) FROM "+pgx.Identifier{table}.Sanitize()).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func testVersions(t *testing.T, dsn, table string) []int64 {
	t.Helper()
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rows, err := db.QueryContext(context.Background(), "SELECT version_id FROM "+quoteIdentifier(table)+" WHERE is_applied ORDER BY version_id")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var versions []int64
	for rows.Next() {
		var version int64
		if err := rows.Scan(&version); err != nil {
			t.Fatal(err)
		}
		versions = append(versions, version)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return versions
}

func TestRunUpAndDown(t *testing.T) {
	dsn, config := startTestDB(t)
	source := testSource(twoMigrationFS)

	if err := RunUp(context.Background(), config, []Source{source}); err != nil {
		t.Fatalf("RunUp: %v", err)
	}
	if !testTableExists(t, dsn, "migration_test") {
		t.Fatal("migration_test does not exist")
	}
	if !testColumnExists(t, dsn, "migration_test", "name") {
		t.Fatal("migration_test.name does not exist")
	}
	if got := testVersions(t, dsn, source.TrackingTable); !slices.Equal(got, []int64{0, 1, 2}) {
		t.Fatalf("versions = %v", got)
	}
	if err := VerifyMigrated(context.Background(), config, []Source{source}); err != nil {
		t.Fatalf("VerifyMigrated: %v", err)
	}

	if err := WithProvider(context.Background(), config, source, func(provider *goose.Provider) error {
		_, err := provider.DownTo(context.Background(), 0)
		return err
	}); err != nil {
		t.Fatalf("DownTo: %v", err)
	}
	if testTableExists(t, dsn, "migration_test") {
		t.Fatal("migration_test still exists")
	}
	if got := testVersions(t, dsn, source.TrackingTable); !slices.Equal(got, []int64{0}) {
		t.Fatalf("versions after down = %v", got)
	}
}

func TestRunUpAsStableRole(t *testing.T) {
	dsn, _ := startTestDB(t)
	execSQL(t, dsn, `
		CREATE ROLE kagent_app NOLOGIN;
		CREATE ROLE kagent_login LOGIN PASSWORD 'rotating-password';
		GRANT kagent_app TO kagent_login;
		GRANT USAGE, CREATE ON SCHEMA public TO kagent_app`)
	t.Cleanup(func() {
		execSQL(t, dsn, `
			DROP TABLE IF EXISTS migration_test, test_schema_migrations;
			REVOKE ALL ON SCHEMA public FROM kagent_app;
			DROP ROLE IF EXISTS kagent_login;
			DROP ROLE IF EXISTS kagent_app`)
	})

	loginURL, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	loginURL.User = url.UserPassword("kagent_login", "rotating-password")
	query := loginURL.Query()
	query.Set("pool_max_conns", "4")
	loginURL.RawQuery = query.Encode()
	if err := RunUp(t.Context(), testConfig(t, loginURL.String(), "kagent_app"), []Source{testSource(twoMigrationFS)}); err != nil {
		t.Fatal(err)
	}
	if err := VerifyMigrated(t.Context(), testConfig(t, loginURL.String(), "kagent_app"), []Source{testSource(twoMigrationFS)}); err != nil {
		t.Fatal(err)
	}

	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var owner string
	if err := db.QueryRowContext(t.Context(), `SELECT pg_get_userbyid(relowner) FROM pg_class WHERE oid = 'migration_test'::regclass`).Scan(&owner); err != nil {
		t.Fatal(err)
	}
	if owner != "kagent_app" {
		t.Fatalf("migration table owner = %q, want kagent_app", owner)
	}
}

func TestCustomSchemaUsesConfiguredVectorSchema(t *testing.T) {
	dsn, _ := startTestDB(t)
	execSQL(t, dsn, `DROP EXTENSION vector; CREATE SCHEMA extensions; CREATE EXTENSION vector WITH SCHEMA extensions`)
	sources := BuiltinSourcesInSchema(true, "tenant_one", "extensions")
	migrationURL, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	query := migrationURL.Query()
	query.Set("pool_max_conns", "4")
	migrationURL.RawQuery = query.Encode()
	if err := RunUp(t.Context(), testConfig(t, migrationURL.String(), "postgres"), sources); err != nil {
		t.Fatal(err)
	}
	if err := VerifyMigrated(t.Context(), testConfig(t, migrationURL.String(), "postgres"), sources); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"memory", coreTrackingTable, vectorTrackingTable} {
		if !testTableExists(t, dsn, "tenant_one."+table) {
			t.Fatalf("%s was not created in tenant_one", table)
		}
		if testTableExists(t, dsn, "public."+table) || testTableExists(t, dsn, "extensions."+table) {
			t.Fatalf("%s was created outside tenant_one", table)
		}
	}
}

func TestCustomSchemaMustBeAccessible(t *testing.T) {
	dsn, _ := startTestDB(t)
	execSQL(t, dsn, `CREATE SCHEMA locked; REVOKE ALL ON SCHEMA locked FROM PUBLIC; CREATE ROLE blocked NOLOGIN`)
	source := testSource(twoMigrationFS)
	source.Schema = "locked"
	if err := RunUp(t.Context(), testConfig(t, dsn, "blocked"), []Source{source}); err == nil || !strings.Contains(err.Error(), `migration schema "locked" is not accessible`) {
		t.Fatalf("RunUp error = %v", err)
	}
	if testTableExists(t, dsn, "public."+source.TrackingTable) || testTableExists(t, dsn, "public.migration_test") {
		t.Fatal("migration wrote into public")
	}
}

func TestPgvectorSchemaMismatchFailsBeforeMigrations(t *testing.T) {
	dsn, config := startTestDB(t)
	sources := BuiltinSourcesInSchema(true, "tenant_one", "extensions")
	if err := RunUp(t.Context(), config, sources); err == nil || !strings.Contains(err.Error(), `installed in schema "public", expected "extensions"`) {
		t.Fatalf("RunUp error = %v", err)
	}
	if err := VerifyMigrated(t.Context(), config, sources); err == nil || !strings.Contains(err.Error(), `installed in schema "public", expected "extensions"`) {
		t.Fatalf("VerifyMigrated error = %v", err)
	}
	if testTableExists(t, dsn, "tenant_one."+coreTrackingTable) {
		t.Fatal("core migration ran before the pgvector schema precheck")
	}
}

func TestBuiltinMigrationsRoundTrip(t *testing.T) {
	dsn, config := startTestDB(t)
	sources := BuiltinSourcesInSchema(true, "public", "public")

	if err := RunUp(context.Background(), config, sources); err != nil {
		t.Fatalf("initial RunUp: %v", err)
	}
	if err := VerifyMigrated(context.Background(), config, sources); err != nil {
		t.Fatalf("initial VerifyMigrated: %v", err)
	}
	for _, source := range sources {
		expected := []int64{0, 1}
		if source.Name == "core" {
			expected = append(expected, 2, 3, 4, 5, 6, 7, 8, 9, 10)
		}
		if versions := testVersions(t, dsn, source.TrackingTable); !slices.Equal(versions, expected) {
			t.Fatalf("%s versions = %v, want %v", source.Name, versions, expected)
		}
	}
	if !testColumnExists(t, dsn, "runtime_revision", "token_passthrough_targets") || !testColumnExists(t, dsn, "agent_runtime_revision", "token_passthrough_targets") {
		t.Fatal("runtime and agent revisions must expose passthrough targets")
	}
	for _, table := range []string{"agent_definition", "sandbox_template_definition"} {
		if !testColumnExists(t, dsn, table, "grant_destinations") || !testColumnExists(t, dsn, table, "grant_credentials") {
			t.Fatalf("%s source grants are missing", table)
		}
	}
	if !testColumnExists(t, dsn, "session", "deletion_reason") {
		t.Fatal("session deletion reason is missing")
	}
	// Given all built-in migrations, when upgrading, assert that sessions can record idle suspension.
	for _, column := range []string{"quiescence_requested_at", "quiescence_executor_id", "quiescence_executor_expires_at"} {
		if !testColumnExists(t, dsn, "session", column) {
			t.Fatalf("session %s is missing", column)
		}
	}
	// Given all built-in migrations, when upgrading, assert that a Session upgrade can pin its target.
	if !testColumnExists(t, dsn, "runtime_instance", "target_revision") {
		t.Fatal("runtime instance target revision is missing")
	}
	// Given all built-in migrations, when upgrading, assert that handoff state can be persisted.
	if !testTableExists(t, dsn, "push_signing_state") {
		t.Fatal("push signing state is missing")
	}
	execSQL(t, dsn, `INSERT INTO push_signing_state (issuer, last_activated_key_id) VALUES ('issuer', 'key')`)
	// Given all built-in migrations, when upgrading, assert that an access request, its report, and a report without a request persist.
	execSQL(t, dsn, `INSERT INTO access_request (id, agent_uid, agent_namespace, agent_name, kind, key, opening_session_id, created_at)
        VALUES ('00000000-0000-0000-0000-000000000010', 'agent-uid', 'default', 'agent', 'egress', 'https://api.github.com:443', '00000000-0000-0000-0000-000000000011', now())`)
	execSQL(t, dsn, `INSERT INTO blocker_report (id, access_request_id, session_id, creator, target, action, error, reason, created_at)
        VALUES ('00000000-0000-0000-0000-000000000012', '00000000-0000-0000-0000-000000000010', '00000000-0000-0000-0000-000000000011', 'user', 'target', 'curl target', 'error', 'reason', now()),
               ('00000000-0000-0000-0000-000000000013', NULL, '00000000-0000-0000-0000-000000000011', 'user', 'pods/team-a', 'kubectl get pods -n team-a', 'error', 'reason', now())`)
	if !testTableExists(t, dsn, "agent_definition") || testTableExists(t, dsn, "agent_template_harness_pair") {
		t.Fatal("initial migration must create explicit Agent definitions without legacy pairs")
	}
	// The conversation is the public context; history remains private.
	contextID := "00000000-0000-0000-0000-000000000002"
	sessionID := "00000000-0000-0000-0000-000000000002"
	historyID := "00000000-0000-0000-0000-000000000003"
	execSQL(t, dsn, "INSERT INTO a2a_context (id, context_id) VALUES ($1, $2)", historyID, contextID)
	execSQL(t, dsn, `WITH created AS (INSERT INTO runtime_instance (id, kind, user_id, request_id, state, operation)
        VALUES ($1, 'agent', 'user', 'request', 'RUNTIME_STATE_READY', 'RUNTIME_OPERATION_NONE') RETURNING id)
        INSERT INTO session (id, data, context_id, history_id) SELECT id, $2, $3, $4 FROM created`, sessionID, []byte{}, contextID, historyID)
	execSQL(t, dsn, `INSERT INTO session_egress_grant (session_id, origin, created_at)
        VALUES ($1, 'https://example.com:443', now())`, sessionID)
	sandboxID := "00000000-0000-0000-0000-000000000005"
	execSQL(t, dsn, `WITH created AS (INSERT INTO runtime_instance (id, kind, user_id, request_id, state, operation)
        VALUES ($1, 'sandbox', 'user', 'request', 'RUNTIME_STATE_CREATING', 'RUNTIME_OPERATION_CREATE') RETURNING id)
        INSERT INTO sandbox (id, namespace, sandbox_template_name, revision_receipt, request_hash, expires_at, data)
        SELECT id, 'default', 'scratch', 'revision', $2, NOW() + interval '1 hour', $3 FROM created`, sandboxID, make([]byte, 32), []byte{})
	execSQL(t, dsn, "INSERT INTO session_task (history_id, id, state, data) VALUES ($1, 'task', 'TASK_STATE_INPUT_REQUIRED', $2)", historyID, []byte{})
	scheduleID := "00000000-0000-0000-0000-000000000003"
	executionID := "00000000-0000-0000-0000-000000000004"
	execSQL(t, dsn, `INSERT INTO scheduled_run (id, creator, request_id, request_hash, data)
        VALUES ($1, 'user', 'schedule', $2, $3)`, scheduleID, make([]byte, 32), []byte{})
	execSQL(t, dsn, `INSERT INTO scheduled_run_execution (id, scheduled_run_id, manual_request_id, session_id, data, deadline)
        VALUES ($1, $2, 'manual', $3, $4, statement_timestamp() + interval '1 minute')`, executionID, scheduleID, sessionID, []byte{})
	for _, source := range slices.Backward(sources) {
		if err := WithProvider(context.Background(), config, source, func(provider *goose.Provider) error {
			_, err := provider.DownTo(context.Background(), 0)
			return err
		}); err != nil {
			t.Fatalf("down %s: %v", source.Name, err)
		}
	}
	if !testExtensionExists(t, dsn, "vector") {
		t.Fatal("the vector down migration removed the shared extension")
	}
	// When rolling migrations down, assert that the new table is removed.
	if testTableExists(t, dsn, "push_signing_state") {
		t.Fatal("push signing state survived down migration")
	}
	if testTableExists(t, dsn, "access_request") || testTableExists(t, dsn, "blocker_report") {
		t.Fatal("access request tables survived down migration")
	}
	if testTableExists(t, dsn, "session_egress_grant") {
		t.Fatal("session egress grants survived down migration")
	}
	if err := RunUp(context.Background(), config, sources); err != nil {
		t.Fatalf("second RunUp: %v", err)
	}
	if err := VerifyMigrated(context.Background(), config, sources); err != nil {
		t.Fatalf("second VerifyMigrated: %v", err)
	}
}

func TestUpgradeRemovesSharesOfTheLiveConversation(t *testing.T) {
	// Given a share made before shares held a copy of the conversation.
	const lastVersionWithLiveShares = 7
	dsn, config := startTestDB(t)
	sources := BuiltinSourcesInSchema(false, "public", "public")
	core := sources[slices.IndexFunc(sources, func(source Source) bool { return source.Name == "core" })]
	if err := WithProvider(context.Background(), config, core, func(provider *goose.Provider) error {
		_, err := provider.UpTo(context.Background(), lastVersionWithLiveShares)
		return err
	}); err != nil {
		t.Fatalf("migrate to version %d: %v", lastVersionWithLiveShares, err)
	}
	sessionID := "00000000-0000-0000-0000-000000000002"
	historyID := "00000000-0000-0000-0000-000000000003"
	execSQL(t, dsn, "INSERT INTO a2a_context (id, context_id) VALUES ($1, $2)", historyID, sessionID)
	execSQL(t, dsn, `WITH created AS (INSERT INTO runtime_instance (id, kind, user_id, request_id, state, operation)
        VALUES ($1, 'agent', 'user', 'request', 'RUNTIME_STATE_READY', 'RUNTIME_OPERATION_NONE') RETURNING id)
        INSERT INTO session (id, data, context_id, history_id) SELECT id, $2, $3, $4 FROM created`, sessionID, []byte{}, sessionID, historyID)
	execSQL(t, dsn, `INSERT INTO session_share (id, session_id, token_hash, data) VALUES ($1, $2, $3, $4)`,
		"00000000-0000-0000-0000-000000000004", sessionID, []byte("digest"), []byte{})

	// When the database is upgraded.
	if err := RunUp(context.Background(), config, sources); err != nil {
		t.Fatalf("RunUp: %v", err)
	}

	// Assert that the share is removed and its Session is kept.
	if shares := testRowCount(t, dsn, "session_share"); shares != 0 {
		t.Fatalf("session_share rows = %d, want 0", shares)
	}
	if sessions := testRowCount(t, dsn, "session"); sessions != 1 {
		t.Fatalf("session rows = %d, want 1", sessions)
	}
}

func TestMigrationIsAtomic(t *testing.T) {
	dsn, config := startTestDB(t)
	source := testSource(fstest.MapFS{
		"migrations/000001_fail.sql": {Data: migrationSQL(
			"CREATE TABLE partial_result (id bigint); ALTER TABLE missing_table ADD COLUMN value text;",
			"DROP TABLE IF EXISTS partial_result;",
		)},
	})

	err := RunUp(context.Background(), config, []Source{source})
	if err == nil {
		t.Fatal("RunUp succeeded")
	}
	if testTableExists(t, dsn, "partial_result") {
		t.Fatal("the failed migration left partial_result")
	}
	if got := testVersions(t, dsn, source.TrackingTable); !slices.Equal(got, []int64{0}) {
		t.Fatalf("versions = %v", got)
	}
}

func TestConcurrentRunUp(t *testing.T) {
	_, config := startTestDB(t)
	source := testSource(twoMigrationFS)
	start := make(chan struct{})
	errs := make(chan error, 2)
	for range 2 {
		go func() {
			<-start
			errs <- RunUp(context.Background(), config, []Source{source})
		}()
	}
	close(start)
	for range 2 {
		if err := <-errs; err != nil {
			t.Fatalf("RunUp: %v", err)
		}
	}
	if err := VerifyMigrated(context.Background(), config, []Source{source}); err != nil {
		t.Fatalf("VerifyMigrated: %v", err)
	}
}

func TestConcurrentRunUpCreatesMissingSchemaOnce(t *testing.T) {
	dsn, config := startTestDB(t)
	source := testSource(twoMigrationFS)
	source.Schema = "created_concurrently"
	const runs = 4
	start := make(chan struct{})
	errs := make(chan error, runs)
	for range runs {
		go func() {
			<-start
			errs <- RunUp(context.Background(), config, []Source{source})
		}()
	}
	close(start)
	for range runs {
		if err := <-errs; err != nil {
			t.Fatalf("RunUp: %v", err)
		}
	}
	if !testTableExists(t, dsn, "created_concurrently.migration_test") {
		t.Fatal("migrations did not run in the created schema")
	}
}

func TestRunUpContinuesAfterLaterSourceFailure(t *testing.T) {
	dsn, config := startTestDB(t)
	first := testSource(fstest.MapFS{
		"first/000001_initial.sql": {Data: migrationSQL(
			"CREATE TABLE first_result (id bigint);",
			"DROP TABLE IF EXISTS first_result;",
		)},
	})
	first.Name = "first"
	first.Dir = "first"
	first.TrackingTable = "first_schema_migrations"
	second := testSource(fstest.MapFS{
		"second/000001_initial.sql": {Data: migrationSQL(
			"CREATE TABLE partial_second_result (id bigint); ALTER TABLE missing_table ADD COLUMN value text;",
			"DROP TABLE IF EXISTS partial_second_result;",
		)},
	})
	second.Name = "second"
	second.Dir = "second"
	second.TrackingTable = "second_schema_migrations"

	if err := RunUp(context.Background(), config, []Source{first, second}); err == nil {
		t.Fatal("RunUp succeeded")
	}
	if !testTableExists(t, dsn, "first_result") {
		t.Fatal("the completed first source was reversed")
	}
	if testTableExists(t, dsn, "partial_second_result") {
		t.Fatal("the failed second source left a partial result")
	}

	second.FS = fstest.MapFS{
		"second/000001_initial.sql": {Data: migrationSQL(
			"CREATE TABLE second_result (id bigint);",
			"DROP TABLE IF EXISTS second_result;",
		)},
	}
	if err := RunUp(context.Background(), config, []Source{first, second}); err != nil {
		t.Fatalf("second RunUp: %v", err)
	}
	if !testTableExists(t, dsn, "second_result") {
		t.Fatal("the second source did not continue")
	}
}

func TestRunUpRejectsOldTrackingTable(t *testing.T) {
	dsn, config := startTestDB(t)
	source := testSource(fstest.MapFS{
		"migrations/000001_initial.sql": {Data: migrationSQL(
			"CREATE TABLE baseline_ran (id bigint);",
			"DROP TABLE IF EXISTS baseline_ran;",
		)},
	})
	execSQL(t, dsn, "CREATE TABLE "+quoteIdentifier(source.TrackingTable)+" (version bigint PRIMARY KEY, dirty boolean NOT NULL)")
	execSQL(t, dsn, "INSERT INTO "+quoteIdentifier(source.TrackingTable)+" (version, dirty) VALUES (19, false)")

	if err := RunUp(context.Background(), config, []Source{source}); err == nil || !strings.Contains(err.Error(), "new PostgreSQL database") {
		t.Fatalf("RunUp error = %v", err)
	}
	if testTableExists(t, dsn, "baseline_ran") {
		t.Fatal("the baseline ran against an old tracking table")
	}
}

func TestPrechecksRunBeforeMigrations(t *testing.T) {
	dsn, config := startTestDB(t)
	first := testSource(twoMigrationFS)
	second := testSource(fstest.MapFS{
		"other/000001_initial.sql": {Data: migrationSQL("SELECT 1;", "SELECT 1;")},
	})
	second.Name = "other"
	second.Dir = "other"
	second.TrackingTable = "other_schema_migrations"
	second.PreCheck = func(context.Context, *pgxpool.Pool) error { return errors.New("blocked") }

	err := RunUp(context.Background(), config, []Source{first, second})
	if err == nil || !strings.Contains(err.Error(), "blocked") {
		t.Fatalf("RunUp error = %v", err)
	}
	if testTableExists(t, dsn, first.TrackingTable) || testTableExists(t, dsn, "migration_test") {
		t.Fatal("the first source changed the database before preflight failed")
	}
}

func TestRunUpAllowsDatabaseAhead(t *testing.T) {
	dsn, config := startTestDB(t)
	source := testSource(fstest.MapFS{
		"migrations/000001_initial.sql": {Data: migrationSQL("SELECT 1;", "SELECT 1;")},
	})
	if err := RunUp(context.Background(), config, []Source{source}); err != nil {
		t.Fatal(err)
	}
	execSQL(t, dsn, "INSERT INTO "+quoteIdentifier(source.TrackingTable)+" (version_id, is_applied) VALUES (2, true)")
	if err := RunUp(context.Background(), config, []Source{source}); err != nil {
		t.Fatalf("RunUp: %v", err)
	}
	if err := VerifyMigrated(context.Background(), config, []Source{source}); err != nil {
		t.Fatalf("VerifyMigrated: %v", err)
	}
}

func TestMigrationFileValidation(t *testing.T) {
	tests := []struct {
		name string
		file string
		body string
		want string
	}{
		{name: "valid", body: "-- +goose Up\nSELECT 1;\n-- +goose Down\nSELECT 1;"},
		{name: "missing up", body: "-- +goose Down\nSELECT 1;", want: "no Goose Up"},
		{name: "missing down", body: "-- +goose Up\nSELECT 1;", want: "no Goose Down"},
		{name: "no transaction", body: "-- +goose NO TRANSACTION\n-- +goose Up\nSELECT 1;\n-- +goose Down\nSELECT 1;", want: "disables transactions"},
		{name: "no transaction with extra spacing", body: "-- +goose   NO TRANSACTION\n-- +goose Up\nSELECT 1;\n-- +goose Down\nSELECT 1;", want: "disables transactions"},
		{name: "down text in SQL", body: "-- +goose Up\nSELECT '-- +goose Down';", want: "no Goose Down"},
		{name: "legacy up file", file: "000001_test.up.sql", body: "-- +goose Up\nSELECT 1;\n-- +goose Down\nSELECT 1;", want: "invalid migration file"},
		{name: "legacy down file", file: "000001_test.down.sql", body: "-- +goose Up\nSELECT 1;\n-- +goose Down\nSELECT 1;", want: "invalid migration file"},
		{name: "no migrations", file: "README.md", want: "has no migrations"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			file := tt.file
			if file == "" {
				file = "000001_test.sql"
			}
			source := testSource(fstest.MapFS{
				"migrations/" + file: {Data: []byte(tt.body)},
			})
			_, err := Versions(source)
			if tt.want == "" && err != nil {
				t.Fatalf("Versions: %v", err)
			}
			if tt.want != "" && (err == nil || !strings.Contains(err.Error(), tt.want)) {
				t.Fatalf("Versions error = %v", err)
			}
		})
	}
}

func TestMigrationVersionsFromRoot(t *testing.T) {
	source := testSource(fstest.MapFS{
		"000001_test.sql": {Data: migrationSQL("SELECT 1;", "SELECT 1;")},
	})
	source.Dir = "."
	if _, err := Versions(source); err != nil {
		t.Fatal(err)
	}
}

func TestValidateSources(t *testing.T) {
	valid := testSource(twoMigrationFS)
	if err := validateSources([]Source{valid}); err != nil {
		t.Fatalf("validateSources: %v", err)
	}

	tests := []Source{
		{Name: "", Schema: valid.Schema, TrackingTable: valid.TrackingTable, FS: valid.FS, Dir: valid.Dir},
		{Name: "test", Schema: valid.Schema, TrackingTable: "Bad-Table", FS: valid.FS, Dir: valid.Dir},
		{Name: "test", Schema: "Bad-Schema", TrackingTable: valid.TrackingTable, FS: valid.FS, Dir: valid.Dir},
		{Name: "test", VectorSchema: "public", TrackingTable: valid.TrackingTable, FS: valid.FS, Dir: valid.Dir},
		{Name: "test", Schema: valid.Schema, VectorSchema: "Bad-Schema", TrackingTable: valid.TrackingTable, FS: valid.FS, Dir: valid.Dir},
	}
	for _, source := range tests {
		if err := validateSources([]Source{source}); err == nil {
			t.Fatalf("validateSources(%+v) succeeded", source)
		}
	}

	other := valid
	other.Name = "other"
	if err := validateSources([]Source{valid, other}); err == nil {
		t.Fatal("validateSources accepted a collision")
	}
}

func TestBuiltinTrackingTables(t *testing.T) {
	sources := BuiltinSources(true)
	if len(sources) != 2 {
		t.Fatalf("sources = %d", len(sources))
	}
	if sources[0].TrackingTable != coreTrackingTable {
		t.Fatalf("core source = %+v", sources[0])
	}
	if sources[1].TrackingTable != vectorTrackingTable {
		t.Fatalf("vector source = %+v", sources[1])
	}
	if sources[0].Schema != "kagent" || sources[1].VectorSchema != "extensions" {
		t.Fatalf("default schemas = %q, %q", sources[0].Schema, sources[1].VectorSchema)
	}
}

func TestBuiltinSourcesInSchema(t *testing.T) {
	sources := BuiltinSourcesInSchema(true, "tenant_schema", "shared_extensions")
	for _, source := range sources {
		if source.Schema != "tenant_schema" {
			t.Fatalf("source %q schema = %q", source.Name, source.Schema)
		}
		if source.VectorSchema != "shared_extensions" {
			t.Fatalf("source %q vector schema = %q", source.Name, source.VectorSchema)
		}
	}
	defaults := BuiltinSourcesInSchema(true, "", "")
	if defaults[0].Schema != "kagent" || defaults[1].VectorSchema != "extensions" {
		t.Fatalf("default schemas = %q, %q", defaults[0].Schema, defaults[1].VectorSchema)
	}
}

func TestSourceConfig(t *testing.T) {
	base := testConfig(t, "postgres://u:p@host/db?sslmode=disable&pool_max_conns=8&kagent.vector_schema=other", "u")
	source := testSource(twoMigrationFS)
	source.Schema = "tenant_1"
	source.VectorSchema = "extensions"

	config := sourceConfig(base, source)
	params := config.ConnConfig.RuntimeParams
	if params["search_path"] != `"tenant_1"` || params["kagent.vector_schema"] != "extensions" || config.MaxConns != 2 {
		t.Fatalf("source config params = %v, max conns = %d", params, config.MaxConns)
	}
	if _, ok := base.ConnConfig.RuntimeParams["search_path"]; ok || base.ConnConfig.RuntimeParams["kagent.vector_schema"] != "other" || base.MaxConns != 8 {
		t.Fatalf("base config changed: params = %v, max conns = %d", base.ConnConfig.RuntimeParams, base.MaxConns)
	}
}

func TestAdvisoryLockIDIsStable(t *testing.T) {
	if got := advisoryLockID("kagent_test", "public", "schema_migrations"); got != 4022843769 {
		t.Fatalf("lock ID = %d", got)
	}
}

func TestEmptySources(t *testing.T) {
	if err := RunUp(context.Background(), nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := VerifyMigrated(context.Background(), nil, nil); err != nil {
		t.Fatal(err)
	}
}

func TestSessionQuiescenceDownReleasesMirroredClaims(t *testing.T) {
	dsn, config := startTestDB(t)
	sources := BuiltinSourcesInSchema(true, "public", "public")
	if err := RunUp(context.Background(), config, sources); err != nil {
		t.Fatalf("RunUp: %v", err)
	}
	// Given a claim a new controller mirrored onto a task event, and a claim an
	// older controller made on another session's task event.
	mirrored, legacy := uuid.NewString(), uuid.NewString()
	for i, claim := range []struct {
		executor        string
		sessionExecutor bool
	}{{mirrored, true}, {legacy, false}} {
		id := fmt.Sprintf("00000000-0000-0000-0000-00000000001%d", i)
		history := fmt.Sprintf("00000000-0000-0000-0000-00000000002%d", i)
		execSQL(t, dsn, "INSERT INTO a2a_context (id, context_id) VALUES ($1, $2)", history, id)
		execSQL(t, dsn, `WITH created AS (INSERT INTO runtime_instance (id, kind, user_id, request_id, state, operation)
			VALUES ($1::uuid, 'agent', 'user', $1::text, 'RUNTIME_STATE_READY', 'RUNTIME_OPERATION_NONE') RETURNING id)
			INSERT INTO session (id, data, context_id, history_id) SELECT id, $2, $1::uuid, $3 FROM created`, id, []byte{}, history)
		execSQL(t, dsn, `INSERT INTO session_task_event (history_id, task_id, data, quiescence_pending, quiescence_executor_id)
			VALUES ($1, 'task', $2, TRUE, $3)`, history, []byte{}, claim.executor)
		if claim.sessionExecutor {
			execSQL(t, dsn, `UPDATE session SET quiescence_requested_at = now(), quiescence_executor_id = $2,
				quiescence_executor_expires_at = now() + INTERVAL '2 minutes' WHERE id = $1`, id, claim.executor)
		}
	}

	// When migration 5 is rolled back.
	for _, source := range sources {
		if source.Name != "core" {
			continue
		}
		if err := WithProvider(context.Background(), config, source, func(provider *goose.Provider) error {
			_, err := provider.DownTo(context.Background(), 4)
			return err
		}); err != nil {
			t.Fatalf("DownTo 4: %v", err)
		}
	}

	// Then older controllers can claim the mirrored request, and keep their own.
	if testColumnExists(t, dsn, "session", "quiescence_executor_id") {
		t.Fatal("session quiescence columns survived the down migration")
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	claims := map[string]bool{}
	rows, err := db.QueryContext(context.Background(), `SELECT quiescence_executor_id::text FROM session_task_event WHERE quiescence_pending AND quiescence_executor_id IS NOT NULL`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var executor string
		if err := rows.Scan(&executor); err != nil {
			t.Fatal(err)
		}
		claims[executor] = true
	}
	if claims[mirrored] || !claims[legacy] || len(claims) != 1 {
		t.Fatalf("claims after down = %v, want only the older controller's %s", claims, legacy)
	}
}
