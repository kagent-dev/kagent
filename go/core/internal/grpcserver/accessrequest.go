package grpcserver

import (
	"context"

	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
	"github.com/kagent-dev/kagent/go/core/internal/service/accessrequest"
)

type accessRequestServer struct {
	apiv1.UnimplementedAccessRequestServiceServer
	service *accessrequest.Service
}

var _ apiv1.AccessRequestServiceServer = (*accessRequestServer)(nil)

func (s *accessRequestServer) GetAccessRequest(ctx context.Context, request *apiv1.GetAccessRequestRequest) (*apiv1.GetAccessRequestResponse, error) {
	return s.service.Get(ctx, request.GetAccessRequestId())
}

func (s *accessRequestServer) GrantForSession(ctx context.Context, request *apiv1.GrantForSessionRequest) (*apiv1.GrantForSessionResponse, error) {
	if err := s.service.GrantForSession(ctx, request.GetAccessRequestId(), request.GetSessionId()); err != nil {
		return nil, err
	}
	return &apiv1.GrantForSessionResponse{}, nil
}

func (s *accessRequestServer) ListSessionGrants(ctx context.Context, request *apiv1.ListSessionGrantsRequest) (*apiv1.ListSessionGrantsResponse, error) {
	return s.service.ListSessionGrants(ctx, request.GetSessionId())
}

func (s *accessRequestServer) RevokeSessionGrant(ctx context.Context, request *apiv1.RevokeSessionGrantRequest) (*apiv1.RevokeSessionGrantResponse, error) {
	if err := s.service.RevokeSessionGrant(ctx, request.GetSessionId(), request.GetKey()); err != nil {
		return nil, err
	}
	return &apiv1.RevokeSessionGrantResponse{}, nil
}
