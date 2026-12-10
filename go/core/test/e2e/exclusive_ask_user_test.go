package e2e_test

import (
	"encoding/json"
	"testing"

	a2atype "github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	configv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/config/v1"
	"github.com/kagent-dev/kagent/go/api/v1alpha3"
	"github.com/kagent-dev/kagent/go/core/test/e2efixture"
)

// Exclusive: a controller-wide setting requires setup and cleanup rollouts.
func TestExclusiveSessionAskUserDisabled(t *testing.T) {
	target := interactionTarget(t)
	updateControllerConfig(t, target, func(cfg *configv1.ControllerConfig) {
		if cfg.RuntimeDefaults.BuiltinTools == nil {
			cfg.RuntimeDefaults.BuiltinTools = &configv1.BuiltinToolsConfig{}
		}
		cfg.RuntimeDefaults.BuiltinTools.DisableAskUser = true
	})
	forEachHarness(t, func(t *testing.T, harness testHarness) {
		t.Parallel()
		if harness.name == codexE2EHarness || harness.name == claudeE2EHarness {
			t.Skip("native harnesses do not use ADK built-in tools")
		}
		kube := e2efixture.KubeClient(t)
		recorder := startModelRecorder(t, mockLLMProxy(t, startMockLLMServer(t, interactionMocks, "mocks/invoke_agent.json")), nil)
		model := harness.createModel(t, kube, e2efixture.ReachableModelURL(t, recorder.URL), map[string]string{"X-Kagent-E2E-Model": "ask-user-disabled"})
		template := &v1alpha3.AgentTemplate{
			ObjectMeta: metav1.ObjectMeta{GenerateName: "ask-user-disabled-", Namespace: "kagent", Labels: harness.labels()},
			Spec: v1alpha3.AgentTemplateSpec{
				ModelConfig: &v1alpha3.ModelConfigReference{Name: model.Name}, SystemPrompt: "Reply briefly.",
			},
		}
		createAndWaitInteractionTemplate(t, harness, kube, template)
		fixture := newInteractionFixtureForTemplate(t, harness, target, template.Name)
		_, _, task := fixture.send(t, "What is 2+2?")
		require.Equal(t, a2atype.TaskStateCompleted, task.Status.State, e2efixture.TaskText(task))
		require.Contains(t, e2efixture.TaskText(task), "The answer is 4.")
		requests := recorder.Requests("X-Kagent-E2E-Model", "ask-user-disabled")
		require.NotEmpty(t, requests, "the agent must reach the model")
		for _, recorded := range requests {
			var request struct {
				Tools []struct {
					Function struct {
						Name string `json:"name"`
					} `json:"function"`
				} `json:"tools"`
			}
			require.NoError(t, json.Unmarshal(recorded.Body, &request))
			var names []string
			for _, tool := range request.Tools {
				names = append(names, tool.Function.Name)
			}
			require.NotContains(t, names, "ask_user")
			require.Contains(t, names, "read_file", "other built-in tools remain available")
		}
	})
}
