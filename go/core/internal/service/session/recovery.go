package session

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	ateapipb "go.ate.dev/substrate/api/ateapi/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
	"github.com/kagent-dev/kagent/go/core/internal/database"
	"github.com/kagent-dev/kagent/go/core/internal/substrate"
)

// errRuntimeUnrecoverable tells the client to delete the Session. Transient
// Substrate and database failures must not wrap it, so they stay retryable.
var errRuntimeUnrecoverable = fmt.Errorf("runtime cannot be recovered: %w", database.ErrFailedPrecondition)

type crashObservation struct {
	generation *database.SessionGeneration
	actor      *ateapipb.Actor
}

// actorLostError reports why the recorded Actor cannot be recovered, and the
// generation it was observed under.
type actorLostError struct {
	operationID uuid.UUID
	reason      string
}

func (e *actorLostError) Error() string { return "runtime is lost because " + e.reason }

func (o crashObservation) crashed() bool {
	return o.actor.GetStatus().GetState() == ateapipb.ActorState_ACTOR_STATE_CRASHED
}

// observeCrash reports a missing, replaced, or retemplated Actor as an
// actorLostError, never as a crash: reverting it would restore the wrong runtime.
//
// The generation is read before the Actor. A concurrent revert keeps the Actor UID
// and returns to READY, so only the generation shows that an observation predates
// it. The UID changes only through a lifecycle operation, so admission's locked
// generation check also rejects a stale UID.
func (w *ActorWorkflow) observeCrash(ctx context.Context, session *apiv1.Session) (crashObservation, error) {
	generation, err := w.store.GetSessionGeneration(ctx, session.Id)
	if errors.Is(err, database.ErrNotFound) {
		return crashObservation{}, fmt.Errorf("runtime Session was deleted: %w", errRuntimeUnrecoverable)
	}
	if err != nil {
		return crashObservation{}, err
	}
	binding := substrate.ActorBinding{Atespace: generation.TemplateAtespace, Name: substrate.ActorName(session.Id),
		TemplateAtespace: generation.TemplateAtespace, TemplateName: generation.TemplateName}
	actor, err := w.actors.GetActor(ctx, binding.Atespace, binding.Name)
	if status.Code(err) == codes.NotFound {
		return crashObservation{}, &actorLostError{operationID: generation.OperationID, reason: "its Actor is missing"}
	}
	if err != nil {
		return crashObservation{}, err
	}
	if !binding.Matches(actor) {
		return crashObservation{}, &actorLostError{operationID: generation.OperationID, reason: "its Actor identity or template changed"}
	}
	if actor.GetMetadata().GetUid() != generation.ActorUID {
		return crashObservation{}, &actorLostError{operationID: generation.OperationID, reason: "its Actor was replaced"}
	}
	return crashObservation{generation: generation, actor: actor}, nil
}

// recordLost stores a lost runtime so later sends and reverts fail from
// PostgreSQL. A newer generation makes the observation stale, so that conflict
// stays retryable rather than reporting the runtime unrecoverable.
func (w *ActorWorkflow) recordLost(ctx context.Context, sessionID string, operationID uuid.UUID, reason string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	message := "Runtime cannot be recovered because " + reason + "; start another conversation"
	_, err := w.store.RecordLostSessionRuntime(ctx, sessionID, operationID, message)
	if errors.Is(err, database.ErrNotFound) {
		return fmt.Errorf("runtime Session was deleted: %w", errRuntimeUnrecoverable)
	}
	if err != nil {
		return fmt.Errorf("runtime is lost because %s, but recording it failed: %w", reason, err)
	}
	w.wakePush()
	return fmt.Errorf("%s: %w", message, errRuntimeUnrecoverable)
}

// Revert restores a confirmed crashed runtime without replaying its interrupted turn.
// The caller retries an admitted recovery until it succeeds; with automatic
// recovery on, CrashSweeper is one such caller. A runtime that is not crashed,
// including after a revert whose response was lost, is returned unchanged. A lost
// runtime is recorded once and then answered from the stored Session.
func (w *ActorWorkflow) Revert(ctx context.Context, session *apiv1.Session) (*apiv1.Session, error) {
	if database.RuntimeLost(session) {
		return nil, fmt.Errorf("%s: %w", session.GetFailure().GetMessage(), errRuntimeUnrecoverable)
	}
	if database.CrashRecoveryAdmitted(session) {
		return w.run(ctx, session.Id, apiv1.RuntimeOperation_RUNTIME_OPERATION_REVERT, false)
	}
	// Another lifecycle operation owns the Actor; a retry converges once it finishes.
	if session.Operation != apiv1.RuntimeOperation_RUNTIME_OPERATION_NONE {
		return nil, database.ErrConflict
	}
	if !database.LifecycleIdle(session) {
		return session, nil
	}
	// run bounds a joined attempt. Admission bounds its own reads and execution.
	ctx, cancel := context.WithTimeout(ctx, database.RuntimeOperationTimeout)
	defer cancel()
	operation, err := w.admitCrashRecovery(ctx, session)
	if err != nil {
		return nil, err
	}
	if operation == nil {
		return session, nil
	}
	return w.execute(ctx, operation)
}

// admitCrashRecovery settles the open work of a Session whose recorded Actor
// crashed and admits its revert, without executing it. It returns nil without an
// error for a runtime that did not crash. A missing or replaced Actor is recorded
// as lost, which also settles its work, and reported as errRuntimeUnrecoverable.
func (w *ActorWorkflow) admitCrashRecovery(ctx context.Context, session *apiv1.Session) (*database.SessionOperation, error) {
	observed, err := w.observeCrash(ctx, session)
	if lost, ok := errors.AsType[*actorLostError](err); ok {
		return nil, w.recordLost(ctx, session.Id, lost.operationID, lost.reason)
	}
	if err != nil {
		return nil, err
	}
	if !observed.crashed() {
		return nil, nil
	}
	actor := observed.actor
	snapshot := substrate.LatestDurableActorSnapshot(actor)
	operation, err := w.store.BeginCrashedSessionRecovery(ctx, observed.generation, database.SessionTaskSnapshot{
		Atespace: actor.GetMetadata().GetAtespace(), URI: substrate.SnapshotURI(snapshot),
		Fidelity: snapshot.GetFidelity().String(),
	})
	if err == nil {
		// Admission failed the turn and queued its push notification.
		w.wakePush()
	}
	return operation, err
}

// settleCrash is the fast half of Revert: it fails the open work of a crashed
// runtime and admits its revert, which a later Revert executes. It reports whether
// a revert awaits execution, including one admitted earlier. CrashSweeper settles
// every Session before it restores any, so a slow restore delays no notification.
func (w *ActorWorkflow) settleCrash(ctx context.Context, session *apiv1.Session) (bool, error) {
	if database.CrashRecoveryAdmitted(session) {
		return true, nil
	}
	if !database.LifecycleIdle(session) {
		return false, nil
	}
	operation, err := w.admitCrashRecovery(ctx, session)
	return operation != nil, err
}

// RuntimeCrashed reports whether Substrate confirms that the Session's recorded
// Actor crashed. It changes nothing: a missing or replaced Actor is an error here
// and is recorded only by Revert or Delete.
func (w *ActorWorkflow) RuntimeCrashed(ctx context.Context, session *apiv1.Session) (bool, error) {
	observed, err := w.observeCrash(ctx, session)
	if err != nil {
		return false, err
	}
	return observed.crashed(), nil
}

// settleCrashedRuntimeForDelete lets a plain Delete proceed when only a crashed
// runtime's unsettled work refused it: a dead runtime never finishes its turn, so
// the refusal would otherwise last until a client sent another message. It reports
// whether the work was settled, and so whether admission is worth one more try.
func (w *ActorWorkflow) settleCrashedRuntimeForDelete(ctx context.Context, session *apiv1.Session) bool {
	if !database.LifecycleIdle(session) {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, database.RuntimeOperationTimeout)
	defer cancel()
	operation, err := w.admitCrashRecovery(ctx, session)
	return operation != nil || errors.Is(err, errRuntimeUnrecoverable)
}
