import json
from unittest.mock import AsyncMock

import pytest
from a2a.server.agent_execution.context import RequestContext
from a2a.server.context import ServerCallContext
from a2a.types import Message, Part, Role, SendMessageRequest, Task, TaskState
from google.adk.agents import Agent
from google.adk.apps import App, ResumabilityConfig
from google.adk.models.base_llm import BaseLlm
from google.adk.models.llm_request import LlmRequest
from google.adk.models.llm_response import LlmResponse
from google.adk.runners import Runner
from google.genai import types
from kagent.core.a2a import (
    HITL_EXTENSION_HEADER,
    HITL_EXTENSION_URI,
    AskUserResponse,
    attach_hitl_extension,
    get_ask_user_request,
)
from pydantic import Field

from kagent.adk._agent_executor import A2aAgentExecutor, A2aAgentExecutorConfig
from kagent.adk._local_session_service import LocalSessionService
from kagent.adk.models._ollama import _convert_content_to_ollama_messages
from kagent.adk.models._openai import _convert_content_to_openai_messages, _convert_content_to_responses_input
from kagent.adk.tools.ask_user_tool import AskUserTool


class RetryingModel(BaseLlm):
    model: str = "test-model"
    requests: list[LlmRequest] = Field(default_factory=list)

    async def generate_content_async(self, llm_request, stream=False):
        self.requests.append(llm_request.model_copy(deep=True))
        if len(self.requests) <= 2:
            call_id, question = (
                ("invalid", "Where?") if len(self.requests) == 1 else ("corrected", {"question": "Where?"})
            )
            part = types.Part(
                function_call=types.FunctionCall(id=call_id, name="ask_user", args={"questions": [question]})
            )
        else:
            part = types.Part(text="Finished")
        yield LlmResponse(content=types.Content(role="model", parts=[part]))


@pytest.mark.asyncio
@pytest.mark.parametrize("stream", [False, True])
async def test_model_can_correct_question_then_resume_with_answer(tmp_path, stream):
    model = RetryingModel()

    async def invoke(message, task=None):
        service = LocalSessionService(db_url=f"sqlite+aiosqlite:///{tmp_path}/session.db")
        try:
            agent = Agent(name="agent", model=model, tools=[AskUserTool()])
            app = App(name="test", root_agent=agent, resumability_config=ResumabilityConfig(is_resumable=True))
            runner = Runner(app=app, session_service=service)
            context = RequestContext(
                ServerCallContext(state={"headers": {HITL_EXTENSION_HEADER: HITL_EXTENSION_URI}}),
                SendMessageRequest(message=message),
                task_id="task",
                context_id="context",
                task=task,
            )
            queue = AsyncMock()
            await A2aAgentExecutor(runner=lambda: runner, config=A2aAgentExecutorConfig(stream=stream)).execute(
                context, queue
            )
            return queue.enqueue_event.await_args_list[-1].args[0].status
        finally:
            await service.close()

    paused = await invoke(Message(message_id="start", role=Role.ROLE_USER, parts=[Part(text="Help")]))
    assert paused.state == TaskState.TASK_STATE_INPUT_REQUIRED
    request = get_ask_user_request(paused.message)
    assert request is not None
    assert request.questions == [{"question": "Where?"}]
    contents = model.requests[1].contents
    error = "ask_user: question 1 must be an object"
    assert [m["content"] for m in _convert_content_to_openai_messages(contents) if m["role"] == "tool"] == [error]
    assert [
        i["output"] for i in _convert_content_to_responses_input(contents) if i.get("type") == "function_call_output"
    ] == [error]
    assert [m.content for m in _convert_content_to_ollama_messages(contents) if m.role == "tool"] == [error]

    response = Message(message_id="answer", role=Role.ROLE_USER, task_id="task", context_id="context")
    attach_hitl_extension(response, AskUserResponse(id=request.id, answers=[{"answer": ["staging"]}]))
    completed = await invoke(response, Task(id="task", context_id="context", status=paused))
    assert completed.state == TaskState.TASK_STATE_COMPLETED
    results = [
        part.function_response.response
        for content in model.requests[-1].contents
        for part in content.parts or []
        if part.function_response and part.function_response.id == "corrected"
    ]
    assert json.loads(results[-1]["result"]) == [{"question": "Where?", "answer": ["staging"]}]
