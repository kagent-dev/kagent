package commands

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestDashboardPortForward(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses shell scripts as subprocess stand-ins")
	}

	const ready = "printf 'Forwarding from 127.0.0.1:8082 -> 8080\\n'\nexec sleep 30\n"
	for _, tc := range []struct {
		name        string
		getService  string
		portForward string
		wantErr     string
	}{
		{
			name:        "Given the UI Service, when kagent dashboard runs and forwarding is ready, assert that it opens the browser",
			portForward: ready,
		},
		{
			name:        "Given the UI Service, when the port-forward fails, assert that it reports the kubectl error without opening a browser",
			portForward: "echo 'service not found' >&2\nexit 1\n",
			wantErr:     "kubectl port-forward: exit status 1: service not found",
		},
		{
			name:        "Given no UI Service, when kagent dashboard runs, assert that it says the UI is not installed without port-forwarding",
			getService:  `echo 'Error from server (NotFound): services "kagent-ui" not found' >&2` + "\nexit 1\n",
			portForward: ready,
			wantErr:     "the kagent UI is not installed in namespace kagent: service kagent-ui not found",
		},
		{
			name:        "Given a missing namespace, when kagent dashboard runs, assert that it reports a lookup failure",
			getService:  `echo 'Error from server (NotFound): namespaces "kagent" not found' >&2` + "\nexit 1\n",
			portForward: ready,
			wantErr:     `check for the kagent UI service: exit status 1: Error from server (NotFound): namespaces "kagent" not found`,
		},
		{
			name:        "Given an unreachable cluster, when kagent dashboard runs, assert that it reports the cluster error without port-forwarding",
			getService:  "echo 'Unable to connect to the server: dial tcp 127.0.0.1:6443: connect: connection refused' >&2\nexit 1\n",
			portForward: ready,
			wantErr:     "check for the kagent UI service: exit status 1: Unable to connect to the server",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			browser := "xdg-open"
			if runtime.GOOS == "darwin" {
				browser = "open"
			}
			getService := tc.getService
			if getService == "" {
				getService = "exit 0\n"
			}
			kubectl := "#!/bin/sh\nfor arg in \"$@\"; do\n  if [ \"$arg\" = get ]; then\n" + getService + "  fi\ndone\nprintf 'port-forward\\n' >> \"$DASHBOARD_TEST_CALLS\"\n" + tc.portForward
			require.NoError(t, os.WriteFile(filepath.Join(dir, "kubectl"), []byte(kubectl), 0o700))
			require.NoError(t, os.WriteFile(filepath.Join(dir, browser), []byte("#!/bin/sh\nprintf '%s' \"$1\" > \"$DASHBOARD_TEST_URL\"\n"), 0o700))
			t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
			openedURL := filepath.Join(dir, "url")
			t.Setenv("DASHBOARD_TEST_URL", openedURL)
			calls := filepath.Join(dir, "calls")
			t.Setenv("DASHBOARD_TEST_CALLS", calls)

			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			cmd := NewDashboardCmd()
			cmd.SetContext(ctx)
			cmd.SetIn(strings.NewReader("\n"))
			var stdout bytes.Buffer
			cmd.SetOut(&stdout)

			err := runDashboard(cmd, "kagent")
			require.NoError(t, ctx.Err())
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				require.Empty(t, stdout.String())
				require.NoFileExists(t, openedURL)
				if tc.getService != "" {
					require.NoFileExists(t, calls, "port-forward must not start when the UI service check fails")
				}
				return
			}
			require.NoError(t, err)
			forwarded, err := os.ReadFile(calls)
			require.NoError(t, err)
			require.Equal(t, "port-forward\n", string(forwarded))
			url, err := os.ReadFile(openedURL)
			require.NoError(t, err)
			require.Equal(t, "http://localhost:8082", string(url))
			require.Contains(t, stdout.String(), string(url))
		})
	}
}
