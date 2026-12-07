package substrate

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
	ateapipb "go.ate.dev/substrate/api/ateapi/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

func TestClientTLSConfig(t *testing.T) {
	cfg, err := clientTLSConfig("", "")
	require.NoError(t, err)
	require.False(t, cfg.InsecureSkipVerify)
	require.Equal(t, uint16(tls.VersionTLS12), cfg.MinVersion)

	cert := newTestTLSCert(t)
	key, err := x509.MarshalPKCS8PrivateKey(cert.PrivateKey)
	require.NoError(t, err)
	bundle := append(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Certificate[0]}), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key})...)
	path := filepath.Join(t.TempDir(), "bundle.pem")
	require.NoError(t, os.WriteFile(path, bundle, 0o600))
	cfg, err = clientTLSConfig(path, path)
	require.NoError(t, err)
	require.NotNil(t, cfg.RootCAs)
	loaded, err := cfg.GetClientCertificate(&tls.CertificateRequestInfo{})
	require.NoError(t, err)
	require.NotEmpty(t, loaded.Certificate)
}

func TestDial_verifiedTLSReachesReady(t *testing.T) {
	cert := newTestTLSCert(t)
	caFile := filepath.Join(t.TempDir(), "ca.pem")
	require.NoError(t, os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Certificate[0]}), 0o600))

	lis, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	srv := grpc.NewServer(grpc.Creds(credentials.NewTLS(&tls.Config{
		Certificates: []tls.Certificate{cert},
		MinVersion:   tls.VersionTLS12,
	})))
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(func() {
		srv.Stop()
		_ = lis.Close()
	})

	c, err := Dial(context.Background(), Config{
		AteAPIEndpoint: lis.Addr().String(),
		CAFile:         caFile,
		DialTimeout:    2 * time.Second,
	})
	require.NoError(t, err)
	require.NoError(t, c.Close())
}

func TestEnsureAtespace(t *testing.T) {
	notFound := status.Error(codes.NotFound, "space missing")
	denied := status.Error(codes.PermissionDenied, "access denied")
	internal := status.Error(codes.Internal, "boom")
	dialError := errors.New("dial failed")
	for _, tt := range []struct {
		name       string
		getErr     error
		createErr  error
		wantErr    error
		wantCreate bool
	}{
		{name: "existing space needs no create"},
		{name: "missing space is created", getErr: notFound, wantCreate: true},
		{name: "concurrent creation succeeds", getErr: notFound, createErr: status.Error(codes.AlreadyExists, "exists"), wantCreate: true},
		{name: "denied read does not create", getErr: denied, wantErr: denied},
		{name: "failed read does not create", getErr: dialError, wantErr: dialError},
		{name: "create failure propagates", getErr: notFound, createErr: internal, wantErr: internal, wantCreate: true},
		{name: "non grpc create failure propagates", getErr: notFound, createErr: dialError, wantErr: dialError, wantCreate: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			fake := &createAtespaceFake{getErr: tt.getErr, err: tt.createErr}
			c := &Client{ControlClient: fake}
			err := c.EnsureAtespace(context.Background(), "kagent")
			if tt.wantErr == nil {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, tt.wantErr)
			}
			require.Equal(t, "kagent", fake.getName)
			if tt.wantCreate {
				require.Equal(t, "kagent", fake.lastName)
			} else {
				require.Empty(t, fake.lastName)
			}
		})
	}
}

// createAtespaceFake captures space lookup and creation requests.
type createAtespaceFake struct {
	ateapipb.ControlClient
	getName  string
	getErr   error
	lastName string
	err      error
}

func (f *createAtespaceFake) GetAtespace(_ context.Context, in *ateapipb.GetAtespaceRequest, _ ...grpc.CallOption) (*ateapipb.Atespace, error) {
	f.getName = in.GetAtespace().GetName()
	if f.getErr != nil {
		return nil, f.getErr
	}
	return &ateapipb.Atespace{Metadata: &ateapipb.ResourceMetadata{Name: f.getName}}, nil
}

type createActorFake struct {
	ateapipb.ControlClient
	actor *ateapipb.Actor
}

type createActorTemplateFake struct {
	ateapipb.ControlClient
	metadata metadata.MD
}

func (f *createActorTemplateFake) CreateActorTemplate(ctx context.Context, request *ateapipb.CreateActorTemplateRequest, _ ...grpc.CallOption) (*ateapipb.ActorTemplate, error) {
	f.metadata, _ = metadata.FromOutgoingContext(ctx)
	return request.GetActorTemplate(), nil
}

func TestCreateActorTemplateOptsIntoSnapshotLocationPreview(t *testing.T) {
	fake := &createActorTemplateFake{}
	client := &Client{ControlClient: fake}
	ctx := metadata.AppendToOutgoingContext(t.Context(), "trace-id", "existing")
	template := &ateapipb.ActorTemplate{SnapshotConfig: &ateapipb.SnapshotConfig{StorageLocation: "gs://snapshots/"}}
	created, err := client.CreateActorTemplate(ctx, template)
	require.NoError(t, err)
	require.Equal(t, template, created)
	require.Equal(t, []string{"true"}, fake.metadata.Get("ate-preview-allowed"))
	require.Equal(t, []string{"existing"}, fake.metadata.Get("trace-id"))
}

type listActorTemplatesFake struct {
	ateapipb.ControlClient
	pageTokens []string
}

type deleteActorTemplateFake struct {
	ateapipb.ControlClient
	template *ateapipb.ObjectRef
	options  *ateapipb.DeleteOptions
	actor    *ateapipb.DeleteActorRequest
}

func (f *createActorFake) CreateActor(_ context.Context, in *ateapipb.CreateActorRequest, _ ...grpc.CallOption) (*ateapipb.Actor, error) {
	f.actor = in.GetActor()
	return f.actor, nil
}

func TestCreateActorUsesTemplateDefault(t *testing.T) {
	fake := &createActorFake{}
	client := &Client{ControlClient: fake, cfg: Config{CallTimeout: time.Second}}
	_, err := client.CreateActor(t.Context(), "team-a", "actor", "team-a", "template")
	require.NoError(t, err)
	require.Equal(t, &ateapipb.ObjectRef{Atespace: "team-a", Name: "template"}, fake.actor.GetActorTemplate())
	require.Nil(t, fake.actor.GetSourceTag(), "Substrate selects the template's golden snapshot")
}

func TestCreateActorFromTagUsesCheckpoint(t *testing.T) {
	fake := &createActorFake{}
	client := &Client{ControlClient: fake, cfg: Config{CallTimeout: time.Second}}
	_, err := client.CreateActorFromTag(t.Context(), "team-a", "fork", "team-a", "template", "team-a", "checkpoint")
	require.NoError(t, err)
	require.Equal(t, &ateapipb.ObjectRef{Atespace: "team-a", Name: "template"}, fake.actor.GetActorTemplate())
	require.Equal(t, &ateapipb.ObjectRef{Atespace: "team-a", Name: "checkpoint"}, fake.actor.GetSourceTag())
}

func (f *listActorTemplatesFake) ListActorTemplates(_ context.Context, in *ateapipb.ListActorTemplatesRequest, _ ...grpc.CallOption) (*ateapipb.ListActorTemplatesResponse, error) {
	f.pageTokens = append(f.pageTokens, in.GetOptions().GetPageToken())
	name := "first"
	next := "next"
	if in.GetOptions().GetPageToken() != "" {
		name = "second"
		next = ""
	}
	return &ateapipb.ListActorTemplatesResponse{
		ActorTemplates: []*ateapipb.ActorTemplate{{Metadata: &ateapipb.ResourceMetadata{Atespace: in.GetAtespace(), Name: name}}},
		NextPageToken:  next,
	}, nil
}

func TestListActorTemplatesFollowsPagination(t *testing.T) {
	fake := &listActorTemplatesFake{}
	client := &Client{ControlClient: fake, cfg: Config{CallTimeout: time.Second}}
	templates, err := client.ListActorTemplates(t.Context(), "team-a")
	require.NoError(t, err)
	require.Equal(t, []string{"first", "second"}, []string{templates[0].GetMetadata().GetName(), templates[1].GetMetadata().GetName()})
	require.Equal(t, []string{"", "next"}, fake.pageTokens)
}

func (f *deleteActorTemplateFake) DeleteActorTemplate(_ context.Context, in *ateapipb.DeleteActorTemplateRequest, _ ...grpc.CallOption) (*ateapipb.ActorTemplate, error) {
	f.template = in.GetActorTemplate()
	f.options = in.GetOptions()
	return nil, status.Error(codes.NotFound, "already deleted")
}

func (f *deleteActorTemplateFake) DeleteActor(_ context.Context, in *ateapipb.DeleteActorRequest, _ ...grpc.CallOption) (*ateapipb.Actor, error) {
	f.actor = in
	return &ateapipb.Actor{}, nil
}

func TestDeleteActorTemplateRetriesNotFound(t *testing.T) {
	fake := &deleteActorTemplateFake{}
	client := &Client{ControlClient: fake, cfg: Config{CallTimeout: time.Second}}
	require.NoError(t, client.DeleteActorTemplate(t.Context(), "team-a", "template", ""))
	require.Equal(t, &ateapipb.ObjectRef{Atespace: "team-a", Name: "template"}, fake.template)
	require.Nil(t, fake.actor, "Substrate owns golden Actor cleanup")
	require.Empty(t, fake.options.GetUid(), "an unguarded delete pins no UID")
}

func TestDeleteActorTemplateSendsUIDPrecondition(t *testing.T) {
	fake := &deleteActorTemplateFake{}
	client := &Client{ControlClient: fake, cfg: Config{CallTimeout: time.Second}}
	require.NoError(t, client.DeleteActorTemplate(t.Context(), "team-a", "template", "failed-uid"))
	require.Equal(t, &ateapipb.ObjectRef{Atespace: "team-a", Name: "template"}, fake.template)
	require.Equal(t, "failed-uid", fake.options.GetUid(), "a replacement template under the same name must survive")
}

func TestDeleteActorSendsUIDPrecondition(t *testing.T) {
	fake := &deleteActorTemplateFake{}
	client := &Client{ControlClient: fake}
	require.NoError(t, client.DeleteActor(t.Context(), "team-a", "session", "original-uid"))
	require.Equal(t, "original-uid", fake.actor.GetOptions().GetUid())
	require.Equal(t, "session", fake.actor.GetActor().GetName())
}

func (f *createAtespaceFake) CreateAtespace(_ context.Context, in *ateapipb.CreateAtespaceRequest, _ ...grpc.CallOption) (*ateapipb.Atespace, error) {
	f.lastName = in.GetAtespace().GetMetadata().GetName()
	if f.err != nil {
		return nil, f.err
	}
	return &ateapipb.Atespace{Metadata: &ateapipb.ResourceMetadata{Name: f.lastName}}, nil
}

func newTestTLSCert(t *testing.T) tls.Certificate {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	template := x509.Certificate{
		SerialNumber: big.NewInt(1),
		NotBefore:    time.Now(),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, &template, &template, &key.PublicKey, key)
	require.NoError(t, err)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

// listWorkersFake pages workers the way ate-api does: one row per page, and an empty
// token on the last.
type listWorkersFake struct {
	ateapipb.ControlClient
	pageTokens []string
}

func (f *listWorkersFake) ListWorkers(_ context.Context, in *ateapipb.ListWorkersRequest, _ ...grpc.CallOption) (*ateapipb.ListWorkersResponse, error) {
	f.pageTokens = append(f.pageTokens, in.GetOptions().GetPageToken())
	name, next := "first", "next"
	if in.GetOptions().GetPageToken() != "" {
		name = "second"
		next = ""
	}
	return &ateapipb.ListWorkersResponse{
		Workers:       []*ateapipb.Worker{{WorkerPod: name}},
		NextPageToken: next,
	}, nil
}

func TestDialRetriesUntilAteAPIStarts(t *testing.T) {
	// Given an ate-api server that accepts its first connection only after a
	// dial attempt has already timed out, when the controller dials, assert
	// that it connects on a later attempt instead of failing startup.
	cert := newTestTLSCert(t)
	caFile := filepath.Join(t.TempDir(), "ca.pem")
	require.NoError(t, os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Certificate[0]}), 0o600))

	lis, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	srv := grpc.NewServer(grpc.Creds(credentials.NewTLS(&tls.Config{
		Certificates: []tls.Certificate{cert},
		MinVersion:   tls.VersionTLS12,
	})))
	t.Cleanup(func() {
		srv.Stop()
		_ = lis.Close()
	})

	const serverStartDelay = 200 * time.Millisecond
	go func() {
		time.Sleep(serverStartDelay)
		_ = srv.Serve(lis)
	}()

	start := time.Now()
	client, err := Dial(t.Context(), Config{
		AteAPIEndpoint: lis.Addr().String(),
		CAFile:         caFile,
		DialTimeout:    50 * time.Millisecond,
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.Close() })

	require.GreaterOrEqual(t, time.Since(start), serverStartDelay)
}

func TestDialRetriesUntilTheStartupBudgetEnds(t *testing.T) {
	// Given a startup context that outlives the retry budget, when ate-api is
	// never reachable, assert that dialing retries and then reports both the
	// budget expiry and the last connection failure.
	synctest.Test(t, func(t *testing.T) {
		attempts := 0
		err := dialWithRetry(t.Context(), func(context.Context) error {
			attempts++
			return errors.New("connection refused")
		})

		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.ErrorContains(t, err, "connection refused")
		require.GreaterOrEqual(t, attempts, 2)
	})
}

func TestDialStopsRetryingOnceAteAPIIsReady(t *testing.T) {
	// Given a server that refuses the first two attempts, when dialing, assert
	// that it succeeds on the third attempt and does not retry further.
	synctest.Test(t, func(t *testing.T) {
		attempts := 0
		err := dialWithRetry(t.Context(), func(context.Context) error {
			attempts++
			if attempts < 3 {
				return errors.New("connection refused")
			}
			return nil
		})

		require.NoError(t, err)
		require.Equal(t, 3, attempts)
	})
}

func TestDialStopsRetryingWhenTheContextEnds(t *testing.T) {
	// Given a startup context that is canceled during the first attempt, when
	// ate-api is unreachable, assert that dialing returns immediately instead
	// of waiting out the startup budget.
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	attempts := 0
	err := dialWithRetry(ctx, func(context.Context) error {
		attempts++
		cancel()
		return errors.New("connection refused")
	})

	require.ErrorIs(t, err, context.Canceled)
	require.ErrorContains(t, err, "connection refused")
	require.Equal(t, 1, attempts)
}

func TestListWorkersPageReturnsOnePageAndItsToken(t *testing.T) {
	fake := &listWorkersFake{}
	client := &Client{ControlClient: fake, cfg: Config{CallTimeout: time.Second}}

	workers, next, err := client.ListWorkersPage(t.Context(), 25, "")
	require.NoError(t, err)
	require.Len(t, workers, 1)
	require.Equal(t, "next", next)
	require.Equal(t, []string{""}, fake.pageTokens)
}

// listActorsFake records what each page was asked for, so a caller that drops the page
// size or re-reads page one is visible.
type listActorsFake struct {
	ateapipb.ControlClient
	requests []*ateapipb.ListActorsRequest
}

func (f *listActorsFake) ListActors(_ context.Context, in *ateapipb.ListActorsRequest, _ ...grpc.CallOption) (*ateapipb.ListActorsResponse, error) {
	f.requests = append(f.requests, in)
	name, next := "first", "next"
	if in.GetOptions().GetPageToken() != "" {
		name = "second"
		next = ""
	}
	return &ateapipb.ListActorsResponse{
		Actors:        []*ateapipb.Actor{{Metadata: &ateapipb.ResourceMetadata{Name: name}}},
		NextPageToken: next,
	}, nil
}

func TestListActorsPagePassesPageSizeAndTokenThrough(t *testing.T) {
	fake := &listActorsFake{}
	client := &Client{ControlClient: fake, cfg: Config{CallTimeout: time.Second}}

	actors, next, err := client.ListActorsPage(t.Context(), "team-a", 25, "cursor")
	require.NoError(t, err)
	require.Equal(t, "second", actors[0].GetMetadata().GetName())
	require.Empty(t, next)
	require.Len(t, fake.requests, 1)
	require.Equal(t, "team-a", fake.requests[0].GetAtespace())
	require.Equal(t, int32(25), fake.requests[0].GetOptions().GetPageSize())
	require.Equal(t, "cursor", fake.requests[0].GetOptions().GetPageToken())
}

// stuckPageFake answers every request with the token it was given, which is a server
// that is not advancing.
type stuckPageFake struct {
	ateapipb.ControlClient
	reads int
}

func (f *stuckPageFake) ListActorTemplates(_ context.Context, in *ateapipb.ListActorTemplatesRequest, _ ...grpc.CallOption) (*ateapipb.ListActorTemplatesResponse, error) {
	f.reads++
	return &ateapipb.ListActorTemplatesResponse{
		ActorTemplates: []*ateapipb.ActorTemplate{{Metadata: &ateapipb.ResourceMetadata{Name: "template"}}},
		NextPageToken:  "stuck",
	}, nil
}

// A drain that follows a repeated token re-reads the same page until whatever cap sits
// above it, spending a request per attempt on a backend that is already misbehaving.
func TestListActorTemplatesRefusesAPageTokenThatDoesNotAdvance(t *testing.T) {
	fake := &stuckPageFake{}
	client := &Client{ControlClient: fake, cfg: Config{CallTimeout: time.Second}}

	_, err := client.ListActorTemplates(t.Context(), "team-a")
	require.ErrorContains(t, err, "repeated page token")
	// Caught on the second read, where the reason is still obvious — not after
	// maxDrainPages of them.
	require.Equal(t, 2, fake.reads)
}

func TestAdvancePageTokenAllowsTheLastPageAndARealMove(t *testing.T) {
	next, err := AdvancePageToken("first", "second")
	require.NoError(t, err)
	require.Equal(t, "second", next)

	// An empty token is the last page, not a repeat, even from an empty one.
	next, err = AdvancePageToken("", "")
	require.NoError(t, err)
	require.Empty(t, next)
}

type deleteTagFake struct {
	ateapipb.ControlClient
	request *ateapipb.DeleteTagRequest
	err     error
}

func (f *deleteTagFake) DeleteTag(_ context.Context, request *ateapipb.DeleteTagRequest, _ ...grpc.CallOption) (*ateapipb.Tag, error) {
	f.request = request
	return nil, f.err
}

func TestDeleteTagPassesUIDPrecondition(t *testing.T) {
	for _, uid := range []string{"retained-uid", ""} {
		t.Run(uid, func(t *testing.T) {
			fake := &deleteTagFake{err: status.Error(codes.Aborted, "tag replaced")}
			client := &Client{ControlClient: fake, cfg: Config{CallTimeout: time.Second}}
			require.ErrorIs(t, client.DeleteTag(t.Context(), "team-a", "checkpoint", uid), fake.err)
			require.Equal(t, "team-a", fake.request.GetTag().GetAtespace())
			require.Equal(t, "checkpoint", fake.request.GetTag().GetName())
			require.Equal(t, uid, fake.request.GetOptions().GetUid())
		})
	}
}

type suspendActorFake struct {
	ateapipb.ControlClient
	actor   *ateapipb.Actor
	request *ateapipb.SuspendActorRequest
	get     func(context.Context) (*ateapipb.Actor, error)
}

func (f *suspendActorFake) SuspendActor(_ context.Context, request *ateapipb.SuspendActorRequest, _ ...grpc.CallOption) (*ateapipb.SuspendActorResponse, error) {
	f.request = request
	return &ateapipb.SuspendActorResponse{Actor: f.actor}, nil
}

func (f *suspendActorFake) GetActor(ctx context.Context, _ *ateapipb.GetActorRequest, _ ...grpc.CallOption) (*ateapipb.Actor, error) {
	return f.get(ctx)
}

func TestSuspendActorWaitsForLatestDurableSnapshot(t *testing.T) {
	completed := &ateapipb.Snapshot{Generation: 1, DurableSnapshot: &ateapipb.SnapshotStorage{State: ateapipb.SnapshotStorageState_SNAPSHOT_STORAGE_STATE_COMPLETED, Object: &ateapipb.ObjectSnapshot{SnapshotUri: "s3://snapshots/old"}}}
	pending := &ateapipb.Snapshot{Generation: 2, DurableSnapshot: &ateapipb.SnapshotStorage{State: ateapipb.SnapshotStorageState_SNAPSHOT_STORAGE_STATE_PENDING}}
	actor := &ateapipb.Actor{Metadata: &ateapipb.ResourceMetadata{Uid: "original"}, Status: &ateapipb.ActorStatus{State: ateapipb.ActorState_ACTOR_STATE_SUSPENDED, Snapshots: []*ateapipb.Snapshot{pending, completed}}}
	for _, test := range []struct {
		name             string
		change           func(*ateapipb.Actor)
		unavailableReads int
		readErr          error
		wantError        string
	}{
		{name: "upload completed", change: func(a *ateapipb.Actor) {
			a.Status.Snapshots[0].DurableSnapshot = &ateapipb.SnapshotStorage{State: ateapipb.SnapshotStorageState_SNAPSHOT_STORAGE_STATE_COMPLETED, Object: &ateapipb.ObjectSnapshot{SnapshotUri: "s3://snapshots/new"}}
		}},
		{name: "Given a pending upload, when a status read is unavailable, assert that suspension waits for completion", unavailableReads: 1, change: func(a *ateapipb.Actor) {
			a.Status.Snapshots[0].DurableSnapshot = &ateapipb.SnapshotStorage{State: ateapipb.SnapshotStorageState_SNAPSHOT_STORAGE_STATE_COMPLETED, Object: &ateapipb.ObjectSnapshot{SnapshotUri: "s3://snapshots/new"}}
		}},
		{name: "Given a pending upload, when a status read is denied, assert that suspension returns the error", readErr: status.Error(codes.PermissionDenied, "lookup denied"), wantError: "lookup denied"},
		{name: "actor replaced", change: func(a *ateapipb.Actor) { a.Metadata.Uid = "replacement" }, wantError: "changed"},
		{name: "actor crashed", change: func(a *ateapipb.Actor) { a.Status.State = ateapipb.ActorState_ACTOR_STATE_CRASHED }, wantError: "changed"},
		{name: "generation changed", change: func(a *ateapipb.Actor) { a.Status.Snapshots[0].Generation++ }, wantError: "changed"},
	} {
		t.Run(test.name, func(t *testing.T) {
			next := proto.CloneOf(actor)
			if test.change != nil {
				test.change(next)
			}
			reads := 0
			fake := &suspendActorFake{actor: actor, get: func(context.Context) (*ateapipb.Actor, error) {
				reads++
				if reads <= test.unavailableReads {
					return nil, status.Error(codes.Unavailable, "lookup unavailable")
				}
				return next, test.readErr
			}}
			client := &Client{ControlClient: fake, cfg: Config{CallTimeout: time.Second}}
			got, err := client.SuspendActor(t.Context(), "team", "actor")
			// Crash recovery depends on this: with no upload left in progress, a
			// revert restores the snapshot admission settled against (applyRevert).
			require.Equal(t, ateapipb.DurabilityMode_DURABILITY_MODE_SYNCHRONOUS, fake.request.GetOptions().GetMode())
			require.Equal(t, 1+test.unavailableReads, reads)
			if test.wantError != "" {
				require.ErrorContains(t, err, test.wantError)
				require.Nil(t, got)
				return
			}
			require.NoError(t, err)
			require.Equal(t, "s3://snapshots/new", SnapshotURI(LatestActorSnapshot(got)))
		})
	}
	t.Run("cancel pending upload", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		fake := &suspendActorFake{actor: actor, get: func(context.Context) (*ateapipb.Actor, error) {
			cancel()
			return nil, status.Error(codes.Unavailable, "lookup unavailable")
		}}
		client := &Client{ControlClient: fake, cfg: Config{CallTimeout: time.Second}}
		_, err := client.SuspendActor(ctx, "team", "actor")
		cancel()
		require.ErrorIs(t, err, context.Canceled)
	})
	t.Run("already durable", func(t *testing.T) {
		durable := proto.CloneOf(actor)
		durable.Status.Snapshots = []*ateapipb.Snapshot{completed}
		client := &Client{ControlClient: &suspendActorFake{actor: durable}}
		got, err := client.SuspendActor(t.Context(), "team", "actor")
		require.NoError(t, err)
		require.Same(t, durable, got)
	})
}

type resumeDeadlineFake struct {
	ateapipb.ControlClient
	remaining time.Duration
}

func (f *resumeDeadlineFake) ResumeActor(ctx context.Context, _ *ateapipb.ResumeActorRequest, _ ...grpc.CallOption) (*ateapipb.ResumeActorResponse, error) {
	deadline, _ := ctx.Deadline()
	f.remaining = time.Until(deadline)
	return &ateapipb.ResumeActorResponse{}, nil
}

func TestResumeActorHonorsCallerDeadline(t *testing.T) {
	for _, tc := range []struct {
		name     string
		caller   time.Duration
		optIn    bool
		min, max time.Duration
	}{
		{name: "Given an opted-in caller deadline, when resuming, assert that it replaces the call timeout", caller: time.Minute, optIn: true, min: 50 * time.Second, max: time.Minute},
		{name: "Given a caller deadline without opting in, when resuming, assert that the call timeout still applies", caller: time.Minute, min: 0, max: time.Second},
		{name: "Given no caller deadline, when resuming, assert that the call timeout applies", optIn: true, min: 0, max: time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := &resumeDeadlineFake{}
			client := &Client{ControlClient: fake, cfg: Config{CallTimeout: time.Second}}
			ctx := t.Context()
			if tc.caller > 0 {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, tc.caller)
				defer cancel()
			}
			if tc.optIn {
				ctx = WithCallerDeadline(ctx)
			}

			_, err := client.ResumeActor(ctx, "team-a", "session")

			require.NoError(t, err)
			require.Greater(t, fake.remaining, tc.min)
			require.LessOrEqual(t, fake.remaining, tc.max)
		})
	}
}
