"""LangGraph Agent Executor for A2A Protocol.

This module implements an agent executor that runs LangGraph workflows
within the A2A (Agent-to-Agent) protocol, converting graph events to A2A events.
"""

import asyncio
import logging
import uuid
from collections.abc import Callable, Mapping
from typing import Any

try:
    from typing import override  # Python 3.12+
except ImportError:
    from typing_extensions import override

from a2a.server.agent_execution import AgentExecutor
from a2a.server.agent_execution.context import RequestContext
from a2a.server.events.event_queue import EventQueue
from a2a.types import (
    Message,
    Part,
    Role,
    Task,
    TaskState,
    TaskStatus,
    TaskStatusUpdateEvent,
)
from kagent.core.a2a import (
    AskUserRequest,
    HitlTool,
    ToolApprovalRequest,
    ask_user_questions,
    attach_hitl_extension,
    get_ask_user_request,
    get_ask_user_response,
    get_hitl_payload,
    get_tool_approval_request,
    get_tool_approval_response,
    hitl_activated,
    hitl_status_text,
    now_timestamp,
    require_ask_user_response,
    require_tool_approval_response,
)
from langchain_core.runnables import RunnableConfig
from pydantic import BaseModel

from langgraph.graph.state import CompiledStateGraph
from langgraph.types import Command

from ._converters import _convert_langgraph_event_to_a2a
from ._error_mappings import get_user_friendly_error_message

logger = logging.getLogger(__name__)


class LangGraphAgentExecutorConfig(BaseModel):
    """Configuration for the LangGraphAgentExecutor."""

    # Maximum time to wait for graph execution (seconds)
    execution_timeout: float = 300.0

    # Whether to stream intermediate results
    enable_streaming: bool = True

    # LangSmith/LangChain run name of each turn (default: kagent-langgraph-exec/-resume)
    run_name: str | None = None

    # Send pending LangChain tracer runs before a turn ends. kagent suspends the
    # Actor at every turn boundary, so runs still queued in the background
    # thread would otherwise never be sent (they stay "pending" in LangSmith).
    flush_traces: bool = True


#: Correlation ids this executor assigns to LangChain ``HumanInTheLoopMiddleware``
#: action requests, which carry no id of their own: ``lc-hitl:<interrupt id>:<index>``.
MIDDLEWARE_ID_PREFIX = "lc-hitl:"


def _middleware_id(interrupt_id: str, index: int) -> str:
    return f"{MIDDLEWARE_ID_PREFIX}{interrupt_id}:{index}"


def _to_middleware_resume(resume_value: dict[str, Any]) -> Any:
    """Turn a hitl/v1 ``tool_approval_response`` into ``HumanInTheLoopMiddleware``'s resume value.

    The middleware expects ``{"decisions": [...]}`` with one decision per action
    request, in order. The index in each generated id gives the order. Several
    pending interrupts resume with LangGraph's map keyed by interrupt id.
    Responses for graphs that set their own ids are returned unchanged.
    """
    approvals = resume_value.get("approvals") or []
    if not approvals or not all(str(a.get("id", "")).startswith(MIDDLEWARE_ID_PREFIX) for a in approvals):
        return resume_value
    by_interrupt: dict[str, list[tuple[int, dict[str, Any]]]] = {}
    for approval in approvals:
        interrupt_id, _, index = str(approval["id"])[len(MIDDLEWARE_ID_PREFIX) :].rpartition(":")
        if approval.get("approved"):
            decision: dict[str, Any] = {"type": "approve"}
        else:
            decision = {"type": "reject"}
            if approval.get("rejection_reason"):
                decision["message"] = approval["rejection_reason"]
        by_interrupt.setdefault(interrupt_id, []).append((int(index), decision))
    resumes = {iid: {"decisions": [d for _, d in sorted(items)]} for iid, items in by_interrupt.items()}
    return next(iter(resumes.values())) if len(resumes) == 1 else resumes


async def _flush_traces() -> None:
    try:
        from langchain_core.tracers.langchain import wait_for_all_tracers
    except ImportError:  # pragma: no cover
        return
    try:
        await asyncio.to_thread(wait_for_all_tracers)
    except Exception:  # noqa: BLE001 - tracing must never fail a turn
        logger.warning("Flushing LangChain tracers failed", exc_info=True)


def _hitl_request(tools: list[HitlTool], text: str) -> AskUserRequest | ToolApprovalRequest:
    """An ask_user interrupt becomes a question; anything else becomes an approval.

    An ask_user call with no answerable question becomes an approval too: an
    empty question list gives a request that no response can satisfy, because
    resume requires one answer per question.
    """
    questions = ask_user_questions(tools)
    if questions:
        return AskUserRequest(id=tools[0].id, questions=questions)
    return ToolApprovalRequest(hint=text, tools=tools)


class LangGraphAgentExecutor(AgentExecutor):
    """An AgentExecutor that runs LangGraph workflows against A2A requests.

    This executor integrates LangGraph with the A2A protocol, handling session
    management, event streaming, and result aggregation.
    """

    def __init__(
        self,
        *,
        graph: CompiledStateGraph,
        app_name: str,
        config: LangGraphAgentExecutorConfig | None = None,
        context_factory: Callable[[RequestContext], Any] | None = None,
    ):
        """Initialize the executor.

        Args:
            graph: Compiled LangGraph
            app_name: Application name for session management
            config: Optional executor configuration
            context_factory: Optional callable that builds the graph's runtime
                context (``context_schema``) for a request, passed to
                ``astream(context=...)``. ``None`` from it means no context.
        """
        super().__init__()
        self._graph = graph
        self.app_name = app_name
        self._config = config or LangGraphAgentExecutorConfig()
        self._context_factory = context_factory

    def _create_graph_config(self, context: RequestContext) -> RunnableConfig:
        """Create LangGraph config from A2A request context."""
        # Extract session information
        session_id = getattr(context, "session_id", None) or context.context_id
        return {
            "configurable": {
                "thread_id": session_id,
                "app_name": self.app_name,
            },
            "project_name": self.app_name,
            "run_name": self._config.run_name or "kagent-langgraph-exec",
            "tags": [
                "kagent",
                "langgraph",
                f"app:{self.app_name}",
                f"task:{context.task_id}",
                f"context:{context.context_id}",
                f"session:{session_id}",
            ],
            "metadata": {
                "kagent_app_name": self.app_name,
                "a2a_context_id": context.context_id,
                "a2a_task_id": context.task_id,
                "a2a_request_id": getattr(context, "request_id", None),
            },
        }

    async def _stream_graph_events(
        self,
        graph: CompiledStateGraph,
        input_data: dict[str, Any],
        config: RunnableConfig,
        context: RequestContext,
        event_queue: EventQueue,
    ) -> None:
        """Stream LangGraph events and convert them to A2A events."""
        # Track final state for interrupt detection
        final_state: dict[str, Any] | None = None

        # Track message IDs we've already sent to avoid duplicates
        sent_message_ids: set[str] = set()

        stream_kwargs: dict[str, Any] = {}
        if self._context_factory is not None:
            graph_context = self._context_factory(context)
            if graph_context is not None:
                stream_kwargs["context"] = graph_context

        # Stream events from the graph
        try:
            async for event in graph.astream(
                input_data,
                config,
                stream_mode="updates",
                **stream_kwargs,
            ):
                # Store final state
                final_state = event

                # Convert LangGraph events to A2A events
                a2a_events = await _convert_langgraph_event_to_a2a(
                    event, context.task_id, context.context_id, sent_message_ids
                )
                for a2a_event in a2a_events:
                    await event_queue.enqueue_event(a2a_event)
        finally:
            # Before the final status: that status ends the turn, and kagent then
            # suspends the Actor.
            if self._config.flush_traces:
                await _flush_traces()

        # Check for interrupts after streaming completes
        if final_state and final_state.get("__interrupt__"):
            interrupt_data = final_state["__interrupt__"]
            headers = _call_state(context).get("headers")
            await self._handle_interrupt(
                interrupt_data=interrupt_data,
                task_id=context.task_id,
                context_id=context.context_id,
                event_queue=event_queue,
                hitl_enabled=hitl_activated(headers if isinstance(headers, Mapping) else {}),
            )
            # Interrupt detected - input_required event already sent, so return early
            return

        await event_queue.enqueue_event(
            TaskStatusUpdateEvent(
                task_id=context.task_id,
                status=TaskStatus(
                    state=TaskState.TASK_STATE_COMPLETED,
                    timestamp=now_timestamp(),
                ),
                context_id=context.context_id,
            )
        )

    async def _handle_interrupt(
        self,
        interrupt_data: list[Any],
        task_id: str,
        context_id: str,
        event_queue: EventQueue,
        hitl_enabled: bool,
    ) -> None:
        """Handle interrupt from LangGraph and convert to A2A input_required event.

        BYO graphs call ``interrupt()`` with ``action_requests``: tool calls that
        need approval. ``action_requests[].id`` is the HITL correlation id (and
        usually the tool call id); the same id comes back in the resume value's
        ``tool_approval_response.approvals[].id``.

        LangChain's ``HumanInTheLoopMiddleware`` interrupts with the same
        ``action_requests`` key but no ids. Those get ``lc-hitl:<interrupt id>:<index>``
        (see ``_to_middleware_resume``), and their ``description`` becomes the hint.
        Every pending interrupt is included (parallel tool calls can raise several).
        """
        if not interrupt_data:
            logger.warning("Empty interrupt data received")
            return

        tools: list[HitlTool] = []
        hints: list[str] = []
        for n, item in enumerate(interrupt_data):
            # Safely extract interrupt value (LangGraph-specific format)
            if hasattr(item, "value"):
                interrupt_value = item.value
            elif isinstance(item, dict):
                interrupt_value = item
            else:
                logger.error(f"Unexpected interrupt data type: {type(item)}")
                continue
            if not isinstance(interrupt_value, Mapping):
                logger.warning("Interrupt value is not a mapping, ignoring: %r", interrupt_value)
                continue
            interrupt_id = str(getattr(item, "id", None) or f"interrupt{n}")

            action_requests_raw = interrupt_value.get("action_requests", [])
            if not action_requests_raw:
                logger.warning("Interrupt has no action_requests, ignoring")
                continue

            for index, action in enumerate(action_requests_raw):
                if not isinstance(action, Mapping):
                    logger.warning(
                        "Skipping malformed action_request entry of type %s: %r",
                        type(action),
                        action,
                    )
                    continue
                tool_name = str(action.get("name") or "")
                # id is the opaque HITL correlation id; call_id is the tool call id.
                # Graphs typically set both to the LangChain tool call id.
                correlation_id = str(action.get("id") or "") or _middleware_id(interrupt_id, index)
                if not tool_name:
                    logger.warning("Skipping an action_request without a tool name: %r", action)
                    continue
                tool_args = action.get("args")
                call_id = str(action.get("call_id") or correlation_id)
                tools.append(
                    HitlTool(
                        id=correlation_id,
                        call_id=call_id,
                        name=tool_name,
                        args=tool_args if isinstance(tool_args, dict) else {},
                    )
                )
                if action.get("description"):
                    hints.append(str(action["description"]))

        # The text part names the tools (or carries the graph's own description)
        # so a client that did not activate the extension still learns what it
        # is being asked.
        text = "\n\n".join(hints) or hitl_status_text(tools)
        status_message = Message(
            message_id=str(uuid.uuid4()),
            role=Role.ROLE_AGENT,
            task_id=task_id,
            context_id=context_id,
            parts=[Part(text=text)],
        )
        # With no usable action request there is nothing for a client to decide on,
        # so the pause stays text-only rather than carrying an empty request.
        if hitl_enabled and tools:
            attach_hitl_extension(status_message, _hitl_request(tools, text))

        await event_queue.enqueue_event(
            TaskStatusUpdateEvent(
                task_id=task_id,
                status=TaskStatus(
                    state=TaskState.TASK_STATE_INPUT_REQUIRED,
                    timestamp=now_timestamp(),
                    message=status_message,
                ),
                context_id=context_id,
            )
        )

    @override
    async def cancel(self, context: RequestContext, event_queue: EventQueue):
        """Cancel the execution."""
        # TODO: Implement proper cancellation logic if needed
        raise NotImplementedError("Cancellation is not implemented")

    def _is_resume_command(self, context: RequestContext) -> bool:
        """Check if message is a resume command for an interrupted task."""
        # Must have an existing task in input_required state to resume
        if not context.current_task:
            return False

        if context.current_task.status.state != TaskState.TASK_STATE_INPUT_REQUIRED:
            return False

        # Route even malformed or wrong-type HITL responses through validation.
        return get_hitl_payload(context.message) is not None

    async def _handle_resume(
        self,
        context: RequestContext,
        event_queue: EventQueue,
    ) -> None:
        """Resume graph execution after interrupt with the hitl/v1 response payload."""
        approval_response = get_tool_approval_response(context.message)
        ask_response = get_ask_user_response(context.message)
        stored_message = context.current_task.status.message if context.current_task else None
        tool_request = get_tool_approval_request(stored_message)
        ask_request = get_ask_user_request(stored_message)

        if tool_request is not None:
            resume_value = require_tool_approval_response(tool_request, approval_response).model_dump(exclude_none=True)
            resume_value = _to_middleware_resume(resume_value)
        elif ask_request is not None:
            resume_value = require_ask_user_response(ask_request, ask_response).model_dump(exclude_none=True)
        else:
            raise ValueError("Stored input-required task has no HITL request")

        thread_id = getattr(context, "session_id", None) or context.context_id

        logger.info(
            "Resuming after interrupt - task_id=%s, thread_id=%s, type=%s",
            context.task_id,
            thread_id,
            resume_value.get("type") or ("decisions" if "decisions" in resume_value else "interrupt map"),
        )

        resume_input = Command(resume=resume_value)
        # Create graph config with explicit thread_id
        config = {
            "configurable": {
                "thread_id": thread_id,  # Use thread from interrupted task!
                "app_name": self.app_name,
            },
            "project_name": self.app_name,
            "run_name": self._config.run_name or "kagent-langgraph-resume",
            "tags": [
                "kagent",
                "langgraph",
                "resume",
                f"app:{self.app_name}",
                f"task:{context.task_id}",
                f"context:{context.context_id}",
                f"thread:{thread_id}",
            ],
            "metadata": {
                "kagent_app_name": self.app_name,
                "a2a_context_id": context.context_id,
                "a2a_task_id": context.task_id,
                "thread_id": thread_id,
                "resume": True,
            },
        }

        # Send working status
        await event_queue.enqueue_event(
            TaskStatusUpdateEvent(
                task_id=context.task_id,
                status=TaskStatus(
                    state=TaskState.TASK_STATE_WORKING,
                    timestamp=now_timestamp(),
                ),
                context_id=context.context_id,
            )
        )

        # Resume graph execution
        try:
            await asyncio.wait_for(
                self._stream_graph_events(
                    self._graph,
                    resume_input,  # Pass Command instead of messages
                    config,
                    context,
                    event_queue,
                ),
                timeout=self._config.execution_timeout,
            )
        except Exception as e:
            logger.error(f"Error during resume: {e}", exc_info=True)
            await event_queue.enqueue_event(
                TaskStatusUpdateEvent(
                    task_id=context.task_id,
                    status=TaskStatus(
                        state=TaskState.TASK_STATE_FAILED,
                        timestamp=now_timestamp(),
                        message=Message(
                            message_id=str(uuid.uuid4()),
                            role=Role.ROLE_AGENT,
                            parts=[Part(text=f"Resume failed: {str(e)}")],
                        ),
                    ),
                    context_id=context.context_id,
                )
            )

    @override
    async def execute(
        self,
        context: RequestContext,
        event_queue: EventQueue,
    ):
        """Execute the LangGraph workflow and publish updates to the event queue."""
        if not context.message:
            raise ValueError("A2A request must have a message")

        # Check if this is a resume command (check before current_task check)
        # Resume commands can come as new messages to continue interrupted tasks
        if self._is_resume_command(context):
            logger.info(f"Resuming task {context.task_id} after interrupt")
            await self._handle_resume(context, event_queue)
            return

        # For new tasks, the first event must be a Task (not TaskStatusUpdateEvent).
        if not context.current_task:
            await event_queue.enqueue_event(
                Task(
                    id=context.task_id,
                    context_id=context.context_id,
                    status=TaskStatus(
                        state=TaskState.TASK_STATE_SUBMITTED,
                        message=context.message,
                        timestamp=now_timestamp(),
                    ),
                )
            )

        # Send working status
        await event_queue.enqueue_event(
            TaskStatusUpdateEvent(
                task_id=context.task_id,
                status=TaskStatus(
                    state=TaskState.TASK_STATE_WORKING,
                    timestamp=now_timestamp(),
                ),
                context_id=context.context_id,
            )
        )

        try:
            # Resolve the graph

            # Convert A2A message to LangChain format
            inputs = {"messages": [("user", context.get_user_input())]}

            # Create graph config
            config = self._create_graph_config(context)

            # Stream graph execution
            await asyncio.wait_for(
                self._stream_graph_events(self._graph, inputs, config, context, event_queue),
                timeout=self._config.execution_timeout,
            )

        except TimeoutError:
            logger.error(f"Graph execution timed out after {self._config.execution_timeout} seconds")
            await event_queue.enqueue_event(
                TaskStatusUpdateEvent(
                    task_id=context.task_id,
                    status=TaskStatus(
                        state=TaskState.TASK_STATE_FAILED,
                        timestamp=now_timestamp(),
                        message=Message(
                            message_id=str(uuid.uuid4()),
                            role=Role.ROLE_AGENT,
                            parts=[Part(text="Execution timed out")],
                        ),
                    ),
                    context_id=context.context_id,
                )
            )
        except Exception as e:
            logger.error(f"Error during LangGraph execution: {e}", exc_info=True)

            # Get user-friendly message
            user_message = get_user_friendly_error_message(e)

            await event_queue.enqueue_event(
                TaskStatusUpdateEvent(
                    task_id=context.task_id,
                    status=TaskStatus(
                        state=TaskState.TASK_STATE_FAILED,
                        timestamp=now_timestamp(),
                        message=Message(
                            message_id=str(uuid.uuid4()),
                            role=Role.ROLE_AGENT,
                            parts=[Part(text=user_message)],
                        ),
                    ),
                    context_id=context.context_id,
                )
            )


def _call_state(context: RequestContext) -> dict[str, Any]:
    state = getattr(context.call_context, "state", None)
    return state if isinstance(state, dict) else {}
