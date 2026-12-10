package session

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/google/uuid"
	ateapipb "go.ate.dev/substrate/api/ateapi/v1"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"

	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
	"github.com/kagent-dev/kagent/go/core/internal/database"
	"github.com/kagent-dev/kagent/go/core/internal/substrate"
	"github.com/kagent-dev/kagent/go/pkg/telemetry/conv"
)

type workflowStore interface {
	GetSessionGeneration(context.Context, string) (*database.SessionGeneration, error)
	ResumeRecoveryYields(context.Context, string, string) (bool, error)
	BeginCrashedSessionRecovery(context.Context, *database.SessionGeneration, database.SessionTaskSnapshot) (*database.SessionOperation, error)
	RecordLostSessionRuntime(context.Context, string, uuid.UUID, string) (*apiv1.Session, error)
	ClaimSessionQuiescence(context.Context) (*database.SessionQuiescence, error)
	HasPendingSessionQuiescence(context.Context) (bool, error)
	FinishSessionQuiescence(context.Context, *database.SessionQuiescence, *database.SessionTaskSnapshot) error
	GetSessionForRuntime(context.Context, string, string) (*apiv1.Session, error)
	GetSessionCheckpointSnapshot(context.Context, string, string) (*database.SessionTaskSnapshot, string, error)
	GetRuntimeRevision(context.Context, string) (*database.RuntimeRevision, error)
	BeginSessionOperation(context.Context, string, apiv1.RuntimeOperation, bool) (*database.SessionOperation, error)
	ClaimSessionOperation(context.Context, string, uuid.UUID, uuid.UUID) (bool, error)
	ReleaseRuntimeOperation(context.Context, string, uuid.UUID, uuid.UUID) error
	FinishSessionOperation(context.Context, string, uuid.UUID, uuid.UUID, string, string, string) (*apiv1.Session, error)
	GetSessionOperation(context.Context, string, uuid.UUID) (*database.SessionOperation, error)
	BeginSessionUpgrade(context.Context, string) (*database.SessionUpgrade, error)
	FinishSessionUpgrade(context.Context, string, uuid.UUID, uuid.UUID, database.SessionTaskSnapshot) (*apiv1.Session, error)
	AbortSessionUpgrade(context.Context, string, uuid.UUID, uuid.UUID) (*apiv1.Session, error)
}

type actorClient interface {
	substrate.LifecycleClient
}

// ActorWorkflow runs the imperative Substrate operations behind Session
// lifecycle RPCs. Only the claiming caller issues lifecycle mutations; others
// observe current completion or receive a pending/superseded-operation error.
type ActorWorkflow struct {
	store            workflowStore
	actors           actorClient
	recoveryInterval time.Duration
	upgradeSettle    time.Duration
	quiescenceWake   chan struct{}
	// pushWake hints the push worker after crash recovery fails a turn; nil
	// leaves delivery to the worker's recovery scan.
	pushWake         chan<- struct{}
	meterProvider    metric.MeterProvider
	resumeRecoveries chan string
	// Tracks queued, waiting, and running resume recoveries on this replica.
	resumeMu sync.Mutex
	// resumePending maps each tracked session to whether another recovery was
	// requested while it was tracked.
	resumePending       map[string]bool
	resumeRecoveryDrops metric.Int64Counter
	quiescenceFailures  metric.Int64Counter
}

// quiescenceWake is a shared, single-slot hint channel. Callers must not close it;
// the workflow stops through context cancellation.
func NewActorWorkflow(store workflowStore, actors actorClient, quiescenceWake chan struct{}, recoveryInterval time.Duration, provider metric.MeterProvider) *ActorWorkflow {
	if provider == nil {
		provider = noop.NewMeterProvider()
	}
	drops, err := sessionMeter(provider).Int64Counter(conv.KagentSessionResumeAbandoned,
		metric.WithUnit(conv.KagentSessionResumeAbandonedUnit), metric.WithDescription(conv.KagentSessionResumeAbandonedDescription))
	if err != nil {
		otel.Handle(fmt.Errorf("create resume recovery counter: %w", err))
		drops = noop.Int64Counter{}
	}
	failures, err := sessionMeter(provider).Int64Counter(conv.KagentSessionQuiescenceFailed,
		metric.WithUnit(conv.KagentSessionQuiescenceFailedUnit), metric.WithDescription(conv.KagentSessionQuiescenceFailedDescription))
	if err != nil {
		otel.Handle(fmt.Errorf("create quiescence failure counter: %w", err))
		failures = noop.Int64Counter{}
	}
	return &ActorWorkflow{store: store, actors: actors, recoveryInterval: recoveryInterval, upgradeSettle: upgradeSettleWindow, quiescenceWake: quiescenceWake, meterProvider: provider,
		resumeRecoveries: make(chan string, resumeRecoveryQueueSize), resumePending: make(map[string]bool, resumeRecoveryQueueSize),
		resumeRecoveryDrops: drops, quiescenceFailures: failures}
}

// WakePushOnRecovery makes crash recovery hint the push worker through wake, a
// shared single-slot channel, so the failed turn's notification is not left to
// the worker's recovery scan. Call it before the workflow is used.
func (w *ActorWorkflow) WakePushOnRecovery(wake chan<- struct{}) { w.pushWake = wake }

func (w *ActorWorkflow) wakePush() {
	select {
	case w.pushWake <- struct{}{}:
	default:
	}
}

// Quiesce durably suspends the runtime without changing the Session's
// logical READY state and records its external snapshot URI. Only a checkpoint
// retains a copy after the Actor advances.
func (w *ActorWorkflow) Quiesce(ctx context.Context, session *apiv1.Session) (*database.SessionTaskSnapshot, error) {
	return w.suspendRuntime(ctx, session, "", true)
}

// suspendRuntime suspends the verified Actor. Without a task boundary to
// restore, an Actor already suspended without a snapshot URI is accepted and
// no snapshot is returned. Synchronous suspension is reentrant, so a worker that
// takes over an expired claim can repeat this call. upgradeTarget names the
// revision an interrupted upgrade may already have moved the Actor to.
func (w *ActorWorkflow) suspendRuntime(ctx context.Context, session *apiv1.Session, upgradeTarget string, requireSnapshot bool) (*database.SessionTaskSnapshot, error) {
	revision, err := w.store.GetRuntimeRevision(ctx, session.GetPreparedRevision())
	if err != nil {
		return nil, fmt.Errorf("load prepared revision: %w", err)
	}
	atespace, name := revision.ActorTemplateAtespace, substrate.ActorName(session.GetId())
	current, err := w.actors.GetActor(ctx, atespace, name)
	if err != nil {
		return nil, err
	}
	if upgradeTarget != "" && !validActorIdentity(current, revision, name) {
		if revision, err = w.store.GetRuntimeRevision(ctx, upgradeTarget); err != nil {
			return nil, fmt.Errorf("load upgrade target revision: %w", err)
		}
	}
	if err := w.verifyActor(ctx, session, revision, current); err != nil {
		return nil, err
	}
	actor, err := w.actors.SuspendActor(ctx, atespace, name)
	if err != nil {
		return nil, fmt.Errorf("suspend Actor %s/%s: %w", atespace, name, err)
	}
	if actor.GetStatus().GetState() != ateapipb.ActorState_ACTOR_STATE_SUSPENDED {
		return nil, fmt.Errorf("suspend Actor %s/%s returned status %s", atespace, name, actor.GetStatus().GetState())
	}
	metadata := actor.GetMetadata()
	if !validActorIdentity(actor, revision, name) || metadata.GetUid() != current.GetMetadata().GetUid() {
		return nil, fmt.Errorf("suspend actor %s/%s returned invalid identity", atespace, name)
	}
	snapshot := substrate.LatestActorSnapshot(actor)
	if substrate.SnapshotURI(snapshot) == "" {
		if !requireSnapshot {
			return nil, nil
		}
		return nil, fmt.Errorf("suspend Actor %s/%s returned no snapshot", atespace, name)
	}
	fidelity := snapshot.GetFidelity()
	if fidelity != ateapipb.SnapshotFidelity_SNAPSHOT_FIDELITY_VOLUMES {
		return nil, fmt.Errorf("actor %s/%s returned invalid snapshot fidelity %s", atespace, name, fidelity)
	}
	return &database.SessionTaskSnapshot{
		Atespace: atespace, URI: substrate.SnapshotURI(snapshot),
		Fidelity: fidelity.String(),
	}, nil
}

// Create provisions the persisted session once, using its pinned checkpoint for
// forks. Retries return current state; an uncertain prior creation blocks execution.
func (w *ActorWorkflow) Create(ctx context.Context, session *apiv1.Session) (*apiv1.Session, error) {
	return w.run(ctx, session.GetId(), apiv1.RuntimeOperation_RUNTIME_OPERATION_CREATE, false)
}

// Suspend is used by controller-owned deadline cleanup when no scheduled task
// can be identified.
// It returns after the Actor and Session are suspended; retries observe the same
// operation rather than issuing a second mutation. It has no public Session RPC.
func (w *ActorWorkflow) Suspend(ctx context.Context, session *apiv1.Session) (*apiv1.Session, error) {
	return w.run(ctx, session.GetId(), apiv1.RuntimeOperation_RUNTIME_OPERATION_SUSPEND, false)
}

// Delete closes admission before stopping and deleting compute. It can supersede
// unissued work and any crash recovery, but never deletes a session while another
// issued call is uncertain. A plain Delete refused for unsettled work settles the
// work of a crashed runtime and tries admission once more; a healthy runtime keeps
// the refusal.
func (w *ActorWorkflow) Delete(ctx context.Context, session *apiv1.Session, force bool) (*apiv1.Session, error) {
	deleted, err := w.run(ctx, session.GetId(), apiv1.RuntimeOperation_RUNTIME_OPERATION_DELETE, force)
	refused := errors.Is(err, database.ErrConflict) || errors.Is(err, database.ErrFailedPrecondition)
	if force || !refused || !w.settleCrashedRuntimeForDelete(ctx, session) {
		return deleted, err
	}
	return w.run(ctx, session.GetId(), apiv1.RuntimeOperation_RUNTIME_OPERATION_DELETE, false)
}

func (w *ActorWorkflow) run(ctx context.Context, sessionID string, requestedKind apiv1.RuntimeOperation, force bool) (*apiv1.Session, error) {
	ctx, cancelAttempt := context.WithTimeout(ctx, database.RuntimeOperationTimeout)
	defer cancelAttempt()
	operation, err := w.store.BeginSessionOperation(ctx, sessionID, requestedKind, force)
	if err != nil {
		return nil, err
	}
	return w.execute(ctx, operation)
}

// execute keeps lifecycle preparation separate from the durable issue boundary.
// Multiple callers may prepare using read-only calls; exactly one can authorize
// runtime mutations for a bounded attempt. Errors retain the operation and its
// resource pins so a client retry can continue it. Session admission still
// serializes lifecycle against runtime writes, idle work, and checkpoints.
func (w *ActorWorkflow) execute(ctx context.Context, operation *database.SessionOperation) (_ *apiv1.Session, err error) {
	sessionID := operation.Instance.Id
	if operation.Instance.Operation == apiv1.RuntimeOperation_RUNTIME_OPERATION_NONE {
		return operationOutcome(operation)
	}
	kind := operation.Instance.Operation
	session := operation.Instance
	revision, err := w.store.GetRuntimeRevision(ctx, session.GetPreparedRevision())
	if err != nil {
		return w.failPreparation(ctx, operation, fmt.Errorf("load prepared revision: %w", err))
	}
	var snapshot *database.SessionTaskSnapshot
	var tagName string
	if kind == apiv1.RuntimeOperation_RUNTIME_OPERATION_CREATE && operation.SourceCheckpointID != nil {
		snapshot, _, err = w.store.GetSessionCheckpointSnapshot(ctx, operation.SourceCheckpointID.String(), session.Creator)
		if err != nil {
			return w.failPreparation(ctx, operation, fmt.Errorf("load pinned checkpoint: %w", err))
		}
		if snapshot == nil || snapshot.URI == "" || snapshot.Atespace == "" || snapshot.Fidelity != "SNAPSHOT_FIDELITY_VOLUMES" {
			return w.failPreparation(ctx, operation, fmt.Errorf("fork requires a retained volume checkpoint"))
		}
		tagName = "checkpoint-" + operation.SourceCheckpointID.String()
	}

	binding := substrate.ActorBinding{Revision: revision.Revision, Atespace: revision.ActorTemplateAtespace, Name: substrate.ActorName(session.Id),
		TemplateAtespace: revision.ActorTemplateAtespace, TemplateName: revision.ActorTemplateName}
	var creation *substrate.ActorCreation
	if kind == apiv1.RuntimeOperation_RUNTIME_OPERATION_CREATE {
		creation = &substrate.ActorCreation{}
		if snapshot != nil {
			creation.Snapshot = &substrate.ActorSnapshot{Tag: &ateapipb.ObjectRef{Atespace: snapshot.Atespace, Name: tagName}, URI: snapshot.URI, Fidelity: ateapipb.SnapshotFidelity_SNAPSHOT_FIDELITY_VOLUMES}
		}
	}
	var transition *substrate.ActorTransition
	switch {
	case database.CrashRecoveryAdmitted(session):
		transition, err = substrate.PrepareActorRevert(ctx, w.actors, binding)
	case kind == apiv1.RuntimeOperation_RUNTIME_OPERATION_DELETE:
		// Deletion may supersede an upgrade that left the Actor on its target
		// template. The recorded UID, verified below, still identifies it.
		transition, err = substrate.PrepareActorDeletion(ctx, w.actors, binding)
	case operation.ExecutorID != uuid.Nil:
		transition, err = substrate.PrepareActorRetry(ctx, w.actors, binding, kind, creation)
	default:
		transition, err = substrate.PrepareActorTransition(ctx, w.actors, binding, kind, creation)
	}
	if err != nil {
		return w.failPreparation(ctx, operation, err)
	}

	if uid := transition.ActorUID(); uid != "" && kind != apiv1.RuntimeOperation_RUNTIME_OPERATION_CREATE {
		if _, err := w.store.GetSessionForRuntime(ctx, session.Id, uid); err != nil {
			if database.CrashRecoveryAdmitted(session) && errors.Is(err, database.ErrNotFound) {
				err = fmt.Errorf("runtime Actor was replaced: %w", substrate.ErrActorUnrecoverable)
			}
			return w.failPreparation(ctx, operation, fmt.Errorf("verify runtime actor UID: %w", err))
		}
	}

	executorID := uuid.New()
	claimed, err := w.store.ClaimSessionOperation(ctx, sessionID, operation.ID, executorID)
	if err != nil {
		return nil, err
	}
	if !claimed {
		// A superseded generation returns a conflict without runtime work.
		current, err := w.store.GetSessionOperation(ctx, sessionID, operation.ID)
		if err != nil {
			return nil, err
		}
		return operationOutcome(current)
	}
	defer func() {
		if err == nil {
			return // Completion already cleared the claim.
		}
		finishCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		err = errors.Join(err, w.store.ReleaseRuntimeOperation(finishCtx, sessionID, operation.ID, executorID))
	}()
	if err := substrate.ApplyActorTransition(ctx, w.actors, transition); err != nil {
		return nil, fmt.Errorf("lifecycle operation %s remains pending: %w", operation.ID, err)
	}
	var authority string
	if kind == apiv1.RuntimeOperation_RUNTIME_OPERATION_CREATE {
		authority = substrate.ActorHost(binding.Atespace, binding.Name, "")
	}

	// A disconnected client must not discard an already known runtime outcome.
	finishCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return w.store.FinishSessionOperation(finishCtx, sessionID, operation.ID, executorID, authority, transition.ActorUID(), "")
}

// failPreparation releases only unissued work. If another caller won, observe
// the same generation instead. Completion returns current state; supersession
// returns a conflict. A local preparation error cannot clear a newer operation.
func (w *ActorWorkflow) failPreparation(ctx context.Context, admitted *database.SessionOperation, cause error) (*apiv1.Session, error) {
	if database.CrashRecoveryAdmitted(admitted.Instance) {
		// Admission already failed the interrupted turn, so clearing the operation
		// would leave a FAILED Session that a retried RevertSession could not
		// continue. Delete can supersede the kept intent, even after a claim. A lost
		// Actor ends the recovery, so it is recorded instead.
		if errors.Is(cause, substrate.ErrActorUnrecoverable) {
			return nil, fmt.Errorf("%w: %w", cause, w.recordLost(ctx, admitted.Instance.Id, admitted.ID, "its Actor is missing or was replaced"))
		}
		return nil, cause
	}
	if admitted.ExecutorID != uuid.Nil {
		return nil, cause // An earlier attempt may have issued work; retain its intent.
	}
	finishCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	_, err := w.store.FinishSessionOperation(finishCtx, admitted.Instance.Id, admitted.ID, uuid.Nil, "", "", "lifecycle preparation failed")
	if errors.Is(err, database.ErrConflict) {
		operation, readErr := w.store.GetSessionOperation(finishCtx, admitted.Instance.Id, admitted.ID)
		if readErr != nil {
			return nil, errors.Join(cause, err, readErr)
		}
		return operationOutcome(operation)
	}
	return nil, errors.Join(cause, err)
}

func operationOutcome(operation *database.SessionOperation) (*apiv1.Session, error) {
	if operation.Instance.Operation == apiv1.RuntimeOperation_RUNTIME_OPERATION_NONE {
		return operation.Instance, nil
	}
	return nil, fmt.Errorf("lifecycle operation %s is pending; runtime effects may be unresolved: %w", operation.ID, database.ErrConflict)
}

// Verify the recorded actor UID before issuing lifecycle work. Names and
// templates alone also match an externally replaced actor, which we must not
// adopt or checkpoint as this session's runtime.
func (w *ActorWorkflow) verifyActor(ctx context.Context, session *apiv1.Session, revision *database.RuntimeRevision, actor *ateapipb.Actor) error {
	if !validActorIdentity(actor, revision, substrate.ActorName(session.Id)) {
		return fmt.Errorf("runtime actor identity or template changed")
	}
	if _, err := w.store.GetSessionForRuntime(ctx, session.Id, actor.GetMetadata().GetUid()); err != nil {
		return fmt.Errorf("verify runtime actor UID: %w", err)
	}
	return nil
}

func validActorIdentity(actor *ateapipb.Actor, revision *database.RuntimeRevision, name string) bool {
	metadata, ref := actor.GetMetadata(), actor.GetActorTemplate()
	return metadata.GetName() == name && metadata.GetAtespace() == revision.ActorTemplateAtespace && metadata.GetUid() != "" &&
		ref.GetAtespace() == revision.ActorTemplateAtespace && ref.GetName() == revision.ActorTemplateName
}
