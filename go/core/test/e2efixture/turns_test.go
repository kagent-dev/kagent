package e2efixture

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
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

func TestTurnProxy(t *testing.T) {
	t.Run("Given a turn proxy, when requests carry the prompt once and then twice, assert that it records turns 1 and 2 and tags the reply of each", func(t *testing.T) {
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, `{"id":"msg_add"}`)
		}))
		t.Cleanup(upstream.Close)
		var cfg mockllm.Config
		require.NoError(t, json.Unmarshal([]byte(`{"anthropic":[{"name":"start","response":{"id":"msg_add"}}]}`), &cfg))
		proxyURL, turns := startTurnProxy(t, upstream.URL, cfg, "go")

		var replies []string
		for _, body := range []string{`{"messages":["go"]}`, `{"messages":["go","msg_add-t1","go"]}`} {
			response, err := http.Post(proxyURL, "application/json", strings.NewReader(body))
			require.NoError(t, err)
			reply, err := io.ReadAll(response.Body)
			require.NoError(t, err)
			require.NoError(t, response.Body.Close())
			replies = append(replies, string(reply))
		}

		require.Equal(t, []int{1, 2}, turns())
		require.Equal(t, []string{`{"id":"msg_add-t1"}`, `{"id":"msg_add-t2"}`}, replies)
	})
}
