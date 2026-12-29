package gatewaycatalog

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestClientListsResources(t *testing.T) {
	t.Run("Given a gateway with a file model and a database model, when the models are listed, assert that both are returned with their source and revision", func(t *testing.T) {
		gateway := newFakeGateway(t)
		gateway.respond(http.StatusOK, `{"resources":[
			{"kind":"llm.model","id":"gpt-5","uid":"1","value":{"name":"gpt-5","provider":"openAI"},"source":"database","revision":7,"createdAt":"2026-01-01T00:00:00Z"},
			{"kind":"llm.model","id":"claude-*","value":{"name":"claude-*","provider":"anthropic"},"source":"file"},
			{"kind":"llm.model","id":"local","value":{"name":"local"},"source":"file"}]}`)

		resources, err := gateway.client().List(t.Context(), KindModel)

		require.NoError(t, err)
		require.Equal(t, []Resource{
			{Kind: "llm.model", ID: "gpt-5", Value: map[string]any{"name": "gpt-5", "provider": "openAI"}, Source: "database", Revision: "7"},
			{Kind: "llm.model", ID: "claude-*", Value: map[string]any{"name": "claude-*", "provider": "anthropic"}, Source: "file"},
			{Kind: "llm.model", ID: "local", Value: map[string]any{"name": "local"}, Source: "file"},
		}, resources)
		require.Equal(t, []recordedRequest{{Method: http.MethodGet, URI: "/api/config/resources/llm.model"}}, gateway.requests)
	})

	t.Run("Given a gateway that answers with something other than a resource list, when the models are listed, assert that the call fails", func(t *testing.T) {
		gateway := newFakeGateway(t)
		gateway.respond(http.StatusOK, `<html>not the config API</html>`)

		_, err := gateway.client().List(t.Context(), KindModel)

		require.ErrorContains(t, err, "failed to decode gateway llm.model resources")
		require.Zero(t, StatusCode(err), "a malformed answer is not a refusal")
	})
}

func TestClientPutsResources(t *testing.T) {
	t.Run("Given a gateway, when two MCP targets are put, assert that one request carries both values and nothing else", func(t *testing.T) {
		gateway := newFakeGateway(t)
		gateway.respond(http.StatusOK, `{"resources":[]}`)

		_, err := gateway.client().Put(t.Context(), KindMCPTarget, []any{
			map[string]any{"name": "weather", "endpoint": "/tools/mcp", "mcp": map[string]any{"host": "http://weather/mcp"}},
			map[string]any{"name": "notes", "endpoint": "/tools/mcp"},
		})

		require.NoError(t, err)
		require.Len(t, gateway.requests, 1)
		request := gateway.requests[0]
		require.Equal(t, http.MethodPut, request.Method)
		require.Equal(t, "/api/config/resources/mcp.target", request.URI)
		require.Equal(t, "application/json", request.ContentType)
		require.JSONEq(t, `{"resources":[
			{"value":{"name":"weather","endpoint":"/tools/mcp","mcp":{"host":"http://weather/mcp"}}},
			{"value":{"name":"notes","endpoint":"/tools/mcp"}}]}`, request.Body)
	})
}

func TestClientPutsAResourceByID(t *testing.T) {
	t.Run("Given a gateway, when an entry's policy is put as a list, assert that its id is one path segment and the stored resource is returned", func(t *testing.T) {
		gateway := newFakeGateway(t)
		gateway.respond(http.StatusOK, `{"resources":[{"kind":"mcp.policy","id":"/tools/mcp:localRateLimit","value":[{"maxTokens":1}],"source":"database","revision":3}]}`)

		stored, err := gateway.client().PutID(t.Context(), KindMCPPolicy, "/tools/mcp:localRateLimit", "", []any{map[string]any{"maxTokens": 1}})

		require.NoError(t, err)
		require.Equal(t, []Resource{{Kind: KindMCPPolicy, ID: "/tools/mcp:localRateLimit", Value: []any{map[string]any{"maxTokens": 1.0}}, Source: "database", Revision: "3"}}, stored)
		require.Len(t, gateway.requests, 1)
		require.Equal(t, http.MethodPut, gateway.requests[0].Method)
		require.Equal(t, "/api/config/resources/mcp.policy/%2Ftools%2Fmcp:localRateLimit", gateway.requests[0].URI)
		require.JSONEq(t, `{"value":[{"maxTokens":1}]}`, gateway.requests[0].Body)
	})

	t.Run("Given a policy without an id, when it is put, assert that no request reaches the kind's collection", func(t *testing.T) {
		gateway := newFakeGateway(t)

		_, err := gateway.client().PutID(t.Context(), KindModelPolicy, "", "", map[string]any{})

		require.ErrorContains(t, err, "has no id")
		require.Empty(t, gateway.requests)
	})
}

func TestClientSendsWritePreconditions(t *testing.T) {
	model := map[string]any{"name": "gpt-5"}
	for _, scenario := range []struct {
		name    string
		write   func(context.Context, *Client) error
		match   string
		noMatch string
	}{
		{name: "a model is created", noMatch: "*", write: func(ctx context.Context, c *Client) error {
			_, err := c.Create(ctx, KindModel, model)
			return err
		}},
		{name: "a model is replaced at a revision", match: "7", write: func(ctx context.Context, c *Client) error {
			_, err := c.PutID(ctx, KindModel, "gpt-5", "7", model)
			return err
		}},
		{name: "a model is deleted at a revision", match: "7", write: func(ctx context.Context, c *Client) error {
			return c.Delete(ctx, KindModel, "gpt-5", "7")
		}},
		{name: "a model is replaced at any revision", write: func(ctx context.Context, c *Client) error {
			_, err := c.PutID(ctx, KindModel, "gpt-5", "", model)
			return err
		}},
	} {
		t.Run("Given a gateway, when "+scenario.name+", assert that the request carries only that precondition", func(t *testing.T) {
			var headers http.Header
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				headers = r.Header
				_, _ = w.Write([]byte(`{"resources":[]}`))
			}))
			t.Cleanup(server.Close)
			client, err := NewClient(server.URL, nil, time.Minute)
			require.NoError(t, err)

			require.NoError(t, scenario.write(t.Context(), client))

			require.Equal(t, scenario.match, headers.Get("If-Match"))
			require.Equal(t, scenario.noMatch, headers.Get("If-None-Match"))
		})
	}
}

func TestClientDeletesResourcesByID(t *testing.T) {
	for _, scenario := range []struct {
		name string
		kind string
		id   string
		uri  string
	}{
		{name: "a model, whose id is its name", kind: KindModel, id: "gpt-5", uri: "/api/config/resources/llm.model/gpt-5"},
		{name: "an MCP target, whose id holds slashes and a colon", kind: KindMCPTarget, id: "/merged/mcp:alpha", uri: "/api/config/resources/mcp.target/%2Fmerged%2Fmcp:alpha"},
		{name: "an entry's MCP settings, whose id is the endpoint", kind: KindMCPSettings, id: "/merged/mcp", uri: "/api/config/resources/mcp.settings/%2Fmerged%2Fmcp"},
	} {
		t.Run("Given a gateway, when "+scenario.name+" is deleted, assert that the id is sent as one path segment with only its slashes escaped", func(t *testing.T) {
			gateway := newFakeGateway(t)
			gateway.respond(http.StatusNoContent, "")

			err := gateway.client().Delete(t.Context(), scenario.kind, scenario.id, "")

			require.NoError(t, err)
			require.Equal(t, []recordedRequest{{Method: http.MethodDelete, URI: scenario.uri}}, gateway.requests)
		})
	}

	t.Run("Given a resource without an id, when it is deleted, assert that no request reaches the kind's collection", func(t *testing.T) {
		gateway := newFakeGateway(t)

		err := gateway.client().Delete(t.Context(), KindMCPTarget, "", "")

		require.ErrorContains(t, err, "has no id")
		require.Empty(t, gateway.requests)
	})
}

func TestClientReportsGatewayRefusals(t *testing.T) {
	for _, scenario := range []struct {
		name   string
		status int
		body   string
		want   string
	}{
		{name: "rejects the value with its own error", status: http.StatusBadRequest, body: `"unknown provider \"openAi\""`, want: `unknown provider "openAi"`},
		{name: "reports a conflict with its own error", status: http.StatusConflict, body: `"llm.model gpt-5 changed since it was read"`, want: "llm.model gpt-5 changed since it was read"},
		{name: "cannot decode the request", status: http.StatusUnprocessableEntity, body: "Failed to deserialize the JSON body\n", want: "Failed to deserialize the JSON body"},
		{name: "fails without an explanation", status: http.StatusInternalServerError, body: "", want: "Internal Server Error"},
	} {
		t.Run("Given a gateway that "+scenario.name+", when a model is put, assert that the error carries the status and the gateway's text", func(t *testing.T) {
			gateway := newFakeGateway(t)
			gateway.respond(scenario.status, scenario.body)

			_, err := gateway.client().Put(t.Context(), KindModel, []any{map[string]any{"name": "gpt-5"}})

			var refusal *Error
			require.ErrorAs(t, err, &refusal)
			require.Equal(t, Error{StatusCode: scenario.status, Message: scenario.want}, *refusal)
			require.Equal(t, scenario.status, StatusCode(err))
		})
	}

	t.Run("Given a gateway that is not listening, when the models are listed, assert that the failure is not a refusal", func(t *testing.T) {
		gateway := newFakeGateway(t)
		client := gateway.client()
		gateway.server.Close()

		_, err := client.List(t.Context(), KindModel)

		require.Error(t, err)
		require.Zero(t, StatusCode(err))
	})
}

func TestClientRetriesAWriteThatLostARace(t *testing.T) {
	t.Run("Given a gateway whose configuration changes during the first two writes, when a model is put, assert that the same request is sent until it is accepted", func(t *testing.T) {
		var bodies []string
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			bodies = append(bodies, string(body))
			if len(bodies) <= 2 {
				w.WriteHeader(http.StatusConflict)
				_, _ = io.WriteString(w, `"config store changed during validation (expected generation 4, found 5)"`)
				return
			}
			_, _ = io.WriteString(w, `{"resources":[]}`)
		}))
		t.Cleanup(server.Close)
		client, err := NewClient(server.URL, nil, 5*time.Second)
		require.NoError(t, err)

		_, err = client.Put(t.Context(), KindModel, []any{map[string]any{"name": "gpt-5"}})

		require.NoError(t, err)
		require.Len(t, bodies, 3)
		for _, body := range bodies {
			require.JSONEq(t, `{"resources":[{"value":{"name":"gpt-5"}}]}`, body)
		}
	})
}

func TestClientBoundsEachCall(t *testing.T) {
	t.Run("Given a gateway that does not answer, when the models are listed, assert that the call ends at the client's timeout", func(t *testing.T) {
		release := make(chan struct{})
		server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
		t.Cleanup(server.Close)
		t.Cleanup(func() { close(release) })
		client, err := NewClient(server.URL, nil, 50*time.Millisecond)
		require.NoError(t, err)

		started := time.Now()
		_, err = client.List(t.Context(), KindModel)

		require.Error(t, err)
		require.Less(t, time.Since(started), 5*time.Second)
	})
}

func TestClientPresentsItsCertificate(t *testing.T) {
	newGateway := func(t *testing.T) *httptest.Server {
		t.Helper()
		gateway := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, `{"resources":[]}`)
		}))
		gateway.TLS = &tls.Config{ClientAuth: tls.RequireAnyClientCert}
		gateway.StartTLS()
		t.Cleanup(gateway.Close)
		return gateway
	}

	t.Run("Given a gateway that requires a client certificate, when a client that has one lists the models, assert that the gateway answers", func(t *testing.T) {
		gateway := newGateway(t)
		tlsConfig := gateway.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
		tlsConfig.Certificates = gateway.TLS.Certificates
		client, err := NewClient(gateway.URL, tlsConfig, 5*time.Second)
		require.NoError(t, err)

		_, err = client.List(t.Context(), KindModel)

		require.NoError(t, err)
	})

	t.Run("Given a gateway that requires a client certificate, when a client without one lists the models, assert that the call fails and is not a refusal", func(t *testing.T) {
		gateway := newGateway(t)
		client, err := NewClient(gateway.URL, gateway.Client().Transport.(*http.Transport).TLSClientConfig, 5*time.Second)
		require.NoError(t, err)

		_, err = client.List(t.Context(), KindModel)

		require.Error(t, err)
		require.Zero(t, StatusCode(err))
	})
}

func TestNewClientRequiresAnHTTPBaseURL(t *testing.T) {
	for _, scenario := range []struct {
		name  string
		url   string
		valid bool
	}{
		{name: "an http URL", url: "http://atenet-egress.ate-system.svc:15000", valid: true},
		{name: "an https URL under a path", url: "https://gateway.example/admin/", valid: true},
		{name: "a URL without a scheme", url: "atenet-egress.ate-system.svc:15000"},
		{name: "a URL of another scheme", url: "dns:///atenet-egress.ate-system.svc:15000"},
	} {
		t.Run("Given "+scenario.name+", when a client is created, assert that only an http or https URL with a host is accepted", func(t *testing.T) {
			_, err := NewClient(scenario.url, nil, time.Second)

			require.Equal(t, scenario.valid, err == nil, "error: %v", err)
		})
	}

	t.Run("Given a base URL under a path, when a target is deleted, assert that the request keeps the path prefix", func(t *testing.T) {
		gateway := newFakeGateway(t)
		gateway.respond(http.StatusNoContent, "")
		client, err := NewClient(gateway.server.URL+"/admin/", nil, time.Second)
		require.NoError(t, err)

		require.NoError(t, client.Delete(t.Context(), KindMCPTarget, "/tools/mcp:weather", ""))

		require.Equal(t, "/admin/api/config/resources/mcp.target/%2Ftools%2Fmcp:weather", gateway.requests[0].URI)
	})
}

// recordedRequest is a request as the gateway received it. URI is the request
// target exactly as it was sent, before any decoding.
type recordedRequest struct {
	Method      string
	URI         string
	ContentType string
	Body        string
}

type fakeGateway struct {
	t        *testing.T
	server   *httptest.Server
	status   int
	body     string
	requests []recordedRequest
}

func newFakeGateway(t *testing.T) *fakeGateway {
	t.Helper()
	gateway := &fakeGateway{t: t, status: http.StatusOK, body: `{"resources":[]}`}
	gateway.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if len(body) > 0 && !json.Valid(body) {
			http.Error(w, "request body is not JSON", http.StatusBadRequest)
			return
		}
		gateway.requests = append(gateway.requests, recordedRequest{Method: r.Method, URI: r.RequestURI, ContentType: r.Header.Get("Content-Type"), Body: string(body)})
		w.WriteHeader(gateway.status)
		_, _ = io.WriteString(w, gateway.body)
	}))
	t.Cleanup(gateway.server.Close)
	return gateway
}

func (g *fakeGateway) respond(status int, body string) {
	g.status, g.body = status, body
}

func (g *fakeGateway) client() *Client {
	g.t.Helper()
	client, err := NewClient(g.server.URL, nil, 5*time.Second)
	require.NoError(g.t, err)
	return client
}
