package upgradetest

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	substratesetup "go.ate.dev/substrate/pkg/postgressetup"

	"github.com/kagent-dev/kagent/go/core/pkg/install"
	kagentsetup "github.com/kagent-dev/kagent/go/core/pkg/postgressetup"
)

// The scenario runs its own PostgreSQL, as a customer with an external
// database does, so `kagent db migrate` can log in with a password.
const (
	databaseNamespace = "kagent-upgrade-db"
	databaseService   = "kagent-upgrade-postgresql"
	databaseName      = "kagent"
	substrateNS       = "ate-system"
)

const databaseManifest = `apiVersion: v1
kind: Namespace
metadata:
  name: ${DB_NAMESPACE}
---
apiVersion: v1
kind: Secret
metadata:
  name: ${DB_SERVICE}
  namespace: ${DB_NAMESPACE}
stringData:
  password: ${PASSWORD}
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: ${DB_SERVICE}
  namespace: ${DB_NAMESPACE}
spec:
  replicas: 1
  selector:
    matchLabels: {app: ${DB_SERVICE}}
  template:
    metadata:
      labels: {app: ${DB_SERVICE}}
    spec:
      containers:
      - name: postgresql
        image: postgres:18-alpine
        env:
        - {name: POSTGRES_DB, value: ${DB_NAME}}
        - name: POSTGRES_PASSWORD
          valueFrom: {secretKeyRef: {name: ${DB_SERVICE}, key: password}}
        ports:
        - containerPort: 5432
        # TCP, because the image's initialization server listens only on the socket.
        readinessProbe:
          exec: {command: [pg_isready, -h, 127.0.0.1, -U, postgres, -d, ${DB_NAME}]}
          periodSeconds: 2
        volumeMounts:
        - {name: data, mountPath: /var/lib/postgresql}
      volumes:
      - name: data
        emptyDir: {}
---
apiVersion: v1
kind: Service
metadata:
  name: ${DB_SERVICE}
  namespace: ${DB_NAMESPACE}
spec:
  selector: {app: ${DB_SERVICE}}
  ports:
  - {port: 5432, targetPort: 5432}
---
apiVersion: v1
kind: Namespace
metadata:
  name: ${KAGENT_NAMESPACE}
---
apiVersion: v1
kind: Namespace
metadata:
  name: ${SUBSTRATE_NAMESPACE}
---
apiVersion: v1
kind: Secret
metadata:
  name: kagent-postgres-owner
  namespace: ${KAGENT_NAMESPACE}
stringData:
  ownerConnectionString: ${URL_kagent_owner_user}
---
apiVersion: v1
kind: Secret
metadata:
  name: kagent-postgres-readwrite
  namespace: ${KAGENT_NAMESPACE}
stringData:
  readWriteConnectionString: ${URL_kagent_readwrite_user}
---
apiVersion: v1
kind: Secret
metadata:
  name: substrate-postgres-owner
  namespace: ${SUBSTRATE_NAMESPACE}
stringData:
  ownerConnectionString: ${URL_substrate_owner_user}
---
apiVersion: v1
kind: Secret
metadata:
  name: substrate-postgres-readwrite
  namespace: ${SUBSTRATE_NAMESPACE}
stringData:
  readWriteConnectionString: ${URL_substrate_readwrite_user}
`

// database is the scenario's PostgreSQL. Every login shares one password.
type database struct {
	password string
}

// deployDatabase deploys PostgreSQL, creates the kagent and Substrate roles
// and schemas with their setup scripts, runs the extra scripts in the same
// transaction, and writes the connection Secrets that the charts read by default.
func deployDatabase(t *testing.T, extra []install.SQLScript) *database {
	t.Helper()
	secret := make([]byte, 16)
	_, err := rand.Read(secret)
	require.NoError(t, err)
	db := &database{password: hex.EncodeToString(secret)}
	vars := []string{
		"${DB_NAMESPACE}", databaseNamespace, "${DB_SERVICE}", databaseService, "${DB_NAME}", databaseName,
		"${PASSWORD}", db.password, "${KAGENT_NAMESPACE}", namespace, "${SUBSTRATE_NAMESPACE}", substrateNS,
	}
	host := fmt.Sprintf("%s.%s.svc.cluster.local:5432", databaseService, databaseNamespace)
	for _, user := range []string{kagentsetup.OwnerUser, kagentsetup.ReadWriteUser, substratesetup.OwnerUser, substratesetup.ReadWriteUser} {
		vars = append(vars, "${URL_"+user+"}", db.url(user, host))
	}
	run(t, 2*time.Minute, strings.NewReplacer(vars...).Replace(databaseManifest), "kubectl", "apply", "-f", "-")
	run(t, 5*time.Minute, "", "kubectl", "rollout", "status", "-n", databaseNamespace, "deployment/"+databaseService, "--timeout=5m")

	kagent := kagentsetup.DefaultConfig()
	kagent.OwnerPassword, kagent.ReadWritePassword = db.password, db.password
	substrate := substratesetup.DefaultConfig()
	substrate.OwnerPassword, substrate.ReadWritePassword = db.password, db.password
	// ponytail: runs the current setup scripts, not the previous release's;
	// pin them per release if the scripts start to differ.
	var script strings.Builder
	script.WriteString("BEGIN;\n" + kagentsetup.SQL() + "\n" + substratesetup.SQL() + "\n")
	args := append(kagent.PSQLArgs(), substrate.PSQLArgs()...)
	for _, setup := range extra {
		script.WriteString(setup.SQL + "\n")
		args = append(args, setup.Args...)
	}
	script.WriteString("COMMIT;\n")
	db.psql(t, script.String(), args...)
	return db
}

func (db *database) url(user, host string) string {
	return fmt.Sprintf("postgresql://%s:%s@%s/%s?sslmode=disable", user, db.password, host, databaseName)
}

// psql runs script as the superuser and returns its unaligned output.
func (db *database) psql(t *testing.T, script string, args ...string) string {
	t.Helper()
	command := append([]string{"exec", "-i", "-n", databaseNamespace, "deployment/" + databaseService, "-c", "postgresql", "--",
		"psql", "--no-psqlrc", "--set=ON_ERROR_STOP=1", "-tA", "-U", "postgres", "-d", databaseName}, args...)
	return strings.TrimSpace(run(t, 2*time.Minute, script, "kubectl", command...))
}

// ownerURL returns a URL for the kagent owner login through a port-forward
// that lasts until cleanup.
func (db *database) ownerURL(t *testing.T) string {
	t.Helper()
	port := portForward(t, databaseNamespace, databaseService, 5432)
	return db.url(kagentsetup.OwnerUser, fmt.Sprintf("127.0.0.1:%d", port))
}

// schema returns the normalized schema-only dump of one schema.
func (db *database) schema(t *testing.T, schema string) string {
	t.Helper()
	out := run(t, 2*time.Minute, "", "kubectl", "exec", "-n", databaseNamespace, "deployment/"+databaseService, "-c", "postgresql", "--",
		"pg_dump", "--schema-only", "--no-owner", "--no-privileges", "-U", "postgres", "-d", databaseName, "--schema", schema)
	return normalizeSchemaDump(out, schema)
}

// normalizeSchemaDump strips the non-structural parts of a pg_dump so two
// dumps of the same logical schema compare equal: comments, blank lines, the
// session preamble, and psql meta-commands. pg_dump 17 and later wraps its
// output in \restrict lines with a random token. References to schema become
// a placeholder, so dumps of differently named schemas compare equal.
func normalizeSchemaDump(dump, schema string) string {
	// A qualified name starts the line or follows a character that cannot be
	// part of a name, so text such as api.kagent.dev stays as it is.
	qualified := regexp.MustCompile(`(^|[^A-Za-z0-9_.])` + regexp.QuoteMeta(schema) + `\.`)
	var kept []string
	for line := range strings.SplitSeq(dump, "\n") {
		line = strings.TrimRight(line, " \t")
		switch {
		case line == "", strings.HasPrefix(line, "--"), strings.HasPrefix(line, "SET "),
			strings.HasPrefix(line, "SELECT pg_catalog.set_config"), strings.HasPrefix(line, `\`):
			continue
		}
		line = qualified.ReplaceAllString(line, "${1}<schema>.")
		if line == "CREATE SCHEMA "+schema+";" {
			line = "CREATE SCHEMA <schema>;"
		}
		kept = append(kept, line)
	}
	return strings.Join(kept, "\n")
}
