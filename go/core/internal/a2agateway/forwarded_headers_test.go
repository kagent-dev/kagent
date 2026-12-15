package a2agateway

import (
	"net/http/httptest"
	"testing"

	a2atype "github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2aclient"
	"github.com/stretchr/testify/require"

	apia2a "github.com/kagent-dev/kagent/go/api/a2a"
	"github.com/kagent-dev/kagent/go/core/internal/database"
	authimpl "github.com/kagent-dev/kagent/go/core/internal/httpserver/auth"
	"github.com/kagent-dev/kagent/go/core/pkg/auth"
)

func TestGatewayForwardsOnlyTheRevisionsAllowedHeaders(t *testing.T) {
	caller := a2aclient.ServiceParams{
		a2atype.SvcParamVersion: {string(a2atype.Version)},
		"x-user-id":             {"alice"},
		"x-tenant-id":           {"acme"},
		"x-region":              {"eu-west-1"},
		"cookie":                {"session=secret"},
	}
	for _, scenario := range []struct {
		name      string
		forwarded []string
		want      map[string][]string
		absent    []string
	}{
		{
			name:      "a revision that forwards x-tenant-id and a header the caller omits",
			forwarded: []string{"x-missing", "x-tenant-id"},
			want:      map[string][]string{"x-tenant-id": {"acme"}},
			absent:    []string{"x-region", "cookie", "x-missing"},
		},
		{
			name:   "a revision that forwards no headers",
			absent: []string{"x-tenant-id", "x-region", "cookie"},
		},
		{
			name:      "a stored revision that lists a reserved header",
			forwarded: []string{"cookie", "x-tenant-id"},
			want:      map[string][]string{"x-tenant-id": {"acme"}},
			absent:    []string{"cookie", "x-region"},
		},
	} {
		t.Run("Given "+scenario.name+", when a caller sends a message with extra headers, assert that the runtime receives only the forwarded ones", func(t *testing.T) {
			session := gatewayTestSession()
			task := &a2atype.Task{ID: "runtime-task", ContextID: session.Id, Status: a2atype.TaskStatus{State: a2atype.TaskStateCompleted}}
			store := &gatewayTestStore{session: session, task: task, revision: &database.RuntimeRevision{Revision: session.PreparedRevision, ForwardedHeaders: scenario.forwarded}}
			runtime := &gatewayTestRuntime{task: task}
			gateway := newTestGateway(store, auth.NoopAuthorizer{}, &gatewayTestDialer{client: gatewayTestClient(t, runtime)}, gatewayTestURL)
			server := httptest.NewServer(NewHTTPHandler(gateway, &authimpl.InsecureAuthenticator{}, nil))
			t.Cleanup(server.Close)
			transport := newGatewayTestTransport(t, server.Listener.Addr().String(), a2atype.TransportProtocolJSONRPC)

			_, err := transport.SendMessage(t.Context(), caller, gatewayTestRequest())

			require.NoError(t, err)
			require.True(t, runtime.sent)
			require.NotEmpty(t, runtime.sentParams.Get(apia2a.DispatchHeader), "the dispatch fence still reaches the runtime")
			for name, values := range scenario.want {
				require.Equal(t, values, runtime.sentParams.Get(name), name)
			}
			for _, name := range scenario.absent {
				require.Empty(t, runtime.sentParams.Get(name), name)
			}
		})
	}
}
