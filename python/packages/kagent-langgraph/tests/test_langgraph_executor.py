"""Tests for the LangGraph executor's interrupt handling."""

from unittest.mock import AsyncMock, MagicMock

from kagent.core.a2a import get_ask_user_request, get_tool_approval_request

from kagent.langgraph._executor import LangGraphAgentExecutor, _to_middleware_resume


def _executor() -> LangGraphAgentExecutor:
    return LangGraphAgentExecutor(graph=MagicMock(), app_name="test__NS__agent")


def _interrupt(*names: str) -> list[dict]:
    return [{"action_requests": [{"id": f"call-{name}", "name": name, "args": {"path": f"/{name}"}} for name in names]}]


def _ask_user_interrupt(*questions: str) -> list[dict]:
    return [
        {
            "action_requests": [
                {
                    "id": "call-ask",
                    "name": "ask_user",
                    "args": {"questions": [{"question": question} for question in questions]},
                }
            ]
        }
    ]


async def _handle(hitl_enabled: bool, *names: str, interrupt_data: list[dict] | None = None):
    event_queue = MagicMock()
    event_queue.enqueue_event = AsyncMock()
    await _executor()._handle_interrupt(
        interrupt_data=interrupt_data or _interrupt(*names),
        task_id="task-1",
        context_id="context-1",
        event_queue=event_queue,
        hitl_enabled=hitl_enabled,
    )
    event_queue.enqueue_event.assert_awaited_once()
    return event_queue.enqueue_event.await_args.args[0].status.message


def _text(message) -> str:
    return "".join(part.text for part in message.parts if part.HasField("text"))


async def test_interrupt_without_activation_names_the_tools():
    message = await _handle(False, "delete_file", "restart_pod")

    assert get_tool_approval_request(message) is None
    assert _text(message) == "Approval is required for tool(s): delete_file, restart_pod"


async def test_interrupt_with_activation_keeps_the_same_text():
    message = await _handle(True, "delete_file")

    request = get_tool_approval_request(message)

    assert request is not None
    assert request.tools[0].name == "delete_file"
    assert request.hint == "Approval is required for tool(s): delete_file"
    assert _text(message) == "Approval is required for tool(s): delete_file"


async def test_interrupt_ask_user_carries_the_questions():
    message = await _handle(True, interrupt_data=_ask_user_interrupt("Which namespace?", "Which cluster?"))

    request = get_ask_user_request(message)

    assert request is not None
    assert request.questions == [{"question": "Which namespace?"}, {"question": "Which cluster?"}]
    assert _text(message) == "Which namespace?; Which cluster?"


async def test_interrupt_ask_user_without_activation_still_asks():
    message = await _handle(False, interrupt_data=_ask_user_interrupt("Which namespace?"))

    assert get_ask_user_request(message) is None
    assert _text(message) == "Which namespace?"


async def test_interrupt_skips_action_requests_without_a_name():
    interrupt_data = [{"action_requests": [{"args": {"path": "/tmp"}}, {"id": "call-1"}, "not-a-mapping"]}]

    message = await _handle(True, interrupt_data=interrupt_data)

    assert get_tool_approval_request(message) is None
    assert _text(message) == "Human input is required before the agent can continue."


class _Interrupt:
    """Stand-in for langgraph.types.Interrupt."""

    def __init__(self, value, id):
        self.value = value
        self.id = id


def _middleware_interrupt(interrupt_id: str, *names: str) -> _Interrupt:
    # Shape of langchain.agents.middleware.HumanInTheLoopMiddleware's interrupt: no ids.
    return _Interrupt(
        {
            "action_requests": [
                {"name": name, "args": {"to": "a@b.c"}, "description": f"Approve {name}?"} for name in names
            ],
            "review_configs": [{"action_name": name, "allowed_decisions": ["approve", "reject"]} for name in names],
        },
        interrupt_id,
    )


async def test_interrupt_from_hitl_middleware_gets_ids_and_hint():
    message = await _handle(True, interrupt_data=[_middleware_interrupt("int-1", "send_email", "notify")])

    request = get_tool_approval_request(message)
    assert request is not None
    assert [t.id for t in request.tools] == ["lc-hitl:int-1:0", "lc-hitl:int-1:1"]
    assert [t.name for t in request.tools] == ["send_email", "notify"]
    assert _text(message) == "Approve send_email?\n\nApprove notify?"


async def test_interrupt_includes_every_pending_interrupt():
    message = await _handle(
        True, interrupt_data=[_middleware_interrupt("int-1", "a"), _middleware_interrupt("int-2", "b")]
    )

    request = get_tool_approval_request(message)
    assert [t.id for t in request.tools] == ["lc-hitl:int-1:0", "lc-hitl:int-2:0"]


def test_middleware_resume_orders_decisions_by_index():
    resume = _to_middleware_resume(
        {
            "type": "tool_approval_response",
            "approvals": [
                {"id": "lc-hitl:int-1:1", "approved": False, "rejection_reason": "no"},
                {"id": "lc-hitl:int-1:0", "approved": True},
            ],
        }
    )

    assert resume == {"decisions": [{"type": "approve"}, {"type": "reject", "message": "no"}]}


def test_middleware_resume_maps_several_interrupts_by_id():
    resume = _to_middleware_resume(
        {
            "type": "tool_approval_response",
            "approvals": [{"id": "lc-hitl:int-1:0", "approved": True}, {"id": "lc-hitl:int-2:0", "approved": False}],
        }
    )

    assert resume == {"int-1": {"decisions": [{"type": "approve"}]}, "int-2": {"decisions": [{"type": "reject"}]}}


def test_resume_for_graph_set_ids_is_unchanged():
    value = {"type": "tool_approval_response", "approvals": [{"id": "call-1", "approved": True}]}

    assert _to_middleware_resume(value) is value


async def test_interrupt_normalizes_non_dict_args():
    interrupt_data = [{"action_requests": [{"id": "call-1", "name": "delete_file", "args": "/tmp/x"}]}]

    message = await _handle(True, interrupt_data=interrupt_data)

    request = get_tool_approval_request(message)

    assert request is not None
    assert request.tools[0].args == {}
    assert _text(message) == "Approval is required for tool(s): delete_file"


async def test_interrupt_ask_user_without_questions_asks_for_approval():
    interrupt_data = [{"action_requests": [{"id": "call-ask", "name": "ask_user", "args": {"questions": []}}]}]

    message = await _handle(True, interrupt_data=interrupt_data)

    request = get_tool_approval_request(message)

    assert get_ask_user_request(message) is None
    assert request is not None
    assert request.tools[0].name == "ask_user"
    assert _text(message) == "Approval is required for tool(s): ask_user"


async def test_interrupt_ask_user_drops_questions_without_text():
    interrupt_data = [
        {
            "action_requests": [
                {
                    "id": "call-ask",
                    "name": "ask_user",
                    "args": {"questions": [{"question": ""}, "not-a-mapping", {"question": "Which cluster?"}]},
                }
            ]
        }
    ]

    message = await _handle(True, interrupt_data=interrupt_data)

    request = get_ask_user_request(message)

    assert request is not None
    assert request.questions == [{"question": "Which cluster?"}]
    assert _text(message) == "Which cluster?"
