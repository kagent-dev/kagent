package accessrequest

import (
	"context"
	"errors"
	"slices"

	"k8s.io/apimachinery/pkg/types"

	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
	"github.com/kagent-dev/kagent/go/core/internal/database"
	"github.com/kagent-dev/kagent/go/core/internal/service/serviceerrors"
	"github.com/kagent-dev/kagent/go/core/pkg/auth"
)

// Get returns an access request with only the caller's reports, so agent-written text stays
// with its session creator. Only a caller with a report sees it.
func (s *Service) Get(ctx context.Context, id string) (*apiv1.GetAccessRequestResponse, error) {
	viewer, err := reviewer(ctx)
	if err != nil {
		return nil, err
	}
	request, reports, err := s.visible(ctx, id, viewer)
	if err != nil {
		return nil, err
	}
	sessions, err := s.sessionEgress.Access(ctx, request.Key, sessionsOf(reports), s.mayGrant(ctx, *request))
	if err != nil {
		return nil, serviceerrors.NewInternal("Failed to get session access", err)
	}
	response := &apiv1.GetAccessRequestResponse{AccessRequest: &apiv1.AccessRequest{
		Id: request.ID, Key: request.Key,
	}}
	response.AgentPolicyYaml = agentPolicy(*request)
	response.Warning = accessWarning(request.Key)
	for _, r := range reports {
		response.Reports = append(response.Reports, &apiv1.BlockerReport{
			Id: r.ID, SessionId: r.SessionID, Target: r.Target, Reason: r.Reason, SessionAccess: sessions[r.SessionID],
		})
	}
	return response, nil
}

// GrantForSession allows the request's key in a session with a report from the caller.
// Needs update on the Agent.
func (s *Service) GrantForSession(ctx context.Context, id, sessionID string) error {
	viewer, err := reviewer(ctx)
	if err != nil {
		return err
	}
	request, _, err := s.visible(ctx, id, viewer)
	if err != nil {
		return err
	}
	reported, err := s.store.HasBlockerReport(ctx, id, sessionID, viewer)
	if err != nil {
		return serviceerrors.NewInternal("Failed to check the session's reports", err)
	}
	if !reported {
		return serviceerrors.NewFailedPrecondition("Session "+sessionID+" has no report of yours on this access request", nil)
	}
	if !s.mayGrant(ctx, *request) {
		return serviceerrors.NewPermissionDenied("Only a user who can update Agent "+agentOf(*request).String()+" may grant its access requests", nil)
	}
	states, err := s.sessionEgress.Access(ctx, request.Key, []string{sessionID}, true)
	if err != nil {
		return serviceerrors.NewInternal("Failed to get session access", err)
	}
	switch state := states[sessionID]; {
	case state == nil:
		return serviceerrors.NewFailedPrecondition("Session "+sessionID+" no longer exists", nil)
	case state.DroppedReason != "":
		return serviceerrors.NewFailedPrecondition(state.DroppedReason, nil)
	case !state.CanGrant && state.Unblocked:
		return serviceerrors.NewFailedPrecondition("Session "+sessionID+" already allows "+request.Key, nil)
	case !state.CanGrant:
		return serviceerrors.NewFailedPrecondition(request.Key+" cannot be allowed", nil)
	}
	return s.sessionEgress.Grant(ctx, sessionID, request.Key)
}

// ListSessionGrants returns the grants of a session that the caller created.
func (s *Service) ListSessionGrants(ctx context.Context, sessionID string) (*apiv1.ListSessionGrantsResponse, error) {
	if err := s.requireCreator(ctx, sessionID); err != nil {
		return nil, err
	}
	grants, err := s.sessionEgress.Grants(ctx, sessionID)
	if err != nil {
		return nil, serviceerrors.NewInternal("Failed to list session grants", err)
	}
	return &apiv1.ListSessionGrantsResponse{Grants: grants}, nil
}

// RevokeSessionGrant removes a grant from a session that the caller created. Narrowing
// access is always safe, so it needs no right on the Agent.
func (s *Service) RevokeSessionGrant(ctx context.Context, sessionID, key string) error {
	if err := s.requireCreator(ctx, sessionID); err != nil {
		return err
	}
	return s.sessionEgress.Revoke(ctx, sessionID, key)
}

// visible returns the access request and the viewer's reports. A viewer without a
// report gets not found, so ids do not leak.
func (s *Service) visible(ctx context.Context, id, viewer string) (*database.AccessRequest, []database.StoredBlockerReport, error) {
	request, reports, err := s.store.GetAccessRequest(ctx, id, viewer)
	switch {
	case errors.Is(err, database.ErrNotFound), err == nil && len(reports) == 0:
		return nil, nil, serviceerrors.NewNotFound("Access request not found", err)
	case err != nil:
		return nil, nil, serviceerrors.NewInternal("Failed to get the access request", err)
	}
	return request, reports, nil
}

// requireCreator refuses callers who did not create the live session with not found.
func (s *Service) requireCreator(ctx context.Context, sessionID string) error {
	caller, err := reviewer(ctx)
	if err != nil {
		return err
	}
	_, err = s.store.GetSession(ctx, sessionID, caller)
	switch {
	case errors.Is(err, database.ErrNotFound):
		return serviceerrors.NewNotFound("Session not found", err)
	case err != nil:
		return serviceerrors.NewInternal("Failed to get the session", err)
	}
	return nil
}

func (s *Service) mayGrant(ctx context.Context, request database.AccessRequest) bool {
	return s.agents.Authorize(ctx, auth.VerbUpdate, agentOf(request)) == nil
}

// sessionsOf returns the distinct sessions of reports, in report order.
func sessionsOf(reports []database.StoredBlockerReport) []string {
	var sessions []string
	for _, r := range reports {
		if !slices.Contains(sessions, r.SessionID) {
			sessions = append(sessions, r.SessionID)
		}
	}
	return sessions
}

// reviewer returns the calling user. Actors and share holders act as another user,
// so they are refused: they would see that user's report text and grants.
func reviewer(ctx context.Context) (string, error) {
	session, ok := auth.AuthSessionFrom(ctx)
	if !ok || session.Principal().ID == "" {
		return "", serviceerrors.NewUnauthenticated("Authentication is required", nil)
	}
	if session.Principal().RuntimeBinding != nil {
		return "", serviceerrors.NewPermissionDenied("Agents cannot use access requests or session grants", nil)
	}
	if _, shared := auth.ShareContextFrom(ctx); shared {
		return "", serviceerrors.NewPermissionDenied("Session shares do not grant access to access requests or session grants", nil)
	}
	return session.Principal().ID, nil
}

func agentOf(request database.AccessRequest) types.NamespacedName {
	return types.NamespacedName{Namespace: request.AgentNamespace, Name: request.AgentName}
}
