"""Serve the A2A gRPC endpoint and Substrate readiness probe for a Python runtime."""

from __future__ import annotations

import asyncio
import signal
from collections.abc import AsyncIterator, Awaitable, Callable
from contextlib import AbstractAsyncContextManager, AsyncExitStack, asynccontextmanager
from functools import partial

import grpc
from a2a.server.request_handlers import DefaultRequestHandlerV2
from a2a.server.request_handlers.grpc_handler import GrpcHandler
from a2a.types import a2a_pb2, a2a_pb2_grpc
from grpc_health.v1 import health, health_pb2, health_pb2_grpc
from opentelemetry.instrumentation.grpc import aio_server_interceptor, filters

from kagent.core._runtime_config import RuntimeConfig, optional_field
from kagent.core._runtime_env import drain_timeout_seconds, idle_timeout_seconds
from kagent.core.telemetry import current

from ._config import get_a2a_max_content_length
from ._idle import IdleMonitor
from ._requests import KAgentGrpcServerCallContextBuilder
from ._task_store import KAgentTaskStore

_READINESS_PORT = 8081
_READINESS_REQUEST = b"GET /readyz "


def grpc_address(runtime: RuntimeConfig) -> str:
    return f"{runtime.host or '[::]'}:{runtime.port or 80}"


async def _ignore_readiness() -> None:
    pass


async def _readiness_probe(
    on_ready: Callable[[], Awaitable[None]], reader: asyncio.StreamReader, writer: asyncio.StreamWriter
):
    try:
        request = await reader.readline()
        ready = request.startswith(_READINESS_REQUEST)
        if ready:
            # Each successful probe marks a session wakeup for idle reporting.
            await on_ready()
        status = b"200 OK" if ready else b"404 Not Found"
        writer.write(b"HTTP/1.1 " + status + b"\r\nContent-Length: 2\r\nConnection: close\r\n\r\nOK")
        await writer.drain()
    finally:
        writer.close()
        await writer.wait_closed()


class A2AServer:
    """Run a Python agent until interruption or container termination."""

    def __init__(
        self,
        handler: DefaultRequestHandlerV2,
        runtime: RuntimeConfig,
        *resources: AbstractAsyncContextManager | None,
        lifespan: Callable[[A2AServer], AbstractAsyncContextManager] | None = None,
        address: str | None = None,
    ):
        self._handler = handler
        self._address = address or grpc_address(runtime)
        self._resources = resources
        self._lifespan = lifespan
        self._max_content_length = get_a2a_max_content_length(optional_field(runtime, "max_content_length"))
        # TODO(remove-legacy): see kagent/core/_runtime_env.py; removable in release v1.2.x.
        self._idle = _idle_monitor(handler, idle_timeout_seconds())
        self._health: health.aio.HealthServicer | None = None

    def run(self) -> None:
        asyncio.run(self._serve())

    async def _serve(self) -> None:
        stop = asyncio.Event()
        loop = asyncio.get_running_loop()
        loop.add_signal_handler(signal.SIGTERM, stop.set)
        try:
            async with self.listen():
                await stop.wait()
                stop.clear()
                await self._drain(stop)
        finally:
            loop.remove_signal_handler(signal.SIGTERM)

    async def _drain(self, stop: asyncio.Event) -> None:
        """Keep serving after SIGTERM until the session runtime is suspended.

        Exiting before suspension would crash the Actor and lose its turn. Only a
        session runtime is ever suspended, so other runtimes stop at once, as does
        any runtime on a second SIGTERM.
        """
        store = getattr(self._handler, "task_store", None)
        if not isinstance(store, KAgentTaskStore) or not await store.has_session():
            return
        if self._health is not None:
            await self._health.enter_graceful_shutdown()
        drain = asyncio.create_task(_drain_until_suspended(store, drain_timeout_seconds()))
        second = asyncio.create_task(stop.wait())
        try:
            await asyncio.wait({drain, second}, return_when=asyncio.FIRST_COMPLETED)
        finally:
            for task in (drain, second):
                task.cancel()
            await asyncio.gather(drain, second, return_exceptions=True)

    @asynccontextmanager
    async def listen(self) -> AsyncIterator[int]:
        """Bind gRPC before publishing readiness and close both on exit."""
        async with AsyncExitStack() as stack:
            if providers := current():
                stack.callback(providers.shutdown)
            if self._lifespan is not None:
                await stack.enter_async_context(self._lifespan(self))
            for resource in self._resources:
                if resource is not None:
                    await stack.enter_async_context(resource)
            stack.push_async_callback(self._handler.aclose)
            if self._idle is not None:
                stack.push_async_callback(self._idle.aclose)
            server = grpc.aio.server(
                interceptors=[aio_server_interceptor(filter_=filters.negate(filters.health_check()))],
                options=[("grpc.max_receive_message_length", min(self._max_content_length or -1, 2**31 - 1))],
            )
            a2a_pb2_grpc.add_A2AServiceServicer_to_server(
                GrpcHandler(self._handler, context_builder=KAgentGrpcServerCallContextBuilder()), server
            )
            health_service = self._health = health.aio.HealthServicer()
            service_name = a2a_pb2.DESCRIPTOR.services_by_name["A2AService"].full_name
            await health_service.set(service_name, health_pb2.HealthCheckResponse.SERVING)
            health_pb2_grpc.add_HealthServicer_to_server(health_service, server)
            port = server.add_insecure_port(self._address)
            if port == 0:
                raise RuntimeError(f"failed to bind A2A gRPC server to {self._address}")
            await server.start()
            try:
                # Substrate may probe over IPv4 and snapshot as soon as readiness succeeds.
                on_ready = self._idle.on_ready if self._idle is not None else _ignore_readiness
                async with await asyncio.start_server(
                    partial(_readiness_probe, on_ready), host=None, port=_READINESS_PORT
                ):
                    yield port
            finally:
                await health_service.enter_graceful_shutdown()
                await server.stop(grace=5)


async def _drain_until_suspended(store: KAgentTaskStore, timeout: float) -> None:
    # If the control plane will not suspend this runtime, because the session is
    # gone or the report failed for good, nothing will, so the process may exit now.
    if not await store.drain(timeout):
        return
    # Otherwise keep serving: exiting before the suspension would crash the
    # Actor. The suspension stops this process, and Substrate kills it at the
    # end of the worker's drain budget if it never comes. A second SIGTERM
    # cancels this wait.
    await asyncio.Event().wait()


def _idle_monitor(handler: DefaultRequestHandlerV2, timeout: float | None) -> IdleMonitor | None:
    """Enable idle reporting only for controller-backed session runtimes."""
    store = getattr(handler, "task_store", None)
    if timeout is None or not isinstance(store, KAgentTaskStore):
        return None
    return store.enable_idle_reporting(timeout)
