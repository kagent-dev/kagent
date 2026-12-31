package e2e_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	a2atype "github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2apb/v1/pbconv"
	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"k8s.io/apimachinery/pkg/util/wait"

	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
	"github.com/kagent-dev/kagent/go/core/test/e2efixture"
)

const (
	mcpProtocolVersion = "2026-07-28"
	mcpTasksExtension  = "io.modelcontextprotocol/tasks"
)

func TestMCPSessionInteraction(t *testing.T) {
	t.Parallel()
	forEachHarness(t, func(t *testing.T, harness testHarness) {
		t.Parallel()
		fixture := newInteractionFixture(t, harness, interactionTarget(t), startInteractionMock(t))
		endpoint := mcpEndpoint(t)

		found := false
		for pageToken := ""; !found; {
			listed := mcpCall(t, endpoint, "tools/call", map[string]any{
				"name": "list_sessions", "arguments": map[string]any{"page_token": pageToken},
			}, false)
			output := listed["result"].(map[string]any)["structuredContent"].(map[string]any)
			for _, item := range output["sessions"].([]any) {
				if item.(map[string]any)["id"] == fixture.sessionID {
					found = true
					break
				}
			}
			if found {
				break
			}
			// Filtering to ready Sessions can leave an empty page with a next token.
			next, _ := output["next_page_token"].(string)
			if next == "" || next == pageToken {
				t.Fatalf("list_sessions omitted %s after following pagination", fixture.sessionID)
			}
			pageToken = next
		}

		created := mcpInvoke(t, endpoint, fixture.sessionID, "What is 2+2?", true)
		handle, ok := created["taskId"].(string)
		if !ok || handle == "" {
			t.Fatalf("task-capable MCP invocation = %#v", created)
		}
		completed := waitMCPTask(t, endpoint, handle, "completed")
		result := completed["result"].(map[string]any)
		structured := result["structuredContent"].(map[string]any)
		if !strings.Contains(mcpResultText(result), "The answer is 4.") {
			t.Fatalf("MCP task result = %#v", result)
		}

		request, err := pbconv.ToProtoGetTaskRequest(&a2atype.GetTaskRequest{Tenant: fixture.tenant, ID: a2atype.TaskID(structured["task_id"].(string))})
		if err != nil {
			t.Fatal(err)
		}
		persisted, err := fixture.client.GetTask(fixture.ctx, request)
		if err != nil || persisted.GetId() != structured["task_id"] {
			t.Fatalf("A2A task = %#v, error %v", persisted, err)
		}

		synchronous := mcpInvoke(t, endpoint, fixture.sessionID, "What is 2+2?", false)
		if synchronous["resultType"] != "complete" || !strings.Contains(mcpResultText(synchronous), "The answer is 4.") {
			t.Fatalf("synchronous MCP result = %#v", synchronous)
		}
	})
}

func TestMCPAgentInvocation(t *testing.T) {
	t.Parallel()
	forEachHarness(t, func(t *testing.T, harness testHarness) {
		t.Parallel()
		target := interactionTarget(t)
		// Prepare only the Agent. The first MCP invocation must create its Session.
		agentName := createInteractionTemplate(t, harness, startInteractionMock(t))
		conn := e2efixture.Conn(t, target)
		sessions := apiv1.NewSessionServiceClient(conn)
		ctx := metadata.AppendToOutgoingContext(t.Context(), "x-user-id", "e2e")
		endpoint := mcpEndpoint(t)
		listed := mcpCall(t, endpoint, "tools/call", map[string]any{
			"name": "list_agents", "arguments": map[string]any{"namespace": "kagent"},
		}, false)["result"].(map[string]any)
		require.NotEqual(t, true, listed["isError"], "%v", listed)
		var agent map[string]any
		for _, item := range listed["structuredContent"].(map[string]any)["agents"].([]any) {
			ref := item.(map[string]any)
			if ref["name"] == agentName {
				agent = ref
				break
			}
		}
		require.NotNil(t, agent, "created Agent must be discoverable before its first Session")
		require.Equal(t, "kagent", agent["namespace"])
		// The referenced template's description; invoke_agent below receives the entry with it.
		require.Equal(t, "Agent interaction E2E fixture", agent["description"])
		for _, test := range []struct {
			name  string
			tasks bool
		}{
			{name: "synchronous"},
			{name: "task", tasks: true},
		} {
			t.Run(test.name, func(t *testing.T) {
				request := map[string]any{
					"name": "invoke_agent",
					"arguments": map[string]any{
						"agent":      agent,
						"message":    "What is 2+2?",
						"message_id": uuid.NewString(),
					},
				}
				invoke := func() map[string]any {
					t.Helper()
					response := mcpCall(t, endpoint, "tools/call", request, test.tasks)
					result := response["result"].(map[string]any)
					require.NotEqual(t, true, result["isError"], "%v", result)
					if test.tasks {
						handle := result["taskId"].(string)
						result = waitMCPTask(t, endpoint, handle, "completed")["result"].(map[string]any)
					}
					require.NotEqual(t, true, result["isError"], "%v", result)
					require.Contains(t, mcpResultText(result), "The answer is 4.")
					return result["structuredContent"].(map[string]any)
				}
				first := invoke()
				sessionID := first["session_id"].(string)
				require.NotEmpty(t, sessionID)
				t.Cleanup(func() {
					cleanupCtx, cancel := context.WithTimeout(metadata.AppendToOutgoingContext(context.Background(), "x-user-id", "e2e"), time.Minute)
					defer cancel()
					require.NoError(t, e2efixture.DeleteIdleSession(cleanupCtx, sessions, sessionID))
				})
				require.Equal(t, sessionID, first["context_id"])
				stored, err := sessions.GetSession(ctx, &apiv1.GetSessionRequest{SessionId: sessionID})
				require.NoError(t, err)
				require.Equal(t, agentName, stored.GetSession().GetAgent().GetRef().GetName())

				retry := invoke()
				require.Equal(t, sessionID, retry["session_id"])
				require.Equal(t, first["task_id"], retry["task_id"])

				continued := mcpInvoke(t, endpoint, sessionID, "What is 2+2?", false)
				require.Contains(t, mcpResultText(continued), "The answer is 4.")
				output := continued["structuredContent"].(map[string]any)
				require.Equal(t, sessionID, output["session_id"])
				require.NotEqual(t, first["task_id"], output["task_id"])
			})
		}
	})
}

func TestMCPAskUserContinuation(t *testing.T) {
	t.Parallel()
	forEachHarness(t, func(t *testing.T, harness testHarness) {
		t.Parallel()
		fixture := newInteractionFixture(t, harness, interactionTarget(t), startAskUserMock(t, harness))
		endpoint := mcpEndpoint(t)
		handle := mcpInvoke(t, endpoint, fixture.sessionID, "Which database should we use for storage?", true)["taskId"].(string)
		waiting := waitMCPTask(t, endpoint, handle, "input_required")
		requests := waiting["inputRequests"].(map[string]any)
		if len(requests) != 1 {
			t.Fatalf("inputRequests = %#v", requests)
		}
		var key string
		for key = range requests {
		}
		assertActorSuspended(t, fixture)
		mcpCall(t, endpoint, "tasks/update", map[string]any{
			"taskId": handle,
			"inputResponses": map[string]any{key: map[string]any{
				"action": "accept", "content": map[string]any{"response": "PostgreSQL"},
			}},
		}, true)
		completed := waitMCPTask(t, endpoint, handle, "completed")
		if text := mcpResultText(completed["result"].(map[string]any)); !strings.Contains(text, "Using PostgreSQL") {
			t.Fatalf("continued MCP result = %q", text)
		}
	})
}

func TestMCPCancelTask(t *testing.T) {
	t.Parallel()
	forEachHarness(t, func(t *testing.T, harness testHarness) {
		t.Parallel()
		target := interactionTarget(t)
		modelURL, started := startBlockingInteractionMock(t)
		fixture := newInteractionFixture(t, harness, target, modelURL)
		endpoint := mcpEndpoint(t)
		handle := mcpInvoke(t, endpoint, fixture.sessionID, "Wait for cancellation", true)["taskId"].(string)
		select {
		case <-started:
		case <-time.After(time.Minute):
			t.Fatal("runtime did not call the blocking model")
		}
		mcpCall(t, endpoint, "tasks/cancel", map[string]any{"taskId": handle}, true)
		waitMCPTask(t, endpoint, handle, "cancelled")
	})
}

func TestMCPCheckpointFork(t *testing.T) {
	t.Parallel()
	forEachHarness(t, func(t *testing.T, harness testHarness) {
		t.Parallel()
		fixture := newInteractionFixture(t, harness, interactionTarget(t), startInteractionMock(t))
		endpoint := mcpEndpoint(t)
		initial := mcpInvoke(t, endpoint, fixture.sessionID, "What is 2+2?", false)
		if initial["resultType"] != "complete" {
			t.Fatalf("initial invocation = %#v", initial)
		}
		taskID := initial["structuredContent"].(map[string]any)["task_id"].(string)

		request := map[string]any{
			"name":      "create_session_checkpoint",
			"arguments": map[string]any{"session_id": fixture.sessionID, "request_id": uuid.NewString(), "expected_head_task_id": taskID},
		}
		// Task completion precedes its idle snapshot. Retry the same checkpoint
		// request until that snapshot is available; report the last tool error.
		var result map[string]any
		err := wait.PollUntilContextTimeout(fixture.ctx, 100*time.Millisecond, 2*time.Minute, true, func(context.Context) (bool, error) {
			result = mcpCall(t, endpoint, "tools/call", request, false)["result"].(map[string]any)
			if result["isError"] != true {
				return true, nil
			}
			if meta, ok := result["_meta"].(map[string]any); ok && meta["kagent.dev/error-reason"] == "KAGENT_CHECKPOINT_SNAPSHOT_PENDING" {
				return false, nil
			}
			return false, fmt.Errorf("checkpoint failed: %v", result)
		})
		if err != nil {
			t.Fatalf("create checkpoint: %v; last result: %#v", err, result)
		}
		created := result["structuredContent"].(map[string]any)["checkpoint"].(map[string]any)
		checkpointID := created["id"].(string)
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(metadata.AppendToOutgoingContext(context.Background(), "x-user-id", "e2e"), time.Minute)
			defer cancel()
			_, err := fixture.checkpoints.DeleteCheckpoint(ctx, &apiv1.DeleteCheckpointRequest{CheckpointId: checkpointID})
			if err != nil && status.Code(err) != codes.NotFound {
				t.Errorf("delete checkpoint: %v", err)
			}
		})

		listed := mcpCall(t, endpoint, "tools/call", map[string]any{
			"name":      "list_session_checkpoints",
			"arguments": map[string]any{"session_id": fixture.sessionID},
		}, false)["result"].(map[string]any)["structuredContent"].(map[string]any)["checkpoints"].([]any)
		if len(listed) != 1 || listed[0].(map[string]any)["id"] != checkpointID {
			t.Fatalf("listed checkpoints = %#v", listed)
		}

		forked := mcpCall(t, endpoint, "tools/call", map[string]any{
			"name":      "fork_session",
			"arguments": map[string]any{"checkpoint_id": checkpointID},
		}, false)["result"].(map[string]any)["structuredContent"].(map[string]any)["session"].(map[string]any)
		forkID := forked["id"].(string)
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(metadata.AppendToOutgoingContext(context.Background(), "x-user-id", "e2e"), time.Minute)
			defer cancel()
			if err := e2efixture.DeleteIdleSession(ctx, fixture.sessions, forkID); err != nil {
				t.Errorf("delete fork Session: %v", err)
			}
		})

		if result := mcpInvoke(t, endpoint, forkID, "What is 2+2?", false); !strings.Contains(mcpResultText(result), "The answer is 4.") {
			t.Fatalf("fork invocation = %#v", result)
		}
	})
}

func mcpEndpoint(t *testing.T) string {
	t.Helper()
	return "http://" + interactionTarget(t) + "/mcp"
}

func mcpInvoke(t *testing.T, endpoint, sessionID, message string, tasks bool) map[string]any {
	t.Helper()
	response := mcpCall(t, endpoint, "tools/call", map[string]any{
		"name": "invoke_agent",
		"arguments": map[string]any{
			"session_id": sessionID, "message": message,
		},
	}, tasks)
	result, ok := response["result"].(map[string]any)
	if !ok || result["isError"] == true || (tasks && result["taskId"] == nil) {
		t.Fatalf("MCP invocation failed: %#v", response)
	}
	return result
}

func waitMCPTask(t *testing.T, endpoint, taskID, status string) map[string]any {
	t.Helper()
	deadline := time.Now().Add(2 * time.Minute)
	for time.Now().Before(deadline) {
		result := mcpCall(t, endpoint, "tasks/get", map[string]any{"taskId": taskID}, true)["result"].(map[string]any)
		if result["status"] == status {
			return result
		}
		if result["status"] == "failed" || result["status"] == "cancelled" || result["status"] == "completed" {
			t.Fatalf("MCP task reached %q, want %q: %#v", result["status"], status, result)
		}
		time.Sleep(250 * time.Millisecond)
	}
	t.Fatalf("MCP task did not reach %q", status)
	return nil
}

func mcpCall(t *testing.T, endpoint, method string, params map[string]any, tasks bool) map[string]any {
	t.Helper()
	extensions := map[string]any{}
	if tasks {
		extensions[mcpTasksExtension] = map[string]any{}
	}
	params["_meta"] = map[string]any{
		mcp.MetaKeyProtocolVersion: mcpProtocolVersion,
		mcp.MetaKeyClientInfo:      map[string]any{"name": "kagent-e2e", "version": "1"},
		mcp.MetaKeyClientCapabilities: map[string]any{
			"extensions": extensions,
		},
	}
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	if err != nil {
		t.Fatal(err)
	}
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json, text/event-stream")
	request.Header.Set("Mcp-Protocol-Version", mcpProtocolVersion)
	request.Header.Set("Mcp-Method", method)
	request.Header.Set("X-User-Id", "e2e")
	if method == "tools/call" {
		request.Header.Set("Mcp-Name", params["name"].(string))
	} else if strings.HasPrefix(method, "tasks/") {
		request.Header.Set("Mcp-Name", params["taskId"].(string))
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err = io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.HasPrefix(body, []byte("event:")) {
		_, data, ok := bytes.Cut(body, []byte("data: "))
		if !ok {
			t.Fatalf("invalid MCP event stream: %s", body)
		}
		body = bytes.TrimSpace(data)
	}
	var result map[string]any
	if err := json.Unmarshal(body, &result); err != nil {
		t.Fatalf("decode MCP response (status %d): %v; body = %s", response.StatusCode, err, body)
	}
	if rpcErr := result["error"]; rpcErr != nil {
		t.Fatalf("MCP error: %#v", rpcErr)
	}
	return result
}

func mcpResultText(result map[string]any) string {
	content, _ := result["content"].([]any)
	if len(content) == 0 {
		return ""
	}
	text, _ := content[0].(map[string]any)["text"].(string)
	return text
}
