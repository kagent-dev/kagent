"""MCP image handling shared by the tool, model and A2A boundaries."""

import base64
import json
from contextvars import ContextVar
from dataclasses import dataclass
from typing import Any

from a2a.types import Part, Task
from google.adk.a2a.converters.part_converter import convert_genai_part_to_a2a_part
from google.adk.agents.callback_context import CallbackContext
from google.adk.models.llm_request import LlmRequest
from google.genai import types
from google.protobuf.json_format import MessageToDict
from kagent.core.a2a import TOOL_RESULT_IMAGES_KEY

# Encoded byte limits from go/adk/pkg/mcp/images.go keep a resent task below 16 MiB.
# Mirrors maxToolImageBytes, maxToolCallImageBytes, maxTaskImageBytes,
# toolImageOverheadBytes, maxToolCallImages and isRenderableImage.
_MAX_IMAGE_BYTES = 2 << 20
_MAX_CALL_BYTES = 4 << 20
_MAX_TASK_BYTES = 6 << 20
_IMAGE_OVERHEAD = 64
_MAX_CALL_IMAGES = 16
_IMAGE_TYPES = {"image/png", "image/jpeg", "image/gif", "image/webp"}


@dataclass
class ImageBudget:
    spent: int = 0

    @classmethod
    def from_task(cls, task: Task | None) -> "ImageBudget":
        budget = cls()
        if task is None:
            return budget
        for container in (task.status.message, *task.artifacts, *task.history):
            for part in container.parts:
                if part.HasField("data"):
                    budget.spent += _stored_image_cost(MessageToDict(part.data))
        return budget


def _stored_image_cost(data: Any) -> int:
    response = data.get("response") if isinstance(data, dict) else None
    images = response.get(TOOL_RESULT_IMAGES_KEY) if isinstance(response, dict) else None
    if not isinstance(images, list):
        return 0
    return sum(
        len(image["data"]) + _IMAGE_OVERHEAD
        for image in images
        if isinstance(image, dict) and isinstance(image.get("data"), str)
    )


# Parallel calls inherit the same budget object. Capture runs without awaiting.
image_budget: ContextVar[ImageBudget | None] = ContextVar("mcp_image_budget", default=None)


def capture_images(result: dict[str, Any]) -> dict[str, Any]:
    """ADK extracts returned GenAI parts into the persisted FunctionResponse.parts."""
    if not isinstance(result, dict) or not isinstance(result.get("content"), list):
        return result
    budget = image_budget.get() or ImageBudget()
    content = []
    count = spent = 0
    for block in result["content"]:
        if not isinstance(block, dict) or block.get("type") != "image":
            content.append(block)
            continue
        mime = block.get("mimeType", "")
        encoded = block.get("data", "")
        if not isinstance(encoded, str):
            encoded = ""
        size = len(encoded)
        cost = size + _IMAGE_OVERHEAD
        if (
            not result.get("isError")
            and isinstance(mime, str)
            and mime.lower() in _IMAGE_TYPES
            and 0 < size <= _MAX_IMAGE_BYTES
            and count < _MAX_CALL_IMAGES
            and spent + cost <= _MAX_CALL_BYTES
            and budget.spent + cost <= _MAX_TASK_BYTES
        ):
            try:
                raw = base64.b64decode(encoded, validate=True)
            except ValueError:
                raw = None
            if raw:
                content.append(types.Part.from_bytes(data=raw, mime_type=mime.lower()))
                count += 1
                spent += cost
                budget.spent += cost
                continue
        # Never send rejected image bytes as text.
        padding = 2 if encoded.endswith("==") else int(encoded.endswith("="))
        raw_size = max(0, size // 4 * 3 - padding)
        content.append({"type": "text", "text": f'[MCP image: mimeType="{mime}", size={raw_size} bytes]'})
    output = {**result, "content": content}
    if count:
        output[TOOL_RESULT_IMAGES_KEY] = f"{count} image(s) returned for display"
    return output


def _split_images(response: types.FunctionResponse) -> tuple[types.FunctionResponse, list[types.Blob]]:
    images = []
    remaining = []
    for part in response.parts or []:
        blob = part.inline_data
        if blob and blob.data and blob.mime_type in _IMAGE_TYPES:
            images.append(types.Blob(data=blob.data, mime_type=blob.mime_type))
        else:
            remaining.append(part)
    if not images:
        return response, []
    return response.model_copy(update={"parts": remaining or None}), images


def to_a2a_part(part: types.Part) -> Part | None:
    """Publish images once in the UI field, keeping the session event intact."""
    response = part.function_response
    if response and response.response and TOOL_RESULT_IMAGES_KEY in response.response:
        clean, images = _split_images(response)
        if images:
            payload = dict(response.response)
            payload[TOOL_RESULT_IMAGES_KEY] = [
                {"mimeType": blob.mime_type, "data": base64.b64encode(blob.data).decode("ascii")} for blob in images
            ]
            clean.response = payload
            part = part.model_copy(update={"function_response": clean})
    return convert_genai_part_to_a2a_part(part)


def add_tool_images(callback_context: CallbackContext, llm_request: LlmRequest) -> None:
    """Replay each batch's images immediately after all its parallel tool results."""
    contents = []
    for content in llm_request.contents:
        parts = list(content.parts or [])
        inputs = []
        for i, part in enumerate(parts):
            if not part.function_response:
                continue
            response, images = _split_images(part.function_response)
            if not images:
                continue
            parts[i] = part.model_copy(update={"function_response": response})
            label = f"Images from MCP tool {json.dumps(response.name)}"
            if response.id:
                label += f" (call {json.dumps(response.id)})"
            inputs.append(
                types.Content(
                    role="user",
                    parts=[types.Part(text=label + ":"), *(types.Part(inline_data=blob) for blob in images)],
                )
            )
        contents.append(content.model_copy(update={"parts": parts}) if inputs else content)
        contents.extend(inputs)
    llm_request.contents = contents
