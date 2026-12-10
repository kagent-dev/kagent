// Package upgrade runs the upgrade scenario for an OSS installation. Run it
// with make run-upgrade-tests, which builds the release under test and
// downloads the previous release's CLI.
package upgrade

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/crane"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/stretchr/testify/require"
	"sigs.k8s.io/yaml"

	kagentenv "github.com/kagent-dev/kagent/go/core/pkg/env"
	"github.com/kagent-dev/kagent/go/core/test/upgradetest"
)

const (
	kagentChartRepository    = "oci://ghcr.io/kagent-dev/kagent/helm/"
	substrateChartRepository = "oci://ghcr.io/kagent-dev/substrate/helm/"
)

func TestUpgrade(t *testing.T) {
	if kagentenv.E2ERunUpgradeTests.Get() != "true" {
		t.Skip("set KAGENT_E2E_RUN_UPGRADE_TESTS=true to run upgrade tests")
	}
	repoRoot := requireEnv(t, kagentenv.E2ERepoRoot)
	previousCLI := requireEnv(t, kagentenv.E2EPreviousCLI)
	from := requireEnv(t, kagentenv.E2EUpgradeFromVersion)
	registry := kagentenv.E2EDockerRegistry.Get()
	version := requireEnv(t, kagentenv.E2EVersion)
	substrateVersion := strings.TrimPrefix(requireEnv(t, kagentenv.E2ESubstrateVersion), "v")
	workerImage := "ghcr.io/kagent-dev/substrate/ateworker-gvisor:v" + substrateVersion
	// The previous release is a published one, or a local build of a release
	// branch for the nightly upgrade from the branch tip.
	// In ref mode, from is a git ref, not an image tag.
	previousChart := kagentChartRepository + "kagent"
	var previousKagent, previousValues map[string]any
	if previousRoot := kagentenv.E2EPreviousRepoRoot.Get(); previousRoot != "" {
		previousTag := requireEnv(t, kagentenv.E2EPreviousImageTag)
		previousChart = filepath.Join(previousRoot, "helm", "kagent")
		previousKagent = map[string]any{"repository": filepath.Join(previousRoot, "helm") + "/", "version": previousTag}
		previousValues = localImages(t, registry, previousTag)
	} else {
		previousKagent = map[string]any{}
		previousValues = map[string]any{"config": sandboxGuest(pinnedImage(t, "ghcr.io/kagent-dev/kagent/sandbox-guest:"+strings.TrimPrefix(from, "v")))}
	}
	config := previousInstallConfig(t, previousKagent, previousValues)
	substrate := func(chart string) upgradetest.HelmChart {
		return upgradetest.HelmChart{Ref: substrateChartRepository + chart, Version: substrateVersion}
	}
	helm := &upgradetest.HelmUpgrade{
		PreviousKagentRef: previousChart,
		KagentCRDs:        upgradetest.HelmChart{Ref: filepath.Join(repoRoot, "helm", "kagent-crds")},
		Kagent:            upgradetest.HelmChart{Ref: filepath.Join(repoRoot, "helm", "kagent")},
		KagentValuesFiles: []string{writeValues(t, "current-images.yaml", localImages(t, registry, version))},
		SubstrateVersion:  substrateVersion,
		SubstrateCRDs:     substrate("substrate-crds"),
		Substrate:         substrate("substrate"),
		Atelet:            substrate("substrate-atelet"),
		PodCertificate:    substrate("substrate-podcert"),
		WorkerImage:       workerImage,
	}
	upgradetest.Run(t, upgradetest.Product{
		FromVersion: from,
		CLI:         requireEnv(t, kagentenv.E2ECLI),
		WorkerImage: workerImage,
		Install: func(t *testing.T) {
			runCLI(t, previousCLI, "--config", config, "install", "--skip-database-setup")
		},
		Upgrade: func(t *testing.T) {
			// The upgrade docs hand a `kagent install` over to Helm first.
			export := filepath.Join(t.TempDir(), "export")
			runCLI(t, previousCLI, "--config", config, "install", "--dry-run", "--skip-database-setup", "--output-dir", export)
			runCLI(t, "sh", filepath.Join(export, "install.sh"))
			helm.Upgrade(t)
		},
		Rollback: helm.Rollback,
	})
}

// previousInstallConfig writes the previous release's CLI configuration:
// kagent chart settings, two controller replicas behind a LoadBalancer, the
// given kagent values, and Substrate settings for kind.
func previousInstallConfig(t *testing.T, chart, values map[string]any) string {
	t.Helper()
	chart["valuesFiles"] = []string{
		writeValues(t, "kagent.yaml", map[string]any{"controller": map[string]any{"replicas": 2, "service": map[string]any{"type": "LoadBalancer"}}}),
		writeValues(t, "kagent-images.yaml", values),
	}
	return writeValues(t, "config.yaml", map[string]any{"install": map[string]any{
		"defaultModelProvider": "OpenAI",
		"kagent":               chart,
		"substrate": map[string]any{"valuesFiles": []string{writeValues(t, "substrate.yaml", map[string]any{
			"ateApi": map[string]any{"extraArgs": []string{"--template-resync-interval=250ms"}},
		})}},
		// Workers pull the build under test from the kind registry after the upgrade.
		"atelet": map[string]any{"valuesFiles": []string{writeValues(t, "atelet.yaml", map[string]any{
			"atelet": map[string]any{"extraArgs": []string{"--localhost-registry-replacement=kind-registry:5000"}},
		})}},
	}})
}

// localImages returns kagent values for images that make build pushed to
// registry with tag, including the Sandbox guest.
func localImages(t *testing.T, registry, tag string) map[string]any {
	t.Helper()
	return map[string]any{
		"registry": registry, "tag": tag, "imagePullPolicy": "Always",
		"controller": map[string]any{"image": map[string]any{"pullPolicy": "Always"}},
		"ui":         map[string]any{"image": map[string]any{"pullPolicy": "Always"}},
		"config":     sandboxGuest(pinnedImage(t, registry+"/kagent-dev/kagent/sandbox-guest:"+tag)),
	}
}

// sandboxGuest returns the controller configuration that enables Sandboxes,
// which need a digest-pinned guest image.
func sandboxGuest(image string) map[string]any {
	return map[string]any{"sandboxes": map[string]any{"guestImage": image}}
}

// pinnedImage resolves a tagged image to its digest. Registries on localhost
// use plain HTTP.
func pinnedImage(t *testing.T, image string) string {
	t.Helper()
	ref, err := name.ParseReference(image)
	require.NoError(t, err)
	digest, err := crane.Digest(image, crane.WithContext(t.Context()))
	require.NoError(t, err, "resolve %s", image)
	return ref.Context().Name() + "@" + digest
}

func writeValues(t *testing.T, name string, values map[string]any) string {
	t.Helper()
	data, err := yaml.Marshal(values)
	require.NoError(t, err)
	path := filepath.Join(t.TempDir(), name)
	require.NoError(t, os.WriteFile(path, data, 0o600))
	return path
}

func runCLI(t *testing.T, name string, args ...string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Minute)
	defer cancel()
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	require.NoError(t, err, "%s %s:\n%s", name, strings.Join(args, " "), out)
}

func requireEnv(t *testing.T, variable kagentenv.StringVar) string {
	t.Helper()
	value := variable.Get()
	require.NotEmpty(t, value, "%s must be set", variable.Name())
	return value
}
