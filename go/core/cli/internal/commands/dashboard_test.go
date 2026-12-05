package commands

import (
	"io"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"

	"github.com/kagent-dev/kagent/go/core/cli/internal/connection"
)

func TestDashboardRequiresInstalledUIService(t *testing.T) {
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		t.Skip("uses a shell script and the non-darwin dashboard output")
	}
	dir := t.TempDir()
	script := "#!/bin/sh\ncase \"$*\" in *\" get service \"*) printf '%s' \"$KUBECTL_OUT\";; esac\n"
	require.NoError(t, os.WriteFile(filepath.Join(dir, "kubectl"), []byte(script), 0o700))
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	run := func(t *testing.T) string {
		root := &cobra.Command{Use: "kagent"}
		connection.RegisterFlags(root.PersistentFlags())
		root.AddCommand(NewDashboardCmd())
		root.SetArgs([]string{"dashboard"})
		old := os.Stderr
		r, w, err := os.Pipe()
		require.NoError(t, err)
		os.Stderr = w
		defer func() { os.Stderr = old }()
		require.NoError(t, root.ExecuteContext(t.Context()))
		require.NoError(t, w.Close())
		out, err := io.ReadAll(r)
		require.NoError(t, err)
		require.NoError(t, r.Close())
		return string(out)
	}

	t.Setenv("KUBECTL_OUT", "")
	stderr := run(t)
	require.Contains(t, stderr, "UI Service \"kagent-ui\" is not installed")
	require.NotContains(t, stderr, "kubectl port-forward")

	t.Setenv("KUBECTL_OUT", "service/kagent-ui\n")
	require.Contains(t, run(t), "service/kagent-ui 8082:8080")
}
