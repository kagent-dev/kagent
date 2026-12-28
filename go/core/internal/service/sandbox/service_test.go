package sandbox

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	guestpb "github.com/agent-substrate/env/proto/ateenv/v1alpha"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
	ateapipb "go.ate.dev/substrate/api/ateapi/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
	"github.com/kagent-dev/kagent/go/api/v1alpha3"
	"github.com/kagent-dev/kagent/go/core/internal/database"
	"github.com/kagent-dev/kagent/go/core/internal/dbtest"
	"github.com/kagent-dev/kagent/go/core/internal/service/serviceerrors"
	"github.com/kagent-dev/kagent/go/core/internal/substrate"
	"github.com/kagent-dev/kagent/go/core/pkg/auth"
)

type denyingGuestAuthorizer struct {
	verb     auth.Verb
	resource auth.Resource
}

var _ auth.Authorizer = (*denyingGuestAuthorizer)(nil)

func (a *denyingGuestAuthorizer) Check(_ context.Context, _ auth.Principal, verb auth.Verb, resource auth.Resource) error {
	a.verb, a.resource = verb, resource
	return errors.New("denied")
}

func TestSandboxReadFileAuthorization(t *testing.T) {
	const id = "00000000-0000-4000-8000-000000000001"
	for _, test := range []struct {
		name string
		mode uint32
		verb auth.Verb
	}{
		{"read existing file", 0, auth.VerbGet},
		{"create missing file", 0o600, auth.VerbUpdate},
	} {
		t.Run(test.name, func(t *testing.T) {
			authorizer := &denyingGuestAuthorizer{}
			service, err := NewService(Config{Authorizer: authorizer, DefaultTTL: time.Hour, MaxTTL: time.Hour})
			require.NoError(t, err)
			ctx := auth.AuthSessionTo(t.Context(), testSession("alice"))
			err = service.ReadFile(ctx, id, &guestpb.ReadFileRequest{Path: "file", Mode: test.mode}, func(*guestpb.ReadFileResponse) error {
				t.Fatal("unauthorized read returned data")
				return nil
			})
			require.True(t, serviceerrors.IsCode(err, serviceerrors.CodePermissionDenied))
			require.Equal(t, test.verb, authorizer.verb)
			require.Equal(t, auth.Resource{Type: "Sandbox", Name: id}, authorizer.resource)
		})
	}
}

func TestSandboxExpirationRejectsInvalidInterval(t *testing.T) {
	for _, interval := range []time.Duration{0, -time.Second} {
		t.Run(interval.String(), func(t *testing.T) {
			service := &Service{config: Config{ExpirationPollInterval: interval}}
			require.ErrorContains(t, service.Start(t.Context()), "interval must be positive")
		})
	}
}

type testSession string

func (s testSession) Principal() auth.Principal {
	return auth.Principal{ID: string(s)}
}

type testActors struct {
	substrate.LifecycleClient
	mu             sync.Mutex
	actor          *ateapipb.Actor
	egressRevision string
	calls          []string
	readErr        error
	mutationErr    error
	suspendStarted chan struct{}
	suspendRelease <-chan struct{}
}

func (a *testActors) GetActor(context.Context, string, string) (*ateapipb.Actor, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.readErr != nil {
		return nil, a.readErr
	}
	if a.actor == nil {
		return nil, status.Error(codes.NotFound, "missing")
	}
	return proto.CloneOf(a.actor), nil
}
func (a *testActors) CreateActor(_ context.Context, space, name, templateSpace, templateName string) (*ateapipb.Actor, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.calls = append(a.calls, "create")
	a.actor = &ateapipb.Actor{Metadata: &ateapipb.ResourceMetadata{Atespace: space, Name: name, Uid: "uid"},
		ActorTemplate: &ateapipb.ObjectRef{Atespace: templateSpace, Name: templateName},
		Status:        &ateapipb.ActorStatus{State: ateapipb.ActorState_ACTOR_STATE_SUSPENDED}}
	return proto.CloneOf(a.actor), a.mutationErr
}
func (a *testActors) CheckActorEgressPolicy(context.Context, string, string) error { return nil }
func (a *testActors) EnsureActorEgressPolicy(_ context.Context, _, _ string, revision string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.calls = append(a.calls, "policy")
	a.egressRevision = revision
	return a.mutationErr
}
func (a *testActors) ResumeActor(context.Context, string, string) (*ateapipb.Actor, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.calls = append(a.calls, "resume")
	a.actor.Status.State = ateapipb.ActorState_ACTOR_STATE_RUNNING
	return proto.CloneOf(a.actor), a.mutationErr
}
func (a *testActors) SuspendActor(context.Context, string, string) (*ateapipb.Actor, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.suspendStarted != nil {
		close(a.suspendStarted)
		a.suspendStarted = nil
		<-a.suspendRelease
	}
	a.calls = append(a.calls, "suspend")
	a.actor.Status.State = ateapipb.ActorState_ACTOR_STATE_SUSPENDED
	a.actor.Status.Snapshots = []*ateapipb.Snapshot{{Generation: 1, Fidelity: ateapipb.SnapshotFidelity_SNAPSHOT_FIDELITY_VOLUMES, DurableSnapshot: &ateapipb.SnapshotStorage{State: ateapipb.SnapshotStorageState_SNAPSHOT_STORAGE_STATE_COMPLETED, Object: &ateapipb.ObjectSnapshot{SnapshotUri: "s3://snapshots/sandbox"}}}}
	return proto.CloneOf(a.actor), a.mutationErr
}
func (a *testActors) DeleteActor(context.Context, string, string, string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.calls = append(a.calls, "delete")
	a.actor = nil
	return a.mutationErr
}

func (a *testActors) observedCalls() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.calls)
}

func startWorker(t *testing.T, service *Service) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- service.Start(ctx) }()
	t.Cleanup(func() { cancel(); require.NoError(t, <-done) })
}

func serviceFixture(t *testing.T) (*Service, context.Context, *testActors) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.WithoutCancel(t.Context()))
	t.Cleanup(cancel)
	conn, cleanup, err := dbtest.Start(ctx)
	require.NoError(t, err)
	t.Cleanup(cleanup)
	require.NoError(t, dbtest.Migrate(conn, false))
	pool, err := pgxpool.New(t.Context(), conn)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	store := database.NewClient(pool, "public")
	upsertErr := store.UpsertSandboxTemplateDefinition(ctx, database.SandboxTemplateDefinition{Namespace: "team-a", SandboxTemplateName: "scratch", SandboxTemplateUID: "template-uid", DesiredRevision: "revision"})
	require.NoError(t, upsertErr)
	_, err = store.RecordSandboxRevision(ctx, database.SandboxRevision{
		RuntimeArtifact:     database.RuntimeArtifact{Revision: "revision", Kind: "sandbox", Namespace: "team-a", ActorTemplateAtespace: "team-a", ActorTemplateName: "revision", ActorTemplateUID: "revision-uid"},
		SandboxTemplateName: "scratch", SandboxTemplateUID: "template-uid", SourceSnapshot: []byte("{}"),
	}, database.RecordRevisionOptions{Ready: true})
	require.NoError(t, err)
	scheme := runtime.NewScheme()
	require.NoError(t, v1alpha3.AddToScheme(scheme))
	kube := fake.NewClientBuilder().WithScheme(scheme).WithObjects(&v1alpha3.SandboxTemplate{
		ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "scratch", UID: "template-uid"},
	}).Build()
	actors := &testActors{}
	service, err := NewService(Config{Store: store, Kube: kube, Authorizer: auth.NoopAuthorizer{}, Actors: actors,
		DefaultTTL: time.Hour, MaxTTL: 24 * time.Hour, ExpirationPollInterval: time.Second})
	require.NoError(t, err)
	return service, auth.AuthSessionTo(t.Context(), testSession("alice")), actors
}

func createRequest() *apiv1.CreateSandboxRequest {
	return &apiv1.CreateSandboxRequest{SandboxTemplate: &apiv1.ResourceReference{Namespace: "team-a", Name: "scratch"}, RequestId: "create"}
}

func TestSandboxLifecycleClientRetriesAfterRestart(t *testing.T) {
	for _, name := range []string{"create", "suspend", "resume", "delete"} {
		t.Run(name, func(t *testing.T) {
			service, ctx, actors := serviceFixture(t)
			var instance *apiv1.Sandbox
			if name != "create" {
				var err error
				instance, err = service.Create(ctx, createRequest())
				require.NoError(t, err, "creation must work without a background worker")
				if name == "resume" || name == "delete" {
					_, err = service.Suspend(ctx, instance.Id)
					require.NoError(t, err)
				}
			}
			call := func(s *Service) (*apiv1.Sandbox, error) {
				switch name {
				case "suspend":
					return s.Suspend(ctx, instance.Id)
				case "resume":
					return s.Resume(ctx, instance.Id)
				case "delete":
					return s.Delete(ctx, instance.Id)
				default:
					return s.Create(ctx, createRequest())
				}
			}
			actors.mutationErr = status.Error(codes.Unavailable, "response lost after effect")
			_, err := call(service)
			require.Equal(t, codes.Unavailable, status.Code(err))
			listed, err := service.List(ctx, &apiv1.ListSandboxesRequest{})
			require.NoError(t, err)
			require.Len(t, listed.Sandboxes, 1)
			instance = listed.Sandboxes[0]
			pending, err := service.config.Store.GetSandboxOperation(ctx, instance.Id)
			require.NoError(t, err)
			require.NotEqual(t, apiv1.RuntimeOperation_RUNTIME_OPERATION_NONE, pending.Instance.Operation)
			restarted, err := NewService(service.config)
			require.NoError(t, err)
			actors.mutationErr = nil
			result, err := call(restarted)
			require.NoError(t, err)
			require.Equal(t, apiv1.RuntimeOperation_RUNTIME_OPERATION_NONE, result.Operation)
			wanted := apiv1.RuntimeState_RUNTIME_STATE_READY
			if name == "suspend" {
				wanted = apiv1.RuntimeState_RUNTIME_STATE_SUSPENDED
			}
			if name == "delete" {
				wanted = apiv1.RuntimeState_RUNTIME_STATE_DELETED
			}
			require.Equal(t, wanted, result.State)
			completed, err := service.config.Store.GetSandboxOperation(ctx, instance.Id)
			require.NoError(t, err)
			require.Equal(t, pending.ID, completed.ID, "retry continues the same operation")
			count := 0
			for _, call := range actors.observedCalls() {
				if call == "create" {
					count++
				}
			}
			require.Equal(t, 1, count, "retry must preserve the original Actor and files")
			require.NotEmpty(t, actors.egressRevision)
		})
	}
}

func TestSandboxPreparationFailureRequiresClientRetry(t *testing.T) {
	service, ctx, actors := serviceFixture(t)
	actors.readErr = errors.New("temporary lookup failure")
	_, err := service.Create(ctx, createRequest())
	require.Error(t, err)
	require.Empty(t, actors.observedCalls())
	actors.readErr = nil
	startWorker(t, service)
	require.Never(t, func() bool { return len(actors.observedCalls()) != 0 }, 1200*time.Millisecond, 20*time.Millisecond,
		"the expiration worker must not retry ordinary lifecycle work")
	current, err := service.Create(ctx, createRequest())
	require.NoError(t, err)
	require.Equal(t, apiv1.RuntimeState_RUNTIME_STATE_READY, current.State)
	require.Equal(t, []string{"create", "policy", "resume"}, actors.observedCalls())
}

func TestExpirationCleansUpIncompleteCreation(t *testing.T) {
	service, ctx, actors := serviceFixture(t)
	service.config.DefaultTTL = time.Second
	actors.mutationErr = status.Error(codes.Unavailable, "creation response lost")
	_, err := service.Create(ctx, createRequest())
	require.Error(t, err)
	listed, err := service.List(ctx, &apiv1.ListSandboxesRequest{})
	require.NoError(t, err)
	require.Len(t, listed.Sandboxes, 1)
	instance := listed.Sandboxes[0]
	original, err := service.config.Store.GetSandboxOperation(ctx, instance.Id)
	require.NoError(t, err)
	actors.mutationErr = nil
	startWorker(t, service)
	require.Eventually(t, func() bool {
		current, err := service.Get(ctx, instance.Id)
		return err == nil && current.State == apiv1.RuntimeState_RUNTIME_STATE_DELETED
	}, 5*time.Second, 20*time.Millisecond)
	_, err = service.config.Store.FinishSandboxOperation(ctx, instance.Id, original.ID, original.ExecutorID, "")
	require.ErrorIs(t, err, database.ErrConflict, "expired generation cannot publish success")
	require.Contains(t, actors.observedCalls(), "delete")
}

func TestSandboxConflictingRequestCanRetryAfterActiveAttempt(t *testing.T) {
	service, ctx, actors := serviceFixture(t)
	instance, err := service.Create(ctx, createRequest())
	require.NoError(t, err)
	started, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	t.Cleanup(unblock)
	actors.mu.Lock()
	actors.suspendStarted, actors.suspendRelease = started, release
	actors.mu.Unlock()
	suspended := make(chan error, 1)
	go func() { _, err := service.Suspend(ctx, instance.Id); suspended <- err }()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("suspend did not reach Substrate")
	}
	_, err = service.Resume(ctx, instance.Id)
	require.ErrorIs(t, err, database.ErrConflict)
	unblock()
	require.NoError(t, <-suspended)
	current, err := service.Resume(ctx, instance.Id)
	require.NoError(t, err)
	require.Equal(t, apiv1.RuntimeState_RUNTIME_STATE_READY, current.State)
	require.Equal(t, apiv1.RuntimeOperation_RUNTIME_OPERATION_NONE, current.Operation)
	require.Equal(t, []string{"create", "policy", "resume", "suspend", "policy", "resume"}, actors.observedCalls())
}

func TestSandboxResolvesCurrentGrantsBeforeResume(t *testing.T) {
	service, ctx, actors := serviceFixture(t)
	revision := database.SandboxRevision{
		RuntimeArtifact:     database.RuntimeArtifact{Revision: "policy-revision", Kind: "sandbox", Namespace: "team-a", ActorTemplateAtespace: "team-a", ActorTemplateName: "policy-runtime", ActorTemplateUID: "policy-runtime-uid"},
		SandboxTemplateName: "scratch", SandboxTemplateUID: "template-uid", SourceSnapshot: []byte("{}"),
	}
	store := service.config.Store
	upsertErr := store.UpsertSandboxTemplateDefinition(ctx, database.SandboxTemplateDefinition{Namespace: "team-a", SandboxTemplateName: "scratch", SandboxTemplateUID: "template-uid", DesiredRevision: revision.Revision})
	require.NoError(t, upsertErr)
	_, err := store.RecordSandboxRevision(ctx, revision, database.RecordRevisionOptions{Ready: true})
	require.NoError(t, err)
	instance, err := service.Create(ctx, createRequest())
	require.NoError(t, err)
	require.Equal(t, revision.Revision, instance.PreparedRevision)
	require.Equal(t, revision.Revision, actors.egressRevision)
	calls := actors.observedCalls()
	require.Less(t, slices.Index(calls, "policy"), slices.Index(calls, "resume"))
	require.Contains(t, calls, "policy")
}

type templateDenyingAuthorizer struct {
	templates []auth.Resource
	verbs     []auth.Verb
}

var _ auth.Authorizer = (*templateDenyingAuthorizer)(nil)

func (a *templateDenyingAuthorizer) Check(_ context.Context, _ auth.Principal, verb auth.Verb, resource auth.Resource) error {
	if resource.Type == v1alpha3.SandboxTemplateKind {
		a.templates = append(a.templates, resource)
		a.verbs = append(a.verbs, verb)
		return errors.New("template denied")
	}
	return nil
}

func TestSandboxCreateRejectsDeniedTemplateBeforePersistence(t *testing.T) {
	for _, test := range []struct {
		name    string
		objects []client.Object
	}{
		{name: "existing template", objects: []client.Object{&v1alpha3.SandboxTemplate{
			ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "scratch"},
		}}},
		{name: "missing template on retry"},
	} {
		t.Run(test.name, func(t *testing.T) {
			scheme := runtime.NewScheme()
			require.NoError(t, v1alpha3.AddToScheme(scheme))
			authorizer := &templateDenyingAuthorizer{}
			// Missing store and actor dependencies make any persistence or runtime
			// work fail the test. Denial must precede both, even when a repeated
			// request names a template that no longer exists in Kubernetes.
			service := &Service{config: Config{
				Kube:       fake.NewClientBuilder().WithScheme(scheme).WithObjects(test.objects...).Build(),
				Authorizer: authorizer,
			}}
			ctx := auth.AuthSessionTo(t.Context(), testSession("alice"))
			request := createRequest()
			for range 2 {
				instance, err := service.Create(ctx, request)
				require.Nil(t, instance)
				require.True(t, serviceerrors.IsCode(err, serviceerrors.CodePermissionDenied))
				require.Equal(t, "SandboxTemplate access denied", serviceerrors.MessageOf(err))
			}
			require.Equal(t, []auth.Resource{
				{Type: v1alpha3.SandboxTemplateKind, Namespace: "team-a", Name: "scratch"},
				{Type: v1alpha3.SandboxTemplateKind, Namespace: "team-a", Name: "scratch"},
			}, authorizer.templates)
			require.Equal(t, []auth.Verb{auth.VerbGet, auth.VerbGet}, authorizer.verbs)
		})
	}
}

type sandboxOperationPolicy struct {
	readOnly bool
	deny     bool
	verb     auth.Verb
	resource auth.Resource
}

func (p *sandboxOperationPolicy) Check(_ context.Context, _ auth.Principal, verb auth.Verb, resource auth.Resource) error {
	p.verb, p.resource = verb, resource
	if p.deny || (p.readOnly && verb != auth.VerbGet && verb != auth.VerbList) {
		return errors.New("denied")
	}
	return nil
}
func sandboxOperations(id string) []struct {
	name string
	verb auth.Verb
	call func(context.Context, *Service) error
} {
	return []struct {
		name string
		verb auth.Verb
		call func(context.Context, *Service) error
	}{
		{"get", auth.VerbGet, func(ctx context.Context, s *Service) error { _, err := s.Get(ctx, id); return err }},
		{"list", auth.VerbList, func(ctx context.Context, s *Service) error {
			_, err := s.List(ctx, &apiv1.ListSandboxesRequest{})
			return err
		}},
		{"create", auth.VerbCreate, func(ctx context.Context, s *Service) error { _, err := s.Create(ctx, createRequest()); return err }},
		{"suspend", auth.VerbUpdate, func(ctx context.Context, s *Service) error { _, err := s.Suspend(ctx, id); return err }},
		{"resume", auth.VerbUpdate, func(ctx context.Context, s *Service) error { _, err := s.Resume(ctx, id); return err }},
		{"delete", auth.VerbDelete, func(ctx context.Context, s *Service) error { _, err := s.Delete(ctx, id); return err }},
		{"start process", auth.VerbUpdate, func(ctx context.Context, s *Service) error {
			_, err := s.StartProcess(ctx, id, &guestpb.StartProcessRequest{})
			return err
		}},
		{"get process", auth.VerbGet, func(ctx context.Context, s *Service) error {
			_, err := s.GetProcess(ctx, id, &guestpb.GetProcessRequest{})
			return err
		}},
		{"signal process", auth.VerbUpdate, func(ctx context.Context, s *Service) error {
			_, err := s.SignalProcess(ctx, id, &guestpb.SignalProcessRequest{})
			return err
		}},
		{"stream outputs", auth.VerbGet, func(ctx context.Context, s *Service) error {
			return s.StreamProcessOutput(ctx, id, &guestpb.StreamProcessOutputRequest{}, func(*guestpb.ProcessOutput) error { panic("denied output") })
		}},
		{"read file", auth.VerbGet, func(ctx context.Context, s *Service) error {
			return s.ReadFile(ctx, id, &guestpb.ReadFileRequest{}, func(*guestpb.ReadFileResponse) error { panic("denied file") })
		}},
		{"write file", auth.VerbUpdate, func(ctx context.Context, s *Service) error {
			_, err := s.WriteFile(ctx, id, func() (*guestpb.WriteFileRequest, error) { panic("denied input") })
			return err
		}},
		{"resolve tunnel", auth.VerbUpdate, func(ctx context.Context, s *Service) error {
			_, err := s.ResolveTunnel(ctx, id)
			return err
		}},
	}
}
func TestSandboxChecksEveryOperationBeforeStorageOrGuest(t *testing.T) {
	id := "11111111-1111-4111-8111-111111111111"
	for _, op := range sandboxOperations(id) {
		t.Run(op.name, func(t *testing.T) {
			policy := &sandboxOperationPolicy{deny: true}
			svc := &Service{config: Config{Authorizer: policy}}
			ctx := auth.AuthSessionTo(t.Context(), testSession("alice"))
			require.True(t, serviceerrors.IsCode(op.call(ctx, svc), serviceerrors.CodePermissionDenied))
			require.Equal(t, op.verb, policy.verb)
			require.Equal(t, "Sandbox", policy.resource.Type)
			shared := auth.ShareContextTo(ctx, &auth.ShareContext{SessionID: id, UserID: "alice"})
			policy.deny = false
			require.True(t, serviceerrors.IsCode(op.call(shared, svc), serviceerrors.CodePermissionDenied))
		})
	}
}
func TestSandboxOwnerIsolationAcrossLifecycleAndGuestOperations(t *testing.T) {
	svc, ctx, actors := serviceFixture(t)
	instance, err := svc.Create(ctx, createRequest())
	require.NoError(t, err)
	before := actors.observedCalls()
	other := auth.AuthSessionTo(t.Context(), testSession("bob"))
	for _, op := range sandboxOperations(instance.Id) {
		if op.name == "create" || op.name == "list" {
			continue
		}
		t.Run(op.name, func(t *testing.T) {
			require.True(t, serviceerrors.IsCode(op.call(other, svc), serviceerrors.CodeNotFound))
		})
	}
	require.Equal(t, before, actors.observedCalls())
	listed, err := svc.List(other, &apiv1.ListSandboxesRequest{})
	require.NoError(t, err)
	require.Empty(t, listed.Sandboxes)
}

func TestSandboxViewPermissionCannotMutateLifecycleOrGuest(t *testing.T) {
	svc, ctx, actors := serviceFixture(t)
	instance, err := svc.Create(ctx, createRequest())
	require.NoError(t, err)
	svc.config.Authorizer = &sandboxOperationPolicy{readOnly: true}
	before := actors.observedCalls()
	for _, op := range sandboxOperations(instance.Id) {
		if op.verb == auth.VerbGet || op.verb == auth.VerbList {
			continue
		}
		t.Run(op.name, func(t *testing.T) {
			require.True(t, serviceerrors.IsCode(op.call(ctx, svc), serviceerrors.CodePermissionDenied))
		})
	}
	require.Equal(t, before, actors.observedCalls())
}

func TestSandboxResolveTunnel(t *testing.T) {
	t.Run("Given a ready sandbox, when its owner resolves a tunnel, assert that the stored Actor and expiry are returned", func(t *testing.T) {
		svc, ctx, _ := serviceFixture(t)
		instance, err := svc.Create(ctx, createRequest())
		require.NoError(t, err)

		target, err := svc.ResolveTunnel(ctx, instance.Id)

		require.NoError(t, err)
		require.Equal(t, TunnelTarget{Atespace: "team-a", Actor: substrate.ActorName(instance.Id), ExpiresAt: instance.ExpiresAt.AsTime()}, target)
	})
	t.Run("Given a suspended sandbox, when its owner resolves a tunnel, assert that it is rejected as not ready", func(t *testing.T) {
		svc, ctx, _ := serviceFixture(t)
		instance, err := svc.Create(ctx, createRequest())
		require.NoError(t, err)
		_, err = svc.Suspend(ctx, instance.Id)
		require.NoError(t, err)

		_, err = svc.ResolveTunnel(ctx, instance.Id)

		require.True(t, serviceerrors.IsCode(err, serviceerrors.CodeFailedPrecondition))
		require.ErrorIs(t, err, ErrSandboxNotReady)
	})
	t.Run("Given a malformed ID, when a caller resolves a tunnel, assert that it is rejected before authorization", func(t *testing.T) {
		policy := &sandboxOperationPolicy{deny: true}
		svc := &Service{config: Config{Authorizer: policy}}

		_, err := svc.ResolveTunnel(auth.AuthSessionTo(t.Context(), testSession("alice")), "not-a-uuid")

		require.True(t, serviceerrors.IsCode(err, serviceerrors.CodeInvalidArgument))
		require.Empty(t, policy.verb)
	})
}

func TestSandboxRuntimeAvailability(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	scenarios := []struct {
		name    string
		state   apiv1.RuntimeState
		expires time.Time
		want    error
	}{
		{"Given a ready unexpired sandbox, when availability is checked, assert that it is available", apiv1.RuntimeState_RUNTIME_STATE_READY, now.Add(time.Minute), nil},
		{"Given a ready sandbox at its expiry, when availability is checked, assert that it is gone", apiv1.RuntimeState_RUNTIME_STATE_READY, now, ErrSandboxGone},
		{"Given a suspended expired sandbox, when availability is checked, assert that expiry wins", apiv1.RuntimeState_RUNTIME_STATE_SUSPENDED, now.Add(-time.Minute), ErrSandboxGone},
		{"Given a deleted sandbox, when availability is checked, assert that it is gone", apiv1.RuntimeState_RUNTIME_STATE_DELETED, now.Add(time.Minute), ErrSandboxGone},
		{"Given a deleting sandbox, when availability is checked, assert that it is gone", apiv1.RuntimeState_RUNTIME_STATE_DELETING, now.Add(time.Minute), ErrSandboxGone},
		{"Given a suspended sandbox, when availability is checked, assert that it is not ready", apiv1.RuntimeState_RUNTIME_STATE_SUSPENDED, now.Add(time.Minute), ErrSandboxNotReady},
		{"Given a creating sandbox, when availability is checked, assert that it is not ready", apiv1.RuntimeState_RUNTIME_STATE_CREATING, now.Add(time.Minute), ErrSandboxNotReady},
	}
	for _, scenario := range scenarios {
		t.Run(scenario.name, func(t *testing.T) {
			err := runtimeAvailability(&apiv1.Sandbox{State: scenario.state, ExpiresAt: timestamppb.New(scenario.expires)}, now)

			require.Equal(t, scenario.want, err)
		})
	}
}
