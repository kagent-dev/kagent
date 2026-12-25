package commands

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	configv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/config/v1"
	"github.com/kagent-dev/kagent/go/api/v1alpha3"
	cliconfig "github.com/kagent-dev/kagent/go/core/cli/internal/config"
	"github.com/kagent-dev/kagent/go/core/cli/internal/connection"
	"github.com/kagent-dev/kagent/go/core/internal/version"
	installer "github.com/kagent-dev/kagent/go/core/pkg/install"
)

func TestInstallFlagsAndChartConfig(t *testing.T) {
	cmd := NewInstallCmd()
	require.NotNil(t, cmd.Flags().Lookup("skip-database-setup"))
	require.NotNil(t, cmd.Flags().Lookup("profile"))
	settings := &configv1.ChartConfig{Repository: new("./charts/"), Version: new("v1.2.3"), ValuesFiles: []string{"custom.yaml"}}
	chart := chartConfig(settings, "kagent")
	require.Equal(t, "kagent", chart.Name)
	require.Equal(t, "./charts/", chart.Repository)
	require.Equal(t, "v1.2.3", chart.Version)
	require.Equal(t, []string{"custom.yaml"}, chart.ValuesFiles)
	chart.ValuesFiles[0] = "changed.yaml"
	require.Equal(t, "custom.yaml", settings.ValuesFiles[0])
}

func TestProviderAPIKeySelection(t *testing.T) {
	t.Setenv("GOOGLE_API_KEY", "google")
	t.Setenv("GEMINI_API_KEY", "gemini")
	key, ok := providerAPIKey(v1alpha3.ModelProviderGemini)
	require.True(t, ok)
	require.Equal(t, "google", key.Get())
	t.Setenv("GOOGLE_API_KEY", "")
	key, ok = providerAPIKey(v1alpha3.ModelProviderGemini)
	require.True(t, ok)
	require.Empty(t, key.Get(), "an explicitly empty Google key must not fall back")
	_, ok = providerAPIKey(v1alpha3.ModelProviderBedrock)
	require.False(t, ok)
}

func TestInstallProfileCleansTemporaryValuesOnFailure(t *testing.T) {
	temporary, tools, configDir := t.TempDir(), t.TempDir(), t.TempDir()
	path := filepath.Join(configDir, "config.yaml")
	require.NoError(t, os.WriteFile(path, []byte(`install:
  defaultModelProvider: OpenAI
  kagent:
    values: {controller: {replicas: 2}}
  substrate:
    values: {rustfs: {enabled: false}}
  podCertificate:
    values: {global: {imageRegistry: mirror.example}}
  atelet:
    values: {atelet: {resources: {limits: {memory: 2Gi}}}}
`), 0o600))
	t.Setenv("TMPDIR", temporary)
	t.Setenv("PATH", tools)
	t.Setenv("OPENAI_API_KEY", "test-key")
	previousVersion := version.Version
	version.Version = "v1.0.0"
	t.Cleanup(func() { version.Version = previousVersion })
	root := &cobra.Command{Use: "kagent"}
	cliconfig.Register(root)
	connection.RegisterFlags(root.PersistentFlags())
	root.AddCommand(NewInstallCmd())
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetArgs([]string{"--config", path, "install", "--profile", "minimal"})
	require.ErrorContains(t, root.ExecuteContext(t.Context()), "helm not found")
	entries, err := os.ReadDir(temporary)
	require.NoError(t, err)
	require.Empty(t, entries, "the temporary profile must not outlive the install attempt")
}

func TestInstallNextSteps(t *testing.T) {
	t.Run("Given an install into a custom namespace, when next steps are printed, assert that they name the dashboard, agent creation and that namespace's Harnesses", func(t *testing.T) {
		var out bytes.Buffer
		require.NoError(t, printInstallNextSteps(&out, "team-ai", true))
		require.Contains(t, out.String(), "kagent dashboard")
		require.Contains(t, out.String(), "kagent apply -f agent.yaml")
		require.Contains(t, out.String(), "kagent-default, codex-default and claude-default Harnesses")
		require.Contains(t, out.String(), "in the team-ai namespace")
	})
}

func TestUIServiceInstalled(t *testing.T) {
	uiService := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "kagent-ui", Namespace: "team-ai"}}
	for _, tc := range []struct {
		name        string
		client      kubernetes.Interface
		wantHint    bool
		wantWarning bool
	}{
		{
			name:     "Given the UI Service in the install namespace, when install prints next steps, assert that the dashboard hint is shown",
			client:   fake.NewClientset(uiService),
			wantHint: true,
		},
		{
			name:   "Given no UI Service, when install prints next steps, assert that the dashboard hint and the UI are left out",
			client: fake.NewClientset(),
		},
		{
			name: "Given a UI Service only in another namespace, when install prints next steps, assert that the dashboard hint is left out",
			client: fake.NewClientset(&corev1.Service{
				ObjectMeta: metav1.ObjectMeta{Name: "kagent-ui", Namespace: "other"},
			}),
		},
		{
			name: "Given a forbidden Service lookup, when install prints next steps, assert that it warns and keeps the dashboard hint",
			client: func() kubernetes.Interface {
				client := fake.NewClientset()
				client.PrependReactor("get", "services", func(k8stesting.Action) (bool, runtime.Object, error) {
					return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "services"}, "kagent-ui", errors.New("no access"))
				})
				return client
			}(),
			wantHint:    true,
			wantWarning: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out, errOut bytes.Buffer
			uiInstalled := uiInstalledForNextSteps(t.Context(), tc.client, "team-ai", &errOut)
			require.NoError(t, printInstallNextSteps(&out, "team-ai", uiInstalled))
			if tc.wantHint {
				require.Contains(t, out.String(), "Open the UI:       kagent dashboard")
				require.Contains(t, out.String(), "Create an agent:   in the UI, or with kagent apply -f agent.yaml")
			} else {
				require.NotContains(t, out.String(), "kagent dashboard")
				require.NotContains(t, out.String(), "in the UI")
				require.Contains(t, out.String(), "Create an agent:   with kagent apply -f agent.yaml")
			}
			if tc.wantWarning {
				require.Contains(t, errOut.String(), "Warning: could not check whether the kagent UI is installed")
			} else {
				require.Empty(t, errOut.String())
			}
		})
	}
}

func TestConfirmWorkerPoolDeletionWithoutTerminal(t *testing.T) {
	pools := &installer.SelfManagedWorkerPoolsError{Pools: []types.NamespacedName{{Namespace: "team", Name: "http"}}}
	cmd := NewUninstallCmd()
	cmd.SetIn(bytes.NewBufferString("y\n"))
	cmd.SetOut(&bytes.Buffer{})
	require.NoError(t, confirmWorkerPoolDeletion(cmd, pools, true))
	err := confirmWorkerPoolDeletion(cmd, pools, false)
	require.ErrorIs(t, err, pools)
	require.ErrorContains(t, err, "rerun with --delete-worker-pools")
}
