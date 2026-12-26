from __future__ import annotations

import asyncio
import os
from pathlib import Path
from typing import Any, Protocol
from urllib.parse import urlsplit

import grpc
from kagent.runtime.v1 import memory_pb2_grpc, task_store_pb2_grpc

DEFAULT_TIMEOUT_SECONDS = 30.0
DEFAULT_MAX_MESSAGE_BYTES = 16 << 20
DEFAULT_TOKEN_PATH = "/var/run/secrets/tokens/kagent-token"


def controller_channel_credentials() -> grpc.ChannelCredentials:
    """Trust what the rest of the runtime trusts for a secure controller channel.

    gRPC ignores ``SSL_CERT_FILE`` and uses its bundled public roots. Inside an
    Actor the peer is the Substrate egress gateway, whose interception CA is
    only in that file.
    """
    ca_file = os.getenv("SSL_CERT_FILE")
    if not ca_file:
        return grpc.ssl_channel_credentials()
    roots = Path(ca_file).read_bytes()
    if not roots.strip():
        # gRPC treats empty roots as "use the public roots", which would hide a
        # broken trust bundle behind an unrelated handshake failure.
        raise ValueError(f"SSL_CERT_FILE {ca_file} contains no certificates")
    return grpc.ssl_channel_credentials(root_certificates=roots)


class AsyncTokenProvider(Protocol):
    async def get_token(self) -> str | None: ...


class AsyncFileTokenProvider:
    """Read the current projected service-account token for each RPC."""

    def __init__(self, path: str = DEFAULT_TOKEN_PATH) -> None:
        self.path = Path(path)

    async def get_token(self) -> str | None:
        try:
            token = await asyncio.to_thread(self.path.read_text, encoding="utf-8")
        except OSError:
            return None
        return token.strip() or None


class AsyncControllerClient:
    """Shared authenticated ``grpc.aio`` channel for controller services."""

    def __init__(
        self,
        api_url: str | None = None,
        *,
        agent_name: str = "",
        token_provider: AsyncTokenProvider | None = None,
        timeout: float = DEFAULT_TIMEOUT_SECONDS,
        max_message_bytes: int = DEFAULT_MAX_MESSAGE_BYTES,
        channel: grpc.aio.Channel | None = None,
        credentials: grpc.ChannelCredentials | None = None,
    ) -> None:
        if channel is None and not api_url:
            raise ValueError("controller API URL is required")

        self.target, self.secure = _target_from_url(api_url) if api_url else (None, False)
        self.timeout = timeout
        self.max_message_bytes = max_message_bytes
        self.agent_name = agent_name
        self.token_provider = token_provider
        self.credentials = credentials
        self._owns_channel = channel is None
        self._channel = channel
        self._closed = False
        self._memory_service: memory_pb2_grpc.MemoryServiceStub | None = None
        self._task_store_service: task_store_pb2_grpc.TaskStoreServiceStub | None = None

    @property
    def channel(self) -> grpc.aio.Channel:
        if self._channel is None:
            if self._closed:
                raise RuntimeError("controller gRPC client is closed")
            options = (
                ("grpc.max_receive_message_length", self.max_message_bytes),
                ("grpc.max_send_message_length", self.max_message_bytes),
            )
            if self.credentials is not None:
                self._channel = grpc.aio.secure_channel(self.target, self.credentials, options=options)
            elif self.secure:
                self._channel = grpc.aio.secure_channel(self.target, controller_channel_credentials(), options=options)
            else:
                self._channel = grpc.aio.insecure_channel(self.target, options=options)
        return self._channel

    @property
    def memory_service(self) -> memory_pb2_grpc.MemoryServiceStub:
        if self._memory_service is None:
            self._memory_service = memory_pb2_grpc.MemoryServiceStub(self.channel)
        return self._memory_service

    @property
    def task_store_service(self) -> task_store_pb2_grpc.TaskStoreServiceStub:
        if self._task_store_service is None:
            self._task_store_service = task_store_pb2_grpc.TaskStoreServiceStub(self.channel)
        return self._task_store_service

    async def call_options(self, user_id: str | None = None) -> dict[str, Any]:
        # Substrate replaces this placeholder at the controller's runtime origin.
        token = await self.token_provider.get_token() if self.token_provider is not None else None
        metadata: list[tuple[str, str]] = [("authorization", f"Bearer {token or 'placeholder'}")]
        if self.agent_name:
            metadata.append(("x-agent-name", self.agent_name))
        if not user_id:
            from .a2a._context import get_request_user_id

            user_id = get_request_user_id()
        if user_id:
            metadata.append(("x-user-id", user_id))
        return {"metadata": metadata, "timeout": self.timeout}

    async def close(self) -> None:
        if self._closed:
            return
        self._closed = True
        if self._owns_channel and self._channel is not None:
            await self._channel.close()

    async def __aenter__(self) -> AsyncControllerClient:
        return self

    async def __aexit__(self, *_: object) -> None:
        await self.close()


def _target_from_url(raw_url: str) -> tuple[str, bool]:
    parsed = urlsplit(raw_url)
    if not parsed.netloc or parsed.path not in ("", "/") or parsed.query or parsed.fragment:
        raise ValueError(f"controller API URL {raw_url!r} must contain only a scheme and authority")
    if parsed.scheme not in ("http", "https"):
        raise ValueError(f"controller API URL {raw_url!r} must use http or https")
    return parsed.netloc, parsed.scheme == "https"
