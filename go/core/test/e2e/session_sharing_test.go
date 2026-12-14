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
		_, err = fixture.client.GetTask(visitor, &a2apb.GetTaskRequest{Tenant: fixture.tenant, Id: string(task.ID)})
		require.NoError(t, err)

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

// TestSessionShareFork walks one checkpoint through the life of a share that
// lets its reader fork: a second user forks through the link and continues in
// their own Session, and revoking the link or deleting the checkpoint stops
// further forks without disturbing the one already made.
func TestSessionShareFork(t *testing.T) {
	t.Parallel()
	forEachHarness(t, func(t *testing.T, harness testHarness) {
		t.Parallel()
		const reader = "share-forker"
		fixture := newInteractionFixture(t, harness, interactionTarget(t), startForkMemoryMock(t))
		_, _, task := fixture.send(t, "What is 2+2?")
		checkpoint := createCheckpoint(t, fixture.ctx, fixture.checkpoints, &apiv1.CreateCheckpointRequest{
			SessionId: fixture.sessionID, RequestId: uuid.NewString(), ExpectedHeadTaskId: string(task.ID),
		}).GetCheckpoint()
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(metadata.AppendToOutgoingContext(context.Background(), "x-user-id", "e2e"), 2*time.Minute)
			defer cancel()
			_, err := fixture.checkpoints.DeleteCheckpoint(ctx, &apiv1.DeleteCheckpointRequest{CheckpointId: checkpoint.GetId()})
			if err != nil && status.Code(err) != codes.NotFound {
				t.Errorf("delete checkpoint: %v", err)
			}
		})
		// readerContext is the second user, holding token when it is not empty.
		readerContext := func(token string) context.Context {
			pairs := []string{"x-user-id", reader, a2atype.SvcParamVersion, string(a2atype.Version)}
			if token != "" {
				pairs = append(pairs, "x-share-token", token)
			}
			return metadata.NewOutgoingContext(fixture.ctx, metadata.Pairs(pairs...))
		}
		share := func(forkCheckpointID string) *apiv1.CreateSessionShareResponse {
			t.Helper()
			created, err := fixture.sessions.CreateSessionShare(fixture.ctx, &apiv1.CreateSessionShareRequest{
				SessionId: fixture.sessionID, ForkCheckpointId: forkCheckpointID,
			})
			require.NoError(t, err)
			require.Equal(t, forkCheckpointID, created.GetShare().GetForkCheckpointId())
			return created
		}
		forkRequest := func(token, requestID string) (*apiv1.Session, error) {
			response, err := fixture.checkpoints.ForkSession(readerContext(token), &apiv1.ForkSessionRequest{
				CheckpointId: checkpoint.GetId(), RequestId: requestID,
			})
			return response.GetSession(), err
		}
		fork := func(token string) (*apiv1.Session, error) { return forkRequest(token, uuid.NewString()) }
		readOnly, forkable, revoked := share(""), share(checkpoint.GetId()), share(checkpoint.GetId())

		_, err := fork(readOnly.GetToken())
		require.Equal(t, codes.PermissionDenied, status.Code(err), "a read-only link must not fork: %v", err)
		_, err = fork("")
		require.Equal(t, codes.NotFound, status.Code(err), "another user's checkpoint is not found without a link: %v", err)
		_, err = fixture.sessions.RevokeSessionShare(fixture.ctx, &apiv1.RevokeSessionShareRequest{ShareId: revoked.GetShare().GetId()})
		require.NoError(t, err)
		_, err = fork(revoked.GetToken())
		require.Equal(t, codes.PermissionDenied, status.Code(err), "a revoked link must not fork: %v", err)

		read, err := fixture.sessions.GetSession(readerContext(forkable.GetToken()), &apiv1.GetSessionRequest{SessionId: fixture.sessionID})
		require.NoError(t, err)
		require.Equal(t, checkpoint.GetId(), read.GetSession().GetShare().GetForkCheckpointId())
		require.Equal(t, string(task.ID), read.GetSession().GetShare().GetForkHeadTaskId())
		readerRequest := uuid.NewString()
		forked, err := forkRequest(forkable.GetToken(), readerRequest)
		require.NoError(t, err)
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(metadata.AppendToOutgoingContext(context.Background(), "x-user-id", reader), time.Minute)
			defer cancel()
			if err := deleteIdleSession(ctx, fixture.sessions, forked.GetId()); err != nil {
				t.Errorf("delete fork Session: %v", err)
			}
		})
		require.NotEqual(t, fixture.sessionID, forked.GetId())
		require.Equal(t, reader, forked.GetCreator())
		require.Equal(t, apiv1.RuntimeState_RUNTIME_STATE_READY, forked.GetState())
		_, err = fixture.sessions.GetSession(fixture.ctx, &apiv1.GetSessionRequest{SessionId: forked.GetId()})
		require.Equal(t, codes.NotFound, status.Code(err), "the fork belongs to the reader, not the owner: %v", err)

		// The fork still starts from the checkpoint, so deleting it only hides it.
		_, err = fixture.checkpoints.DeleteCheckpoint(fixture.ctx, &apiv1.DeleteCheckpointRequest{CheckpointId: checkpoint.GetId()})
		require.NoError(t, err)
		_, err = fixture.checkpoints.GetCheckpoint(fixture.ctx, &apiv1.GetCheckpointRequest{CheckpointId: checkpoint.GetId()})
		require.Equal(t, codes.NotFound, status.Code(err))
		read, err = fixture.sessions.GetSession(readerContext(forkable.GetToken()), &apiv1.GetSessionRequest{SessionId: fixture.sessionID})
		require.NoError(t, err, "the link still reads the conversation")
		require.Empty(t, read.GetSession().GetShare().GetForkCheckpointId())
		_, err = fork(forkable.GetToken())
		require.Equal(t, codes.PermissionDenied, status.Code(err), "a link to a deleted checkpoint must not fork: %v", err)

		// A retry of the reader's own request answers with their fork, whatever has
		// become of the link since: read-only now, revoked, or not sent at all.
		for name, token := range map[string]string{
			"a link that no longer forks": forkable.GetToken(), "a revoked link": revoked.GetToken(), "no link": "",
		} {
			retried, err := forkRequest(token, readerRequest)
			require.NoError(t, err, "retry with %s", name)
			require.Equal(t, forked.GetId(), retried.GetId(), "retry with %s", name)
		}

		// The reader continues without the link, from the state the checkpoint saved.
		continued := &interactionFixture{ctx: readerContext(""), client: fixture.client, tenant: fixture.tenant, sessionID: forked.GetId(), contextID: forked.GetId()}
		_, _, answer := continued.send(t, "What was the answer before the checkpoint?")
		require.Equal(t, a2atype.TaskStateCompleted, answer.Status.State)
		require.True(t, strings.Contains(taskText(answer), "The answer is 4."), "fork answer = %q", taskText(answer))
	})
}
