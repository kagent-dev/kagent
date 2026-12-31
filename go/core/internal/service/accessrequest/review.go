package accessrequest

import (
	"context"
	"errors"

	"k8s.io/apimachinery/pkg/types"

	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
	"github.com/kagent-dev/kagent/go/core/internal/database"
	"github.com/kagent-dev/kagent/go/core/internal/service/serviceerrors"
	"github.com/kagent-dev/kagent/go/core/pkg/auth"
)

// SessionEgressGrantResource is the authorizer resource type for session grants, named by the key.
// Create in the Agent's namespace lets a user allow a key in their own session without the right to change the Agent.
const SessionEgressGrantResource = "SessionEgressGrant"

// Get returns an access request of a session the caller created. Its agent-written text
// stays with that session creator.
func (s *Service) Get(ctx context.Context, id string) (*apiv1.GetAccessRequestResponse, error) {
	request, err := s.visible(ctx, id)
	if err != nil {
		return nil, err
	}
	access, err := s.sessionEgress.Access(ctx, request.Key, request.SessionID, s.mayGrant(ctx, *request))
	if err != nil {
		return nil, serviceerrors.NewInternal("Failed to get session access", err)
	}
	return &apiv1.GetAccessRequestResponse{
		AccessRequest: &apiv1.AccessRequest{
			Id: request.ID, Key: request.Key, SessionId: request.SessionID,
			Target: request.Target, Reason: request.Reason, SessionAccess: access,
		},
		AgentPolicyYaml: agentPolicy(*request),
		Warning:         accessWarning(request.Key),
	}, nil
}

// GrantForSession allows the request's key in its session. Needs the session's creator and
// create on SessionEgressGrantResource in the Agent's namespace.
func (s *Service) GrantForSession(ctx context.Context, id string) error {
	request, err := s.visible(ctx, id)
	if err != nil {
		return err
	}
	if !s.mayGrant(ctx, *request) {
		return serviceerrors.NewPermissionDenied("You may not grant access to sessions of Agent "+agentOf(*request).String(), nil)
	}
	state, err := s.sessionEgress.Access(ctx, request.Key, request.SessionID, true)
	switch {
	case err != nil:
		return serviceerrors.NewInternal("Failed to get session access", err)
	case state == nil:
		return serviceerrors.NewFailedPrecondition("Session "+request.SessionID+" no longer exists", nil)
	case state.DroppedReason != "":
		return serviceerrors.NewFailedPrecondition(state.DroppedReason, nil)
	case !state.CanGrant && state.Unblocked:
		return serviceerrors.NewFailedPrecondition("Session "+request.SessionID+" already allows "+request.Key, nil)
	case !state.CanGrant:
		return serviceerrors.NewFailedPrecondition(request.Key+" cannot be allowed", nil)
	}
	return s.sessionEgress.Grant(ctx, request.SessionID, request.Key)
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
// access is always safe, so it needs no other right.
func (s *Service) RevokeSessionGrant(ctx context.Context, sessionID, key string) error {
	if err := s.requireCreator(ctx, sessionID); err != nil {
		return err
	}
	return s.sessionEgress.Revoke(ctx, sessionID, key)
}

// visible returns an access request of a live session the caller created. Any other caller
// gets not found, so ids do not leak.
func (s *Service) visible(ctx context.Context, id string) (*database.StoredAccessRequest, error) {
	caller, err := reviewer(ctx)
	if err != nil {
		return nil, err
	}
	request, err := s.store.GetAccessRequest(ctx, id, caller)
	switch {
	case errors.Is(err, database.ErrNotFound):
		return nil, serviceerrors.NewNotFound("Access request not found", err)
	case err != nil:
		return nil, serviceerrors.NewInternal("Failed to get the access request", err)
	}
	return request, nil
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

func (s *Service) mayGrant(ctx context.Context, request database.StoredAccessRequest) bool {
	session, ok := auth.AuthSessionFrom(ctx)
	if !ok {
		return false
	}
	resource := auth.Resource{Type: SessionEgressGrantResource, Namespace: request.AgentNamespace, Name: request.Key}
	return s.authorizer.Check(ctx, session.Principal(), auth.VerbCreate, resource) == nil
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

func agentOf(request database.StoredAccessRequest) types.NamespacedName {
	return types.NamespacedName{Namespace: request.AgentNamespace, Name: request.AgentName}
}
