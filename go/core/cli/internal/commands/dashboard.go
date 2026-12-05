package commands

import (
	"context"
	"fmt"
	"os/exec"
	"strings"

	"github.com/spf13/cobra"

	"github.com/kagent-dev/kagent/go/core/cli/internal/connection"
)

const defaultUIService = "kagent-ui"

// dashboardUIServiceMissing returns an explanation when the UI Service cannot be
// found, such as when ui.enabled=false skipped it.
func dashboardUIServiceMissing(ctx context.Context, namespace, service string) string {
	output, err := exec.CommandContext(ctx, "kubectl", "-n", namespace, "get", "service", service, "--ignore-not-found", "-o", "name").Output()
	if err == nil && strings.TrimSpace(string(output)) != "" {
		return ""
	}
	return fmt.Sprintf("The kagent UI Service %q is not installed in namespace %q (ui.enabled=false); use --ui-service to name an external UI Service.\n", service, namespace)
}

// NewDashboardCmd constructs the kagent dashboard command.
func NewDashboardCmd() *cobra.Command {
	var service string
	cmd := &cobra.Command{
		Use:   "dashboard",
		Short: "Open the kagent dashboard",
		Long:  `Open the kagent dashboard`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			options, err := connection.OptionsFromCommand(cmd)
			if err != nil {
				return err
			}
			return runDashboard(cmd.Context(), options.Namespace, service)
		},
	}
	cmd.Flags().StringVar(&service, "ui-service", defaultUIService, "Service that serves the kagent UI")
	return cmd
}
