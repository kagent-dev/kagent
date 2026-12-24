package controller

import (
	"context"
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strings"
	"time"

	ateapipb "go.ate.dev/substrate/api/ateapi/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"istio.io/istio/pkg/kube/controllers"
	"istio.io/istio/pkg/kube/krt"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/util/workqueue"

	kagentclient "github.com/kagent-dev/kagent/go/api/clientset/versioned/typed/api/v1alpha3"
	configv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/config/v1"
	runtimev1 "github.com/kagent-dev/kagent/go/api/gen/kagent/runtime/v1"
	kagentv1alpha3 "github.com/kagent-dev/kagent/go/api/v1alpha3"
	"github.com/kagent-dev/kagent/go/core/internal/database"
	"github.com/kagent-dev/kagent/go/core/internal/egress"
	"github.com/kagent-dev/kagent/go/core/internal/substrate"
	"github.com/kagent-dev/kagent/go/core/internal/translator"
	byotranslator "github.com/kagent-dev/kagent/go/core/internal/translator/byo"
	claudetranslator "github.com/kagent-dev/kagent/go/core/internal/translator/claude"
	codextranslator "github.com/kagent-dev/kagent/go/core/internal/translator/codex"
	kagenttranslator "github.com/kagent-dev/kagent/go/core/internal/translator/kagent"
)

// AgentReconciliation is the complete desired and observed state for one
// Agent. Compilation failures are data so invalid Agents still produce
// status instead of disappearing from the graph.
type AgentReconciliation struct {
	Agent              *kagentv1alpha3.Agent
	EgressGrant        egress.Access // Requested union, including conflicting grants.
	EgressIssues       []translator.EgressGrantIssue
	EgressConflict     string
	Target             *compiledTarget
	Warnings           []string
	CompilationFailure *ReconciliationFailure
	Golden             goldenProgress
	PreparationFailure *ReconciliationFailure
}

// compiledTarget is published only after compilation, hashing, and ActorTemplate
// construction all succeed. An absent target means there is no desired runtime.
type compiledTarget struct {
	Revision      translator.Revision
	RevisionID    translator.RevisionID
	ActorTemplate *ateapipb.ActorTemplate
	Bootstrap     *runtimev1.BootstrapBundle
}

func (c *compiledTarget) equals(other *compiledTarget) bool {
	if c == nil || other == nil {
		return c == other
	}
	return c.RevisionID == other.RevisionID && c.Revision.Equals(other.Revision) &&
		proto.Equal(c.ActorTemplate, other.ActorTemplate) && proto.Equal(c.Bootstrap, other.Bootstrap)
}

func (r AgentReconciliation) ResourceName() string { return r.Agent.Namespace + "/" + r.Agent.Name }

var _ krt.Equaler[AgentReconciliation] = AgentReconciliation{}

// Equals keeps KRT from reflecting over protobuf caches that mutate during reads.
func (r AgentReconciliation) Equals(other AgentReconciliation) bool {
	if !r.Target.equals(other.Target) {
		return false
	}
	r.Target, other.Target = nil, nil
	return reflect.DeepEqual(r, other)
}

func (r AgentReconciliation) desiredRevision() string {
	if r.Target == nil {
		return ""
	}
	return r.Target.RevisionID.String()
}

// ReconciliationFailure identifies the condition stage blocked by an Agent.
type ReconciliationFailure struct {
	Condition string
	Reason    string
	Message   string
	Retryable bool
}

func newAgentReconciliations(
	agents krt.Collection[*kagentv1alpha3.Agent],
	collections translator.Collections,
	agentRuntimeObservations krt.Collection[AgentRuntimeObservation],
	opts krt.OptionsBuilder,
	settings *configv1.RuntimeDefaultsConfig,
	images *configv1.HarnessImagesConfig,
) krt.Collection[AgentReconciliation] {
	return krt.NewCollection(agents, func(ctx krt.HandlerContext, agent *kagentv1alpha3.Agent) *AgentReconciliation {
		state := &AgentReconciliation{Agent: agent}
		if !agent.DeletionTimestamp.IsZero() {
			return state
		}
		resolution := translator.CompileEgressPolicies(ctx, collections, agent.Namespace, agent.Spec.EgressPolicyRefs)
		state.EgressGrant, state.EgressIssues = resolution.Access, resolution.Issues
		state.Target, state.Warnings, state.CompilationFailure = compileAgentTarget(ctx, collections, agent, settings, images)
		var err error
		if state.Target == nil {
			// Unrelated compilation failures must not freeze grant updates.
			_, err = egress.CanonicalAccess(state.EgressGrant.Destinations, state.EgressGrant.Credentials, nil)
		} else {
			revision := &state.Target.Revision
			base := egress.Access{Destinations: revision.EgressDestinations, Credentials: revision.Credentials, TokenPassthroughTargets: revision.TokenPassthroughTargets}
			_, err = egress.MergeAccess(base, state.EgressGrant)
		}
		if err != nil {
			state.EgressConflict = err.Error()
		}
		if state.CompilationFailure != nil {
			return state
		}

		observed := krt.FetchOne(ctx, agentRuntimeObservations, krt.FilterKey(state.ResourceName()))
		if observed == nil || observed.RevisionID != state.Target.RevisionID {
			return state
		}
		state.Golden, state.PreparationFailure = observed.Golden, observed.Failure
		return state
	}, opts.WithName("AgentReconciliations")...)
}

func compileAgentTarget(ctx krt.HandlerContext, collections translator.Collections, agent *kagentv1alpha3.Agent, settings *configv1.RuntimeDefaultsConfig, images *configv1.HarnessImagesConfig) (*compiledTarget, []string, *ReconciliationFailure) {
	compilation, err := translator.NewCompiler(ctx, collections, map[translator.HarnessType]translator.HarnessCompiler{
		translator.HarnessTypeKagent: kagenttranslator.NewCompiler(ctx, collections, settings),
		translator.HarnessTypeCodex:  codextranslator.NewCompiler(ctx, collections, settings),
		translator.HarnessTypeClaude: claudetranslator.NewCompiler(ctx, collections, settings),
		translator.HarnessTypeBYO:    byotranslator.NewCompiler(ctx, collections, settings),
	}, images, settings).CompileAgent(context.Background(), agent)
	if err != nil {
		return nil, nil, compilationFailure(err)
	}
	revision := &compilation.Revision
	warnings := slices.Clone(compilation.Warnings)
	revisionID, err := revision.Digest()
	if err != nil {
		return nil, warnings, &ReconciliationFailure{Condition: kagentv1alpha3.AgentConditionCompatible, Reason: "RevisionInvalid", Message: err.Error()}
	}
	bundle, err := revision.BootstrapBundle(revisionID)
	if err != nil {
		return nil, warnings, &ReconciliationFailure{Condition: kagentv1alpha3.AgentConditionCompatible, Reason: "RevisionInvalid", Message: err.Error()}
	}
	actorTemplate, err := substrate.ActorTemplateForRevision(revision, revisionID, bundle, settings.GetClusterDomain())
	if err != nil {
		return nil, warnings, &ReconciliationFailure{Condition: kagentv1alpha3.AgentConditionCompatible, Reason: "ActorTemplateInvalid", Message: err.Error()}
	}
	return &compiledTarget{Revision: *revision, RevisionID: revisionID, ActorTemplate: actorTemplate, Bootstrap: bundle}, warnings, nil
}

func compilationFailure(err error) *ReconciliationFailure {
	condition, reason := kagentv1alpha3.AgentConditionResolvedRefs, "ReferenceResolutionFailed"
	var validation *translator.ValidationError
	var missingPool *translator.WorkerPoolNotFoundError
	switch {
	case errors.Is(err, translator.ErrInvalidKind):
		reason = "InvalidKind"
	case errors.As(err, &validation):
		// TODO(tim): Separate structural Agent validation from resolved
		// compatibility failures so invalid sources do not report Accepted=True
		// and ResolvedRefs=True.
		condition, reason = kagentv1alpha3.AgentConditionCompatible, "UnsupportedConfiguration"
	case errors.As(err, &missingPool):
		reason = "WorkerPoolNotFound"
	}
	return &ReconciliationFailure{Condition: condition, Reason: reason, Message: err.Error()}
}

// runtimeRevisionStore is the controller's narrow view of the shared database.
// Substrate owns ActorTemplates; the database retains revisions while an Agent
// or a Session or checkpoint references them.
type runtimeRevisionStore interface {
	actorEgressStore
	UpsertAgentDefinition(context.Context, database.AgentDefinition) error
	GetAgentEgressGrant(context.Context, string, string) (egress.Access, error)
	RecordRuntimeRevision(context.Context, database.RuntimeRevision, database.RecordRevisionOptions) (database.GoldenRetry, error)
	ListAgentEgressSources(context.Context) ([]database.RuntimeEgressSource, error)
	RetireAgentIdentities(ctx context.Context, namespace, name string) error
}

type actorTemplateClient interface {
	actorEgressClient
	EnsureAtespace(context.Context, string) error
	GetActorTemplate(context.Context, string, string) (*ateapipb.ActorTemplate, error)
	CreateActorTemplate(context.Context, *ateapipb.ActorTemplate) (*ateapipb.ActorTemplate, error)
	DeleteActorTemplate(ctx context.Context, atespace, name, uid string) error
}

// Reconciler is the side-effect boundary for the pure KRT graph. Collection
// handlers enqueue stable keys; retries always read the latest derived state.
type Reconciler struct {
	collections Collections
	templates   actorTemplateClient
	store       runtimeRevisionStore
	status      kagentclient.ApiV1alpha3Interface
	golden      goldenRetries

	agents                    controllers.Queue
	agentStatuses             controllers.Queue
	egressPolicyStatuses      controllers.Queue
	egressPolicyStatusHandler krt.HandlerRegistration
	modelConfigStatuses       controllers.Queue
	agentHandler              krt.HandlerRegistration
	agentStatusHandler        krt.HandlerRegistration
	modelConfigStatusHandler  krt.HandlerRegistration
}

// NewReconciler creates the Kubernetes and database write boundary. Run starts
// its queues after the registered KRT handlers have received initial state.
func NewReconciler(config *rest.Config, collections Collections, store runtimeRevisionStore, templates actorTemplateClient) (*Reconciler, error) {
	statusClient, err := kagentclient.NewForConfig(config)
	if err != nil {
		return nil, fmt.Errorf("create kagent status client: %w", err)
	}
	return newReconciler(collections, templates, store, statusClient), nil
}

func newReconciler(
	collections Collections,
	templates actorTemplateClient,
	store runtimeRevisionStore,
	status kagentclient.ApiV1alpha3Interface,
) *Reconciler {
	r := &Reconciler{
		collections: collections,
		templates:   templates,
		store:       store,
		status:      status,
		golden:      defaultGoldenRetries,
	}
	r.agents = newReconciliationQueue("agents", func(item any) error {
		return r.reconcileAgent(context.Background(), item.(string))
	})
	r.agentStatuses = newReconciliationQueue("agent-status", func(item any) error {
		return r.reconcileAgentStatus(context.Background(), item.(string))
	})
	r.modelConfigStatuses = newReconciliationQueue("model-config-status", func(item any) error {
		return r.reconcileModelConfigStatus(context.Background(), item.(string))
	})

	r.egressPolicyStatuses = newReconciliationQueue("egress-policy-status", func(item any) error {
		return r.reconcileEgressPolicyStatus(context.Background(), item.(string))
	})
	r.egressPolicyStatusHandler = collections.EgressPolicyStatuses.Register(func(event krt.Event[krt.ObjectWithStatus[*kagentv1alpha3.EgressPolicy, kagentv1alpha3.EgressPolicyStatus]]) {
		status := event.Latest()
		desired := status.Status
		desired.Conditions = conditionsWithTransitionTimes(desired.Conditions, status.Obj.Status.Conditions)
		if !apiequality.Semantic.DeepEqual(desired, status.Obj.Status) {
			r.egressPolicyStatuses.Add(status.ResourceName())
		}
	})
	r.agentHandler = collections.Reconciliations.Register(func(event krt.Event[AgentReconciliation]) {
		// Desired inputs and cleanup changes bypass failure backoff; observations
		// and status writes do not. Grants must reconcile without a new revision.
		if event.Old != nil && event.New != nil && event.Old.Agent.UID == event.New.Agent.UID &&
			event.Old.desiredRevision() == event.New.desiredRevision() &&
			reflect.DeepEqual(event.Old.EgressGrant, event.New.EgressGrant) &&
			reflect.DeepEqual(event.Old.EgressIssues, event.New.EgressIssues) &&
			event.Old.EgressConflict == event.New.EgressConflict && event.Old.Agent.DeletionTimestamp.Equal(event.New.Agent.DeletionTimestamp) {
			return
		}
		r.agents.Add(krt.GetKey(event.Latest()))
	})
	r.agentStatusHandler = collections.AgentStatuses.Register(func(event krt.Event[krt.ObjectWithStatus[*kagentv1alpha3.Agent, kagentv1alpha3.AgentStatus]]) {
		status := event.Latest()
		if apiequality.Semantic.DeepEqual(statusWithTransitionTimes(status.Status, status.Obj.Status), status.Obj.Status) {
			return
		}
		r.agentStatuses.Add(status.ResourceName())
	})
	r.modelConfigStatusHandler = collections.ModelConfigStatuses.Register(func(event krt.Event[krt.ObjectWithStatus[*kagentv1alpha3.ModelConfig, kagentv1alpha3.ModelConfigStatus]]) {
		status := event.Latest()
		if apiequality.Semantic.DeepEqual(modelConfigStatusWithTransitionTimes(status.Status, status.Obj.Status), status.Obj.Status) {
			return
		}
		r.modelConfigStatuses.Add(status.ResourceName())
	})
	return r
}

// Keep retrying at a capped interval so prerequisites can recover without a
// Kubernetes event. Istio's queue requires a positive attempt limit; MaxInt
// makes that limit unreachable during a controller's lifetime.
func newReconciliationQueue(name string, reconcile func(any) error) controllers.Queue {
	return controllers.NewQueue(name, controllers.WithGenericReconciler(reconcile),
		controllers.WithMaxAttempts(math.MaxInt),
		controllers.WithRateLimiter(workqueue.NewTypedItemExponentialFailureRateLimiter[any](time.Second, 30*time.Second)),
	)
}

// Start waits for initial Kubernetes state, recovers offline deletions, then
// processes Agent preparation and status writes until cancellation.
func (r *Reconciler) Start(ctx context.Context) error {
	stop := ctx.Done()
	if !r.agentHandler.WaitUntilSynced(stop) || !r.agentStatusHandler.WaitUntilSynced(stop) || !r.modelConfigStatusHandler.WaitUntilSynced(stop) || !r.egressPolicyStatusHandler.WaitUntilSynced(stop) {
		r.agents.ShutDownEarly()
		r.agentStatuses.ShutDownEarly()
		r.modelConfigStatuses.ShutDownEarly()
		r.egressPolicyStatuses.ShutDownEarly()
		return nil
	}
	if err := r.enqueueDeletedAgents(ctx); err != nil {
		r.agents.ShutDownEarly()
		r.agentStatuses.ShutDownEarly()
		r.modelConfigStatuses.ShutDownEarly()
		r.egressPolicyStatuses.ShutDownEarly()
		return err
	}
	go r.pollPendingTemplates(stop)
	go r.agentStatuses.Run(stop)
	go r.modelConfigStatuses.Run(stop)
	go r.egressPolicyStatuses.Run(stop)
	r.agents.Run(stop)
	return nil
}

func (r *Reconciler) enqueueDeletedAgents(ctx context.Context) error {
	sources, err := r.store.ListAgentEgressSources(ctx)
	if err != nil {
		return fmt.Errorf("recover deleted Agents: %w", err)
	}
	for _, source := range sources {
		if len(r.collections.watchNamespaces) != 0 && !slices.Contains(r.collections.watchNamespaces, source.Namespace) {
			continue
		}
		key := source.Namespace + "/" + source.Name
		if r.collections.Agents.GetKey(key) == nil {
			r.agents.Add(key)
		}
	}
	return nil
}

func (r *Reconciler) pollPendingTemplates(stop <-chan struct{}) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			return
		case now := <-ticker.C:
			for _, state := range r.collections.Reconciliations.List() {
				if state.Golden.due(now) {
					r.agents.Add(state.ResourceName())
				}
			}
		}
	}
}

func (r *Reconciler) NeedLeaderElection() bool { return true }

func (r *Reconciler) reconcileAgent(ctx context.Context, key string) error {
	state := r.collections.Reconciliations.GetKey(key)
	if observation := r.collections.AgentRuntimeObservations.GetKey(key); observation != nil &&
		(state == nil || state.Target == nil || observation.RevisionID != state.Target.RevisionID) {
		r.collections.AgentRuntimeObservations.DeleteObject(key)
	}
	if state == nil || !state.Agent.DeletionTimestamp.IsZero() {
		parts := strings.Split(key, "/")
		if len(parts) != 2 {
			return fmt.Errorf("invalid Agent key %q", key)
		}
		err := r.store.RetireAgentIdentities(ctx, parts[0], parts[1])
		if err != nil {
			return fmt.Errorf("retire Agent %s: %w", key, err)
		}
		if err := applySourceEgress(ctx, r.store, r.templates, database.RuntimeEgressSource{Kind: database.RuntimeEgressAgent, Namespace: parts[0], Name: parts[1]}); err != nil {
			return err
		}
		return nil
	}
	grants := state.EgressGrant
	if state.EgressConflict != "" {
		previous, err := r.store.GetAgentEgressGrant(ctx, state.Agent.Namespace, string(state.Agent.UID))
		if err != nil {
			return r.observePreparationError(*state, fmt.Errorf("read Agent %s grants: %w", key, err))
		}
		grants = egress.IntersectAccess(previous, grants)
		if state.Target != nil {
			revision := &state.Target.Revision
			base := egress.Access{Destinations: revision.EgressDestinations, Credentials: revision.Credentials, TokenPassthroughTargets: revision.TokenPassthroughTargets}
			grants, _ = egress.FilterConflicts(base, grants)
		}
	}
	definition := database.AgentDefinition{
		Namespace: state.Agent.Namespace, AgentName: state.Agent.Name,
		AgentUID: string(state.Agent.UID), DesiredRevision: state.desiredRevision(), EgressGrant: grants,
	}

	// Store the desired edge before creating compute so a concurrent collector
	// cannot mistake the revision for abandoned state. Unresolved inputs clear
	// the old desired edge without inventing a runtime revision;
	// the upsert preserves the current UID's last-good runtime in either case.
	if err := r.store.UpsertAgentDefinition(ctx, definition); err != nil {
		return r.observePreparationError(*state, fmt.Errorf("store Agent %s: %w", key, err))
	}
	if err := applySourceEgress(ctx, r.store, r.templates, database.RuntimeEgressSource{Kind: database.RuntimeEgressAgent, Namespace: definition.Namespace, Name: definition.AgentName}); err != nil {
		return r.observePreparationError(*state, err)
	}
	if state.Target == nil {
		return nil
	}
	if state.PreparationFailure != nil && !state.PreparationFailure.Retryable {
		return nil
	}
	target := state.Target
	desiredRef := target.ActorTemplate.GetMetadata()
	digest, err := substrate.ActorTemplateSpecDigest(target.ActorTemplate)
	if err != nil {
		return r.observePreparationError(*state, err)
	}
	revision := database.RuntimeRevision{
		Revision: target.RevisionID.String(), Namespace: definition.Namespace,
		AgentName: definition.AgentName, AgentUID: definition.AgentUID,
		HarnessType:    string(target.Revision.HarnessType),
		SourceSnapshot: target.Revision.Provenance, AgentCard: target.Revision.AgentCard,
		EgressDestinations:      target.Revision.EgressDestinations,
		Credentials:             target.Revision.Credentials,
		TokenPassthroughTargets: target.Revision.TokenPassthroughTargets,
		ActorTemplateAtespace:   desiredRef.GetAtespace(), ActorTemplateName: desiredRef.GetName(),
		ActorTemplateSpecDigest: digest,
	}
	observed, err := r.templates.GetActorTemplate(ctx, desiredRef.GetAtespace(), desiredRef.GetName())
	if status.Code(err) == codes.NotFound {
		if err := r.templates.EnsureAtespace(ctx, desiredRef.GetAtespace()); err != nil {
			return r.observePreparationError(*state, fmt.Errorf("ensure Atespace %s: %w", desiredRef.GetAtespace(), err))
		}
		observed, err = r.templates.CreateActorTemplate(ctx, target.ActorTemplate)
		if status.Code(err) == codes.InvalidArgument {
			// Validation rejects the immutable request, so retries cannot repair
			// it. Backend messages may quote configuration; keep status safe.
			r.observePreparation(*state, goldenProgress{}, &ReconciliationFailure{
				Condition: kagentv1alpha3.AgentConditionReady,
				Reason:    "ActorTemplateRejected",
				Message:   "Substrate rejected the compiled ActorTemplate (InvalidArgument); verify the Agent configuration against Substrate's validation requirements",
			})
			return nil
		}
		if status.Code(err) == codes.AlreadyExists {
			observed, err = r.templates.GetActorTemplate(ctx, desiredRef.GetAtespace(), desiredRef.GetName())
		}
	}
	if err != nil {
		return r.observePreparationError(*state, fmt.Errorf("reconcile ActorTemplate %s/%s: %w", desiredRef.GetAtespace(), desiredRef.GetName(), err))
	}
	if !substrate.ActorTemplateSpecEqual(observed, target.ActorTemplate) {
		r.observePreparation(*state, goldenProgress{}, &ReconciliationFailure{
			Condition: kagentv1alpha3.AgentConditionReady,
			Reason:    "ActorTemplateConflict",
			Message:   "existing immutable ActorTemplate differs from the compiled revision",
		})
		return nil
	}

	revision.ActorTemplateUID = observed.GetMetadata().GetUid()
	now := time.Now()
	options := goldenRecordOptions(observed, now)
	options.Bootstrap = target.Bootstrap
	retry, err := r.store.RecordRuntimeRevision(ctx, revision, options)
	if err != nil {
		return r.observePreparationError(*state, fmt.Errorf("store runtime revision %s: %w", target.RevisionID, err))
	}
	golden, err := r.golden.advance(ctx, r.templates, revision.Revision, observed, retry, now)
	if failure := golden.failure(); failure != nil {
		r.observePreparation(*state, golden, failure)
		return err
	}

	// This observation drives Kubernetes Ready status on a separate queue.
	// Publish it only after session creation can select the persisted revision.
	r.observePreparation(*state, golden, nil)
	return nil
}

func (r *Reconciler) observePreparationError(state AgentReconciliation, err error) error {
	if state.Target == nil {
		return err
	}
	// Preserve terminal diagnostics if persisting the desired edge fails.
	if state.PreparationFailure != nil && !state.PreparationFailure.Retryable {
		return err
	}
	r.observePreparation(state, goldenProgress{}, runtimePreparationFailure(err))
	return err
}

func runtimePreparationFailure(err error) *ReconciliationFailure {
	// Backend errors can contain credentials or infrastructure details. Publish
	// only the code, never the raw error or details.
	message := fmt.Sprintf("Runtime preparation failed (%s); check controller logs for details", status.Code(err))
	return &ReconciliationFailure{
		Condition: kagentv1alpha3.AgentConditionReady,
		Reason:    "RuntimePreparationFailed",
		Message:   message,
		Retryable: true,
	}
}

// Observations belong to the Agent's current preparation, independently of how
// long sessions or checkpoints keep its old runtime alive in the database.
func (r *Reconciler) observePreparation(state AgentReconciliation, golden goldenProgress, failure *ReconciliationFailure) {
	r.collections.AgentRuntimeObservations.ConditionalUpdateObject(AgentRuntimeObservation{
		Namespace: state.Agent.Namespace, AgentName: state.Agent.Name,
		RevisionID: state.Target.RevisionID,
		Golden:     golden,
		Failure:    failure,
	})
}

func (r *Reconciler) reconcileAgentStatus(ctx context.Context, key string) error {
	desired := r.collections.AgentStatuses.GetKey(key)
	template := r.collections.Agents.GetKey(key)
	if desired == nil || template == nil {
		return nil
	}
	updated := (*template).DeepCopy()
	updated.Status = statusWithTransitionTimes(desired.Status, updated.Status)
	if apiequality.Semantic.DeepEqual(updated.Status, (*template).Status) {
		return nil
	}
	if _, err := r.status.Agents(updated.Namespace).UpdateStatus(ctx, updated, metav1.UpdateOptions{}); err != nil {
		return fmt.Errorf("update Agent %s status: %w", key, err)
	}
	return nil
}

func (r *Reconciler) reconcileModelConfigStatus(ctx context.Context, key string) error {
	desired := r.collections.ModelConfigStatuses.GetKey(key)
	modelConfig := r.collections.ModelConfigs.GetKey(key)
	if desired == nil || modelConfig == nil {
		return nil
	}
	updated := (*modelConfig).DeepCopy()
	updated.Status = modelConfigStatusWithTransitionTimes(desired.Status, updated.Status)
	if apiequality.Semantic.DeepEqual(updated.Status, (*modelConfig).Status) {
		return nil
	}
	if _, err := r.status.ModelConfigs(updated.Namespace).UpdateStatus(ctx, updated, metav1.UpdateOptions{}); err != nil {
		return fmt.Errorf("update ModelConfig %s status: %w", key, err)
	}
	return nil
}

func statusWithTransitionTimes(desired, current kagentv1alpha3.AgentStatus) kagentv1alpha3.AgentStatus {
	desired.Conditions = conditionsWithTransitionTimes(desired.Conditions, current.Conditions)
	return desired
}

func modelConfigStatusWithTransitionTimes(desired, current kagentv1alpha3.ModelConfigStatus) kagentv1alpha3.ModelConfigStatus {
	desired.Conditions = conditionsWithTransitionTimes(desired.Conditions, current.Conditions)
	return desired
}

// conditionsWithTransitionTimes keeps the transition time a condition's
// status holds and stamps the current time when the status changes, as
// apimeta.SetStatusCondition does; a new reason or message alone is no
// transition.
func conditionsWithTransitionTimes(desired, current []metav1.Condition) []metav1.Condition {
	desired = append([]metav1.Condition(nil), desired...)
	for conditionIndex := range desired {
		condition := &desired[conditionIndex]
		if previous := apimeta.FindStatusCondition(current, condition.Type); previous != nil && previous.Status == condition.Status {
			condition.LastTransitionTime = previous.LastTransitionTime
			continue
		}
		condition.LastTransitionTime = metav1.Now()
	}
	return desired
}
