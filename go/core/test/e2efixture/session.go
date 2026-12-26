package e2efixture

import (
	"context"
	"strings"
	"testing"
	"time"

	a2atype "github.com/a2aproject/a2a-go/v2/a2a"
	a2apb "github.com/a2aproject/a2a-go/v2/a2apb/v1"
	"github.com/a2aproject/a2a-go/v2/a2apb/v1/pbconv"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"k8s.io/apimachinery/pkg/util/wait"

	kagenta2a "github.com/kagent-dev/kagent/go/api/a2a"
	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
)

// OutgoingContext adds the fixture caller identity and the A2A version to ctx.
func OutgoingContext(ctx context.Context) context.Context {
	return metadata.AppendToOutgoingContext(ctx, "x-user-id", UserID, a2atype.SvcParamVersion, string(a2atype.Version))
}

// Session is one conversation with an Agent through the public A2A API.
type Session struct {
	Client      a2apb.A2AServiceClient
	Sessions    apiv1.SessionServiceClient
	Checkpoints apiv1.CheckpointServiceClient
	System      apiv1.SystemServiceClient
	ID          string
	ContextID   string
	// Tenant routes A2A requests to the Session's Agent.
	Tenant string
}

// NewSession creates a READY Session for the Agent namespace/agent and deletes
// it on cleanup. ctx must carry OutgoingContext metadata.
func NewSession(ctx context.Context, t *testing.T, conn *grpc.ClientConn, namespace, agent string) *Session {
	t.Helper()
	sessions := apiv1.NewSessionServiceClient(conn)
	request := &apiv1.CreateSessionRequest{
		Agent: &apiv1.ResourceReference{Namespace: namespace, Name: agent}, RequestId: uuid.NewString(),
	}
	var created *apiv1.CreateSessionResponse
	err := wait.PollUntilContextTimeout(ctx, time.Second, time.Minute, true, func(ctx context.Context) (bool, error) {
		var err error
		created, err = sessions.CreateSession(ctx, request)
		if status.Code(err) == codes.FailedPrecondition {
			return false, nil
		}
		return err == nil, err
	})
	require.NoError(t, err, "create Session")
	session := created.GetSession()
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(OutgoingContext(context.Background()), time.Minute)
		defer cleanupCancel()
		// DeleteSession waits for Substrate deletion before completing the Session.
		if cleanupErr := DeleteIdleSession(cleanupCtx, sessions, session.GetId()); cleanupErr != nil {
			t.Errorf("delete Session: %v", cleanupErr)
		}
	})
	require.Equal(t, apiv1.RuntimeState_RUNTIME_STATE_READY, session.GetState(), "created Session state")
	return &Session{
		Tenant:      session.GetAgent().GetRef().GetNamespace() + "/" + session.GetAgent().GetRef().GetName(),
		Client:      a2apb.NewA2AServiceClient(conn),
		Sessions:    sessions,
		Checkpoints: apiv1.NewCheckpointServiceClient(conn),
		System:      apiv1.NewSystemServiceClient(conn),
		ID:          session.GetId(),
		ContextID:   session.GetContextId(),
	}
}

// Send sends text in the Session and returns the resulting Task.
func (s *Session) Send(ctx context.Context, t *testing.T, text string) (*a2atype.Message, *a2apb.SendMessageRequest, *a2atype.Task) {
	t.Helper()
	message, request := NewMessageRequest(t, text)
	message.ContextID = s.ID
	request.Message.ContextId = s.ID
	request.Tenant = s.Tenant
	response, err := SendMessageWithRetry(ctx, s.Client, request)
	require.NoError(t, err, "send A2A message")
	result, err := pbconv.FromProtoSendMessageResponse(response)
	require.NoError(t, err, "decode A2A response")
	task, ok := result.(*a2atype.Task)
	require.True(t, ok, "A2A response = %T, want Task", result)
	return message, request, task
}

// HITLContext enables the human-in-the-loop extension, so a tool that needs
// approval stops the Task at INPUT_REQUIRED.
func HITLContext(ctx context.Context) context.Context {
	return metadata.AppendToOutgoingContext(ctx, strings.ToLower(a2atype.SvcParamExtensions), kagenta2a.HITLExtensionURI)
}

// DecideTool answers the single tool approval request of the waiting Task and
// returns the reply and the resumed Task. ctx must come from HITLContext.
func (s *Session) DecideTool(ctx context.Context, t *testing.T, waiting *a2atype.Task, approved bool, rejectionReason string) (*a2atype.Message, *a2atype.Task) {
	t.Helper()
	request, err := kagenta2a.ParseToolApprovalRequest(waiting.Status.Message)
	require.NoError(t, err, "parse tool approval request")
	require.NotNil(t, request, "INPUT_REQUIRED task has no tool approval request")
	require.Len(t, request.Tools, 1, "tool approval request")
	text := "Denied"
	if approved {
		text = "Approved"
	}
	reply := a2atype.NewMessage(a2atype.MessageRoleUser, a2atype.NewTextPart(text))
	reply.TaskID, reply.ContextID = waiting.ID, waiting.ContextID
	decision := kagenta2a.ToolApproval{ID: request.Tools[0].ID, Approved: approved, RejectionReason: rejectionReason}
	require.NoError(t, kagenta2a.AttachHITL(reply, kagenta2a.ToolApprovalResponse{
		Type:      kagenta2a.HITLTypeToolApprovalResponse,
		Approvals: []kagenta2a.ToolApproval{decision},
	}), "attach tool approval response")
	resume, err := pbconv.ToProtoSendMessageRequest(&a2atype.SendMessageRequest{Message: reply})
	require.NoError(t, err, "build resume request")
	resume.Tenant = s.Tenant
	// Lifecycle work can still own the Session when the approval arrives.
	protoResponse, err := SendMessageWithRetry(ctx, s.Client, resume)
	require.NoError(t, err, "resume A2A task after tool approval")
	response, err := pbconv.FromProtoSendMessageResponse(protoResponse)
	require.NoError(t, err, "decode resumed A2A response")
	resumed, ok := response.(*a2atype.Task)
	require.True(t, ok, "resumed A2A response = %T, want Task", response)
	require.Equal(t, waiting.ID, resumed.ID, "resumed task")
	require.Equal(t, waiting.ContextID, resumed.ContextID, "resumed task context")
	return reply, resumed
}

// SendMessageWithRetry follows the gateway's explicit rejection contract. A
// quiescence claim or checkpoint can keep dispatch busy past its wait. Retry the
// same input only when the gateway proves it was never accepted; a generic
// transport error may hide accepted work and must not cause another execution.
func SendMessageWithRetry(ctx context.Context, client a2apb.A2AServiceClient, request *a2apb.SendMessageRequest) (*a2apb.SendMessageResponse, error) {
	var response *a2apb.SendMessageResponse
	// Bound retries without shortening an accepted request's deadline.
	err := wait.PollUntilContextTimeout(ctx, 100*time.Millisecond, 30*time.Second, true, func(context.Context) (bool, error) {
		var err error
		response, err = client.SendMessage(ctx, request)
		if SendNotAccepted(err) {
			return false, nil
		}
		return err == nil, err
	})
	return response, err
}

// SendNotAccepted reports whether the gateway rejected a send before accepting it.
func SendNotAccepted(err error) bool {
	if status.Code(err) == codes.FailedPrecondition {
		for _, detail := range status.Convert(err).Details() {
			if info, ok := detail.(*errdetails.ErrorInfo); ok && info.Domain == a2atype.ProtocolDomain && info.Metadata["reason"] == "KAGENT_SEND_NOT_ACCEPTED" {
				return true
			}
		}
	}
	return false
}

// DeleteIdleSession deletes a Session, retrying while lifecycle work still owns
// it. Completion is public before automatic suspension finishes.
func DeleteIdleSession(ctx context.Context, sessions apiv1.SessionServiceClient, id string) error {
	return wait.PollUntilContextTimeout(ctx, 100*time.Millisecond, time.Minute, true, func(ctx context.Context) (bool, error) {
		_, err := sessions.DeleteSession(ctx, &apiv1.DeleteSessionRequest{SessionId: id})
		switch status.Code(err) {
		case codes.OK, codes.NotFound:
			return true, nil
		case codes.FailedPrecondition:
			return false, nil
		case codes.Unavailable:
			// A controller rollout leaves this connection backing off, and
			// gRPC fails the call with the last dial error until it reconnects.
			return false, nil
		default:
			return false, err
		}
	})
}

// NewMessageRequest builds a user message and its A2A send request.
func NewMessageRequest(t *testing.T, text string) (*a2atype.Message, *a2apb.SendMessageRequest) {
	t.Helper()
	message := a2atype.NewMessage(a2atype.MessageRoleUser, a2atype.NewTextPart(text))
	request, err := pbconv.ToProtoSendMessageRequest(&a2atype.SendMessageRequest{Message: message})
	require.NoError(t, err, "build A2A request")
	return message, request
}

// TaskText joins the text of the Task's status message and artifacts.
func TaskText(task *a2atype.Task) string {
	var parts []string
	if task.Status.Message != nil {
		for _, part := range task.Status.Message.Parts {
			parts = append(parts, part.Text())
		}
	}
	for _, artifact := range task.Artifacts {
		for _, part := range artifact.Parts {
			parts = append(parts, part.Text())
		}
	}
	return strings.Join(parts, "\n")
}
