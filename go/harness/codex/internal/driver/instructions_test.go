package driver

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kagent-dev/kagent/go/harness/runtime"
)

func TestResumedThreadInstructions(t *testing.T) {
	t.Run("Given a thread started under the configured instructions, when a later turn resumes it, assert that nothing is added to its history", func(t *testing.T) {
		fixture := newInstructionFixture(t)
		fixture.startThread("Reply briefly.")

		requests := fixture.resumeThread("Reply briefly.")

		require.Contains(t, requests, `"method":"thread/resume"`)
		require.NotContains(t, requests, "thread/inject_items")
	})

	t.Run("Given a thread started under earlier instructions, when a turn resumes it with new ones, assert that they are added to its history once, before the turn", func(t *testing.T) {
		fixture := newInstructionFixture(t)
		fixture.startThread("Reply briefly.")

		requests := fixture.resumeThread("Reply at length.")

		injected := strings.Index(requests, `"method":"thread/inject_items"`)
		require.GreaterOrEqual(t, injected, 0, "requests:\n%s", requests)
		require.Less(t, injected, strings.Index(requests, `"method":"turn/start"`))
		require.Contains(t, requests, `"role":"developer"`)
		require.Contains(t, requests, "replace the earlier developer instructions.\\n\\nReply at length.")
		require.NotContains(t, fixture.resumeThread("Reply at length."), "thread/inject_items", "the next turn must not repeat them")
	})

	t.Run("Given a thread whose instructions were never recorded, when a turn resumes it, assert that the configured instructions are added once as the current ones, without claiming a change", func(t *testing.T) {
		fixture := newInstructionFixture(t)

		requests := fixture.resumeThread("Reply at length.")

		require.Contains(t, requests, `"method":"thread/inject_items"`)
		require.Contains(t, requests, "current developer instructions. They take precedence over any earlier developer instructions.\\n\\nReply at length.")
		require.NotContains(t, requests, "were updated")
		require.NotContains(t, fixture.resumeThread("Reply at length."), "thread/inject_items", "the next turn must not repeat them")
	})

	t.Run("Given a thread whose instructions were never recorded, when a turn resumes it without instructions, assert that the thread is told none apply", func(t *testing.T) {
		fixture := newInstructionFixture(t)

		requests := fixture.resumeThread("")

		require.Contains(t, requests, `"method":"thread/inject_items"`)
		require.Contains(t, requests, "currently has no developer instructions")
	})

	t.Run("Given a thread started under instructions, when a turn resumes it after they were removed, assert that the thread is told they no longer apply", func(t *testing.T) {
		fixture := newInstructionFixture(t)
		fixture.startThread("Reply briefly.")

		requests := fixture.resumeThread("")

		require.Contains(t, requests, `"method":"thread/inject_items"`)
		require.Contains(t, requests, "The earlier developer instructions no longer apply.")
	})
}

type instructionFixture struct {
	t          *testing.T
	directory  string
	executable string
}

// newInstructionFixture runs turns against an App Server that answers each
// request the driver may send and records what it received.
func newInstructionFixture(t *testing.T) *instructionFixture {
	t.Helper()
	directory := t.TempDir()
	executable := filepath.Join(directory, "codex")
	script := `#!/bin/sh
while read -r request; do
  printf '%s\n' "$request" >> "$CAPTURE"
  case "$request" in
    *'"method":"initialize"'*) printf '%s\n' '{"id":1,"result":{}}' ;;
    *'"method":"thread/start"'*|*'"method":"thread/resume"'*) printf '%s\n' '{"id":2,"result":{"thread":{"id":"thread-1"}}}' ;;
    *'"method":"thread/inject_items"'*) printf '%s\n' '{"id":5,"result":{}}' ;;
    *'"method":"turn/start"'*)
      printf '%s\n' '{"id":3,"result":{"turn":{"id":"turn-1"}}}'
      printf '%s\n' '{"method":"turn/completed","params":{"threadId":"thread-1","turn":{"id":"turn-1","status":"completed"}}}' ;;
  esac
done
`
	require.NoError(t, os.WriteFile(executable, []byte(script), 0o700))
	return &instructionFixture{t: t, directory: directory, executable: executable}
}

func (f *instructionFixture) startThread(instruction string) {
	f.t.Helper()
	f.run(instruction, runtime.Turn{Prompt: "first"})
}

// resumeThread returns the requests App Server received for the resumed turn.
func (f *instructionFixture) resumeThread(instruction string) string {
	f.t.Helper()
	return f.run(instruction, runtime.Turn{Prompt: "next", ContinuationID: "thread-1"})
}

func (f *instructionFixture) run(instruction string, turn runtime.Turn) string {
	f.t.Helper()
	capture := filepath.Join(f.t.TempDir(), "requests.jsonl")
	driver := NewProcessDriver(ProcessConfig{
		Executable: f.executable, Workspace: f.directory, PendingDir: filepath.Join(f.directory, "adapter"), DeveloperInstruction: instruction,
		Environment: append(os.Environ(), "CAPTURE="+capture), MaxFrameBytes: 4096, MaxStderrBytes: 1024, InterruptGrace: 100 * time.Millisecond,
	})
	outcome, err := driver.Run(f.t.Context(), turn, &recordingSink{})
	require.NoError(f.t, err)
	require.Nil(f.t, outcome.Failure)
	requests, err := os.ReadFile(capture)
	require.NoError(f.t, err)
	return string(requests)
}
