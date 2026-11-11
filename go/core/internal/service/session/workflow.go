package session

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	ateapipb "go.ate.dev/substrate/api/ateapi/v1"
	"go.opentelemetry.io/otel/metric"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
	"github.com/kagent-dev/kagent/go/core/internal/database"
	"github.com/kagent-dev/kagent/go/core/internal/substrate"
)

type workflowStore interface {
	GetSessionGeneration(context.Context, string) (*database.SessionGeneration, error)
	BeginCrashedSessionRecovery(context.Context, *database.SessionGeneration, database.SessionTaskSnapshot) (*database.SessionOperation, error)
	RecordLostSessionRuntime(context.Context, string, uuid.UUID, string) (*apiv1.Session, error)
	ClaimSessionQuiescence(context.Context) (*database.SessionQuiescence, error)
	ClaimStaleSessionQuiescence(context.Context, time.Duration) (*database.SessionQuiescence, error)
	ReleaseSessionQuiescence(context.Context, *database.SessionQuiescence) error
	RetireSessionQuiescence(context.Context, *database.SessionQuiescence) error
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
	quiescenceWake   chan struct{}
	meterProvider    metric.MeterProvider
	// staleClaim is how old an unrecorded quiescence claim must be before this
	// workflow reconciles it against Substrate.
	staleClaim time.Duration
}

// quiescenceWake is a shared, single-slot hint channel. Callers must not close it;
// the workflow stops through context cancellation.
func NewActorWorkflow(store workflowStore, actors actorClient, quiescenceWake chan struct{}, recoveryInterval time.Duration, provider metric.MeterProvider) *ActorWorkflow {
	return &ActorWorkflow{store: store, actors: actors, recoveryInterval: recoveryInterval, quiescenceWake: quiescenceWake, meterProvider: provider, staleClaim: defaultStaleQuiescenceClaim}
}

// Quiesce durably suspends the runtime without changing the Session's
// logical READY state and records its external snapshot URI. Only a checkpoint
// retains a copy after the Actor advances.
func (w *ActorWorkflow) Quiesce(ctx context.Context, session *apiv1.Session) (*database.SessionTaskSnapshot, error) {
	revision, err := w.store.GetRuntimeRevision(ctx, session.GetPreparedRevision())
	if err != nil {
		return nil, fmt.Errorf("load prepared revision: %w", err)
	}
	atespace, name := revision.ActorTemplateAtespace, substrate.ActorName(session.GetId())
	current, err := w.actors.GetActor(ctx, atespace, name)
	if err != nil {
		return nil, err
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

// quiescenceOutcome is what a stranded suspension turned out to be.
type quiescenceOutcome int

const (
	// quiescenceUnknown keeps the claim: something is still in flight, or the
	// snapshot is not durable yet, and reopening the session would race it.
	quiescenceUnknown quiescenceOutcome = iota
	// quiescenceSuspended means the Actor was suspended after all and the
	// snapshot it left behind is the one the boundary owes.
	quiescenceSuspended
	// quiescenceNotSuspended means the suspension did not happen and can be
	// retried, so the session is admitted again in the meantime.
	quiescenceNotSuspended
	// quiescenceGone means there is no Actor left to suspend, now or later.
	quiescenceGone
	// quiescenceAbandoned means repeated attempts to finish a SUSPENDING Actor
	// failed, so the boundary is retired without a snapshot to unblock
	// cancellation and deletion.
	quiescenceAbandoned
)

// reconcileQuiescence settles a suspension whose outcome was never recorded.
// For a RUNNING, SUSPENDED, or missing Actor, Substrate's view alone decides
// the outcome. For an Actor left SUSPENDING past the claim age, the issuing
// worker is already out of its 2-minute call, so calling SuspendActor joins
// Substrate's re-entrant suspend workflow and finishes it. If that still fails
// after maxStrandedSuspendAttempts takeovers, the boundary is retired without
// a snapshot so the session cannot remain undeletable forever.
//
// Everything else that is not plainly settled (resuming, reverting, deleting,
// crashed, or suspended with an upload still in flight) keeps the claim.
func (w *ActorWorkflow) reconcileQuiescence(ctx context.Context, session *apiv1.Session, attempts int) (*database.SessionTaskSnapshot, quiescenceOutcome, error) {
	revision, err := w.store.GetRuntimeRevision(ctx, session.GetPreparedRevision())
	if err != nil {
		return nil, quiescenceUnknown, fmt.Errorf("load prepared revision: %w", err)
	}
	atespace, name := revision.ActorTemplateAtespace, substrate.ActorName(session.GetId())
	actor, err := w.actors.GetActor(ctx, atespace, name)
	if status.Code(err) == codes.NotFound {
		return nil, quiescenceGone, nil
	}
	if err != nil {
		return nil, quiescenceUnknown, err
	}
	if err := w.verifyActor(ctx, session, revision, actor); err != nil {
		return nil, quiescenceUnknown, err
	}
	switch actor.GetStatus().GetState() {
	case ateapipb.ActorState_ACTOR_STATE_SUSPENDED:
		if snapshot, ok := completedVolumesSnapshot(atespace, actor); ok {
			return snapshot, quiescenceSuspended, nil
		}
		// Suspended with an upload still in flight or a weaker snapshot than
		// the boundary owes. A later pass reads the finished one.
		return nil, quiescenceUnknown, nil
	case ateapipb.ActorState_ACTOR_STATE_RUNNING:
		return nil, quiescenceNotSuspended, nil
	case ateapipb.ActorState_ACTOR_STATE_SUSPENDING:
		return w.finishStrandedSuspend(ctx, session, revision, actor, attempts)
	default:
		// Resuming, reverting, deleting or crashed. Reopening while a lifecycle
		// operation is in progress would race it, and a crash has its own
		// recovery, which retires this claim rather than racing it.
		return nil, quiescenceUnknown, nil
	}
}

func (w *ActorWorkflow) finishStrandedSuspend(ctx context.Context, session *apiv1.Session, revision *database.RuntimeRevision, current *ateapipb.Actor, attempts int) (*database.SessionTaskSnapshot, quiescenceOutcome, error) {
	atespace, name := revision.ActorTemplateAtespace, substrate.ActorName(session.GetId())
	suspended, suspendErr := w.actors.SuspendActor(ctx, atespace, name)
	if suspendErr == nil {
		if !validActorIdentity(suspended, revision, name) || suspended.GetMetadata().GetUid() != current.GetMetadata().GetUid() {
			return nil, quiescenceUnknown, fmt.Errorf("finish suspending Actor %s/%s returned invalid identity", atespace, name)
		}
		if suspended.GetStatus().GetState() == ateapipb.ActorState_ACTOR_STATE_SUSPENDED {
			if snapshot, ok := completedVolumesSnapshot(atespace, suspended); ok {
				return snapshot, quiescenceSuspended, nil
			}
			suspendErr = fmt.Errorf("finish suspending Actor %s/%s returned incomplete snapshot", atespace, name)
		} else {
			suspendErr = fmt.Errorf("finish suspending Actor %s/%s left it %s", atespace, name, suspended.GetStatus().GetState())
		}
	} else {
		if status.Code(suspendErr) == codes.NotFound {
			return nil, quiescenceGone, nil
		}
		suspendErr = fmt.Errorf("finish suspending Actor %s/%s: %w", atespace, name, suspendErr)
	}

	if errors.Is(ctx.Err(), context.Canceled) || attempts < maxStrandedSuspendAttempts {
		return nil, quiescenceUnknown, suspendErr
	}

	// Before abandoning a claim that hit the attempt limit, re-check the Actor
	// so a suspension that actually crashed, finished, or reverted to RUNNING
	// is handled according to its real state rather than retired without a snapshot.
	checkCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	latest, getErr := w.actors.GetActor(checkCtx, atespace, name)
	if status.Code(getErr) == codes.NotFound {
		return nil, quiescenceGone, nil
	}
	if getErr == nil && w.verifyActor(checkCtx, session, revision, latest) == nil {
		switch latest.GetStatus().GetState() {
		case ateapipb.ActorState_ACTOR_STATE_SUSPENDED:
			if snapshot, ok := completedVolumesSnapshot(atespace, latest); ok {
				return snapshot, quiescenceSuspended, nil
			}
		case ateapipb.ActorState_ACTOR_STATE_RUNNING:
			return nil, quiescenceNotSuspended, nil
		case ateapipb.ActorState_ACTOR_STATE_CRASHED:
			// A crashed Actor cannot finish suspending; keep the claim so crash
			// recovery (RevertSession / automaticRecovery) owns it.
			return nil, quiescenceUnknown, suspendErr
		}
	}
	return nil, quiescenceAbandoned, suspendErr
}

func completedVolumesSnapshot(atespace string, actor *ateapipb.Actor) (*database.SessionTaskSnapshot, bool) {
	snapshot := substrate.LatestActorSnapshot(actor)
	uri, fidelity := substrate.SnapshotURI(snapshot), snapshot.GetFidelity()
	if uri == "" || fidelity != ateapipb.SnapshotFidelity_SNAPSHOT_FIDELITY_VOLUMES {
		return nil, false
	}
	return &database.SessionTaskSnapshot{Atespace: atespace, URI: uri, Fidelity: fidelity.String()}, true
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
// issued call is uncertain.
func (w *ActorWorkflow) Delete(ctx context.Context, session *apiv1.Session, force bool) (*apiv1.Session, error) {
	return w.run(ctx, session.GetId(), apiv1.RuntimeOperation_RUNTIME_OPERATION_DELETE, force)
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
