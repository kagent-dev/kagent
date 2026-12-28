package grpcserver

import (
	"context"

	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
	sessionsvc "github.com/kagent-dev/kagent/go/core/internal/service/session"
)

type sessionServer struct {
	apiv1.UnimplementedSessionServiceServer
	service *sessionsvc.Service
}

func (s *sessionServer) CreateSession(ctx context.Context, request *apiv1.CreateSessionRequest) (*apiv1.CreateSessionResponse, error) {
	session, err := s.service.Create(ctx, request.GetAgent(), request.GetRequestId(), request.GetName())
	if err != nil {
		return nil, err
	}
	return &apiv1.CreateSessionResponse{Session: session}, nil
}

func (s *sessionServer) GetSession(ctx context.Context, request *apiv1.GetSessionRequest) (*apiv1.GetSessionResponse, error) {
	get := s.service.Get
	if request.GetRequestRecap() {
		get = s.service.GetRequestingRecap
	}
	session, err := get(ctx, request.GetSessionId())
	if err != nil {
		return nil, err
	}
	return &apiv1.GetSessionResponse{Session: session, Share: sessionsvc.ShareGrant(ctx)}, nil
}

func (s *sessionServer) ListSessions(ctx context.Context, request *apiv1.ListSessionsRequest) (*apiv1.ListSessionsResponse, error) {
	result, err := s.service.List(ctx, sessionsvc.ListRequest{
		AllCreators: request.GetAllCreators(),
		Agent:       request.GetAgent(),
		PageSize:    int(request.GetPage().GetLimit()), PageToken: request.GetPage().GetPageToken(),
	})
	if err != nil {
		return nil, err
	}
	return &apiv1.ListSessionsResponse{
		Sessions: result.Sessions,
		Page:     &apiv1.PageResponse{NextPageToken: result.NextPageToken},
	}, nil
}

func (s *sessionServer) UpdateSessionName(ctx context.Context, request *apiv1.UpdateSessionNameRequest) (*apiv1.UpdateSessionNameResponse, error) {
	session, err := s.service.Rename(ctx, request.GetSessionId(), request.GetName())
	if err != nil {
		return nil, err
	}
	return &apiv1.UpdateSessionNameResponse{Session: session}, nil
}

func (s *sessionServer) UpgradeSession(ctx context.Context, request *apiv1.UpgradeSessionRequest) (*apiv1.UpgradeSessionResponse, error) {
	session, err := s.service.Upgrade(ctx, request.GetSessionId())
	if err != nil {
		return nil, err
	}
	return &apiv1.UpgradeSessionResponse{Session: session}, nil
}

func (s *sessionServer) RevertSession(ctx context.Context, request *apiv1.RevertSessionRequest) (*apiv1.RevertSessionResponse, error) {
	session, err := s.service.Revert(ctx, request.GetSessionId())
	if err != nil {
		return nil, err
	}
	return &apiv1.RevertSessionResponse{Session: session}, nil
}

func (s *sessionServer) DeleteSession(ctx context.Context, request *apiv1.DeleteSessionRequest) (*apiv1.DeleteSessionResponse, error) {
	session, err := s.service.Delete(ctx, request.GetSessionId(), request.GetForce())
	if err != nil {
		return nil, err
	}
	return &apiv1.DeleteSessionResponse{Session: session}, nil
}

func (s *sessionServer) CreateSessionShare(ctx context.Context, request *apiv1.CreateSessionShareRequest) (*apiv1.CreateSessionShareResponse, error) {
	share, err := s.service.CreateShare(ctx, request.GetSessionId(), request.GetTtl().AsDuration(), request.GetAllowFork())
	if err != nil {
		return nil, err
	}
	return &apiv1.CreateSessionShareResponse{Share: share, Token: share.GetToken()}, nil
}

func (s *sessionServer) UpdateSessionShare(ctx context.Context, request *apiv1.UpdateSessionShareRequest) (*apiv1.UpdateSessionShareResponse, error) {
	share, err := s.service.UpdateShare(ctx, request.GetShareId(), request.GetRefresh(), request.AllowFork)
	if err != nil {
		return nil, err
	}
	return &apiv1.UpdateSessionShareResponse{Share: share}, nil
}

func (s *sessionServer) ListSessionShares(ctx context.Context, request *apiv1.ListSessionSharesRequest) (*apiv1.ListSessionSharesResponse, error) {
	shares, err := s.service.ListShares(ctx, request.GetSessionId())
	if err != nil {
		return nil, err
	}
	return &apiv1.ListSessionSharesResponse{Shares: shares, Page: &apiv1.PageResponse{}}, nil
}

func (s *sessionServer) RevokeSessionShare(ctx context.Context, request *apiv1.RevokeSessionShareRequest) (*apiv1.RevokeSessionShareResponse, error) {
	if err := s.service.RevokeShare(ctx, request.GetShareId()); err != nil {
		return nil, err
	}
	return &apiv1.RevokeSessionShareResponse{}, nil
}
