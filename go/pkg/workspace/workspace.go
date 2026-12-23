// Copyright 2026 The kagent Authors
// SPDX-License-Identifier: Apache-2.0

// Package workspace owns repository initialization and its durable receipt.
package workspace

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"

	"buf.build/go/protovalidate"
	"google.golang.org/protobuf/proto"

	configv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/config/v1"
	"github.com/kagent-dev/kagent/go/pkg/logging"
)

// StartupTimeout bounds checkout and fits inside the platform wakeup probe.
const StartupTimeout = 3 * time.Minute

const stateDirectory = ".kagent-workspace"

// Sixteen 63-byte names and SHA-256 commits fit in less than 3 KiB of JSON.
const maxReceiptBytes = 4 * 1024

var repositoryNamePattern = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)

var commitPattern = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)

var diagnosticURLPattern = regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.-]*://[^\s]+`)

type receipt struct {
	Version int               `json:"version"`
	Input   string            `json:"input"`
	Commit  string            `json:"commit,omitempty"`
	Commits map[string]string `json:"commits,omitempty"`
}

// Path is the workspace root shared by a runtime and its subagents.
func Path(dataDir string) string { return filepath.Join(dataDir, "workspace") }

// Validate checks source syntax without contacting Git or reading credentials.
func Validate(config *configv1.GitWorkspaceConfig) error {
	if config == nil {
		return nil
	}
	if err := protovalidate.Validate(config); err != nil {
		return fmt.Errorf("invalid workspace source: %w", err)
	}
	for _, source := range repositories(config) {
		if source == nil {
			return fmt.Errorf("workspace repository must not be null")
		}
		if err := validateSource(source.Url, source.Ref); err != nil {
			return fmt.Errorf("workspace repository %q: %w", source.Name, err)
		}
	}
	return nil
}

func validateSource(repositoryURL, ref string) error {
	u, err := url.Parse(repositoryURL)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || strings.Contains(u.Hostname(), "*") || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.ContainsAny(repositoryURL, "\\\x00\r\n#") {
		return fmt.Errorf("workspace URL must be HTTPS without credentials, a query, or a fragment")
	}
	for part := range strings.SplitSeq(ref, "/") {
		if part == "" || strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".") || strings.HasSuffix(part, ".lock") || strings.Contains(part, "..") {
			return fmt.Errorf("workspace ref must be a branch, tag, or full commit")
		}
	}
	return nil
}

func repositories(config *configv1.GitWorkspaceConfig) []*configv1.GitRepositoryConfig {
	if len(config.Repositories) > 0 {
		return config.Repositories
	}
	return []*configv1.GitRepositoryConfig{{Url: config.Url, Ref: config.Ref, Depth: config.Depth, Authorization: config.Authorization}}
}

// WithLayout appends the named checkout locations to the Agent's instructions.
func WithLayout(instructions, dataDir, workingDir string, config *configv1.GitWorkspaceConfig) string {
	if len(config.GetRepositories()) == 0 {
		return instructions
	}
	var note strings.Builder
	if instructions != "" {
		note.WriteString(instructions)
		note.WriteString("\n\n")
	}
	fmt.Fprintf(&note, "Starting directory %s\n", workingDir)
	for _, repo := range config.Repositories {
		fmt.Fprintf(&note, "- %s at %s\n", repo.Name, filepath.Join(Path(dataDir), repo.Name))
	}
	note.WriteString("\nInstruction files in sibling checkouts are not loaded automatically at startup.")
	return note.String()
}

// ResolveWorkingDirectory selects the startup directory after Initialize.
// Preparation already checked the original checkout. A restored session may
// have renamed or removed that directory since then.
func ResolveWorkingDirectory(dataDir string, config *configv1.GitWorkspaceConfig) (string, error) {
	root, relative := Path(dataDir), config.GetWorkingDir()
	if relative == "" {
		return root, nil
	}
	err := checkWorkingDirectory(root, relative)
	if err == nil {
		return filepath.Join(root, relative), nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	// A missing child of an escaping symlink also reports ENOENT.
	// Confirm the directory is missing within the workspace before falling back.
	base, openErr := os.OpenRoot(root)
	if openErr != nil {
		if _, statErr := os.Lstat(root); errors.Is(statErr, os.ErrNotExist) {
			return root, nil
		}
		return "", fmt.Errorf("open workspace root: %w", openErr)
	}
	defer base.Close()
	if _, statErr := base.Stat(relative); !errors.Is(statErr, os.ErrNotExist) {
		return "", err
	}
	return root, nil
}

func checkWorkingDirectory(root, relative string) error {
	directory := filepath.Join(root, relative)
	resolvedRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return fmt.Errorf("resolve workspace root: %w", err)
	}
	resolved, err := filepath.EvalSymlinks(directory)
	if err != nil {
		return fmt.Errorf("workspace workingDir %q is unavailable: %w", relative, err)
	}
	within, err := filepath.Rel(resolvedRoot, resolved)
	if err != nil || within == ".." || strings.HasPrefix(within, ".."+string(filepath.Separator)) {
		return fmt.Errorf("workspace workingDir %q leaves the workspace", relative)
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return fmt.Errorf("inspect workspace workingDir %q: %w", relative, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("workspace workingDir %q is not a directory", relative)
	}
	return nil
}

// Initialize prepares a fresh workspace once. Completion is stored outside the
// checkout: later edits, commits, or removal of .git never cause a new fetch.
// The caller invokes this once during startup, before serving runtime traffic.
func Initialize(ctx context.Context, dataDir string, config *configv1.GitWorkspaceConfig) error {
	if config == nil {
		return nil
	}
	if err := Validate(config); err != nil {
		return err
	}
	if !filepath.IsAbs(dataDir) {
		return fmt.Errorf("workspace data directory must be absolute")
	}
	raw, err := proto.MarshalOptions{Deterministic: true}.Marshal(config)
	if err != nil {
		return fmt.Errorf("encode workspace input: %w", err)
	}
	digest := sha256.Sum256(raw)
	input := hex.EncodeToString(digest[:])
	state := filepath.Join(dataDir, stateDirectory)
	if err := ensureDirectory(state); err != nil {
		return err
	}
	complete := filepath.Join(state, "complete.json")
	if _, err := readReceipt(complete, input); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	prepared := filepath.Join(state, "prepared.json")
	ctx, cancel := context.WithTimeout(ctx, StartupTimeout)
	defer cancel()
	staging := filepath.Join(state, "staging")
	destination := Path(dataDir)
	if _, err := readReceipt(prepared, input); errors.Is(err, os.ErrNotExist) {
		if err := requireEmpty(destination); err != nil {
			return err
		}
		// This path is owned exclusively by unfinished initialization. Never
		// remove the published checkout when recovering a partial fetch.
		if err := os.RemoveAll(staging); err != nil {
			return fmt.Errorf("remove incomplete workspace staging: %w", err)
		}
		if err := os.Mkdir(staging, 0o755); err != nil {
			return fmt.Errorf("create workspace staging: %w", err)
		}
		saved := receipt{Version: 1, Input: input}
		if len(config.Repositories) > 0 {
			saved.Version, saved.Commits = 2, make(map[string]string)
		}
		for _, source := range repositories(config) {
			directory := filepath.Join(staging, source.Name)
			if source.Name != "" {
				if err := os.Mkdir(directory, 0o755); err != nil {
					return fmt.Errorf("create checkout %q: %w", source.Name, err)
				}
			}
			commit, err := checkout(ctx, directory, source)
			if err != nil {
				return fmt.Errorf("prepare repository %q: %w", source.Name, err)
			}
			if saved.Version == 1 {
				saved.Commit = commit
			} else {
				saved.Commits[source.Name] = commit
			}
		}
		if err := checkWorkingDirectory(staging, config.WorkingDir); err != nil {
			return err
		}
		data, err := json.Marshal(saved)
		if err != nil {
			return fmt.Errorf("encode workspace receipt: %w", err)
		}
		if err := os.WriteFile(prepared+".tmp", data, 0o600); err != nil {
			return fmt.Errorf("write workspace receipt: %w", err)
		}
		if err := os.Rename(prepared+".tmp", prepared); err != nil {
			return fmt.Errorf("publish workspace receipt: %w", err)
		}
	} else if err != nil {
		return err
	}
	if info, err := os.Lstat(staging); err == nil {
		if !info.IsDir() {
			return fmt.Errorf("workspace staging must be a directory, not a symlink")
		}
		if err := verifyPreparedCommit(ctx, staging, prepared, input); err != nil {
			return err
		}
		if err := requireEmpty(destination); err != nil {
			return err
		}
		if err := os.Remove(destination); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("remove empty workspace directory: %w", err)
		}
		if err := os.Rename(staging, destination); err != nil {
			return fmt.Errorf("publish workspace checkout: %w", err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspect workspace staging: %w", err)
	} else {
		// A crash may have interrupted completion after the directory rename.
		if err := verifyPreparedCommit(ctx, destination, prepared, input); err != nil {
			return err
		}
	}
	if err := os.Rename(prepared, complete); err != nil {
		return fmt.Errorf("finish workspace initialization: %w", err)
	}
	return nil
}

func verifyPreparedCommit(ctx context.Context, directory, prepared, input string) error {
	saved, err := readReceipt(prepared, input)
	if err != nil {
		return err
	}
	commits := saved.Commits
	if saved.Version == 1 {
		commits = map[string]string{"": saved.Commit}
	}
	for name, commit := range commits {
		head, err := git(ctx, filepath.Join(directory, name), "rev-parse", "HEAD")
		if err != nil {
			return fmt.Errorf("verify unfinished workspace repository %q: %w", name, err)
		}
		if strings.TrimSpace(string(head)) != commit {
			return fmt.Errorf("workspace does not match unfinished initialization for repository %q", name)
		}
	}
	return nil
}

func ensureDirectory(path string) error {
	if err := os.MkdirAll(path, 0o700); err != nil {
		return fmt.Errorf("create workspace state directory: %w", err)
	}
	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("inspect workspace state: %w", err)
	}
	if !info.IsDir() {
		return fmt.Errorf("workspace state must be a directory, not a symlink")
	}
	return nil
}

func readReceipt(path, input string) (receipt, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return receipt{}, fmt.Errorf("inspect workspace receipt: %w", err)
	}
	if !info.Mode().IsRegular() || info.Size() > maxReceiptBytes {
		return receipt{}, fmt.Errorf("workspace receipt must be a small regular file")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return receipt{}, fmt.Errorf("read workspace receipt: %w", err)
	}
	var value receipt
	if err := json.Unmarshal(data, &value); err != nil {
		return receipt{}, fmt.Errorf("decode workspace receipt: %w", err)
	}
	valid := value.Version == 1 && commitPattern.MatchString(value.Commit) && len(value.Commits) == 0
	if value.Version == 2 && value.Commit == "" && len(value.Commits) > 0 {
		valid = true
		for name, commit := range value.Commits {
			if !repositoryNamePattern.MatchString(name) || !commitPattern.MatchString(commit) {
				valid = false
			}
		}
	}
	if !valid || value.Input != input {
		return receipt{}, fmt.Errorf("workspace receipt conflicts with the configured source")
	}
	return value, nil
}

func requireEmpty(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect workspace: %w", err)
	}
	if !info.IsDir() {
		return fmt.Errorf("uninitialized workspace must be an empty directory")
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		return fmt.Errorf("read workspace directory: %w", err)
	}
	if len(entries) != 0 {
		return fmt.Errorf("refusing to replace a nonempty workspace without an initialization receipt")
	}
	return nil
}

func checkout(ctx context.Context, directory string, config *configv1.GitRepositoryConfig) (string, error) {
	transport := []string{"-c", "http.followRedirects=false"}
	if config.Authorization {
		transport = append(transport, "-c", "http.extraHeader=Authorization: kagent-credential-injected")
	}
	// Advertised object IDs identify the format without downloading the default
	// branch. Initialize that format before fetching a SHA-1 or SHA-256 source.
	refs, err := git(ctx, directory, append(transport, "ls-remote", "--", config.Url)...)
	if err != nil {
		return "", fmt.Errorf("read workspace refs: %w", err)
	}
	format, err := advertisedObjectFormat(refs, config.Ref)
	if err != nil {
		return "", err
	}
	if _, err := git(ctx, directory, "init", "--quiet", "--object-format="+format); err != nil {
		return "", fmt.Errorf("initialize workspace repository: %w", err)
	}
	if _, err := git(ctx, directory, "remote", "add", "origin", config.Url); err != nil {
		return "", fmt.Errorf("configure workspace remote: %w", err)
	}
	fetch := append(transport, "fetch", "--quiet", "--no-tags")
	// An explicit zero fetches the full history; unset fetches the selected commit alone.
	if config.Depth == nil {
		fetch = append(fetch, "--depth=1")
	} else if *config.Depth > 0 {
		fetch = append(fetch, "--depth="+strconv.Itoa(int(*config.Depth)))
	}
	if _, err := git(ctx, directory, append(fetch, "origin", config.Ref)...); err != nil {
		return "", fmt.Errorf("fetch workspace ref: %w", err)
	}
	if _, err := git(ctx, directory, "checkout", "--quiet", "--detach", "FETCH_HEAD"); err != nil {
		return "", err
	}
	head, err := git(ctx, directory, "rev-parse", "HEAD")
	if err != nil {
		return "", err
	}
	commit := strings.TrimSpace(string(head))
	if !commitPattern.MatchString(commit) {
		return "", fmt.Errorf("git returned an invalid workspace commit")
	}
	if commitPattern.MatchString(config.Ref) && config.Ref != commit {
		return "", fmt.Errorf("git returned a different commit than requested")
	}
	return commit, nil
}

func advertisedObjectFormat(refs []byte, ref string) (string, error) {
	objectID, _, ok := strings.Cut(string(refs), "\t")
	// Some servers allow fetching a full SHA without advertising any refs.
	// That SHA identifies the object format even when ls-remote is empty.
	if len(refs) == 0 {
		objectID, ok = strings.ToLower(ref), true
	}
	if !ok || !commitPattern.MatchString(objectID) {
		return "", fmt.Errorf("workspace repository did not advertise a supported Git object format")
	}
	if len(objectID) == 64 {
		return "sha256", nil
	}
	return "sha1", nil
}

func git(ctx context.Context, directory string, args ...string) ([]byte, error) {
	args = append([]string{"-c", "core.hooksPath=/dev/null", "-c", "credential.helper=", "-c", "init.templateDir=", "-c", "protocol.allow=never", "-c", "protocol.https.allow=always"}, args...)
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = directory
	// Inherit process plumbing and projected TLS trust, never caller-supplied
	// Git configuration, hooks, credential helpers, or repository overrides.
	for _, variable := range os.Environ() {
		name, _, _ := strings.Cut(variable, "=")
		if !strings.HasPrefix(name, "GIT_") || name == "GIT_SSL_CAINFO" || name == "GIT_SSL_CAPATH" {
			cmd.Env = append(cmd.Env, variable)
		}
	}
	cmd.Env = append(cmd.Env, "GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_LFS_SKIP_SMUDGE=1")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	cmd.WaitDelay = time.Second
	output, err := cmd.Output()
	if err != nil {
		var exitError *exec.ExitError
		if errors.As(err, &exitError) {
			if diagnostic := gitDiagnostic(exitError.Stderr); diagnostic != "" {
				logging.FromContext(ctx).ErrorContext(ctx, "workspace Git command failed", "error", err, "stderr", diagnostic)
			}
		}
		return nil, fmt.Errorf("workspace Git command failed: %w", err)
	}
	return output, nil
}

// gitDiagnostic keeps a bounded tail of local Git diagnostics. Remote messages
// may echo gateway-injected credentials; URLs and authorization headers can also
// contain secrets. These details belong only in runtime logs, never public status.
func gitDiagnostic(stderr []byte) string {
	text := strings.Map(func(r rune) rune {
		if (unicode.IsControl(r) && r != '\n' && r != '\t') || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, string(stderr))
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		lower := strings.ToLower(strings.TrimSpace(line))
		if strings.HasPrefix(lower, "remote:") || strings.Contains(lower, "authorization:") {
			lines[i] = "[redacted]"
		}
	}
	text = diagnosticURLPattern.ReplaceAllString(strings.Join(lines, "\n"), "[redacted URL]")
	// Sanitize before truncating so a cut URL or header cannot evade redaction.
	const limit = 4096
	text = strings.ToValidUTF8(text[max(0, len(text)-limit):], "")
	return strings.TrimSpace(text)
}
