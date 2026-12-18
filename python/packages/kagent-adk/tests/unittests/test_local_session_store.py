"""Tests for durable-dir session storage: AgentConfig.session_db_url selects the local
DatabaseSessionService instead of controller-backed session storage."""

from a2a.types import AgentCard
from google.protobuf.json_format import ParseDict

import kagent.adk._a2a as _a2a
from kagent.adk import KAgentApp
from kagent.adk.types import AgentConfig, Config, Gemini, ModelConfig

APP_NAME = "test-app"


def make_kagent_app(agent_config: AgentConfig | None = None) -> KAgentApp:
    card = ParseDict(
        {
            "name": APP_NAME,
            "description": "test agent",
            "version": "0.0.1",
            "supportedInterfaces": [{"url": "http://localhost:8080", "protocolBinding": "JSONRPC"}],
            "capabilities": {},
            "defaultInputModes": ["text/plain"],
            "defaultOutputModes": ["text/plain"],
            "skills": [],
        },
        AgentCard(),
    )
    # root_agent_factory is only invoked per-request by the executor, never during build.
    return KAgentApp(
        root_agent_factory=lambda: None,
        agent_card=card,
        kagent_api_url="http://kagent-controller:8083",
        app_name=APP_NAME,
        config=Config(agent=agent_config),
    )


def config_with_session_db_url(url: str | None) -> AgentConfig:
    return AgentConfig(
        model=ModelConfig(model="gemini-2.5-flash", gemini=Gemini()),
        description="d",
        instruction="i",
        session_db_url=url,
    )


def test_config_session_db_url_selects_local_store(monkeypatch):
    constructed = {}

    class FakeDatabaseSessionService:
        def __init__(self, db_url):
            constructed["db_url"] = db_url

    monkeypatch.setattr(_a2a, "LocalSessionService", FakeDatabaseSessionService)
    make_kagent_app(config_with_session_db_url("sqlite+aiosqlite:////data/sessions.db")).build()

    assert constructed == {"db_url": "sqlite+aiosqlite:////data/sessions.db"}


def test_no_url_selects_kagent_session_service(monkeypatch):
    def boom(*args, **kwargs):
        raise AssertionError("DatabaseSessionService must not be constructed without a session DB URL")

    monkeypatch.setattr(_a2a, "LocalSessionService", boom)
    make_kagent_app(config_with_session_db_url(None)).build()
    make_kagent_app(None).build()


async def test_snapshot_fork_uses_native_history_with_new_public_context(tmp_path):
    import shutil
    from unittest.mock import AsyncMock, MagicMock

    from a2a.auth.user import User
    from a2a.server.agent_execution.context import RequestContext
    from a2a.server.context import ServerCallContext
    from a2a.types import Message, Part, Role, SendMessageRequest, TaskState
    from google.adk.agents import BaseAgent
    from google.adk.events import Event
    from google.adk.runners import Runner
    from google.genai import types

    from kagent.adk._agent_executor import A2aAgentExecutor
    from kagent.adk._local_session_service import LocalSessionService
    from kagent.adk._request_identity import public_context_id, request_user_id

    counts, ids = [], []

    class RememberingAgent(BaseAgent):
        async def _run_async_impl(self, ctx):
            counts.append(len(ctx.session.events))
            ids.append(ctx.session.id)
            yield Event(author=self.name, content=types.Content(role="model", parts=[types.Part(text="remembered")]))

    async def send(path, context_id, user_id):
        service = LocalSessionService(db_url=f"sqlite+aiosqlite:///{path}")
        runner = Runner(app_name=APP_NAME, agent=RememberingAgent(name="memory"), session_service=service)
        request = RequestContext(
            ServerCallContext(user=MagicMock(spec=User, user_name=user_id)),
            SendMessageRequest(
                message=Message(message_id=f"message-{len(counts)}", role=Role.ROLE_USER, parts=[Part(text="continue")])
            ),
            task_id=f"task-{len(counts)}",
            context_id=context_id,
        )
        queue = AsyncMock()
        executor = A2aAgentExecutor(runner=lambda: runner)
        try:
            await executor.execute(request, queue)
            events = [call.args[0] for call in queue.enqueue_event.await_args_list]
            assert events[-1].status.state == TaskState.TASK_STATE_COMPLETED
            assert all(event.context_id == context_id for event in events)
            assert public_context_id.get() == ""
            assert request_user_id.get() == ""
        finally:
            await service.close()

    source, fork = tmp_path / "source.db", tmp_path / "fork.db"
    await send(source, "source-context", "alice")
    shutil.copyfile(source, fork)
    await send(source, "source-context", "alice")
    await send(fork, "fork-context", "alice")
    await send(fork, "fork-context", "share-visitor")
    assert counts == [1, 3, 3, 5]
    assert ids == ["source-context", "source-context", "fork-context", "fork-context"]


async def test_local_session_reports_public_id_and_keeps_history(tmp_path):
    import shutil

    import pytest
    from google.adk.events import Event, EventActions
    from google.genai import types

    from kagent.adk._local_session_service import _CONVERSATION_ID, LocalSessionService

    def event(text, state=None):
        return Event(
            author="user",
            content=types.Content(role="user", parts=[types.Part(text=text)]),
            actions=EventActions(state_delta=state or {}),
        )

    source, fork = tmp_path / "source.db", tmp_path / "fork.db"
    service = LocalSessionService(db_url=f"sqlite+aiosqlite:///{source}")
    try:
        created = await service.create_session(app_name=APP_NAME, user_id="alice", session_id="context-1")
        assert created.id == "context-1"
        await service.append_event(created, event("my favorite color is teal", {"color": "teal"}))
        await service.append_event(created, event("noted"))
        assert len(created.events) == 2, "appends through the public session update it in place"
        assert created.state["color"] == "teal"

        with pytest.raises(ValueError):
            await service.create_session(app_name=APP_NAME, user_id="alice")
        with pytest.raises(ValueError):
            await service.get_session(app_name=APP_NAME, user_id="alice", session_id="")
    finally:
        await service.close()

    resumed = LocalSessionService(db_url=f"sqlite+aiosqlite:///{source}")
    try:
        session = await resumed.get_session(app_name=APP_NAME, user_id="alice", session_id="context-1")
        assert session.id == "context-1"
        assert session.user_id == _CONVERSATION_ID
        await resumed.append_event(session, event("and blue"))
        reloaded = await resumed.get_session(app_name=APP_NAME, user_id=session.user_id, session_id=session.id)
        assert reloaded.id == "context-1"
        assert len(reloaded.events) == 3
        assert reloaded.state["color"] == "teal"
    finally:
        await resumed.close()

    shutil.copyfile(source, fork)
    forked = LocalSessionService(db_url=f"sqlite+aiosqlite:///{fork}")
    try:
        session = await forked.get_session(app_name=APP_NAME, user_id="bob", session_id="fork-context")
        assert session.id == "fork-context"
        assert len(session.events) == 3
        await forked.append_event(session, event("fork only"))
    finally:
        await forked.close()

    source_service = LocalSessionService(db_url=f"sqlite+aiosqlite:///{source}")
    try:
        session = await source_service.get_session(app_name=APP_NAME, user_id="alice", session_id="context-1")
        assert len(session.events) == 3, "a fork writes only to its own database"
    finally:
        await source_service.close()


_LEGACY_HEADERS_STATE_KEY = "headers"


def _database_files_contain(database, needle: bytes) -> bool:
    """Whether the database file or its journal files hold the bytes, in live rows or free pages."""
    return any(needle in path.read_bytes() for path in database.parent.glob(database.name + "*"))


async def test_request_headers_reach_the_turn_and_are_not_stored(tmp_path):
    from unittest.mock import AsyncMock, MagicMock

    from a2a.auth.user import User
    from a2a.server.agent_execution.context import RequestContext
    from a2a.server.context import ServerCallContext
    from a2a.types import Message, Part, Role, SendMessageRequest, TaskState
    from google.adk.agents import BaseAgent
    from google.adk.events import Event, EventActions
    from google.adk.runners import Runner
    from google.genai import types

    from kagent.adk._agent_executor import A2aAgentExecutor
    from kagent.adk._local_session_service import LocalSessionService
    from kagent.adk._request_headers import HEADERS_STATE_KEY

    seen = []

    class HeaderReadingAgent(BaseAgent):
        """Stores several events in one turn and reads the headers around each."""

        async def _run_async_impl(self, ctx):
            for step in range(2):
                seen.append(dict(ctx.session.state.get(HEADERS_STATE_KEY, {})))
                yield Event(
                    author=self.name,
                    content=types.Content(role="model", parts=[types.Part(text=f"step {step}")]),
                    actions=EventActions(state_delta={f"step_{step}": step}),
                )
            seen.append(dict(ctx.session.state.get(HEADERS_STATE_KEY, {})))

    database = tmp_path / "sessions.db"

    async def send(user_id, headers):
        service = LocalSessionService(db_url=f"sqlite+aiosqlite:///{database}")
        runner = Runner(app_name=APP_NAME, agent=HeaderReadingAgent(name="reader"), session_service=service)
        request = RequestContext(
            ServerCallContext(user=MagicMock(spec=User, user_name=user_id), state={"headers": headers}),
            SendMessageRequest(
                message=Message(message_id=f"message-{len(seen)}", role=Role.ROLE_USER, parts=[Part(text="go")])
            ),
            task_id=f"task-{len(seen)}",
            context_id="context-1",
        )
        queue = AsyncMock()
        try:
            await A2aAgentExecutor(runner=lambda: runner).execute(request, queue)
            assert queue.enqueue_event.await_args_list[-1].args[0].status.state == TaskState.TASK_STATE_COMPLETED
        finally:
            await service.close()

    alice_headers = {"authorization": "Bearer alice-secret-token", "x-user-id": "alice"}
    await send("alice", alice_headers)
    assert seen == [alice_headers] * 3, "every step of the turn reads the caller's headers"
    # Checked before another start, so this does not depend on the legacy scrub.
    assert not _database_files_contain(database, b"alice-secret-token")

    await send("share-visitor", {})
    assert seen[3:] == [{}] * 3, "a later caller does not read an earlier caller's headers"


async def test_headers_stored_by_older_runtimes_are_scrubbed_from_the_database_file(tmp_path, monkeypatch):
    import sqlite3
    from types import SimpleNamespace

    import pytest
    from google.adk.events import Event, EventActions
    from google.genai import types

    from kagent.adk import _local_session_service as store
    from kagent.adk._local_session_service import LocalSessionService

    database = tmp_path / "sessions.db"
    db_url = f"sqlite+aiosqlite:///{database}"
    token = b"legacy-secret-token"

    async def write_turns_like_an_older_runtime(count):
        # Written through ADK itself, so an ADK storage layout change fails this test
        # instead of silently skipping the scrub. The scrub is disabled to model a
        # runtime that predates it.
        service = LocalSessionService(db_url=db_url)
        service._legacy_headers_scrubbed = True
        try:
            session = await service.get_session(app_name=APP_NAME, user_id="alice", session_id="context-1")
            if session is None:
                session = await service.create_session(app_name=APP_NAME, user_id="alice", session_id="context-1")
            for turn in range(count):
                headers = {"authorization": f"Bearer {token.decode()}-{turn}", "x-user-id": "alice"}
                await service.append_event(
                    session,
                    Event(
                        author="user",
                        content=types.Content(role="user", parts=[types.Part(text=f"turn {turn}")]),
                        actions=EventActions(state_delta={_LEGACY_HEADERS_STATE_KEY: headers, "color": "teal"}),
                    ),
                )
        finally:
            await service.close()

    async def start_and_load():
        service = LocalSessionService(db_url=db_url)
        try:
            return await service.get_session(app_name=APP_NAME, user_id="alice", session_id="context-1")
        finally:
            await service.close()

    # An upgraded runtime removes the stored headers before its first read.
    await write_turns_like_an_older_runtime(20)
    assert _database_files_contain(database, token)
    session = await start_and_load()
    assert not _database_files_contain(database, token)
    assert len(session.events) == 20
    assert _LEGACY_HEADERS_STATE_KEY not in session.state
    assert session.state["color"] == "teal"

    # A later start finds nothing to do and leaves the file as it is.
    scrubbed = database.read_bytes()
    await start_and_load()
    assert database.read_bytes() == scrubbed

    # A scrub interrupted before VACUUM finishes on the next start.
    await write_turns_like_an_older_runtime(5)

    class InterruptedAtVacuum:
        def __init__(self, connection):
            self._connection = connection

        def execute(self, statement):
            if statement == "VACUUM":
                raise sqlite3.OperationalError("interrupted")
            return self._connection.execute(statement)

        def close(self):
            self._connection.close()

    def interrupted_connect(*args, **kwargs):
        return InterruptedAtVacuum(sqlite3.connect(*args, **kwargs))

    with monkeypatch.context() as interrupted:
        interrupted.setattr(store, "sqlite3", SimpleNamespace(connect=interrupted_connect))
        with pytest.raises(sqlite3.OperationalError, match="interrupted"):
            await start_and_load()
    assert _database_files_contain(database, token), "removing the values from the rows leaves their bytes in the file"
    session = await start_and_load()
    assert not _database_files_contain(database, token)
    assert _LEGACY_HEADERS_STATE_KEY not in session.state

    # A rollback to an older runtime stores headers again; the next upgrade scrubs again.
    await write_turns_like_an_older_runtime(3)
    assert _database_files_contain(database, token)
    session = await start_and_load()
    assert not _database_files_contain(database, token)
    assert len(session.events) == 28


async def test_cancelled_request_does_not_start_a_second_legacy_header_scrub(tmp_path, monkeypatch):
    import asyncio
    import threading

    import pytest

    from kagent.adk import _local_session_service as store
    from kagent.adk._local_session_service import LocalSessionService

    started, release, scrubs = threading.Event(), threading.Event(), []

    def slow_scrub(database_path):
        scrubs.append(database_path)
        started.set()
        release.wait()

    monkeypatch.setattr(store, "_scrub_legacy_headers", slow_scrub)
    service = LocalSessionService(db_url=f"sqlite+aiosqlite:///{tmp_path / 'sessions.db'}")
    try:
        first = asyncio.create_task(service.prepare_tables())
        await asyncio.to_thread(started.wait)
        first.cancel()
        with pytest.raises(asyncio.CancelledError):
            await first

        second = asyncio.create_task(service.prepare_tables())
        await asyncio.sleep(0)
        assert not second.done(), "a later request waits for the scrub that is still running"
        release.set()
        await second
        await service.prepare_tables()

        assert len(scrubs) == 1
    finally:
        release.set()
        await service.close()


def test_legacy_header_scrub_is_limited_to_sqlite_files():
    from sqlalchemy.engine import make_url

    from kagent.adk._local_session_service import _sqlite_database_path

    assert _sqlite_database_path(make_url("sqlite+aiosqlite:////data/sessions.db")) == "/data/sessions.db"
    assert _sqlite_database_path(make_url("sqlite+aiosqlite:///:memory:")) is None
    assert _sqlite_database_path(make_url("sqlite+aiosqlite://")) is None
    assert _sqlite_database_path(make_url("sqlite+aiosqlite:///file:shared?mode=memory&uri=true")) is None
    assert _sqlite_database_path(make_url("postgresql+asyncpg://user@host/sessions")) is None
