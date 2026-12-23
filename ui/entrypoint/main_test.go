package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestMatchesInitScript runs the shell entrypoint this program replaced against the
// same environments and checks both write identical files and warnings.
func TestMatchesInitScript(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not found")
	}
	script, err := os.ReadFile("testdata/init.sh")
	if err != nil {
		t.Fatal(err)
	}
	html, err := os.ReadFile("../index.html")
	if err != nil {
		t.Fatal(err)
	}

	cases := map[string][]string{
		"defaults":                  nil,
		"empty values use defaults": {"KAGENT_UI_API_BASE_URL=", "KAGENT_UI_STREAM_TIMEOUT_MS=", "KAGENT_UI_BASE_PATH="},
		"all set": {
			"KAGENT_UI_API_BASE_URL=https://x.test/api?a=\"b\"&c=<d>\\e",
			"KAGENT_UI_SSO_REDIRECT_PATH=/sso",
			"KAGENT_UI_STREAM_TIMEOUT_MS=0042",
			"KAGENT_UI_ENABLE_MOCK=true",
			"KAGENT_UI_BASE_PATH=/ui/",
		},
		"nested base path":       {"KAGENT_UI_BASE_PATH=/a/b.c~d-e_f"},
		"reserved base path":     {"KAGENT_UI_BASE_PATH=/api/x"},
		"dot segment base path":  {"KAGENT_UI_BASE_PATH=/a/../b"},
		"relative base path":     {"KAGENT_UI_BASE_PATH=ui"},
		"base path with a space": {"KAGENT_UI_BASE_PATH=/u i"},
		"bad timeout":            {"KAGENT_UI_STREAM_TIMEOUT_MS=-1"},
		"extensions": {
			"KAGENT_UI_EXTENSION_B=two=equals=",
			"KAGENT_UI_EXTENSION_A1=digit sorts first",
			"KAGENT_UI_EXTENSION_A=</script>\"\\",
			"KAGENT_UI_EXTENSION_EMPTY=",
			"KAGENT_UI_EXTENSIONLESS=ignored",
		},
	}
	for name, vars := range cases {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			if err := os.MkdirAll(filepath.Join(root, "html"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, "html/index.html"), html, 0o644); err != nil {
				t.Fatal(err)
			}
			patched := strings.NewReplacer(
				"/tmp/", root+"/tmp/",
				"/usr/share/nginx/html/", root+"/html/",
				`exec nginx -g "daemon off;"`, "exit 0",
			).Replace(string(script))
			var stderr bytes.Buffer
			cmd := exec.Command(bash, "-c", patched)
			cmd.Env = append([]string{"PATH=/usr/bin:/bin"}, vars...)
			cmd.Stderr = &stderr
			if err := cmd.Run(); err != nil {
				t.Fatalf("init.sh: %v: %s", err, stderr.String())
			}
			wantConfig, _ := os.ReadFile(filepath.Join(root, "tmp/kagent/env-config.js"))
			wantHTML, _ := os.ReadFile(filepath.Join(root, "tmp/kagent/index.html"))
			wantStderr := strings.ReplaceAll(stderr.String(), "init.sh:", "entrypoint:")

			r, w, _ := os.Pipe()
			saved := os.Stderr
			os.Stderr = w
			gotConfig, basePath := render(cmd.Env)
			gotHTML := setBaseHref(html, basePath)
			os.Stderr = saved
			w.Close()
			var gotStderr bytes.Buffer
			gotStderr.ReadFrom(r)

			if gotConfig != string(wantConfig) {
				t.Errorf("env-config.js differs\n got: %s\nwant: %s", gotConfig, wantConfig)
			}
			if !bytes.Equal(gotHTML, wantHTML) {
				t.Errorf("index.html differs\n got: %s\nwant: %s", gotHTML, wantHTML)
			}
			if gotStderr.String() != wantStderr {
				t.Errorf("stderr differs\n got: %q\nwant: %q", gotStderr.String(), wantStderr)
			}
		})
	}
}

func TestBuiltinSkills(t *testing.T) {
	settings := func(environ ...string) map[string]string {
		t.Helper()
		config, _ := render(environ)
		body := strings.TrimSuffix(strings.TrimPrefix(config, "window.environmentVariables = "), ";\n")
		var got map[string]string
		if err := json.Unmarshal([]byte(body), &got); err != nil {
			t.Fatalf("env-config.js is not a JSON object: %v\n%s", err, config)
		}
		if strings.Contains(config, "</script") {
			t.Errorf("env-config.js can close its <script> element:\n%s", config)
		}
		return got
	}

	catalog := `{"image":"ghcr.io/kagent-dev/kagent/tools@sha256:aaaa","skills":[{"name":"a","description":"Says \"hi\" \\ then </script>"}]}`
	if got := settings("KAGENT_UI_BUILTIN_SKILLS=" + catalog)["BUILTIN_SKILLS"]; got != catalog {
		t.Errorf("BUILTIN_SKILLS = %q, want %q", got, catalog)
	}
	pretty := "{\n\t\"skills\": []\r\n}"
	if got := settings("KAGENT_UI_BUILTIN_SKILLS=" + pretty)["BUILTIN_SKILLS"]; got != pretty {
		t.Errorf("BUILTIN_SKILLS = %q, want %q", got, pretty)
	}
	if got, ok := settings()["BUILTIN_SKILLS"]; ok {
		t.Errorf("BUILTIN_SKILLS = %q without KAGENT_UI_BUILTIN_SKILLS, want it absent", got)
	}
}

func TestVersionCommitAndBuildDate(t *testing.T) {
	scenarios := []struct {
		name    string
		environ []string
		want    map[string]string
	}{
		{
			name:    "Given a chart version and an image commit, when rendered, assert that both arrive",
			environ: []string{"KAGENT_UI_VERSION=2026.11.1-patch.0", "KAGENT_UI_COMMIT=a1b2c3d4e5f6"},
			want:    map[string]string{"VERSION": "2026.11.1-patch.0", "COMMIT": "a1b2c3d4e5f6"},
		},
		{
			name:    "Given only a commit, when rendered, assert that the version is absent",
			environ: []string{"KAGENT_UI_VERSION=", "KAGENT_UI_COMMIT=a1b2c3d4e5f6"},
			want:    map[string]string{"COMMIT": "a1b2c3d4e5f6"},
		},
		{
			name:    "Given an image build date, when rendered, assert that it arrives",
			environ: []string{"KAGENT_UI_COMMIT=a1b2c3d4e5f6", "KAGENT_UI_BUILD_DATE=2026-12-10T08:30:00Z"},
			want:    map[string]string{"COMMIT": "a1b2c3d4e5f6", "BUILD_DATE": "2026-12-10T08:30:00Z"},
		},
		{
			name:    "Given an empty build date, when rendered, assert that it is absent",
			environ: []string{"KAGENT_UI_VERSION=2026.11.1-patch.0", "KAGENT_UI_BUILD_DATE="},
			want:    map[string]string{"VERSION": "2026.11.1-patch.0"},
		},
		{
			name: "Given none of them, when rendered, assert that all are absent",
			want: map[string]string{},
		},
	}
	for _, s := range scenarios {
		t.Run(s.name, func(t *testing.T) {
			config, _ := render(s.environ)
			body := strings.TrimSuffix(strings.TrimPrefix(config, "window.environmentVariables = "), ";\n")
			var got map[string]string
			if err := json.Unmarshal([]byte(body), &got); err != nil {
				t.Fatalf("env-config.js is not a JSON object: %v\n%s", err, config)
			}
			for _, key := range []string{"VERSION", "COMMIT", "BUILD_DATE"} {
				want, wantOK := s.want[key]
				if value, ok := got[key]; ok != wantOK || value != want {
					t.Errorf("%s = %q (present %v), want %q (present %v)", key, value, ok, want, wantOK)
				}
			}
		})
	}
}

func TestInstallSettings(t *testing.T) {
	config, _ := render([]string{
		"KAGENT_UI_INSTALL_NAMESPACE=agents",
		"KAGENT_UI_TOOL_SERVER=my-rel-tool-server",
		"KAGENT_UI_HARNESS_WORKER_POOL=gpu-pool",
		"KAGENT_UI_HARNESS_SNAPSHOT_LOCATION=s3://team-bucket/snapshots/",
		"KAGENT_UI_RELEASE_NAME=my-rel",
		"KAGENT_UI_RELEASE_NAMESPACE=other-ns",
		"KAGENT_UI_CHART_VERSION=1.2.3",
		"KAGENT_UI_CHART_REF=oci://registry.example.com/charts/kagent",
		"KAGENT_UI_ENABLE_TOOLS_HINT=false",
		"KAGENT_UI_DOCS_URL=https://docs.example.com/kagent",
		"KAGENT_UI_SHOW_COMMUNITY_LINKS=false",
	})
	body := strings.TrimSuffix(strings.TrimPrefix(config, "window.environmentVariables = "), ";\n")
	var got map[string]string
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatalf("env-config.js is not a JSON object: %v\n%s", err, config)
	}
	want := map[string]string{
		"INSTALL_NAMESPACE":         "agents",
		"TOOL_SERVER":               "my-rel-tool-server",
		"HARNESS_WORKER_POOL":       "gpu-pool",
		"HARNESS_SNAPSHOT_LOCATION": "s3://team-bucket/snapshots/",
		"RELEASE_NAME":              "my-rel",
		"RELEASE_NAMESPACE":         "other-ns",
		"CHART_VERSION":             "1.2.3",
		"CHART_REF":                 "oci://registry.example.com/charts/kagent",
		"ENABLE_TOOLS_HINT":         "false",
		"DOCS_URL":                  "https://docs.example.com/kagent",
		"SHOW_COMMUNITY_LINKS":      "false",
	}
	for key, value := range want {
		if got[key] != value {
			t.Errorf("%s = %q, want %q", key, got[key], value)
		}
	}

	config, _ = render([]string{"KAGENT_UI_CHART_REF=   ", "KAGENT_UI_DOCS_URL=\t"})
	if strings.Contains(config, "CHART_REF") || strings.Contains(config, "DOCS_URL") {
		t.Errorf("env-config.js names settings that hold only whitespace:\n%s", config)
	}

	config, _ = render(nil)
	if strings.Contains(config, "RELEASE_NAME") || strings.Contains(config, "CHART_VERSION") || strings.Contains(config, "HARNESS_WORKER_POOL") ||
		strings.Contains(config, "CHART_REF") || strings.Contains(config, "ENABLE_TOOLS_HINT") ||
		strings.Contains(config, "DOCS_URL") || strings.Contains(config, "SHOW_COMMUNITY_LINKS") {
		t.Errorf("env-config.js names install settings that were not set:\n%s", config)
	}
}

func TestExtensionValues(t *testing.T) {
	scenarios := []struct {
		name    string
		environ []string
		want    map[string]string
	}{
		{
			name:    "Given an extension setting, when its value has LF line breaks, assert that every line arrives",
			environ: []string{"KAGENT_UI_EXTENSION_CSS=a { color: red; }\nb { color: blue; }"},
			want:    map[string]string{"KAGENT_UI_EXTENSION_CSS": "a { color: red; }\nb { color: blue; }"},
		},
		{
			name:    "Given two extension settings, when one value has CRLF line breaks, assert that both arrive whole",
			environ: []string{"KAGENT_UI_EXTENSION_CSS=a{}\r\nb{}", "KAGENT_UI_EXTENSION_OTHER=kept"},
			want:    map[string]string{"KAGENT_UI_EXTENSION_CSS": "a{}\r\nb{}", "KAGENT_UI_EXTENSION_OTHER": "kept"},
		},
		{
			name:    "Given an extension setting, when a later line of its value looks like another setting, assert that it stays in the value",
			environ: []string{"KAGENT_UI_EXTENSION_MSG=hello\nKAGENT_UI_EXTENSION_ADMIN=true"},
			want:    map[string]string{"KAGENT_UI_EXTENSION_MSG": "hello\nKAGENT_UI_EXTENSION_ADMIN=true"},
		},
	}
	for _, s := range scenarios {
		t.Run(s.name, func(t *testing.T) {
			config, _ := render(s.environ)
			body := strings.TrimSuffix(strings.TrimPrefix(config, "window.environmentVariables = "), ";\n")
			var got map[string]string
			if err := json.Unmarshal([]byte(body), &got); err != nil {
				t.Fatalf("env-config.js is not a JSON object: %v\n%s", err, config)
			}
			for key := range got {
				if _, ok := s.want[key]; !ok && strings.HasPrefix(key, "KAGENT_UI_EXTENSION_") {
					t.Errorf("unexpected setting %s = %q", key, got[key])
				}
			}
			for key, want := range s.want {
				if got[key] != want {
					t.Errorf("%s = %q, want %q", key, got[key], want)
				}
			}
		})
	}
}
