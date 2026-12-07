from unittest.mock import AsyncMock

import pytest
from a2a.server.agent_execution.context import RequestContext
from a2a.server.context import ServerCallContext
from a2a.types import Message, Part, Role, SendMessageRequest, Task, TaskState
from google.adk.agents import Agent
from google.adk.apps import App, ResumabilityConfig
from google.adk.apps.base_events_summarizer import BaseEventsSummarizer
from google.adk.apps.compaction import EventsCompactionConfig
from google.adk.events import Event, EventActions
from google.adk.events.event_actions import EventCompaction
from google.adk.models.base_llm import BaseLlm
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
from kagent.core.telemetry._conv import GEN_AI_CONVERSATION_ID
from kagent.core.telemetry._span_processor import KAGENT_ATTRIBUTES_KEY, KagentAttributesSpanProcessor
from opentelemetry import context as otel_context
from opentelemetry import trace
from opentelemetry.sdk.trace import TracerProvider
from opentelemetry.sdk.trace.export import SimpleSpanProcessor
from opentelemetry.sdk.trace.export.in_memory_span_exporter import InMemorySpanExporter

from kagent.adk._agent_executor import A2aAgentExecutor
from kagent.adk._local_session_service import LocalSessionService
from kagent.adk.tools.ask_user_tool import AskUserTool

CONTEXT_ID = "public-context"


@pytest.fixture(scope="module")
def exporter():
    exporter = InMemorySpanExporter()
    provider = TracerProvider()
    provider.add_span_processor(KagentAttributesSpanProcessor())
    provider.add_span_processor(SimpleSpanProcessor(exporter))
    trace.set_tracer_provider(provider)
    return exporter


class AskingModel(BaseLlm):
    model: str = "test-model"

    async def generate_content_async(self, llm_request, stream=False):
        last = llm_request.contents[-1].parts[0]
        if last.function_response is None:
            part = types.Part(
                function_call=types.FunctionCall(
                    id="ask", name="ask_user", args={"questions": [{"question": "Where?"}]}
                )
            )
        else:
            part = types.Part(text="Finished")
        yield LlmResponse(content=types.Content(role="model", parts=[part]))


class FixedSummarizer(BaseEventsSummarizer):
    async def maybe_summarize_events(self, *, events):
        summary = types.Content(role="model", parts=[types.Part(text="summary")])
        compaction = EventCompaction(
            start_timestamp=events[0].timestamp, end_timestamp=events[-1].timestamp, compacted_content=summary
        )
        return Event(author="user", actions=EventActions(compaction=compaction), invocation_id=Event.new_id())


async def test_every_span_reports_the_public_context_id_across_a_paused_turn(tmp_path, exporter):
    exporter.clear()

    async def invoke(message, task=None):
        service = LocalSessionService(db_url=f"sqlite+aiosqlite:///{tmp_path}/session.db")
        try:
            agent = Agent(name="agent", model=AskingModel(), tools=[AskUserTool()])
            app = App(
                name="test",
                root_agent=agent,
                resumability_config=ResumabilityConfig(is_resumable=True),
                events_compaction_config=EventsCompactionConfig(
                    compaction_interval=1, overlap_size=0, summarizer=FixedSummarizer()
                ),
            )
            runner = Runner(app=app, session_service=service)
            context = RequestContext(
                ServerCallContext(state={"headers": {HITL_EXTENSION_HEADER: HITL_EXTENSION_URI}}),
                SendMessageRequest(message=message),
                task_id="task",
                context_id=CONTEXT_ID,
                task=task,
            )
            queue = AsyncMock()
            token = otel_context.attach(
                otel_context.set_value(KAGENT_ATTRIBUTES_KEY, {GEN_AI_CONVERSATION_ID: CONTEXT_ID})
            )
            try:
                await A2aAgentExecutor(runner=lambda: runner).execute(context, queue)
            finally:
                otel_context.detach(token)
            return queue.enqueue_event.await_args_list[-1].args[0].status
        finally:
            await service.close()

    paused = await invoke(Message(message_id="start", role=Role.ROLE_USER, parts=[Part(text="Help")]))
    assert paused.state == TaskState.TASK_STATE_INPUT_REQUIRED
    request = get_ask_user_request(paused.message)
    response = Message(message_id="answer", role=Role.ROLE_USER, task_id="task", context_id=CONTEXT_ID)
    attach_hitl_extension(response, AskUserResponse(id=request.id, answers=[{"answer": ["staging"]}]))
    completed = await invoke(response, Task(id="task", context_id=CONTEXT_ID, status=paused))
    assert completed.state == TaskState.TASK_STATE_COMPLETED

    spans = exporter.get_finished_spans()
    reported = {
        (span.name, span.attributes.get(GEN_AI_CONVERSATION_ID))
        for span in spans
        if GEN_AI_CONVERSATION_ID in span.attributes
    }
    assert reported and all(value == CONTEXT_ID for _, value in reported), reported
    agent_spans = [span for span in spans if span.name == "invoke_agent agent"]
    assert len(agent_spans) == 2, "the paused and the resumed segment each invoke the agent"
    assert any(span.name.startswith("compact_events") for span in spans), (
        "compaction must run so its spans are checked too"
    )
