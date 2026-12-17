package a2agateway

import (
	"context"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	a2atype "github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2aclient"
	a2apb "github.com/a2aproject/a2a-go/v2/a2apb/v1"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
	configv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/config/v1"
	"github.com/kagent-dev/kagent/go/core/internal/substrate"
	"github.com/kagent-dev/kagent/go/core/pkg/auth"
)

type runtimeTestAuth struct {
	auth.AuthProvider
	methods               []string
	destinationSessionIDs []string
}

func (a *runtimeTestAuth) UpstreamAuth(req *http.Request, _ auth.Session, destinationSessionID string) error {
	method, _ := auth.UpstreamMethodFrom(req.Context())
	a.methods = append(a.methods, method)
	a.destinationSessionIDs = append(a.destinationSessionIDs, destinationSessionID)
	req.Header.Set("Authorization", "Bearer runtime-test")
	req.Header.Set("ate-target-actor", "wrong/actor")
	req.Header.Set("X-User-Id", "unexpected")
	return nil
}

func TestRuntimeControlPlaneCallUsesActorJWTPlaceholder(t *testing.T) {
	t.Run("Given a control-plane call with a destination Actor, when the runtime interceptor runs, assert that it sends the egress placeholder without user identity", func(t *testing.T) {
		ctx := auth.AuthSessionTo(t.Context(), auth.ControlPlaneSession{})
		request := &a2aclient.Request{
			BaseURL:       "runtime.test",
			Method:        "SendMessage",
			ServiceParams: a2aclient.ServiceParams{"authorization": {"Bearer forged"}, "x-user-id": {"forged"}},
		}
		interceptor := &upstreamAuthInterceptor{
			authenticator: &runtimeTestAuth{},
			session:       &apiv1.Session{Id: "session", Creator: "owner", A2AAuthority: substrate.ActorHost("team", substrate.ActorName("session"), "")},
			targetActor:   "team/session-session",
		}
		_, _, err := interceptor.Before(ctx, request)
		require.NoError(t, err)
		require.Equal(t, []string{runtimeActorJWTPlaceholder}, request.ServiceParams["authorization"])
		require.NotContains(t, request.ServiceParams, "x-user-id")
	})
}

func TestRuntimeHumanCallUsesAuthenticatedIdentity(t *testing.T) {
	t.Run("Given a human caller and a destination session, when the runtime interceptor runs, assert that identity comes from authentication", func(t *testing.T) {
		ctx := auth.AuthSessionTo(t.Context(), auth.NewCredentialSession(auth.Principal{ID: "human"}, nil))
		request := &a2aclient.Request{
			BaseURL:       "runtime.test",
			Method:        "SendMessage",
			ServiceParams: a2aclient.ServiceParams{},
		}
		interceptor := &upstreamAuthInterceptor{
			authenticator: &runtimeTestAuth{},
			session:       &apiv1.Session{Id: "session", Creator: "destination-owner"},
		}
		_, _, err := interceptor.Before(ctx, request)
		require.NoError(t, err)
		var userIDs []string
		for key, values := range request.ServiceParams {
			if strings.EqualFold(key, "x-user-id") {
				userIDs = append(userIDs, values...)
			}
		}
		require.Equal(t, []string{"unexpected"}, userIDs)
	})
}

func TestRuntimeDialerRoutesUnaryAndStreamingCalls(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	received := make(chan metadata.MD, 5)
	observe := func(ctx context.Context) error {
		md, _ := metadata.FromIncomingContext(ctx)
		received <- md
		return status.Error(codes.Unimplemented, "routing observed")
	}
	server := grpc.NewServer(
		grpc.UnaryInterceptor(func(ctx context.Context, _ any, _ *grpc.UnaryServerInfo, _ grpc.UnaryHandler) (any, error) {
			return nil, observe(ctx)
		}),
		grpc.StreamInterceptor(func(_ any, stream grpc.ServerStream, _ *grpc.StreamServerInfo, _ grpc.StreamHandler) error {
			return observe(stream.Context())
		}),
	)
	a2apb.RegisterA2AServiceServer(server, &a2apb.UnimplementedA2AServiceServer{})
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
	authenticator := &runtimeTestAuth{}
	dialer, err := NewRuntimeDialer(&configv1.SubstrateConfig{RouterUrl: new("http://" + listener.Addr().String())}, authenticator)
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	ctx = auth.AuthSessionTo(ctx, auth.ControlPlaneSession{})
	ctx = a2aclient.AttachServiceParams(ctx, a2aclient.ServiceParams{"x-user-id": {"forged"}})
	client, err := dialer.Dial(ctx, &apiv1.Session{
		Id: "session", Creator: "scheduled-owner", A2AAuthority: substrate.ActorHost("team", "session-session", ""),
	})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, client.Destroy()) })

	send := &a2atype.SendMessageRequest{Message: a2atype.NewMessage(a2atype.MessageRoleUser, a2atype.NewTextPart("hello"))}
	subscribe := &a2atype.SubscribeToTaskRequest{ID: "task"}
	get := &a2atype.GetTaskRequest{ID: "task"}
	cancelTask := &a2atype.CancelTaskRequest{ID: "task"}
	_, err = client.SendMessage(ctx, send)
	require.Error(t, err)
	for _, err := range client.SendStreamingMessage(ctx, send) {
		require.Error(t, err)
	}
	for _, err := range client.SubscribeToTask(ctx, subscribe) {
		require.Error(t, err)
	}
	_, err = client.GetTask(ctx, get)
	require.Error(t, err)
	_, err = client.CancelTask(ctx, cancelTask)
	require.Error(t, err)
	require.Equal(t, []string{"SendMessage", "SendStreamingMessage", "SubscribeToTask", "GetTask", "CancelTask"}, authenticator.methods)
	require.Equal(t, []string{"session", "session", "session", "session", "session"}, authenticator.destinationSessionIDs)
	for range 5 {
		select {
		case md := <-received:
			require.Equal(t, []string{"team/session-session"}, md.Get("ate-target-actor"))
			require.Equal(t, []string{runtimeActorJWTPlaceholder}, md.Get("authorization"))
			require.Empty(t, md.Get("x-user-id"))
			require.Equal(t, []string{listener.Addr().String()}, md.Get(":authority"))
		case <-ctx.Done():
			t.Fatal("runtime did not receive every call")
		}
	}
}
