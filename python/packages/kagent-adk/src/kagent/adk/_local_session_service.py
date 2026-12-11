"""Session storage in the SQLite file of a sandbox agent's durable directory."""

from __future__ import annotations

import asyncio
import sqlite3
from typing import TYPE_CHECKING

from google.adk.sessions import DatabaseSessionService

if TYPE_CHECKING:
    from sqlalchemy.engine import URL

_SQLITE_DIALECT = "sqlite"
_SQLITE_MEMORY_DATABASE = ":memory:"
_SQLITE_URI_PREFIX = "file:"
_SQLITE_WAL_JOURNAL_MODE = "wal"

# Older runtimes stored every request header, credentials included, under the
# "headers" session state key. Each turn appended an event with invocation_id
# "header_update" that carried the headers, and ADK merged them into the session
# row. The session row keeps that key until the scrub has fully finished, so its
# presence is what marks a database as still needing the scrub.
_LEGACY_HEADERS_PRESENT = """
SELECT EXISTS (SELECT 1 FROM sessions WHERE json_type(state, '$.headers') IS NOT NULL)
"""
_LEGACY_HEADER_EVENTS_DELETE = """
DELETE FROM events WHERE invocation_id = 'header_update'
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

    Removing the rows and values is not enough: SQLite leaves the old bytes in
    free pages, and the file outlives the actor in its durable directory. VACUUM
    rewrites the file without them.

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
        connection.execute(_LEGACY_HEADER_EVENTS_DELETE)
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
    """ADK's database session service, with request headers stored by older runtimes removed.

    Sessions in this store never pass through the controller, so the database
    migrations that remove stored request headers do not reach them. The scrub
    runs once per process, before the first read or write.
    """

    def __init__(self, *args, **kwargs):
        super().__init__(*args, **kwargs)
        self._legacy_headers_scrubbed = False
        self._legacy_headers_scrub: asyncio.Task[None] | None = None

    async def _prepare_tables(self) -> None:
        # ADK calls this before every database operation.
        await super()._prepare_tables()
        if self._legacy_headers_scrubbed:
            return
        # One shielded task: a cancelled request must not leave the scrub half
        # done, and a later request must wait for it instead of starting another.
        if self._legacy_headers_scrub is None:
            self._legacy_headers_scrub = asyncio.create_task(self._scrub_legacy_headers_once())
        await asyncio.shield(self._legacy_headers_scrub)

    async def _scrub_legacy_headers_once(self) -> None:
        try:
            database_path = _sqlite_database_path(self.db_engine.url)
            if database_path is not None:
                await asyncio.to_thread(_scrub_legacy_headers, database_path)
            self._legacy_headers_scrubbed = True
        finally:
            self._legacy_headers_scrub = None
