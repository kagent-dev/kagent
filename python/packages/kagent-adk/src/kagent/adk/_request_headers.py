"""Session state key that holds the inbound request headers for one turn.

This is a leaf module so that every reader and the writer can import the key
without an import cycle through ``types.py``.

The key is ``temp:`` scoped on purpose. Request headers carry credentials
(``Authorization``, API keys, ``x-user-id``), so they must stay in memory for
the current turn only and never reach stored session events.

agentsts-adk reads the same key as ``agentsts.adk.HEADERS_KEY``. It cannot
import kagent-adk, so a kagent-adk test keeps the two values equal.
"""

from google.adk.sessions import State

HEADERS_STATE_KEY = State.TEMP_PREFIX + "headers"
