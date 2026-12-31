"""AWS Bedrock model implementation using the Bedrock Converse API.

Uses boto3's Converse API which provides a consistent interface across all
Bedrock-supported models (Anthropic, Meta, Mistral, Amazon, Cohere, etc.).
Authenticates via the standard AWS credential chain (env vars, IAM role, etc.).
"""

from __future__ import annotations

import asyncio
import json
import logging
import os
import re
from functools import cached_property
from typing import TYPE_CHECKING, Any, AsyncGenerator, Optional

import boto3
from botocore.config import Config as BotocoreConfig
from google.adk.models import BaseLlm
from google.adk.models.llm_response import LlmResponse
from google.genai import types
from pydantic import Field

from ._ssl import KAgentTLSMixin
from ._utils import function_declaration_schema

if TYPE_CHECKING:
    from google.adk.models.llm_request import LlmRequest

logger = logging.getLogger(__name__)


_BEDROCK_TOOL_ID_VALID = re.compile(r"^[a-zA-Z0-9_.:-]+$")
_BEDROCK_TOOL_ID_INVALID = re.compile(r"[^a-zA-Z0-9_.:-]")

# Bedrock tool names allow only letters, digits, underscores, and hyphens.
# Dots, colons, spaces, and other chars (common in MCP server tool names) are invalid.
_BEDROCK_TOOL_NAME_VALID = re.compile(r"^[a-zA-Z0-9_-]+$")
_BEDROCK_TOOL_NAME_INVALID = re.compile(r"[^a-zA-Z0-9_-]")


def _sanitize_tool_name(name: str, name_map: dict[str, str], counter: list[int]) -> str:
    """Return a valid Bedrock tool name.

    Bedrock requires tool names to match [a-zA-Z0-9_-]+.
    Dots, colons, spaces, and other chars common in MCP server tool names are invalid.
    name_map caches original→sanitized for consistency across a single request.
    counter is a single-element list used as a mutable integer for unique fallback names.
    """
    if name and name in name_map:
        return name_map[name]
    sanitized = _BEDROCK_TOOL_NAME_INVALID.sub("_", name)
    if not sanitized or not _BEDROCK_TOOL_NAME_VALID.match(sanitized):
        counter[0] += 1
        sanitized = f"tool_fn_{counter[0]}"
    if name:
        name_map[name] = sanitized
    return sanitized


def _sanitize_tool_id(tool_id: str, id_map: dict[str, str], counter: list[int]) -> str:
    """Return a valid Bedrock toolUseId.

    Bedrock requires toolUseId to match [a-zA-Z0-9_.:-]+ and be non-empty.
    id_map caches original→sanitized so FunctionCall and FunctionResponse
    with the same original ID get the same sanitized ID.
    counter is a single-element list used as a mutable integer.

    Empty or fully-invalid IDs are never cached: each gets a unique synthetic
    ID to avoid duplicate toolUseId errors when multiple calls have no ID.

    See https://github.com/kagent-dev/kagent/issues/1473
    """
    if tool_id and tool_id in id_map:
        return id_map[tool_id]
    sanitized = _BEDROCK_TOOL_ID_INVALID.sub("_", tool_id)
    if not _BEDROCK_TOOL_ID_VALID.match(sanitized):
        counter[0] += 1
        sanitized = f"tool_{counter[0]}"
        return sanitized
    id_map[tool_id] = sanitized
    return sanitized


def _get_bedrock_client(
    extra_headers: Optional[dict[str, str]] = None,
    tls_disable_verify: Optional[bool] = None,
    tls_ca_cert_path: Optional[str] = None,
    tls_disable_system_cas: Optional[bool] = None,
    read_timeout: Optional[float] = None,
    connect_timeout: Optional[float] = None,
):
    region = os.environ.get("AWS_DEFAULT_REGION") or os.environ.get("AWS_REGION") or "us-east-1"
    kwargs: dict[str, Any] = {"region_name": region}

    # botocore defaults to a 60s read timeout, which aborts long Bedrock
    # completions (large tool-augmented turns, extended reasoning) with a
    # ReadTimeoutError. Allow callers to raise it. Only build a Config when an
    # override is set so we keep botocore's defaults otherwise.
    timeout_config: dict[str, Any] = {}
    if read_timeout is not None:
        timeout_config["read_timeout"] = read_timeout
    if connect_timeout is not None:
        timeout_config["connect_timeout"] = connect_timeout
    if timeout_config:
        kwargs["config"] = BotocoreConfig(**timeout_config)

    if extra_headers:
        # boto3 doesn't support custom headers natively; log and ignore
        logger.warning("extra_headers are not supported for Bedrock models and will be ignored.")

    # TLS/SSL configuration via boto3 verify parameter
    if tls_disable_verify:
        kwargs["verify"] = False
    elif tls_ca_cert_path:
        kwargs["verify"] = tls_ca_cert_path

    if tls_disable_system_cas and tls_ca_cert_path:
        logger.warning(
            "disable_system_cas is not fully supported by boto3 for Bedrock; "
            "using custom CA bundle only. System CAs may still be trusted."
        )

    return boto3.client("bedrock-runtime", **kwargs)


def _convert_content_to_converse_messages(
    contents: list[types.Content],
    tool_name_map: Optional[dict[str, str]] = None,
) -> list[dict]:
    id_map: dict[str, str] = {}
    counter = [0]

    messages = []
    for content in contents:
        role = "assistant" if content.role in ("model", "assistant") else "user"
        blocks = []

        for part in content.parts or []:
            if part.text:
                blocks.append({"text": part.text})
            elif part.function_call:
                raw_name = part.function_call.name or ""
                sanitized_name = tool_name_map.get(raw_name, raw_name) if tool_name_map else raw_name
                blocks.append(
                    {
                        "toolUse": {
                            "toolUseId": _sanitize_tool_id(part.function_call.id or "", id_map, counter),
                            "name": sanitized_name,
                            "input": part.function_call.args or {},
                        }
                    }
                )
            elif part.function_response:
                content_block = _extract_tool_result_content(part.function_response.response)
                blocks.append(
                    {
                        "toolResult": {
                            "toolUseId": _sanitize_tool_id(part.function_response.id or "", id_map, counter),
                            "content": content_block,
                        }
                    }
                )
            elif part.inline_data and part.inline_data.data and part.inline_data.mime_type:
                media_type, _, fmt = part.inline_data.mime_type.partition("/")
                if media_type == "image":
                    blocks.append(
                        {
                            "image": {
                                "format": fmt,
                                "source": {"bytes": part.inline_data.data},
                            }
                        }
                    )

        if blocks:
            messages.append({"role": role, "content": blocks})

    return messages


_EMPTY_TOOL_RESULT_TEXT = "(empty tool result)"


def _serialize_tool_value(value: object) -> Optional[str]:
    """Serialize a structured or scalar tool value to a non-blank string, or None."""
    if value is None:
        return None
    if isinstance(value, str):
        return value if value.strip() else None
    try:
        serialized = json.dumps(value, default=str)
    except TypeError:
        serialized = str(value)
    return serialized if serialized.strip() else None


def _omitted_item_label(item: dict[str, Any]) -> str:
    """Short label for a non-text MCP content item (e.g. ``image (image/png)``)."""
    item_type = item.get("type")
    kind = item_type.strip() if isinstance(item_type, str) and item_type.strip() else "non-text"
    mime_type = item.get("mimeType")
    if not isinstance(mime_type, str) and kind == "resource" and isinstance(item.get("resource"), dict):
        mime_type = item["resource"].get("mimeType")
    if isinstance(mime_type, str) and mime_type.strip():
        return f"{kind} ({mime_type.strip()})"
    return kind


def _extract_content_list(items: list[Any] | tuple[Any, ...]) -> tuple[list[str], list[str]]:
    """Extract non-blank text pieces and omitted non-text labels from an MCP content list."""
    texts: list[str] = []
    omitted: list[str] = []

    for item in items:
        if isinstance(item, str):
            if item.strip():
                texts.append(item)
            continue
        if not isinstance(item, dict):
            continue

        text = item.get("text")
        if isinstance(text, str):
            if text.strip():
                texts.append(text)
            continue

        if item.get("type") == "resource":
            resource = item.get("resource")
            if isinstance(resource, dict) and isinstance(resource.get("text"), str):
                if resource["text"].strip():
                    texts.append(resource["text"])
                continue
            omitted.append(_omitted_item_label(item))
            continue

        if item.get("type") != "text":
            omitted.append(_omitted_item_label(item))

    return texts, omitted


def _format_omitted_note(omitted: list[str]) -> str:
    counts: dict[str, int] = {}
    for label in omitted:
        counts[label] = counts.get(label, 0) + 1
    summary = ", ".join(f"{count}x {label}" if count > 1 else label for label, count in counts.items())
    return f"[non-text tool result omitted: {summary}]"


def _extract_tool_result_content(response: object) -> list[dict]:
    """Convert a FunctionResponse payload to Bedrock Converse toolResult content blocks.

    Bedrock Converse rejects blank (empty or whitespace-only) text blocks with a
    ValidationException, and ADK replays session history on every turn. Always
    return at least one non-blank block.
    """
    if response is None:
        return [{"text": _EMPTY_TOOL_RESULT_TEXT}]
    if isinstance(response, str):
        return [{"text": response if response.strip() else _EMPTY_TOOL_RESULT_TEXT}]

    if isinstance(response, dict):
        omitted: list[str] = []

        if "content" in response:
            content = response["content"]
            if isinstance(content, str):
                if content.strip():
                    return [{"text": content}]
            elif isinstance(content, (list, tuple)):
                texts, omitted = _extract_content_list(content)
                if texts:
                    return [{"text": "\n".join(texts)}]
            elif content is not None:
                serialized = _serialize_tool_value(content)
                if serialized is not None:
                    return [{"text": serialized}]

        if "structuredContent" in response:
            serialized = _serialize_tool_value(response["structuredContent"])
            if serialized is not None:
                return [{"text": serialized}]

        if omitted:
            return [{"text": _format_omitted_note(omitted)}]

        if "result" in response:
            serialized = _serialize_tool_value(response["result"])
            if serialized is not None:
                return [{"text": serialized}]

        if any(key in response for key in ("content", "structuredContent", "result")):
            return [{"text": _EMPTY_TOOL_RESULT_TEXT}]

        serialized = _serialize_tool_value(response)
        return [{"text": serialized if serialized is not None else _EMPTY_TOOL_RESULT_TEXT}]

    text = str(response)
    return [{"text": text if text.strip() else _EMPTY_TOOL_RESULT_TEXT}]


# Fields not valid in JSON Schema draft 2020-12
_INVALID_SCHEMA_FIELDS = {"nullable", "propertyOrdering"}


def _normalize_schema(schema: dict) -> dict:
    """Recursively normalize a schema dict to be valid JSON Schema draft 2020-12.

    Assumes the dict was produced by model_dump(by_alias=True, mode='json'),
    so field names are already camelCase and enum values are already strings.
    """
    result = {}
    for key, value in schema.items():
        if key in _INVALID_SCHEMA_FIELDS:
            continue
        if key == "type" and isinstance(value, str):
            value = value.lower()
        elif isinstance(value, dict):
            value = _normalize_schema(value)
        elif isinstance(value, list):
            value = [_normalize_schema(v) if isinstance(v, dict) else v for v in value]
        result[key] = value
    return result


def _convert_tools_to_converse(
    tools: list[types.Tool],
    name_map: dict[str, str],
    counter: list[int],
) -> list[dict]:
    converse_tools = []
    for tool in tools:
        for func_decl in tool.function_declarations or []:
            schema = _normalize_schema(function_declaration_schema(func_decl))

            sanitized_name = _sanitize_tool_name(func_decl.name or "", name_map, counter)
            converse_tools.append(
                {
                    "toolSpec": {
                        "name": sanitized_name,
                        "description": func_decl.description or "",
                        "inputSchema": {"json": schema},
                    }
                }
            )
    return converse_tools


def _cache_point_block(cache_ttl: Optional[str] = None) -> dict:
    """Return a fresh Bedrock CachePoint marker block.

    A new dict is returned on each call so callers can safely append it to a
    request's ``system`` or ``toolConfig.tools`` array without aliasing a
    shared mutable object.

    ``cache_ttl`` selects the retention window. ``None`` or ``"5m"`` omits the
    ``ttl`` field, giving Bedrock's default 5-minute cache (broadest model
    support); ``"1h"`` opts into extended-TTL caching, which is supported on
    fewer models and billed at a higher cache-write rate.
    """
    block: dict[str, Any] = {"type": "default"}
    if cache_ttl == "1h":
        block["ttl"] = "1h"
    return {"cachePoint": block}


def _stop_reason_to_finish_reason(stop_reason: str) -> types.FinishReason:
    if stop_reason == "max_tokens":
        return types.FinishReason.MAX_TOKENS
    if stop_reason in ("content_filtered", "guardrail_intervened"):
        return types.FinishReason.SAFETY
    return types.FinishReason.STOP


class KAgentBedrockLlm(KAgentTLSMixin, BaseLlm):
    """Bedrock model via the Converse API.

    Supports all Bedrock-compatible models (Anthropic, Meta, Mistral, Amazon, etc.).
    Authenticates using the standard AWS credential chain.
    """

    extra_headers: Optional[dict[str, str]] = None
    additional_model_request_fields: Optional[dict[str, Any]] = None
    # When True, append a CachePoint block to the end of the Converse
    # request's `system` content array and the end of the `toolConfig.tools`
    # array. Bedrock caches the prefix up to and including those markers
    # across requests in the same region; cached portion is billed at a
    # reduced rate on hit. See AWS docs for supported models / minimums.
    prompt_caching: bool = False
    # When prompt_caching is on, cache_ttl selects the retention window:
    # "5m"/None (Bedrock's default 5-minute cache) or "1h" (extended-TTL,
    # narrower model support and higher cache-write cost). See _cache_point_block.
    cache_ttl: Optional[str] = None
    # Bedrock HTTP client timeouts in seconds. read_timeout overrides botocore's
    # ~60s default, which otherwise aborts long completions with a
    # ReadTimeoutError. None keeps botocore's defaults. Positive fractional seconds preserve protobuf duration precision.
    read_timeout: Optional[float] = Field(default=None, gt=0)
    connect_timeout: Optional[float] = Field(default=None, gt=0)

    model_config = {"arbitrary_types_allowed": True}

    @cached_property
    def _client(self):
        return _get_bedrock_client(
            extra_headers=self.extra_headers,
            tls_disable_verify=self.tls_disable_verify,
            tls_ca_cert_path=self.tls_ca_cert_path,
            tls_disable_system_cas=self.tls_disable_system_cas,
            read_timeout=self.read_timeout,
            connect_timeout=self.connect_timeout,
        )

    @classmethod
    def supported_models(cls) -> list[str]:
        return []

    async def generate_content_async(
        self, llm_request: LlmRequest, stream: bool = False
    ) -> AsyncGenerator[LlmResponse, None]:
        client = self._client
        model_id = llm_request.model or self.model

        # Build the tool name map first so that message history and tool specs
        # use the same sanitized names throughout the request.
        tool_name_map: dict[str, str] = {}
        tool_name_counter = [0]

        kwargs: dict[str, Any] = {"modelId": model_id}

        if llm_request.config and llm_request.config.system_instruction:
            si = llm_request.config.system_instruction
            if isinstance(si, str):
                kwargs["system"] = [{"text": si}]
            elif hasattr(si, "parts"):
                text = "\n".join(p.text for p in si.parts or [] if p.text)
                if text:
                    kwargs["system"] = [{"text": text}]
            # If prompt caching is on, mark the end of the system content as
            # a cache breakpoint. Bedrock caches everything up to and including
            # this point for ~5 minutes; subsequent requests with the same
            # prefix hit the cache. No-op if we didn't produce any system text.
            if self.prompt_caching and kwargs.get("system"):
                kwargs["system"].append(_cache_point_block(self.cache_ttl))

        if llm_request.config and llm_request.config.tools:
            genai_tools = [t for t in llm_request.config.tools if hasattr(t, "function_declarations")]
            if genai_tools:
                converse_tools = _convert_tools_to_converse(genai_tools, tool_name_map, tool_name_counter)
                if converse_tools:
                    # CachePoint at the END of the tool list: tool definitions
                    # are usually the biggest static chunk of an agent request
                    # and benefit most from caching.
                    if self.prompt_caching:
                        converse_tools.append(_cache_point_block(self.cache_ttl))
                    kwargs["toolConfig"] = {"tools": converse_tools}

        # Reverse map lets us restore original tool names from sanitized names in Bedrock responses.
        reverse_name_map: dict[str, str] = {v: k for k, v in tool_name_map.items()}

        messages = _convert_content_to_converse_messages(llm_request.contents or [], tool_name_map)
        kwargs["messages"] = messages

        inference_config: dict[str, Any] = {}
        if llm_request.config:
            if llm_request.config.temperature is not None:
                inference_config["temperature"] = llm_request.config.temperature
            if llm_request.config.max_output_tokens is not None:
                inference_config["maxTokens"] = llm_request.config.max_output_tokens
            if llm_request.config.top_p is not None:
                inference_config["topP"] = llm_request.config.top_p
            if llm_request.config.stop_sequences:
                inference_config["stopSequences"] = list(llm_request.config.stop_sequences)
        if inference_config:
            kwargs["inferenceConfig"] = inference_config

        if self.additional_model_request_fields:
            kwargs["additionalModelRequestFields"] = self.additional_model_request_fields

        try:
            if stream:
                q: asyncio.Queue = asyncio.Queue()
                loop = asyncio.get_running_loop()

                def _produce():
                    try:
                        resp = client.converse_stream(**kwargs)
                        for event in resp.get("stream", []):
                            loop.call_soon_threadsafe(q.put_nowait, event)
                    except Exception as exc:
                        loop.call_soon_threadsafe(q.put_nowait, exc)
                    finally:
                        loop.call_soon_threadsafe(q.put_nowait, None)

                loop.run_in_executor(None, _produce)

                aggregated_text = ""
                tool_uses: dict[str, dict] = {}  # toolUseId -> {name, input_json}
                current_tool_id: Optional[str] = None
                stop_reason = "end_turn"
                usage_metadata: Optional[types.GenerateContentResponseUsageMetadata] = None

                while (event := await q.get()) is not None:
                    if isinstance(event, Exception):
                        raise event
                    if "contentBlockStart" in event:
                        start = event["contentBlockStart"].get("start", {})
                        if "toolUse" in start:
                            current_tool_id = start["toolUse"]["toolUseId"]
                            sanitized = start["toolUse"]["name"]
                            tool_uses[current_tool_id] = {
                                "name": reverse_name_map.get(sanitized, sanitized),
                                "input_json": "",
                            }

                    elif "contentBlockDelta" in event:
                        delta = event["contentBlockDelta"].get("delta", {})
                        if "text" in delta:
                            aggregated_text += delta["text"]
                            yield LlmResponse(
                                content=types.Content(role="model", parts=[types.Part.from_text(text=delta["text"])]),
                                partial=True,
                                turn_complete=False,
                            )
                        elif "toolUse" in delta and current_tool_id:
                            tool_uses[current_tool_id]["input_json"] += delta["toolUse"].get("input", "")

                    elif "messageStop" in event:
                        stop_reason = event["messageStop"].get("stopReason", "end_turn")

                    elif "metadata" in event:
                        usage = event["metadata"].get("usage", {})
                        if usage:
                            usage_metadata = types.GenerateContentResponseUsageMetadata(
                                prompt_token_count=usage.get("inputTokens"),
                                candidates_token_count=usage.get("outputTokens"),
                                total_token_count=usage.get("totalTokens"),
                            )

                final_parts = []
                if aggregated_text:
                    final_parts.append(types.Part.from_text(text=aggregated_text))
                for tool_id, tool in tool_uses.items():
                    args = json.loads(tool["input_json"]) if tool["input_json"] else {}
                    part = types.Part.from_function_call(name=tool["name"], args=args)
                    if part.function_call:
                        part.function_call.id = tool_id
                    final_parts.append(part)

                yield LlmResponse(
                    content=types.Content(role="model", parts=final_parts),
                    partial=False,
                    turn_complete=True,
                    finish_reason=_stop_reason_to_finish_reason(stop_reason),
                    usage_metadata=usage_metadata,
                )

            else:
                response = await asyncio.to_thread(client.converse, **kwargs)
                output_message = response.get("output", {}).get("message", {})
                stop_reason = response.get("stopReason", "end_turn")

                parts = []
                for block in output_message.get("content", []):
                    if "text" in block:
                        parts.append(types.Part.from_text(text=block["text"]))
                    elif "toolUse" in block:
                        tool = block["toolUse"]
                        sanitized = tool["name"]
                        original_name = reverse_name_map.get(sanitized, sanitized)
                        part = types.Part.from_function_call(name=original_name, args=tool.get("input", {}))
                        if part.function_call:
                            part.function_call.id = tool["toolUseId"]
                        parts.append(part)

                usage = response.get("usage", {})
                usage_metadata = types.GenerateContentResponseUsageMetadata(
                    prompt_token_count=usage.get("inputTokens"),
                    candidates_token_count=usage.get("outputTokens"),
                    total_token_count=usage.get("totalTokens"),
                )

                yield LlmResponse(
                    content=types.Content(role="model", parts=parts),
                    finish_reason=_stop_reason_to_finish_reason(stop_reason),
                    usage_metadata=usage_metadata,
                )

        except Exception as e:
            yield LlmResponse(error_code="API_ERROR", error_message=str(e))
