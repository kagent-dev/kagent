"""Session state key that carries the current request's headers.

The executor writes every inbound request header under this key so that tools
and plugins can forward them. Headers include credentials (Authorization,
x-user-id, API keys), so they must not outlive the request: the ``temp:``
prefix makes ADK keep the value in the in-memory session for the current
invocation only and drop it before the event is stored.

agentsts-adk reads the same key as ``agentsts.adk.HEADERS_KEY``. It cannot
import this package, so the two values are pinned equal by a unit test.
"""

from google.adk.sessions.state import State

HEADERS_STATE_KEY = State.TEMP_PREFIX + "headers"
