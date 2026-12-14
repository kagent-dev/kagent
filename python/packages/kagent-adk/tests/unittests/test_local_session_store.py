"""Tests for durable-dir session storage: AgentConfig.session_db_url selects the local
SQLite session store instead of the HTTP KAgentSessionService."""

from a2a.types import AgentCapabilities, AgentCard

import kagent.adk._a2a as _a2a
from kagent.adk import KAgentApp
from kagent.adk.types import AgentConfig, Gemini

APP_NAME = "test-app"


def make_kagent_app(agent_config: AgentConfig | None = None) -> KAgentApp:
    card = AgentCard(
        name=APP_NAME,
        description="test agent",
        url="http://localhost:8080",
        version="0.0.1",
        capabilities=AgentCapabilities(),
        default_input_modes=["text"],
        default_output_modes=["text"],
        skills=[],
    )
    # root_agent_factory is only invoked per-request by the executor, never during build.
    return KAgentApp(
        root_agent_factory=lambda: None,
        agent_card=card,
        kagent_url="http://kagent-controller:8083",
        app_name=APP_NAME,
        agent_config=agent_config,
    )


def config_with_session_db_url(url: str | None) -> AgentConfig:
    return AgentConfig(
        model=Gemini(type="gemini", model="gemini-2.5-flash"),
        description="d",
        instruction="i",
        session_db_url=url,
    )


def test_config_session_db_url_selects_local_store(monkeypatch):
    constructed = {}

    class FakeLocalSessionService:
        def __init__(self, db_url):
            constructed["db_url"] = db_url

    monkeypatch.setattr(_a2a, "LocalSessionService", FakeLocalSessionService)
    make_kagent_app(config_with_session_db_url("sqlite+aiosqlite:////data/sessions.db")).build()

    assert constructed == {"db_url": "sqlite+aiosqlite:////data/sessions.db"}


def test_no_url_selects_kagent_session_service(monkeypatch):
    def boom(*args, **kwargs):
        raise AssertionError("LocalSessionService must not be constructed without a session DB URL")

    monkeypatch.setattr(_a2a, "LocalSessionService", boom)
    make_kagent_app(config_with_session_db_url(None)).build()
    make_kagent_app(None).build()


_LEGACY_HEADERS_STATE_KEY = "headers"
_LEGACY_HEADER_EVENT_INVOCATION_ID = "header_update"
SESSION_ID = "session-1"
USER_ID = "alice"


def _database_files_contain(database, needle: bytes) -> bool:
    """Whether the database file or its journal files hold the bytes, in live rows or free pages."""
    return any(needle in path.read_bytes() for path in database.parent.glob(database.name + "*"))


async def test_request_headers_reach_the_turn_and_are_not_stored_in_the_local_store(tmp_path):
    from google.adk.events import Event, EventActions

    from kagent.adk._local_session_service import LocalSessionService
    from kagent.adk._request_headers import HEADERS_STATE_KEY

    database = tmp_path / "sessions.db"
    headers = {"authorization": "Bearer alice-secret-token", "x-user-id": USER_ID}

    service = LocalSessionService(db_url=f"sqlite+aiosqlite:///{database}")
    try:
        session = await service.create_session(app_name=APP_NAME, user_id=USER_ID, session_id=SESSION_ID)
        # The runner applies a request's state delta by appending an event like this one.
        await service.append_event(
            session,
            Event(author="user", actions=EventActions(state_delta={HEADERS_STATE_KEY: headers, "color": "teal"})),
        )
        assert session.state[HEADERS_STATE_KEY] == headers, "the turn reads the caller's headers"
    finally:
        await service.close()
    # Checked before another start, so this does not depend on the legacy scrub.
    assert not _database_files_contain(database, b"alice-secret-token")

    service = LocalSessionService(db_url=f"sqlite+aiosqlite:///{database}")
    try:
        session = await service.get_session(app_name=APP_NAME, user_id=USER_ID, session_id=SESSION_ID)
    finally:
        await service.close()
    assert HEADERS_STATE_KEY not in session.state, "a later turn does not read an earlier caller's headers"
    assert session.state["color"] == "teal"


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
            session = await service.get_session(app_name=APP_NAME, user_id=USER_ID, session_id=SESSION_ID)
            if session is None:
                session = await service.create_session(app_name=APP_NAME, user_id=USER_ID, session_id=SESSION_ID)
            for turn in range(count):
                headers = {"authorization": f"Bearer {token.decode()}-{turn}", "x-user-id": USER_ID}
                await service.append_event(
                    session,
                    Event(
                        invocation_id=_LEGACY_HEADER_EVENT_INVOCATION_ID,
                        author="system",
                        actions=EventActions(state_delta={_LEGACY_HEADERS_STATE_KEY: headers}),
                    ),
                )
                await service.append_event(
                    session,
                    Event(
                        author="user",
                        content=types.Content(role="user", parts=[types.Part(text=f"turn {turn}")]),
                        actions=EventActions(state_delta={"color": "teal"}),
                    ),
                )
        finally:
            await service.close()

    async def start_and_load():
        service = LocalSessionService(db_url=db_url)
        try:
            return await service.get_session(app_name=APP_NAME, user_id=USER_ID, session_id=SESSION_ID)
        finally:
            await service.close()

    def header_events(session):
        return [event for event in session.events if event.invocation_id == _LEGACY_HEADER_EVENT_INVOCATION_ID]

    # An upgraded runtime removes the stored headers before its first read, and
    # keeps every other event and state key.
    await write_turns_like_an_older_runtime(20)
    assert _database_files_contain(database, token)
    session = await start_and_load()
    assert not _database_files_contain(database, token)
    assert header_events(session) == []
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
    assert _database_files_contain(database, token), "removing the rows leaves their bytes in the file"
    session = await start_and_load()
    assert not _database_files_contain(database, token)
    assert _LEGACY_HEADERS_STATE_KEY not in session.state

    # A rollback to an older runtime stores headers again; the next upgrade scrubs again.
    await write_turns_like_an_older_runtime(3)
    assert _database_files_contain(database, token)
    session = await start_and_load()
    assert not _database_files_contain(database, token)
    assert header_events(session) == []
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

    async def load():
        return await service.get_session(app_name=APP_NAME, user_id=USER_ID, session_id=SESSION_ID)

    try:
        first = asyncio.create_task(load())
        await asyncio.to_thread(started.wait)
        first.cancel()
        with pytest.raises(asyncio.CancelledError):
            await first

        second = asyncio.create_task(load())
        await asyncio.sleep(0)
        assert not second.done(), "a later request waits for the scrub that is still running"
        release.set()
        await second
        await load()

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
