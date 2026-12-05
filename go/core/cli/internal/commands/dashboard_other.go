//go:build !darwin

package commands

import (
	"context"
	"fmt"
	"os"
)

func runDashboard(ctx context.Context, namespace, service string) error {
	if missing := dashboardUIServiceMissing(ctx, namespace, service); missing != "" {
		fmt.Fprint(os.Stderr, missing)
		return nil
	}

	fmt.Fprintln(os.Stderr, "Dashboard is not available on this platform")
	fmt.Fprintln(os.Stderr, "You can easily start the dashboard by running:")
	fmt.Fprintf(os.Stderr, "kubectl port-forward -n %s service/%s 8082:8080\n", namespace, service)
	fmt.Fprintln(os.Stderr, "and then opening http://localhost:8082 in your browser")
	return nil
}
