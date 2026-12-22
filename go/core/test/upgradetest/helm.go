package upgradetest

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kagent-dev/kagent/go/core/test/e2efixture"
)

// HelmChart is a chart reference for `helm upgrade`: an OCI or repository
// reference with a version, or a local chart directory without one.
type HelmChart struct {
	Ref     string
	Version string
}

func (c HelmChart) args() []string {
	if c.Version == "" {
		return []string{c.Ref}
	}
	return []string{c.Ref, "--version", c.Version}
}

type helmRelease struct {
	name, namespace string
}

var (
	kagentCRDsRelease     = helmRelease{"kagent-crds", namespace}
	kagentRelease         = helmRelease{"kagent", namespace}
	substrateCRDsRelease  = helmRelease{"substrate-crds", substrateNS}
	substrateRelease      = helmRelease{"substrate", substrateNS}
	ateletRelease         = helmRelease{"substrate-atelet", substrateNS}
	podCertificateRelease = helmRelease{"substrate-podcert", "podcertificate-controller-system"}
)

// HelmUpgrade upgrades an installation that Helm manages, in the order of the
// upgrade docs, and rolls kagent back to the previous release. Substrate stays
// on its new version: its downgrade is not part of kagent's rollback contract.
// Run Upgrade before Rollback, or pass a Product through Product.
type HelmUpgrade struct {
	// Handover optionally hands a CLI install over to Helm. Upgrade runs it
	// once, before the first upgrade, so a retried upgrade starts from Helm.
	Handover func(t *testing.T)
	// PreviousKagentRef references the installed kagent chart: a repository
	// reference without a version, or a local chart directory. Moving the
	// WorkerPool to the new worker image, and the rollback, use it.
	PreviousKagentRef string
	KagentCRDs        HelmChart
	Kagent            HelmChart
	// KagentValuesFiles apply after the saved kagent values.
	KagentValuesFiles []string
	// SubstrateVersion is the Substrate chart version of the release under
	// test. Substrate upgrades only when the installed version differs.
	SubstrateVersion string
	// SubstrateChartRepository is the repository of the Substrate charts,
	// ending in a slash. Each chart has the name of its release, and all of
	// them use SubstrateVersion.
	SubstrateChartRepository string
	// WorkerImage is the worker image of the release under test.
	WorkerImage string

	handedOver bool
	// Set by Upgrade for Rollback.
	previousKagent   HelmChart
	kagentValues     string
	kagentCRDsBefore int
}

// Product returns p with the Upgrade, Rollback, and WorkerImage of h, so the
// scenario checks the worker image that h installs. p must not set them.
func (h *HelmUpgrade) Product(t *testing.T, p Product) Product {
	t.Helper()
	require.True(t, p.Upgrade == nil && p.Rollback == nil && p.WorkerImage == "", "the Product sets fields that HelmUpgrade owns")
	p.Upgrade, p.Rollback, p.WorkerImage = h.Upgrade, h.Rollback, h.WorkerImage
	return p
}

// Upgrade saves each release's values, then upgrades Substrate and kagent.
// Each product's CRDs upgrade right before the product, so the previous kagent
// chart in the Substrate steps applies against its own CRDs. The controller
// applies the migrations at startup.
func (h *HelmUpgrade) Upgrade(t *testing.T) {
	t.Helper()
	if h.Handover != nil && !h.handedOver {
		h.Handover(t)
		h.handedOver = true
	}
	values := map[helmRelease]string{}
	dir := t.TempDir()
	for _, release := range []helmRelease{podCertificateRelease, ateletRelease, substrateRelease, kagentRelease} {
		// --reuse-values would reapply the old chart's defaults.
		values[release] = filepath.Join(dir, release.name+".yaml")
		require.NoError(t, os.WriteFile(values[release], []byte(helm(t, "get", "values", release.name, "-n", release.namespace, "-o", "yaml")), 0o600))
	}
	h.kagentValues = values[kagentRelease]
	h.previousKagent = HelmChart{Ref: h.PreviousKagentRef}
	if info, err := os.Stat(h.PreviousKagentRef); err != nil || !info.IsDir() {
		h.previousKagent.Version = readHelmMetadata(t, kagentRelease).Version
	}
	h.kagentCRDsBefore = readHelmMetadata(t, kagentCRDsRelease).Revision

	installed := readHelmMetadata(t, substrateRelease).Version
	if strings.TrimPrefix(installed, "v") == strings.TrimPrefix(h.SubstrateVersion, "v") {
		t.Logf("Substrate stays on %s, so the upgrade skips the Substrate steps", installed)
	} else {
		t.Logf("upgrading Substrate from %s to %s", installed, h.SubstrateVersion)
		upgradeRelease(t, podCertificateRelease, h.substrateChart(podCertificateRelease), "-f", values[podCertificateRelease])
		upgradeRelease(t, ateletRelease, h.substrateChart(ateletRelease), "-f", values[ateletRelease])
		kubectl(t, "rollout", "status", "daemonset/atelet", "-n", substrateNS, "--timeout=10m")
		// Step 3 of Substrate's supported upgrade order: the workers move to the
		// new image before the Substrate control plane. The kagent chart owns the
		// WorkerPool, so the installed chart changes only the worker image here.
		// https://github.com/agent-substrate/substrate/blob/v1.1.0-rc.3/docs/reference/version-skew-policy.md#supported-upgrade-order
		upgradeRelease(t, kagentRelease, h.previousKagent, "--reuse-values", "--set", "substrateWorkerPool.workerImage="+h.WorkerImage)
		// Helm treats the WorkerPool as ready once it is applied, and Substrate
		// replaces the worker pods afterwards.
		waitForWorkers(t, e2efixture.KubeClient(t), workerPool, h.WorkerImage)
		upgradeRelease(t, substrateCRDsRelease, h.substrateChart(substrateCRDsRelease))
		upgradeRelease(t, substrateRelease, h.substrateChart(substrateRelease), "-f", values[substrateRelease])
	}
	upgradeRelease(t, kagentCRDsRelease, h.KagentCRDs)
	args := []string{"-f", values[kagentRelease]}
	for _, file := range h.KagentValuesFiles {
		args = append(args, "-f", file)
	}
	upgradeRelease(t, kagentRelease, h.Kagent, append(args, "--set", "substrateWorkerPool.workerImage="+h.WorkerImage)...)
}

// Rollback returns kagent to the previous chart with its saved values, then
// rolls the kagent CRDs back. The WorkerPool keeps the new worker image,
// because Substrate stays on its new version.
func (h *HelmUpgrade) Rollback(t *testing.T) {
	t.Helper()
	require.NotEmpty(t, h.kagentValues, "Rollback runs after Upgrade")
	upgradeRelease(t, kagentRelease, h.previousKagent, "-f", h.kagentValues, "--set", "substrateWorkerPool.workerImage="+h.WorkerImage)
	helm(t, "rollback", kagentCRDsRelease.name, strconv.Itoa(h.kagentCRDsBefore), "-n", kagentCRDsRelease.namespace, "--wait", "--timeout", "15m")
}

// substrateChart returns the chart of a Substrate release. Each Substrate chart
// has the name of its release, and all of them share one version.
func (h *HelmUpgrade) substrateChart(release helmRelease) HelmChart {
	return HelmChart{Ref: h.SubstrateChartRepository + release.name, Version: strings.TrimPrefix(h.SubstrateVersion, "v")}
}

func upgradeRelease(t *testing.T, release helmRelease, chart HelmChart, args ...string) {
	t.Helper()
	command := slices.Concat([]string{"upgrade", release.name}, chart.args(), []string{"-n", release.namespace, "--wait", "--timeout", "15m"}, args)
	helm(t, command...)
}

func helm(t *testing.T, args ...string) string {
	t.Helper()
	return run(t, 20*time.Minute, "", "helm", args...)
}

type helmMetadata struct {
	Version  string `json:"version"`
	Revision int    `json:"revision"`
}

func readHelmMetadata(t *testing.T, release helmRelease) helmMetadata {
	t.Helper()
	var metadata helmMetadata
	out := helm(t, "get", "metadata", release.name, "-n", release.namespace, "-o", "json")
	require.NoError(t, json.Unmarshal([]byte(out), &metadata), "parse helm metadata %s", out)
	return metadata
}
