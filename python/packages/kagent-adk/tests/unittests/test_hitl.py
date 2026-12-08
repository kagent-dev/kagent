"""Tests for ADK-native approval and current-task A2A HITL translation."""

from __future__ import annotations

import pytest
from a2a.server.agent_execution.context import RequestContext
from a2a.server.context import ServerCallContext
from a2a.types import Message, Part, Role, SendMessageRequest, Task, TaskState, TaskStatus
from google.adk.a2a.converters.part_converter import (
    convert_a2a_part_to_genai_part,
    convert_genai_part_to_a2a_part,
)
from google.adk.flows.llm_flows.functions import REQUEST_CONFIRMATION_FUNCTION_CALL_NAME
from google.adk.tools.tool_confirmation import ToolConfirmation
from google.genai import types as genai_types
from kagent.core.a2a import (
    AskUserRequest,
    AskUserResponse,
    HitlTool,
    NestedHitlRequest,
    ToolApproval,
    ToolApprovalRequest,
    ToolApprovalResponse,
    attach_hitl_extension,
    get_ask_user_request,
    get_tool_approval_request,
)

from kagent.adk._agent_executor import A2aAgentExecutor
from kagent.adk._approval import make_approval_callback
from kagent.adk._hitl import (
    RemoteHitlState,
    build_hitl_status_message,
    build_remote_hitl_state,
    build_resume_hitl_message,
    remote_hitl_hint,
)


class MockState(dict):
    pass


class MockEventActions:
    def __init__(self):
        self.requested_tool_confirmations: dict[str, ToolConfirmation] = {}


class MockToolContext:
    def __init__(self, tool_confirmation=None):
        self.state = MockState()
        self.function_call_id = "test_fc_id"
        self._event_actions = MockEventActions()
        self.tool_confirmation = tool_confirmation

    def request_confirmation(self, *, hint=None, payload=None):
        self._event_actions.requested_tool_confirmations[self.function_call_id] = ToolConfirmation(
            hint=hint,
            payload=payload,
        )


class MockBaseTool:
    def __init__(self, name: str, *, require_approval: bool = False):
        self.name = name
        self.kagent_requires_approval = require_approval


class TestMakeApprovalCallback:
    def test_allows_non_approval_tools(self):
        callback = make_approval_callback()
        ctx = MockToolContext()
        assert callback(MockBaseTool("read_file"), {"path": "/tmp"}, ctx) is None
        assert not ctx._event_actions.requested_tool_confirmations

    def test_blocks_approval_tools_and_requests_confirmation(self):
        callback = make_approval_callback()
        ctx = MockToolContext()
        result = callback(MockBaseTool("delete_file", require_approval=True), {"path": "/tmp"}, ctx)
        assert result == {"status": "confirmation_requested", "tool": "delete_file"}
        assert "delete_file" in ctx._event_actions.requested_tool_confirmations["test_fc_id"].hint

    def test_approved_confirmation_allows_execution(self):
        callback = make_approval_callback()
        ctx = MockToolContext(tool_confirmation=ToolConfirmation(confirmed=True))
        assert callback(MockBaseTool("delete_file", require_approval=True), {}, ctx) is None

    def test_rejected_confirmation_includes_reason(self):
        callback = make_approval_callback()
        ctx = MockToolContext(
            tool_confirmation=ToolConfirmation(
                confirmed=False,
                payload={"rejection_reason": "Dangerous path"},
            )
        )
        assert callback(MockBaseTool("delete_file", require_approval=True), {}, ctx) == (
            "Tool call was rejected by user. Reason: Dangerous path"
        )

    def test_rejected_confirmation_without_reason(self):
        callback = make_approval_callback()
        ctx = MockToolContext(tool_confirmation=ToolConfirmation(confirmed=False))
        assert (
            callback(MockBaseTool("delete_file", require_approval=True), {}, ctx) == "Tool call was rejected by user."
        )


def _tool(identifier: str, name: str = "delete_file") -> HitlTool:
    return HitlTool(
        id=identifier,
        call_id=f"call-{identifier}",
        name=name,
        args={"path": f"/{identifier}"} if name != "ask_user" else {"questions": [{"question": "Where?"}]},
    )


def _stored_task(request: ToolApprovalRequest | AskUserRequest, *, state=TaskState.TASK_STATE_INPUT_REQUIRED) -> Task:
    message = Message(message_id="pause-message", role=Role.ROLE_AGENT, task_id="task-1", context_id="context-1")
    attach_hitl_extension(message, request)
    return Task(
        id="task-1",
        context_id="context-1",
        status=TaskStatus(state=state, message=message),
    )


def _incoming(response: ToolApprovalResponse | AskUserResponse) -> Message:
    message = Message(message_id="response-message", role=Role.ROLE_USER, task_id="task-1", context_id="context-1")
    return attach_hitl_extension(message, response)


def _confirmations(message: Message) -> dict[str, ToolConfirmation]:
    result = {}
    for part in message.parts:
        genai_part = convert_a2a_part_to_genai_part(part)
        assert genai_part is not None and not isinstance(genai_part, list)
        response = genai_part.function_response
        assert response is not None and response.id is not None
        result[response.id] = ToolConfirmation.from_response_dict(response.response or {})
    return result


def test_direct_tool_approvals_use_stored_task_not_session_history():
    task = _stored_task(ToolApprovalRequest(tools=[_tool("confirm-1"), _tool("confirm-2", "restart")]))
    incoming = _incoming(
        ToolApprovalResponse(
            approvals=[
                ToolApproval(id="confirm-1", approved=True),
                ToolApproval(id="confirm-2", approved=False, rejection_reason="not now"),
            ]
        )
    )

    confirmations = _confirmations(build_resume_hitl_message(task, incoming))

    assert confirmations["confirm-1"].confirmed is True
    assert confirmations["confirm-1"].payload is None
    assert confirmations["confirm-2"].confirmed is False
    assert confirmations["confirm-2"].payload == {"rejection_reason": "not now"}


@pytest.mark.parametrize(
    ("approvals", "error"),
    [
        ([ToolApproval(id="confirm-1", approved=True)] * 2, "duplicate ids"),
        ([ToolApproval(id="unknown", approved=True)], "missing id"),
        (
            [ToolApproval(id="confirm-1", approved=True), ToolApproval(id="unknown", approved=True)],
            "unknown ids",
        ),
    ],
)
def test_direct_tool_approval_rejects_invalid_correlation(approvals, error):
    task = _stored_task(ToolApprovalRequest(tools=[_tool("confirm-1")]))
    with pytest.raises(ValueError, match=error):
        build_resume_hitl_message(task, _incoming(ToolApprovalResponse(approvals=approvals)))


def test_direct_ask_user_response():
    request = AskUserRequest(id="ask-confirm", questions=[{"question": "Which namespace?"}])
    incoming = _incoming(
        AskUserResponse(id="ask-confirm", answers=[{"answer": ["default"]}]),
    )

    confirmation = _confirmations(build_resume_hitl_message(_stored_task(request), incoming))["ask-confirm"]

    assert confirmation.confirmed is True
    assert confirmation.payload == {"answers": [{"answer": ["default"]}]}


@pytest.mark.parametrize(
    ("answers", "error"),
    [
        ([{"answer": []}], "question 1 has no answer"),
        ([{"answer": ["PostgreSQL", "MySQL"]}], "question 1 takes one answer, not 2"),
    ],
)
def test_direct_ask_user_rejects_invalid_selection(answers, error):
    request = AskUserRequest(
        id="ask-confirm",
        questions=[{"question": "Which database?", "choices": ["PostgreSQL", "MySQL"], "multiple": False}],
    )
    with pytest.raises(ValueError, match=error):
        build_resume_hitl_message(_stored_task(request), _incoming(AskUserResponse(id="ask-confirm", answers=answers)))


def test_nested_ask_user_rejects_invalid_selection():
    child = _tool("child-confirm", "ask_user")
    request = AskUserRequest(
        id="parent-confirm",
        questions=[{"question": "Which database?", "choices": ["PostgreSQL", "MySQL"], "multiple": False}],
        nested=NestedHitlRequest(
            subagent_name="child_agent",
            task_id="child-task",
            context_id="child-context",
            tools=[child],
        ),
    )
    for answers, error in [
        ([{"answer": []}], "question 1 has no answer"),
        ([{"answer": ["PostgreSQL", "MySQL"]}], "question 1 takes one answer, not 2"),
    ]:
        with pytest.raises(ValueError, match=error):
            build_resume_hitl_message(
                _stored_task(request),
                _incoming(AskUserResponse(id="child-confirm", answers=answers)),
            )


def test_executor_hitl_translation_preserves_the_admitted_public_input():
    incoming = _incoming(AskUserResponse(id="ask-confirm", answers=[{"answer": ["default"]}]))
    task = _stored_task(AskUserRequest(id="ask-confirm", questions=[{"question": "Which namespace?"}]))
    request = SendMessageRequest(message=incoming, metadata={"source": "test"})
    request.configuration.history_length = 3
    context = RequestContext(ServerCallContext(), request, task_id=task.id, context_id=task.context_id, task=task)
    admitted_input = context.message.SerializeToString(deterministic=True)

    translated = A2aAgentExecutor(runner=lambda: None)._translate_hitl_response(context)

    assert context.message.SerializeToString(deterministic=True) == admitted_input
    confirmation = _confirmations(translated.message)["ask-confirm"]
    assert confirmation.confirmed is True
    assert confirmation.payload == {"answers": [{"answer": ["default"]}]}
    assert translated.call_context is context.call_context
    assert translated.current_task is task
    assert translated.configuration == context.configuration
    assert translated.metadata == context.metadata


def test_nested_tool_approvals_restore_remote_state():
    parent = _tool("parent-confirm", "child_agent")
    children = [_tool("child-confirm-1"), _tool("child-confirm-2", "restart")]
    request = ToolApprovalRequest(
        hint="Child needs approval",
        tools=[parent],
        nested=NestedHitlRequest(
            subagent_name="child_agent",
            task_id="child-task",
            context_id="child-context",
            tools=children,
        ),
    )
    incoming = _incoming(
        ToolApprovalResponse(
            approvals=[
                ToolApproval(id="child-confirm-1", approved=True),
                ToolApproval(id="child-confirm-2", approved=False, rejection_reason="not now"),
            ]
        )
    )

    confirmation = _confirmations(build_resume_hitl_message(_stored_task(request), incoming))["parent-confirm"]
    remote_state = RemoteHitlState.model_validate(confirmation.payload)

    assert confirmation.confirmed is False
    assert remote_state.task_id == "child-task"
    assert remote_state.context_id == "child-context"
    assert isinstance(remote_state.hitl_request, ToolApprovalRequest)
    assert isinstance(remote_state.hitl_response, ToolApprovalResponse)
    assert [item.id for item in remote_state.hitl_response.approvals] == ["child-confirm-1", "child-confirm-2"]


def test_nested_ask_user_uses_child_response_and_parent_confirmation_ids():
    child = _tool("child-confirm", "ask_user")
    request = AskUserRequest(
        id="parent-confirm",
        questions=[{"question": "Which namespace?"}],
        nested=NestedHitlRequest(
            subagent_name="child_agent",
            task_id="child-task",
            context_id="child-context",
            tools=[child],
        ),
    )
    incoming = _incoming(
        AskUserResponse(id="child-confirm", answers=[{"answer": ["default"]}]),
    )

    confirmation = _confirmations(build_resume_hitl_message(_stored_task(request), incoming))["parent-confirm"]
    remote_state = RemoteHitlState.model_validate(confirmation.payload)

    assert confirmation.confirmed is True
    assert isinstance(remote_state.hitl_response, AskUserResponse)
    assert remote_state.hitl_response.id == "child-confirm"


def test_nested_ask_status_preserves_parent_confirmation_id():
    child_request = AskUserRequest(id="child-confirm", questions=[{"question": "Which namespace?"}])
    remote_state = RemoteHitlState(
        task_id="child-task",
        context_id="child-context",
        subagent_name="child_agent",
        hitl_request=child_request,
    )
    function_call = genai_types.Part(
        function_call=genai_types.FunctionCall(
            id="parent-confirm",
            name=REQUEST_CONFIRMATION_FUNCTION_CALL_NAME,
            args={
                "originalFunctionCall": {
                    "id": "parent-call",
                    "name": "child_agent",
                    "args": {"request": "help"},
                },
                "toolConfirmation": {
                    "hint": "Child needs an answer",
                    "payload": remote_state.model_dump(exclude_none=True),
                },
            },
        )
    )
    converted = convert_genai_part_to_a2a_part(function_call)
    assert converted is not None and not isinstance(converted, list)

    status_message = build_hitl_status_message([converted], "task-1", "context-1", activated=True)
    public_request = get_ask_user_request(status_message)

    assert public_request is not None
    assert public_request.id == "parent-confirm"
    assert public_request.nested is not None
    assert public_request.nested.tools[0].id == "child-confirm"


def test_resume_rejects_non_input_required_task():
    task = _stored_task(
        ToolApprovalRequest(tools=[_tool("confirm-1")]),
        state=TaskState.TASK_STATE_COMPLETED,
    )
    with pytest.raises(ValueError, match="input-required"):
        build_resume_hitl_message(
            task,
            _incoming(ToolApprovalResponse(approvals=[ToolApproval(id="confirm-1", approved=True)])),
        )


def test_remote_hitl_hint_tool_approval():
    task = _stored_task(ToolApprovalRequest(tools=[_tool("child-confirm", "delete_pod")]))
    state = build_remote_hitl_state(task, "k8s_agent")

    assert state is not None
    assert remote_hitl_hint(state) == "Remote agent 'k8s_agent' requires approval for tool(s): delete_pod"


def test_remote_hitl_hint_ask_user():
    task = _stored_task(
        AskUserRequest(id="confirm-1", questions=[{"question": "What is the GitHub owner/org for the repo?"}])
    )
    state = build_remote_hitl_state(task, "github_agent")

    assert state is not None
    assert remote_hitl_hint(state) == "Remote agent 'github_agent' asks: What is the GitHub owner/org for the repo?"


def test_remote_hitl_hint_ask_user_nested():
    """A two-level nested ask_user pause should also surface the real question
    from the top-level questions field, not just the bare 'ask_user' tool name."""
    question = "What is the GitHub owner/org for the repo?"
    task = _stored_task(
        AskUserRequest(
            id="confirm-1",
            questions=[{"question": question}],
            nested=NestedHitlRequest(
                subagent_name="grandchild_agent",
                task_id="grandchild-task",
                context_id="grandchild-context",
                tools=[
                    HitlTool(
                        id="confirm-2",
                        call_id="confirm-2",
                        name="ask_user",
                        args={"questions": [{"question": question}]},
                    )
                ],
            ),
        )
    )
    state = build_remote_hitl_state(task, "github_agent")

    assert state is not None
    assert state.hitl_request.nested is not None
    assert remote_hitl_hint(state) == f"Remote agent 'github_agent' asks: {question}"


def test_resume_rejects_input_required_task_without_public_hitl_request():
    task = Task(
        id="task-1",
        context_id="context-1",
        status=TaskStatus(
            state=TaskState.TASK_STATE_INPUT_REQUIRED,
            message=Message(message_id="pause", role=Role.ROLE_AGENT, parts=[]),
        ),
    )
    with pytest.raises(ValueError, match="no HITL request"):
        build_resume_hitl_message(
            task,
            _incoming(ToolApprovalResponse(approvals=[ToolApproval(id="confirm-1", approved=True)])),
        )


def _confirmation_part(confirmation_id: str, tool_name: str, args: dict, hint: str | None = None) -> Part:
    function_call = genai_types.Part(
        function_call=genai_types.FunctionCall(
            id=confirmation_id,
            name=REQUEST_CONFIRMATION_FUNCTION_CALL_NAME,
            args={
                "originalFunctionCall": {"id": f"call-{confirmation_id}", "name": tool_name, "args": args},
                "toolConfirmation": {"hint": hint} if hint else {},
            },
        )
    )
    converted = convert_genai_part_to_a2a_part(function_call)
    assert converted is not None and not isinstance(converted, list)
    return converted


def _status_text(message: Message) -> str:
    return "".join(part.text for part in message.parts if part.HasField("text"))


def test_status_message_without_activation_names_the_tool():
    part = _confirmation_part("confirm-1", "delete_file", {"path": "/tmp/x"})

    status_message = build_hitl_status_message([part], "task-1", "context-1", activated=False)

    assert get_tool_approval_request(status_message) is None
    assert _status_text(status_message) == "Approval is required for tool(s): delete_file"


def test_status_message_keeps_the_hint_and_the_tool_name():
    part = _confirmation_part("confirm-1", "delete_file", {"path": "/tmp/x"}, hint="Deleting this file is permanent")

    status_message = build_hitl_status_message([part], "task-1", "context-1", activated=False)

    assert _status_text(status_message) == "Deleting this file is permanent (delete_file)"


def test_status_message_keeps_every_hint_across_tools():
    parts = [
        _confirmation_part("confirm-1", "delete_file", {"path": "/tmp/x"}, hint="Deleting is permanent"),
        _confirmation_part("confirm-2", "restart_pod", {"name": "api"}),
    ]

    status_message = build_hitl_status_message(parts, "task-1", "context-1", activated=False)

    assert _status_text(status_message) == "Deleting is permanent (delete_file, restart_pod)"


def test_status_message_skips_a_confirmation_part_without_a_call():
    unusable = convert_genai_part_to_a2a_part(
        genai_types.Part(function_call=genai_types.FunctionCall(name=REQUEST_CONFIRMATION_FUNCTION_CALL_NAME, args={}))
    )
    assert unusable is not None and not isinstance(unusable, list)

    status_message = build_hitl_status_message([unusable], "task-1", "context-1", activated=False)

    assert _status_text(status_message) == "Human input is required before the agent can continue."


def test_status_message_without_activation_carries_the_question():
    part = _confirmation_part(
        "confirm-1",
        "ask_user",
        {"questions": [{"question": "Which namespace?"}]},
        hint="Which namespace?",
    )

    status_message = build_hitl_status_message([part], "task-1", "context-1", activated=False)

    assert get_ask_user_request(status_message) is None
    assert _status_text(status_message) == "Which namespace?"


def test_status_message_with_activation_keeps_the_same_text():
    part = _confirmation_part("confirm-1", "delete_file", {"path": "/tmp/x"})

    status_message = build_hitl_status_message([part], "task-1", "context-1", activated=True)
    request = get_tool_approval_request(status_message)

    assert request is not None
    assert request.tools[0].name == "delete_file"
    assert _status_text(status_message) == "Approval is required for tool(s): delete_file"
    assert request.hint == _status_text(status_message)


def test_status_message_without_confirmation_parts_stays_generic():
    status_message = build_hitl_status_message(
        [Part(text="waiting on authorization")], "task-1", "context-1", activated=True
    )

    assert get_tool_approval_request(status_message) is None
    assert _status_text(status_message) == "Human input is required before the agent can continue."


def test_status_message_ask_user_without_questions_asks_for_approval():
    part = _confirmation_part("confirm-1", "ask_user", {"questions": []})

    status_message = build_hitl_status_message([part], "task-1", "context-1", activated=True)
    request = get_tool_approval_request(status_message)

    assert get_ask_user_request(status_message) is None
    assert request is not None
    assert request.tools[0].name == "ask_user"
    assert _status_text(status_message) == "Approval is required for tool(s): ask_user"


def test_status_message_ask_user_drops_questions_without_text():
    part = _confirmation_part(
        "confirm-1",
        "ask_user",
        {"questions": [{"question": ""}, {"question": "Which cluster?"}]},
    )

    status_message = build_hitl_status_message([part], "task-1", "context-1", activated=True)
    request = get_ask_user_request(status_message)

    assert request is not None
    assert request.questions == [{"question": "Which cluster?"}]
    assert _status_text(status_message) == "Which cluster?"
