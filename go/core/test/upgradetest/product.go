// Package upgradetest runs the in-place upgrade and rollback scenario: install
// the previous release, seed agents, Sessions, and Sandboxes, upgrade to the
// release under test, then roll the application and the schema back. Each
// product supplies its install, upgrade, and rollback steps in a Product.
//
// The scenario tests one step back only and never checks versions. If it
// passes only with a version check, the release broke compatibility.
package upgradetest

import (
	"testing"

	"google.golang.org/grpc"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kagent-dev/kagent/go/core/pkg/install"
)

// Product holds the product-specific inputs of the scenario. Commands run
// against the current kubeconfig context.
type Product struct {
	// FromVersion is the release that the scenario upgrades from. It is logged only.
	FromVersion string
	// CLI is the kagent CLI of the release under test. The scenario runs its
	// `db migrate` commands.
	CLI string
	// WorkerImage is the Substrate worker image of the release under test. The
	// default WorkerPool must run it after the upgrade.
	WorkerImage string
	// ControllerLabels select the controller pods. Unset selects
	// app.kubernetes.io/name=kagent and app.kubernetes.io/component=controller.
	ControllerLabels map[string]string
	// DialOptions apply to every connection to the controller API, such as
	// grpc.WithPerRPCCredentials for a controller that requires a token.
	DialOptions []grpc.DialOption
	// DatabaseSetup runs after the kagent and Substrate setup scripts, in the
	// same transaction, for the product's own database identities.
	DatabaseSetup []install.SQLScript

	// Install installs the previous release with --skip-database-setup, two
	// controller replicas, a LoadBalancer controller Service, and a Sandbox
	// guest image. The database connection Secrets already exist when it runs.
	Install func(t *testing.T)
	// Upgrade moves the installation to the release under test as the upgrade
	// docs describe. A probe sends requests while it runs. The scenario calls
	// it again after the schema rollback to retry the upgrade, when Substrate
	// is already on its new version. HelmUpgrade.Product sets it, and runs the
	// hand-over to Helm only before the first upgrade.
	Upgrade func(t *testing.T)
	// Rollback returns kagent to the previous release. Substrate stays on the
	// version that Upgrade installed. The scenario rolls the schema back afterwards.
	Rollback func(t *testing.T)

	// Seed optionally creates product-specific data after the shared seed.
	Seed func(t *testing.T, cluster *Cluster)
	// Verify optionally checks product-specific data at each stage.
	Verify func(t *testing.T, cluster *Cluster, stage Stage)
}

// Stage is the installation state in which Verify runs.
type Stage string

const (
	// StageUpgraded runs the release under test on its own schema.
	StageUpgraded Stage = "upgraded"
	// StageApplicationRolledBack runs the previous release on the new schema.
	StageApplicationRolledBack Stage = "application rolled back"
	// StageSchemaRolledBack runs the previous release on its own schema.
	StageSchemaRolledBack Stage = "schema rolled back"
)

// Cluster gives product hooks access to the installation under test.
type Cluster struct {
	Kube ctrlclient.Client
	// Conn reaches the controller gRPC API through its LoadBalancer Service.
	Conn *grpc.ClientConn
}
