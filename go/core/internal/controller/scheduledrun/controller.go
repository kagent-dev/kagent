package scheduledrun

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	a2atype "github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2asrv"
	"github.com/google/uuid"
	"sigs.k8s.io/controller-runtime/pkg/manager"

	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
	"github.com/kagent-dev/kagent/go/core/internal/database"
	"github.com/kagent-dev/kagent/go/core/internal/scheduling"
	sessionsvc "github.com/kagent-dev/kagent/go/core/internal/service/session"
	"github.com/kagent-dev/kagent/go/core/pkg/auth"
	"github.com/kagent-dev/kagent/go/pkg/logging"
)

type controllerStore interface {
	ReserveScheduledRunExecutionSession(context.Context, uuid.UUID, string) (*apiv1.ScheduledRunExecution, error)
	ClaimScheduledRunDispatch(context.Context, database.ScheduledRunExecutionLease) error
	LeaseScheduledRunExecutions(context.Context, int) ([]database.LeasedScheduledRunExecution, error)
	UpdateScheduledRunExecution(context.Context, database.ScheduledRunExecutionLease, database.ScheduledRunExecutionProgress) error
	GetSession(context.Context, string, string) (*apiv1.Session, error)
	GetAcceptedMessage(context.Context, string, string) (string, *a2atype.Message, error)
	RetryUnacceptedScheduledRun(context.Context, database.ScheduledRunExecutionLease) error
	ScheduledMessageMayRun(context.Context, string, string) (bool, error)
}

type controllerWorkflow interface {
	Create(context.Context, *apiv1.Session) (*apiv1.Session, error)
	Suspend(context.Context, *apiv1.Session) (*apiv1.Session, error)
	Delete(context.Context, *apiv1.Session, bool) (*apiv1.Session, error)
	Revert(context.Context, *apiv1.Session) (*apiv1.Session, error)
}

// cancellationGrace bounds how long an execution in a shared Session waits past
// its deadline for its task to stop. Later executions of that Session queue
// behind it, so an unbounded wait would stall the schedule.
const cancellationGrace = 2 * time.Minute

// Controller reconciles executions on every replica. SQL leases fence status
// writes; a durable dispatch claim prevents resending after an uncertain result.
type Controller struct {
	store        controllerStore
	workflow     controllerWorkflow
	gateway      a2asrv.RequestHandler
	pollInterval time.Duration
	// automaticRecovery mirrors sessions.automaticRecovery: whether the control
	// plane may revert a Session whose runtime crashed without being asked.
	automaticRecovery bool
}

var _ manager.LeaderElectionRunnable = (*Controller)(nil)
var _ manager.Runnable = (*Controller)(nil)

func NewController(store controllerStore, workflow controllerWorkflow, gateway a2asrv.RequestHandler, pollInterval time.Duration, automaticRecovery bool) *Controller {
	return &Controller{store: store, workflow: workflow, gateway: gateway, pollInterval: pollInterval, automaticRecovery: automaticRecovery}
}

func (*Controller) NeedLeaderElection() bool { return false }

func (c *Controller) Start(ctx context.Context) error {
	if c.pollInterval <= 0 {
		return fmt.Errorf("scheduled run execution poll interval must be positive")
	}
	ctx = auth.AuthSessionTo(ctx, auth.ControlPlaneSession{})
	ticker := time.NewTicker(c.pollInterval)
	defer ticker.Stop()
	for {
		if err := c.tick(ctx); err != nil && ctx.Err() == nil {
			logging.FromContext(ctx).ErrorContext(ctx, "failed to reconcile scheduled executions", "error", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

func (c *Controller) tick(ctx context.Context) error {
	leases, err := c.store.LeaseScheduledRunExecutions(ctx, 8)
	if err != nil {
		return err
	}
	var wg sync.WaitGroup
	for _, lease := range leases {
		wg.Go(func() {
			// A send waits up to ten seconds for a busy Session before it is
			// refused. Leave room in the 30-second lease to requeue the refused
			// send and persist the result, five seconds each.
			attemptCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
			err := c.reconcile(attemptCtx, lease)
			cancel()
			if err != nil && ctx.Err() == nil {
				logging.FromContext(ctx).ErrorContext(ctx, "failed to advance scheduled execution", "execution_id", lease.Execution.GetId(), "error", err)
			}
			if ctx.Err() != nil || lease.Execution.GetCompletedAt() != nil {
				return
			}
			persistCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			if err := c.store.UpdateScheduledRunExecution(persistCtx, lease.Lease, database.ScheduledRunExecutionProgress{State: lease.Execution.GetState(), TaskID: lease.Execution.GetTaskId(), FailureReason: lease.Execution.GetFailureReason()}); err != nil {
				logging.FromContext(ctx).ErrorContext(ctx, "failed to persist scheduled execution", "execution_id", lease.Execution.GetId(), "error", err)
			}
		})
	}
	wg.Wait()
	return nil
}

func (c *Controller) reconcile(ctx context.Context, leased database.LeasedScheduledRunExecution) error {
	execution := leased.Execution
	expired := !time.Now().Before(execution.GetDeadline().AsTime())
	if execution.GetSessionId() == "" {
		if expired {
			finishExecution(execution, apiv1.ScheduledRunExecutionState_SCHEDULED_RUN_EXECUTION_STATE_TIMED_OUT, "Execution deadline elapsed")
			return nil
		}
		linked, err := c.store.ReserveScheduledRunExecutionSession(ctx, leased.Lease.ExecutionID, execution.GetCreator())
		if err != nil {
			return err
		}
		execution.SessionId = linked.GetSessionId()
		if linked.GetState() == apiv1.ScheduledRunExecutionState_SCHEDULED_RUN_EXECUTION_STATE_TIMED_OUT {
			// Reservation already persisted expiry under its row lock.
			finishExecution(execution, linked.GetState(), linked.GetFailureReason())
			execution.CompletedAt = linked.GetCompletedAt()
			return nil
		}
	}
	session, err := c.store.GetSession(ctx, execution.GetSessionId(), execution.GetCreator())
	if errors.Is(err, database.ErrNotFound) {
		finishExecution(execution, apiv1.ScheduledRunExecutionState_SCHEDULED_RUN_EXECUTION_STATE_FAILED, "Session was deleted")
		return nil
	}
	if err != nil {
		return err
	}
	ctx = a2atype.AttachTenant(ctx, session.GetAgent().GetRef().GetNamespace()+"/"+session.GetAgent().GetRef().GetName())
	// A lost response may precede persisting the returned task ID. Recover it
	// from the original message, including at expiry when sending is forbidden.
	task, err := c.executionTask(ctx, execution)
	if err != nil {
		return err
	}
	if task != nil && task.Status.State.Terminal() {
		observeTask(execution, task)
		return nil
	}
	if leased.SharedSession {
		if expired {
			return c.expireShared(ctx, execution, session)
		}
		// The schedule never replaces its Session, so nothing can run this
		// execution once the Session is going away.
		if reason := sharedSessionUnusable(session); reason != "" && execution.GetTaskId() == "" && execution.GetState() == apiv1.ScheduledRunExecutionState_SCHEDULED_RUN_EXECUTION_STATE_PENDING {
			finishExecution(execution, apiv1.ScheduledRunExecutionState_SCHEDULED_RUN_EXECUTION_STATE_FAILED, reason)
			return nil
		}
	}
	if expired {
		stopped, err := c.stop(ctx, execution, session, task)
		if err != nil {
			return err
		}
		// Cancellation requested for this deadline is a timeout even if the
		// runtime clock trails ours. Preserve other outcomes that won the race.
		if stopped != nil && stopped.Status.State.Terminal() && stopped.Status.State != a2atype.TaskStateCanceled && stopped.Status.Timestamp != nil && !stopped.Status.Timestamp.After(execution.GetDeadline().AsTime()) {
			observeTask(execution, stopped)
			return nil
		}
		finishExecution(execution, apiv1.ScheduledRunExecutionState_SCHEDULED_RUN_EXECUTION_STATE_TIMED_OUT, "Execution deadline elapsed")
		return nil
	}
	if execution.GetTaskId() != "" || execution.GetState() == apiv1.ScheduledRunExecutionState_SCHEDULED_RUN_EXECUTION_STATE_RUNNING {
		// The runtime persists independently. Reconciliation only needs the
		// stored outcome and never opens a stream to keep execution alive. A
		// claimed send without a task ID remains uncertain until history appears
		// or the deadline expires; sending again could duplicate native work.
		if !leased.SharedSession || execution.GetTaskId() != "" {
			return nil
		}
		// An uncertain send holds every later execution of a shared Session, so
		// settle it as soon as it can be: once the dispatch is released and
		// history has no such message, the runtime never accepted it. That
		// covers a send that failed before reaching the runtime, such as an
		// attempt that ran out while the Session recovered or a failed dial.
		mayRun, err := c.store.ScheduledMessageMayRun(ctx, session.GetId(), scheduling.MessageIDPrefix+execution.GetId())
		if err != nil || mayRun {
			return err
		}
		return c.requeue(ctx, leased, errSendUnsent)
	}
	dispatchCtx, cancel := context.WithDeadline(ctx, execution.GetDeadline().AsTime())
	defer cancel()
	if session.GetState() == apiv1.RuntimeState_RUNTIME_STATE_CREATING {
		session, err = c.workflow.Create(dispatchCtx, session)
		if err != nil {
			return err
		}
	}
	if session.GetState() != apiv1.RuntimeState_RUNTIME_STATE_READY || session.GetOperation() != apiv1.RuntimeOperation_RUNTIME_OPERATION_NONE {
		return fmt.Errorf("scheduled session %s is not ready for dispatch", session.GetId())
	}
	if err := c.store.ClaimScheduledRunDispatch(ctx, leased.Lease); err != nil {
		return err
	}
	execution.State = apiv1.ScheduledRunExecutionState_SCHEDULED_RUN_EXECUTION_STATE_RUNNING
	message := a2atype.NewMessage(a2atype.MessageRoleUser, a2atype.NewTextPart(execution.GetPrompt()))
	message.ID = scheduling.MessageIDPrefix + execution.GetId()
	message.ContextID = session.GetId()
	events := c.gateway.SendStreamingMessage(dispatchCtx, &a2atype.SendMessageRequest{Message: message})
	// The runtime assigns the task ID. Return after its first event; a lost
	// response is recovered by the original message on the next reconciliation.
	for event, err := range events {
		if event == nil && sessionsvc.IsUnacceptedSend(err) {
			return c.requeue(ctx, leased, err)
		}
		if event != nil && event.TaskInfo().TaskID != "" {
			execution.TaskId = string(event.TaskInfo().TaskID)
			execution.State, execution.FailureReason = apiv1.ScheduledRunExecutionState_SCHEDULED_RUN_EXECUTION_STATE_RUNNING, ""
		}
		if task, ok := event.(*a2atype.Task); ok {
			observeTask(execution, task)
		}
		return err
	}
	return nil
}

// errSendUnsent explains a requeue after a send that failed without a refusal.
var errSendUnsent = errors.New("the last send did not reach the runtime")

// requeue returns a refused send to pending. The Session was not yet available,
// or busy with another turn; pending executions are its queue, so this one is
// sent again on a later attempt until its deadline.
func (c *Controller) requeue(ctx context.Context, leased database.LeasedScheduledRunExecution, refusal error) error {
	// The refusal may have used up the attempt. Without this write the execution
	// would stay claimed and wait out its deadline for a send that never happened.
	retryCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := c.store.RetryUnacceptedScheduledRun(retryCtx, leased.Lease); err != nil {
		return fmt.Errorf("requeue refused send: %w", errors.Join(err, refusal))
	}
	leased.Execution.State = apiv1.ScheduledRunExecutionState_SCHEDULED_RUN_EXECUTION_STATE_PENDING
	leased.Execution.FailureReason = "Waiting for the session: " + refusal.Error()
	return nil
}

// sharedSessionUnusable explains why a schedule's Session can never run another
// execution, or returns "" while it still can.
func sharedSessionUnusable(session *apiv1.Session) string {
	switch {
	case database.RuntimeLost(session):
		return "Session runtime was lost"
	case session.GetState() == apiv1.RuntimeState_RUNTIME_STATE_DELETING || session.GetOperation() == apiv1.RuntimeOperation_RUNTIME_OPERATION_DELETE:
		return "Session was deleted"
	}
	return ""
}

// expireShared ends an execution of a shared Session at its deadline. It stops
// only the execution's own task, parked ones included, and never suspends or
// deletes the Session, which holds other work.
func (c *Controller) expireShared(ctx context.Context, execution *apiv1.ScheduledRunExecution, session *apiv1.Session) error {
	const elapsed = "Execution deadline elapsed"
	if execution.GetTaskId() == "" {
		if execution.GetState() == apiv1.ScheduledRunExecutionState_SCHEDULED_RUN_EXECUTION_STATE_RUNNING {
			// A claimed send may still be accepted. Finishing now would let the
			// next execution overlap it and lose the task that has to be stopped.
			mayRun, err := c.store.ScheduledMessageMayRun(ctx, session.GetId(), scheduling.MessageIDPrefix+execution.GetId())
			if err != nil {
				return err
			}
			if mayRun {
				execution.FailureReason = elapsed + "; waiting for its dispatch to settle"
				return nil
			}
		}
		finishExecution(execution, apiv1.ScheduledRunExecutionState_SCHEDULED_RUN_EXECUTION_STATE_TIMED_OUT, elapsed)
		return nil
	}
	stopped, err := c.gateway.CancelTask(ctx, &a2atype.CancelTaskRequest{ID: a2atype.TaskID(execution.GetTaskId())})
	if err == nil && stopped != nil && stopped.Status.State.Terminal() {
		// Cancellation requested for this deadline is a timeout even if the
		// runtime clock trails ours. Preserve other outcomes that won the race.
		if stopped.Status.State != a2atype.TaskStateCanceled && stopped.Status.Timestamp != nil && !stopped.Status.Timestamp.After(execution.GetDeadline().AsTime()) {
			observeTask(execution, stopped)
			return nil
		}
		finishExecution(execution, apiv1.ScheduledRunExecutionState_SCHEDULED_RUN_EXECUTION_STATE_TIMED_OUT, elapsed)
		return nil
	}
	if err != nil && c.automaticRecovery {
		// A crashed runtime cannot cancel and leaves its turn open, refusing
		// every later send. Revert restores it only after verifying the crash,
		// which settles this task, and leaves a live runtime alone. It discards
		// the interrupted turn, so it runs only where automatic recovery is on;
		// otherwise the execution times out after the grace and the Session
		// waits for its owner to recover it.
		if _, revertErr := c.workflow.Revert(ctx, session); revertErr != nil {
			err = errors.Join(err, revertErr)
		}
	}
	if time.Since(execution.GetDeadline().AsTime()) > cancellationGrace {
		finishExecution(execution, apiv1.ScheduledRunExecutionState_SCHEDULED_RUN_EXECUTION_STATE_TIMED_OUT, elapsed+"; its task could not be stopped and the session may need recovery")
		return err
	}
	execution.FailureReason = elapsed + "; waiting for its task to stop"
	return err
}

// executionTask only reads persisted history. Once linked, the stored task ID
// is the sole execution identity. An unlinked execution is recovered through
// its original message, which also links it before the task is readable.
func (c *Controller) executionTask(ctx context.Context, execution *apiv1.ScheduledRunExecution) (*a2atype.Task, error) {
	if execution.GetTaskId() == "" {
		taskID, _, err := c.store.GetAcceptedMessage(ctx, execution.GetSessionId(), scheduling.MessageIDPrefix+execution.GetId())
		if errors.Is(err, database.ErrNotFound) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		execution.TaskId = taskID
	}
	zero := 0
	task, err := c.gateway.GetTask(ctx, &a2atype.GetTaskRequest{ID: a2atype.TaskID(execution.GetTaskId()), HistoryLength: &zero})
	if errors.Is(err, a2atype.ErrTaskNotFound) {
		return nil, nil
	}
	return task, err
}

func (c *Controller) stop(ctx context.Context, execution *apiv1.ScheduledRunExecution, session *apiv1.Session, task *a2atype.Task) (*a2atype.Task, error) {
	if task != nil && (task.Status.State.Terminal() || task.Status.State == a2atype.TaskStateInputRequired || task.Status.State == a2atype.TaskStateAuthRequired) {
		return task, nil
	}
	if execution.GetTaskId() != "" {
		return c.gateway.CancelTask(ctx, &a2atype.CancelTaskRequest{ID: a2atype.TaskID(execution.GetTaskId())})
	}
	// No invocation was accepted; clean up the ordinary session lifecycle.
	if session.GetState() == apiv1.RuntimeState_RUNTIME_STATE_CREATING {
		_, err := c.workflow.Delete(ctx, session, false)
		return nil, err
	}
	_, err := c.workflow.Suspend(ctx, session)
	return nil, err
}

func observeTask(execution *apiv1.ScheduledRunExecution, task *a2atype.Task) {
	execution.TaskId = string(task.ID)
	switch {
	case task.Status.State.Terminal() && task.Status.Timestamp != nil && task.Status.Timestamp.After(execution.GetDeadline().AsTime()):
		finishExecution(execution, apiv1.ScheduledRunExecutionState_SCHEDULED_RUN_EXECUTION_STATE_TIMED_OUT, "Execution deadline elapsed")
	case task.Status.State == a2atype.TaskStateCompleted:
		finishExecution(execution, apiv1.ScheduledRunExecutionState_SCHEDULED_RUN_EXECUTION_STATE_SUCCEEDED, "")
	case task.Status.State.Terminal():
		finishExecution(execution, apiv1.ScheduledRunExecutionState_SCHEDULED_RUN_EXECUTION_STATE_FAILED, "A2A task "+string(task.Status.State))
	default:
		execution.State = apiv1.ScheduledRunExecutionState_SCHEDULED_RUN_EXECUTION_STATE_RUNNING
	}
}

func finishExecution(execution *apiv1.ScheduledRunExecution, state apiv1.ScheduledRunExecutionState, reason string) {
	execution.State, execution.FailureReason = state, reason
}
