import asyncio
from unittest.mock import AsyncMock, MagicMock

import pytest
from google.adk.events import Event
from google.adk.sessions import Session
from google.genai import types
from kagent.runtime.v1 import memory_pb2

from kagent.adk._memory_service import KagentMemoryService
from kagent.adk._request_identity import request_user_id


@pytest.fixture
def client():
    value = MagicMock()
    value.call_options = AsyncMock(return_value={"metadata": (), "timeout": 30.0})
    value.memory_service = MagicMock()
    value.memory_service.AddSession = AsyncMock(return_value=memory_pb2.MemoryServiceAddSessionResponse(id="memory-1"))
    value.memory_service.AddSessionBatch = AsyncMock(
        return_value=memory_pb2.MemoryServiceAddSessionBatchResponse(count=2)
    )
    value.memory_service.Search = AsyncMock(
        return_value=memory_pb2.MemoryServiceSearchResponse(
            memories=[memory_pb2.MemorySearchResult(id="memory-2", content="remember this", score=0.9)]
        )
    )
    return value


@pytest.fixture
def service(client):
    value = KagentMemoryService(controller_client=client, ttl_days=7)
    value._embedding_client = MagicMock()
    return value


@pytest.mark.asyncio
async def test_add_memory_uses_generated_rpc_with_metadata_and_ttl(service, client):
    service._embedding_client.generate = AsyncMock(return_value=[0.25, 0.75])

    await service.add_memory(
        app_name="ignored",
        content="remember this",
        metadata={"session_id": "session-1", "source": "explicit_save"},
    )

    request = client.memory_service.AddSession.await_args.args[0]
    assert request.memory.content == "remember this"
    assert list(request.memory.vector) == [0.25, 0.75]
    assert request.memory.ttl_days == 7
    assert request.memory.metadata["session_id"] == "session-1"
    client.call_options.assert_awaited_once_with(include_user_id=False)


@pytest.mark.asyncio
async def test_search_memory_uses_defaults_and_maps_results(service, client):
    service._embedding_client.generate = AsyncMock(return_value=[0.5, 0.125])

    response = await service.search_memory(app_name="ignored", user_id="user-2", query="what matters?")

    request = client.memory_service.Search.await_args.args[0]
    assert list(request.vector) == [0.5, 0.125]
    assert request.limit == 5
    assert request.min_score == pytest.approx(0.3)
    assert len(response.memories) == 1
    assert response.memories[0].id == "memory-2"
    assert response.memories[0].content.parts[0].text == "remember this"
    client.call_options.assert_awaited_once_with(include_user_id=False)


@pytest.mark.asyncio
async def test_session_memory_batches_generated_inputs(service, client):
    service._summarize_session_content_async = AsyncMock(return_value=["fact one", "fact two"])
    service._embedding_client.generate = AsyncMock(return_value=[[0.1, 0.2], [0.3, 0.4]])
    session = Session(
        id="session-1",
        app_name="agent",
        user_id="user-3",
        events=[
            Event(
                author="user",
                invocation_id="invocation-1",
                content=types.Content(role="user", parts=[types.Part(text="hello")]),
            )
        ],
    )

    await service._add_session_to_memory_background(session)

    request = client.memory_service.AddSessionBatch.await_args.args[0]
    assert [item.content for item in request.items] == ["fact one", "fact two"]
    assert [list(item.vector) for item in request.items] == [
        pytest.approx([0.1, 0.2]),
        pytest.approx([0.3, 0.4]),
    ]
    assert all(item.ttl_days == 7 for item in request.items)
    client.call_options.assert_awaited_once_with(include_user_id=False)


async def test_memory_calls_do_not_forward_request_user_id(service, client):
    service._embedding_client.generate = AsyncMock(return_value=[0.5, 0.125])
    token = request_user_id.set("alice")
    try:
        await service.add_memory(app_name="app", content="remember")
        await service.search_memory(app_name="app", user_id="conversation", query="remember")
    finally:
        request_user_id.reset(token)
    assert all(call.kwargs == {"include_user_id": False} for call in client.call_options.await_args_list)


@pytest.mark.parametrize("operation", ["add", "search", "session", "background session"])
async def test_memory_operations_work_without_request_user_id(service, client, operation, monkeypatch):
    service._embedding_client.generate = AsyncMock(return_value=[0.1, 0.2])
    service._summarize_session_content_async = AsyncMock(return_value=["remember"])
    if operation in ("session", "background session"):
        service._embedding_client.generate = AsyncMock(return_value=[[0.1, 0.2]])
    session = Session(
        id="conversation",
        app_name="agent",
        user_id="conversation",
        events=[Event(author="user", content=types.Content(parts=[types.Part(text="remember")]))],
    )
    token = request_user_id.set("")
    try:
        if operation == "add":
            await service.add_memory(app_name="agent", content="remember")
        elif operation == "search":
            await service.search_memory(app_name="agent", user_id="conversation", query="remember")
        elif operation == "session":
            await service._add_session_to_memory_background(session)
        else:
            tasks = []
            create_task = asyncio.create_task

            def capture_task(coro):
                task = create_task(coro)
                tasks.append(task)
                return task

            monkeypatch.setattr("kagent.adk._memory_service.asyncio.create_task", capture_task)
            await service.add_session_to_memory(session)
            await asyncio.gather(*tasks)
    finally:
        request_user_id.reset(token)
    client.call_options.assert_awaited_once_with(include_user_id=False)
    if operation in ("session", "background session"):
        service._summarize_session_content_async.assert_awaited_once()
        client.memory_service.AddSessionBatch.assert_awaited_once()
    elif operation == "add":
        service._embedding_client.generate.assert_awaited_once()
        client.memory_service.AddSession.assert_awaited_once()
    else:
        service._embedding_client.generate.assert_awaited_once()
        client.memory_service.Search.assert_awaited_once()
