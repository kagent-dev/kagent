package a2a

import (
	"testing"

	a2atype "github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/stretchr/testify/require"
)

func TestPendingAccessRequest(t *testing.T) {
	pending := map[string]any{"id": "req-1", "kind": "egress", "key": "https://api.github.com:443", "status": "pending", "message": "m"}
	pendingJSON := `{"id":"req-1","kind":"egress","key":"https://api.github.com:443","status":"pending","message":"m"}`
	want := AccessRequest{ID: "req-1", Kind: "egress", Key: "https://api.github.com:443"}

	found := []struct {
		name, tool string
		response   any
	}{
		{"a kagent MCP output", "report_blocker", map[string]any{"output": pending}},
		{"a Claude text block", "mcp__kagent_actor__report_blocker", map[string]any{"result": []any{map[string]any{"type": "text", "text": pendingJSON}}}},
		{"a Claude JSON string", "mcp__kagent_actor__report_blocker", map[string]any{"result": pendingJSON}},
		{"a Codex MCP result with structured content", "kagent_actor.report_blocker", map[string]any{"result": map[string]any{
			"result": map[string]any{"content": []any{map[string]any{"type": "text", "text": "not json"}}, "structuredContent": pending}, "error": nil,
		}}},
	}
	for _, s := range found {
		t.Run("Given "+s.name+", when the result is read, assert that it yields the pending request", func(t *testing.T) {
			got, ok := PendingAccessRequest(NewToolResultPart("call-1", s.tool, s.response))
			require.True(t, ok)
			require.Equal(t, want, got)
		})
	}

	ignored := []struct {
		name string
		part *a2atype.Part
	}{
		{"a no_block_found result", NewToolResultPart("c", "report_blocker", map[string]any{"output": map[string]any{"kind": "egress", "status": "no_block_found", "message": "m"}})},
		{"a not_grantable result", NewToolResultPart("c", "report_blocker", map[string]any{"output": map[string]any{"status": "not_grantable", "message": "m"}})},
		{"a tool error", NewToolResultPart("c", "report_blocker", map[string]any{"result": pendingJSON, "isError": true})},
		{"another tool's result", NewToolResultPart("c", "other__report_blocker", map[string]any{"output": pending})},
		{"a report_blocker call", NewToolCallPart("c", "report_blocker", pending)},
		{"a text part", a2atype.NewTextPart(pendingJSON)},
	}
	for _, s := range ignored {
		t.Run("Given "+s.name+", when the result is read, assert that no request is pending", func(t *testing.T) {
			_, ok := PendingAccessRequest(s.part)
			require.False(t, ok)
		})
	}
}

func TestAccessRequestMessage(t *testing.T) {
	t.Run("Given a request reported twice and another, when the message is built, assert that it names each request once in text and payload", func(t *testing.T) {
		github := AccessRequest{ID: "req-1", Kind: "egress", Key: "https://api.github.com:443"}
		pypi := AccessRequest{ID: "req-2", Kind: "egress", Key: "https://pypi.org:443"}

		message := NewAccessRequestMessage([]AccessRequest{github, github, pypi})

		require.Equal(t, "This task is waiting on access to https://api.github.com:443 (request req-1), https://pypi.org:443 (request req-2). Grant access, then send a message to this task to continue.", message.Parts[0].Text())
		require.Equal(t, &AccessRequestWait{Type: HITLTypeAccessRequest, Requests: []AccessRequest{github, pypi}}, ParseAccessRequestWait(message))
	})
	t.Run("Given an access wait, when a caller summarizes it, assert that it names the agent, key and request", func(t *testing.T) {
		wait := ParseAccessRequestWait(NewAccessRequestMessage([]AccessRequest{{ID: "req-1", Kind: "egress", Key: "https://api.github.com:443"}}))

		require.Equal(t, "child is waiting on access to https://api.github.com:443 (request req-1).", wait.Summary("child"))
	})
	t.Run("Given a payload with a request without an ID, when it is parsed, assert that it is not an access wait", func(t *testing.T) {
		message := &a2atype.Message{}
		require.NoError(t, AttachHITL(message, AccessRequestWait{Type: HITLTypeAccessRequest, Requests: []AccessRequest{{Key: "k"}}}))

		require.Nil(t, ParseAccessRequestWait(message))
	})
}
