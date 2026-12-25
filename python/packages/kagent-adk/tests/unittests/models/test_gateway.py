"""The model client the runtime builds for a catalog model.

Mirrors TestCatalogModelClient in go/adk/pkg/agent/gateway_model_test.go.
"""

import httpx
import pytest

from kagent.adk.models import _gateway
from kagent.adk.models._anthropic import KAgentAnthropicLlm
from kagent.adk.models._openai import OpenAI as OpenAINative
from kagent.adk.types import ModelConfig, OpenAI, _create_llm_from_model_config

# The controller's placeholder for a credential the egress gateway injects.
PLACEHOLDER_KEY = "kagent-credential-injected"

ONLY_MESSAGES = {"id": "claude-sonnet-4-6", "owned_by": "anthropic", "preferred_endpoints": ["/messages"]}


class Gateway:
    """Stands in for the egress gateway and records what the runtime asks it."""

    def __init__(self, answer):
        self.requests: list[httpx.Request] = []
        self._answer = answer
        self.transport = httpx.MockTransport(self._handle)

    def _handle(self, request: httpx.Request) -> httpx.Response:
        self.requests.append(request)
        return self._answer(request)


def answer(status: int, **kwargs):
    return lambda request: httpx.Response(status, **kwargs)


def raises(error: type[httpx.HTTPError]):
    def answer(request: httpx.Request) -> httpx.Response:
        raise error("no answer", request=request)

    return answer


def openai_model_at(base_url: str, model: str) -> ModelConfig:
    return ModelConfig(model=model, openai=OpenAI(base_url=base_url))


@pytest.fixture(autouse=True)
def sandbox(monkeypatch):
    """A sandbox as the controller sets it up for a catalog model, in a fresh process."""
    monkeypatch.setenv("OPENAI_API_KEY", PLACEHOLDER_KEY)
    monkeypatch.delenv("ANTHROPIC_API_KEY", raising=False)
    monkeypatch.setattr(_gateway, "_chosen_formats", {})


def test_gateway_model_taking_only_messages_gets_an_anthropic_client_at_the_gateway_origin():
    gateway = Gateway(answer(200, json=ONLY_MESSAGES | {"id": "anthropic/claude-sonnet-4-6"}))

    llm = _create_llm_from_model_config(
        openai_model_at("http://llm.internal/v1", "anthropic/claude-sonnet-4-6"), gateway_transport=gateway.transport
    )

    assert isinstance(llm, KAgentAnthropicLlm)
    assert llm.model == "anthropic/claude-sonnet-4-6"
    assert llm.base_url == "http://llm.internal"
    # The client the SDK builds, with no ANTHROPIC_API_KEY in the sandbox.
    assert str(llm._anthropic_client.base_url) == "http://llm.internal"
    assert llm._anthropic_client.api_key == PLACEHOLDER_KEY
    assert_asked_once(gateway, "http://llm.internal/v1/models/anthropic%2Fclaude-sonnet-4-6")


@pytest.mark.parametrize(
    "gateway_answer",
    [
        pytest.param(answer(200, json={"id": "gpt-5.5", "preferred_endpoints": ["/chat/completions"]}), id="only-chat"),
        pytest.param(
            answer(200, json={"id": "gpt-5.5", "preferred_endpoints": ["/messages", "/chat/completions"]}),
            id="chat-and-messages",
        ),
        pytest.param(
            answer(200, json={"id": "gpt-5.5", "preferred_endpoints": ["/responses", "/messages"]}),
            id="responses-and-messages",
        ),
        pytest.param(answer(200, json={"id": "gpt-5.5", "preferred_endpoints": []}), id="empty-list"),
        pytest.param(answer(200, json={"id": "gpt-5.5", "owned_by": "openai"}), id="no-field"),
        pytest.param(
            answer(404, json={"error": {"message": "The model does not exist"}, "preferred_endpoints": ["/messages"]}),
            id="model-not-found",
        ),
        pytest.param(answer(500, json={"preferred_endpoints": ["/messages"]}), id="server-error"),
        pytest.param(answer(200, text="<html>not a model</html>"), id="not-a-model"),
        pytest.param(raises(httpx.ConnectError), id="unreachable"),
        pytest.param(raises(httpx.ReadTimeout), id="timeout"),
    ],
)
def test_gateway_model_keeps_the_chat_completions_client_and_asks_the_gateway_once(gateway_answer):
    gateway = Gateway(gateway_answer)

    llm = _create_llm_from_model_config(
        openai_model_at("http://llm.internal/v1", "gpt-5.5"), gateway_transport=gateway.transport
    )

    assert_chat_completions_client(llm, "http://llm.internal/v1", "gpt-5.5")
    assert_asked_once(gateway, "http://llm.internal/v1/models/gpt-5.5")


def test_openai_model_at_another_base_url_keeps_its_client_without_asking_the_gateway():
    gateway = Gateway(answer(200, json=ONLY_MESSAGES))

    llm = _create_llm_from_model_config(
        openai_model_at("http://llm.example.com/v1", "claude-sonnet-4-6"), gateway_transport=gateway.transport
    )

    assert_chat_completions_client(llm, "http://llm.example.com/v1", "claude-sonnet-4-6")
    assert gateway.requests == []


def test_gateway_model_without_an_openai_key_keeps_its_client_without_asking_the_gateway(monkeypatch):
    monkeypatch.delenv("OPENAI_API_KEY")
    gateway = Gateway(answer(200, json=ONLY_MESSAGES))

    llm = _create_llm_from_model_config(
        openai_model_at("http://llm.internal/v1", "claude-sonnet-4-6"), gateway_transport=gateway.transport
    )

    assert_chat_completions_client(llm, "http://llm.internal/v1", "claude-sonnet-4-6")
    assert gateway.requests == []


@pytest.mark.parametrize(
    ("described", "client"),
    [
        pytest.param(ONLY_MESSAGES, KAgentAnthropicLlm, id="messages"),
        pytest.param({"id": "claude-sonnet-4-6"}, OpenAINative, id="no-preference"),
    ],
)
def test_gateway_that_described_the_model_is_not_asked_again(described, client):
    """This runtime builds its model client for every request."""
    gateway = Gateway(answer(200, json=described))
    model = openai_model_at("http://llm.internal/v1", "claude-sonnet-4-6")

    first = _create_llm_from_model_config(model, gateway_transport=gateway.transport)
    second = _create_llm_from_model_config(model, gateway_transport=gateway.transport)

    assert isinstance(first, client)
    assert isinstance(second, client)
    assert len(gateway.requests) == 1


@pytest.mark.parametrize(
    "failure",
    [
        pytest.param(raises(httpx.ReadTimeout), id="timeout"),
        pytest.param(answer(503), id="server-error"),
        pytest.param(answer(404), id="model-not-found"),
    ],
)
def test_gateway_that_failed_is_asked_again_for_the_next_request(failure):
    model = openai_model_at("http://llm.internal/v1", "claude-sonnet-4-6")

    first = _create_llm_from_model_config(model, gateway_transport=Gateway(failure).transport)
    second = _create_llm_from_model_config(model, gateway_transport=Gateway(answer(200, json=ONLY_MESSAGES)).transport)

    assert isinstance(first, OpenAINative)
    assert isinstance(second, KAgentAnthropicLlm)


def assert_chat_completions_client(llm, base_url: str, model: str) -> None:
    assert isinstance(llm, OpenAINative)
    assert llm.base_url == base_url
    assert llm.model == model
    assert llm.api_format is None


def assert_asked_once(gateway: Gateway, url: str) -> None:
    assert len(gateway.requests) == 1
    request = gateway.requests[0]
    assert request.method == "GET"
    assert str(request.url) == url
    assert request.headers["Authorization"] == f"Bearer {PLACEHOLDER_KEY}"
