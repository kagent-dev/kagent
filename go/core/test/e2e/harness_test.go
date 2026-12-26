package e2e_test

import (
	"testing"

	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	adkconfig "github.com/kagent-dev/kagent/go/adk/pkg/config"
	"github.com/kagent-dev/kagent/go/api/v1alpha3"
	"github.com/kagent-dev/kagent/go/core/test/e2efixture"
	claudeconfig "github.com/kagent-dev/kagent/go/harness/claude/config"
	codexconfig "github.com/kagent-dev/kagent/go/harness/codex/config"
)

type testHarness struct {
	name         string
	runtimeLabel string
}

// Every shared AgentTemplate test runs on every harness type. BYO uses the Go
// ADK image so managed configuration is exercised; the opaque BYO contract has
// its own test. Keep exclusions in the affected test, with an explicit t.Skip
// reason. Never infer exclusions from installed fixtures or readiness failures.
func forEachHarness(t *testing.T, run func(*testing.T, testHarness)) {
	t.Helper()
	for _, harness := range e2eHarnesses() {
		t.Run(harness.runtimeLabel, func(t *testing.T) {
			run(t, harness)
		})
	}
}

func e2eHarnesses() []testHarness {
	return []testHarness{
		{name: "kagent", runtimeLabel: "kagent"},
		{name: codexE2EHarness, runtimeLabel: "codex"},
		{name: claudeE2EHarness, runtimeLabel: "claude"},
		{name: "byo-adk-e2e", runtimeLabel: "byo-adk"},
	}
}

func (h testHarness) labels() map[string]string {
	return map[string]string{"kagent.dev/e2e-runtime": h.runtimeLabel, "kagent.dev/harness": h.name}
}

func (h testHarness) createModel(t *testing.T, kube ctrlclient.Client, modelURL string, headers map[string]string) *v1alpha3.ModelConfig {
	t.Helper()
	return e2efixture.CreateModel(t, kube, h.runtime(), modelURL, headers)
}

// runtime selects the model fixture: BYO uses the Go ADK image.
func (h testHarness) runtime() e2efixture.Runtime {
	switch h.name {
	case codexE2EHarness:
		return e2efixture.RuntimeCodex
	case claudeE2EHarness:
		return e2efixture.RuntimeClaude
	case "kagent", "byo-adk-e2e":
		return e2efixture.RuntimeKagent
	default:
		// CreateModel fails the test for an unknown runtime.
		return e2efixture.Runtime(h.name)
	}
}

func (h testHarness) skillsRoot() string {
	switch h.name {
	case codexE2EHarness:
		return codexconfig.SkillsRoot("/data")
	case claudeE2EHarness:
		return claudeconfig.SkillsRoot("/data")
	default:
		return adkconfig.DefaultSkillsRoot
	}
}
