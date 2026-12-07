"""Native session state for an Actor that owns exactly one conversation."""

from google.adk.sessions import DatabaseSessionService, Session

# Scoped to one Actor's private database; neither a public Session ID nor a caller.
_CONVERSATION_ID = "conversation"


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
