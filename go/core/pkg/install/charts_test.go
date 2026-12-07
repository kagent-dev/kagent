package install

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestChartCommand(t *testing.T) {
	step := ChartInstall{Release: "kagent", Namespace: "team", Chart: Chart{
		Name: "custom-kagent", Repository: "./charts/", Version: "v1",
		Values: []string{"controller.replicas=1"}, ValuesFiles: []string{"operator.yaml", "local.yaml"},
		inlineValues: "controller:\n  serviceAccount: {create: false}\n",
	}}
	require.Equal(t, Command{Program: "helm", Args: []string{
		"upgrade", "--install", "kagent", "./charts/custom-kagent", "--version", "v1",
		"--namespace", "team", "--create-namespace", "--wait", "--wait-for-jobs", "--history-max", "2", "--timeout", "5m",
		"--set", "controller.replicas=1", "-f", "-", "-f", "operator.yaml", "-f", "local.yaml",
	}, Stdin: step.Chart.inlineValues}, step.Command())
	for _, tc := range []struct {
		repository string
		want       []string
	}{
		{"oci://localhost:5001/charts", []string{"--plain-http"}},
		{"oci://127.0.0.1:5001/charts", []string{"--plain-http"}},
		{"oci://[::1]:5001/charts", []string{"--plain-http"}},
		{"oci://registry.example/charts", nil},
		{"./charts", nil},
	} {
		t.Run(tc.repository, func(t *testing.T) {
			require.Equal(t, tc.want, chartTransportArgs(Chart{Repository: tc.repository}))
		})
	}
}

func TestChartServiceAccounts(t *testing.T) {
	for _, tc := range []struct {
		name, manifest, controller, worker, wantErr string
	}{
		{"Given a controller only, when rendering the chart, assert that only the controller identity is returned", controllerManifest + "kind: Deployment\nspec: {template: {spec: {serviceAccountName: kagent-controller}}}", "kagent-controller", "", ""},
		{"Given a controller and adapter, when rendering the chart, assert that both identities are returned", controllerManifest + "kind: Deployment\nspec: {template: {spec: {serviceAccountName: existing-controller}}}\n---\n" + workerManifest, "existing-controller", "tenant-anthropic-sandboxes", ""},
		{"missing", controllerManifest + "kind: Deployment", "", "", "no service account"},
		{"malformed", controllerManifest + "[", "", "", "decode Kagent Deployment"},
		{"render fails", "fail", "", "", "render Kagent chart"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runner := &recordingRunner{run: func(Command) (string, error) {
				if tc.manifest == "fail" {
					return "", errors.New("render failed")
				}
				return tc.manifest, nil
			}}
			chart := Chart{Name: "custom-kagent", Repository: "./charts/", Version: "v1", Values: []string{"controller.replicas=1"}, ValuesFiles: []string{"operator.yaml", "local.yaml"}, inlineValues: "controller: {}\n"}
			controller, worker, err := chartServiceAccounts(t.Context(), runner, "team", chart)
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.controller, controller)
			require.Equal(t, tc.worker, worker.Name)
			require.Equal(t, []string{"template", "kagent", "./charts/custom-kagent", "--version", "v1", "--namespace", "team", "--set", "controller.replicas=1", "-f", "-", "-f", "operator.yaml", "-f", "local.yaml"}, runner.commands[0].Args)
			require.Equal(t, chart.inlineValues, runner.commands[0].Stdin)
		})
	}
}

const controllerManifest = "---\n# Source: kagent/templates/controller-deployment.yaml\n"
const workerManifest = "# Source: kagent/templates/anthropic-sandboxes-deployment.yaml\nkind: Deployment\nspec: {template: {spec: {serviceAccountName: tenant-anthropic-sandboxes}}}\n"
