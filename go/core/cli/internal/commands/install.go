package commands

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"buf.build/gen/go/bufbuild/protovalidate/protocolbuffers/go/buf/validate"
	"github.com/briandowns/spinner"
	"github.com/spf13/cobra"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"sigs.k8s.io/controller-runtime/pkg/client/config"

	configv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/config/v1"
	"github.com/kagent-dev/kagent/go/api/v1alpha3"
	"github.com/kagent-dev/kagent/go/core/cli/internal/common/prompt"
	cliconfig "github.com/kagent-dev/kagent/go/core/cli/internal/config"
	"github.com/kagent-dev/kagent/go/core/cli/internal/connection"
	"github.com/kagent-dev/kagent/go/core/cli/internal/profiles"
	"github.com/kagent-dev/kagent/go/core/internal/version"
	"github.com/kagent-dev/kagent/go/core/pkg/env"
	installer "github.com/kagent-dev/kagent/go/core/pkg/install"
)

const kagentChartName = "kagent"

//go:embed install_readme.md.tmpl
var installReadmeTemplate string

type InstallCfg struct {
	Profile           string
	SkipDatabaseSetup bool
	DryRun            bool
	OutputDir         string
	// Provider overrides install.defaultModelProvider when set.
	Provider string
}

func newInstallClient() (*installer.Client, error) {
	for _, tool := range []string{"helm", "kubectl"} {
		if _, err := exec.LookPath(tool); err != nil {
			return nil, fmt.Errorf("%s not found in PATH; install it first", tool)
		}
	}
	restConfig, err := config.GetConfig()
	if err != nil {
		return nil, fmt.Errorf("failed to load Kubernetes configuration: %w", err)
	}
	client, err := kubernetes.NewForConfig(restConfig)
	if err != nil {
		return nil, fmt.Errorf("failed to create Kubernetes client: %w", err)
	}
	return installer.NewClient(installer.CommandRunner{}, client), nil
}

func chartConfig(chart *configv1.ChartConfig, name string) installer.Chart {
	return installer.Chart{Name: name, Repository: chart.GetRepository(), Version: chart.GetVersion(), ValuesFiles: slices.Clone(chart.GetValuesFiles())}
}

func runInstall(cmd *cobra.Command, options connection.Options, cfg *InstallCfg) (resultErr error) {
	if !cfg.DryRun && version.Version == "dev" {
		return errors.New("installation requires a released version of kagent")
	}
	settings := proto.Clone(cliconfig.FromContext(cmd.Context()).GetInstall()).(*configv1.InstallConfig)
	for _, chart := range []*configv1.ChartConfig{settings.GetKagent(), settings.GetSubstrate(), settings.GetPodCertificate(), settings.GetAtelet()} {
		if chart.GetValues() == nil {
			continue
		}
		path, err := createInlineHelmValuesFile(chart.GetValues())
		if err != nil {
			return err
		}
		defer func() {
			resultErr = errors.Join(resultErr, os.Remove(path))
		}()
		chart.ValuesFiles = append(chart.ValuesFiles, path)
	}
	modelProvider, err := installModelProvider(settings.GetDefaultModelProvider(), cfg.Provider)
	if err != nil {
		return err
	}
	apiKeyValue := ""
	apiKeyEnvironment := ""
	if apiKey, ok := providerAPIKey(modelProvider); ok {
		if cfg.DryRun {
			apiKeyEnvironment = apiKey.Name()
		} else {
			apiKeyValue = apiKey.Get()
			if apiKeyValue == "" {
				return fmt.Errorf("%s is not set; set it, or choose another provider with --provider or install.defaultModelProvider in the CLI config", apiKey.Name())
			}
		}
	}
	kagent := chartConfig(settings.GetKagent(), kagentChartName)
	if profile := strings.TrimSpace(cfg.Profile); profile != "" {
		if !slices.Contains(profiles.Profiles, profile) {
			fmt.Fprintf(cmd.ErrOrStderr(), "Invalid --profile value (%s), defaulting to minimal\n", profile)
		}
		directory, err := os.MkdirTemp("", "kagent-install-profile-")
		if err != nil {
			return fmt.Errorf("failed to create installation profile directory: %w", err)
		}
		defer func() {
			if err := os.RemoveAll(directory); err != nil {
				resultErr = errors.Join(resultErr, fmt.Errorf("failed to clean installation profile directory: %w", err))
			}
		}()
		path := filepath.Join(directory, "values.yaml")
		if err := os.WriteFile(path, []byte(profiles.MinimalProfileYaml), 0o600); err != nil {
			return fmt.Errorf("failed to write installation profile values: %w", err)
		}
		kagent.ValuesFiles = append([]string{path}, kagent.ValuesFiles...)
	}
	input := installer.Config{
		Namespace:      options.Namespace,
		Kagent:         kagent,
		KagentCRDs:     chartConfig(settings.GetKagent(), kagentChartName+"-crds"),
		Substrate:      chartConfig(settings.GetSubstrate(), "substrate"),
		SubstrateCRDs:  chartConfig(settings.GetSubstrate(), "substrate-crds"),
		Atelet:         chartConfig(settings.GetAtelet(), "substrate-atelet"),
		PodCertificate: chartConfig(settings.GetPodCertificate(), "substrate-podcert"),
		ModelProvider:  string(modelProvider), APIKey: apiKeyValue,
		WorkerImage:       "ghcr.io/kagent-dev/substrate/ateworker-gvisor:v" + strings.TrimPrefix(settings.GetSubstrate().GetVersion(), "v"),
		SkipDatabaseSetup: cfg.SkipDatabaseSetup,
		Database:          installer.Postgres{Image: settings.GetBundledPostgresImage()},
	}
	if cfg.DryRun {
		if _, err := exec.LookPath("helm"); err != nil {
			return fmt.Errorf("helm not found in PATH; install it first")
		}
		directory, err := installer.Export(cmd.Context(), installer.CommandRunner{}, input, installer.ExportOptions{
			Directory: cfg.OutputDir, APIKeyEnvironment: apiKeyEnvironment, ReadmeTemplate: installReadmeTemplate,
			ReadmeData: struct{ DocsURL string }{
				DocsURL: "https://kagent.dev/docs/kagent/1.x/setup/installation/#before-you-begin",
			},
		})
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(cmd.OutOrStdout(), "Wrote Helm commands and values to %s\n", directory)
		return err
	}
	client, err := newInstallClient()
	if err != nil {
		return err
	}
	plan, err := client.Plan(cmd.Context(), input)
	if err != nil {
		return err
	}
	s := spinner.New(spinner.CharSets[35], 100*time.Millisecond)
	s.Writer = cmd.OutOrStdout()
	s.Start()
	defer s.Stop()
	if err := client.Apply(cmd.Context(), plan, func(message string) { s.Suffix = " " + message }); err != nil {
		return err
	}
	s.Stop()
	fmt.Fprintln(cmd.OutOrStdout(), "kagent installed successfully")
	pf, err := connection.NewPortForward(cmd.Context(), &options, options.APIURL)
	if err != nil {
		return fmt.Errorf("start port-forward: %w", err)
	}
	pf.Stop()
	var clientset kubernetes.Interface
	restConfig, err := config.GetConfig()
	if err == nil {
		clientset, err = kubernetes.NewForConfig(restConfig)
	}
	if err != nil {
		// The install itself succeeded, so a client failure only warns and keeps the UI hint.
		fmt.Fprintf(cmd.ErrOrStderr(), "Warning: could not check whether the kagent UI is installed: %v\n", err)
		return printInstallNextSteps(cmd.OutOrStdout(), options.Namespace, true)
	}
	uiInstalled := uiInstalledForNextSteps(cmd.Context(), clientset, options.Namespace, cmd.ErrOrStderr())
	return printInstallNextSteps(cmd.OutOrStdout(), options.Namespace, uiInstalled)
}

// uiInstalledForNextSteps decides whether the next steps include the dashboard
// hint. The install itself succeeded, so a failed lookup only warns. The hint
// stays in that case, which is what install printed before this check existed.
func uiInstalledForNextSteps(ctx context.Context, client kubernetes.Interface, namespace string, errOut io.Writer) bool {
	installed, err := uiServiceInstalled(ctx, client, namespace)
	if err != nil {
		fmt.Fprintf(errOut, "Warning: could not check whether the kagent UI is installed: %v\n", err)
		return true
	}
	return installed
}

// uiServiceInstalled reports whether the kagent UI Service exists in namespace.
// A missing Service returns false with no error; any other lookup failure is
// returned as that error.
func uiServiceInstalled(ctx context.Context, client kubernetes.Interface, namespace string) (bool, error) {
	_, err := client.CoreV1().Services(namespace).Get(ctx, uiServiceName, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func createInlineHelmValuesFile(values *structpb.Struct) (string, error) {
	data, err := values.MarshalJSON()
	if err != nil {
		return "", fmt.Errorf("encode inline Helm values: %w", err)
	}
	file, err := os.CreateTemp("", "kagent-helm-values-*.json")
	if err != nil {
		return "", fmt.Errorf("create inline Helm values file: %w", err)
	}
	if _, err := file.Write(data); err != nil {
		return "", errors.Join(fmt.Errorf("write inline Helm values: %w", err), file.Close(), os.Remove(file.Name()))
	}
	if err := file.Close(); err != nil {
		return "", errors.Join(fmt.Errorf("close inline Helm values: %w", err), os.Remove(file.Name()))
	}
	return file.Name(), nil
}

// printInstallNextSteps tells a new user how to reach kagent after install.
func printInstallNextSteps(out io.Writer, namespace string, uiInstalled bool) error {
	uiStep, createAgent := "", "with kagent apply -f agent.yaml"
	if uiInstalled {
		uiStep = "  Open the UI:       kagent dashboard\n"
		createAgent = "in the UI, or with kagent apply -f agent.yaml"
	}
	_, err := fmt.Fprintf(out, `
Next steps:
%s  Create an agent:   %s
  The kagent-default, codex-default and claude-default Harnesses are ready
  to use in the %s namespace.
`, uiStep, createAgent, namespace)
	return err
}

// installModelProviders lists the providers install.defaultModelProvider
// accepts, read from its protobuf validation rule so the two cannot diverge.
func installModelProviders() []string {
	field := (&configv1.InstallConfig{}).ProtoReflect().Descriptor().Fields().ByName("default_model_provider")
	rules, _ := proto.GetExtension(field.Options(), validate.E_Field).(*validate.FieldRules)
	return rules.GetString().GetIn()
}

// installModelProvider selects the --provider flag over the configured default.
func installModelProvider(configured, flag string) (v1alpha3.ModelProvider, error) {
	if flag == "" {
		return v1alpha3.ModelProvider(configured), nil
	}
	if allowed := installModelProviders(); !slices.Contains(allowed, flag) {
		return "", fmt.Errorf("invalid --provider %q: must be one of %s", flag, strings.Join(allowed, ", "))
	}
	return v1alpha3.ModelProvider(flag), nil
}

func runUninstall(cmd *cobra.Command, namespace, postgresImage string, deleteWorkerPools bool) error {
	client, err := newInstallClient()
	if err != nil {
		return err
	}
	s := spinner.New(spinner.CharSets[35], 100*time.Millisecond)
	s.Writer = cmd.OutOrStdout()
	defer s.Stop()
	progress := func(message string) { s.Suffix = " " + message }
	s.Start()
	result, err := client.Uninstall(cmd.Context(), namespace, postgresImage, progress)
	s.Stop()
	// Uninstall stops before deleting anything when self-managed WorkerPools
	// exist, so a rerun after deleting them starts from the beginning.
	if pools := (*installer.SelfManagedWorkerPoolsError)(nil); errors.As(err, &pools) {
		if err := confirmWorkerPoolDeletion(cmd, pools, deleteWorkerPools); err != nil {
			return err
		}
		s.Start()
		progress("Deleting self-managed worker pools")
		err = client.DeleteWorkerPools(cmd.Context(), pools.Pools)
		if err == nil {
			result, err = client.Uninstall(cmd.Context(), namespace, postgresImage, progress)
		}
		s.Stop()
	}
	for _, release := range result.MissingReleases {
		fmt.Fprintf(cmd.ErrOrStderr(), "Warning: %s release not found, skipping uninstallation\n", release)
	}
	if err != nil {
		return err
	}
	fmt.Fprintln(cmd.OutOrStdout(), "\nkagent uninstalled successfully")
	fmt.Fprintf(cmd.OutOrStdout(), "\nThe %s namespace stays, with anything else in it. To delete it and everything it holds:\n  kubectl delete namespace %s\n", namespace, namespace)
	return nil
}

// confirmWorkerPoolDeletion returns nil when the self-managed WorkerPools may
// be deleted: --delete-worker-pools is set, or the user agrees at a terminal.
func confirmWorkerPoolDeletion(cmd *cobra.Command, pools *installer.SelfManagedWorkerPoolsError, deleteWorkerPools bool) error {
	if deleteWorkerPools {
		return nil
	}
	if !prompt.IsTerminal(cmd.InOrStdin()) || !prompt.IsTerminal(cmd.OutOrStdout()) {
		return fmt.Errorf("%w, or rerun with --delete-worker-pools", pools)
	}
	fmt.Fprintln(cmd.OutOrStdout(), "These self-managed WorkerPools run on the Substrate that uninstall removes:")
	for _, pool := range pools.Pools {
		fmt.Fprintf(cmd.OutOrStdout(), "  %s\n", pool)
	}
	ok, err := prompt.Confirm(cmd.InOrStdin(), cmd.OutOrStdout(), "Delete them and continue?")
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("uninstall cancelled; nothing was deleted")
	}
	return nil
}

// NewInstallCmd constructs the kagent install command.
func NewInstallCmd() *cobra.Command {
	cfg := &InstallCfg{}
	cmd := &cobra.Command{
		Use:   "install",
		Short: "Install kagent",
		Long: `Install kagent. --provider selects the default model provider, overriding install.defaultModelProvider in the CLI config; its API key is read from the provider's environment variable.

With --dry-run, write Helm commands and merged values to a directory without changing the cluster. Complete the documented prerequisites before running the exported commands.`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if cmd.Flags().Changed("output-dir") && !cfg.DryRun {
				return fmt.Errorf("--output-dir requires --dry-run")
			}
			options, err := connection.OptionsFromCommand(cmd)
			if err != nil {
				return err
			}
			return runInstall(cmd, options, cfg)
		},
	}
	cmd.Flags().StringVar(&cfg.Profile, "profile", "", "Installation profile (minimal)")
	cmd.Flags().BoolVar(&cfg.SkipDatabaseSetup, "skip-database-setup", false, "Skip bundled PostgreSQL deployment and initialization")
	cmd.Flags().BoolVar(&cfg.DryRun, "dry-run", false, "Export Helm commands and values without changing the cluster")
	cmd.Flags().StringVar(&cfg.OutputDir, "output-dir", "kagent-install", "Directory for --dry-run output (must not exist)")
	cmd.Flags().StringVar(&cfg.Provider, "provider", "", "Default model provider, overriding install.defaultModelProvider ("+strings.Join(installModelProviders(), ", ")+")")
	_ = cmd.RegisterFlagCompletionFunc("provider", func(_ *cobra.Command, _ []string, _ string) ([]string, cobra.ShellCompDirective) {
		return installModelProviders(), cobra.ShellCompDirectiveNoFileComp
	})
	_ = cmd.RegisterFlagCompletionFunc("profile", func(_ *cobra.Command, _ []string, _ string) ([]string, cobra.ShellCompDirective) {
		return profiles.Profiles, cobra.ShellCompDirectiveNoFileComp
	})
	return cmd
}

// NewUninstallCmd constructs the kagent uninstall command.
func NewUninstallCmd() *cobra.Command {
	var deleteWorkerPools bool
	cmd := &cobra.Command{
		Use:   "uninstall",
		Short: "Uninstall kagent",
		Long: `Uninstall kagent: the kagent and Substrate Helm releases, their CRDs, the
bundled PostgreSQL and its data, and the ate-system and
podcertificate-controller-system namespaces. Removing the CRDs deletes every
resource created from them, such as agents and model configs.

A database that kagent install did not deploy, such as one used with
--skip-database-setup, stays. The kagent namespace stays.

Self-managed Substrate WorkerPools, ones kagent install did not create, run on
the Substrate that uninstall removes. Uninstall lists them and asks before
deleting them. Without a terminal it stops before deleting anything unless
--delete-worker-pools is set.`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			options, err := connection.OptionsFromCommand(cmd)
			if err != nil {
				return err
			}
			return runUninstall(cmd, options.Namespace, cliconfig.FromContext(cmd.Context()).GetInstall().GetBundledPostgresImage(), deleteWorkerPools)
		},
	}
	cmd.Flags().BoolVar(&deleteWorkerPools, "delete-worker-pools", false, "Delete self-managed Substrate WorkerPools without asking")
	return cmd
}

// providerAPIKey selects the first explicitly set credential, or the fallback
// name used in the missing-credential error. An explicitly empty key stays empty.
func providerAPIKey(provider v1alpha3.ModelProvider) (env.StringVar, bool) {
	keys := installer.ProviderAPIKeys(provider)
	for _, key := range keys {
		if _, set := key.Lookup(); set {
			return key, true
		}
	}
	if len(keys) == 0 {
		return env.StringVar{}, false
	}
	return keys[len(keys)-1], true
}
