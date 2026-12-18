"""Pinned SDK tests over gRPC; PostgreSQL contract coverage lives in Go."""

import asyncio
from pathlib import Path
from uuid import uuid4

import grpc
import pytest
from a2a.server.agent_execution import AgentExecutor
from a2a.server.context import ServerCallContext
from a2a.server.events import event_queue_v2
from a2a.server.events.event_queue import create_async_queue
from a2a.types import a2a_pb2 as a2a
from a2a.utils.errors import InternalError, TaskNotFoundError, UnsupportedOperationError
from kagent.runtime.v1 import task_store_pb2 as storepb
from kagent.runtime.v1 import task_store_pb2_grpc as storerpc

from kagent.core._grpc import AsyncControllerClient
from kagent.core.a2a._task_store import (
    RUNTIME_DRAIN_ABORTED_MESSAGE,
    RUNTIME_DRAINING_REASON,
    KAgentRequestHandler,
    KAgentTaskStore,
)

IDLE_TIMEOUT = 300.0


class Storage(storerpc.TaskStoreServiceServicer):
    def __init__(self, session_id):
        self.session_id = session_id
        self.task = None
        self.version = 0
        self.receipts = {}
        # Every committed create and update request, in order.
        self.updates = []
        self.lose_save = True
        self.reject_saves = False
        self.reject_updates = False
        self.update_started = asyncio.Event()
        self.update_release = asyncio.Event()
        self.update_release.set()
        self.settlements = []
        self.creation_committed = asyncio.Event()
        self.creation_release = asyncio.Event()
        self.creation_release.set()
        self.dispatch_ids = []
        self.idle_reports = []
        self.idle_error = None
        # What every response reports about accepting an artifact update without its task.
        self.incremental_artifact_saves = False

    async def CreateTask(self, request, context):
        assert request.session_id == self.session_id
        version = await self._save(request, 0, context)
        self.creation_committed.set()
        await self.creation_release.wait()
        return storepb.TaskStoreServiceCreateTaskResponse(
            version=version, incremental_artifact_saves=self.incremental_artifact_saves
        )

    async def GetTask(self, request, context):
        if self.task is None or request.task_id != self.task.id:
            await context.abort(grpc.StatusCode.NOT_FOUND, "absent")
        return storepb.TaskStoreServiceGetTaskResponse(
            stored=storepb.StoredTask(task=self.task, version=self.version),
            incremental_artifact_saves=self.incremental_artifact_saves,
        )

    async def UpdateTask(self, request, context):
        self.update_started.set()
        await self.update_release.wait()
        if self.reject_updates:
            await context.abort(grpc.StatusCode.UNAVAILABLE, "update outage")
        return storepb.TaskStoreServiceUpdateTaskResponse(
            version=await self._save(request, request.expected_version, context),
            incremental_artifact_saves=self.incremental_artifact_saves,
        )

    async def _save(self, request, key, context):
        self.dispatch_ids.append(request.dispatch_id)
        if self.reject_saves:
            await context.abort(grpc.StatusCode.UNAVAILABLE, "storage outage")
        assert dict(context.invocation_metadata())["authorization"] == "Bearer placeholder"
        payload = request.SerializeToString(deterministic=True)
        if key in self.receipts:
            digest, version = self.receipts[key]
            if digest != payload:
                await context.abort(grpc.StatusCode.ABORTED, "conflicting retry")
            return version
        if key != self.version:
            await context.abort(grpc.StatusCode.ABORTED, "stale save")
        if request.HasField("task"):
            self.task = a2a.Task()
            self.task.CopyFrom(request.task)
        else:
            self._apply(request.event.artifact_update)
        self.updates.append(request)
        self.version += 1
        self.receipts[key] = payload, self.version
        if self.lose_save:
            self.lose_save = False
            await context.abort(grpc.StatusCode.UNAVAILABLE, "response lost after commit")
        return self.version

    def _apply(self, update):
        """Apply an artifact update the way the controller does."""
        assert (update.task_id, update.context_id) == (self.task.id, self.task.context_id)
        stored = next((a for a in self.task.artifacts if a.artifact_id == update.artifact.artifact_id), None)
        if update.append:
            assert stored is not None, "append to an artifact that was never stored"
            stored.parts.extend(update.artifact.parts)
        elif stored is None:
            self.task.artifacts.append(update.artifact)
        else:
            stored.CopyFrom(update.artifact)

    async def SettleTask(self, request, context):
        assert request.version <= self.version
        self.settlements.append(request.version)
        return storepb.TaskStoreServiceSettleTaskResponse()

    async def ReportIdle(self, request, context):
        assert dict(context.invocation_metadata())["authorization"] == "Bearer placeholder"
        self.idle_reports.append(request.session_id)
        if self.idle_error is not None:
            await context.abort(self.idle_error, "session gone")
        return storepb.TaskStoreServiceReportIdleResponse()


class Runner(AgentExecutor):
    def __init__(self):
        self.release = asyncio.Event()
        self.calls = 0
        self.resume_state = None
        self.cancel_started = asyncio.Event()
        self.stopped = asyncio.Event()
        self.cleanup_started = asyncio.Event()
        self.cleanup_release = asyncio.Event()
        self.cleanup_release.set()
        self.rich_history = False
        self.progress_events = 0

    async def execute(self, context, events):
        self.calls += 1
        if context.current_task is not None:
            self.resume_state = context.current_task.status.state
        if self.rich_history and self.calls > 1:
            await events.enqueue_event(
                a2a.TaskArtifactUpdateEvent(
                    task_id=context.task_id,
                    context_id=context.context_id,
                    artifact=a2a.Artifact(artifact_id="answer", parts=[a2a.Part(text="resumed answer")]),
                )
            )
        await events.enqueue_event(
            a2a.TaskStatusUpdateEvent(
                task_id=context.task_id,
                context_id=context.context_id,
                status=a2a.TaskStatus(state=a2a.TASK_STATE_WORKING),
            )
        )
        try:
            await self.release.wait()
        except asyncio.CancelledError:
            self.cleanup_started.set()
            await self.cleanup_release.wait()
            self.stopped.set()
            raise
        state = a2a.TASK_STATE_INPUT_REQUIRED if self.calls == 1 else a2a.TASK_STATE_COMPLETED
        for _ in range(self.progress_events):
            await events.enqueue_event(
                a2a.TaskStatusUpdateEvent(
                    task_id=context.task_id,
                    context_id=context.context_id,
                    status=a2a.TaskStatus(state=a2a.TASK_STATE_WORKING),
                )
            )
        if self.rich_history and self.calls == 1:
            # The SDK caches both copies; persisted history deduplicates IDs.
            for _ in range(2):
                await events.enqueue_event(
                    a2a.TaskStatusUpdateEvent(
                        task_id=context.task_id,
                        context_id=context.context_id,
                        status=a2a.TaskStatus(
                            state=a2a.TASK_STATE_WORKING,
                            message=a2a.Message(
                                message_id="progress",
                                role=a2a.ROLE_AGENT,
                                task_id=context.task_id,
                                context_id=context.context_id,
                                parts=[a2a.Part(text="preparing answer")],
                            ),
                        ),
                    )
                )
            await events.enqueue_event(
                a2a.TaskArtifactUpdateEvent(
                    task_id=context.task_id,
                    context_id=context.context_id,
                    artifact=a2a.Artifact(artifact_id="answer", parts=[a2a.Part(text="partial answer", metadata={})]),
                )
            )
        await events.enqueue_event(
            a2a.TaskStatusUpdateEvent(
                task_id=context.task_id,
                context_id=context.context_id,
                status=a2a.TaskStatus(
                    state=state,
                    message=a2a.Message(
                        message_id=f"output-{self.calls}",
                        task_id=context.task_id,
                        context_id=context.context_id,
                        role=a2a.ROLE_AGENT,
                        parts=[a2a.Part(text="continue?" if self.calls == 1 else "done")],
                    ),
                ),
            )
        )

    async def cancel(self, context, events):
        self.cancel_started.set()
        await events.enqueue_event(
            a2a.TaskStatusUpdateEvent(
                task_id=context.task_id,
                context_id=context.context_id,
                status=a2a.TaskStatus(state=a2a.TASK_STATE_CANCELED),
            )
        )


def send(message_id, task_id=""):
    return a2a.SendMessageRequest(
        message=a2a.Message(message_id=message_id, task_id=task_id, role=a2a.ROLE_USER, parts=[a2a.Part(text="go")])
    )


@pytest.fixture
async def runtime(tmp_path: Path):
    session_id = str(uuid4())
    identity = tmp_path / "name"
    identity.write_text("session-" + session_id)
    service = Storage(session_id)
    server = grpc.aio.server()
    storerpc.add_TaskStoreServiceServicer_to_server(service, server)
    port = server.add_insecure_port("127.0.0.1:0")
    await server.start()
    client = AsyncControllerClient(f"http://127.0.0.1:{port}")
    store = KAgentTaskStore(client, identity)
    runner = Runner()
    handler = KAgentRequestHandler(
        agent_executor=runner,
        task_store=store,
        agent_card=a2a.AgentCard(capabilities=a2a.AgentCapabilities(streaming=True)),
    )
    try:
        yield service, store, runner, handler
    finally:
        await handler.aclose()
        await client.close()
        await server.stop(None)


async def eventually(predicate, timeout=5):
    async with asyncio.timeout(timeout):
        while not predicate():  # noqa: ASYNC110 - observe an external gRPC commit
            await asyncio.sleep(0.01)


async def test_failed_persistence_stops_native_execution(runtime):
    service, _, runner, handler = runtime
    service.reject_saves = True
    stream = handler.on_message_send_stream(send("storage-failure"), ServerCallContext())
    async with asyncio.timeout(5):
        with pytest.raises(grpc.aio.AioRpcError):
            async for _ in stream:
                pass
    assert runner.calls == 0
    assert service.task is None
    assert not service.receipts


async def test_cancellation_waits_for_native_cleanup(runtime):
    service, _, runner, handler = runtime
    runner.cleanup_release.clear()
    service.update_release.clear()
    stream = handler.on_message_send_stream(send("cancel"), ServerCallContext())
    async with asyncio.timeout(5):
        await anext(stream)
        await service.update_started.wait()
        canceled = asyncio.create_task(
            handler.on_cancel_task(a2a.CancelTaskRequest(id=service.task.id), ServerCallContext())
        )
        try:
            await runner.cancel_started.wait()
            service.update_release.set()
            await runner.cleanup_started.wait()
            await asyncio.sleep(0.05)
            assert not service.settlements
        finally:
            service.update_release.set()
            runner.cleanup_release.set()
        result = await canceled
        assert result.status.state == a2a.TASK_STATE_CANCELED
        await eventually(lambda: bool(service.settlements))
        assert runner.stopped.is_set()
    await stream.aclose()


async def test_disconnected_observer_and_waiting_continuation(runtime):
    service, store, runner, handler = runtime
    stream = handler.on_message_send_stream(send("initial"), ServerCallContext())
    async with asyncio.timeout(5):
        await anext(stream)
    await stream.aclose()
    runner.release.set()
    await eventually(lambda: service.task.status.state == a2a.TASK_STATE_INPUT_REQUIRED)
    assert runner.calls == 1
    assert [message.message_id for message in service.task.history] == ["initial"]
    stored = await store.get(service.task.id, ServerCallContext())
    assert stored.status.state == a2a.TASK_STATE_INPUT_REQUIRED
    result = await handler.on_message_send(send("reply", service.task.id), ServerCallContext())
    assert result.status.state == a2a.TASK_STATE_COMPLETED
    assert runner.calls == 2
    assert runner.resume_state == a2a.TASK_STATE_INPUT_REQUIRED
    assert [message.message_id for message in service.task.history] == ["initial", "output-1", "reply"]
    stored = await store.get(service.task.id, ServerCallContext())
    assert stored.status.state == a2a.TASK_STATE_COMPLETED
    assert runner.calls == 2


async def test_cancel_parked_task(runtime):
    service, _, runner, handler = runtime
    runner.release.set()
    result = await handler.on_message_send(send("park"), ServerCallContext())
    assert result.status.state == a2a.TASK_STATE_INPUT_REQUIRED
    async with asyncio.timeout(5):
        canceled = await handler.on_cancel_task(a2a.CancelTaskRequest(id=service.task.id), ServerCallContext())
    assert canceled.status.state == a2a.TASK_STATE_CANCELED
    assert service.task.status.state == a2a.TASK_STATE_CANCELED
    assert service.settlements[-1] == service.version
    assert runner.calls == 1


async def test_slow_observer_does_not_block_persistence(runtime, monkeypatch):
    service, store, runner, handler = runtime
    # Keep real bounded queues, but saturate every stage without requiring
    # thousands of serialized gRPC commits within the test's timeout.
    queue_size = 8
    monkeypatch.setattr(
        event_queue_v2,
        "create_async_queue",
        lambda *, maxsize: create_async_queue(maxsize=min(maxsize, queue_size)),
    )
    runner.progress_events = 4 * queue_size
    stream = handler.on_message_send_stream(send("slow-observer"), ServerCallContext())
    async with asyncio.timeout(10):
        await anext(stream)
        runner.release.set()
        # Keep the observer attached without reading until every queue would
        # have filled. Persistence and native settlement must still finish.
        await eventually(lambda: bool(service.settlements))
        task = await store.get(service.task.id, ServerCallContext())
        assert task.status.state == a2a.TASK_STATE_INPUT_REQUIRED
        assert len(service.receipts) == runner.progress_events + 3
        assert service.settlements[-1] == service.version
        with pytest.raises(StopAsyncIteration):
            await anext(stream)
    await stream.aclose()


async def test_initial_save_precedes_native_execution(runtime):
    service, _, runner, handler = runtime
    service.creation_release.clear()
    pending = asyncio.create_task(handler.on_message_send(send("delayed"), ServerCallContext()))
    async with asyncio.timeout(5):
        await service.creation_committed.wait()
        assert runner.calls == 0
        service.creation_release.set()
        runner.release.set()
        await pending
    assert runner.calls == 1


async def test_dispatch_fence_survives_save_retries(runtime):
    service, _, runner, handler = runtime
    dispatch_id = str(uuid4())
    runner.release.set()
    await handler.on_message_send(
        send("dispatch"), ServerCallContext(state={"headers": {"x-kagent-dispatch-id": dispatch_id}})
    )
    assert len(service.dispatch_ids) > 1
    assert set(service.dispatch_ids) == {dispatch_id}


async def test_session_rejects_concurrent_tasks(runtime):
    service, _, runner, handler = runtime
    stream = handler.on_message_send_stream(send("first"), ServerCallContext())
    async with asyncio.timeout(5):
        await anext(stream)
        await eventually(lambda: runner.calls == 1)
        with pytest.raises(UnsupportedOperationError):
            await handler.on_message_send(send("second"), ServerCallContext())
        assert runner.calls == 1
        runner.release.set()
        async for _ in stream:
            pass


async def test_observer_read_does_not_advance_writer_version(runtime):
    service, store, _, _ = runtime
    writer = ServerCallContext()
    task = a2a.Task(id="task", context_id=service.session_id, status=a2a.TaskStatus(state=a2a.TASK_STATE_SUBMITTED))
    await store.save(task, writer)
    task.status.state = a2a.TASK_STATE_WORKING
    await store.save(task, writer)
    stale = ServerCallContext()
    stale_task = await store.get(service.task.id, stale)
    task.status.state = a2a.TASK_STATE_COMPLETED
    await store.save(task, writer)
    await store.get(service.task.id, ServerCallContext())
    stale_task.status.state = a2a.TASK_STATE_FAILED
    with pytest.raises(grpc.aio.AioRpcError) as error:
        await store.save(stale_task, stale)
    assert error.value.code() == grpc.StatusCode.ABORTED
    assert service.task.status.state == a2a.TASK_STATE_COMPLETED


async def test_failed_update_stops_native_execution(runtime):
    service, _, runner, handler = runtime
    service.reject_updates = True
    stream = handler.on_message_send_stream(send("update-failure"), ServerCallContext())
    async with asyncio.timeout(5):
        with pytest.raises(InternalError, match="task persistence failed"):
            async for _ in stream:
                pass
        await runner.stopped.wait()
    assert runner.calls == 1
    assert service.task.status.state == a2a.TASK_STATE_SUBMITTED
    assert not service.settlements


async def test_cancel_during_initial_save(runtime):
    service, _, runner, handler = runtime
    service.creation_release.clear()
    pending = asyncio.create_task(handler.on_message_send(send("delayed"), ServerCallContext()))
    async with asyncio.timeout(5):
        await service.creation_committed.wait()
        canceled = asyncio.create_task(
            handler.on_cancel_task(a2a.CancelTaskRequest(id=service.task.id), ServerCallContext())
        )
        await runner.cancel_started.wait()
        assert runner.calls == 0
        service.creation_release.set()
        result = await canceled
        assert result.status.state == a2a.TASK_STATE_CANCELED
        await pending
    assert runner.calls == 0


@pytest.fixture
async def idle_runtime(runtime):
    from test_idle import Clock

    service, store, runner, handler = runtime
    clock = Clock()
    monitor = store.enable_idle_reporting(IDLE_TIMEOUT, sleep=clock.sleep)
    try:
        yield service, clock, monitor, runner, handler
    finally:
        await monitor.aclose()


async def test_idle_wakeup_reports_session(idle_runtime):
    service, clock, monitor, _, _ = idle_runtime
    await monitor.on_ready()
    await clock.advance(IDLE_TIMEOUT)
    await eventually(lambda: service.idle_reports == [service.session_id])


async def test_settled_turn_leaves_suspension_to_settlement(idle_runtime):
    service, clock, monitor, runner, handler = idle_runtime
    await monitor.on_ready()
    runner.release.set()
    result = await handler.on_message_send(send("settled"), ServerCallContext())
    assert result.status.state == a2a.TASK_STATE_INPUT_REQUIRED
    await eventually(lambda: service.settlements == [service.version])
    await clock.advance(10 * IDLE_TIMEOUT)
    assert clock.pending == 0
    assert service.idle_reports == []


async def test_streaming_turn_pauses_idle_timer(idle_runtime):
    service, clock, monitor, runner, handler = idle_runtime
    await monitor.on_ready()
    stream = handler.on_message_send_stream(send("long"), ServerCallContext())
    async with asyncio.timeout(5):
        await anext(stream)
        await eventually(lambda: runner.calls == 1)
    await clock.advance(10 * IDLE_TIMEOUT)
    assert service.idle_reports == []
    runner.release.set()
    async with asyncio.timeout(5):
        async for _ in stream:
            pass
    await clock.advance(10 * IDLE_TIMEOUT)
    assert service.settlements == [service.version]
    assert service.idle_reports == []


async def test_early_rejected_send_restarts_idle_timer(idle_runtime):
    service, clock, monitor, runner, handler = idle_runtime
    await monitor.on_ready()
    await clock.advance(IDLE_TIMEOUT / 2)
    with pytest.raises(TaskNotFoundError):
        await handler.on_message_send(send("missing", str(uuid4())), ServerCallContext())
    await eventually(lambda: clock.pending == 1)
    assert runner.calls == 0
    await clock.advance(IDLE_TIMEOUT / 2)
    assert service.idle_reports == []
    await clock.advance(IDLE_TIMEOUT / 2)
    await eventually(lambda: service.idle_reports == [service.session_id])


async def test_cancel_admission_restarts_idle_timer(idle_runtime):
    service, clock, monitor, _, handler = idle_runtime
    await monitor.on_ready()
    await clock.advance(IDLE_TIMEOUT / 2)
    with pytest.raises(TaskNotFoundError):
        await handler.on_cancel_task(a2a.CancelTaskRequest(id=str(uuid4())), ServerCallContext())
    await eventually(lambda: clock.pending == 1)
    await clock.advance(IDLE_TIMEOUT / 2)
    assert service.idle_reports == []
    await clock.advance(IDLE_TIMEOUT / 2)
    await eventually(lambda: service.idle_reports == [service.session_id])


async def test_non_blocking_send_keeps_timer_paused_during_execution(idle_runtime):
    service, clock, monitor, runner, handler = idle_runtime
    await monitor.on_ready()
    request = send("background")
    request.configuration.return_immediately = True
    await handler.on_message_send(request, ServerCallContext())
    await eventually(lambda: runner.calls == 1)
    await clock.advance(10 * IDLE_TIMEOUT)
    assert service.idle_reports == []
    runner.release.set()
    await eventually(lambda: service.settlements == [service.version])
    await clock.advance(10 * IDLE_TIMEOUT)
    assert service.idle_reports == []


async def test_drain_refuses_sends_and_waits_for_the_turn(runtime):
    service, store, runner, handler = runtime
    turn = asyncio.create_task(handler.on_message_send(send("turn"), ServerCallContext()))
    await eventually(lambda: runner.calls == 1)

    drain = asyncio.create_task(store.drain(3600))
    await eventually(lambda: store.draining)

    with pytest.raises(UnsupportedOperationError) as refusal:
        await handler.on_message_send(send("late"), ServerCallContext())
    assert refusal.value.message == RUNTIME_DRAINING_REASON
    with pytest.raises(TaskNotFoundError):
        # CancelTask stays admitted while draining.
        await handler.on_cancel_task(a2a.CancelTaskRequest(id=str(uuid4())), ServerCallContext())
    await asyncio.sleep(0.05)
    assert service.idle_reports == []
    assert not drain.done()
    runner.release.set()
    async with asyncio.timeout(5):
        result = await turn
        accepted = await drain
    assert result.status.state == a2a.TASK_STATE_INPUT_REQUIRED
    assert service.settlements == [service.version]
    assert service.idle_reports == [service.session_id]
    assert accepted


async def test_drain_deadline_fails_the_turn_with_the_drain_message(runtime):
    service, store, runner, handler = runtime
    turn = asyncio.create_task(handler.on_message_send(send("turn"), ServerCallContext()))
    await eventually(lambda: runner.calls == 1)

    async with asyncio.timeout(5):
        accepted = await store.drain(0.05)
        result = await turn

    assert runner.stopped.is_set(), "the native run must be canceled"
    assert result.status.state == a2a.TASK_STATE_FAILED
    assert result.status.message.parts[0].text == RUNTIME_DRAIN_ABORTED_MESSAGE
    assert service.task.status.state == a2a.TASK_STATE_FAILED
    assert service.settlements == [service.version]
    assert service.idle_reports == [service.session_id]
    assert accepted


@pytest.mark.parametrize(
    "code", [grpc.StatusCode.NOT_FOUND, grpc.StatusCode.PERMISSION_DENIED, grpc.StatusCode.INVALID_ARGUMENT]
)
async def test_drain_reports_that_nothing_will_suspend_the_runtime(runtime, code):
    service, store, _, _ = runtime
    service.idle_error = code

    async with asyncio.timeout(5):
        accepted = await store.drain(3600)

    assert not accepted
    assert service.idle_reports == [service.session_id]


async def test_runtime_without_session_identity_has_no_session(runtime, tmp_path):
    _, store, _, _ = runtime
    store.identity_path = tmp_path / "missing"

    assert not await store.has_session()


@pytest.fixture
async def streaming(runtime):
    """A working task holding a large tool result, stored by a controller that
    reports incremental artifact saves, and the context that saved it."""
    service, store, _, _ = runtime
    service.incremental_artifact_saves = True
    context = ServerCallContext()
    task = a2a.Task(
        id="task",
        context_id=service.session_id,
        status=a2a.TaskStatus(state=a2a.TASK_STATE_WORKING),
        artifacts=[a2a.Artifact(artifact_id="tool-result", parts=[a2a.Part(text="x" * (1 << 20))])],
    )
    await store.save(task, context)
    service.updates.clear()
    return service, store, context, task


async def test_new_artifact_is_saved_without_the_task(streaming):
    service, store, context, task = streaming
    task.artifacts.append(a2a.Artifact(artifact_id="answer", parts=[a2a.Part(text="first words")]))

    await store.save(task, context)

    (request,) = service.updates
    assert not request.HasField("task")
    assert not request.event.artifact_update.append
    assert request.event.artifact_update.artifact == task.artifacts[1]
    assert request.ByteSize() < 1024
    assert service.task == task


async def test_streamed_chunk_is_saved_as_an_append_of_only_the_new_parts(streaming):
    service, store, context, task = streaming
    task.artifacts.append(a2a.Artifact(artifact_id="answer", parts=[a2a.Part(text="first words")]))
    await store.save(task, context)
    service.updates.clear()
    task.artifacts[1].parts.append(a2a.Part(text="next words"))

    await store.save(task, context)

    (request,) = service.updates
    assert not request.HasField("task")
    assert request.event.artifact_update.append
    assert [part.text for part in request.event.artifact_update.artifact.parts] == ["next words"]
    assert service.task == task


async def test_rewritten_artifact_is_saved_as_a_replacement(streaming):
    service, store, context, task = streaming
    task.artifacts.append(a2a.Artifact(artifact_id="answer", parts=[a2a.Part(text="first")]))
    await store.save(task, context)
    service.updates.clear()
    del task.artifacts[1].parts[:]
    task.artifacts[1].parts.append(a2a.Part(text="first words, complete"))

    await store.save(task, context)

    (request,) = service.updates
    assert not request.HasField("task")
    assert not request.event.artifact_update.append
    assert service.task == task


@pytest.mark.parametrize(
    "change",
    [
        pytest.param(lambda task: setattr(task.status, "state", a2a.TASK_STATE_COMPLETED), id="status change"),
        pytest.param(
            lambda task: task.history.append(a2a.Message(message_id="reply", role=a2a.ROLE_USER)), id="new message"
        ),
        pytest.param(lambda task: task.metadata.update({"k": "v"}), id="metadata change"),
        pytest.param(
            lambda task: (
                task.artifacts.append(a2a.Artifact(artifact_id="a", parts=[a2a.Part(text="a")])),
                task.artifacts.append(a2a.Artifact(artifact_id="b", parts=[a2a.Part(text="b")])),
            ),
            id="two new artifacts",
        ),
        pytest.param(
            lambda task: (
                task.artifacts.append(a2a.Artifact(artifact_id="answer", parts=[a2a.Part(text="a")])),
                setattr(task.status, "state", a2a.TASK_STATE_COMPLETED),
            ),
            id="artifact with status change",
        ),
        pytest.param(lambda task: task.artifacts.pop(), id="removed artifact"),
        pytest.param(lambda task: None, id="no change"),
    ],
)
async def test_change_one_artifact_update_cannot_express_is_saved_with_the_task(streaming, change):
    service, store, context, task = streaming
    change(task)

    await store.save(task, context)

    (request,) = service.updates
    assert request.task == task
    assert service.task == task


async def test_chunk_is_saved_with_the_task_when_the_controller_does_not_report_incremental_saves(runtime):
    service, store, _, _ = runtime
    context = ServerCallContext()
    task = a2a.Task(id="task", context_id=service.session_id, status=a2a.TaskStatus(state=a2a.TASK_STATE_WORKING))
    await store.save(task, context)
    service.updates.clear()
    task.artifacts.append(a2a.Artifact(artifact_id="answer", parts=[a2a.Part(text="first words")]))

    await store.save(task, context)

    (request,) = service.updates
    assert request.task == task
    assert not request.HasField("event")


async def test_no_copy_of_the_task_is_kept_when_the_controller_does_not_report_incremental_saves(runtime):
    service, store, _, _ = runtime
    context = ServerCallContext()
    task = a2a.Task(id="task", context_id=service.session_id, status=a2a.TaskStatus(state=a2a.TASK_STATE_WORKING))
    await store.save(task, context)
    task.artifacts.append(a2a.Artifact(artifact_id="answer", parts=[a2a.Part(text="first words")]))

    await store.save(task, context)

    assert not store._saved(context)


async def test_chunk_is_saved_with_the_task_once_the_controller_stops_reporting_incremental_saves(streaming):
    service, store, context, task = streaming
    service.incremental_artifact_saves = False
    task.artifacts.append(a2a.Artifact(artifact_id="answer", parts=[a2a.Part(text="first words")]))
    await store.save(task, context)
    service.updates.clear()
    task.artifacts[1].parts.append(a2a.Part(text="next words"))

    await store.save(task, context)

    (request,) = service.updates
    assert request.task == task
    assert service.task == task


async def test_task_read_by_another_request_is_saved_without_the_task(streaming):
    service, store, _, _ = streaming
    context = ServerCallContext()
    task = await store.get("task", context)
    task.artifacts.append(a2a.Artifact(artifact_id="answer", parts=[a2a.Part(text="first words")]))

    await store.save(task, context)

    (request,) = service.updates
    assert not request.HasField("task")
    assert service.task == task


async def test_lost_response_to_an_artifact_save_is_retried_without_applying_it_twice(streaming):
    service, store, context, task = streaming
    task.artifacts.append(a2a.Artifact(artifact_id="answer", parts=[a2a.Part(text="first words")]))
    await store.save(task, context)
    service.lose_save = True
    task.artifacts[1].parts.append(a2a.Part(text="next words"))

    await store.save(task, context)

    assert service.task == task
