import base64
from unittest.mock import AsyncMock, MagicMock

import pytest
from a2a.server.agent_execution.context import RequestContext
from a2a.server.context import ServerCallContext
from a2a.types import (
    Artifact,
    Message,
    Part,
    Role,
    SendMessageRequest,
    Task,
    TaskArtifactUpdateEvent,
    TaskState,
    TaskStatus,
)
from google.adk.models.anthropic_llm import part_to_message_block
from google.adk.models.base_llm import BaseLlm
from google.adk.models.llm_request import LlmRequest
from google.adk.models.llm_response import LlmResponse
from google.adk.runners import Runner
from google.adk.sessions import InMemorySessionService
from google.adk.tools.mcp_tool.mcp_session_manager import MCPSessionManager
from google.adk.tools.mcp_tool.mcp_tool import McpTool
from google.genai import types
from google.protobuf.json_format import MessageToDict, ParseDict
from google.protobuf.struct_pb2 import Value
from mcp import Client
from mcp.server import MCPServer
from mcp.types import CallToolResult, ImageContent

from kagent.adk import types as config
from kagent.adk._agent_executor import A2aAgentExecutor
from kagent.adk._local_session_service import LocalSessionService
from kagent.adk._mcp_apps import MCP_APP_RENDERED_NOTICE, MCPAppToolNames, make_mcp_app_model_result_callback
from kagent.adk._mcp_images import ImageBudget, add_tool_images, capture_images, image_budget, to_a2a_part
from kagent.adk._mcp_toolset import ConnectionSafeMcpTool
from kagent.adk.models._anthropic import KAgentAnthropicLlm
from kagent.adk.models._openai import _convert_content_to_openai_messages, _convert_content_to_responses_input


class ChartModel(BaseLlm):
    model: str = "charts"
    requests: list[list[types.Content]] = []

    async def generate_content_async(self, llm_request, stream=False):
        self.requests.append(llm_request.contents)
        parts = [types.Part(text="done")]
        if len(self.requests) == 1:
            parts = [
                types.Part.from_function_call(name="render_chart", args={"value": value}) for value in ["one", "two"]
            ]
        yield LlmResponse(content=types.Content(role="model", parts=parts))


@pytest.mark.parametrize("sqlite", [False, True], ids=["in-memory", "sqlite-reload"])
async def test_parallel_charts_reach_ui_and_later_turns(tmp_path, monkeypatch, sqlite):
    server = MCPServer("charts")

    @server.tool()
    def render_chart(value: str) -> CallToolResult:
        return CallToolResult(
            content=[ImageContent(data=base64.b64encode(b"\x89PNG" + value.encode()).decode(), mime_type="IMAGE/PNG")]
        )

    model = ChartModel()

    monkeypatch.setattr(config, "_create_llm_from_model_config", lambda _: model)
    memory = InMemorySessionService()

    async def send(tool, question):
        service = LocalSessionService(db_url=f"sqlite+aiosqlite:///{tmp_path}/session.db") if sqlite else memory
        agent = config.create_agent(
            config.AgentConfig(
                model=config.ModelConfig(model=model.model, gemini=config.Gemini()),
                description="chart",
                instruction="plot",
            ),
            "charts",
        )
        agent.tools.append(tool)
        runner = Runner(app_name="test", agent=agent, session_service=service)
        context = RequestContext(
            ServerCallContext(),
            SendMessageRequest(message=Message(message_id=question, role=Role.ROLE_USER, parts=[Part(text=question)])),
            task_id=question,
            context_id="charts",
        )
        queue = AsyncMock()
        try:
            await A2aAgentExecutor(runner=lambda: runner).execute(context, queue)
            events = [call.args[0] for call in queue.enqueue_event.await_args_list]
            assert events[-1].status.state == TaskState.TASK_STATE_COMPLETED, events[-1]
            assert image_budget.get() is None
            return [
                MessageToDict(part.data)
                for event in events
                if isinstance(event, TaskArtifactUpdateEvent)
                for part in event.artifact.parts
                if part.HasField("data")
            ]
        finally:
            if sqlite:
                await service.close()

    async with Client(server) as client:
        manager = MagicMock(spec=MCPSessionManager)
        manager.create_session = AsyncMock(return_value=client.session)
        inner = McpTool(mcp_tool=(await client.session.list_tools()).tools[0], mcp_session_manager=manager)
        tool = ConnectionSafeMcpTool(inner)
        results = await send(tool, "plot")
        await send(tool, "compare")

    responses = [result for result in results if "response" in result]
    assert len(responses) == 2, results
    assert all("parts" not in result for result in responses)
    expected = [b"\x89PNGone", b"\x89PNGtwo"]
    assert (
        sorted(base64.b64decode(item["data"]) for result in responses for item in result["response"]["images"])
        == expected
    )
    assert len(model.requests) == 3
    for contents in model.requests[1:]:
        assert sorted(p.inline_data.data for c in contents for p in c.parts if p.inline_data) == expected
    assert model.requests[2][-1].parts[0].text == "compare"


def image(data="cG5n", mime="image/png"):
    return {"type": "image", "mimeType": mime, "data": data}


@pytest.mark.parametrize(
    "block,error",
    [
        (image(), True),
        (image(""), False),
        (image("%%%"), False),
        (image(mime="image/svg+xml"), False),
        (image("YWFh" * ((2 << 20) // 4 + 1)), False),
    ],
    ids=["error", "empty", "invalid", "svg", "oversize"],
)
def test_rejected_images_leave_only_a_placeholder(block, error):
    result = capture_images({"isError": error, "content": [block]})
    assert "images" not in result
    assert result["content"][0]["type"] == "text"
    assert result["content"][0]["text"].startswith("[MCP image:")
    assert result["isError"] is error


def test_capture_caps_count_and_encoded_size_including_overhead():
    result = capture_images({"content": [image()] * 17})
    assert result["images"] == "16 image(s) returned for display"
    assert result["content"][-1]["type"] == "text"
    large = image("YWFh" * ((2 << 20) // 4))
    result = capture_images({"content": [large, large]})
    assert result["images"] == "1 image(s) returned for display"
    assert result["content"][-1]["type"] == "text"


def test_resumed_task_shares_remaining_bytes_across_calls():
    data = ParseDict({"response": {"images": [{"mimeType": "image/png", "data": "cG5n"}]}}, Value())
    part = Part(data=data)
    message = Message(parts=[part])
    task = Task(status=TaskStatus(message=message), artifacts=[Artifact(parts=[part])], history=[message])
    budget = ImageBudget.from_task(task)
    assert budget.spent == 3 * (64 + 4)
    budget.spent = (6 << 20) - 68
    token = image_budget.set(budget)
    try:
        assert "images" in capture_images({"content": [image()]})
        assert "images" not in capture_images({"content": [image()]})
    finally:
        image_budget.reset(token)
    assert "images" in capture_images({"content": [image()]})


def chart_response():
    return types.Part.from_function_response(
        name="render_chart",
        response={"images": "1 image(s) returned for display", "_meta": {"ui": {"resourceUri": "ui://chart"}}},
        parts=[types.FunctionResponsePart.from_bytes(data=b"png", mime_type="image/png")],
    )


def test_app_image_survives_compaction_for_openai():
    names = MCPAppToolNames()
    names.add("render_chart")
    req = LlmRequest(contents=[types.Content(role="user", parts=[chart_response()])])
    make_mcp_app_model_result_callback(names)(None, req)
    add_tool_images(None, req)
    result = req.contents[0].parts[0].function_response
    assert result.response["content"][0]["text"] == MCP_APP_RENDERED_NOTICE
    assert not result.parts
    url = "data:image/png;base64,cG5n"
    assert _convert_content_to_openai_messages(req.contents)[-1]["content"][-1]["image_url"]["url"] == url
    assert _convert_content_to_responses_input(req.contents)[-1]["content"][-1]["image_url"] == url


def test_anthropic_uses_native_tool_result_without_mutating_history(monkeypatch):
    model = KAgentAnthropicLlm(model="claude-sonnet-4-6")
    monkeypatch.setattr(config, "_create_llm_from_model_config", lambda _: model)
    agent = config.create_agent(
        config.AgentConfig(
            model=config.ModelConfig(model=model.model, anthropic=config.Anthropic()),
            description="chart",
            instruction="plot",
        ),
        "charts",
    )
    req = LlmRequest(contents=[types.Content(role="user", parts=[chart_response()])])
    for callback in agent.before_model_callback:
        callback(None, req)
    assert len(req.contents) == 1
    part = req.contents[0].parts[0]
    part.function_response.id = "call-1"
    converted = to_a2a_part(part)
    assert MessageToDict(converted.data)["response"]["images"] == [{"mimeType": "image/png", "data": "cG5n"}]
    block = part_to_message_block(part)
    assert block["type"] == "tool_result"
    assert block["tool_use_id"] == "call-1"
    assert block["content"][-1]["source"] == {"type": "base64", "media_type": "image/png", "data": "cG5n"}


def test_mixed_results_preserve_text_and_media_order():
    text = {"type": "text", "text": "caption"}
    result = capture_images(
        {"content": [image(mime="IMAGE/JPEG"), text, image("Z2lm", "image/gif"), image("d2VicA==", "image/webp")]}
    )
    first, caption, second, third = result["content"]
    assert caption == text
    assert result["images"] == "3 image(s) returned for display"
    assert [(p.inline_data.mime_type, p.inline_data.data) for p in (first, second, third)] == [
        ("image/jpeg", b"png"),
        ("image/gif", b"gif"),
        ("image/webp", b"webp"),
    ]
