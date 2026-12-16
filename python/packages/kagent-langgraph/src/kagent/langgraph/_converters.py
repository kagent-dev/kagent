"""LangGraph Agent Executor for A2A Protocol.

This module implements an agent executor that runs LangGraph workflows
within the A2A (Agent-to-Agent) protocol, converting graph events to A2A events.
"""

import hashlib
import json
import uuid
from typing import Any

from a2a.types import (
    Artifact,
    Message,
    Part,
    Role,
    TaskArtifactUpdateEvent,
)
from google.protobuf.json_format import ParseDict
from google.protobuf.struct_pb2 import Value
from kagent.core.a2a import (
    A2A_DATA_PART_METADATA_TYPE_FUNCTION_CALL,
    A2A_DATA_PART_METADATA_TYPE_FUNCTION_RESPONSE,
    A2A_PART_TYPE_METADATA_KEY,
)
from langchain_core.messages import (
    AIMessage,
    HumanMessage,
    ToolMessage,
)


def _message_text(message: AIMessage) -> str:
    """The message's text, also when its content is a list of content blocks.

    Models with ``output_version="v1"``, the OpenAI Responses API, Anthropic and
    Gemini (after a tool call) return ``[{"type": "reasoning", ...}, {"type": "text", ...}]``;
    only the text blocks are shown to the user.
    """
    if isinstance(message.content, str):
        return message.content
    text = message.text  # a str property in langchain-core 1.x (also callable), a method in 0.3
    return str(text) if isinstance(text, str) else str(text() or "")


async def _convert_langgraph_event_to_a2a(
    langgraph_event: dict[str, Any],
    task_id: str,
    context_id: str,
    sent_message_ids: set[str],
) -> list[TaskArtifactUpdateEvent]:
    """Convert a LangGraph event to A2A events.

    Deduplicates messages using sent_message_ids to avoid replaying history.
    """
    a2a_events: list[TaskArtifactUpdateEvent] = []

    # LangGraph events have node names as keys, with 'messages' as values
    # Example: {'agent': {'messages': [AIMessage(...)]}}
    for node_name, node_data in langgraph_event.items():
        if not isinstance(node_data, dict) or "messages" not in node_data:
            continue
        messages = node_data["messages"]
        if not isinstance(messages, list):
            continue

        for message in messages:
            # Deduplicate using content hash (message.id is often None). A tool
            # call has empty content and a tool result is often the same text as
            # an earlier one, so the hash must also cover which tool call it is.
            key_parts = [type(message).__name__, ":", str(message.content)]
            if hasattr(message, "tool_calls") and message.tool_calls:
                tool_calls = json.dumps(message.tool_calls, sort_keys=True, separators=(",", ":"), default=str)
                key_parts += [":tools:", tool_calls]
            if getattr(message, "tool_call_id", None):
                key_parts += [":tool_call_id:", str(message.tool_call_id)]
            msg_id = hashlib.md5("".join(key_parts).encode()).hexdigest()

            if msg_id in sent_message_ids:
                continue
            sent_message_ids.add(msg_id)

            if isinstance(message, AIMessage):
                # Handle AI messages (assistant responses)
                a2a_message = Message(message_id=str(uuid.uuid4()), role=Role.ROLE_AGENT, parts=[])
                text = _message_text(message)
                if text.strip():
                    a2a_message.parts.append(Part(text=text))

                # Handle tool calls in AI messages
                if hasattr(message, "tool_calls") and message.tool_calls:
                    for tool_call in message.tool_calls:
                        a2a_message.parts.append(
                            Part(
                                data=ParseDict(
                                    {
                                        "id": tool_call["id"],
                                        "name": tool_call["name"],
                                        "args": tool_call["args"],
                                    },
                                    Value(),
                                ),
                                metadata={
                                    A2A_PART_TYPE_METADATA_KEY: A2A_DATA_PART_METADATA_TYPE_FUNCTION_CALL,
                                },
                            )
                        )

                # Only send message if it has parts (content or tool calls)
                if not a2a_message.parts:
                    continue

                a2a_events.append(
                    TaskArtifactUpdateEvent(
                        task_id=task_id,
                        context_id=context_id,
                        last_chunk=True,
                        artifact=Artifact(artifact_id=str(uuid.uuid4()), parts=a2a_message.parts),
                    )
                )

            elif isinstance(message, ToolMessage):
                # Handle tool responses
                if message.content:
                    a2a_events.append(
                        TaskArtifactUpdateEvent(
                            task_id=task_id,
                            context_id=context_id,
                            last_chunk=True,
                            artifact=Artifact(
                                artifact_id=str(uuid.uuid4()),
                                parts=[
                                    Part(
                                        data=ParseDict(
                                            {
                                                "id": message.tool_call_id,
                                                "name": message.name,
                                                "response": message.content,
                                            },
                                            Value(),
                                        ),
                                        metadata={
                                            A2A_PART_TYPE_METADATA_KEY: A2A_DATA_PART_METADATA_TYPE_FUNCTION_RESPONSE,
                                        },
                                    )
                                ],
                            ),
                        )
                    )

            elif isinstance(message, HumanMessage):
                # Skip - user input is already known by caller
                pass
    return a2a_events
