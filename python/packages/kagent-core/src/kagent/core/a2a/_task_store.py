"""Runtime A2A persistence through the session-scoped controller TaskStore."""

import asyncio
import uuid
from pathlib import Path
from typing import AsyncIterator, cast
from uuid import UUID

import grpc
from a2a.server.agent_execution import AgentExecutor
from a2a.server.context import ServerCallContext
from a2a.server.request_handlers import DefaultRequestHandlerV2
from a2a.server.request_handlers.request_handler import validate_request_params
from a2a.server.tasks import TaskStore
from a2a.types import a2a_pb2
from a2a.utils.errors import InternalError, InvalidParamsError, UnsupportedOperationError
from kagent.runtime.v1 import task_store_pb2

from kagent.core._grpc import AsyncControllerClient

from ._idle import IdleMonitor
from ._telemetry import TelemetryExecutor, TelemetryRequestHandlerMixin

_VERSION = "kagent.task_store.versions"
# The task as the controller stored it at each version in _VERSION.
_SAVED = "kagent.task_store.saved"
_PERSISTED = "kagent.task_store.persisted"
_NATIVE_SETTLED = "kagent.task_store.native_settled"
_PRODUCER = "kagent.task_store.producer"
_FAILED_SAVE = "kagent.task_store.failed_save"
# Mirror RuntimeIdentityPath and DispatchHeader in go/api/a2a/runtime.go.
_IDENTITY_PATH = Path("/run/kagent/identity/name")
_DISPATCH_HEADER = "x-kagent-dispatch-id"
# Mirror RuntimeDrainingReason and RuntimeDrainAbortedMessage in go/api/a2a/runtime.go.
# The reason code travels as the error message: this SDK cannot attach ErrorInfo metadata.
RUNTIME_DRAINING_REASON = "KAGENT_RUNTIME_DRAINING"
RUNTIME_DRAIN_ABORTED_MESSAGE = "The agent's worker shut down before this turn finished. Send the message again."
# The idle activity whose settlement a boundary save reports.
_IDLE_ACTIVITY = "kagent.task_store.idle_activity"
# Substrate replaces the placeholder with the calling Actor's JWT.
# Credentials never become part of a runtime snapshot.
_AUTHORIZATION_METADATA = (("authorization", "Bearer placeholder"),)


class KAgentTaskStore(TaskStore):
    """Persist SDK tasks over gRPC with request-local optimistic versions."""

    def __init__(self, client: AsyncControllerClient, identity_path: Path = _IDENTITY_PATH) -> None:
        self.client = client
        self.identity_path = identity_path
        self._executions: dict[str, asyncio.Event] = {}
        self._execution_lock = asyncio.Lock()
        self.idle = IdleMonitor(None, self._session_id, self.report_idle)
        # What the controller's most recent response said about accepting an
        # artifact update without its task. False is accepted by every controller.
        self._incremental_artifact_saves = False
        # Drain state. draining refuses new sends; aborted fails native runs.
        self.draining = False
        self.aborted = False
        self._running_turns: set[asyncio.Task] = set()

    async def has_session(self) -> bool:
        """Report whether this runtime serves a session, rather than a local run or template preparation."""
        try:
            await self._session_id()
        except Exception:  # noqa: BLE001 - no identity, or not a session identity
            return False
        return True

    async def drain(self, timeout: float) -> bool:
        """Finish in-flight work after SIGTERM, then ask to be suspended.

        New sends are refused. A native run still going after timeout seconds
        fails. The idle monitor's activity decides when work has ended, as it
        does for idle suspension. Returns whether the control plane accepted
        the idle report, so it will suspend this runtime, which ends it.
        Otherwise nothing will suspend the runtime, so the process may exit.
        """
        self.draining = True
        try:
            await asyncio.wait_for(self.idle.wait_inactive(), timeout)
        except TimeoutError:
            self.aborted = True
            self._cancel_running_turns()
            await self.idle.wait_inactive()
        return await self.idle.report_now()

    def _cancel_running_turns(self) -> None:
        """Cancel each running turn's agent run, the native executor it wraps."""
        for turn in self._running_turns:
            turn.cancel()

    def enable_idle_reporting(self, timeout: float, **options) -> IdleMonitor:
        """Report idle wakeups after timeout seconds; call before serving."""
        self.idle = IdleMonitor(timeout, self._session_id, self.report_idle, **options)
        return self.idle

    async def _session_id(self) -> str:
        name = (await asyncio.to_thread(self.identity_path.read_text)).strip()
        if not name.startswith("session-"):
            raise InternalError("unexpected runtime actor name")
        return str(UUID(name.removeprefix("session-")))

    async def report_idle(self, session_id: str) -> None:
        # IdleMonitor owns retries: busy sessions must be retried far longer
        # than the transient retry in _call allows.
        await self.client.task_store_service.ReportIdle(
            task_store_pb2.TaskStoreServiceReportIdleRequest(session_id=session_id),
            timeout=self.client.timeout,
            metadata=_AUTHORIZATION_METADATA,
        )

    async def _call(self, method, request):
        for attempt in range(4):
            try:
                return await method(
                    request,
                    timeout=self.client.timeout,
                    metadata=_AUTHORIZATION_METADATA,
                )
            except grpc.aio.AioRpcError as error:
                if error.code() not in (grpc.StatusCode.UNAVAILABLE, grpc.StatusCode.DEADLINE_EXCEEDED) or attempt == 3:
                    raise
                await asyncio.sleep(0.1 * 2**attempt)
        raise AssertionError("unreachable")

    async def save(self, task: a2a_pb2.Task, context: ServerCallContext) -> None:
        if failure := context.state.get(_FAILED_SAVE):
            # Once a save is uncertain, the SDK must not replace that mutation
            # with a synthetic FAILED update at the same expected version.
            raise InternalError("task persistence failed") from failure
        versions = self._versions(context)
        if task.id not in versions:
            await self.get(task.id, context)
        version = versions[task.id]
        # Copy before awaiting: the SDK mutates its cached protobuf task in place.
        if version == 0:
            request = task_store_pb2.TaskStoreServiceCreateTaskRequest(task=task)
            method = self.client.task_store_service.CreateTask
        else:
            # The SDK passes only the task. When one artifact update explains the
            # change and the controller reports incremental artifact saves, send
            # that instead: the controller applies it to the task it stored, so a
            # streamed chunk is not sent with the whole task.
            saved = self._saved(context).get(task.id) if self._incremental_artifact_saves else None
            update = _artifact_update(saved, task) if saved is not None else None
            if update is not None:
                request = task_store_pb2.TaskStoreServiceUpdateTaskRequest(
                    event=a2a_pb2.StreamResponse(artifact_update=update), expected_version=version
                )
            else:
                request = task_store_pb2.TaskStoreServiceUpdateTaskRequest(task=task, expected_version=version)
            method = self.client.task_store_service.UpdateTask
        # The copy is what the next chunk is compared against, so it is only
        # needed while chunks are saved without the task. A new task is copied
        # regardless: whether the controller reports incremental saves is not
        # known until it answers. Copy before awaiting: the SDK mutates its
        # cached protobuf task in place.
        current = None
        if self._incremental_artifact_saves or version == 0:
            current = a2a_pb2.Task()
            current.CopyFrom(task)
        request.session_id = await self._session_id()
        if dispatch_id := context.state.get("headers", {}).get(_DISPATCH_HEADER):
            request.dispatch_id = dispatch_id
        try:
            result = await self._call(method, request)
        except BaseException as failure:
            context.state[_FAILED_SAVE] = failure
            # The SDK closes its event queue on a store error but awaits the
            # producer. Stop the native runner too: it must not keep issuing
            # tool work after persistence becomes unavailable or conflicts.
            producer = context.state.get(_PRODUCER)
            if producer is not None and producer is not asyncio.current_task():
                producer.cancel()
            raise
        self._incremental_artifact_saves = result.incremental_artifact_saves
        self._versions(context)[task.id] = result.version
        if current is not None and result.incremental_artifact_saves:
            self._saved(context)[task.id] = current
        else:
            self._saved(context).pop(task.id, None)
        if task.status.state in (a2a_pb2.TASK_STATE_SUBMITTED, a2a_pb2.TASK_STATE_WORKING):
            if persisted := context.state.get(_PERSISTED):
                persisted.set()
        if context.state.get(_NATIVE_SETTLED) and task.status.state in _BOUNDARY_STATES:
            # Cancellation may save its boundary while the original execution
            # is still unwinding. Keep it unpublished until native cleanup ends.
            if finished := self._executions.get(task.id):
                await finished.wait()
            await self._call(
                self.client.task_store_service.SettleTask,
                task_store_pb2.TaskStoreServiceSettleTaskRequest(
                    session_id=request.session_id, task_id=task.id, version=result.version
                ),
            )
            if activity := context.state.get(_IDLE_ACTIVITY):
                activity.settled()

    async def get(self, task_id: str, context: ServerCallContext) -> a2a_pb2.Task | None:
        try:
            response = await self._call(
                self.client.task_store_service.GetTask,
                task_store_pb2.TaskStoreServiceGetTaskRequest(session_id=await self._session_id(), task_id=task_id),
            )
        except grpc.aio.AioRpcError as error:
            if error.code() == grpc.StatusCode.NOT_FOUND:
                if self._versions(context).setdefault(task_id, 0) == 0:
                    self._saved(context).pop(task_id, None)
                return None
            raise
        self._incremental_artifact_saves = response.incremental_artifact_saves
        versions = self._versions(context)
        if task_id not in versions:
            versions[task_id] = response.stored.version
            if response.incremental_artifact_saves:
                # Copy: the SDK mutates the task it is given in place.
                saved = a2a_pb2.Task()
                saved.CopyFrom(response.stored.task)
                self._saved(context)[task_id] = saved
        return response.stored.task

    async def list(self, params: a2a_pb2.ListTasksRequest, context: ServerCallContext) -> a2a_pb2.ListTasksResponse:
        response = await self._call(
            self.client.task_store_service.ListTasks,
            task_store_pb2.TaskStoreServiceListTasksRequest(session_id=await self._session_id(), request=params),
        )
        return response.result

    async def delete(self, task_id: str, context: ServerCallContext) -> None:
        raise InvalidParamsError("task retention is managed by the session API")

    @staticmethod
    def _versions(context: ServerCallContext) -> dict[str, int]:
        return cast(dict[str, int], context.state.setdefault(_VERSION, {}))

    @staticmethod
    def _saved(context: ServerCallContext) -> dict[str, a2a_pb2.Task]:
        return cast(dict[str, a2a_pb2.Task], context.state.setdefault(_SAVED, {}))


def _artifact_update(saved: a2a_pb2.Task, task: a2a_pb2.Task) -> a2a_pb2.TaskArtifactUpdateEvent | None:
    """Return the one artifact update that turns saved into task, or None when no single one does.

    The controller applies the update as the A2A SDK does: an append adds parts to
    the artifact with that ID, anything else replaces it or adds it at the end.
    """
    if (
        saved.id != task.id
        or saved.context_id != task.context_id
        or saved.status != task.status
        or saved.metadata != task.metadata
        or list(saved.history) != list(task.history)
    ):
        return None
    ids = [artifact.artifact_id for artifact in saved.artifacts]
    changed = [i for i, (old, new) in enumerate(zip(saved.artifacts, task.artifacts, strict=False)) if old != new]
    append = False
    if len(task.artifacts) == len(ids) + 1 and not changed:
        artifact = task.artifacts[-1]
        if artifact.artifact_id in ids:
            return None
    elif len(task.artifacts) == len(ids) and len(changed) == 1:
        old, artifact = saved.artifacts[changed[0]], task.artifacts[changed[0]]
        # The controller updates the first artifact with this ID.
        if artifact.artifact_id != old.artifact_id or ids.index(old.artifact_id) != changed[0]:
            return None
        kept = len(old.parts)
        grown = a2a_pb2.Artifact()
        grown.CopyFrom(old)
        grown.parts.extend(artifact.parts[kept:])
        if len(artifact.parts) > kept and grown == artifact:
            append = True
            artifact = a2a_pb2.Artifact(artifact_id=old.artifact_id, parts=artifact.parts[kept:])
    else:
        return None
    if not artifact.artifact_id:
        return None
    return a2a_pb2.TaskArtifactUpdateEvent(
        task_id=task.id, context_id=task.context_id, artifact=artifact, append=append
    )


class _PersistingRequestHandler(DefaultRequestHandlerV2):
    """Use the SDK handler and surface background persistence failures."""

    def __init__(self, *, agent_executor, task_store, **kwargs):
        super().__init__(
            agent_executor=TelemetryExecutor(_SettledExecutor(agent_executor, task_store)),
            task_store=task_store,
            **kwargs,
        )

    @validate_request_params
    async def on_cancel_task(self, params: a2a_pb2.CancelTaskRequest, context: ServerCallContext):
        end_activity = self.task_store.idle.begin()
        context.state[_IDLE_ACTIVITY] = end_activity
        try:
            result = await super().on_cancel_task(params, context)
        finally:
            end_activity()
        if failure := context.state.get(_FAILED_SAVE):
            raise InternalError("task persistence failed") from failure
        return result

    @validate_request_params
    async def on_message_send(self, params: a2a_pb2.SendMessageRequest, context: ServerCallContext):
        _admit(self.task_store)
        # Execution holds its own activity, so a non-blocking send returning
        # early does not arm the idle timer while work continues.
        end_activity = self.task_store.idle.begin()
        try:
            result = await super().on_message_send(params, context)
        finally:
            end_activity()
        if failure := context.state.get(_FAILED_SAVE):
            raise InternalError("task persistence failed") from failure
        return result

    @validate_request_params
    async def on_message_send_stream(
        self, params: a2a_pb2.SendMessageRequest, context: ServerCallContext
    ) -> AsyncIterator:
        _admit(self.task_store)
        end_activity = self.task_store.idle.begin()
        try:
            async for event in super().on_message_send_stream(params, context):
                yield event
        finally:
            end_activity()
        # The pinned SDK can close subscriptions without propagating a failed
        # save when persisting its fallback FAILED event also fails.
        if failure := context.state.get(_FAILED_SAVE):
            raise InternalError("task persistence failed") from failure


def _admit(store: KAgentTaskStore) -> None:
    """Refuse a send before anything is persisted, so the gateway may retry it."""
    if store.draining:
        raise UnsupportedOperationError(RUNTIME_DRAINING_REASON)
    if store._execution_lock.locked():
        raise UnsupportedOperationError("session already has active work")


def _drain_aborted_event(context) -> a2a_pb2.TaskStatusUpdateEvent:
    """Fail a turn the drain deadline interrupted."""
    return a2a_pb2.TaskStatusUpdateEvent(
        task_id=context.task_id,
        context_id=context.context_id,
        status=a2a_pb2.TaskStatus(
            state=a2a_pb2.TASK_STATE_FAILED,
            message=a2a_pb2.Message(
                message_id=str(uuid.uuid4()),
                role=a2a_pb2.ROLE_AGENT,
                task_id=context.task_id,
                context_id=context.context_id,
                parts=[a2a_pb2.Part(text=RUNTIME_DRAIN_ABORTED_MESSAGE)],
            ),
        ),
    )


class KAgentRequestHandler(TelemetryRequestHandlerMixin, _PersistingRequestHandler):
    pass


_BOUNDARY_STATES = {
    a2a_pb2.TASK_STATE_COMPLETED,
    a2a_pb2.TASK_STATE_CANCELED,
    a2a_pb2.TASK_STATE_FAILED,
    a2a_pb2.TASK_STATE_REJECTED,
    a2a_pb2.TASK_STATE_INPUT_REQUIRED,
    a2a_pb2.TASK_STATE_AUTH_REQUIRED,
}


class _SettledExecutor(AgentExecutor):
    """Delay only the boundary event until the native runner finishes cleanup."""

    def __init__(self, executor: AgentExecutor, store: KAgentTaskStore):
        self.executor = executor
        self.store = store

    async def execute(self, context, events):
        # The SDK queues each task; the lock also serializes different tasks
        # sharing this actor's native state, including simultaneous new sends.
        end_activity = self.store.idle.begin()
        context.call_context.state[_IDLE_ACTIVITY] = end_activity
        try:
            async with self.store._execution_lock:
                await self._execute(context, events)
        finally:
            end_activity()

    async def _execute(self, context, events):
        finished = asyncio.Event()
        self.store._executions[context.task_id] = finished
        persisted = asyncio.Event()
        state = context.call_context.state
        state[_PERSISTED] = persisted
        state[_NATIVE_SETTLED] = False
        state[_PRODUCER] = asyncio.current_task()
        try:
            # Wait for normal SDK persistence before native side effects. This
            # makes active work visible to checkpoint/lifecycle transactions.
            if context.current_task is None:
                initial = a2a_pb2.Task(
                    id=context.task_id,
                    context_id=context.context_id,
                    status=a2a_pb2.TaskStatus(state=a2a_pb2.TASK_STATE_SUBMITTED),
                    history=[context.message],
                )
            else:
                # SDK updates mutate its cached protobuf in place. The native
                # executor needs the waiting status/message to validate HITL.
                previous = a2a_pb2.Task()
                previous.CopyFrom(context.current_task)
                context.current_task = previous
                initial = a2a_pb2.TaskStatusUpdateEvent(
                    task_id=context.task_id,
                    context_id=context.context_id,
                    status=a2a_pb2.TaskStatus(state=a2a_pb2.TASK_STATE_WORKING),
                )
            await events.enqueue_event(initial)
            await persisted.wait()
            await self._run(self.executor.execute, context, events, cancelable=True)
        finally:
            finished.set()
            del self.store._executions[context.task_id]

    async def cancel(self, context, events):
        # Cancellation takes over the SDK's cached writer. Its preflight read
        # can precede an in-flight save from Execute, so obtain the version at
        # the next serialized save instead of retaining that earlier read.
        context.call_context.state.pop(_VERSION, None)
        context.call_context.state.pop(_SAVED, None)
        await self._run(self.executor.cancel, context, events)

    async def _run(self, operation, context, events, cancelable: bool = False):
        context.call_context.state[_NATIVE_SETTLED] = False
        context.call_context.state[_PRODUCER] = asyncio.current_task()
        store = self.store
        boundary = None
        # Whether the native run reached its boundary before the drain aborted it.
        finished = False

        class BoundaryQueue:
            async def enqueue_event(self, event):
                nonlocal boundary, finished
                if boundary is not None:
                    raise InternalError("runtime emitted an event after its final boundary")
                if (
                    isinstance(event, (a2a_pb2.Task, a2a_pb2.TaskStatusUpdateEvent))
                    and event.status.state in _BOUNDARY_STATES
                ):
                    boundary = type(event)()
                    boundary.CopyFrom(event)
                    finished = not store.aborted
                elif not (cancelable and store.aborted):
                    await events.enqueue_event(event)

        try:
            if cancelable:
                await self._run_cancelable(operation(context, BoundaryQueue()))
            else:
                await operation(context, BoundaryQueue())
        finally:
            context.call_context.state[_NATIVE_SETTLED] = True
        if cancelable and store.aborted and not finished:
            # The native run may end with its own status for the cancellation.
            # Replace it with the drain's failure, which tells the user to resend.
            boundary = _drain_aborted_event(context)
        if boundary is not None:
            await events.enqueue_event(boundary)

    async def _run_cancelable(self, agent_run) -> None:
        """Run the turn's agent run in its own task, so the drain can cancel only it."""
        if self.store.aborted:
            agent_run.close()
            return
        turn = asyncio.create_task(agent_run)
        self.store._running_turns.add(turn)
        try:
            # Cancelling this producer still cancels the awaited turn.
            await turn
        except asyncio.CancelledError:
            current = asyncio.current_task()
            if not (self.store.aborted and turn.cancelled()) or (current is not None and current.cancelling()):
                raise
        finally:
            self.store._running_turns.discard(turn)
