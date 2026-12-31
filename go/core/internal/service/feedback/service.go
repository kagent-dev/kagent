// Package feedback records readers' ratings of Sessions and their tasks.
package feedback

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"

	"github.com/google/uuid"

	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
	"github.com/kagent-dev/kagent/go/core/internal/database"
	"github.com/kagent-dev/kagent/go/core/internal/service/serviceerrors"
	"github.com/kagent-dev/kagent/go/core/pkg/auth"
)

const (
	defaultPageSize = 50
	maxPageSize     = 100
)

type store interface {
	UpsertSessionFeedback(context.Context, *apiv1.Feedback) (*apiv1.Feedback, error)
	ListSessionFeedback(context.Context, string, string, string, int) ([]*apiv1.Feedback, error)
	DeleteSessionFeedback(context.Context, string, string) error
}

type Service struct {
	store      store
	authorizer auth.Authorizer
}

type CreateRequest struct {
	SessionID string
	TaskID    string
	Rating    apiv1.FeedbackRating
	Comment   string
}

type ListRequest struct {
	SessionID string
	PageSize  int
	PageToken string
}

type ListResult struct {
	Feedback      []*apiv1.Feedback
	NextPageToken string
}

func NewService(store store, authorizer auth.Authorizer) *Service {
	return &Service{store: store, authorizer: authorizer}
}

// Create sets the caller's rating of a Session, or of one task in it. A second
// rating of the same target replaces the first and keeps its ID.
func (s *Service) Create(ctx context.Context, request CreateRequest) (*apiv1.Feedback, error) {
	sessionID, err := validateIdentity(request.SessionID)
	if err != nil {
		return nil, err
	}
	switch request.Rating {
	case apiv1.FeedbackRating_FEEDBACK_RATING_POSITIVE, apiv1.FeedbackRating_FEEDBACK_RATING_NEGATIVE:
	default:
		return nil, serviceerrors.NewInvalidArgument("rating must be positive or negative", nil)
	}
	userID, err := s.authorizeSession(ctx, auth.VerbCreate, auth.Resource{Type: "Feedback"}, sessionID)
	if err != nil {
		return nil, err
	}
	id, err := uuid.NewV7()
	if err != nil {
		return nil, serviceerrors.NewInternal("Failed to generate feedback identifier", err)
	}
	feedback, err := s.store.UpsertSessionFeedback(ctx, &apiv1.Feedback{
		Id: id.String(), SessionId: sessionID, TaskId: request.TaskID,
		Creator: userID, Rating: request.Rating, Comment: request.Comment,
	})
	if errors.Is(err, database.ErrNotFound) {
		return nil, serviceerrors.NewNotFound("Session or task not found", err)
	}
	if err != nil {
		return nil, serviceerrors.NewInternal("Failed to save feedback", err)
	}
	return feedback, nil
}

func (s *Service) List(ctx context.Context, request ListRequest) (ListResult, error) {
	sessionID, err := validateIdentity(request.SessionID)
	if err != nil {
		return ListResult{}, err
	}
	pageSize := request.PageSize
	if pageSize == 0 {
		pageSize = defaultPageSize
	}
	if pageSize < 0 || pageSize > maxPageSize {
		return ListResult{}, serviceerrors.NewInvalidArgument(fmt.Sprintf("page limit must be between 1 and %d", maxPageSize), nil)
	}
	afterID, err := decodePageToken(request.PageToken)
	if err != nil {
		return ListResult{}, serviceerrors.NewInvalidArgument("page token is invalid", err)
	}
	userID, err := s.authorizeSession(ctx, auth.VerbList, auth.Resource{Type: "Feedback"}, sessionID)
	if err != nil {
		return ListResult{}, err
	}
	rows, err := s.store.ListSessionFeedback(ctx, sessionID, userID, afterID, pageSize+1)
	if err != nil {
		return ListResult{}, serviceerrors.NewInternal("Failed to list feedback", err)
	}
	result := ListResult{Feedback: rows[:min(len(rows), pageSize)]}
	if len(rows) > pageSize {
		result.NextPageToken = encodePageToken(rows[pageSize-1].GetId())
	}
	return result, nil
}

// Delete removes one of the caller's own ratings.
func (s *Service) Delete(ctx context.Context, feedbackID string) error {
	feedbackID, err := validateIdentity(feedbackID)
	if err != nil {
		return err
	}
	userID, err := s.authorize(ctx, auth.VerbDelete, auth.Resource{Type: "Feedback", Name: feedbackID})
	if err != nil {
		return err
	}
	err = s.store.DeleteSessionFeedback(ctx, feedbackID, userID)
	if errors.Is(err, database.ErrNotFound) {
		return serviceerrors.NewNotFound("Feedback not found", err)
	}
	if err != nil {
		return serviceerrors.NewInternal("Failed to delete feedback", err)
	}
	return nil
}

// authorizeSession checks the feedback operation and read access to its Session,
// as checkpoints do. The store then limits the operation to the caller's own
// Sessions.
func (s *Service) authorizeSession(ctx context.Context, verb auth.Verb, resource auth.Resource, sessionID string) (string, error) {
	userID, err := s.authorize(ctx, verb, resource)
	if err != nil {
		return "", err
	}
	if _, err := s.authorize(ctx, auth.VerbGet, auth.Resource{Type: "Session", Name: sessionID}); err != nil {
		return "", err
	}
	return userID, nil
}

// authorize returns the caller's identity. A share link grants read access to
// one Session only, so it never grants feedback access, even to list.
func (s *Service) authorize(ctx context.Context, verb auth.Verb, resource auth.Resource) (string, error) {
	session, ok := auth.AuthSessionFrom(ctx)
	if !ok {
		return "", serviceerrors.NewUnauthenticated("Failed to get authenticated principal", nil)
	}
	if _, shared := auth.ShareContextFrom(ctx); shared {
		return "", serviceerrors.NewPermissionDenied("Session shares do not grant feedback access", nil)
	}
	principal := session.Principal()
	if err := s.authorizer.Check(ctx, principal, verb, resource); err != nil {
		return "", serviceerrors.NewPermissionDenied("Not authorized", err)
	}
	return principal.ID, nil
}

func validateIdentity(id string) (string, error) {
	parsed, err := uuid.Parse(id)
	if err != nil {
		return "", serviceerrors.NewInvalidArgument("identifier is invalid", err)
	}
	return parsed.String(), nil
}

func encodePageToken(id string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(id))
}

func decodePageToken(token string) (string, error) {
	if token == "" {
		return "", nil
	}
	value, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		return "", err
	}
	return validateIdentity(string(value))
}
