// Copyright 2026 The kagent Authors
// SPDX-License-Identifier: Apache-2.0

package workspace

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	configv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/config/v1"
)

func TestWorkspaceLayout(t *testing.T) {
	const prompt = "Review the change."
	require.Equal(t, prompt, WithLayout(prompt, "/data", "/data/workspace", nil))
	require.Equal(t, prompt, WithLayout(prompt, "/data", "/data/workspace", &configv1.GitWorkspaceConfig{Url: "https://example.com/repo", Ref: "main"}))

	config := &configv1.GitWorkspaceConfig{Repositories: []*configv1.GitRepositoryConfig{
		{Name: "api", Url: "https://example.com/api", Ref: "main"},
		{Name: "frontend", Url: "https://example.com/frontend", Ref: "release"},
	}}
	const checkouts = "\n- api at /data/workspace/api\n- frontend at /data/workspace/frontend\n\n" +
		"Instruction files in sibling checkouts are not loaded automatically at startup."
	require.Equal(t, "Starting directory /data/workspace"+checkouts, WithLayout("", "/data", "/data/workspace", config))
	config.WorkingDir = "frontend/src"
	require.Equal(t, prompt+"\n\nStarting directory /data/workspace/frontend/src"+checkouts, WithLayout(prompt, "/data", "/data/workspace/frontend/src", config))
}

func TestNamedRepositories(t *testing.T) {
	for _, order := range []string{"api-first", "frontend-first"} {
		t.Run("Given two repositories in "+order+" order, when prepared, assert that frontend is the selected directory", func(t *testing.T) {
			fixture, config, apiCommit := repositoryPair(t)
			if order == "frontend-first" {
				config.Repositories[0], config.Repositories[1] = config.Repositories[1], config.Repositories[0]
			}
			root := t.TempDir()
			require.NoError(t, Initialize(t.Context(), root, config))
			cwd, err := ResolveWorkingDirectory(root, config)
			require.NoError(t, err)
			require.Equal(t, filepath.Join(Path(root), "frontend"), cwd)
			require.Equal(t, fixture.commit, runGit(t, cwd, "rev-parse", "HEAD"))
			require.Equal(t, apiCommit, runGit(t, filepath.Join(cwd, "../api"), "rev-parse", "HEAD"))
			first, err := os.ReadFile(filepath.Join(cwd, "README.md"))
			require.NoError(t, err)
			sibling, err := os.ReadFile(filepath.Join(cwd, "../api/README.md"))
			require.NoError(t, err)
			require.Equal(t, "initial repository instructions\n", string(first))
			require.Equal(t, "api repository\n", string(sibling))
			var saved receipt
			data, err := os.ReadFile(filepath.Join(root, stateDirectory, "complete.json"))
			require.NoError(t, err)
			require.NoError(t, json.Unmarshal(data, &saved))
			require.Equal(t, map[string]string{"frontend": fixture.commit, "api": apiCommit}, saved.Commits)

			fixture.server.Close()
			one, two := t.TempDir(), t.TempDir()
			require.NoError(t, os.CopyFS(one, os.DirFS(root)))
			require.NoError(t, os.CopyFS(two, os.DirFS(root)))
			for _, name := range []string{"frontend", "api"} {
				dir := filepath.Join(Path(one), name)
				require.NoError(t, os.WriteFile(filepath.Join(dir, "README.md"), []byte("edited"), 0o644))
				runGit(t, dir, "add", ".")
				runGit(t, dir, "commit", "-m", "private edit")
			}
			require.NoError(t, Initialize(t.Context(), one, config))
			require.NoError(t, Initialize(t.Context(), two, config))
			for _, name := range []string{"frontend", "api"} {
				require.NotEqual(t, runGit(t, filepath.Join(Path(one), name), "rev-parse", "HEAD"), runGit(t, filepath.Join(Path(two), name), "rev-parse", "HEAD"))
			}
		})
	}
}

func TestNamedRepositoryDepth(t *testing.T) {
	fixture, config, _ := repositoryPair(t)
	work := filepath.Join(fixture.root, "work")
	for _, message := range []string{"second", "third"} {
		runGit(t, work, "commit", "--allow-empty", "-m", message)
	}
	runGit(t, work, "push", filepath.Join(fixture.root, "repo.git"), "HEAD:main")
	api, frontend := config.Repositories[0], config.Repositories[1]
	frontend.Ref = "main"
	frontend.Depth = new(int32(2))
	full := &configv1.GitRepositoryConfig{Name: "full", Url: frontend.Url, Ref: "main", Depth: new(int32(0))}
	for _, repos := range [][]*configv1.GitRepositoryConfig{{api, frontend, full}, {full, frontend, api}} {
		config.Repositories = repos
		root := t.TempDir()
		require.NoError(t, Initialize(t.Context(), root, config))
		for name, count := range map[string]string{"api": "1", "frontend": "2", "full": "3"} {
			require.Equal(t, count, runGit(t, filepath.Join(Path(root), name), "rev-list", "--count", "HEAD"), name)
		}
	}
}

func TestNamedReceiptSize(t *testing.T) {
	saved := receipt{Version: 2, Input: strings.Repeat("a", 64), Commits: make(map[string]string)}
	for i := range 16 {
		saved.Commits[fmt.Sprintf("%063d", i)] = strings.Repeat("b", 64)
	}
	data, err := json.Marshal(saved)
	require.NoError(t, err)
	path := filepath.Join(t.TempDir(), "complete.json")
	require.NoError(t, os.WriteFile(path, data, 0o600))
	got, err := readReceipt(path, saved.Input)
	require.NoError(t, err)
	require.Equal(t, saved, got)

	// Trailing spaces keep the JSON valid so only the size check can reject it.
	data = append(data, strings.Repeat(" ", 4*1024+1-len(data))...)
	require.NoError(t, os.WriteFile(path, data, 0o600))
	_, err = readReceipt(path, saved.Input)
	require.ErrorContains(t, err, "small regular file")
}

func TestNamedRepositoryPublicationRecovery(t *testing.T) {
	for _, phase := range []string{"staged", "published"} {
		t.Run("Given a "+phase+" pair, when initialization resumes, assert that both checkouts survive without fetching", func(t *testing.T) {
			fixture, config, apiCommit := repositoryPair(t)
			root := t.TempDir()
			require.NoError(t, Initialize(t.Context(), root, config))
			fixture.server.Close()
			state := filepath.Join(root, stateDirectory)
			require.NoError(t, os.Rename(filepath.Join(state, "complete.json"), filepath.Join(state, "prepared.json")))
			if phase == "staged" {
				require.NoError(t, os.Rename(Path(root), filepath.Join(state, "staging")))
			}
			require.NoError(t, Initialize(t.Context(), root, config))
			require.Equal(t, apiCommit, runGit(t, filepath.Join(Path(root), "api"), "rev-parse", "HEAD"))
			require.Equal(t, fixture.commit, runGit(t, filepath.Join(Path(root), "frontend"), "rev-parse", "HEAD"))
		})
	}
}

func TestPairFailureDoesNotPublish(t *testing.T) {
	_, config, _ := repositoryPair(t)
	config.Repositories[1].Ref = "missing-branch"
	root := t.TempDir()
	require.Error(t, Initialize(t.Context(), root, config))
	require.NoDirExists(t, Path(root))
	require.NoFileExists(t, filepath.Join(root, stateDirectory, "complete.json"))
}

func TestWorkingDirectoryPreparation(t *testing.T) {
	for _, scenario := range []struct{ path, want string }{
		{".", ""}, {"frontend", ""}, {"api/src", ""},
		{"api/missing", "workingDir \"api/missing\" is unavailable"}, {"api/README.md", "not a directory"},
		{"api/escape", "leaves the workspace"},
	} {
		t.Run("Given named repositories, when selecting "+strings.ReplaceAll(scenario.path, "/", "_")+", assert that preparation validates the directory", func(t *testing.T) {
			_, config, _ := repositoryPair(t)
			config.WorkingDir = scenario.path
			root := t.TempDir()
			err := Initialize(t.Context(), root, config)
			if scenario.want != "" {
				require.ErrorContains(t, err, scenario.want)
				require.NoDirExists(t, Path(root))
				return
			}
			require.NoError(t, err)
			cwd, err := ResolveWorkingDirectory(root, config)
			require.NoError(t, err)
			require.Equal(t, filepath.Join(Path(root), scenario.path), cwd)
		})
	}
}

func TestRestoreWorkingDirectory(t *testing.T) {
	fixture, config, _ := repositoryPair(t)
	config.WorkingDir = "api/src"
	data := t.TempDir()
	require.NoError(t, Initialize(t.Context(), data, config))
	fixture.server.Close()

	api := filepath.Join(Path(data), "api")
	require.NoError(t, os.Rename(filepath.Join(api, "src"), filepath.Join(api, "app")))
	fork := t.TempDir()
	require.NoError(t, os.CopyFS(fork, os.DirFS(data)))
	for action, dir := range map[string]string{"waking the session": data, "starting a checkpoint fork": fork} {
		t.Run("Given a renamed working directory, when "+action+", assert that the workspace root is used without undoing the rename", func(t *testing.T) {
			require.NoError(t, Initialize(t.Context(), dir, config))
			cwd, err := ResolveWorkingDirectory(dir, config)
			require.NoError(t, err)
			require.Equal(t, Path(dir), cwd)
			require.Contains(t, WithLayout("", dir, cwd, config), "Starting directory "+cwd+"\n")
			require.NoDirExists(t, filepath.Join(cwd, "api/src"))
			require.FileExists(t, filepath.Join(cwd, "api/app/example.txt"))
		})
	}

	t.Run("Given a removed checkout, when resuming, assert that the workspace root is used", func(t *testing.T) {
		require.NoError(t, os.RemoveAll(api))
		require.NoError(t, Initialize(t.Context(), data, config))
		cwd, err := ResolveWorkingDirectory(data, config)
		require.NoError(t, err)
		require.Equal(t, Path(data), cwd)
		require.NoDirExists(t, api)
	})
}

func TestRestoreRejectsInvalidWorkingDirectory(t *testing.T) {
	data := t.TempDir()
	root := Path(data)
	require.NoError(t, os.Mkdir(root, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(root, "file"), nil, 0o644))
	require.NoError(t, os.Symlink(t.TempDir(), filepath.Join(root, "outside")))
	for _, path := range []string{"file", "outside", "outside/missing"} {
		t.Run("Given a restored workspace, when selecting "+strings.ReplaceAll(path, "/", "_")+", assert that startup fails", func(t *testing.T) {
			_, err := ResolveWorkingDirectory(data, &configv1.GitWorkspaceConfig{WorkingDir: path})
			require.Error(t, err)
		})
	}
}

func TestNamedWorkspaceValidation(t *testing.T) {
	for _, scenario := range []struct {
		name   string
		mutate func(*configv1.GitWorkspaceConfig)
	}{
		{"duplicate names", func(c *configv1.GitWorkspaceConfig) { c.Repositories[1].Name = "api" }},
		{"unnamed checkout", func(c *configv1.GitWorkspaceConfig) { c.Repositories[0].Name = "" }},
		{"escaping name", func(c *configv1.GitWorkspaceConfig) { c.Repositories[0].Name = "../api" }},
		{"unknown checkout", func(c *configv1.GitWorkspaceConfig) { c.WorkingDir = "api-v2/src" }},
		{"escaping directory", func(c *configv1.GitWorkspaceConfig) { c.WorkingDir = "frontend/../api" }},
		{"absolute directory", func(c *configv1.GitWorkspaceConfig) { c.WorkingDir = "/tmp" }},
		{"mixed source forms", func(c *configv1.GitWorkspaceConfig) { c.Url, c.Ref = "https://example.com/repo", "main" }},
	} {
		t.Run("Given "+scenario.name+", when validating the workspace, assert that it is rejected", func(t *testing.T) {
			c := &configv1.GitWorkspaceConfig{Repositories: []*configv1.GitRepositoryConfig{
				{Name: "api", Url: "https://example.com/api", Ref: "main"}, {Name: "frontend", Url: "https://example.com/frontend", Ref: "main"},
			}}
			scenario.mutate(c)
			require.Error(t, Validate(c))
		})
	}
}

func repositoryPair(t *testing.T) (repositoryFixture, *configv1.GitWorkspaceConfig, string) {
	t.Helper()
	fixture := repository(t, false, "sha1")
	runGit(t, fixture.root, "clone", "work", "api-work")
	dir := filepath.Join(fixture.root, "api-work")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "README.md"), []byte("api repository\n"), 0o644))
	require.NoError(t, os.Mkdir(filepath.Join(dir, "src"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "src/example.txt"), []byte("source\n"), 0o644))
	require.NoError(t, os.Symlink(t.TempDir(), filepath.Join(dir, "escape")))
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-m", "api fixture")
	commit := runGit(t, dir, "rev-parse", "HEAD")
	runGit(t, fixture.root, "clone", "--bare", "api-work", "api.git")
	return fixture, &configv1.GitWorkspaceConfig{WorkingDir: "frontend", Repositories: []*configv1.GitRepositoryConfig{
		{Name: "api", Url: fixture.server.URL + "/api.git", Ref: commit},
		{Name: "frontend", Url: fixture.config.Url, Ref: fixture.commit},
	}}, commit
}
