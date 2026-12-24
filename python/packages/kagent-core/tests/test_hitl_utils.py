"""Tests for the public A2A HITL Message extension helpers."""

import pytest
from a2a.types import Message, Role

from kagent.core.a2a import (
    HITL_EXTENSION_URI,
    AskUserRequest,
    AskUserResponse,
    HitlTool,
    ToolApproval,
    ToolApprovalRequest,
    ToolApprovalResponse,
    attach_hitl_extension,
    get_ask_user_request,
    get_hitl_payload,
    get_tool_approval_request,
    get_tool_approval_response,
    hitl_activated,
    hitl_status_text,
    require_ask_user_response,
)


def test_attach_and_parse_decision() -> None:
    message = Message(role=Role.ROLE_USER, message_id="m", task_id="t", context_id="c")
    attach_hitl_extension(message, ToolApprovalResponse(approvals=[ToolApproval(id="approval-1", approved=True)]))

    assert message.extensions == [HITL_EXTENSION_URI]
    assert get_hitl_payload(message) == {
        "type": "tool_approval_response",
        "approvals": [{"id": "approval-1", "approved": True}],
    }
    assert get_tool_approval_response(message).approvals[0].approved


def test_parser_requires_declared_extension() -> None:
    message = Message(role=Role.ROLE_USER, message_id="m")
    assert get_hitl_payload(message) is None
    assert get_tool_approval_response(message) is None


def test_activation_requires_exact_uri() -> None:
    assert hitl_activated({"A2A-Extensions": HITL_EXTENSION_URI})
    assert hitl_activated({"a2a-extensions": f"other, {HITL_EXTENSION_URI}"})
    assert not hitl_activated({"A2A-Extensions": "https://kagent.dev/extensions/hitl/v2"})


def test_tool_approval_request_has_per_tool_correlation() -> None:
    request = ToolApprovalRequest(
        tools=[HitlTool(id="confirmation-1", call_id="call-1", name="delete_file")],
    )

    assert request.model_dump(exclude_none=True)["tools"] == [
        {"id": "confirmation-1", "call_id": "call-1", "name": "delete_file", "args": {}}
    ]


def test_hitl_tool_normalizes_null_args() -> None:
    message = Message(
        role=Role.ROLE_AGENT,
        message_id="m",
        extensions=[HITL_EXTENSION_URI],
        metadata={
            HITL_EXTENSION_URI: {
                "type": "tool_approval_request",
                "tools": [{"id": "confirmation-1", "call_id": "call-1", "name": "get_cluster", "args": None}],
            }
        },
    )
    request = get_tool_approval_request(message)

    assert request is not None
    assert request.tools[0].args == {}


def test_parse_tool_approval_request() -> None:
    message = Message(role=Role.ROLE_AGENT, message_id="m", task_id="t", context_id="c")
    attach_hitl_extension(
        message,
        ToolApprovalRequest(
            tools=[HitlTool(id="confirmation-1", call_id="call-1", name="delete_file")],
        ),
    )

    request = get_tool_approval_request(message)

    assert request is not None
    assert request.tools[0].id == "confirmation-1"


def test_parse_ask_user_request() -> None:
    message = Message(role=Role.ROLE_AGENT, message_id="m", task_id="t", context_id="c")
    attach_hitl_extension(
        message,
        AskUserRequest(id="question-1", questions=[{"question": "Which namespace?"}]),
    )

    request = get_ask_user_request(message)

    assert request is not None
    assert request.id == "question-1"


def test_status_text_names_the_tools() -> None:
    tools = [
        HitlTool(id="confirmation-1", call_id="call-1", name="delete_file"),
        HitlTool(id="confirmation-2", call_id="call-2", name="restart_pod"),
    ]

    assert hitl_status_text(tools) == "Approval is required for tool(s): delete_file, restart_pod"


def test_status_text_keeps_every_hint_and_every_name() -> None:
    tools = [
        HitlTool(id="confirmation-1", call_id="call-1", name="delete_file"),
        HitlTool(id="confirmation-2", call_id="call-2", name="restart_pod"),
    ]

    assert (
        hitl_status_text(tools, ["Deleting is permanent", "Restarting drops connections"])
        == "Deleting is permanent; Restarting drops connections (delete_file, restart_pod)"
    )


def test_status_text_for_ask_user_is_the_question() -> None:
    tools = [
        HitlTool(
            id="confirmation-1",
            call_id="call-1",
            name="ask_user",
            args={"questions": [{"question": "Which namespace?"}]},
        )
    ]

    assert hitl_status_text(tools, ["Which namespace?"]) == "Which namespace?"


def test_status_text_without_tools() -> None:
    assert hitl_status_text([]) == "Human input is required before the agent can continue."


@pytest.mark.parametrize(
    ("answers", "response_id", "error"),
    [
        ([{"answer": ["PostgreSQL"]}, {"answer": ["us-east-1"]}], "request", None),
        ([{"answer": ["PostgreSQL"]}, {"answer": ["us-east-1", "eu-west-1"]}], "request", None),
        ([{"answer": []}, {"answer": ["us-east-1"]}], "request", "question 1 has no answer"),
        ([{}, {"answer": ["us-east-1"]}], "request", "question 1 has no answer"),
        ([{"answer": ["PostgreSQL"]}, {"answer": []}], "request", "question 2 has no answer"),
        (
            [{"answer": ["PostgreSQL", "MySQL"]}, {"answer": ["us-east-1"]}],
            "request",
            "question 1 takes one answer, not 2",
        ),
        ([{"answer": ["PostgreSQL"]}], "request", "must answer every question"),
        (
            [{"answer": ["PostgreSQL"]}, {"answer": ["us-east-1"]}, {"answer": ["extra"]}],
            "request",
            "must answer every question",
        ),
        ([{"answer": ["PostgreSQL"]}, {"answer": ["us-east-1"]}], "other", "invalid correlation"),
    ],
)
def test_require_ask_user_response_selection_rules(
    answers: list[dict[str, list[str]]],
    response_id: str,
    error: str | None,
) -> None:
    request = AskUserRequest(
        id="request",
        questions=[
            {"question": "Which database?", "choices": ["PostgreSQL", "MySQL"], "multiple": False},
            {"question": "Which regions?", "choices": ["us-east-1", "eu-west-1"], "multiple": True},
        ],
    )
    response = AskUserResponse(id=response_id, answers=answers)
    if error is None:
        assert require_ask_user_response(request, response) is response
        return
    with pytest.raises(ValueError, match=error):
        require_ask_user_response(request, response)


def test_require_ask_user_response_rejects_missing_or_empty_answers() -> None:
    request = AskUserRequest(id="request", questions=[{"question": "Which database?"}])
    with pytest.raises(ValueError, match="invalid correlation"):
        require_ask_user_response(request, None)
    with pytest.raises(ValueError, match="contains no answers"):
        require_ask_user_response(request, AskUserResponse(id="request", answers=[]))
    with pytest.raises(ValueError, match="question 1 takes one answer, not 2"):
        require_ask_user_response(
            request,
            AskUserResponse(id="request", answers=[{"answer": ["PostgreSQL", "MySQL"]}]),
        )
