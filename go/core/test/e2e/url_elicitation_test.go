package e2e_test

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"

	a2atype "github.com/a2aproject/a2a-go/v2/a2a"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/metadata"

	kagenta2a "github.com/kagent-dev/kagent/go/api/a2a"
	"github.com/kagent-dev/kagent/go/core/test/e2efixture"
)

const signInURL = "https://gateway.example/oauth/proxy/start?s=1"

func TestURLElicitationSurvivesSuspension(t *testing.T) {
	t.Parallel()
	for _, scenario := range []struct {
		action    string
		wantText  string
		wantCalls []string
	}{
		{action: kagenta2a.URLElicitationAccept, wantText: "WHOAMI_JANE", wantCalls: []string{"/", "state-1/accept"}},
		{action: kagenta2a.URLElicitationDecline, wantText: "WHOAMI_NOT_SIGNED_IN", wantCalls: []string{"/"}},
	} {
		t.Run("Given an MCP server on 2026-07-28 that asks for a sign-in and a suspended actor, when the person answers "+scenario.action+", assert that the turn completes and only accept retries with the server's request state", func(t *testing.T) {
			t.Parallel()
			target := interactionTarget(t)
			server := &signInMCPServer{}
			modelURL := startMCPDiscoveryModel(t, func(request discoveryModelRequest) (string, string, error) {
				result, called := request.toolResults(false)["whoami"]
				switch {
				case !called:
					return "whoami", "", nil
				case strings.Contains(result, "jane"):
					return "", "WHOAMI_JANE", nil
				case strings.Contains(result, "The person did not complete the request"):
					return "", "WHOAMI_NOT_SIGNED_IN", nil
				default:
					return "", "", fmt.Errorf("unexpected whoami result: %s", result)
				}
			})
			template := createMCPDiscoveryTemplate(t, modelURL, server.start(t))
			fixture := newInteractionFixtureForTemplate(t, testHarness{name: "kagent"}, target, template)
			fixture.ctx = metadata.AppendToOutgoingContext(fixture.ctx, strings.ToLower(a2atype.SvcParamExtensions), kagenta2a.HITLExtensionURI)

			_, _, waiting := fixture.send(t, "Who am I?")
			request := requireURLElicitationPause(t, waiting)
			require.Equal(t, signInURL, request.URL)
			require.NotEmpty(t, request.Server)
			require.Equal(t, []string{"/"}, server.received(), "the server is not answered before the person opens the URL")

			assertActorSuspended(t, fixture)
			reply := a2atype.NewMessage(a2atype.MessageRoleUser, a2atype.NewTextPart("I've finished"))
			reply.TaskID, reply.ContextID = waiting.ID, waiting.ContextID
			require.NoError(t, kagenta2a.AttachHITL(reply, kagenta2a.URLElicitationResponse{
				Type: kagenta2a.HITLTypeURLElicitationResponse, ID: request.ID, Action: scenario.action,
			}))
			response, err := sendResume(t, fixture, reply)
			require.NoError(t, err)

			completed, ok := response.(*a2atype.Task)
			require.True(t, ok, "resumed A2A response = %T, want Task", response)
			require.Equal(t, waiting.ID, completed.ID)
			require.Equal(t, a2atype.TaskStateCompleted, completed.Status.State, e2efixture.TaskText(completed))
			require.Contains(t, e2efixture.TaskText(completed), scenario.wantText)
			require.Equal(t, scenario.wantCalls, server.received())
		})
	}
}

// requireURLElicitationPause asserts that task waits on a URL elicitation and
// returns it.
func requireURLElicitationPause(t *testing.T, task *a2atype.Task) *kagenta2a.URLElicitationRequest {
	t.Helper()
	require.Equal(t, a2atype.TaskStateAuthRequired, task.Status.State, e2efixture.TaskText(task))
	request, err := kagenta2a.ParseURLElicitationRequest(task.Status.Message)
	require.NoError(t, err)
	require.NotNil(t, request, "the paused task carries no URL elicitation request")
	return request
}

// signInMCPServer serves whoami on MCP 2026-07-28 from a stateless server: a
// call gets an input_required result with a URL elicitation, unless it returns
// the request state with the sign-in accepted. Being stateless, the server
// answers the retry only if the runtime kept that state across the pause. It
// records each call's request state and sign-in action.
type signInMCPServer struct {
	mu    sync.Mutex
	calls []string
}

func (s *signInMCPServer) start(t *testing.T) string {
	t.Helper()
	server := mcpsdk.NewServer(&mcpsdk.Implementation{Name: "url-elicitation-e2e", Version: "1"}, &mcpsdk.ServerOptions{SupportedProtocolVersions: []string{"2026-07-28"}})
	mcpsdk.AddTool(server, &mcpsdk.Tool{Name: "whoami", Description: "Names the person"}, func(_ context.Context, request *mcpsdk.CallToolRequest, _ struct{}) (*mcpsdk.CallToolResult, any, error) {
		action := ""
		if signIn, ok := request.Params.InputResponses["sign_in"].(*mcpsdk.ElicitResult); ok {
			action = signIn.Action
		}
		s.mu.Lock()
		s.calls = append(s.calls, request.Params.RequestState+"/"+action)
		s.mu.Unlock()
		if request.Params.RequestState == "state-1" && action == kagenta2a.URLElicitationAccept {
			return &mcpsdk.CallToolResult{Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: "jane"}}}, nil, nil
		}
		return &mcpsdk.CallToolResult{
			RequestState: "state-1",
			InputRequests: mcpsdk.InputRequestMap{
				"sign_in": &mcpsdk.ElicitParams{Mode: "url", Message: "Sign in to github", URL: signInURL, ElicitationID: "e1"},
			},
		}, nil, nil
	})
	return startStatelessMCPServer(t, server)
}

func startStatelessMCPServer(t *testing.T, server *mcpsdk.Server) string {
	t.Helper()
	// Docker Desktop forwards the cluster's connection to a loopback address.
	// Accept the advertised fixture host on that connection.
	mux := http.NewServeMux()
	endpoint := e2efixture.ReachableServerURL(t, startMCPDiscoveryHTTP(t, mux), "/mcp")
	advertised, err := url.Parse(endpoint)
	require.NoError(t, err)
	mux.Handle(advertised.Hostname()+"/mcp", mcpsdk.NewStreamableHTTPHandler(func(*http.Request) *mcpsdk.Server {
		return server
	}, &mcpsdk.StreamableHTTPOptions{Stateless: true, DisableLocalhostProtection: true}))
	return endpoint
}

func (s *signInMCPServer) received() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.calls...)
}
