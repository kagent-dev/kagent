package driver

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kagent-dev/kagent/go/harness/runtime"
)

func TestProcessDriverAttributesSharedWaits(t *testing.T) {
	// The app server interleaves a second spawn with the first metadata
	// lookup. A single wait on both children returns only the first to finish.
	script := `#!/bin/sh
set -eu
read -r initialize
echo '{"id":1,"result":{}}'
read -r initialized
read -r thread
echo '{"id":2,"result":{"thread":{"id":"parent"}}}'
read -r turn
echo '{"id":3,"result":{"turn":{"id":"turn"}}}'
item() {
  printf '{"method":"item/%s","params":{"threadId":"parent","turnId":"turn","item":{"id":"%s","type":"collabAgentToolCall","senderThreadId":"parent","tool":"%s","receiverThreadIds":%s,"status":"%s","agentsStates":%s}}}\n' "$@"
}
metadata() {
  read -r request
  case "$request" in *'"method":"thread/read"'*'"includeTurns":false'*'"threadId":"'"$1"'"'*) ;; *) exit 1 ;; esac
  id=$(printf '%s' "$request" | sed 's/.*"id":\([^,]*\),.*/\1/')
  printf '{"id":%s,"result":{"thread":{"id":"%s","agentRole":"reviewer","parentThreadId":"parent"}}}\n' "$id" "$1"
}
item started first spawnAgent '[]' inProgress '{}'
item completed first spawnAgent '["child-a"]' completed '{}'
item started second spawnAgent '[]' inProgress '{}'
# More than the frame queue can hold. Reading metadata synchronously at
# spawn would stall before the second spawn could get its response.
i=0
while [ "$i" -lt 24 ]; do
  echo '{"method":"thread/status/changed","params":{"threadId":"parent"}}'
  i=$((i + 1))
done
item completed second spawnAgent '["child-b"]' completed '{}'
metadata child-a
metadata child-b
item started one wait '["child-a","child-b"]' inProgress '{}'
item completed one wait '["child-b"]' failed '{"child-b":{"status":"errored","message":"private provider error"}}'
item started two wait '["child-a"]' inProgress '{}'
item completed two wait '["child-a"]' completed '{"child-a":{"status":"completed","message":"{malformed"}}'
echo '{"method":"turn/completed","params":{"threadId":"parent","turn":{"id":"turn","status":"completed"}}}'
while read -r ignored; do :; done
`
	dir := t.TempDir()
	executable := filepath.Join(dir, "codex")
	require.NoError(t, os.WriteFile(executable, []byte(script), 0o700))
	driver := NewProcessDriver(ProcessConfig{
		Executable: executable, Workspace: dir, MaxFrameBytes: 4096, MaxStderrBytes: 1024,
		InterruptGrace: time.Second, SharedAgents: []string{"reviewer"},
	})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	sink := &recordingSink{}
	outcome, err := driver.Run(ctx, runtime.Turn{Prompt: "Review both."}, sink)
	require.NoError(t, err)
	require.Nil(t, outcome.Failure)
	require.Len(t, sink.results, 4)
	require.Equal(t, "one", sink.results[2].ID)
	require.True(t, sink.results[2].IsError)
	require.Equal(t, "two", sink.results[3].ID)
	require.False(t, sink.results[3].IsError)
	first, err := json.Marshal(sink.results[2].Result)
	require.NoError(t, err)
	require.JSONEq(t, `{"status":"failed","delegations":[{"spawnCallId":"second","binding":"reviewer","status":"errored"}]}`, string(first))
	second, err := json.Marshal(sink.results[3].Result)
	require.NoError(t, err)
	require.JSONEq(t, `{"status":"completed","delegations":[{"spawnCallId":"first","binding":"reviewer","status":"completed","result":"{malformed"}]}`, string(second))
}

func TestSharedWaitOutcomes(t *testing.T) {
	for _, tc := range []struct {
		name, state, want string
	}{
		{"interrupted", `{"status":"interrupted","message":"private"}`, `{"spawnCallId":"s","binding":"reviewer","status":"interrupted"}`},
		{"empty success", `{"status":"completed","message":""}`, `{"spawnCallId":"s","binding":"reviewer","status":"completed","result":""}`},
		{"missing output", `{"status":"completed","message":null}`, `{"spawnCallId":"s","binding":"reviewer","status":"completed"}`},
		{"oversized", `{"status":"completed","message":"` + strings.Repeat("x", 16385) + `"}`, `{"spawnCallId":"s","binding":"reviewer","status":"completed","omitted":"payload exceeded 16384 bytes"}`},
		{"missing state", `{}`, ""},
		{"still running", `{"status":"running","message":"partial"}`, ""},
		{"unrecognized status", `{"status":"other","message":"private"}`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr := newEventTranslator("parent", "turn")
			tr.lookupBinding = func(string) bindingLookup { return func(time.Time) string { return "reviewer" } }
			sink := &recordingSink{}
			call := func(id, tool, receivers, states string) {
				item := json.RawMessage(`{"id":"` + id + `","type":"collabAgentToolCall","senderThreadId":"parent","tool":"` + tool + `","receiverThreadIds":` + receivers + `,"status":"completed","agentsStates":` + states + `}`)
				require.NoError(t, tr.translateItem(false, item, "parent", "", sink))
				require.NoError(t, tr.translateItem(true, item, "parent", "", sink))
			}
			call("s", "spawnAgent", `["child"]`, "{}")
			for _, id := range []string{"w1", "w2"} {
				call(id, "wait", `["child"]`, `{"child":`+tc.state+`,"unknown":{"status":"completed","message":"private"}}`)
				raw, err := json.Marshal(sink.results[len(sink.results)-1].Result)
				require.NoError(t, err)
				if tc.want == "" {
					require.JSONEq(t, `{"status":"completed"}`, string(raw))
				} else {
					require.JSONEq(t, `{"status":"completed","delegations":[`+tc.want+`]}`, string(raw))
				}
			}
			call("followup", "sendInput", `["child"]`, "{}")
			call("w3", "wait", `["child"]`, `{"child":{"status":"completed","message":"another task"}}`)
			require.Equal(t, map[string]any{"status": "completed"}, sink.results[len(sink.results)-1].Result)
			call("reused", "spawnAgent", `["child"]`, "{}")
			call("w4", "wait", `["child"]`, `{"child":{"status":"completed","message":"reused receiver"}}`)
			require.Equal(t, map[string]any{"status": "completed"}, sink.results[len(sink.results)-1].Result)
		})
	}
}

func TestSharedBindingRequiresMatchingMetadata(t *testing.T) {
	for _, tc := range []struct{ name, thread, want string }{
		{"declared role", `{"id":"a","parentThreadId":"parent","agentRole":"reviewer"}`, "reviewer"},
		{"wrong receiver", `{"id":"b","parentThreadId":"parent","agentRole":"reviewer"}`, ""},
		{"wrong parent", `{"id":"a","parentThreadId":"other","agentRole":"reviewer"}`, ""},
		{"unconfigured role", `{"id":"a","parentThreadId":"parent","agentRole":"other"}`, ""},
		{"nickname alone", `{"id":"a","parentThreadId":"parent","agentNickname":"reviewer"}`, ""},
		{"missing metadata", `null`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reply := rpcMessage{Result: json.RawMessage(`{"thread":` + tc.thread + `}`)}
			require.Equal(t, tc.want, verifiedBinding(reply, "parent", "a", []string{"reviewer"}))
		})
	}
}

func TestSharedBindingDoesNotConsumeOtherRPCs(t *testing.T) {
	server, replies := io.Pipe()
	defer server.Close()
	defer replies.Close()
	requests := &bytes.Buffer{}
	client := newRPCClient(nopWriteCloser{Buffer: requests}, server, 4096)
	timeout, stop := context.WithTimeout(t.Context(), 5*time.Second)
	defer stop()
	ctx, cancel := context.WithCancel(timeout)
	defer cancel()
	first := client.sharedBinding(ctx, "parent", "a", []string{"reviewer"})
	second := client.sharedBinding(timeout, "parent", "b", []string{"reviewer"})
	var a, b rpcMessage
	decoder := json.NewDecoder(requests)
	require.NoError(t, decoder.Decode(&a))
	require.NoError(t, decoder.Decode(&b))
	cancel()
	deadline, _ := timeout.Deadline()
	require.Empty(t, first(deadline))

	// The server request and interrupt response share the same transport
	// with two out-of-order reads, including a reply after cancellation.
	_, err := fmt.Fprintf(replies, `{"id":9,"method":"mcpServer/elicitation/request"}
{"id":%s,"result":{"thread":{"id":"b","parentThreadId":"parent","agentRole":"reviewer"}}}
{"id":%s,"result":{"thread":{"id":"a","parentThreadId":"parent","agentRole":"reviewer"}}}
{"id":4,"result":{}}
`, b.ID, a.ID)
	require.NoError(t, err)
	require.Equal(t, "reviewer", second(deadline))
	require.Equal(t, "reviewer", second(deadline), "a repeated wait reuses the same role")
	require.Empty(t, first(deadline))
	select {
	case frame := <-client.frames:
		require.Equal(t, "mcpServer/elicitation/request", frame.message.Method)
	case <-timeout.Done():
		t.Fatal("approval request was lost")
	}
	_, err = client.call(timeout, 4, "turn/interrupt", nil, nil)
	require.NoError(t, err)
}

func TestSharedWaitWithDelayedMetadata(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		server, replies := io.Pipe()
		defer server.Close()
		defer replies.Close()
		requests := &bytes.Buffer{}
		client := newRPCClient(nopWriteCloser{Buffer: requests}, server, 4096)
		tr := newEventTranslator("parent", "turn")
		tr.lookupBinding = func(child string) bindingLookup {
			return client.sharedBinding(t.Context(), "parent", child, []string{"reviewer"})
		}
		children := []string{"late", "reused", "ready"}
		states := make(map[string]agentState)
		metadata := make(map[string]string)
		for _, child := range children {
			tr.spawnedBy[child] = "spawn-" + child
			tr.recordSpawn(tr.spawnedBy[child], child)
			states[child] = agentState{Status: "completed"}
			var request rpcMessage
			require.NoError(t, json.NewDecoder(requests).Decode(&request))
			metadata[child] = fmt.Sprintf(`{"id":%s,"result":{"thread":{"id":%q,"parentThreadId":"parent","agentRole":"reviewer"}}}`+"\n", request.ID, child)
		}

		// The reader cannot reach the final two replies until the wait returns
		// and the driver resumes draining notifications.
		count := cap(client.frames) + 1
		notifications := strings.Repeat(`{"method":"thread/status/changed"}`+"\n", count)
		_, err := io.WriteString(replies, metadata["ready"]+notifications+metadata["late"]+metadata["reused"])
		require.NoError(t, err)
		synctest.Wait()
		start := time.Now()
		ready := waitOutcome{SpawnCallID: "spawn-ready", Binding: "reviewer", Status: "completed"}
		first := tr.waitOutcomes(children, children, states)
		elapsed := time.Since(start)

		tr.recordSpawn("another", "reused")
		for range count {
			require.Equal(t, "thread/status/changed", (<-client.frames).message.Method)
		}
		late := waitOutcome{SpawnCallID: "spawn-late", Binding: "reviewer", Status: "completed"}
		require.Equal(t, []waitOutcome{ready}, first)
		require.Equal(t, time.Second, elapsed, "one budget for the entire wait")
		require.Equal(t, []waitOutcome{late, ready}, tr.waitOutcomes(children, children, states))
	})
}

func TestSharedWaitOnlyAttributesVerifiedTargets(t *testing.T) {
	tr := newEventTranslator("parent", "turn")
	tr.lookupBinding = func(child string) bindingLookup {
		return func(time.Time) string {
			if child == "unverified" {
				return ""
			}
			return "reviewer"
		}
	}
	for _, child := range []string{"a", "b", "unverified"} {
		tr.spawnedBy[child] = "spawn-" + child
		tr.recordSpawn("spawn-"+child, child)
	}
	text := "review"
	state := agentState{Status: "completed", Message: &text}
	states := map[string]agentState{"a": state, "b": state, "unverified": state}
	targets := []string{"a", "unverified"}
	require.Empty(t, tr.waitOutcomes(targets, nil, nil), "a timed-out wait has no completed receivers")
	got := tr.waitOutcomes(targets, []string{"a", "a", "b", "unverified"}, states)
	require.Equal(t, []waitOutcome{{SpawnCallID: "spawn-a", Binding: "reviewer", Status: "completed", Result: &text}}, got)
	tr.recordSpawn("reused", "a")
	require.Empty(t, tr.waitOutcomes(targets, []string{"a"}, states), "a reused receiver is ambiguous")
	tr.recordSpawn("spawn-b", "different")
	require.Empty(t, tr.waitOutcomes([]string{"b"}, []string{"b"}, states), "a reused call ID is ambiguous")
}

func TestSharedWaitBoundsTheEncodedArray(t *testing.T) {
	small, large := "short", strings.Repeat("<", 3000)
	results := boundedOutcomes([]waitOutcome{
		{SpawnCallID: "s1", Binding: "reviewer", Status: "completed", Result: &large},
		{SpawnCallID: "s2", Binding: "reviewer", Status: "completed", Result: &small},
	})
	require.Len(t, results, 2)
	require.Nil(t, results[0].Result)
	require.NotEmpty(t, results[0].Omitted)
	require.Equal(t, &small, results[1].Result)
	require.Empty(t, boundedOutcomes([]waitOutcome{{SpawnCallID: strings.Repeat("x", maxToolPayload)}}))
}

func TestSharedWaitRejectsCrossedSpawnIDs(t *testing.T) {
	tr := newEventTranslator("parent", "turn")
	tr.lookupBinding = func(string) bindingLookup { return func(time.Time) string { return "reviewer" } }
	spawn := func(id, child string) {
		tr.spawnedBy[child] = id
		tr.recordSpawn(id, child)
	}
	spawn("first", "a")
	spawn("second", "b")
	spawn("second", "a") // The receiver and call ID each conflict with a different spawn.
	spawn("first", "c")  // The original ID is still ambiguous.

	children := []string{"a", "b", "c"}
	states := map[string]agentState{
		"a": {Status: "completed"}, "b": {Status: "completed"}, "c": {Status: "completed"},
	}
	require.Empty(t, tr.waitOutcomes(children, children, states))
}
