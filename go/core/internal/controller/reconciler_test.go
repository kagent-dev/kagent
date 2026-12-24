package controller

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	a2apb "github.com/a2aproject/a2a-go/v2/a2apb/v1"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	ateapipb "go.ate.dev/substrate/api/ateapi/v1"
	atev1 "go.ate.dev/substrate/api/infra/k8s/ate/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"istio.io/istio/pkg/kube/krt"
	"istio.io/istio/pkg/kube/krt/krttest"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	kagentfake "github.com/kagent-dev/kagent/go/api/clientset/versioned/fake"
	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
	kagentv1alpha3 "github.com/kagent-dev/kagent/go/api/v1alpha3"
	"github.com/kagent-dev/kagent/go/core/internal/database"
	"github.com/kagent-dev/kagent/go/core/internal/dbtest"
	"github.com/kagent-dev/kagent/go/core/internal/egress"
	"github.com/kagent-dev/kagent/go/core/internal/translator"
)

func TestReconcilerPersistsPairInOrder(t *testing.T) {
	stop := make(chan struct{})
	t.Cleanup(func() { close(stop) })
	opts := krt.NewOptionsBuilder(stop, "test", nil)
	template := &kagentv1alpha3.Agent{ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "assistant", UID: "template-uid"}}
	desiredActor := &ateapipb.ActorTemplate{Metadata: &ateapipb.ResourceMetadata{Atespace: "team-a", Name: "assistant-kagent-revision"}}
	revision := &translator.Revision{ConfigJSON: []byte(`{}`), AgentCard: reconciliationTestCard("assistant")}
	revision.AgentCard.ProtoReflect().SetUnknown(protowire.AppendString(protowire.AppendTag(nil, 1000, protowire.BytesType), "future"))
	revisionID, err := revision.Digest()
	if err != nil {
		t.Fatal(err)
	}
	bundle, err := revision.BootstrapBundle(revisionID)
	require.NoError(t, err)
	state := AgentReconciliation{
		Agent:  template,
		Target: &compiledTarget{Revision: *revision, RevisionID: revisionID, ActorTemplate: desiredActor, Bootstrap: bundle},
	}
	reconciliations := krt.NewMutableCollection(nil, []AgentReconciliation{state}, opts.WithName("Reconciliations")...)
	status := kagentv1alpha3.AgentStatus{ObservedGeneration: 1, Conditions: []metav1.Condition{{Type: kagentv1alpha3.AgentConditionReady, Status: metav1.ConditionFalse}}}
	mock := krttest.NewMock(t, []any{
		template,
		krt.ObjectWithStatus[*kagentv1alpha3.Agent, kagentv1alpha3.AgentStatus]{Obj: template, Status: status},
	})
	statuses := krttest.GetMockCollection[krt.ObjectWithStatus[*kagentv1alpha3.Agent, kagentv1alpha3.AgentStatus]](mock)
	store := &fakeRuntimeRevisionStore{}
	templates := &fakeActorTemplates{}
	statusClient := kagentfake.NewSimpleClientset(template.DeepCopy()).ApiV1alpha3()
	reconciler := &Reconciler{
		collections: Collections{
			Agents:                   krttest.GetMockCollection[*kagentv1alpha3.Agent](mock),
			AgentRuntimeObservations: krt.NewMutableCollection[AgentRuntimeObservation](nil, nil, opts.WithName("AgentRuntimeObservations")...),
			Reconciliations:          reconciliations.AsCollection(), AgentStatuses: statuses,
		},
		templates: templates, store: store, status: statusClient,
	}

	if err := reconciler.reconcileAgent(context.Background(), state.ResourceName()); err != nil {
		t.Fatal(err)
	}
	if store.pair == nil {
		t.Fatal("pair was not stored")
	}
	created := templates.template
	if created == nil {
		t.Fatal("ActorTemplate was not created")
	}
	if store.revision == nil || store.markedSuccessful {
		t.Fatal("pending revision was not stored correctly")
	}

	require.True(t, proto.Equal(revision.AgentCard, store.revision.AgentCard))

	templates.template = proto.CloneOf(created)
	templates.template.Status = &ateapipb.ActorTemplateStatus{GoldenSnapshotStatus: &ateapipb.GoldenSnapshotStatus{GoldenTag: &ateapipb.ObjectRef{Atespace: "ate-golden", Name: "golden"}}}
	writeErr := errors.New("database unavailable")
	store.revisionErr = writeErr
	require.ErrorIs(t, reconciler.reconcileAgent(t.Context(), state.ResourceName()), writeErr)
	pending := reconciler.collections.AgentRuntimeObservations.GetKey(state.ResourceName())
	require.NotNil(t, pending)
	require.False(t, pending.Golden.ready(), "Ready must not be published before the database write succeeds")
	store.revisionErr = nil
	if err := reconciler.reconcileAgent(context.Background(), state.ResourceName()); err != nil {
		t.Fatal(err)
	}
	if store.revision == nil || !store.markedSuccessful {
		t.Fatal("ready revision was not stored and marked successful")
	}
	require.Empty(t, store.retired, "active pairs must be replaced atomically by the store")
	observed := reconciler.collections.AgentRuntimeObservations.GetKey(state.ResourceName())
	require.True(t, observed.Golden.ready())

	if err := reconciler.reconcileAgentStatus(context.Background(), "team-a/assistant"); err != nil {
		t.Fatal(err)
	}
	statusWrite, err := statusClient.Agents(template.Namespace).Get(context.Background(), template.Name, metav1.GetOptions{})
	if err != nil || statusWrite.Status.Conditions[0].LastTransitionTime.IsZero() {
		t.Fatal("desired status was not written with a transition time")
	}

	// A fresh reconciler must clean up observations without remembering earlier calls.
	reconciler = &Reconciler{collections: reconciler.collections, templates: templates, store: store, status: statusClient}
	nextTarget := *state.Target
	state.Target = &nextTarget
	state.Target.ActorTemplate = proto.CloneOf(state.Target.ActorTemplate)
	state.Target.ActorTemplate.Metadata.Name = "assistant-next-revision"
	state.Target.Revision = translator.Revision{ConfigJSON: []byte(`{}`), AgentCard: reconciliationTestCard("updated assistant")}
	state.Target.RevisionID, err = state.Target.Revision.Digest()
	require.NoError(t, err)
	state.Target.Bootstrap, err = state.Target.Revision.BootstrapBundle(state.Target.RevisionID)
	require.NoError(t, err)
	templates.template = nil
	reconciliations.UpdateObject(state)
	require.NoError(t, reconciler.reconcileAgent(t.Context(), state.ResourceName()))
	require.Equal(t, state.Target.RevisionID, reconciler.collections.AgentRuntimeObservations.GetKey(state.ResourceName()).RevisionID, "a new revision must replace the previous observation without waiting for GC")
	require.Len(t, reconciler.collections.AgentRuntimeObservations.List(), 1)

	reconciliations.DeleteObject(state.ResourceName())
	if err := reconciler.reconcileAgent(context.Background(), state.ResourceName()); err != nil {
		t.Fatal(err)
	}
	require.Empty(t, reconciler.collections.AgentRuntimeObservations.List(), "pair retirement must release its observation without waiting for GC")
	if store.retired != state.ResourceName() {
		t.Fatalf("retired pair = %q, want %q", store.retired, state.ResourceName())
	}
}

func TestRuntimeRevisionGCCollectsRetiredRevisions(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping database test in short mode")
	}
	for _, test := range []struct {
		name               string
		deletedBeforeError bool
		finalizeFailure    bool
	}{
		{name: "compute deletion failed"},
		{name: "compute deletion succeeded but response lost", deletedBeforeError: true},
		{name: "compute deletion succeeded but database finalization failed", finalizeFailure: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := t.Context()
			dsn := dbtest.StartT(ctx, t)
			dbtest.MigrateT(t, dsn, false)
			pool, err := database.Connect(ctx, &database.PostgresConfig{Pool: dbtest.PoolConfig(dsn)})
			require.NoError(t, err)
			t.Cleanup(pool.Close)
			store := database.NewClient(pool, "public")
			opts := krt.NewOptionsBuilder(ctx.Done(), "test", nil)
			states := krt.NewMutableCollection[AgentReconciliation](nil, nil, opts.WithName("Reconciliations")...)
			templates := &fakeActorTemplates{}
			reconciler := &Reconciler{
				collections: Collections{
					AgentRuntimeObservations: krt.NewMutableCollection[AgentRuntimeObservation](nil, nil, opts.WithName("AgentRuntimeObservations")...),
					Reconciliations:          states.AsCollection(),
				},
				templates: templates, store: store,
			}
			revision := &translator.Revision{
				ConfigJSON: []byte(`{}`), AgentCard: reconciliationTestCard("assistant"), Provenance: []byte("{}"), EgressDestinations: []string{},
			}
			id, err := revision.Digest()
			require.NoError(t, err)
			desired := &ateapipb.ActorTemplate{Metadata: &ateapipb.ResourceMetadata{
				Atespace: "team-a", Name: "assistant-revision", Uid: "actor-uid",
			}}
			bundle, err := revision.BootstrapBundle(id)
			require.NoError(t, err)
			state := AgentReconciliation{
				Agent:  &kagentv1alpha3.Agent{ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "assistant", UID: "agent-uid"}},
				Target: &compiledTarget{Revision: *revision, RevisionID: id, ActorTemplate: desired, Bootstrap: bundle},
			}
			states.UpdateObject(state)
			require.NoError(t, reconciler.reconcileAgent(ctx, state.ResourceName()))
			templates.template.Status = &ateapipb.ActorTemplateStatus{GoldenSnapshotStatus: &ateapipb.GoldenSnapshotStatus{
				GoldenTag: &ateapipb.ObjectRef{Atespace: "ate-golden", Name: "golden"},
			}}
			require.NoError(t, reconciler.reconcileAgent(ctx, state.ResourceName()))

			request := &apiv1.Session{
				Id: uuid.NewString(), Creator: "alice",
				Agent: &apiv1.AgentProvenance{Ref: &apiv1.ResourceReference{Namespace: "team-a", Name: "assistant"}},
			}
			session, _, err := store.CreateSession(ctx, request, "session")
			require.NoError(t, err)
			require.Equal(t, id.String(), session.GetPreparedRevision())

			// Compile failures preserve the last successful runtime and pinned retries.
			state.Target = nil
			states.UpdateObject(state)
			require.NoError(t, reconciler.reconcileAgent(ctx, state.ResourceName()))
			require.Empty(t, reconciler.collections.AgentRuntimeObservations.List(), "invalid preparation must release its observation before GC")
			retried, created, err := store.CreateSession(ctx, request, "session")
			require.NoError(t, err)
			require.False(t, created)
			require.Equal(t, session.GetId(), retried.GetId())
			require.Equal(t, id.String(), retried.GetPreparedRevision())
			operation, err := store.BeginSessionOperation(ctx, session.Id, apiv1.RuntimeOperation_RUNTIME_OPERATION_DELETE, false)
			require.NoError(t, err)
			executor := uuid.New()
			claimed, err := store.ClaimSessionOperation(ctx, session.Id, operation.ID, executor)
			require.NoError(t, err)
			require.True(t, claimed)
			_, err = store.FinishSessionOperation(ctx, session.Id, operation.ID, executor, "", "", "")
			require.NoError(t, err)
			require.NotNil(t, templates.template)

			// An invalid replacement UID still revokes the old identity. Failed or
			// ambiguous network deletion must leave the claim available to retry.
			state.Agent = state.Agent.DeepCopy()
			state.Agent.UID = "replacement-uid"
			states.UpdateObject(state)
			deleteErr := errors.New("deletion interrupted")
			gcStore := &failingFinalizationStore{Client: store}
			if test.finalizeFailure {
				gcStore.finalizeErr = deleteErr
			} else {
				templates.deleteErr, templates.deletedBeforeError = deleteErr, test.deletedBeforeError
			}
			require.NoError(t, reconciler.reconcileAgent(ctx, state.ResourceName()), "GC failures must not fail agent reconciliation")
			collector, registry := newTestRuntimeRevisionGC(t, gcStore, templates)
			_, err = collector.discover(ctx)
			require.NoError(t, err)
			before := gatherRuntimeRevisionGCMetrics(t, registry)
			require.Equal(t, int64(1), before.gauges[gcPendingMetric])
			require.ErrorIs(t, collector.collect(ctx, id.String()), deleteErr)
			failed := gatherRuntimeRevisionGCMetrics(t, registry)
			require.Equal(t, uint64(1), failed.attempts["collection"])
			require.Equal(t, int64(1), failed.failures["collection"])
			if test.finalizeFailure || test.deletedBeforeError {
				require.Nil(t, templates.template)
			}
			pending, err := store.ListUnreferencedRuntimeRevisions(ctx)
			require.NoError(t, err)
			require.Len(t, pending, 1, "failed cleanup must remain discoverable after restart")
			_, err = store.GetRuntimeRevision(ctx, id.String())
			require.NoError(t, err)
			_, _, err = store.CreateSession(ctx, request, "replacement-session")
			require.ErrorIs(t, err, database.ErrNotFound)
			restarted, restartedRegistry := newTestRuntimeRevisionGC(t, database.NewClient(pool, "public"), templates)
			_, err = restarted.discover(ctx)
			require.NoError(t, err)
			afterRestart := gatherRuntimeRevisionGCMetrics(t, restartedRegistry)
			require.Equal(t, int64(1), afterRestart.gauges[gcPendingMetric])
			require.Empty(t, afterRestart.failures, "new process histogram totals are not durable backlog state")
			require.Equal(t, map[string]uint64{"discovery": 1}, afterRestart.attempts)
			templates.deleteErr = nil
			restarted.sweep(ctx)
			collected := gatherRuntimeRevisionGCMetrics(t, restartedRegistry)
			require.Equal(t, map[string]int64{gcPendingMetric: 0}, collected.gauges)
			require.Equal(t, map[string]uint64{"discovery": 3, "collection": 1}, collected.attempts)
			require.Empty(t, collected.failures)
			require.Nil(t, templates.template)
			require.Empty(t, reconciler.collections.AgentRuntimeObservations.List())
			_, err = store.GetRuntimeRevision(ctx, id.String())
			require.ErrorIs(t, err, database.ErrNotFound)
			restarted.sweep(ctx)
			require.NotContains(t, templates.deletedUIDs, "", "an empty UID waives Substrate's delete precondition")
		})
	}
}

type failingFinalizationStore struct {
	*database.Client
	finalizeErr error
}

func (s *failingFinalizationStore) DeleteRuntimeRevision(ctx context.Context, revision, uid string) error {
	if s.finalizeErr != nil {
		return s.finalizeErr
	}
	return s.Client.DeleteRuntimeRevision(ctx, revision, uid)
}

type fakeActorTemplates struct {
	actorEgressStub
	template           *ateapipb.ActorTemplate
	ensureErr          error
	getErr             error
	createErr          error
	deleteErr          error
	deletedBeforeError bool
	deletedUIDs        []string
	queuedUIDs         []string
}

func (f *fakeActorTemplates) EnsureAtespace(context.Context, string) error { return f.ensureErr }

func (f *fakeActorTemplates) GetActorTemplate(context.Context, string, string) (*ateapipb.ActorTemplate, error) {
	if f.getErr != nil {
		return nil, f.getErr
	}
	if f.template == nil {
		return nil, status.Error(codes.NotFound, "not found")
	}
	return f.template, nil
}

func (f *fakeActorTemplates) CreateActorTemplate(_ context.Context, template *ateapipb.ActorTemplate) (*ateapipb.ActorTemplate, error) {
	if f.createErr != nil {
		return nil, f.createErr
	}
	f.template = proto.CloneOf(template)
	f.template.Metadata.Uid = "actor-uid"
	if len(f.queuedUIDs) != 0 {
		f.template.Metadata.Uid, f.queuedUIDs = f.queuedUIDs[0], f.queuedUIDs[1:]
	}
	return f.template, nil
}

func (f *fakeActorTemplates) DeleteActorTemplate(_ context.Context, _, _, uid string) error {
	f.deletedUIDs = append(f.deletedUIDs, uid)
	if f.deleteErr != nil {
		if f.deletedBeforeError {
			f.template = nil
		}
		return f.deleteErr
	}
	if uid == "" || f.template.GetMetadata().GetUid() == uid {
		f.template = nil
	}
	return nil
}

type fakeRuntimeRevisionStore struct {
	egressTargetStoreStub
	pair              *database.AgentDefinition
	revision          *database.RuntimeRevision
	markedSuccessful  bool
	retired           string
	revisionErr       error
	recordCalls       int
	pairErr           error
	pairCalls         int
	definitionSources []database.RuntimeEgressSource
	sourcesErr        error
	fakeGoldenRetries
}

// fakeGoldenRetries mirrors the store's golden retry state for one revision.
type fakeGoldenRetries struct {
	goldenAttempts   int
	goldenFailureUID string
	goldenFailedAt   time.Time
}

func (f *fakeGoldenRetries) recordGolden(uid string, options database.RecordRevisionOptions) database.GoldenRetry {
	var retry database.GoldenRetry
	switch {
	case options.Ready:
		f.goldenAttempts, f.goldenFailureUID, f.goldenFailedAt = 0, "", time.Time{}
	case !options.GoldenFailedAt.IsZero() && f.goldenFailureUID != uid:
		f.goldenAttempts++
		f.goldenFailureUID, f.goldenFailedAt = uid, options.GoldenFailedAt
		retry.New = true
	}
	retry.Retries = f.goldenAttempts
	if f.goldenFailureUID == uid {
		retry.FailedAt = f.goldenFailedAt
	}
	return retry
}

func (s *fakeRuntimeRevisionStore) ListAgentEgressSources(context.Context) ([]database.RuntimeEgressSource, error) {
	return s.definitionSources, s.sourcesErr
}

func (s *fakeRuntimeRevisionStore) UpsertAgentDefinition(_ context.Context, pair database.AgentDefinition) error {
	s.pairCalls++
	s.pair = &pair
	return s.pairErr
}

func (s *fakeRuntimeRevisionStore) RecordRuntimeRevision(_ context.Context, revision database.RuntimeRevision, options database.RecordRevisionOptions) (database.GoldenRetry, error) {
	s.recordCalls++
	if s.revisionErr != nil {
		return database.GoldenRetry{}, s.revisionErr
	}
	s.revision = &revision
	if options.Ready {
		s.markedSuccessful = true
	}
	return s.recordGolden(revision.ActorTemplateUID, options), nil
}

func (s *fakeRuntimeRevisionStore) RetireAgentIdentities(_ context.Context, namespace, template string) error {
	s.retired = namespace + "/" + template
	return nil
}

func TestReconcilerUpdatesModelConfigStatusOnSecretHashChange(t *testing.T) {
	stop := make(chan struct{})
	t.Cleanup(func() { close(stop) })
	opts := krt.NewOptionsBuilder(stop, "test", nil)

	modelConfig := &kagentv1alpha3.ModelConfig{
		ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "model", Generation: 1},
		Spec: kagentv1alpha3.ModelConfigSpec{
			Model:        "gpt-5",
			Provider:     kagentv1alpha3.ModelProviderOpenAI,
			APIKeySecret: "credentials",
		},
	}
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "credentials"},
		Data:       map[string][]byte{"key": []byte("initial-secret")},
	}

	mock := krttest.NewMock(t, []any{modelConfig})
	modelConfigs := krttest.GetMockCollection[*kagentv1alpha3.ModelConfig](mock)
	secrets := krt.NewMutableCollection(nil, []*corev1.Secret{secret}, opts.WithName("Secrets")...)
	configMaps := krttest.GetMockCollection[*corev1.ConfigMap](mock)
	modelConfigStatuses, resolvedModelConfigs := newModelConfigReconciliations(modelConfigs, configMaps, secrets.AsCollection(), opts)

	collections := Collections{
		ModelConfigs:         modelConfigs,
		Secrets:              secrets.AsCollection(),
		ConfigMaps:           configMaps,
		EgressPolicyStatuses: krttest.GetMockCollection[krt.ObjectWithStatus[*kagentv1alpha3.EgressPolicy, kagentv1alpha3.EgressPolicyStatus]](mock),
		ModelConfigStatuses:  modelConfigStatuses,
		ResolvedModelConfigs: resolvedModelConfigs,
		Agents:               krttest.GetMockCollection[*kagentv1alpha3.Agent](mock),
		Reconciliations:      krttest.GetMockCollection[AgentReconciliation](mock),
		AgentStatuses:        krttest.GetMockCollection[krt.ObjectWithStatus[*kagentv1alpha3.Agent, kagentv1alpha3.AgentStatus]](mock),
	}

	statusClient := kagentfake.NewSimpleClientset(modelConfig.DeepCopy()).ApiV1alpha3()
	reconciler := newReconciler(
		collections,
		&fakeActorTemplates{},
		&fakeRuntimeRevisionStore{},
		statusClient,
	)

	go func() { assert.NoError(t, reconciler.Start(t.Context())) }()

	var initialUpdate *kagentv1alpha3.ModelConfig
	var err error
	require.Eventually(t, func() bool {
		initialUpdate, err = statusClient.ModelConfigs(modelConfig.Namespace).Get(context.Background(), modelConfig.Name, metav1.GetOptions{})
		return err == nil && initialUpdate.Status.SecretHash != ""
	}, 3*time.Second, 10*time.Millisecond)

	if len(initialUpdate.Status.Conditions) != 2 {
		t.Fatalf("expected 2 conditions in status, got: %+v", initialUpdate.Status.Conditions)
	}
	if initialUpdate.Status.Conditions[0].LastTransitionTime.IsZero() || initialUpdate.Status.Conditions[1].LastTransitionTime.IsZero() {
		t.Fatal("expected LastTransitionTime to be set on ModelConfig conditions")
	}

	initialHash := initialUpdate.Status.SecretHash

	secrets.UpdateObject(&corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "credentials"},
		Data:       map[string][]byte{"key": []byte("updated-secret")},
	})

	var updatedMC *kagentv1alpha3.ModelConfig
	require.Eventually(t, func() bool {
		updatedMC, err = statusClient.ModelConfigs(modelConfig.Namespace).Get(context.Background(), modelConfig.Name, metav1.GetOptions{})
		return err == nil && updatedMC.Status.SecretHash != initialHash
	}, 3*time.Second, 10*time.Millisecond)
}

func TestReconciliationQueueRetriesWithBackoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var attempts atomic.Int32
		queue := newReconciliationQueue("test-retries", func(any) error {
			attempts.Add(1)
			return errors.New("database unavailable")
		})
		go queue.Run(ctx.Done())
		queue.Add("team-a/assistant/kagent")
		synctest.Wait()
		require.EqualValues(t, 1, attempts.Load())
		time.Sleep(time.Second - time.Nanosecond)
		synctest.Wait()
		require.EqualValues(t, 1, attempts.Load(), "errors must back off before retrying")
		time.Sleep(time.Nanosecond)
		synctest.Wait()
		require.EqualValues(t, 2, attempts.Load())
		time.Sleep(3 * time.Minute)
		synctest.Wait()
		require.Greater(t, attempts.Load(), int32(10), "persistent failures must outlive the old retry budget")
		before := attempts.Load()
		time.Sleep(time.Minute)
		synctest.Wait()
		require.Equal(t, before+2, attempts.Load(), "backoff must stay capped at thirty seconds")
		queue.Add("team-a/assistant/kagent")
		synctest.Wait()
		require.Equal(t, before+3, attempts.Load(), "new graph events must still enqueue work")
		cancel()
		require.NoError(t, queue.WaitForClose(time.Second))
	})
}

func (s *fakeRuntimeRevisionStore) GetAgentEgressGrant(_ context.Context, namespace, uid string) (egress.Access, error) {
	if s.pair != nil && s.pair.Namespace == namespace && s.pair.AgentUID == uid && s.retired == "" {
		return s.pair.EgressGrant, nil
	}
	return egress.Access{}, nil
}

func TestReferencePolicyFailurePreservesLastSuccessfulRevision(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	for _, kind := range []string{"ModelConfig", "RemoteMCPServer"} {
		for _, failure := range []string{"policy", "namespace-labels", "namespace-observation"} {
			selector := failure != "policy"
			name := kind + "/" + failure
			t.Run(name, func(t *testing.T) {
				ctx := t.Context()
				dsn := dbtest.StartT(ctx, t)
				dbtest.MigrateT(t, dsn, false)
				pool, err := database.Connect(ctx, &database.PostgresConfig{Pool: dbtest.PoolConfig(dsn)})
				require.NoError(t, err)
				t.Cleanup(pool.Close)
				store := database.NewClient(pool, "public")
				opts := krt.NewOptionsBuilder(ctx.Done(), "prepared-policy", nil)
				policy := &kagentv1alpha3.AllowedNamespaces{From: kagentv1alpha3.NamespacesFromAll}
				if selector {
					policy = &kagentv1alpha3.AllowedNamespaces{From: kagentv1alpha3.NamespacesFromSelector, Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"team": "engineering"}}}
				}
				model := &kagentv1alpha3.ModelConfig{ObjectMeta: metav1.ObjectMeta{Namespace: "shared", Name: "old"}, Spec: kagentv1alpha3.ModelConfigSpec{Provider: kagentv1alpha3.ModelProviderOpenAI, Model: "example", AllowedNamespaces: policy}}
				server := &kagentv1alpha3.RemoteMCPServer{ObjectMeta: model.ObjectMeta, Spec: kagentv1alpha3.RemoteMCPServerSpec{URL: "https://tools.example.com", AllowedNamespaces: policy}}
				models := krt.NewMutableCollection(nil, []*kagentv1alpha3.ModelConfig{model}, opts.WithName("Models")...)
				servers := krt.NewMutableCollection(nil, []*kagentv1alpha3.RemoteMCPServer{server}, opts.WithName("Servers")...)
				runner := harness("team-a", "runner", nil)
				runner.Spec.Kagent = &kagentv1alpha3.KagentHarness{}
				runner.Spec.Substrate = kagentv1alpha3.RuntimeSubstratePolicy{WorkerPoolRef: kagentv1alpha3.WorkerPoolReference{Name: "default"}, SnapshotPolicy: kagentv1alpha3.RuntimeSnapshotPolicy{Location: "snapshots"}}
				runner.Spec.Workload.Image = new("example.com/runtime@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
				agent := &kagentv1alpha3.Agent{ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "agent", UID: "agent-uid"}, Spec: kagentv1alpha3.AgentSpec{
					HarnessRef: corev1.LocalObjectReference{Name: runner.Name},
					Template:   kagentv1alpha3.AgentTemplateSource{Inline: &kagentv1alpha3.AgentTemplateSpec{ModelConfig: &kagentv1alpha3.ModelConfigReference{Name: model.Name, Namespace: model.Namespace}}},
				}}
				if kind == "RemoteMCPServer" {
					agent.Spec.Template.Inline.Tools = []kagentv1alpha3.ToolBinding{{MCP: &kagentv1alpha3.MCPToolBinding{Server: kagentv1alpha3.MCPServerReference{Kind: new(kind), Name: server.Name, Namespace: server.Namespace}}}}
					model.Spec.AllowedNamespaces = &kagentv1alpha3.AllowedNamespaces{From: kagentv1alpha3.NamespacesFromAll}
				}
				agents := krt.NewStaticCollection(nil, []*kagentv1alpha3.Agent{agent}, opts.WithName("Agents")...)
				namespaces := krt.NewMutableCollection(nil, []translator.NamespaceObservation{{Name: "team-a", Namespace: &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "team-a", Labels: map[string]string{"team": "engineering"}}}}}, opts.WithName("Namespaces")...)
				mock := krttest.NewMock(t, []any{runner, &atev1.WorkerPool{ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "default"}}})
				inputs := translator.Collections{
					Namespaces: namespaces.AsCollection(), WorkerPools: krttest.GetMockCollection[*atev1.WorkerPool](mock),
					Harnesses: krttest.GetMockCollection[*kagentv1alpha3.Harness](mock), AgentTemplates: krttest.GetMockCollection[*kagentv1alpha3.AgentTemplate](mock),
					RemoteMCPServers: servers.AsCollection(), Secrets: krttest.GetMockCollection[*corev1.Secret](mock), ConfigMaps: krttest.GetMockCollection[*corev1.ConfigMap](mock),
				}
				_, inputs.ResolvedModelConfigs = newModelConfigReconciliations(models.AsCollection(), inputs.ConfigMaps, inputs.Secrets, opts)
				observations := krt.NewMutableCollection[AgentRuntimeObservation](nil, nil, opts.WithName("Observations")...)
				states := newAgentReconciliations(agents, inputs, observations.AsCollection(), opts, testRuntimeDefaults(), nil)
				reconciler := &Reconciler{store: store, templates: &fakeActorTemplates{}, collections: Collections{Reconciliations: states, AgentRuntimeObservations: observations}}
				require.NoError(t, store.UpsertAgentDefinition(ctx, database.AgentDefinition{Namespace: agent.Namespace, AgentName: agent.Name, AgentUID: string(agent.UID), DesiredRevision: "r1"}))
				_, err = store.RecordRuntimeRevision(ctx, database.RuntimeRevision{Revision: "r1", Namespace: agent.Namespace, AgentName: agent.Name, AgentUID: string(agent.UID), SourceSnapshot: []byte(`{}`), AgentCard: &a2apb.AgentCard{Name: agent.Name}, ActorTemplateAtespace: agent.Namespace, ActorTemplateName: "r1", ActorTemplateUID: "actor-uid"}, database.RecordRevisionOptions{Ready: true})
				require.NoError(t, err)
				create := func(key string) (*apiv1.Session, bool, error) {
					return store.CreateSession(ctx, &apiv1.Session{Id: uuid.NewString(), Creator: "alice", Agent: &apiv1.AgentProvenance{Ref: &apiv1.ResourceReference{Namespace: agent.Namespace, Name: agent.Name}}}, key)
				}
				pinned, _, err := create("pinned")
				require.NoError(t, err)
				key := agent.Namespace + "/" + agent.Name
				waitFor(t, func() bool { return states.GetKey(key) != nil })
				require.Nil(t, states.GetKey(key).CompilationFailure)
				require.NotNil(t, states.GetKey(key).Target)
				if failure == "namespace-observation" {
					namespaces.UpdateObject(translator.NamespaceObservation{Name: "team-a", Error: "forbidden"})
				} else if selector {
					namespaces.UpdateObject(translator.NamespaceObservation{Name: "team-a", Namespace: &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "team-a"}}})
				} else if kind == "ModelConfig" {
					updated := model.DeepCopy()
					updated.Spec.AllowedNamespaces.From = kagentv1alpha3.NamespacesFromSame
					models.UpdateObject(updated)
				} else {
					updated := server.DeepCopy()
					updated.Spec.AllowedNamespaces.From = kagentv1alpha3.NamespacesFromSame
					servers.UpdateObject(updated)
				}
				waitFor(t, func() bool { return states.GetKey(key).CompilationFailure != nil })
				require.Nil(t, states.GetKey(key).Target)
				require.Equal(t, "ReferenceResolutionFailed", states.GetKey(key).CompilationFailure.Reason)
				require.NoError(t, reconciler.reconcileAgent(ctx, key))
				fallback, created, err := create("fallback")
				require.NoError(t, err)
				require.True(t, created)
				require.Equal(t, "r1", fallback.PreparedRevision)
				existing, err := store.GetSessionByID(ctx, pinned.Id)
				require.NoError(t, err)
				require.Equal(t, "r1", existing.PreparedRevision)
			})
		}
	}
}

func reconciliationTestCard(name string) *a2apb.AgentCard {
	return &a2apb.AgentCard{
		Name: name, Version: "v1", Capabilities: &a2apb.AgentCapabilities{},
		DefaultInputModes: []string{"text"}, DefaultOutputModes: []string{"text"},
		SupportedInterfaces: []*a2apb.AgentInterface{{Url: "http://127.0.0.1:80", ProtocolBinding: "GRPC", ProtocolVersion: "1.0"}},
	}
}

func TestModelConfigConditionTransitionTimesMoveOnlyOnStatusChange(t *testing.T) {
	then := metav1.NewTime(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	current := kagentv1alpha3.ModelConfigStatus{Conditions: []metav1.Condition{
		{Type: "Accepted", Status: metav1.ConditionFalse, Reason: "SecretNotFound", Message: "secret team-a/a not found", ObservedGeneration: 1, LastTransitionTime: then},
		{Type: "Ready", Status: metav1.ConditionTrue, Reason: "Resolved", ObservedGeneration: 1, LastTransitionTime: then},
	}}
	desired := kagentv1alpha3.ModelConfigStatus{Conditions: []metav1.Condition{
		{Type: "Accepted", Status: metav1.ConditionFalse, Reason: "SecretKeyNotFound", Message: "key missing in secret team-a/b", ObservedGeneration: 2},
		{Type: "Ready", Status: metav1.ConditionFalse, Reason: "Unresolved", ObservedGeneration: 2},
	}}

	got := modelConfigStatusWithTransitionTimes(desired, current)

	require.Equal(t, then, got.Conditions[0].LastTransitionTime, "a new reason, message or generation alone is no transition")
	require.True(t, got.Conditions[1].LastTransitionTime.After(then.Time), "a status change stamps a new transition time")
	require.True(t, desired.Conditions[0].LastTransitionTime.IsZero(), "the desired conditions are not mutated")
}
