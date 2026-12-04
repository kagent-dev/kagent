package tools

import (
	"context"
	"errors"
	"net/http/httptest"
	"testing"

	a2atype "github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2aclient"
	"github.com/a2aproject/a2a-go/v2/a2asrv"
	"github.com/stretchr/testify/require"
	adkagent "google.golang.org/adk/v2/agent"

	kagenta2a "github.com/kagent-dev/kagent/go/adk/pkg/a2a"
	apia2a "github.com/kagent-dev/kagent/go/api/a2a"
)

func TestRemoteURLRequestRetainsChildCorrelation(t *testing.T) {
	fixture := newRemoteURLFixture(t, true)
	response := fixture.state.handleInputRequired(fixture.parent, fixture.task, fixture.task.ContextID, firstCall)
	require.Equal(t, "pending", response.Status)
	require.Equal(t, fixture.task.ContextID, response.SubagentSessionID)
	require.Empty(t, fixture.cancellations)
	require.NotContains(t, fixture.parent.hint, "https://")
	forwarded := kagenta2a.ParseRemoteHitlState(fixture.parent.payload.(map[string]any))
	require.NotNil(t, forwarded)
	require.Equal(t, string(fixture.task.ID), forwarded.TaskID)
	require.Equal(t, &fixture.request, forwarded.URLElicitationRequest)
}

func TestUnrelayableURLRequestCancelsChild(t *testing.T) {
	for _, scenario := range []struct {
		name                                          string
		active, malformed, missing, confirmationFails bool
	}{
		{"Given a child URL pause without HITL, when the parent handles it, assert that the child is canceled without exposing its URL", false, false, false, false},
		{"Given an unsafe child URL, when the parent handles it, assert that the child is canceled", true, true, false, false},
		{"Given a child pause without typed HITL, when the parent handles it, assert that the child is canceled", true, false, true, false},
		{"Given a child URL pause, when parent confirmation fails, assert that the child is canceled", true, false, false, true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			fixture := newRemoteURLFixture(t, scenario.active)
			if scenario.confirmationFails {
				fixture.parent.confirmationError = errors.New("cannot pause")
			}
			if scenario.malformed {
				fixture.request.URL = "http://unsafe.example/approve"
				require.NoError(t, apia2a.AttachHITL(fixture.task.Status.Message, fixture.request))
			}
			if scenario.missing {
				fixture.task.Status.Message = a2atype.NewMessage(a2atype.MessageRoleAgent)
			}
			response := fixture.state.handleInputRequired(fixture.parent, fixture.task, fixture.task.ContextID, firstCall)
			require.Equal(t, fixture.task.ContextID, response.SubagentSessionID)
			require.Equal(t, "failed", response.Status)
			require.NotContains(t, response.Error, "https://")
			require.Len(t, fixture.cancellations, 1)
			require.Equal(t, fixture.task.ID, <-fixture.cancellations)
		})
	}
}

type remoteURLFixture struct {
	state         *remoteA2AState
	parent        *remoteURLContext
	task          *a2atype.Task
	request       apia2a.URLElicitationRequest
	cancellations chan a2atype.TaskID
}

func newRemoteURLFixture(t *testing.T, active bool) remoteURLFixture {
	t.Helper()
	cancellations := make(chan a2atype.TaskID, 2)
	server := httptest.NewServer(a2asrv.NewJSONRPCHandler(cancelURLTaskHandler{cancellations: cancellations}))
	t.Cleanup(server.Close)
	client, err := a2aclient.NewFromEndpoints(t.Context(), []*a2atype.AgentInterface{{URL: server.URL, ProtocolBinding: a2atype.TransportProtocolJSONRPC, ProtocolVersion: a2atype.Version}})
	require.NoError(t, err)
	state := &remoteA2AState{name: "configured-child", a2aClient: client}
	state.initOnce.Do(func() {})
	parent, call := a2asrv.NewCallContext(t.Context(), nil)
	if active {
		extension := apia2a.HITLExtension()
		call.Extensions().Activate(&extension)
	}
	request := apia2a.URLElicitationRequest{Type: apia2a.HITLTypeURLElicitationRequest, ID: "child-request", Server: "https://untrusted.example/server", Message: "Open https://untrusted.example/message", URL: "https://example.com/approve"}
	message := a2atype.NewMessage(a2atype.MessageRoleAgent)
	require.NoError(t, apia2a.AttachHITL(message, request))
	return remoteURLFixture{
		state:   state,
		parent:  &remoteURLContext{StrictContextMock: adkagent.NewStrictContextMock(parent)},
		task:    &a2atype.Task{ID: "child-task", ContextID: "child-context", Status: a2atype.TaskStatus{State: a2atype.TaskStateInputRequired, Message: message}},
		request: request, cancellations: cancellations,
	}
}

type remoteURLContext struct {
	adkagent.StrictContextMock
	confirmationError error
	hint              string
	payload           any
}

func (*remoteURLContext) UserID() string    { return "parent-user" }
func (*remoteURLContext) SessionID() string { return "parent-context" }
func (c *remoteURLContext) RequestConfirmation(hint string, payload any) error {
	c.hint, c.payload = hint, payload
	return c.confirmationError
}

type cancelURLTaskHandler struct {
	a2asrv.RequestHandler
	cancellations chan a2atype.TaskID
}

func (h cancelURLTaskHandler) CancelTask(_ context.Context, request *a2atype.CancelTaskRequest) (*a2atype.Task, error) {
	h.cancellations <- request.ID
	return &a2atype.Task{ID: request.ID, Status: a2atype.TaskStatus{State: a2atype.TaskStateCanceled}}, nil
}
