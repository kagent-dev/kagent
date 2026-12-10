package e2efixture

import (
	"encoding/json"
	"testing"

	"github.com/kagent-dev/mockllm"
	"github.com/stretchr/testify/require"
)

func TestTurnIDs(t *testing.T) {
	var cfg mockllm.Config
	require.NoError(t, json.Unmarshal([]byte(`{"anthropic":[{"name":"start","match":{"match_type":"contains","message":{"role":"user","content":[{"type":"text","text":"go"}]}},
		"response":{"id":"msg_add","type":"message","role":"assistant","content":[{"type":"tool_use","id":"toolu_add","name":"add","input":{}}]}}]}`), &cfg))
	ids := fixtureIDs(t, cfg)

	t.Run("Given a fixture, when collecting its IDs, assert that the longest comes first", func(t *testing.T) {
		require.Equal(t, []string{"toolu_add", "msg_add"}, ids)
	})
	t.Run("Given a second-turn response, when tagging and then stripping its IDs, assert that the request regains the fixture IDs", func(t *testing.T) {
		response := []byte(`{"id":"msg_add","content":[{"type":"tool_use","id":"toolu_add"}]}`)
		tagged := tagTurnIDs(response, ids, 2)
		require.JSONEq(t, `{"id":"msg_add-t2","content":[{"type":"tool_use","id":"toolu_add-t2"}]}`, string(tagged))
		request := []byte(`{"messages":[{"content":[{"type":"tool_result","tool_use_id":"toolu_add-t2"}]}]}`)
		require.JSONEq(t, `{"messages":[{"content":[{"type":"tool_result","tool_use_id":"toolu_add"}]}]}`, string(stripTurnIDs(request, ids)))
	})
	t.Run("Given text that only contains an ID, when tagging, assert that it is unchanged", func(t *testing.T) {
		require.Equal(t, `{"text":"see toolu_add"}`, string(tagTurnIDs([]byte(`{"text":"see toolu_add"}`), ids, 3)))
	})
}
