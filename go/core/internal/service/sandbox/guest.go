package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	guestpb "github.com/agent-substrate/env/proto/ateenv/v1alpha"
	"github.com/google/uuid"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"

	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
	configv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/config/v1"
	"github.com/kagent-dev/kagent/go/core/internal/database"
	"github.com/kagent-dev/kagent/go/core/internal/service/serviceerrors"
	"github.com/kagent-dev/kagent/go/core/internal/substrate"
	"github.com/kagent-dev/kagent/go/core/pkg/auth"
)

const maxFileBytes = 64 << 20

type GuestDialer struct {
	conn          *grpc.ClientConn
	authenticator auth.AuthProvider
	endpoint      string
}

func NewGuestDialer(cfg *configv1.SubstrateConfig, authenticator auth.AuthProvider) (*GuestDialer, error) {
	target, transport, err := substrate.RouterTransport(cfg)
	if err != nil {
		return nil, err
	}
	conn, err := grpc.NewClient(target, grpc.WithTransportCredentials(transport))
	if err != nil {
		return nil, err
	}
	return &GuestDialer{conn: conn, authenticator: authenticator, endpoint: cfg.GetRouterUrl()}, nil
}

func (d *GuestDialer) Close() error { return d.conn.Close() }

// context replaces outgoing metadata. A caller cannot redirect a guest request
// with an incoming actor header, authority, environment ID, or gRPC target.
func (d *GuestDialer) context(ctx context.Context, instance *apiv1.Sandbox, revision *database.SandboxRevision) (context.Context, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, d.endpoint, nil)
	if err != nil {
		return nil, err
	}
	session, ok := auth.AuthSessionFrom(ctx)
	if !ok {
		return nil, serviceerrors.NewUnauthenticated("Guest access requires authentication", nil)
	}
	if err := d.authenticator.UpstreamAuth(request, session, ""); err != nil {
		return nil, err
	}
	md := metadata.MD{}
	for key, values := range request.Header {
		md[strings.ToLower(key)] = values
	}
	md.Set("ate-target-actor", revision.ActorTemplateAtespace+"/"+substrate.ActorName(instance.Id))
	return metadata.NewOutgoingContext(ctx, md), nil
}

// ErrSandboxNotReady and ErrSandboxGone distinguish why a sandbox cannot serve
// runtime traffic. Both wrap database.ErrFailedPrecondition.
var (
	ErrSandboxNotReady = fmt.Errorf("sandbox is not ready: %w", database.ErrFailedPrecondition)
	ErrSandboxGone     = fmt.Errorf("sandbox has expired or was deleted: %w", database.ErrFailedPrecondition)
)

// TunnelTarget identifies the Actor behind a sandbox tunnel.
type TunnelTarget struct {
	Atespace  string
	Actor     string
	ExpiresAt time.Time
}

// ResolveTunnel authorizes application access to a running sandbox and
// returns the Actor that serves it.
func (s *Service) ResolveTunnel(ctx context.Context, id string) (TunnelTarget, error) {
	instance, revision, err := s.runningSandbox(ctx, id, auth.VerbUpdate)
	if err != nil {
		return TunnelTarget{}, err
	}
	return TunnelTarget{
		Atespace:  revision.ActorTemplateAtespace,
		Actor:     substrate.ActorName(instance.Id),
		ExpiresAt: instance.ExpiresAt.AsTime(),
	}, nil
}

// runningSandbox authorizes verb on a READY, unexpired sandbox and resolves the
// revision that locates its Actor.
func (s *Service) runningSandbox(ctx context.Context, id string, verb auth.Verb) (*apiv1.Sandbox, *database.SandboxRevision, error) {
	if err := uuid.Validate(id); err != nil {
		return nil, nil, serviceerrors.NewInvalidArgument("Sandbox ID must be a UUID", err)
	}
	instance, err := s.authorized(ctx, id, verb)
	if err != nil {
		return nil, nil, err
	}
	if err := runtimeAvailability(instance, time.Now()); err != nil {
		return nil, nil, serviceerrors.NewFailedPrecondition("Sandbox is not ready or has expired", err)
	}
	revision, err := s.config.Store.GetSandboxRevision(ctx, instance.PreparedRevision)
	if err != nil {
		return nil, nil, serviceerrors.NewUnavailable("Cannot resolve sandbox runtime", err)
	}
	return instance, revision, nil
}

func runtimeAvailability(instance *apiv1.Sandbox, now time.Time) error {
	switch {
	case !now.Before(instance.ExpiresAt.AsTime()),
		instance.State == apiv1.RuntimeState_RUNTIME_STATE_DELETING,
		instance.State == apiv1.RuntimeState_RUNTIME_STATE_DELETED:
		return ErrSandboxGone
	case instance.State != apiv1.RuntimeState_RUNTIME_STATE_READY:
		return ErrSandboxNotReady
	default:
		return nil
	}
}

func (s *Service) guestAccess(ctx context.Context, id string, verb auth.Verb) (context.Context, context.CancelFunc, error) {
	instance, revision, err := s.runningSandbox(ctx, id, verb)
	if err != nil {
		return nil, nil, err
	}
	guestCtx, err := s.config.Guests.context(ctx, instance, revision)
	if err != nil {
		return nil, nil, err
	}
	guestCtx, cancel := context.WithDeadline(guestCtx, instance.ExpiresAt.AsTime())
	return guestCtx, cancel, nil
}

func (s *Service) StartProcess(ctx context.Context, sandboxID string, request *guestpb.StartProcessRequest) (*guestpb.Process, error) {
	guestCtx, cancelGuest, err := s.guestAccess(ctx, sandboxID, auth.VerbUpdate)
	if err != nil {
		return nil, err
	}
	defer cancelGuest()
	callCtx, cancel := context.WithTimeout(guestCtx, 30*time.Second)
	defer cancel()
	return guestpb.NewProcessServiceClient(s.config.Guests.conn).StartProcess(callCtx, request)
}

func (s *Service) GetProcess(ctx context.Context, sandboxID string, request *guestpb.GetProcessRequest) (*guestpb.Process, error) {
	guestCtx, cancelGuest, err := s.guestAccess(ctx, sandboxID, auth.VerbGet)
	if err != nil {
		return nil, err
	}
	defer cancelGuest()
	callCtx, cancel := context.WithTimeout(guestCtx, 30*time.Second)
	defer cancel()
	return guestpb.NewProcessServiceClient(s.config.Guests.conn).GetProcess(callCtx, request)
}

func (s *Service) SignalProcess(ctx context.Context, sandboxID string, request *guestpb.SignalProcessRequest) (*guestpb.Process, error) {
	guestCtx, cancelGuest, err := s.guestAccess(ctx, sandboxID, auth.VerbUpdate)
	if err != nil {
		return nil, err
	}
	defer cancelGuest()
	callCtx, cancel := context.WithTimeout(guestCtx, 30*time.Second)
	defer cancel()
	return guestpb.NewProcessServiceClient(s.config.Guests.conn).SignalProcess(callCtx, request)
}

func (s *Service) StreamProcessOutput(ctx context.Context, sandboxID string, request *guestpb.StreamProcessOutputRequest, send func(*guestpb.ProcessOutput) error) error {
	guestCtx, cancelGuest, err := s.guestAccess(ctx, sandboxID, auth.VerbGet)
	if err != nil {
		return err
	}
	defer cancelGuest()
	stream, err := guestpb.NewProcessServiceClient(s.config.Guests.conn).StreamProcessOutput(guestCtx, request)
	if err != nil {
		return err
	}
	for {
		chunk, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := send(chunk); err != nil {
			return err
		}
	}
}

func (s *Service) ReadFile(ctx context.Context, sandboxID string, request *guestpb.ReadFileRequest, send func(*guestpb.ReadFileResponse) error) error {
	verb := auth.VerbGet
	if request.GetMode() != 0 {
		// The guest creates missing files when a mode is supplied.
		verb = auth.VerbUpdate
	}
	guestCtx, cancelGuest, err := s.guestAccess(ctx, sandboxID, verb)
	if err != nil {
		return err
	}
	defer cancelGuest()
	stream, err := guestpb.NewFileSystemServiceClient(s.config.Guests.conn).ReadFile(guestCtx, request)
	if err != nil {
		return err
	}
	var total int64
	for {
		chunk, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		total += int64(len(chunk.GetChunk()))
		if total > maxFileBytes {
			return serviceerrors.NewResourceExhausted("File exceeds 64 MiB transfer limit", nil)
		}
		if err := send(chunk); err != nil {
			return err
		}
	}
}

func (s *Service) WriteFile(ctx context.Context, sandboxID string, recv func() (*guestpb.WriteFileRequest, error)) (*guestpb.WriteFileResponse, error) {
	guestCtx, cancelGuest, err := s.guestAccess(ctx, sandboxID, auth.VerbUpdate)
	if err != nil {
		return nil, err
	}
	defer cancelGuest()
	stream, err := guestpb.NewFileSystemServiceClient(s.config.Guests.conn).WriteFile(guestCtx)
	if err != nil {
		return nil, err
	}
	var total int64
	for {
		chunk, err := recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		total += int64(len(chunk.GetChunk()))
		if total > maxFileBytes {
			return nil, serviceerrors.NewResourceExhausted("File exceeds 64 MiB transfer limit", nil)
		}
		if err := stream.Send(chunk); errors.Is(err, io.EOF) {
			// Receive the guest's status when it rejects the write early.
			return stream.CloseAndRecv()
		} else if err != nil {
			return nil, err
		}
	}
	return stream.CloseAndRecv()
}
