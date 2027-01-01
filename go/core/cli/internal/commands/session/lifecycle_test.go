package session

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
	clioutput "github.com/kagent-dev/kagent/go/core/cli/internal/output"
)

func TestCreateSessionGeneratedRequestIDIsStable(t *testing.T) {
	cfg := &CreateCfg{Agent: "smoke"}
	ensureRequestID(cfg)
	requestID := cfg.RequestID
	require.NoError(t, uuid.Validate(requestID))
	ensureRequestID(cfg)
	assert.Equal(t, requestID, cfg.RequestID)

	client := &lifecycleSessionClient{createSession: testSession()}
	require.NoError(t, create(t.Context(), client, "kagent", cfg, clioutput.FormatTable, &bytes.Buffer{}))
	assert.Equal(t, requestID, client.createRequest.GetRequestId())
}

func TestCreateSessionExplicitReplayIDAndOutput(t *testing.T) {
	tests := []struct {
		name   string
		format clioutput.Format
	}{
		{name: "table", format: clioutput.FormatTable},
		{name: "json", format: clioutput.FormatJSON},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := &lifecycleSessionClient{createSession: testSession()}
			cfg := &CreateCfg{
				Agent: "smoke", RequestID: "replay-1",
			}
			var output bytes.Buffer

			require.NoError(t, create(t.Context(), client, "kagent", cfg, tt.format, &output))
			assert.Equal(t, &apiv1.CreateSessionRequest{
				Agent: &apiv1.ResourceReference{Namespace: "kagent", Name: "smoke"}, RequestId: "replay-1",
			}, client.createRequest)
			assert.Contains(t, output.String(), testSessionID)
			if tt.format == clioutput.FormatJSON {
				assert.True(t, json.Valid(output.Bytes()))
			} else {
				assert.Contains(t, output.String(), "READY")
			}
		})
	}
}

func TestCreateSessionReturnsCreatedSession(t *testing.T) {
	client := &lifecycleSessionClient{createSession: testSession()}
	cfg := &CreateCfg{Agent: "smoke", RequestID: "replay-1"}

	response, err := createSession(t.Context(), client, "kagent", cfg)
	require.NoError(t, err)
	assert.Equal(t, testSessionID, response.GetSession().GetId())
	assert.Equal(t, &apiv1.CreateSessionRequest{
		Agent: &apiv1.ResourceReference{Namespace: "kagent", Name: "smoke"}, RequestId: "replay-1",
	}, client.createRequest)
}

func TestCreateSessionErrors(t *testing.T) {
	tests := []struct {
		name    string
		client  *lifecycleSessionClient
		wantErr string
	}{
		{name: "API error", client: &lifecycleSessionClient{createErr: status.Error(codes.Internal, "boom")}, wantErr: "create Session"},
		{name: "no session", client: &lifecycleSessionClient{}, wantErr: "returned no Session"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := createSession(t.Context(), tt.client, "kagent", &CreateCfg{Agent: "smoke"})
			require.ErrorContains(t, err, tt.wantErr)
		})
	}
}

func TestDeleteSession(t *testing.T) {
	client := &lifecycleSessionClient{deleteSession: &apiv1.Session{
		Id: testSessionID, State: apiv1.RuntimeState_RUNTIME_STATE_DELETED,
	}}
	cfg := &DeleteCfg{SessionID: testSessionID}
	var output bytes.Buffer

	require.NoError(t, deleteSession(t.Context(), client, cfg, clioutput.FormatTable, &output))
	assert.Equal(t, &apiv1.DeleteSessionRequest{
		SessionId: testSessionID,
	}, client.deleteRequest)
	assert.Contains(t, output.String(), testSessionID)
	assert.Contains(t, output.String(), "DELETED")
}

func TestDeleteSessionAborted(t *testing.T) {
	client := &lifecycleSessionClient{deleteErr: status.Error(codes.Aborted, "conflict")}
	cfg := &DeleteCfg{SessionID: testSessionID}

	err := deleteSession(t.Context(), client, cfg, clioutput.FormatTable, &bytes.Buffer{})
	require.ErrorContains(t, err, "stop active turns or use --force, and retry any pending lifecycle operation")
	assert.Equal(t, codes.Aborted, status.Code(err))
}

func TestDeleteSessionForce(t *testing.T) {
	client := &lifecycleSessionClient{deleteSession: &apiv1.Session{Id: testSessionID, State: apiv1.RuntimeState_RUNTIME_STATE_DELETED}}
	cfg := &DeleteCfg{SessionID: testSessionID, Force: true}
	require.NoError(t, deleteSession(t.Context(), client, cfg, clioutput.FormatTable, &bytes.Buffer{}))
	require.True(t, client.deleteRequest.GetForce())
	require.Equal(t, testSessionID, client.deleteRequest.GetSessionId())
	command := newDeleteCmd()
	require.NoError(t, command.ParseFlags([]string{"--force"}))
	force, err := command.Flags().GetBool("force")
	require.NoError(t, err)
	require.True(t, force)
}

func TestUpgradeSession(t *testing.T) {
	t.Run("Given a Session, when it is upgraded, assert that the request names it and the upgraded Session is printed", func(t *testing.T) {
		client := &lifecycleSessionClient{upgradeSession: testSession()}
		var output bytes.Buffer

		err := upgradeSession(t.Context(), client, &UpgradeCfg{SessionID: testSessionID}, clioutput.FormatTable, &output)

		require.NoError(t, err)
		assert.Equal(t, &apiv1.UpgradeSessionRequest{SessionId: testSessionID}, client.upgradeRequest)
		assert.Contains(t, output.String(), testSessionID)
	})

	for _, test := range []struct {
		name string
		code codes.Code
		hint string
	}{
		{name: "an upgrade interrupted by a runtime outage", code: codes.Unavailable, hint: "run the command again to continue it"},
		{name: "a Session owned by other lifecycle work", code: codes.Aborted, hint: "retry once it finishes"},
		{name: "a Session with a turn waiting for input", code: codes.FailedPrecondition, hint: "answer or cancel it first"},
	} {
		t.Run("Given "+test.name+", when it is upgraded, assert that the error keeps its code and says what to do next", func(t *testing.T) {
			client := &lifecycleSessionClient{upgradeErr: status.Error(test.code, "session has a turn waiting for input or approval; answer or cancel it first")}

			err := upgradeSession(t.Context(), client, &UpgradeCfg{SessionID: testSessionID}, clioutput.FormatTable, &bytes.Buffer{})

			require.ErrorContains(t, err, test.hint)
			assert.Equal(t, test.code, status.Code(err))
		})
	}

	t.Run("Given a Session with a newer Agent revision available, when it is listed, assert that the table abbreviates the revision to upgrade to", func(t *testing.T) {
		session := testSession()
		session.AvailableRevision = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
		var output bytes.Buffer

		require.NoError(t, writeSessionsTable(&output, []*apiv1.Session{session}, ""))

		assert.Contains(t, output.String(), "0123456789ab")
		assert.NotContains(t, output.String(), "0123456789abc")
	})
}

type lifecycleSessionClient struct {
	upgradeSession *apiv1.Session
	upgradeRequest *apiv1.UpgradeSessionRequest
	upgradeErr     error
	createSession  *apiv1.Session
	deleteSession  *apiv1.Session
	createRequest  *apiv1.CreateSessionRequest
	deleteRequest  *apiv1.DeleteSessionRequest
	createErr      error
	deleteErr      error
}

func (c *lifecycleSessionClient) CreateSession(
	_ context.Context,
	request *apiv1.CreateSessionRequest,
) (*apiv1.CreateSessionResponse, error) {
	c.createRequest = request
	if c.createErr != nil {
		return nil, c.createErr
	}
	return &apiv1.CreateSessionResponse{Session: c.createSession}, nil
}

func (c *lifecycleSessionClient) DeleteSession(
	_ context.Context,
	request *apiv1.DeleteSessionRequest,
) (*apiv1.DeleteSessionResponse, error) {
	c.deleteRequest = request
	if c.deleteErr != nil {
		return nil, c.deleteErr
	}
	return &apiv1.DeleteSessionResponse{Session: c.deleteSession}, nil
}

func (c *lifecycleSessionClient) UpgradeSession(
	_ context.Context,
	request *apiv1.UpgradeSessionRequest,
) (*apiv1.UpgradeSessionResponse, error) {
	c.upgradeRequest = request
	if c.upgradeErr != nil {
		return nil, c.upgradeErr
	}
	return &apiv1.UpgradeSessionResponse{Session: c.upgradeSession}, nil
}
