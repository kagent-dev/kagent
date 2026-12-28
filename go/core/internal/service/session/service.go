package session

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
	utilvalidation "k8s.io/apimachinery/pkg/util/validation"

	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
	"github.com/kagent-dev/kagent/go/core/internal/database"
	"github.com/kagent-dev/kagent/go/core/internal/service/serviceerrors"
	"github.com/kagent-dev/kagent/go/core/pkg/auth"
	"github.com/kagent-dev/kagent/go/pkg/logging"
)

const (
	defaultPageSize = 50
	maxPageSize     = 100
)

type store interface {
	CreateSession(context.Context, *apiv1.Session, string) (*apiv1.Session, bool, error)
	GetSession(context.Context, string, string) (*apiv1.Session, error)
	GetSessionByID(context.Context, string) (*apiv1.Session, error)
	ListSessions(context.Context, database.SessionQuery) ([]*apiv1.Session, error)
	UpdateSessionName(context.Context, string, string, string) (*apiv1.Session, error)
	CreateSessionShare(context.Context, *apiv1.SessionShare, string, []byte, string, string) (*apiv1.SessionShare, error)
	GetSessionShare(context.Context, string, string) (*apiv1.SessionShare, error)
	UpdateSessionShare(context.Context, string, string, database.SessionShareChange) (*apiv1.SessionShare, error)
	ListSessionShares(context.Context, string, string) ([]*apiv1.SessionShare, error)
	DeleteSessionShare(context.Context, string, string) error
	SessionShareHead(context.Context, string, string) (string, error)
}

// shareSnapshots saves the Session state that a share's readers fork from.
// A saved one is never among the owner's checkpoints; the store removes it
// with its share.
type shareSnapshots interface {
	CreateForShare(ctx context.Context, sessionID, requestID, expectedHeadTaskID string) (*apiv1.Checkpoint, error)
	Delete(ctx context.Context, checkpointID string) error
}

type recapRequester interface {
	RequestSessionRecap(context.Context, string) (bool, error)
}

type sessionWorkflow interface {
	Create(context.Context, *apiv1.Session) (*apiv1.Session, error)
	Revert(context.Context, *apiv1.Session) (*apiv1.Session, error)
	Upgrade(context.Context, *apiv1.Session) (*apiv1.Session, error)
	Delete(context.Context, *apiv1.Session, bool) (*apiv1.Session, error)
	QueueResumeRecovery(context.Context, string)
}

type ListRequest struct {
	AllCreators bool
	// Agent narrows the page to one Agent's conversations.
	Agent     *apiv1.ResourceReference
	PageSize  int
	PageToken string
}

type ListResult struct {
	Sessions      []*apiv1.Session
	NextPageToken string
}

const (
	messageShareOutOfDate = "Update the shared conversation before allowing people to continue it"
	// shareSnapshotRequestPrefix marks the checkpoint requests made for shares.
	shareSnapshotRequestPrefix = "share-"
	// defaultShareSnapshotWait bounds the wait for the runtime to suspend after
	// its last turn, which a snapshot needs.
	defaultShareSnapshotWait = 30 * time.Second
	shareSnapshotPoll        = 250 * time.Millisecond
)

type Service struct {
	store             store
	authorizer        auth.Authorizer
	workflow          sessionWorkflow
	snapshots         shareSnapshots
	shareMaxTTL       time.Duration
	shareSnapshotWait time.Duration
	// recaps is set when session summaries are on.
	recaps      recapRequester
	summaryWake chan<- struct{}
}

type Option func(*Service)

// WithShareMaxTTL caps how long a share's token grants access. A share created
// without a ttl receives the cap; zero leaves shares unbounded.
func WithShareMaxTTL(maxTTL time.Duration) Option {
	return func(service *Service) {
		service.shareMaxTTL = maxTTL
	}
}

// WithSessionSummaries lets a read queue a recap, waking the summary worker.
func WithSessionSummaries(recaps recapRequester, wake chan<- struct{}) Option {
	return func(service *Service) {
		service.recaps, service.summaryWake = recaps, wake
	}
}

// WithShareSnapshots lets a share allow its readers to continue the
// conversation, from state that snapshots saves.
func WithShareSnapshots(snapshots shareSnapshots) Option {
	return func(service *Service) {
		service.snapshots = snapshots
	}
}

func NewService(store store, authorizer auth.Authorizer, workflow sessionWorkflow, options ...Option) *Service {
	service := &Service{store: store, authorizer: authorizer, workflow: workflow, shareSnapshotWait: defaultShareSnapshotWait}
	for _, option := range options {
		option(service)
	}
	return service
}

// Create reserves and converges a new conversation. name is optional; an empty
// name leaves the conversation identified by its id, which is how every session
// created before names existed behaves.
func (s *Service) Create(ctx context.Context, agent *apiv1.ResourceReference, requestID, name string) (*apiv1.Session, error) {
	if err := validateCreate(agent, requestID); err != nil {
		return nil, err
	}
	creator, err := s.authorizeResource(ctx, auth.VerbCreate, auth.Resource{Type: "Session", Namespace: agent.Namespace})
	if err != nil {
		return nil, err
	}
	// A share grants access to an existing conversation, never creation.
	if _, shared := auth.ShareContextFrom(ctx); shared {
		return nil, serviceerrors.NewPermissionDenied("A Session share cannot create conversations", nil)
	}
	authSession, _ := auth.AuthSessionFrom(ctx)
	if err := s.authorizer.Check(ctx, authSession.Principal(), auth.VerbGet, auth.Resource{
		Type: "Agent", Namespace: agent.Namespace, Name: agent.Name,
	}); err != nil {
		return nil, serviceerrors.NewPermissionDenied("Not authorized to access target Agent", err)
	}
	id, err := uuid.NewV7()
	if err != nil {
		return nil, serviceerrors.NewInternal("Failed to generate Session identifier", err)
	}
	session, _, err := s.store.CreateSession(ctx, &apiv1.Session{
		Id: id.String(), Creator: creator, Name: name, Agent: &apiv1.AgentProvenance{Ref: agent},
	}, requestID)
	if errors.Is(err, database.ErrIdempotencyConflict) {
		return nil, serviceerrors.NewAlreadyExists("request_id was already used for a different Session", err)
	}
	if errors.Is(err, database.ErrFailedPrecondition) {
		return nil, serviceerrors.NewFailedPrecondition("request_id belongs to a deleted Session", err)
	}
	if errors.Is(err, database.ErrNotFound) {
		return nil, serviceerrors.NewFailedPrecondition("Agent does not have a ready prepared revision", err)
	}
	if err != nil {
		return nil, serviceerrors.NewInternal("Failed to reserve Session", err)
	}
	session, err = s.workflow.Create(ctx, session)
	if errors.Is(err, database.ErrConflict) {
		return nil, serviceerrors.NewAborted(err.Error(), err)
	}
	if errors.Is(err, database.ErrNotFound) {
		return nil, serviceerrors.NewNotFound("Session was deleted", err)
	}
	if err != nil {
		return nil, serviceerrors.NewUnavailable("Failed to create Session", err)
	}
	return session, nil
}

func (s *Service) Get(ctx context.Context, id string) (*apiv1.Session, error) {
	session, err := s.getAuthorized(ctx, id, auth.VerbGet)
	if err != nil {
		return nil, err
	}
	if _, shared := auth.ShareContextFrom(ctx); shared {
		return sharedSession(session), nil
	}
	return session, nil
}

// sharedSession is what a share's holder learns of the Session behind it: which
// conversation it is and which Agent serves it, which reading the shared
// messages needs. Its runtime state and activity since it was shared are the
// owner's and are left out.
func sharedSession(session *apiv1.Session) *apiv1.Session {
	return &apiv1.Session{
		Id:        session.GetId(),
		Name:      session.GetName(),
		Agent:     session.GetAgent(),
		CreatedAt: session.GetCreatedAt(),
	}
}

// GetRequestingRecap is Get for a reader coming back to the conversation: it
// queues a recap when the stored one is stale and reports recap_pending. It
// needs only read access and writes only work state.
func (s *Service) GetRequestingRecap(ctx context.Context, id string) (*apiv1.Session, error) {
	session, err := s.Get(ctx, id)
	if err != nil || s.recaps == nil {
		return session, err
	}
	pending, err := s.recaps.RequestSessionRecap(ctx, session.Id)
	if err != nil {
		return nil, serviceerrors.NewInternal("Failed to request recap", err)
	}
	session.RecapPending = pending
	if pending {
		select {
		case s.summaryWake <- struct{}{}:
		default:
		}
	}
	return session, nil
}

// getAuthorized loads a Session authorized for the requested operation. Reads are
// independent of runtime readiness: viewing a suspended conversation must not
// provision a worker. Lifecycle and A2A operations use this same access policy.
func (s *Service) getAuthorized(ctx context.Context, id string, verb auth.Verb) (*apiv1.Session, error) {
	id, err := validateIdentity(id)
	if err != nil {
		return nil, err
	}
	creator, err := s.authorize(ctx, verb, id)
	if err != nil {
		return nil, err
	}
	var session *apiv1.Session
	authSession, _ := auth.AuthSessionFrom(ctx)
	_, shared := auth.ShareContextFrom(ctx)
	// Internal controllers may access Sessions independently of ownership,
	// after authorization. A share never grants that broader authority.
	if _, controlPlane := authSession.(auth.ControlPlaneSession); controlPlane && !shared {
		session, err = s.store.GetSessionByID(ctx, id)
	} else {
		session, err = s.store.GetSession(ctx, id, creator)
	}
	if errors.Is(err, database.ErrNotFound) {
		return nil, serviceerrors.NewNotFound("Session not found", err)
	}
	if err != nil {
		return nil, serviceerrors.NewInternal("Failed to get Session", err)
	}
	return session, nil
}

// Rename sets the conversation's display name. Unlike every other read on this
// service this is a write, and it authorizes as one: a reader who may list and
// open a conversation must not be able to retitle it.
func (s *Service) Rename(ctx context.Context, id, name string) (*apiv1.Session, error) {
	id, err := validateIdentity(id)
	if err != nil {
		return nil, err
	}
	creator, err := s.authorize(ctx, auth.VerbUpdate, id)
	if err != nil {
		return nil, err
	}
	session, err := s.store.UpdateSessionName(ctx, id, creator, name)
	if errors.Is(err, database.ErrNotFound) {
		return nil, serviceerrors.NewNotFound("Session not found", err)
	}
	if err != nil {
		return nil, serviceerrors.NewInternal("Failed to rename Session", err)
	}
	return session, nil
}

func (s *Service) List(ctx context.Context, request ListRequest) (ListResult, error) {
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
	if share, shared := auth.ShareContextFrom(ctx); shared {
		// Even an all-creators request is limited to the shared conversation.
		session, err := s.getAuthorized(ctx, share.SessionID, auth.VerbGet)
		if err != nil {
			return ListResult{}, err
		}
		result := ListResult{Sessions: []*apiv1.Session{}}
		if session.Id > afterID && (request.Agent == nil ||
			proto.Equal(session.GetAgent().GetRef(), request.Agent)) {
			result.Sessions = append(result.Sessions, sharedSession(session))
		}
		return result, nil
	}
	userID, err := s.authorize(ctx, auth.VerbList, "")
	if err != nil {
		return ListResult{}, err
	}
	if request.AllCreators {
		if _, err := s.authorizeResource(ctx, auth.VerbList, auth.Resource{Type: "SessionAllCreators"}); err != nil {
			return ListResult{}, err
		}
	}
	query := database.SessionQuery{
		UserID: userID, AllUsers: request.AllCreators, Agent: request.Agent,
		AfterID: afterID, Limit: pageSize + 1,
	}
	result := ListResult{Sessions: []*apiv1.Session{}}
	for {
		sessions, err := s.store.ListSessions(ctx, query)
		if err != nil {
			return ListResult{}, serviceerrors.NewInternal("Failed to list Sessions", err)
		}
		for _, session := range sessions {
			query.AfterID = session.Id
			// Authorize before pagination. A denied Session must not consume a
			// result slot or become the cursor exposed to the caller.
			if _, err := s.authorize(ctx, auth.VerbGet, session.Id); err != nil {
				if serviceerrors.IsCode(err, serviceerrors.CodePermissionDenied) {
					continue
				}
				return ListResult{}, err
			}
			result.Sessions = append(result.Sessions, session)
			if len(result.Sessions) > pageSize {
				result.Sessions = result.Sessions[:pageSize]
				result.NextPageToken = encodePageToken(result.Sessions[pageSize-1].Id)
				return result, nil
			}
		}
		if len(sessions) < query.Limit {
			return result, nil
		}
	}
}

func (s *Service) Delete(ctx context.Context, id string, force bool) (*apiv1.Session, error) {
	session, err := s.getAuthorized(ctx, id, auth.VerbDelete)
	if err != nil {
		return nil, err
	}
	session, err = s.workflow.Delete(ctx, session, force)
	if errors.Is(err, database.ErrFailedPrecondition) {
		return nil, serviceerrors.NewFailedPrecondition(err.Error(), err)
	}
	if errors.Is(err, database.ErrConflict) {
		return nil, serviceerrors.NewAborted(err.Error(), err)
	}
	if err != nil {
		return nil, serviceerrors.NewUnavailable("Failed to delete Session", err)
	}
	return session, nil
}

func (s *Service) Revert(ctx context.Context, id string) (*apiv1.Session, error) {
	session, err := s.getAuthorized(ctx, id, auth.VerbUpdate)
	if err != nil {
		return nil, err
	}
	session, err = s.workflow.Revert(ctx, session)
	if errors.Is(err, database.ErrFailedPrecondition) {
		return nil, serviceerrors.NewFailedPrecondition(err.Error(), err)
	}
	if errors.Is(err, database.ErrConflict) {
		return nil, serviceerrors.NewAborted(err.Error(), err)
	}
	if err != nil {
		return nil, serviceerrors.NewUnavailable("Failed to revert Session", err)
	}
	return session, nil
}

// Upgrade moves the Session to its Agent's latest successful revision.
func (s *Service) Upgrade(ctx context.Context, id string) (*apiv1.Session, error) {
	session, err := s.getAuthorized(ctx, id, auth.VerbUpdate)
	if err != nil {
		return nil, err
	}
	session, err = s.workflow.Upgrade(ctx, session)
	if errors.Is(err, database.ErrFailedPrecondition) {
		return nil, serviceerrors.NewFailedPrecondition(err.Error(), err)
	}
	if errors.Is(err, database.ErrConflict) {
		return nil, serviceerrors.NewAborted(err.Error(), err)
	}
	if err != nil {
		return nil, serviceerrors.NewUnavailable("Failed to upgrade Session", err)
	}
	return session, nil
}

// ShareGrant reports what the caller's share link grants beyond reading, or nil
// for a caller without one.
func ShareGrant(ctx context.Context) *apiv1.SessionShareGrant {
	share, shared := auth.ShareContextFrom(ctx)
	if !shared {
		return nil
	}
	return &apiv1.SessionShareGrant{AllowFork: share.AllowsFork()}
}

// CreateShare shares the caller's Session as it stands: the link's holder reads
// the conversation up to now, and nothing added later until the share is
// refreshed. A positive ttl bounds how long the link grants access and must not
// exceed the configured maximum; zero takes the maximum, or leaves the share
// valid until it is revoked or the session deleted when none is set. With
// allowFork the Session's state is saved so the holder can continue from it.
func (s *Service) CreateShare(ctx context.Context, sessionID string, ttl time.Duration, allowFork bool) (*apiv1.SessionShare, error) {
	sessionID, err := validateIdentity(sessionID)
	if err != nil {
		return nil, err
	}
	if ttl < 0 {
		return nil, serviceerrors.NewInvalidArgument("share ttl must be positive", nil)
	}
	if s.shareMaxTTL > 0 {
		if ttl > s.shareMaxTTL {
			return nil, serviceerrors.NewInvalidArgument(fmt.Sprintf("share ttl must not exceed %s", s.shareMaxTTL), nil)
		}
		if ttl == 0 {
			ttl = s.shareMaxTTL
		}
	}
	userID, err := s.authorize(ctx, auth.VerbCreate, sessionID+"/shares")
	if err != nil {
		return nil, err
	}
	token, tokenHash, err := generateShareToken()
	if err != nil {
		return nil, serviceerrors.NewInternal("Failed to create share token", err)
	}
	id, err := uuid.NewV7()
	if err != nil {
		return nil, serviceerrors.NewInternal("Failed to generate share identifier", err)
	}
	value := &apiv1.SessionShare{Id: id.String(), SessionId: sessionID}
	if ttl > 0 {
		value.ExpiresAt = timestamppb.New(time.Now().Add(ttl))
	}
	checkpointID := ""
	if allowFork {
		if checkpointID, err = s.saveShareSnapshot(ctx, sessionID, userID); err != nil {
			return nil, err
		}
	}
	share, err := s.store.CreateSessionShare(ctx, value, token, tokenHash, userID, checkpointID)
	if err != nil {
		s.discardShareSnapshot(ctx, checkpointID)
		return nil, shareError("Failed to create Session share", err)
	}
	return share, nil
}

// UpdateShare changes a share the caller owns and keeps its link. refresh
// captures the conversation again; allowFork, when not nil, sets whether the
// link's holder may continue the conversation. Allowing it saves the Session's
// state at the point the share shows, so a share that is out of date must be
// refreshed in the same call.
func (s *Service) UpdateShare(ctx context.Context, shareID string, refresh bool, allowFork *bool) (*apiv1.SessionShare, error) {
	shareID, err := validateIdentity(shareID)
	if err != nil {
		return nil, err
	}
	userID, err := s.authorize(ctx, auth.VerbUpdate, "shares/"+shareID)
	if err != nil {
		return nil, err
	}
	current, err := s.store.GetSessionShare(ctx, shareID, userID)
	if err != nil {
		return nil, shareError("Failed to get Session share", err)
	}
	wantFork := current.GetAllowFork()
	if allowFork != nil {
		wantFork = *allowFork
	}
	change := database.SessionShareChange{Refresh: refresh}
	switch {
	case wantFork && (refresh || !current.GetAllowFork()):
		if !refresh && current.GetOutOfDate() {
			return nil, serviceerrors.NewFailedPrecondition(messageShareOutOfDate, nil)
		}
		checkpointID, err := s.saveShareSnapshot(ctx, current.GetSessionId(), userID)
		if err != nil {
			return nil, err
		}
		change.ForkCheckpointID = &checkpointID
	case !wantFork && current.GetAllowFork():
		change.ForkCheckpointID = new("")
	}
	share, err := s.store.UpdateSessionShare(ctx, shareID, userID, change)
	if err != nil {
		if change.ForkCheckpointID != nil {
			s.discardShareSnapshot(ctx, *change.ForkCheckpointID)
		}
		return nil, shareError("Failed to update Session share", err)
	}
	return share, nil
}

// ListShares returns the caller's share of a Session, if it has one.
func (s *Service) ListShares(ctx context.Context, sessionID string) ([]*apiv1.SessionShare, error) {
	sessionID, err := validateIdentity(sessionID)
	if err != nil {
		return nil, err
	}
	userID, err := s.authorize(ctx, auth.VerbList, sessionID+"/shares")
	if err != nil {
		return nil, err
	}
	shares, err := s.store.ListSessionShares(ctx, sessionID, userID)
	if err != nil {
		return nil, serviceerrors.NewInternal("Failed to list Session shares", err)
	}
	return shares, nil
}

// RevokeShare stops sharing: the link stops resolving and its copy of the
// conversation is removed. Forks already made from it stay.
func (s *Service) RevokeShare(ctx context.Context, shareID string) error {
	shareID, err := validateIdentity(shareID)
	if err != nil {
		return err
	}
	userID, err := s.authorize(ctx, auth.VerbDelete, "shares/"+shareID)
	if err != nil {
		return err
	}
	if err := s.store.DeleteSessionShare(ctx, shareID, userID); err != nil {
		return shareError("Failed to revoke Session share", err)
	}
	return nil
}

// saveShareSnapshot saves the Session's state at its latest turn for a share's
// readers to fork from. The runtime suspends shortly after a turn ends, so a
// snapshot that is not ready yet is waited for.
func (s *Service) saveShareSnapshot(ctx context.Context, sessionID, userID string) (string, error) {
	if s.snapshots == nil {
		return "", serviceerrors.NewFailedPrecondition("Sharing a conversation to continue is not available", nil)
	}
	head, err := s.store.SessionShareHead(ctx, sessionID, userID)
	if err != nil {
		return "", shareError("Failed to read Session head", err)
	}
	requestID := shareSnapshotRequestPrefix + uuid.NewString()
	deadline := time.Now().Add(s.shareSnapshotWait)
	for {
		checkpoint, err := s.snapshots.CreateForShare(ctx, sessionID, requestID, head)
		if err == nil {
			if checkpoint.GetState() != apiv1.CheckpointState_CHECKPOINT_STATE_READY {
				s.discardShareSnapshot(ctx, checkpoint.GetId())
				return "", serviceerrors.NewUnavailable("The conversation's state could not be saved for sharing", nil)
			}
			return checkpoint.GetId(), nil
		}
		if !snapshotPending(err) || !time.Now().Before(deadline) {
			return "", err
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(shareSnapshotPoll):
		}
	}
}

// discardShareSnapshot removes a snapshot saved for a share that was not made.
// Failing to is logged: the share's outcome is already decided.
func (s *Service) discardShareSnapshot(ctx context.Context, checkpointID string) {
	if checkpointID == "" || s.snapshots == nil {
		return
	}
	if err := s.snapshots.Delete(ctx, checkpointID); err != nil {
		logging.FromContext(ctx).WarnContext(ctx, "failed to remove unused share checkpoint", "checkpoint_id", checkpointID, "error", err)
	}
}

// snapshotPending reports a checkpoint refused because the runtime has not
// finished suspending after its last turn.
func snapshotPending(err error) bool {
	for _, detail := range status.Convert(err).Details() {
		if info, ok := detail.(*errdetails.ErrorInfo); ok && info.GetReason() == serviceerrors.ReasonCheckpointSnapshotPending {
			return true
		}
	}
	return false
}

func shareError(message string, err error) error {
	switch {
	case errors.Is(err, database.ErrNotFound):
		return serviceerrors.NewNotFound("Session share not found", err)
	case errors.Is(err, database.ErrShareExists):
		return serviceerrors.NewAlreadyExists("This Session is already shared", err)
	case errors.Is(err, database.ErrShareBusy):
		return serviceerrors.NewFailedPrecondition("Wait for the agent to finish replying before sharing", err)
	case errors.Is(err, database.ErrShareEmpty):
		return serviceerrors.NewFailedPrecondition("There is nothing to share yet: wait for the first reply", err)
	case errors.Is(err, database.ErrShareOutOfDate):
		return serviceerrors.NewFailedPrecondition(messageShareOutOfDate, err)
	case errors.Is(err, database.ErrFailedPrecondition):
		return serviceerrors.NewFailedPrecondition("The conversation's saved state is not available for sharing", err)
	}
	return serviceerrors.NewInternal(message, err)
}

// authorize preserves the authenticated caller while allowing a matching share
// to select the record's owner. Read-only restrictions live here so they apply
// equally to transport calls and direct service callers.
func (s *Service) authorize(ctx context.Context, verb auth.Verb, name string) (string, error) {
	if _, ok := auth.AuthSessionFrom(ctx); !ok {
		return "", serviceerrors.NewUnauthenticated("Failed to get authenticated principal", nil)
	}
	if share, ok := auth.ShareContextFrom(ctx); ok {
		session, _ := auth.AuthSessionFrom(ctx)
		if session.Principal().RuntimeBinding != nil {
			return "", serviceerrors.NewPermissionDenied("Actors cannot use share credentials", nil)
		}
		if verb != auth.VerbGet || !share.IsForSession(name) {
			return "", serviceerrors.NewPermissionDenied("This share link only permits reading its Session", nil)
		}
		// The recipient supplies policy identity; the share supplies only the
		// storage owner. Checking the owner would lend their grants to visitors.
		if _, err := s.authorizeResource(ctx, verb, auth.Resource{Type: "Session", Name: name}); err != nil {
			return "", err
		}
		return share.UserID, nil
	}
	return s.authorizeResource(ctx, verb, auth.Resource{Type: "Session", Name: name})
}

func (s *Service) authorizeResource(ctx context.Context, verb auth.Verb, resource auth.Resource) (string, error) {
	session, ok := auth.AuthSessionFrom(ctx)
	if !ok {
		return "", serviceerrors.NewUnauthenticated("Failed to get authenticated principal", nil)
	}
	principal := session.Principal()
	if err := s.authorizer.Check(ctx, principal, verb, resource); err != nil {
		return "", serviceerrors.NewPermissionDenied("Not authorized", err)
	}
	if principal.RuntimeBinding != nil {
		return principal.RuntimeBinding.CreatorID, nil
	}
	return principal.ID, nil
}

func validateCreate(agent *apiv1.ResourceReference, requestID string) error {
	for _, ref := range []*apiv1.ResourceReference{agent} {
		if problems := utilvalidation.IsDNS1123Label(ref.GetNamespace()); len(problems) > 0 {
			return serviceerrors.NewInvalidArgument("target namespace is invalid: "+strings.Join(problems, "; "), nil)
		}
		if problems := utilvalidation.IsDNS1123Subdomain(ref.GetName()); len(problems) > 0 {
			return serviceerrors.NewInvalidArgument("target name is invalid: "+strings.Join(problems, "; "), nil)
		}
	}
	if requestID == "" || strings.TrimSpace(requestID) != requestID || len(requestID) > 128 {
		return serviceerrors.NewInvalidArgument("request_id must be 1-128 characters without surrounding whitespace", nil)
	}
	return nil
}

func validateIdentity(id string) (string, error) {
	parsed, err := uuid.Parse(id)
	if err != nil {
		return "", serviceerrors.NewInvalidArgument("Session identifier is invalid", err)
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

// generateShareToken mints the secret a share's link carries. It is random and
// kept with the share, so its owner can copy the link again.
func generateShareToken() (string, []byte, error) {
	id, err := uuid.NewRandom()
	if err != nil {
		return "", nil, err
	}
	token := id.String()
	return token, ShareTokenDigest(token), nil
}
