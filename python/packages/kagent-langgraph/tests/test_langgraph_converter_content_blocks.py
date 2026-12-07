"""Tests for converting LangGraph events to A2A artifacts."""

from langchain_core.messages import AIMessage

from kagent.langgraph._converters import _convert_langgraph_event_to_a2a


async def _texts(message: AIMessage) -> list[str]:
    events = await _convert_langgraph_event_to_a2a({"model": {"messages": [message]}}, "t", "c", set())
    return [p.text for e in events for p in e.artifact.parts if p.HasField("text")]


async def test_string_content_is_forwarded():
    assert await _texts(AIMessage(content="hello")) == ["hello"]


async def test_content_blocks_forward_only_their_text():
    # output_version="v1" / Responses API models: reasoning + text blocks.
    message = AIMessage(
        content=[
            {"type": "reasoning", "reasoning": "thinking..."},
            {"type": "text", "text": "Here you go."},
        ]
    )
    assert await _texts(message) == ["Here you go."]
