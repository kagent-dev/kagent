"""Tracing wiring for the OpenAI Agents SDK runtime."""

import agents.tracing.setup as agents_tracing_setup
import pytest
from a2a.server.agent_execution import RequestContext
from a2a.server.context import ServerCallContext
from a2a.server.events import EventQueue
from a2a.types import a2a_pb2 as a2a
from agents import Agent, Model
from agents.items import ModelResponse
from agents.tracing import get_trace_provider
from agents.tracing.processors import BackendSpanExporter
from agents.tracing.traces import NoOpTrace
from agents.usage import Usage
from kagent.core import KAgentConfig
from kagent.core.telemetry import _boot
from openai.types.responses import Response, ResponseCompletedEvent, ResponseOutputMessage, ResponseOutputText
from opentelemetry.instrumentation.genai.openai_agents import OpenAIAgentsInstrumentor
from opentelemetry.instrumentation.genai.openai_agents.processor import GenAITracingProcessor
from opentelemetry.sdk.trace import TracerProvider
from opentelemetry.sdk.trace.export import SimpleSpanProcessor
from opentelemetry.sdk.trace.export.in_memory_span_exporter import InMemorySpanExporter

from kagent.openai._a2a import KAgentApp, _openai_agents_instrument_options
from kagent.openai._agent_executor import OpenAIAgentExecutor


def _reset():
    instrumentor = OpenAIAgentsInstrumentor()
    if instrumentor.is_instrumented_by_opentelemetry:
        instrumentor.uninstrument()
    # Cleared so the next get_trace_provider() rebuilds the SDK default provider,
    # which is the state a fresh agent process starts in.
    agents_tracing_setup.GLOBAL_TRACE_PROVIDER = None


@pytest.fixture(autouse=True)
def reset_agents_tracing(monkeypatch):
    monkeypatch.delenv("OPENAI_AGENTS_DISABLE_TRACING", raising=False)
    monkeypatch.setattr(_boot, "_current", None)
    _reset()
    yield
    _reset()


def _instrument(keep_native=False):
    OpenAIAgentsInstrumentor().instrument(**_openai_agents_instrument_options(keep_native)["openai_agents"])


def _processors():
    return list(get_trace_provider()._multi_processor._processors)


def _exports_to_openai(processors):
    return any(isinstance(getattr(p, "_exporter", None), BackendSpanExporter) for p in processors)


def test_default_provider_exports_to_openai():
    """Guards the premise: the SDK ships the api.openai.com exporter by default."""
    assert _exports_to_openai(_processors())


def test_native_exporter_dropped_by_default():
    _instrument()

    processors = _processors()
    assert not _exports_to_openai(processors)
    assert [type(p) for p in processors] == [GenAITracingProcessor]


def test_repeat_configuration_keeps_opentelemetry_processor():
    _instrument()
    _instrument()

    processors = _processors()
    assert not _exports_to_openai(processors)
    assert [type(p) for p in processors] == [GenAITracingProcessor]


def test_spans_still_reach_opentelemetry():
    """Dropping the native exporter must not disable SDK tracing altogether."""
    _instrument()

    assert not isinstance(get_trace_provider().create_trace("test"), NoOpTrace)


def test_native_exporter_kept_when_opted_in():
    _instrument(keep_native=True)

    processors = _processors()
    assert _exports_to_openai(processors)
    assert any(isinstance(p, GenAITracingProcessor) for p in processors)


def test_build_rejects_invalid_telemetry(monkeypatch):
    """Invalid telemetry settings stop startup before the app serves requests."""
    from agents import Agent
    from kagent.core import KAgentConfig

    from kagent.openai import _a2a

    monkeypatch.setenv("OTEL_TRACES_EXPORTER", "otlp")

    def boom(*args, **kwargs):
        raise RuntimeError("no collector")

    monkeypatch.setattr(_boot, "_install_providers", boom)

    agent_card = {
        "name": "test",
        "description": "test agent",
        "version": "0.0.1",
        "supportedInterfaces": [{"url": "http://localhost:8080", "protocolBinding": "JSONRPC"}],
        "capabilities": {"streaming": True},
        "defaultInputModes": ["text/plain"],
        "defaultOutputModes": ["text/plain"],
        "skills": [],
    }
    app = _a2a.KAgentApp(
        agent=Agent(name="test"),
        agent_card=agent_card,
        config=KAgentConfig(
            api_url="http://localhost",
            gateway_url="http://localhost",
            name="test",
            namespace="test",
        ),
    )
    with pytest.raises(RuntimeError, match="no collector"):
        app.build()


def test_warns_when_sdk_tracing_disabled_by_env(monkeypatch, caplog):
    monkeypatch.setenv("OPENAI_AGENTS_DISABLE_TRACING", "1")

    with caplog.at_level("WARNING"):
        _openai_agents_instrument_options(keep_native=True)

    assert "OPENAI_AGENTS_DISABLE_TRACING" in caplog.text


class AnswerModel(Model):
    """Exercise the real runner and tracing processor without a model API."""

    output = [
        ResponseOutputMessage(
            id="msg_1",
            type="message",
            role="assistant",
            status="completed",
            content=[ResponseOutputText(type="output_text", text="done", annotations=[])],
        )
    ]

    async def get_response(self, *args, **kwargs):
        return ModelResponse(output=self.output, usage=Usage(), response_id="resp_1")

    async def stream_response(self, *args, **kwargs):
        yield ResponseCompletedEvent(
            type="response.completed",
            sequence_number=0,
            response=Response(
                id="resp_1",
                created_at=0,
                model="test",
                object="response",
                output=self.output,
                parallel_tool_calls=False,
                tool_choice="auto",
                tools=[],
            ),
        )


class Events(EventQueue):
    def __init__(self):
        self.events = []

    async def enqueue_event(self, event):
        self.events.append(event)


@pytest.mark.parametrize("streaming", [False, True], ids=["local-test", "streaming"])
@pytest.mark.parametrize("factory", [False, True], ids=["agent", "factory"])
async def test_runner_trace_uses_resolved_agent_name(streaming, factory):
    exporter = InMemorySpanExporter()
    provider = TracerProvider()
    provider.add_span_processor(SimpleSpanProcessor(exporter))
    OpenAIAgentsInstrumentor().instrument(tracer_provider=provider, disable_openai_trace_export=True)
    agent = Agent(name="researcher", model=AnswerModel())
    source = (lambda: agent) if factory else agent

    try:
        if streaming:
            events = Events()
            await OpenAIAgentExecutor(agent=source).execute(
                context=RequestContext(
                    ServerCallContext(),
                    request=a2a.SendMessageRequest(
                        message=a2a.Message(message_id="m1", role=a2a.ROLE_USER, parts=[a2a.Part(text="go")])
                    ),
                    task_id="task-1",
                    context_id="context-1",
                ),
                event_queue=events,
            )
            assert events.events[-1].status.state == a2a.TASK_STATE_COMPLETED
            (artifact,) = [event for event in events.events if isinstance(event, a2a.TaskArtifactUpdateEvent)]
            assert artifact.artifact.parts[0].text == "done"
        else:
            app = KAgentApp(
                agent=source,
                agent_card={"name": "card-name"},
                config=KAgentConfig(
                    api_url="http://localhost",
                    gateway_url="http://localhost",
                    name="resource-name",
                    namespace="default",
                ),
            )
            await app.test("go")

        spans = exporter.get_finished_spans()
        (runner,) = [span for span in spans if span.parent is None]
        assert runner.name == "invoke_workflow researcher"
        (invocation,) = [span for span in spans if span.name == "invoke_agent researcher"]
        assert invocation.parent.span_id == runner.context.span_id
    finally:
        OpenAIAgentsInstrumentor().uninstrument()
        provider.shutdown()
