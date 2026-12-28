package e2e_test

import (
	"context"
	"strings"
	"testing"
	"time"

	a2atype "github.com/a2aproject/a2a-go/v2/a2a"
	a2apb "github.com/a2aproject/a2a-go/v2/a2apb/v1"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
	"github.com/kagent-dev/kagent/go/core/test/e2efixture"
)

func TestSessionSharesAreReadOnly(t *testing.T) {
	t.Parallel()
	forEachHarness(t, func(t *testing.T, harness testHarness) {
		t.Parallel()
		fixture := newInteractionFixture(t, harness, interactionTarget(t), startInteractionMock(t))
		_, _, task := fixture.send(t, "What is 2+2?")
		created, err := fixture.sessions.CreateSessionShare(fixture.ctx, &apiv1.CreateSessionShareRequest{
			SessionId: fixture.sessionID,
		})
		require.NoError(t, err)
		require.NotEmpty(t, created.Token)
		visitor := metadata.NewOutgoingContext(fixture.ctx, metadata.Pairs("x-user-id", "share-reader", "x-share-token", created.Token, a2atype.SvcParamVersion, string(a2atype.Version)))
		read, err := fixture.sessions.GetSession(visitor, &apiv1.GetSessionRequest{SessionId: fixture.sessionID})
		require.NoError(t, err)
		require.Equal(t, fixture.sessionID, read.Session.Id)
		// The link reads a copy of the conversation as it was shared, with task IDs
		// of its own: the live task is not reachable through it.
		listed, err := fixture.client.ListTasks(visitor, &a2apb.ListTasksRequest{Tenant: fixture.tenant, ContextId: fixture.sessionID})
		require.NoError(t, err)
		require.Len(t, listed.GetTasks(), 1)
		_, err = fixture.client.GetTask(visitor, &a2apb.GetTaskRequest{Tenant: fixture.tenant, Id: listed.GetTasks()[0].GetId()})
		require.NoError(t, err)
		_, err = fixture.client.GetTask(visitor, &a2apb.GetTaskRequest{Tenant: fixture.tenant, Id: string(task.ID)})
		require.Equal(t, codes.NotFound, status.Code(err), "%v", err)

		_, request := e2efixture.NewMessageRequest(t, "What is 2+2?")
		request.Tenant = fixture.tenant
		request.Message.ContextId = fixture.sessionID
		for _, mutation := range []struct {
			name string
			call func() error
		}{
			{name: "send", call: func() error {
				_, err := fixture.client.SendMessage(visitor, request)
				return err
			}},
			{name: "stream", call: func() error {
				stream, err := fixture.client.SendStreamingMessage(visitor, request)
				if err != nil {
					return err
				}
				_, err = stream.Recv()
				return err
			}},
			{name: "cancel", call: func() error {
				_, err := fixture.client.CancelTask(visitor, &a2apb.CancelTaskRequest{Tenant: fixture.tenant, Id: string(task.ID)})
				return err
			}},
			{name: "rename", call: func() error {
				_, err := fixture.sessions.UpdateSessionName(visitor, &apiv1.UpdateSessionNameRequest{SessionId: fixture.sessionID, Name: "changed"})
				return err
			}},
		} {
			t.Run(mutation.name, func(t *testing.T) {
				require.Equal(t, codes.PermissionDenied, status.Code(mutation.call()))
			})
		}
		_, err = fixture.sessions.RevokeSessionShare(fixture.ctx, &apiv1.RevokeSessionShareRequest{ShareId: created.Share.Id})
		require.NoError(t, err)
		_, err = fixture.sessions.GetSession(visitor, &apiv1.GetSessionRequest{SessionId: fixture.sessionID})
		require.Equal(t, codes.PermissionDenied, status.Code(err))
	})
}

// TestSessionShareFork walks one share through its life: it shows the
// conversation as it was shared and nothing said since, its owner updates it
// and allows forking, a second user continues from it in their own Session, and
// stopping the share closes the link without disturbing the fork already made.
func TestSessionShareFork(t *testing.T) {
	t.Parallel()
	forEachHarness(t, func(t *testing.T, harness testHarness) {
		t.Parallel()
		const reader = "share-forker"
		fixture := newInteractionFixture(t, harness, interactionTarget(t), startForkMemoryMock(t))
		fixture.send(t, "What is 2+2?")
		// readerContext is the second user, holding token when it is not empty.
		readerContext := func(token string) context.Context {
			pairs := []string{"x-user-id", reader, a2atype.SvcParamVersion, string(a2atype.Version)}
			if token != "" {
				pairs = append(pairs, "x-share-token", token)
			}
			return metadata.NewOutgoingContext(fixture.ctx, metadata.Pairs(pairs...))
		}
		forkRequest := func(token, requestID string) (*apiv1.Session, error) {
			response, err := fixture.checkpoints.ForkSession(readerContext(token), &apiv1.ForkSessionRequest{RequestId: requestID})
			return response.GetSession(), err
		}
		sharedTurns := func(token string) int {
			t.Helper()
			listed, err := fixture.client.ListTasks(readerContext(token), &a2apb.ListTasksRequest{Tenant: fixture.tenant, ContextId: fixture.sessionID})
			require.NoError(t, err)
			return len(listed.GetTasks())
		}

		created, err := fixture.sessions.CreateSessionShare(fixture.ctx, &apiv1.CreateSessionShareRequest{SessionId: fixture.sessionID, AllowFork: true})
		require.NoError(t, err)
		share, token := created.GetShare(), created.GetToken()
		require.Equal(t, token, share.GetToken())
		require.True(t, share.GetAllowFork())
		_, err = fixture.sessions.CreateSessionShare(fixture.ctx, &apiv1.CreateSessionShareRequest{SessionId: fixture.sessionID})
		require.Equal(t, codes.AlreadyExists, status.Code(err), "a Session has one share: %v", err)
		// The state saved for the share is not one of the owner's snapshots.
		checkpoints, err := fixture.checkpoints.ListCheckpoints(fixture.ctx, &apiv1.ListCheckpointsRequest{SessionId: fixture.sessionID})
		require.NoError(t, err)
		require.Empty(t, checkpoints.GetCheckpoints())

		// The conversation moves on; the link does not.
		fixture.send(t, "What is 2+2?")
		require.Equal(t, 1, sharedTurns(token), "a link shows nothing said after it was shared")
		shares, err := fixture.sessions.ListSessionShares(fixture.ctx, &apiv1.ListSessionSharesRequest{SessionId: fixture.sessionID})
		require.NoError(t, err)
		require.Len(t, shares.GetShares(), 1)
		require.True(t, shares.GetShares()[0].GetOutOfDate())
		read, err := fixture.sessions.GetSession(readerContext(token), &apiv1.GetSessionRequest{SessionId: fixture.sessionID})
		require.NoError(t, err)
		require.True(t, read.GetShare().GetAllowFork())

		// The reader forks from the point the link shows, not from where the
		// conversation is now: the model mock refuses a fork that carries more.
		readerRequest := uuid.NewString()
		forked, err := forkRequest(token, readerRequest)
		require.NoError(t, err)
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(metadata.AppendToOutgoingContext(context.Background(), "x-user-id", reader), time.Minute)
			defer cancel()
			if err := e2efixture.DeleteIdleSession(ctx, fixture.sessions, forked.GetId()); err != nil {
				t.Errorf("delete fork Session: %v", err)
			}
		})
		require.NotEqual(t, fixture.sessionID, forked.GetId())
		require.Equal(t, reader, forked.GetCreator())
		require.Equal(t, apiv1.RuntimeState_RUNTIME_STATE_READY, forked.GetState())
		_, err = fixture.sessions.GetSession(fixture.ctx, &apiv1.GetSessionRequest{SessionId: forked.GetId()})
		require.Equal(t, codes.NotFound, status.Code(err), "the fork belongs to the reader, not the owner: %v", err)
		retried, err := forkRequest(token, readerRequest)
		require.NoError(t, err)
		require.Equal(t, forked.GetId(), retried.GetId(), "a repeated request answers with the fork it began")

		// Updating shows the later turn under the same link and keeps it forkable.
		updated, err := fixture.sessions.UpdateSessionShare(fixture.ctx, &apiv1.UpdateSessionShareRequest{ShareId: share.GetId(), Refresh: true})
		require.NoError(t, err)
		require.Equal(t, token, updated.GetShare().GetToken(), "updating keeps the link")
		require.True(t, updated.GetShare().GetAllowFork())
		require.False(t, updated.GetShare().GetOutOfDate())
		require.Equal(t, 2, sharedTurns(token))

		// Forbidding forks leaves the link readable.
		updated, err = fixture.sessions.UpdateSessionShare(fixture.ctx, &apiv1.UpdateSessionShareRequest{ShareId: share.GetId(), AllowFork: new(false)})
		require.NoError(t, err)
		require.False(t, updated.GetShare().GetAllowFork())
		require.Equal(t, 2, sharedTurns(token))
		_, err = forkRequest(token, uuid.NewString())
		require.Equal(t, codes.PermissionDenied, status.Code(err), "a read-only link must not fork: %v", err)

		_, err = fixture.sessions.RevokeSessionShare(fixture.ctx, &apiv1.RevokeSessionShareRequest{ShareId: share.GetId()})
		require.NoError(t, err)
		_, err = fixture.sessions.GetSession(readerContext(token), &apiv1.GetSessionRequest{SessionId: fixture.sessionID})
		require.Equal(t, codes.PermissionDenied, status.Code(err), "a stopped link opens nothing: %v", err)

		// The reader continues without the link, from the state the share saved.
		continued := &interactionFixture{ctx: readerContext(""), client: fixture.client, tenant: fixture.tenant, sessionID: forked.GetId(), contextID: forked.GetId()}
		_, _, answer := continued.send(t, "What was the answer before the checkpoint?")
		require.Equal(t, a2atype.TaskStateCompleted, answer.Status.State)
		require.True(t, strings.Contains(e2efixture.TaskText(answer), "The answer is 4."), "fork answer = %q", e2efixture.TaskText(answer))
	})
}
