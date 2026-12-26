package e2efixture

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/kagent-dev/mockllm"
	"github.com/stretchr/testify/require"
)

// fixtureIDKeys name the JSON fields whose values identify messages, tool calls
// and responses in the mock fixtures.
var fixtureIDKeys = []string{"id", "call_id", "tool_use_id"}

type turnKey struct{}

// startTurnProxy serves a proxy to the mock LLM at baseURL that gives each
// turn of a Session its own response IDs. Native runtimes ignore a reply whose
// IDs an earlier turn used. The turn of a request is the number of times
// prompt appears in it. IDs return to the fixture's before the mock matches
// the request. It returns the proxy URL and a function that returns the turn of
// each request so far, in order.
func startTurnProxy(t *testing.T, baseURL string, cfg mockllm.Config, prompt string) (string, func() []int) {
	t.Helper()
	ids := fixtureIDs(t, cfg)
	var mu sync.Mutex
	var turns []int
	upstream, err := url.Parse(baseURL)
	require.NoError(t, err)
	proxy := httputil.NewSingleHostReverseProxy(upstream)
	proxy.ModifyResponse = func(response *http.Response) error {
		body, err := io.ReadAll(response.Body)
		if err != nil {
			return err
		}
		body = tagTurnIDs(body, ids, response.Request.Context().Value(turnKey{}).(int))
		response.Body = io.NopCloser(bytes.NewReader(body))
		response.ContentLength = int64(len(body))
		response.Header.Set("Content-Length", strconv.Itoa(len(body)))
		return nil
	}
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		turn := bytes.Count(body, []byte(prompt))
		mu.Lock()
		turns = append(turns, turn)
		mu.Unlock()
		body = stripTurnIDs(body, ids)
		r = r.WithContext(context.WithValue(r.Context(), turnKey{}, turn))
		r.Body = io.NopCloser(bytes.NewReader(body))
		r.ContentLength = int64(len(body))
		r.Header.Del("Accept-Encoding")
		proxy.ServeHTTP(w, r)
	}))
	_ = server.Listener.Close()
	server.Listener, err = net.Listen("tcp", "0.0.0.0:0")
	require.NoError(t, err)
	server.Start()
	t.Cleanup(server.Close)
	return server.URL, func() []int {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(turns)
	}
}

// fixtureIDs returns the ID values in cfg, longest first.
func fixtureIDs(t *testing.T, cfg mockllm.Config) []string {
	t.Helper()
	raw, err := json.Marshal(cfg)
	require.NoError(t, err)
	var tree any
	require.NoError(t, json.Unmarshal(raw, &tree))
	var ids []string
	var walk func(any)
	walk = func(node any) {
		switch node := node.(type) {
		case map[string]any:
			for key, value := range node {
				if id, ok := value.(string); ok && id != "" && slices.Contains(fixtureIDKeys, key) && !slices.Contains(ids, id) {
					ids = append(ids, id)
				}
				walk(value)
			}
		case []any:
			for _, value := range node {
				walk(value)
			}
		}
	}
	walk(tree)
	slices.SortFunc(ids, func(a, b string) int { return len(b) - len(a) })
	return ids
}

// tagTurnIDs appends the turn to each quoted fixture ID.
func tagTurnIDs(body []byte, ids []string, turn int) []byte {
	for _, id := range ids {
		body = bytes.ReplaceAll(body, []byte(strconv.Quote(id)), []byte(strconv.Quote(fmt.Sprintf("%s-t%d", id, turn))))
	}
	return body
}

// stripTurnIDs removes the turn that tagTurnIDs appended to fixture IDs.
func stripTurnIDs(body []byte, ids []string) []byte {
	if len(ids) == 0 {
		return body
	}
	quoted := make([]string, len(ids))
	for i, id := range ids {
		quoted[i] = regexp.QuoteMeta(id)
	}
	return regexp.MustCompile(`(`+strings.Join(quoted, "|")+`)-t\d+`).ReplaceAll(body, []byte("$1"))
}
