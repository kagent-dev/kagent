"""Remote A2A agent tool with HITL propagation.

Replaces the upstream ``AgentTool(RemoteA2aAgent(...))`` pairing with a single
``BaseTool`` that directly manages the A2A conversation with a remote agent.

When the remote agent returns ``TaskState.input_required`` (i.e. one of its
tools needs human approval), this tool calls ``request_confirmation()`` to
surface the HITL prompt to the parent agent's flow. On resume the user's
decision is forwarded to the remote agent's pending task.

This is a BaseToolset wrapper around KAgentRemoteA2ATool for runner cleanup purposes.
"""

import asyncio
import logging
import uuid
from typing import Any, Callable, Optional
from urllib.parse import urlparse

import httpx
from a2a.client import Client as A2AClient
from a2a.client import ClientCallContext, create_client
from a2a.client import ClientConfig as A2AClientConfig
from a2a.client.errors import A2AClientError
from a2a.helpers import new_text_message
from a2a.types import (
    AgentCard,
    CancelTaskRequest,
    Role,
    SendMessageRequest,
    StreamResponse,
    Task,
    TaskState,
)
from a2a.types import (
    Message as A2AMessage,
)
from google.adk.agents.readonly_context import ReadonlyContext
from google.adk.tools.base_tool import BaseTool
from google.adk.tools.base_toolset import BaseToolset
from google.adk.tools.tool_context import ToolContext
from google.genai import types as genai_types
from google.protobuf.json_format import MessageToDict
from kagent.core.a2a import (
    A2A_USAGE_METADATA_KEY,
    HITL_EXTENSION_HEADER,
    HITL_EXTENSION_URI,
    attach_hitl_extension,
)

from ._hitl import build_remote_hitl_state, get_remote_hitl_state, remote_hitl_hint
from ._request_headers import HEADERS_STATE_KEY
from ._request_identity import public_context_id, request_user_id

logger = logging.getLogger("kagent_adk." + __name__)

_USER_ID_CONTEXT_KEY = "x-user-id"
_SOURCE_HEADER = "x-kagent-source"
_SOURCE_SUBAGENT = "agent"

# Conversation-lineage headers propagated on outbound A2A calls so a remote
# agent can correlate this turn with the originating chat conversation —
# useful when downstream code keys per-conversation state (sessions, sandbox
# pods, cache entries) on a stable identifier across A2A hops.
#
# `x-kagent-parent-context-id` is the immediate caller's A2A context_id
# (the session id of the agent that ran this tool). It changes with every
# hop in a chain of A2A calls.
#
# `x-kagent-root-context-id` is the top-of-chain context_id — the agent at
# the start of the chain (typically the user-facing chat agent). It stays
# stable across every hop and across every turn of the same conversation,
# so downstream agents can use it to key state that should outlive a single
# A2A call (e.g. claim a per-conversation worker pod that survives between
# turns).
PARENT_CONTEXT_ID_HEADER = "x-kagent-parent-context-id"
ROOT_CONTEXT_ID_HEADER = "x-kagent-root-context-id"


def _extract_text_from_task(task: Task) -> str:
    """Extract text content from a completed task's artifacts or status message."""
    # Prefer artifacts (the canonical result)
    return _extract_text_from_artifacts(task) or _extract_text_from_status(task)


def _extract_text_from_artifacts(task: Task) -> str:
    """Extract text content from a task's artifacts."""
    texts: list[str] = []
    for artifact in task.artifacts:
        for part in artifact.parts:
            if part.HasField("text") and part.text:
                texts.append(part.text)
    return "\n".join(texts)


def _extract_text_from_status(task: Task) -> str:
    """Extract text content from a task's status message."""
    if not (task.status and task.status.message):
        return ""
    texts = [part.text for part in task.status.message.parts if part.HasField("text") and part.text]
    return "\n".join(texts)


def _failure_response(task: Task, context_id: Optional[str], fallback: str) -> dict[str, Any]:
    """Report a failed task to the parent.

    The status message names the failure. The artifacts, when the runtime kept
    them (an answer cut at the model's output limit, say), hold what the agent
    produced before it failed, and the parent reads them beside the reason. A
    failure without a message reads its text from the artifacts, as before.
    """
    reason = _extract_text_from_status(task)
    partial = _extract_text_from_artifacts(task)
    response: dict[str, Any] = {"subagent_session_id": context_id}
    if reason:
        response["error"] = reason
        if partial:
            response["result"] = partial
    else:
        response["error"] = partial or fallback
    return response


def _extract_usage_from_task(task: Task) -> Optional[dict]:
    """Extract usage metadata from a completed task."""
    if task.metadata:
        metadata = MessageToDict(task.metadata)
        usage = metadata.get(A2A_USAGE_METADATA_KEY)
        if usage and isinstance(usage, dict):
            return usage
    return None


class KAgentRemoteA2ATool(BaseTool):
    """A tool that calls a remote A2A agent and propagates HITL state."""

    def __init__(
        self,
        *,
        name: str,
        description: str,
        agent_card_url: str,
        httpx_client: Optional[httpx.AsyncClient] = None,
        header_provider: Optional[Callable[[Optional[ReadonlyContext]], dict[str, str]]] = None,
        isolate_sessions: bool = False,
    ) -> None:
        super().__init__(name=name, description=description)
        self._agent_card_url = agent_card_url
        self._httpx_client = httpx_client
        self._header_provider = header_provider
        self._isolate_sessions = isolate_sessions
        self._a2a_client: Optional[A2AClient] = None
        self._agent_card: Optional[AgentCard] = None
        # The receiving Agent assigns the context on the first call.
        self._last_context_id: str = ""
        self._call_lock = asyncio.Lock()

    def _context_id_for_call(self) -> str:
        """Return the sub-agent session for one outbound invocation."""
        if self._isolate_sessions:
            return ""
        return self._last_context_id

    async def _ensure_client(self) -> A2AClient:
        """Lazily initialize the A2A client."""
        if self._a2a_client is not None:
            return self._a2a_client

        if self._httpx_client is None:
            raise RuntimeError(
                f"No httpx client provided for remote A2A tool '{self.name}'. "
                "Use KAgentRemoteA2AToolset to manage the client lifecycle."
            )

        config = A2AClientConfig(
            httpx_client=self._httpx_client,
            streaming=False,
            polling=False,
        )
        parsed = urlparse(self._agent_card_url)
        if parsed.scheme and parsed.netloc:
            base_url = f"{parsed.scheme}://{parsed.netloc}"
            relative_card_path = parsed.path or None
        else:
            base_url = self._agent_card_url
            relative_card_path = None

        self._a2a_client = await create_client(
            base_url,
            client_config=config,
            relative_card_path=relative_card_path,
        )
        return self._a2a_client

    def _get_declaration(self) -> genai_types.FunctionDeclaration:
        """Same schema as AgentTool for agents without an input schema."""
        return genai_types.FunctionDeclaration(
            name=self.name,
            description=self.description,
            parameters=genai_types.Schema(
                type=genai_types.Type.OBJECT,
                properties={
                    "request": genai_types.Schema(type=genai_types.Type.STRING),
                },
                required=["request"],
            ),
        )

    def _build_call_context(self, tool_context: ToolContext) -> ClientCallContext:
        headers: dict[str, str] = {
            _SOURCE_HEADER: _SOURCE_SUBAGENT,
            _USER_ID_CONTEXT_KEY: (request_user_id.get() or tool_context.session.user_id),
            HITL_EXTENSION_HEADER: HITL_EXTENSION_URI,
        }

        # Derive conversation lineage so the remote agent can correlate this
        # turn with the originating chat conversation. See the header constant
        # docstrings at the top of this module for the parent/root semantics.
        headers.update(self._build_lineage_headers(tool_context))

        if self._header_provider:
            extra_headers = self._header_provider(tool_context)
            if extra_headers:
                # Merge caller-supplied headers on top of lineage so a custom
                # provider can override the defaults if it really wants to,
                # but the typical case (no custom provider) just gets lineage.
                headers.update(extra_headers)

        return ClientCallContext(
            state={_USER_ID_CONTEXT_KEY: (request_user_id.get() or tool_context.session.user_id)},
            service_parameters=headers,
        )

    def _build_lineage_headers(self, tool_context: ToolContext) -> dict[str, str]:
        """Compute the parent/root context_id headers for an outbound A2A call.

        - ``x-kagent-parent-context-id`` is set to this agent's own current
          session id (the immediate caller of the remote agent).
        - ``x-kagent-root-context-id`` is forwarded unchanged when we were
          ourselves called by an upstream agent that set it. If no upstream
          root header is present we are the top of the chain, so our own
          session id becomes the root.

        Returns an empty dict when no session id can be resolved (e.g. tests
        that pass a stub tool_context); the outbound request then matches
        existing behavior.
        """
        parent_context_id: Optional[str] = None
        inbound_headers: dict[str, Any] = {}

        # Runtime snapshots retain private native keys. Prefer this request's
        # public context, with a session fallback for local developer runners.
        session = getattr(tool_context, "session", None)
        if session is not None:
            parent_context_id = public_context_id.get() or getattr(session, "id", None)
            state = getattr(session, "state", None)
            if isinstance(state, dict):
                hdrs = state.get(HEADERS_STATE_KEY)
                if isinstance(hdrs, dict):
                    inbound_headers = hdrs

        if not parent_context_id:
            return {}

        root_context_id = inbound_headers.get(ROOT_CONTEXT_ID_HEADER) or parent_context_id

        return {
            PARENT_CONTEXT_ID_HEADER: str(parent_context_id),
            ROOT_CONTEXT_ID_HEADER: str(root_context_id),
        }

    async def run_async(self, *, args: dict[str, Any], tool_context: ToolContext) -> Any:
        """Execute the remote agent tool.

        Phase 1 (first invocation): Send the request to the remote agent.
          - If completed: return the result text.
          - If input_required: call request_confirmation() to pause and
            propagate the HITL prompt to the parent. Store subagent task_id
            and context_id in the confirmation payload.
          - If failed: return the error message.

        Phase 2 (resume after HITL): Forward the user's decision to the
        remote agent's pending task and return the final result.
        """
        if tool_context.tool_confirmation is not None:
            return await self._handle_resume(tool_context)

        return await self._handle_first_call(args, tool_context)

    async def _handle_first_call(self, args: dict[str, Any], tool_context: ToolContext) -> Any:
        if self._isolate_sessions:
            return await self._send_first_call(args, tool_context)
        async with self._call_lock:
            return await self._send_first_call(args, tool_context)

    async def _send_first_call(self, args: dict[str, Any], tool_context: ToolContext) -> Any:
        """Send input and retain the receiving Agent's conversation identity."""
        client = await self._ensure_client()

        request_text = args.get("request", "")
        context_id = self._context_id_for_call()
        message = new_text_message(
            request_text,
            role=Role.ROLE_USER,
            context_id=context_id,
        )
        send_request = SendMessageRequest(message=message)

        # Forward the authenticated user ID so the subagent session is scoped
        # to the same user as the parent agent session.
        call_context = self._build_call_context(tool_context)

        task: Optional[Task] = None
        try:
            async for chunk in client.send_message(request=send_request, context=call_context):
                if not isinstance(chunk, StreamResponse):
                    continue
                if chunk.HasField("task"):
                    task = chunk.task
                elif chunk.HasField("status_update"):
                    task = Task(
                        id=chunk.status_update.task_id,
                        context_id=chunk.status_update.context_id,
                        status=chunk.status_update.status,
                    )
                elif chunk.HasField("message"):
                    if not self._isolate_sessions:
                        self._last_context_id = chunk.message.context_id
                    return self._extract_text_from_message(chunk.message)
        except A2AClientError as e:
            return f"Remote agent '{self.name}' request failed: {e}"
        except Exception as e:
            logger.error("Error calling remote agent %s: %s", self.name, e, exc_info=True)
            return f"Remote agent '{self.name}' request failed: {e}"

        if task is None:
            return f"Remote agent '{self.name}' returned no result."

        context_id = task.context_id
        if not self._isolate_sessions:
            self._last_context_id = context_id
        state = task.status.state if task.status else None

        if state in (TaskState.TASK_STATE_INPUT_REQUIRED, TaskState.TASK_STATE_AUTH_REQUIRED):
            return await self._handle_input_required(task, tool_context, context_id)

        if state == TaskState.TASK_STATE_FAILED:
            return _failure_response(task, context_id, f"Remote agent '{self.name}' failed.")

        # completed — include the sub-agent's final LLM usage from task.metadata
        # so the parent can display it on the AgentCall card in the UI.
        result_text = _extract_text_from_task(task)
        usage = _extract_usage_from_task(task)
        if usage:
            return {"result": result_text, "usage": usage, "subagent_session_id": context_id}
        return {"result": result_text or "", "subagent_session_id": context_id}

    async def _handle_input_required(
        self, task: Task, tool_context: ToolContext, context_id: str | None = None, *, resumed: bool = False
    ) -> dict[str, Any]:
        """Handle a subagent that returned input_required (HITL).

        Calls request_confirmation() to pause the parent agent and surface
        the HITL prompt to the UI.  The subagent's task_id and context_id
        are stored in the confirmation payload so the resume path can
        forward the user's decision.

        ``resumed`` marks the second pause of one subagent run, which cannot be
        surfaced: this call is already confirmed, so another
        request_confirmation() raises no new prompt, and a pending result
        reads to the model as an invitation to call the subagent again. That
        starts a separate run and leaves the paused task waiting for input
        nobody is asked for, so the child task is cancelled best-effort and the
        failure is reported instead.
        """
        state = build_remote_hitl_state(task, self.name)
        if state is None:
            logger.error("Subagent %s returned input_required without a valid HITL extension", self.name)
            return {
                "status": "failed",
                "error": f"Remote agent '{self.name}' requested input without a valid HITL extension.",
                "subagent_session_id": task.context_id or context_id,
            }
        if resumed:
            logger.error(
                "Subagent %s needs more input for task %s after its decision was forwarded, "
                "which cannot be surfaced on a confirmed call",
                self.name,
                task.id,
            )
            await self._cancel_child_task(task.id, tool_context)
            return {
                "status": "failed",
                "error": (
                    f"Remote agent '{self.name}' needs more input while continuing task {task.id}, "
                    f"which cannot be requested during this call. Do not call '{self.name}' again for this work: "
                    "that would start a separate run. Report that the task needed additional input that could not be surfaced."
                ),
                "subagent_session_id": task.context_id or context_id,
            }

        hint = remote_hitl_hint(state)

        logger.info(
            "Subagent %s returned input_required (task=%s), requesting confirmation from parent",
            self.name,
            task.id,
        )

        tool_context.request_confirmation(hint=hint, payload=state.model_dump(exclude_none=True))
        return {
            "status": "pending",
            "waiting_for": "subagent_approval",
            "subagent": self.name,
            "subagent_session_id": task.context_id or context_id,
        }

    async def _cancel_child_task(self, task_id: str, tool_context: ToolContext) -> None:
        """Best-effort cancel of a child task that paused again on resume."""
        if not task_id:
            return
        try:
            client = await self._ensure_client()
            call_context = self._build_call_context(tool_context)
            await client.cancel_task(CancelTaskRequest(id=task_id), context=call_context)
        except Exception as e:
            logger.warning(
                "Failed to cancel child task %s on subagent %s after second input_required: %s",
                task_id,
                self.name,
                e,
            )

    async def _handle_resume(self, tool_context: ToolContext) -> Any:
        """Phase 2: Forward the user's decision to the remote agent's pending task."""
        confirmation = tool_context.tool_confirmation
        payload = confirmation.payload or {}
        remote_state = get_remote_hitl_state(payload)
        if remote_state is None:
            logger.error("Resume for %s without valid remote HITL state", self.name)
            return f"Cannot resume remote agent '{self.name}': missing task context."
        if remote_state.hitl_response is None:
            logger.error(
                "Resume for %s task %s without a HITL response",
                remote_state.subagent_name,
                remote_state.task_id,
            )
            return f"Cannot resume remote agent '{remote_state.subagent_name}': missing HITL response."

        decision_message = A2AMessage(
            message_id=str(uuid.uuid4()),
            task_id=remote_state.task_id,
            context_id=remote_state.context_id,
            role=Role.ROLE_USER,
        )
        attach_hitl_extension(decision_message, remote_state.hitl_response)
        send_request = SendMessageRequest(message=decision_message)

        logger.info(
            "Forwarding HITL response to subagent %s task %s",
            remote_state.subagent_name,
            remote_state.task_id,
        )

        client = await self._ensure_client()
        call_context = self._build_call_context(tool_context)
        task: Optional[Task] = None
        try:
            async for chunk in client.send_message(request=send_request, context=call_context):
                if not isinstance(chunk, StreamResponse):
                    continue
                if chunk.HasField("task"):
                    task = chunk.task
                elif chunk.HasField("status_update"):
                    task = Task(
                        id=chunk.status_update.task_id,
                        context_id=chunk.status_update.context_id,
                        status=chunk.status_update.status,
                    )
                elif chunk.HasField("message"):
                    return self._extract_text_from_message(chunk.message)
        except A2AClientError as e:
            return f"Remote agent '{remote_state.subagent_name}' resume failed: {e}"
        except Exception as e:
            logger.error("Error resuming remote agent %s: %s", remote_state.subagent_name, e, exc_info=True)
            return f"Remote agent '{remote_state.subagent_name}' resume failed: {e}"

        if task is None:
            return f"Remote agent '{remote_state.subagent_name}' returned no result after resume."

        task_state = task.status.state if task.status else None

        if task_state in (TaskState.TASK_STATE_INPUT_REQUIRED, TaskState.TASK_STATE_AUTH_REQUIRED):
            return await self._handle_input_required(
                task,
                tool_context,
                context_id=remote_state.context_id or self._last_context_id,
                resumed=True,
            )

        if task_state == TaskState.TASK_STATE_FAILED:
            return _failure_response(
                task,
                remote_state.context_id or self._last_context_id,
                f"Remote agent '{remote_state.subagent_name}' failed after resume.",
            )

        result_text = _extract_text_from_task(task)
        usage = _extract_usage_from_task(task)
        if usage:
            return {
                "result": result_text,
                "usage": usage,
                "subagent_session_id": remote_state.context_id or self._last_context_id,
            }
        # context_id from the confirmation payload is the original subagent session ID in case of interrupts
        return {
            "result": result_text,
            "subagent_session_id": remote_state.context_id or self._last_context_id,
        }

    @staticmethod
    def _extract_text_from_message(message: A2AMessage) -> str:
        """Extract text from a direct A2A Message response."""
        if not message.parts:
            return ""
        texts: list[str] = []
        for part in message.parts:
            if part.HasField("text") and part.text:
                texts.append(part.text)
        return "\n".join(texts)


class KAgentRemoteA2AToolset(BaseToolset):
    """A ``BaseToolset`` wrapper around ``KAgentRemoteA2ATool``.

    ADK's ``Runner.close()`` only discovers and closes ``BaseToolset`` instances
    (via ``_collect_toolset``), not bare ``BaseTool`` instances.  By wrapping
    the tool in this toolset the httpx client is guaranteed to be closed when
    the runner shuts down, preventing connection leaks across many agent runs.
    """

    def __init__(
        self,
        *,
        name: str,
        description: str,
        agent_card_url: str,
        httpx_client: httpx.AsyncClient,
        header_provider: Optional[Callable[[Optional[ReadonlyContext]], dict[str, str]]] = None,
        isolate_sessions: bool = False,
    ) -> None:
        super().__init__()
        self._httpx_client = httpx_client
        self._tool = KAgentRemoteA2ATool(
            name=name,
            description=description,
            agent_card_url=agent_card_url,
            httpx_client=httpx_client,
            header_provider=header_provider,
            isolate_sessions=isolate_sessions,
        )

    @property
    def name(self) -> str:
        return self._tool.name

    async def get_tools(self, readonly_context: Optional[ReadonlyContext] = None) -> list[BaseTool]:
        return [self._tool]

    async def close(self) -> None:
        """Close the httpx client owned by this toolset."""
        if self._httpx_client is not None:
            try:
                await self._httpx_client.aclose()
                logger.debug("Closed httpx client for remote A2A toolset %s", self._tool.name)
            except Exception as e:
                logger.warning(
                    "Failed to close httpx client for remote A2A toolset %s: %s",
                    self._tool.name,
                    e,
                )
            finally:
                self._httpx_client = None
