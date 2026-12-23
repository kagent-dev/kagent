package e2e_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	a2atype "github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/anthropics/anthropic-sdk-go"
	"github.com/kagent-dev/mockllm"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	kagenta2a "github.com/kagent-dev/kagent/go/api/a2a"
	"github.com/kagent-dev/kagent/go/api/v1alpha3"
	"github.com/kagent-dev/kagent/go/core/test/e2efixture"
)

const (
	reviewerPrompt    = "Apply the REVIEWER_54 rubric."
	reviewParentReply = "Review finished."
)

func TestE2ESharedAttribution(t *testing.T) {
	t.Parallel()
	target := interactionTarget(t)
	forEachHarness(t, func(t *testing.T, harness testHarness) {
		t.Parallel()
		if harness.runtime() == e2efixture.RuntimeKagent {
			t.Skip("Go ADK transfers control to a Shared child instead of collecting a native Agent result")
		}
		for _, tc := range []struct {
			name        string
			pair, failA bool
		}{
			{"Given a Shared reviewer, when the parent delegates, assert that GetTask links the finding to its invocation", false, false},
			{"Given two calls to one reviewer, when B finishes first, assert that GetTask pairs each finding with its request", true, false},
			{"Given two calls to one reviewer, when A fails after B succeeds, assert that GetTask distinguishes the outcomes", true, true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				script := &reviewScript{pair: tc.pair, failA: tc.failA, startedA: make(chan struct{}), finishedB: make(chan struct{})}
				recorder := startModelRecorder(t, script.handler(t), nil)
				root := createReviewer(t, harness, e2efixture.ReachableModelURL(t, recorder.URL))
				fixture := newInteractionFixtureForTemplate(t, harness, target, root)

				_, _, task := fixture.send(t, "Review the patch.")

				require.Equalf(t, a2atype.TaskStateCompleted, task.Status.State, "%s", e2efixture.TaskText(task))
				stored := getTask(t, fixture, task.ID)
				require.Equal(t, a2atype.TaskStateCompleted, stored.Status.State)
				require.Equal(t, reviewParentReply, strings.TrimSpace(e2efixture.TaskText(stored)))
				assertReviewAttribution(t, harness, stored, tc.pair, tc.failA)
				if harness.name == codexE2EHarness {
					data, err := json.Marshal(stored)
					require.NoError(t, err)
					require.NotContains(t, string(data), "Reviewer A unavailable", "raw provider error leaked into GetTask")
					script.threads.Range(func(id, _ any) bool {
						require.NotContains(t, string(data), id.(string), "private Codex thread ID leaked into GetTask")
						return true
					})
				}
			})
		}
	})
}

// Follow only links visible to a GetTask caller. Claude returns the result on
// the Agent call itself. Codex's wait has a separate ID from the spawn.
func assertReviewAttribution(t *testing.T, harness testHarness, task *a2atype.Task, pair, failA bool) {
	t.Helper()
	calls := make(map[string]kagenta2a.ToolActivity)
	results := make(map[string]kagenta2a.ToolActivity)
	for _, artifact := range task.Artifacts {
		for _, part := range artifact.Parts {
			a, ok := kagenta2a.ParseToolActivity(part)
			if !ok || a.Name != "Agent" {
				continue
			}
			require.NotEmpty(t, a.ID)
			if a.Kind == kagenta2a.ToolCallKind {
				require.NotContains(t, calls, a.ID)
				calls[a.ID] = a
			} else {
				require.NotContains(t, results, a.ID)
				results[a.ID] = a
			}
		}
	}
	wantFailure := map[string]bool{"Review patch A": failA}
	if pair {
		wantFailure["Review patch B"] = false
	}
	count := len(wantFailure)
	if harness.name == codexE2EHarness {
		count *= 2 // one spawn and one wait per reviewer in this script
	}
	require.Len(t, calls, count)
	require.Len(t, results, count)
	for id, call := range calls {
		require.Contains(t, results, id)
		args, _ := call.Args.(map[string]any)
		response, _ := results[id].Response.(map[string]any)
		require.Contains(t, response, "result")
		binding, finding := args["subagent_type"], response["result"]
		if harness.name == codexE2EHarness {
			if args["tool"] == "spawnAgent" {
				continue
			}
			require.Equal(t, "wait", args["tool"])
			wait, _ := response["result"].(map[string]any)
			delegations, _ := wait["delegations"].([]any)
			require.Len(t, delegations, 1, "wait %s: %v", id, wait)
			entry, _ := delegations[0].(map[string]any)
			spawnID, _ := entry["spawnCallId"].(string)
			args, _ = calls[spawnID].Args.(map[string]any)
			require.Equal(t, "spawnAgent", args["tool"])
			binding, finding = entry["binding"], entry["result"]
			if response["isError"] == true {
				require.Equal(t, "failed", wait["status"])
				require.Equal(t, "errored", entry["status"])
				require.NotContains(t, entry, "result")
			} else {
				require.Equal(t, "completed", wait["status"])
				require.Equal(t, "completed", entry["status"])
			}
		}
		require.Equal(t, "reviewer", binding)
		prompt, _ := args["prompt"].(string)
		require.Contains(t, wantFailure, prompt)
		if wantFailure[prompt] {
			require.Equal(t, true, response["isError"], prompt)
		} else {
			require.NotContains(t, response, "isError")
			want := "Finding " + strings.TrimPrefix(prompt, "Review patch ")
			if harness.name == codexE2EHarness {
				require.Equal(t, want, finding, prompt)
			} else {
				// Claude includes usage and metadata alongside the finding.
				text, _ := finding.(string)
				blocks, _ := finding.([]any)
				for _, block := range blocks {
					part, _ := block.(map[string]any)
					if value, ok := part["text"].(string); ok {
						text += value
					}
				}
				require.Contains(t, text, want, prompt)
			}
		}
		delete(wantFailure, prompt)
	}
	require.Empty(t, wantFailure, "missing review results")
}

func createReviewer(t *testing.T, harness testHarness, modelURL string) string {
	t.Helper()
	kube := e2efixture.KubeClient(t)
	model := harness.createModel(t, kube, modelURL, nil)
	ref := &v1alpha3.ModelConfigReference{Name: model.Name}
	child := &v1alpha3.AgentTemplate{
		ObjectMeta: metav1.ObjectMeta{GenerateName: "reviewer-", Namespace: "kagent"},
		Spec:       v1alpha3.AgentTemplateSpec{ModelConfig: ref, SystemPrompt: reviewerPrompt},
	}
	createSharedTemplate(t, kube, child)
	root := &v1alpha3.AgentTemplate{
		ObjectMeta: metav1.ObjectMeta{GenerateName: "review-parent-", Namespace: "kagent", Labels: harness.labels()},
		Spec: v1alpha3.AgentTemplateSpec{
			ModelConfig: ref, SystemPrompt: "Delegate reviews.",
			Tools: []v1alpha3.ToolBinding{{SubAgent: &v1alpha3.SubAgentToolBinding{
				Name: "reviewer", Description: "Review the supplied patch.",
				TemplateRef: &corev1.LocalObjectReference{Name: child.Name},
			}}},
		},
	}
	createAndWaitInteractionTemplate(t, harness, kube, root)
	return root.Name
}

type reviewScript struct {
	pair, failA         bool
	startedA, finishedB chan struct{}
	start, finish       sync.Once
	threads             sync.Map
}

func (s *reviewScript) handler(t *testing.T) http.Handler {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/messages", s.claude(t))
	mux.HandleFunc("POST /v1/responses", func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read Codex request: %v", err)
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		output, err := s.codexOutput(body)
		if err != nil {
			t.Errorf("Codex review: %v", err)
			http.Error(w, "unexpected request", http.StatusBadRequest)
			return
		}
		if output == "" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":{"type":"invalid_request_error","message":"Reviewer A unavailable"}}`)
			return
		}
		// mockllm reads the function namespace from the raw response JSON.
		var mock mockllm.OpenAIResponseMock
		raw := fmt.Sprintf(`{"match":{"match_type":"contains","input":""},"response":{
			"object":"response","created_at":1,"model":"gpt-5.2-codex",
			"output":[%s],"tools":[],"usage":{"input_tokens":8,"output_tokens":3,"total_tokens":11}}}`, output)
		if err := json.Unmarshal([]byte(raw), &mock); err != nil {
			t.Errorf("decode response fixture: %v", err)
			http.Error(w, "invalid response", http.StatusInternalServerError)
			return
		}
		mock.Response.ID = "resp_" + mock.Response.Output[0].ID
		r.Body = io.NopCloser(bytes.NewReader(body))
		mockllm.NewOpenAIResponseProvider([]mockllm.OpenAIResponseMock{mock}).Handle(w, r)
	})
	return mux
}

// Native wait_agent needs the thread ID from spawn_agent at runtime.
func (s *reviewScript) codexOutput(body []byte) (string, error) {
	var req struct {
		Input []struct {
			Type, Role      string
			Content, Output json.RawMessage
			CallID          string `json:"call_id"`
		}
	}
	if err := json.Unmarshal(body, &req); err != nil {
		return "", fmt.Errorf("decode Responses request: %w", err)
	}
	var user string
	results := make(map[string]json.RawMessage)
	for _, item := range req.Input {
		if item.Role == "user" {
			user = string(item.Content)
		}
		if item.Type == "function_call_output" {
			raw := item.Output
			var text string
			if json.Unmarshal(raw, &text) == nil {
				raw = []byte(text)
			}
			results[item.CallID] = raw
		}
	}
	message := func(key, text string) string {
		return fmt.Sprintf(`{"id":"msg_%s","type":"message","status":"completed","role":"assistant",
			"content":[{"type":"output_text","text":%q,"annotations":[]}]}`, key, text)
	}
	if bytes.Contains(body, []byte(reviewerPrompt)) {
		key := "A"
		if strings.Contains(user, "Review patch B") && s.pair {
			key = "B"
		} else if !strings.Contains(user, "Review patch A") {
			return "", fmt.Errorf("reviewer did not receive its patch")
		}
		if err := s.overlap(key); err != nil {
			return "", err
		}
		if key == "A" && s.failA {
			return "", nil
		}
		return message(key, "Finding "+key), nil
	}

	call := func(id, name, args string) string {
		return fmt.Sprintf(`{"id":"fc_%s","type":"function_call","status":"completed","call_id":%q,
			"namespace":"multi_agent_v1","name":%q,"arguments":%q}`, id, id, name, args)
	}
	keys := []string{"A"}
	if s.pair {
		keys = append(keys, "B")
	}
	threads := make(map[string]string)
	for _, key := range keys {
		id := "spawn_" + key
		raw, ok := results[id]
		if !ok {
			return call(id, "spawn_agent", fmt.Sprintf(`{"agent_type":"reviewer","message":"Review patch %s"}`, key)), nil
		}
		var spawn struct {
			ID string `json:"agent_id"`
		}
		if err := json.Unmarshal(raw, &spawn); err != nil {
			return "", fmt.Errorf("decode %s: %w", id, err)
		}
		if spawn.ID == "" || spawn.ID == threads["A"] {
			return "", fmt.Errorf("missing or reused thread for %s", id)
		}
		threads[key] = spawn.ID
		s.threads.Store(spawn.ID, true)
	}
	for _, key := range slices.Backward(keys) {
		id := "wait_" + key
		raw, ok := results[id]
		if !ok {
			return call(id, "wait_agent", fmt.Sprintf(`{"targets":[%q],"timeout_ms":15000}`, threads[key])), nil
		}
		var wait struct {
			Status map[string]struct{ Completed, Errored string }
		}
		if err := json.Unmarshal(raw, &wait); err != nil {
			return "", fmt.Errorf("decode %s: %w", id, err)
		}
		status := wait.Status[threads[key]]
		if key == "A" && s.failA {
			if status.Errored == "" {
				return "", fmt.Errorf("parent did not receive A's failure")
			}
		} else if status.Completed != "Finding "+key {
			return "", fmt.Errorf("parent did not receive %s's finding", key)
		}
		if key == "B" {
			s.finish.Do(func() { close(s.finishedB) })
		}
	}
	return message("final", reviewParentReply), nil
}

// Hold A until B returns and require both calls to overlap. Claude delivers
// the two results together. Codex collects B in its own wait before A.
func (s *reviewScript) overlap(key string) error {
	if !s.pair {
		return nil
	}
	wait := s.startedA
	if key == "A" {
		s.start.Do(func() { close(s.startedA) })
		wait = s.finishedB
	}
	select {
	case <-wait:
		return nil
	case <-time.After(20 * time.Second):
		return fmt.Errorf("reviewer %s did not overlap its sibling", key)
	}
}

func (s *reviewScript) claude(t *testing.T) http.HandlerFunc {
	t.Helper()
	// Both foreground calls belong to the same assistant message.
	call := func(key string) anthropic.ContentBlockUnion {
		input := fmt.Sprintf(`{"description":"Review the patch","prompt":"Review patch %s","subagent_type":"reviewer","run_in_background":false}`, key)
		return anthropic.ContentBlockUnion{Type: "tool_use", ID: "toolu_review_" + key, Name: "Agent", Input: json.RawMessage(input)}
	}
	calls := []anthropic.ContentBlockUnion{call("A")}
	if s.pair {
		calls = append(calls, call("B"))
	}
	text := func(value string) anthropic.ContentBlockUnion {
		return anthropic.ContentBlockUnion{Type: "text", Text: value}
	}
	rule := func(id string, match anthropic.ContentBlockParamUnion, blocks ...anthropic.ContentBlockUnion) mockllm.AnthropicMock {
		stop := anthropic.StopReasonEndTurn
		if blocks[0].Type == "tool_use" {
			stop = anthropic.StopReasonToolUse
		}
		return mockllm.AnthropicMock{
			Match: mockllm.AnthropicRequestMatch{MatchType: mockllm.MatchTypeContains, Message: anthropic.NewUserMessage(match)},
			Response: anthropic.Message{
				ID: "msg_" + id, Type: "message", Role: "assistant", Model: "claude-sonnet-4-5",
				Content: blocks, StopReason: stop, Usage: anthropic.Usage{InputTokens: 10, OutputTokens: 4},
			},
		}
	}
	provider := mockllm.NewAnthropicProvider([]mockllm.AnthropicMock{
		rule("delegate", anthropic.NewTextBlock("Review the patch."), calls...),
		rule("a", anthropic.NewTextBlock("Review patch A"), text("Finding A")),
		rule("b", anthropic.NewTextBlock("Review patch B"), text("Finding B")),
		rule("final", anthropic.NewToolResultBlock("toolu_review_A", "", false), text(reviewParentReply)),
		rule("auxiliary", anthropic.NewTextBlock(""), text("OK")),
	})
	return func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read Claude request: %v", err)
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		if !bytes.Contains(body, []byte(reviewerPrompt)) {
			provider.Handle(w, r)
			return
		}
		key := "A"
		if bytes.Contains(body, []byte("Review patch B")) {
			key = "B"
		}
		if err := s.overlap(key); err != nil {
			t.Error(err)
			http.Error(w, "no overlap", http.StatusBadRequest)
			return
		}
		if key == "A" && s.failA {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"type":"error","error":{"type":"invalid_request_error","message":"Reviewer A unavailable"}}`)
			return
		}
		provider.Handle(w, r)
		if key == "B" {
			if err := http.NewResponseController(w).Flush(); err != nil {
				t.Errorf("flush B: %v", err)
			}
			s.finish.Do(func() { close(s.finishedB) })
		}
	}
}
