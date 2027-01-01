// Package taskstore owns the private persistence API used by runtime SDKs.
// Execution stays in the runtime; public access checks stay in the public API.
package taskstore

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2apb/v1/pbconv"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	apia2a "github.com/kagent-dev/kagent/go/api/a2a"
	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
	runtimev1 "github.com/kagent-dev/kagent/go/api/gen/kagent/runtime/v1"
	"github.com/kagent-dev/kagent/go/core/internal/database"
	"github.com/kagent-dev/kagent/go/core/internal/runtimeauth"
)

type Store interface {
	SettleSessionTask(context.Context, string, string, int64) (*database.SettledTask, error)
	ReportSessionIdle(context.Context, string) error
	GetSessionForRuntime(context.Context, string, string) (*apiv1.Session, error)
	CreateRuntimeTask(context.Context, string, []byte, *a2a.Task, string) (int64, error)
	GetVersionedSessionTask(context.Context, string, string) (*a2a.Task, int64, error)
	UpdateSessionTask(context.Context, string, int64, []byte, *a2a.Task, a2a.Event, string) (int64, error)
	UpdateSessionTaskArtifact(context.Context, string, int64, []byte, *a2a.TaskArtifactUpdateEvent, string) (int64, error)
	ListSessionTasks(context.Context, string, string, a2a.TaskState, *time.Time, int, *int) ([]*a2a.Task, int, error)
}

var _ Store = (*database.Client)(nil)

type Service struct {
	store          Store
	quiescenceWake chan<- struct{}
	pushWake       chan<- struct{}
	// incrementalArtifactSaves is reported in every response that carries a task
	// version. Runtimes save an artifact update without its task only while it
	// is set. The service accepts such a save either way, because a runtime acts
	// on the last response it received.
	incrementalArtifactSaves bool
	usage                    *UsageRecorder
}

// NewService returns the runtime persistence service. incrementalArtifactSaves
// is sessions.incrementalArtifactSaves from controller config. A nil usage
// records no turn usage.
func NewService(store Store, quiescenceWake, pushWake chan<- struct{}, incrementalArtifactSaves bool, usage *UsageRecorder) *Service {
	return &Service{store: store, quiescenceWake: quiescenceWake, pushWake: pushWake, incrementalArtifactSaves: incrementalArtifactSaves, usage: usage}
}

func (s *Service) session(ctx context.Context, sessionID string) (*apiv1.Session, error) {
	session, err := runtimeauth.Session(ctx, s.store)
	if err != nil {
		return nil, storageError(err)
	}
	if session.Id != sessionID {
		return nil, status.Error(codes.PermissionDenied, "actor does not belong to this session")
	}
	return session, nil
}

// CreateTask persists the SDK's first task snapshot. Runtime execution and
// request serialization remain owned by the agent's SDK.
func (s *Service) CreateTask(ctx context.Context, input *runtimev1.TaskStoreServiceCreateTaskRequest) (*runtimev1.TaskStoreServiceCreateTaskResponse, error) {
	if _, err := s.session(ctx, input.SessionId); err != nil {
		return nil, err
	}
	task, err := pbconv.FromProtoTask(input.Task)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	data, err := proto.MarshalOptions{Deterministic: true}.Marshal(input)
	if err != nil {
		return nil, err
	}
	hash := sha256.Sum256(data)
	version, err := s.store.CreateRuntimeTask(ctx, input.SessionId, hash[:], task, input.GetDispatchId())
	return &runtimev1.TaskStoreServiceCreateTaskResponse{Version: version, IncrementalArtifactSaves: s.incrementalArtifactSaves}, storageError(err)
}

func (s *Service) GetTask(ctx context.Context, input *runtimev1.TaskStoreServiceGetTaskRequest) (*runtimev1.TaskStoreServiceGetTaskResponse, error) {
	if _, err := s.session(ctx, input.SessionId); err != nil {
		return nil, err
	}
	stored, err := s.getTask(ctx, input.SessionId, input.TaskId)
	return &runtimev1.TaskStoreServiceGetTaskResponse{Stored: stored, IncrementalArtifactSaves: s.incrementalArtifactSaves}, err
}

func (s *Service) getTask(ctx context.Context, sessionID, taskID string) (*runtimev1.StoredTask, error) {
	task, version, err := s.store.GetVersionedSessionTask(ctx, sessionID, taskID)
	if err != nil {
		return nil, storageError(err)
	}
	wire, err := pbconv.ToProtoTask(task)
	return &runtimev1.StoredTask{Task: wire, Version: version}, err
}

// UpdateTask persists one SDK update. An artifact update may arrive without the
// task: the store applies it to the task it holds, so a streamed chunk costs its
// own size on the wire rather than the size of the task. Runtimes send one only
// after a response reported incrementalArtifactSaves.
func (s *Service) UpdateTask(ctx context.Context, input *runtimev1.TaskStoreServiceUpdateTaskRequest) (*runtimev1.TaskStoreServiceUpdateTaskResponse, error) {
	if _, err := s.session(ctx, input.SessionId); err != nil {
		return nil, err
	}
	var event a2a.Event
	if input.Event != nil {
		var err error
		event, err = pbconv.FromProtoStreamResponse(input.Event)
		if err != nil {
			return nil, status.Error(codes.InvalidArgument, err.Error())
		}
	}
	data, err := proto.MarshalOptions{Deterministic: true}.Marshal(input)
	if err != nil {
		return nil, err
	}
	hash := sha256.Sum256(data)
	if input.Task == nil {
		update, ok := event.(*a2a.TaskArtifactUpdateEvent)
		if !ok {
			return nil, status.Error(codes.InvalidArgument, "task is required unless the event is an artifact update")
		}
		version, err := s.store.UpdateSessionTaskArtifact(ctx, input.SessionId, input.ExpectedVersion, hash[:], update, input.GetDispatchId())
		return &runtimev1.TaskStoreServiceUpdateTaskResponse{Version: version, IncrementalArtifactSaves: s.incrementalArtifactSaves}, storageError(err)
	}
	task, err := pbconv.FromProtoTask(input.Task)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	if event == nil {
		event = task
	}
	version, err := s.store.UpdateSessionTask(ctx, input.SessionId, input.ExpectedVersion, hash[:], task, event, input.GetDispatchId())
	return &runtimev1.TaskStoreServiceUpdateTaskResponse{Version: version, IncrementalArtifactSaves: s.incrementalArtifactSaves}, storageError(err)
}

func (s *Service) ListTasks(ctx context.Context, input *runtimev1.TaskStoreServiceListTasksRequest) (*runtimev1.TaskStoreServiceListTasksResponse, error) {
	session, err := s.session(ctx, input.SessionId)
	if err != nil {
		return nil, err
	}
	request, err := pbconv.FromProtoListTasksRequest(input.Request)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	if request.ContextID != "" && request.ContextID != session.ContextId {
		return nil, status.Error(codes.InvalidArgument, "context does not match Session")
	}
	after, err := base64.RawURLEncoding.DecodeString(request.PageToken)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, "invalid page token")
	}
	limit := 50
	if request.PageSize != 0 {
		limit = request.PageSize
	}
	if limit < 1 || limit > 100 {
		return nil, status.Error(codes.InvalidArgument, "page size must be between 1 and 100")
	}
	tasks, total, err := s.store.ListSessionTasks(ctx, session.Id, string(after), request.Status, request.StatusTimestampAfter, limit+1, request.HistoryLength)
	if err != nil {
		return nil, storageError(err)
	}
	more := len(tasks) > limit
	if more {
		tasks = tasks[:limit]
	}
	if !request.IncludeArtifacts {
		for _, task := range tasks {
			task.Artifacts = nil
		}
	}
	if fit := apia2a.TasksWithinSize(tasks, apia2a.MaxTaskPageBytes); fit < len(tasks) {
		tasks = tasks[:fit]
		more = true
	}
	result := &a2a.ListTasksResponse{Tasks: tasks, PageSize: limit, TotalSize: total}
	if more {
		result.NextPageToken = base64.RawURLEncoding.EncodeToString([]byte(tasks[len(tasks)-1].ID))
	}
	wire, err := pbconv.ToProtoListTasksResponse(result)
	if err != nil {
		return nil, fmt.Errorf("encode task list: %w", err)
	}
	return &runtimev1.TaskStoreServiceListTasksResponse{Result: wire}, nil
}

func (s *Service) SettleTask(ctx context.Context, input *runtimev1.TaskStoreServiceSettleTaskRequest) (*runtimev1.TaskStoreServiceSettleTaskResponse, error) {
	session, err := s.session(ctx, input.SessionId)
	if err != nil {
		return nil, err
	}
	settled, err := s.store.SettleSessionTask(ctx, input.SessionId, input.TaskId, input.Version)
	if err != nil {
		return nil, storageError(err)
	}
	s.usage.record(ctx, session, settled)
	// Publication is committed before waking local workers. The durable claim
	// remains discoverable if this process exits before delivering the hint.
	s.wakeQuiescence()
	s.wakePush()
	return &runtimev1.TaskStoreServiceSettleTaskResponse{}, nil
}

// ReportIdle requests suspension of a runtime that woke without work, first
// publishing results it saved but never settled. Busy sessions return Aborted or
// FailedPrecondition so the runtime retries while idle.
func (s *Service) ReportIdle(ctx context.Context, input *runtimev1.TaskStoreServiceReportIdleRequest) (*runtimev1.TaskStoreServiceReportIdleResponse, error) {
	if _, err := s.session(ctx, input.SessionId); err != nil {
		return nil, err
	}
	if err := s.store.ReportSessionIdle(ctx, input.SessionId); err != nil {
		return nil, storageError(err)
	}
	// The request is durable; an existing unclaimed one also needs a worker.
	// A published result may also owe a push notification.
	s.wakeQuiescence()
	s.wakePush()
	return &runtimev1.TaskStoreServiceReportIdleResponse{}, nil
}

func (s *Service) wakeQuiescence() {
	select {
	case s.quiescenceWake <- struct{}{}:
	default:
	}
}

func (s *Service) wakePush() {
	select {
	case s.pushWake <- struct{}{}:
	default:
	}
}

func storageError(err error) error {
	switch {
	case errors.Is(err, database.ErrNotFound):
		return status.Error(codes.NotFound, "session or task does not exist")
	case errors.Is(err, database.ErrIdempotencyConflict):
		return status.Error(codes.AlreadyExists, "task ID already exists with another creation")
	case errors.Is(err, database.ErrConflict):
		return status.Error(codes.Aborted, "task changed or the session cannot accept this update")
	case errors.Is(err, database.ErrFailedPrecondition):
		return status.Error(codes.FailedPrecondition, "task state does not allow this operation")
	default:
		return err
	}
}
