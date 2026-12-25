"""Request format for a catalog model.

A catalog model is served by the egress gateway, which holds the provider's key
and converts between request formats, but not between every pair. The controller
always describes one as an OpenAI model at GATEWAY_MODEL_BASE_URL, and the runtime
asks the gateway which formats the model takes when it builds the model client.
The Go runtime applies the same rule in go/adk/pkg/agent/gateway_model.go.
"""

import logging
from typing import Literal, Optional, Sequence
from urllib.parse import quote

import httpx
from kagent.core._gateway import (
    GATEWAY_ENDPOINT_CHAT_COMPLETIONS,
    GATEWAY_ENDPOINT_MESSAGES,
    GATEWAY_ENDPOINT_RESPONSES,
    GATEWAY_MODEL_BASE_URL,
)

logger = logging.getLogger(__name__)

# Mirrors gatewayModelLookupTimeout in go/adk/pkg/agent/gateway_model.go.
GATEWAY_MODEL_LOOKUP_TIMEOUT_SECONDS = 5.0

GatewayRequestFormat = Literal["chat completions", "messages"]
CHAT_COMPLETIONS: GatewayRequestFormat = "chat completions"
MESSAGES: GatewayRequestFormat = "messages"

# The characters Go's url.PathEscape leaves as they are, so both runtimes ask for the same URL.
_PATH_SEGMENT_SAFE = "$&+,:;=@"

# This runtime builds its agent, and so its model client, for every request. The
# format is kept for the life of the process once the gateway has described the
# model. A failed question is not kept: the next request asks again. The Go runtime
# builds its client once, so it retries at that point instead.
_chosen_formats: dict[str, GatewayRequestFormat] = {}


def gateway_request_format_for(preferred_endpoints: Sequence[str]) -> GatewayRequestFormat:
    """Choose the request format for a catalog model from the endpoints the gateway prefers for it.

    Chat completions reaches every provider, so it is the choice unless the gateway
    offers the Messages format and neither OpenAI format. An empty list means the
    gateway does not know the provider.
    """
    if (
        GATEWAY_ENDPOINT_MESSAGES in preferred_endpoints
        and GATEWAY_ENDPOINT_CHAT_COMPLETIONS not in preferred_endpoints
        and GATEWAY_ENDPOINT_RESPONSES not in preferred_endpoints
    ):
        return MESSAGES
    return CHAT_COMPLETIONS


def gateway_preferred_endpoints(
    model: str, api_key: Optional[str], *, transport: Optional[httpx.BaseTransport] = None
) -> list[str]:
    """Ask the gateway which endpoints it prefers for one model.

    The key is the placeholder the model client sends: the gateway replaces it, so
    the question needs no real credential.
    """
    headers = {"Authorization": f"Bearer {api_key}"} if api_key else {}
    with httpx.Client(transport=transport, timeout=GATEWAY_MODEL_LOOKUP_TIMEOUT_SECONDS) as client:
        response = client.get(
            f"{GATEWAY_MODEL_BASE_URL}/models/{quote(model, safe=_PATH_SEGMENT_SAFE)}", headers=headers
        )
    if response.status_code != httpx.codes.OK:
        raise ValueError(f"gateway answered {response.status_code}")
    described = response.json()
    if not isinstance(described, dict):
        raise ValueError("gateway did not answer with a model")
    preferred_endpoints = described.get("preferred_endpoints") or []
    if not isinstance(preferred_endpoints, list) or not all(isinstance(e, str) for e in preferred_endpoints):
        raise ValueError("catalog model has malformed preferred_endpoints")
    return preferred_endpoints


def gateway_request_format(
    model: str,
    api_key: Optional[str],
    *,
    api_key_passthrough: bool = False,
    transport: Optional[httpx.BaseTransport] = None,
) -> GatewayRequestFormat:
    """Return the request format to speak to a catalog model, asking the gateway until it has answered once.

    No answer means chat completions for this request. The Anthropic client cannot be built without
    a key, so without one there is nothing to ask.
    """
    if not api_key and not api_key_passthrough:
        logger.info(
            "chose catalog model request format: model=%s format=%s reason=OPENAI_API_KEY is not set",
            model,
            CHAT_COMPLETIONS,
        )
        return CHAT_COMPLETIONS
    chosen = _chosen_formats.get(model)
    if chosen is None:
        chosen = _ask_gateway_request_format(model, api_key, transport)
        if chosen is None:
            return CHAT_COMPLETIONS
        _chosen_formats[model] = chosen
    return chosen


def _ask_gateway_request_format(
    model: str, api_key: Optional[str], transport: Optional[httpx.BaseTransport]
) -> Optional[GatewayRequestFormat]:
    """Return the format the gateway's answer calls for, or None when it did not describe the model."""
    try:
        preferred_endpoints = gateway_preferred_endpoints(model, api_key, transport=transport)
    except (httpx.HTTPError, ValueError) as error:
        logger.info(
            "chose catalog model request format: model=%s format=%s "
            "reason=the gateway did not say which request formats the model takes error=%s",
            model,
            CHAT_COMPLETIONS,
            error,
        )
        return None
    chosen = gateway_request_format_for(preferred_endpoints)
    if not preferred_endpoints:
        logger.info(
            "chose catalog model request format: model=%s format=%s "
            "reason=the gateway lists no preferred endpoints for the model",
            model,
            chosen,
        )
    else:
        logger.info(
            "chose catalog model request format: model=%s format=%s "
            "reason=the gateway's preferred endpoints for the model preferred_endpoints=%s",
            model,
            chosen,
            preferred_endpoints,
        )
    return chosen
