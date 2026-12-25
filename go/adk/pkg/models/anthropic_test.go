package models

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAnthropicModelAPIKey(t *testing.T) {
	t.Run("Given a configured API key and no ANTHROPIC_API_KEY, when the model sends a request, assert that the Messages endpoint under the base URL receives the configured key", func(t *testing.T) {
		t.Setenv("ANTHROPIC_API_KEY", "")
		var path, key string
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			path, key = r.URL.Path, r.Header.Get("X-Api-Key")
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":"msg_1","type":"message","role":"assistant","model":"claude-sonnet-4-6",
				"content":[{"type":"text","text":"pod-a"}],"stop_reason":"end_turn","stop_sequence":null,
				"usage":{"input_tokens":4,"output_tokens":5}}`)
		}))
		t.Cleanup(server.Close)

		m, err := NewAnthropicModel(context.Background(), &AnthropicConfig{Model: "claude-sonnet-4-6", BaseUrl: server.URL, APIKey: "configured-key"})
		require.NoError(t, err)
		finalResponse(t, m, false)

		require.Equal(t, "/v1/messages", path)
		require.Equal(t, "configured-key", key)
	})

	t.Run("Given no configured API key and no ANTHROPIC_API_KEY, when the model is created, assert that creation fails naming the missing key", func(t *testing.T) {
		t.Setenv("ANTHROPIC_API_KEY", "")

		_, err := NewAnthropicModel(context.Background(), &AnthropicConfig{Model: "claude-sonnet-4-6"})

		require.ErrorContains(t, err, "ANTHROPIC_API_KEY")
	})
}
