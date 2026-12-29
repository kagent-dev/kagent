package install

import (
	"context"
	"io"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"
	testcontainers "github.com/testcontainers/testcontainers-go"
	tcexec "github.com/testcontainers/testcontainers-go/exec"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/wait"
	"k8s.io/client-go/kubernetes/fake"
	"sigs.k8s.io/yaml"
)

func TestPlanPreparesTheGatewayCatalog(t *testing.T) {
	const (
		certificate = "postgresClients[2]=ate-system/atenet-egress=agentgateway_user"
		controller  = "config.gatewayCatalog.url=https://atenet-egress.ate-system.svc:15000"
	)
	gateway := []string{
		"atenetEgress.catalog.enabled=true",
		"postgres.clientCertificates.enabled=true",
		"atenetEgress.catalog.apiClients.namespace=team",
		"atenetEgress.catalog.apiClients.serviceAccount=existing-controller",
	}
	plan := func(t *testing.T, skipDatabase bool) (podcert, substrate, kagent ChartInstall) {
		t.Helper()
		cfg := testConfig()
		cfg.SkipDatabaseSetup = skipDatabase
		plan, err := NewClient(&recordingRunner{}, fake.NewSimpleClientset()).Plan(t.Context(), cfg)
		require.NoError(t, err)
		releases := map[string]ChartInstall{}
		for _, step := range plan.Steps() {
			if release, ok := step.(ChartInstall); ok {
				releases[release.Release] = release
			}
		}
		return releases[podCertificateRelease], releases[substrateRelease], releases[kagentRelease]
	}

	t.Run("Given an install that sets up the bundled database, when it is planned, assert that the gateway gets a database login certificate, the catalog is enabled and the controller is pointed at it", func(t *testing.T) {
		podcert, substrate, kagent := plan(t, false)

		require.Contains(t, podcert.Chart.Values, certificate)
		require.Subset(t, substrate.Chart.Values, gateway)
		require.Contains(t, kagent.Chart.Values, controller)
	})

	t.Run("Given an install that skips database setup, when it is planned, assert that nothing refers to a catalog the installer did not prepare", func(t *testing.T) {
		podcert, substrate, kagent := plan(t, true)

		require.NotContains(t, strings.Join(podcert.Chart.Values, " "), "agentgateway_user")
		require.NotContains(t, strings.Join(substrate.Chart.Values, " "), "atenetEgress.catalog")
		require.NotContains(t, strings.Join(kagent.Chart.Values, " "), "gatewayCatalog")
	})
}

func TestBundledPostgresAdmitsTheGatewayCatalogLogin(t *testing.T) {
	t.Run("Given the bundled database in namespace demo, when its manifest is rendered, assert that the gateway's login is admitted by certificate and its connection string is in the Substrate namespace", func(t *testing.T) {
		manifest, err := (Postgres{Namespace: "demo", Image: "postgres:18-alpine"}).Manifest()
		require.NoError(t, err)

		require.Contains(t, manifest, "    hostssl kagent kagent_owner_user,kagent_readwrite_user,substrate_owner_user,substrate_readwrite_user,agentgateway_user all cert\n")
		var secret struct {
			Kind     string `json:"kind"`
			Metadata struct {
				Name      string `json:"name"`
				Namespace string `json:"namespace"`
			} `json:"metadata"`
			StringData map[string]string `json:"stringData"`
		}
		for document := range strings.SplitSeq(manifest, "\n---\n") {
			if strings.Contains(document, "name: agentgateway-postgres\n") {
				require.NoError(t, yaml.Unmarshal([]byte(document), &secret))
			}
		}
		require.Equal(t, "Secret", secret.Kind)
		require.Equal(t, "ate-system", secret.Metadata.Namespace)
		require.Equal(t, map[string]string{
			"connectionString": "postgresql://agentgateway_user@kagent-postgresql.demo.svc:5432/kagent?sslmode=verify-full&sslrootcert=/run/servicedns.podcert.ate.dev/trust-bundle.pem&sslcert=/run/postgres.podcert.ate.dev/agentgateway_user.pem&sslkey=/run/postgres.podcert.ate.dev/agentgateway_user.pem",
		}, secret.StringData)
	})
}

// TestGatewayCatalogDatabaseSetup runs the installer's whole setup script as the
// installer does, through psql in the database container, and then signs in as
// the gateway's login.
func TestGatewayCatalogDatabaseSetup(t *testing.T) {
	if testing.Short() {
		t.Skip("skip the PostgreSQL test in short mode")
	}
	ctx := context.Background()
	container, err := tcpostgres.Run(ctx, "pgvector/pgvector:pg18-trixie",
		tcpostgres.WithDatabase("kagent"), tcpostgres.WithUsername("postgres"), tcpostgres.WithPassword("kagent"),
		testcontainers.WithWaitStrategy(wait.ForLog("database system is ready to accept connections").
			WithOccurrence(2).WithStartupTimeout(60*time.Second)))
	require.NoError(t, err)
	t.Cleanup(func() {
		if err := container.Terminate(ctx); err != nil {
			t.Logf("terminate PostgreSQL: %v", err)
		}
	})
	adminURL, err := container.ConnectionString(ctx, "sslmode=disable")
	require.NoError(t, err)
	script := (Postgres{}).SetupScript()
	const scriptPath = "/tmp/install-setup.sql"
	require.NoError(t, container.CopyToContainer(ctx, []byte(script.SQL), scriptPath, 0o600))
	runSetup := func(t *testing.T) {
		t.Helper()
		command := append([]string{"psql", "--no-psqlrc", "--set=ON_ERROR_STOP=1", "--username", "postgres", "--dbname", "kagent"}, script.Args...)
		exitCode, output, err := container.Exec(ctx, append(command, "--file="+scriptPath), tcexec.Multiplexed())
		require.NoError(t, err)
		detail, err := io.ReadAll(output)
		require.NoError(t, err)
		require.Zero(t, exitCode, "psql: %s", detail)
	}
	admin, err := pgx.Connect(ctx, adminURL)
	require.NoError(t, err)
	t.Cleanup(func() { _ = admin.Close(ctx) })
	// The bundled database admits the login by certificate. This container has
	// none, so the test gives the login a password to sign in with.
	signIn := func(t *testing.T) *pgx.Conn {
		t.Helper()
		_, err := admin.Exec(ctx, "ALTER ROLE agentgateway_user PASSWORD 'catalog-test'")
		require.NoError(t, err)
		gatewayURL, err := url.Parse(adminURL)
		require.NoError(t, err)
		gatewayURL.User = url.UserPassword("agentgateway_user", "catalog-test")
		gateway, err := pgx.Connect(ctx, gatewayURL.String())
		require.NoError(t, err)
		t.Cleanup(func() { _ = gateway.Close(ctx) })
		return gateway
	}

	t.Run("Given a new database, when the installer's setup runs, assert that the gateway's login creates its tables in its own schema and reaches no other tenant", func(t *testing.T) {
		runSetup(t)

		gateway := signIn(t)
		_, err := gateway.Exec(ctx, "CREATE TABLE catalog_probe (id text PRIMARY KEY); INSERT INTO catalog_probe VALUES ('gpt-5')")
		require.NoError(t, err, "an unqualified table must land in the login's own schema")
		var schema string
		require.NoError(t, admin.QueryRow(ctx, "SELECT schemaname FROM pg_tables WHERE tablename = 'catalog_probe'").Scan(&schema))
		require.Equal(t, "agentgateway", schema)
		for _, statement := range []string{
			"CREATE TABLE kagent.catalog_probe (id text)",
			"CREATE TABLE substrate.catalog_probe (id text)",
			"CREATE TABLE public.catalog_probe (id text)",
			"SELECT count(*) FROM kagent.schema_migrations",
			"CREATE SCHEMA other_catalog",
			"CREATE ROLE other_login",
		} {
			_, err := gateway.Exec(ctx, statement)
			require.ErrorContains(t, err, "permission denied", statement)
		}
		var canLogin, elevated bool
		require.NoError(t, admin.QueryRow(ctx, "SELECT rolcanlogin, rolsuper OR rolcreatedb OR rolcreaterole OR rolreplication OR rolbypassrls FROM pg_roles WHERE rolname = 'agentgateway_user'").Scan(&canLogin, &elevated))
		require.True(t, canLogin)
		require.False(t, elevated)
		for _, tenant := range []string{"kagent_readwrite_user", "substrate_readwrite_user"} {
			var reaches bool
			require.NoError(t, admin.QueryRow(ctx, "SELECT has_schema_privilege($1, 'agentgateway', 'USAGE')", tenant).Scan(&reaches))
			require.False(t, reaches, "%s must not reach the catalog schema", tenant)
		}
	})

	t.Run("Given a database the gateway has written to, when the installer's setup runs again, assert that the catalog's rows remain and the password is removed", func(t *testing.T) {
		runSetup(t)

		var rows int
		require.NoError(t, admin.QueryRow(ctx, "SELECT count(*) FROM agentgateway.catalog_probe").Scan(&rows))
		require.Equal(t, 1, rows)
		var hasPassword bool
		require.NoError(t, admin.QueryRow(ctx, "SELECT rolpassword IS NOT NULL FROM pg_authid WHERE rolname = 'agentgateway_user'").Scan(&hasPassword))
		require.False(t, hasPassword, "the login authenticates with its certificate only")
	})
}
