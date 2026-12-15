"""Native session state for an Actor that owns exactly one conversation."""

from __future__ import annotations

import asyncio
import sqlite3
from typing import TYPE_CHECKING

from google.adk.sessions import DatabaseSessionService, Session

if TYPE_CHECKING:
    from sqlalchemy.engine import URL

# Scoped to one Actor's private database; neither a public Session ID nor a caller.
_CONVERSATION_ID = "conversation"

_SQLITE_DIALECT = "sqlite"
_SQLITE_MEMORY_DATABASE = ":memory:"
_SQLITE_URI_PREFIX = "file:"
_SQLITE_WAL_JOURNAL_MODE = "wal"

# TODO(remove-legacy): the legacy request header scrub (these statements,
# _scrub_legacy_headers, _sqlite_database_path and the prepare_tables override);
# removable in release v1.2.x, once no snapshot written by a runtime that stored
# request headers can still be restored.
#
# Older runtimes stored every request header, credentials included, under the
# "headers" session state key: once in the session row and once in each turn's
# event. The session row keeps that key until the scrub has fully finished, so
# its presence is what marks a database as still needing the scrub.
_LEGACY_HEADERS_PRESENT = """
SELECT EXISTS (SELECT 1 FROM sessions WHERE json_type(state, '$.headers') IS NOT NULL)
"""
_LEGACY_EVENT_HEADERS_REMOVE = """
UPDATE events SET event_data = json_remove(event_data, '$.actions.state_delta.headers')
WHERE json_type(event_data, '$.actions.state_delta.headers') IS NOT NULL
"""
_LEGACY_SESSION_HEADERS_BLANK = """
UPDATE sessions SET state = json_set(state, '$.headers', json('{}'))
WHERE json_type(state, '$.headers') IS NOT NULL
"""
_LEGACY_SESSION_HEADERS_REMOVE = """
UPDATE sessions SET state = json_remove(state, '$.headers')
WHERE json_type(state, '$.headers') IS NOT NULL
"""


def _sqlite_database_path(url: URL) -> str | None:
    """Return the file behind a SQLite URL, or None when there is no plain file to scrub."""
    if url.get_backend_name() != _SQLITE_DIALECT:
        return None
    database = url.database
    if not database or database == _SQLITE_MEMORY_DATABASE or database.startswith(_SQLITE_URI_PREFIX):
        return None
    return database


def _scrub_legacy_headers(database_path: str) -> None:
    """Remove request headers that older runtimes stored, and their bytes from the file.

    Removing the values from the rows is not enough: SQLite leaves the old bytes
    in free pages, and snapshots and forks copy the file itself. VACUUM rewrites
    the file without them.

    The session row's key is blanked first and removed only after VACUUM, so a
    scrub interrupted at any point runs again on the next start. A rollback to
    an older runtime writes the key again, which also makes the scrub run again.
    """
    # Autocommit: VACUUM cannot run inside a transaction.
    connection = sqlite3.connect(database_path, isolation_level=None)
    try:
        if not connection.execute(_LEGACY_HEADERS_PRESENT).fetchone()[0]:
            return
        connection.execute("BEGIN IMMEDIATE")
        connection.execute(_LEGACY_EVENT_HEADERS_REMOVE)
        connection.execute(_LEGACY_SESSION_HEADERS_BLANK)
        connection.execute("COMMIT")
        connection.execute("VACUUM")
        if connection.execute("PRAGMA journal_mode").fetchone()[0] == _SQLITE_WAL_JOURNAL_MODE:
            connection.execute("PRAGMA wal_checkpoint(TRUNCATE)").fetchall()
        connection.execute(_LEGACY_SESSION_HEADERS_REMOVE)
    finally:
        connection.close()


class LocalSessionService(DatabaseSessionService):
    """Store one Actor's native conversation in its private SQLite database.

    The ADK A2A executor selects state by app name, caller user ID, and context ID.
    A fork gets a new public context but copies this database; a shared Session
    can also have different callers. Fixed user/session keys keep both cases on
    the existing native history. Isolation comes from each Actor's private DB,
    so forks write independently even though they retain the same local keys.
    The configured app name is preserved.

    Shared in-process subagents use this same native conversation. Independent
    child conversations need their own store or distinct keys: this service
    cannot multiplex them. Remote A2A child context/task IDs remain separate.

    Returned sessions report the requested public context ID as their ID, so ADK
    records that ID wherever it reports the session, such as
    gen_ai.conversation.id on its spans. Storage keeps the private key, and
    user_id still returns it. Authorization and user memory must use the actual
    caller. These keys do not grant access.
    """

    def __init__(self, *args, **kwargs):
        super().__init__(*args, **kwargs)
        self._legacy_headers_scrubbed = False
        self._legacy_headers_scrub: asyncio.Task[None] | None = None

    async def prepare_tables(self) -> None:
        # ADK awaits this before every read and write, so the scrub finishes
        # before the first turn can read stored state.
        await super().prepare_tables()
        if self._legacy_headers_scrubbed:
            return
        if self._legacy_headers_scrub is None:
            self._legacy_headers_scrub = asyncio.create_task(self._scrub_legacy_headers_once())
        # Shielded: cancelling the waiting request cannot stop the scrub's worker
        # thread, and a second scrub started beside it would fight it for the
        # database lock. Later requests wait for the same scrub instead.
        await asyncio.shield(self._legacy_headers_scrub)

    async def _scrub_legacy_headers_once(self) -> None:
        try:
            database_path = _sqlite_database_path(self.db_engine.url)
            if database_path is not None:
                await asyncio.to_thread(_scrub_legacy_headers, database_path)
            self._legacy_headers_scrubbed = True
        finally:
            # A failed scrub is retried by the next request.
            self._legacy_headers_scrub = None

    async def create_session(self, *, app_name, user_id, state=None, session_id=None):
        if not session_id:
            raise ValueError("local session store needs the public context ID as the session ID")
        session = await super().create_session(
            app_name=app_name, user_id=_CONVERSATION_ID, session_id=_CONVERSATION_ID, state=state
        )
        session.id = session_id
        return session

    async def get_session(self, *, app_name, user_id, session_id, config=None):
        if not session_id:
            raise ValueError("local session store needs the public context ID as the session ID")
        session = await super().get_session(
            app_name=app_name, user_id=_CONVERSATION_ID, session_id=_CONVERSATION_ID, config=config
        )
        if session is not None:
            session.id = session_id
        return session

    async def append_event(self, session: Session, event):
        # The copy shares events and state with session, so only the revision fields need copying back.
        stored = session.model_copy(update={"id": _CONVERSATION_ID})
        try:
            return await super().append_event(stored, event)
        finally:
            session.last_update_time = stored.last_update_time
            session._storage_update_marker = stored._storage_update_marker

    async def list_sessions(self, *, app_name, user_id=None):
        return await super().list_sessions(app_name=app_name, user_id=_CONVERSATION_ID)

    async def delete_session(self, *, app_name, user_id, session_id):
        await super().delete_session(app_name=app_name, user_id=_CONVERSATION_ID, session_id=_CONVERSATION_ID)
