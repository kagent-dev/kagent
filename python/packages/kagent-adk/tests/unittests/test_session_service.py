"""Tests for KAgentSessionService."""

import json
from unittest.mock import AsyncMock, MagicMock

import httpx
import pytest
from google.adk.events.event import Event, EventActions
from google.adk.sessions import Session
from google.adk.sessions.base_session_service import GetSessionConfig

from kagent.adk._request_headers import HEADERS_STATE_KEY
from kagent.adk._session_service import KAgentSessionService, split_temp_state_delta


@pytest.fixture
def make_event():
    """Factory fixture: make_event(author, state_delta) -> Event."""

    def _factory(author: str = "user", state_delta: dict | None = None) -> Event:
        if state_delta:
            return Event(author=author, invocation_id="inv1", actions=EventActions(state_delta=state_delta))
        return Event(author=author, invocation_id="inv1")

    return _factory


@pytest.fixture
def session_response():
    """Factory fixture: session_response(events, session_id, user_id) -> dict.

    Builds the JSON envelope that the KAgent API returns for GET /api/sessions/{id}.
    """

    def _factory(events: list[Event], session_id: str = "s1", user_id: str = "u1") -> dict:
        return {
            "data": {
                "session": {"id": session_id, "user_id": user_id},
                "events": [{"id": e.id, "data": e.model_dump_json()} for e in events],
            }
        }

    return _factory


@pytest.fixture
def mock_client():
    """Factory fixture: mock_client(response_json, status_code) -> MagicMock httpx.AsyncClient."""

    def _factory(response_json: dict | None, status_code: int = 200) -> MagicMock:
        mock_response = MagicMock(spec=httpx.Response)
        mock_response.status_code = status_code
        mock_response.json.return_value = response_json
        mock_response.raise_for_status = MagicMock()

        client = MagicMock(spec=httpx.AsyncClient)
        client.get = AsyncMock(return_value=mock_response)
        return client

    return _factory


@pytest.fixture
def service(mock_client):
    """Factory fixture: service(response_json, status_code) -> KAgentSessionService."""

    def _factory(response_json: dict | None, status_code: int = 200) -> KAgentSessionService:
        return KAgentSessionService(mock_client(response_json, status_code))

    return _factory


@pytest.mark.asyncio
async def test_create_session_passes_user_id_as_query_param():
    """create_session must include user_id as a query param on POST /api/sessions.

    Regression test for the SessionNotFoundError caused by a user_id mismatch:
    the controller's UnsecureAuthenticator resolves identity from the query param
    (or X-User-Id header), not the JSON body.  Without the query param the
    controller falls back to "admin@kagent.dev" for the session create, while
    every subsequent GET uses the A2A-derived user_id, guaranteeing a 404.
    Fixes: https://github.com/kagent-dev/kagent/issues/1882
    """
    mock_response = MagicMock(spec=httpx.Response)
    mock_response.status_code = 201
    mock_response.json.return_value = {"data": {"id": "sess-1", "user_id": "A2A_USER_ctx123"}}
    mock_response.raise_for_status = MagicMock()

    client = MagicMock(spec=httpx.AsyncClient)
    client.post = AsyncMock(return_value=mock_response)

    svc = KAgentSessionService(client)
    await svc.create_session(app_name="my-agent", user_id="A2A_USER_ctx123", session_id="ctx123")

    client.post.assert_called_once()
    call_kwargs = client.post.call_args.kwargs
    assert call_kwargs.get("params", {}).get("user_id") == "A2A_USER_ctx123", (
        f"Expected params['user_id']='A2A_USER_ctx123', got params={call_kwargs.get('params')!r}. "
        "Without this query param the controller's UnsecureAuthenticator falls back "
        "to 'admin@kagent.dev', causing a SessionNotFoundError on subsequent lookups."
    )


@pytest.mark.asyncio
async def test_get_session_returns_none_on_404(mock_client):
    """A 404 response returns None without raising."""
    svc = KAgentSessionService(mock_client(response_json=None, status_code=404))
    session = await svc.get_session(app_name="app", user_id="u1", session_id="missing")

    assert session is None


@pytest.mark.asyncio
async def test_get_session_returns_none_when_no_data(service):
    """An empty data envelope returns None."""
    session = await service({"data": None}).get_session(app_name="app", user_id="u1", session_id="s1")

    assert session is None


@pytest.mark.asyncio
async def test_get_session_passes_after_timestamp_to_api(mock_client, session_response):
    """Incremental session loads only request events newer than the configured timestamp."""
    client = mock_client(session_response([]))
    svc = KAgentSessionService(client)

    await svc.get_session(
        app_name="app",
        user_id="u1",
        session_id="s1",
        config=GetSessionConfig(after_timestamp=1785148200.0, num_recent_events=25),
    )

    client.get.assert_awaited_once_with(
        "/api/sessions/s1",
        params={
            "user_id": "u1",
            "order": "asc",
            "limit": -1,
            "after": "2026-07-27T10:30:00+00:00",
        },
    )


@pytest.mark.asyncio
async def test_get_session_passes_epoch_timestamp_to_api(mock_client, session_response):
    """Unix epoch zero is a valid timestamp filter, not an absent value."""
    client = mock_client(session_response([]))
    svc = KAgentSessionService(client)

    await svc.get_session(
        app_name="app",
        user_id="u1",
        session_id="s1",
        config=GetSessionConfig(after_timestamp=0.0),
    )

    client.get.assert_awaited_once_with(
        "/api/sessions/s1",
        params={
            "user_id": "u1",
            "order": "asc",
            "after": "1970-01-01T00:00:00+00:00",
            "limit": -1,
        },
    )


@pytest.mark.asyncio
async def test_get_session_with_zero_recent_events_returns_no_events(make_event, session_response, mock_client):
    """ADK defines a zero recent-event limit as returning session metadata without history.

    State still has to be complete: every event is replayed, only the events list is emptied.
    """
    client = mock_client(session_response([make_event("user", state_delta={"key": "value"})]))
    svc = KAgentSessionService(client)

    session = await svc.get_session(
        app_name="app",
        user_id="u1",
        session_id="s1",
        config=GetSessionConfig(num_recent_events=0),
    )

    assert session is not None
    assert session.events == []
    assert session.state.get("key") == "value", "state must survive even when no events are returned"
    client.get.assert_awaited_once_with(
        "/api/sessions/s1",
        params={"user_id": "u1", "order": "asc", "limit": -1},
    )


@pytest.mark.asyncio
async def test_get_session_returns_recent_events_in_chronological_order(make_event, session_response, mock_client):
    """The recent-events window keeps the oldest-first order the API already returns."""
    older_event = make_event("older")
    newer_event = make_event("newer")
    client = mock_client(session_response([older_event, newer_event]))
    svc = KAgentSessionService(client)

    session = await svc.get_session(
        app_name="app",
        user_id="u1",
        session_id="s1",
        config=GetSessionConfig(num_recent_events=2),
    )

    assert session is not None
    assert [event.id for event in session.events] == [older_event.id, newer_event.id]
    client.get.assert_awaited_once_with(
        "/api/sessions/s1",
        params={"user_id": "u1", "order": "asc", "limit": -1},
    )


@pytest.mark.asyncio
async def test_get_session_event_ids_preserved(make_event, session_response, service):
    """Event identity (id) is preserved after loading from the API."""
    events = [make_event("user"), make_event("assistant")]
    original_ids = [e.id for e in events]

    session = await service(session_response(events)).get_session(app_name="app", user_id="u1", session_id="s1")

    assert session is not None
    assert [e.id for e in session.events] == original_ids


@pytest.mark.asyncio
async def test_get_session_events_not_duplicated(make_event, session_response, service):
    """Each event from the API must appear exactly once in session.events.

    Regression test for the bug where Session(events=events) pre-populated
    session.events and super().append_event() then appended each event again.
    """
    events = [make_event("user"), make_event("assistant"), make_event("tool")]
    session = await service(session_response(events)).get_session(app_name="app", user_id="u1", session_id="s1")

    assert session is not None
    assert len(session.events) == len(events), (
        f"Expected {len(events)} events but got {len(session.events)}, possible event duplication in get_session"
    )


@pytest.mark.asyncio
async def test_get_session_single_event_not_duplicated(make_event, session_response, service):
    """Single-event case: still only one event in session.events."""
    events = [make_event("user")]
    session = await service(session_response(events)).get_session(app_name="app", user_id="u1", session_id="s1")

    assert session is not None
    assert len(session.events) == 1


@pytest.mark.asyncio
async def test_get_session_empty_events(session_response, service):
    """Zero events from the API yields an empty session.events list."""
    session = await service(session_response([])).get_session(app_name="app", user_id="u1", session_id="s1")

    assert session is not None
    assert len(session.events) == 0


@pytest.mark.asyncio
async def test_get_session_state_delta_applied_once(make_event, session_response, service):
    """State deltas from events must be applied exactly once to session.state.

    Regression test: when events were double-appended, _update_session_state()
    was called twice per event, so numeric or overwrite-based state deltas
    would be applied twice.
    """
    events = [make_event("assistant", state_delta={"counter": 7})]
    session = await service(session_response(events)).get_session(app_name="app", user_id="u1", session_id="s1")

    assert session is not None
    # State must reflect exactly one application of the delta.
    # (BaseSessionService._update_session_state does session.state.update({key: value}),
    # so for an idempotent string the bug was silent; here we use a distinct value
    # and just verify the key is present with the correct value.)
    assert session.state.get("counter") == 7, (
        f"Expected state['counter'] == 7, got {session.state.get('counter')}, "
        "state_delta may have been applied more than once"
    )


@pytest.mark.asyncio
async def test_get_session_state_kept_outside_recent_events_window(make_event, session_response):
    """A state delta from an event outside the num_recent_events window must
    still land in session.state, only session.events is trimmed to the window.

    This is what makes the test fail against the old code, which asked the
    server for only num_recent_events and so never saw the older state_delta.
    """
    all_events = [
        make_event("assistant", state_delta={"old_key": "old_value"}),
        make_event("user"),
        make_event("assistant"),
    ]

    def get_side_effect(url, params=None):
        assert params.get("limit") == -1, "get_session must always fetch full history to avoid losing state deltas"
        mock_response = MagicMock(spec=httpx.Response)
        mock_response.status_code = 200
        mock_response.json.return_value = session_response(all_events)
        mock_response.raise_for_status = MagicMock()
        return mock_response

    client = MagicMock(spec=httpx.AsyncClient)
    client.get = AsyncMock(side_effect=get_side_effect)

    session = await KAgentSessionService(client).get_session(
        app_name="app", user_id="u1", session_id="s1", config=GetSessionConfig(num_recent_events=2)
    )

    assert session is not None
    assert len(session.events) == 2
    assert session.state.get("old_key") == "old_value", (
        "state from the first event must still apply even though only the last 2 events are kept in session.events"
    )


@pytest.mark.asyncio
async def test_get_session_multiple_state_deltas_applied_once(make_event, session_response, service):
    """Multiple events each contributing a state key are each applied once."""
    events = [
        make_event("assistant", state_delta={"key_a": "value_a"}),
        make_event("tool", state_delta={"key_b": "value_b"}),
    ]
    session = await service(session_response(events)).get_session(app_name="app", user_id="u1", session_id="s1")

    assert session is not None
    assert session.state.get("key_a") == "value_a"
    assert session.state.get("key_b") == "value_b"


@pytest.mark.parametrize(
    ("state_delta", "want_temp", "want_stored"),
    [
        ({}, {}, {}),
        ({"key": "value"}, {}, {"key": "value"}),
        ({"temp:key": "value"}, {"temp:key": "value"}, {}),
        (
            {HEADERS_STATE_KEY: {"authorization": "Bearer t"}, "key": "value", "app:key": 1, "user:key": None},
            {HEADERS_STATE_KEY: {"authorization": "Bearer t"}},
            {"key": "value", "app:key": 1, "user:key": None},
        ),
        # Only a leading temp: prefix marks a turn-only key.
        ({"not_temp:key": "value"}, {}, {"not_temp:key": "value"}),
    ],
)
def test_split_temp_state_delta(state_delta, want_temp, want_stored):
    original = dict(state_delta)

    temp, stored = split_temp_state_delta(state_delta)

    assert temp == want_temp
    assert stored == want_stored
    assert state_delta == original, "the input delta must not be changed"


@pytest.mark.asyncio
async def test_append_event_keeps_temp_state_for_the_turn_and_never_posts_it(make_event):
    """temp: keys (request headers with credentials) must be readable for the
    rest of the turn but must not reach the controller, which stores the posted
    event as is and replays it into every later turn.
    """
    response = MagicMock(spec=httpx.Response)
    response.raise_for_status = MagicMock()
    client = MagicMock(spec=httpx.AsyncClient)
    client.post = AsyncMock(return_value=response)
    session = Session(id="s1", user_id="u1", app_name="app", state={})
    headers = {"authorization": "Bearer secret-token"}
    event = make_event("user", state_delta={HEADERS_STATE_KEY: headers, "kept": "value"})

    await KAgentSessionService(client).append_event(session, event)

    posted = client.post.call_args.kwargs["json"]["data"]
    assert "secret-token" not in posted
    assert json.loads(posted)["actions"]["state_delta"] == {"kept": "value"}
    assert session.state[HEADERS_STATE_KEY] == headers
    assert session.state["kept"] == "value"
    assert session.events[-1].actions.state_delta == {"kept": "value"}
