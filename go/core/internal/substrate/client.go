package substrate

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	ateapipb "go.ate.dev/substrate/api/ateapi/v1"
	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc"
	"go.opentelemetry.io/otel/trace/noop"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/connectivity"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/kagent-dev/kagent/go/pkg/logging"
)

const (
	defaultDialTimeout       = 10 * time.Second
	startupRetryBudget       = 2 * time.Minute
	startupRetryInitialDelay = 500 * time.Millisecond
	startupRetryMaxDelay     = 5 * time.Second
)

// Client wraps ate-api Control gRPC.
type Client struct {
	ateapipb.ControlClient
	conn *grpc.ClientConn
	cfg  Config
}

// Dial connects to the ate-api server. A connection that is not ready within
// DialTimeout is retried with backoff until the context ends or the startup
// budget elapses, because Substrate and cluster DNS can become ready after the
// controller process starts.
func Dial(ctx context.Context, cfg Config) (*Client, error) {
	if cfg.AteAPIEndpoint == "" {
		return nil, fmt.Errorf("substrate: ate-api endpoint is required")
	}
	dialTimeout := cfg.DialTimeout
	if dialTimeout <= 0 {
		dialTimeout = defaultDialTimeout
	}

	tlsConfig, err := clientTLSConfig(cfg.CAFile, cfg.ClientCertFile)
	if err != nil {
		return nil, err
	}
	// Reconcilers call ate-api outside any request, so this client records
	// metrics only; a CLIENT span there would be a trace root.
	opts := []grpc.DialOption{
		grpc.WithTransportCredentials(credentials.NewTLS(tlsConfig)),
		// Kagent never consumes gRPC service config. Resolving it adds a TXT
		// lookup after the address lookup on the startup path; a DNS server
		// that answers TXT slowly keeps the connection out of READY even
		// though the address is known, which surfaced as a crash loop.
		grpc.WithDisableServiceConfig(),
		grpc.WithStatsHandler(otelgrpc.NewClientHandler(otelgrpc.WithTracerProvider(noop.NewTracerProvider()))),
	}

	conn, err := grpc.NewClient(cfg.AteAPIEndpoint, opts...)
	if err != nil {
		return nil, fmt.Errorf("substrate: dial ate-api %q: %w", cfg.AteAPIEndpoint, err)
	}
	connect := func(ctx context.Context) error {
		attemptCtx, cancel := context.WithTimeout(ctx, dialTimeout)
		defer cancel()
		// NewClient stays idle until Connect() or an RPC; waitConnReady bounds the attempt.
		conn.Connect()
		return waitConnReady(attemptCtx, conn)
	}
	if err := dialWithRetry(ctx, connect); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("substrate: dial ate-api %q: %w", cfg.AteAPIEndpoint, err)
	}

	return &Client{
		ControlClient: ateapipb.NewControlClient(conn),
		conn:          conn,
		cfg:           cfg,
	}, nil
}

// dialWithRetry waits for connect to succeed, retrying with capped backoff.
// The budget bounds a permanently unreachable dependency so the process can
// exit instead of hanging forever; the caller's context still wins when it
// ends earlier.
func dialWithRetry(ctx context.Context, connect func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(ctx, startupRetryBudget)
	defer cancel()

	start := time.Now()
	delay := startupRetryInitialDelay
	var lastErr error
	for attempt := 1; ; attempt++ {
		err := connect(ctx)
		if err == nil {
			if attempt > 1 {
				logging.FromContext(ctx).InfoContext(ctx, "connected to ate-api", "attempts", attempt, "elapsed_ms", time.Since(start).Milliseconds())
			}
			return nil
		}
		lastErr = err
		logging.FromContext(ctx).WarnContext(ctx, "ate-api not ready", "error", err, "attempt", attempt, "elapsed_ms", time.Since(start).Milliseconds())
		select {
		case <-ctx.Done():
			return fmt.Errorf("ate-api not ready after %s: %w", time.Since(start).Round(time.Second), errors.Join(lastErr, ctx.Err()))
		case <-time.After(delay):
			delay = min(2*delay, startupRetryMaxDelay)
		}
	}
}

func clientTLSConfig(caFile, clientCertFile string) (*tls.Config, error) {
	tlsCfg := &tls.Config{MinVersion: tls.VersionTLS12}
	if caFile != "" {
		pem, err := os.ReadFile(caFile)
		if err != nil {
			return nil, fmt.Errorf("substrate: read CA file: %w", err)
		}
		tlsCfg.RootCAs = x509.NewCertPool()
		if !tlsCfg.RootCAs.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("substrate: CA file %q contains no certificates", caFile)
		}
	}
	if clientCertFile != "" {
		tlsCfg.GetClientCertificate = func(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
			cert, err := tls.LoadX509KeyPair(clientCertFile, clientCertFile)
			if err != nil {
				return nil, fmt.Errorf("substrate: load client certificate: %w", err)
			}
			return &cert, nil
		}
	}
	return tlsCfg, nil
}

func waitConnReady(ctx context.Context, conn *grpc.ClientConn) error {
	for {
		switch s := conn.GetState(); s {
		case connectivity.Ready:
			return nil
		case connectivity.Shutdown:
			return fmt.Errorf("connection shut down")
		default:
			if !conn.WaitForStateChange(ctx, s) {
				if err := ctx.Err(); err != nil {
					return err
				}
				return fmt.Errorf("connection closed before ready")
			}
		}
	}
}

func (c *Client) Close() error {
	if c.conn != nil {
		return c.conn.Close()
	}
	return nil
}

func (c *Client) callCtx(ctx context.Context) (context.Context, context.CancelFunc) {
	if c.cfg.CallTimeout <= 0 {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, c.cfg.CallTimeout)
}

type callerDeadlineKey struct{}

// WithCallerDeadline lets ResumeActor and SuspendActor run until ctx's deadline
// instead of CallTimeout. Resume recovery and idle suspension bound their own
// attempts and need longer than CallTimeout; other callers keep the default.
func WithCallerDeadline(ctx context.Context) context.Context {
	return context.WithValue(ctx, callerDeadlineKey{}, true)
}

// lifecycleCallCtx applies CallTimeout unless the caller opted in to its own
// deadline with WithCallerDeadline.
func (c *Client) lifecycleCallCtx(ctx context.Context) (context.Context, context.CancelFunc) {
	if _, ok := ctx.Deadline(); ok && ctx.Value(callerDeadlineKey{}) != nil {
		return context.WithCancel(ctx)
	}
	return c.callCtx(ctx)
}

// actorRef builds the (atespace, name) reference used by Get/Resume/Suspend/Delete.
// v0.0.9 renamed the ActorRef message to ObjectRef.
func actorRef(atespace, actorID string) *ateapipb.ObjectRef {
	return &ateapipb.ObjectRef{Atespace: atespace, Name: actorID}
}

func (c *Client) GetActor(ctx context.Context, atespace, actorID string) (*ateapipb.Actor, error) {
	ctx, cancel := c.callCtx(ctx)
	defer cancel()
	resp, err := c.ControlClient.GetActor(ctx, &ateapipb.GetActorRequest{Actor: actorRef(atespace, actorID)})
	if err != nil {
		return nil, err
	}
	return resp, nil
}

func (c *Client) GetActorTemplate(ctx context.Context, atespace, name string) (*ateapipb.ActorTemplate, error) {
	ctx, cancel := c.callCtx(ctx)
	defer cancel()
	return c.ControlClient.GetActorTemplate(ctx, &ateapipb.GetActorTemplateRequest{ActorTemplate: actorRef(atespace, name)})
}

func (c *Client) CreateActorTemplate(ctx context.Context, template *ateapipb.ActorTemplate) (*ateapipb.ActorTemplate, error) {
	ctx, cancel := c.callCtx(ctx)
	defer cancel()
	// Substrate requires request opt-in as well as the server's
	// PerTemplateSnapshotLocation gate to honor the configured snapshot location.
	ctx = metadata.AppendToOutgoingContext(ctx, "ate-preview-allowed", "true")
	return c.ControlClient.CreateActorTemplate(ctx, &ateapipb.CreateActorTemplateRequest{ActorTemplate: template})
}

// DeleteActorTemplate delegates golden Actor and Tag cleanup to Substrate.
func (c *Client) DeleteActorTemplate(ctx context.Context, atespace, name, uid string) error {
	ctx, cancel := c.callCtx(ctx)
	defer cancel()
	_, err := c.ControlClient.DeleteActorTemplate(ctx, &ateapipb.DeleteActorTemplateRequest{
		ActorTemplate: actorRef(atespace, name),
		Options:       &ateapipb.DeleteOptions{Uid: uid},
	})
	if status.Code(err) == codes.NotFound {
		return nil
	}
	return err
}

func (c *Client) CreateActor(ctx context.Context, atespace, actorID, tmplNS, tmplName string) (*ateapipb.Actor, error) {
	// Substrate freezes the template's current golden snapshot at creation
	// when SourceTag is omitted. Checkpoint forks supply an explicit tag below.
	return c.createActor(ctx, atespace, actorID, tmplNS, tmplName, nil)
}

func (c *Client) CreateActorFromTag(ctx context.Context, atespace, actorID, tmplNS, tmplName, tagAtespace, tagName string) (*ateapipb.Actor, error) {
	return c.createActor(ctx, atespace, actorID, tmplNS, tmplName, &ateapipb.ObjectRef{Atespace: tagAtespace, Name: tagName})
}

func (c *Client) createActor(ctx context.Context, atespace, actorID, tmplNS, tmplName string, source *ateapipb.ObjectRef) (*ateapipb.Actor, error) {
	ctx, cancel := c.callCtx(ctx)
	defer cancel()
	resp, err := c.ControlClient.CreateActor(ctx, &ateapipb.CreateActorRequest{
		Actor: &ateapipb.Actor{
			Metadata:      &ateapipb.ResourceMetadata{Atespace: atespace, Name: actorID},
			ActorTemplate: actorRef(tmplNS, tmplName),
			SourceTag:     source,
		},
	})
	if err != nil {
		return nil, err
	}
	return resp, nil
}

func (c *Client) ResumeActor(ctx context.Context, atespace, actorID string) (*ateapipb.Actor, error) {
	ctx, cancel := c.lifecycleCallCtx(ctx)
	defer cancel()
	resp, err := c.ControlClient.ResumeActor(ctx, &ateapipb.ResumeActorRequest{Actor: actorRef(atespace, actorID)})
	if err != nil {
		return nil, err
	}
	return resp.GetActor(), nil
}

// UpdateActorTemplate repoints a suspended Actor at another ActorTemplate and
// keeps its identity, volumes, and snapshots. Substrate replaces the whole Actor
// spec, so every other field of the observed Actor is sent back unchanged. The
// observed UID and version are preconditions: a concurrent change returns
// Aborted. Substrate answers FailedPrecondition when the Actor is not SUSPENDED
// or the templates' volumes, mounts, or snapshot location differ.
func (c *Client) UpdateActorTemplate(ctx context.Context, observed *ateapipb.Actor, templateAtespace, templateName string) (*ateapipb.Actor, error) {
	ctx, cancel := c.callCtx(ctx)
	defer cancel()
	actor := proto.CloneOf(observed)
	actor.ActorTemplate = actorRef(templateAtespace, templateName)
	return c.UpdateActor(ctx, &ateapipb.UpdateActorRequest{Actor: actor})
}

func (c *Client) RevertActor(ctx context.Context, atespace, actorID string) (*ateapipb.Actor, error) {
	ctx, cancel := c.callCtx(ctx)
	defer cancel()
	resp, err := c.ControlClient.RevertActor(ctx, &ateapipb.RevertActorRequest{Actor: actorRef(atespace, actorID)})
	if err != nil {
		return nil, fmt.Errorf("failed to revert Actor %s/%s: %w", atespace, actorID, err)
	}
	return resp.GetActor(), nil
}

// SuspendActor waits for durable storage, including an upload left by an earlier
// attempt. Substrate's synchronous mode returns already-suspended Actors as-is.
func (c *Client) SuspendActor(ctx context.Context, atespace, actorID string) (*ateapipb.Actor, error) {
	ctx, cancel := c.lifecycleCallCtx(ctx)
	defer cancel()
	resp, err := c.ControlClient.SuspendActor(ctx, &ateapipb.SuspendActorRequest{
		Actor:   actorRef(atespace, actorID),
		Options: &ateapipb.SuspendOptions{Mode: ateapipb.DurabilityMode_DURABILITY_MODE_SYNCHRONOUS},
	})
	if err != nil {
		return nil, err
	}
	actor := resp.GetActor()
	uid := actor.GetMetadata().GetUid()
	generation := LatestActorSnapshot(actor).GetGeneration()
	for {
		if actor.GetMetadata().GetUid() != uid || actor.GetStatus().GetState() != ateapipb.ActorState_ACTOR_STATE_SUSPENDED || LatestActorSnapshot(actor).GetGeneration() != generation {
			return nil, fmt.Errorf("actor %s/%s changed while waiting for its durable snapshot", atespace, actorID)
		}
		snapshot := LatestActorSnapshot(actor)
		if snapshot.GetDurableSnapshot().GetState() != ateapipb.SnapshotStorageState_SNAPSHOT_STORAGE_STATE_PENDING {
			// The lifecycle owner validates fidelity and completeness; only a pending
			// upload warrants polling. Never substitute an older completed generation.
			return actor, nil
		}
		timer := time.NewTimer(250 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, fmt.Errorf("wait for Actor %s/%s durable snapshot: %w", atespace, actorID, ctx.Err())
		case <-timer.C:
		}
		next, err := c.ControlClient.GetActor(ctx, &ateapipb.GetActorRequest{Actor: actorRef(atespace, actorID)})
		if status.Code(err) == codes.Unavailable {
			continue
		}
		if err != nil {
			return nil, err
		}
		actor = next
	}
}

func (c *Client) GetTag(ctx context.Context, atespace, name string) (*ateapipb.Tag, error) {
	ctx, cancel := c.callCtx(ctx)
	defer cancel()
	return c.ControlClient.GetTag(ctx, &ateapipb.GetTagRequest{Tag: actorRef(atespace, name)})
}

func (c *Client) CreateTag(ctx context.Context, atespace, name, actorName string) (*ateapipb.Tag, error) {
	ctx, cancel := c.callCtx(ctx)
	defer cancel()
	return c.ControlClient.CreateTag(ctx, &ateapipb.CreateTagRequest{
		Tag: &ateapipb.Tag{
			Metadata:    &ateapipb.ResourceMetadata{Atespace: atespace, Name: name},
			SourceActor: actorRef(atespace, actorName),
			Scope:       ateapipb.TagScope_TAG_SCOPE_ATESPACE,
		},
	})
}

func (c *Client) DeleteTag(ctx context.Context, atespace, name, uid string) error {
	ctx, cancel := c.callCtx(ctx)
	defer cancel()
	_, err := c.ControlClient.DeleteTag(ctx, &ateapipb.DeleteTagRequest{
		Tag:     actorRef(atespace, name),
		Options: &ateapipb.DeleteOptions{Uid: uid},
	})
	return err
}

// ActorName is the stable private Actor identity for a Session.
func ActorName(sessionID string) string { return "session-" + strings.ToLower(sessionID) }

func (c *Client) DeleteActor(ctx context.Context, atespace, actorID, uid string) error {
	ctx, cancel := c.callCtx(ctx)
	defer cancel()
	_, err := c.ControlClient.DeleteActor(ctx, &ateapipb.DeleteActorRequest{
		Actor: actorRef(atespace, actorID), Options: &ateapipb.DeleteOptions{Uid: uid},
	})
	return err
}

// EnsureAtespace idempotently ensures the named atespace exists on the substrate side.
// Actors cannot be created into a nonexistent atespace (FailedPrecondition).
func (c *Client) EnsureAtespace(ctx context.Context, name string) error {
	ctx, cancel := c.callCtx(ctx)
	defer cancel()
	// Existing spaces only require scoped access, not global create permission.
	_, err := c.GetAtespace(ctx, &ateapipb.GetAtespaceRequest{
		Atespace: &ateapipb.ObjectRef{Name: name},
	})
	if err == nil {
		return nil
	}
	if status.Code(err) != codes.NotFound {
		return err
	}
	_, err = c.CreateAtespace(ctx, &ateapipb.CreateAtespaceRequest{
		Atespace: &ateapipb.Atespace{Metadata: &ateapipb.ResourceMetadata{Name: name}},
	})
	if err != nil && status.Code(err) == codes.AlreadyExists {
		return nil
	}
	return err
}
