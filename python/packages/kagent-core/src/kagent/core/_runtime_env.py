"""Transitional runtime settings passed as environment variables.

The controller passes these as environment variables rather than typed runtime
config fields, because runtime images built before they existed reject unknown
config fields, and a Harness can pin such an image. Mirrors the Go registry in
go/core/pkg/env/runtime.go.

TODO(remove-legacy): pass each setting as a typed field in the runtime proto
config instead, once the previous release's runtime images parse that config
without erroring on unknown fields. Images from v1.1.x ignore unknown fields, so
removable in release v1.2.x.
"""

import logging
import os
import re

logger = logging.getLogger(__name__)

# Mirror RuntimeIdleTimeout and RuntimeDrainTimeout in go/core/pkg/env/runtime.go.
IDLE_TIMEOUT_ENV = "KAGENT_IDLE_TIMEOUT"

_DURATION_UNITS = {"ns": 1e-9, "us": 1e-6, "µs": 1e-6, "ms": 1e-3, "s": 1.0, "m": 60.0, "h": 3600.0}
_DURATION_PART = re.compile(r"(\d+(?:\.\d*)?|\.\d+)(ns|us|µs|ms|s|m|h)")


def _parse_go_duration(value: str) -> float | None:
    """Return seconds for a Go duration string such as "300s" or "1m30s"."""
    if not value or _DURATION_PART.sub("", value):
        return None
    return sum(float(number) * _DURATION_UNITS[unit] for number, unit in _DURATION_PART.findall(value))


def idle_timeout_seconds() -> float | None:
    """Return the controller-provided idle timeout, or None when disabled."""
    value = os.environ.get(IDLE_TIMEOUT_ENV, "").strip()
    if not value:
        return None
    seconds = _parse_go_duration(value)
    if seconds is None:
        logger.warning("ignoring invalid %s=%r; idle reporting is disabled", IDLE_TIMEOUT_ENV, value)
        return None
    return seconds if seconds > 0 else None


DRAIN_TIMEOUT_ENV = "KAGENT_DRAIN_TIMEOUT"
# Mirrors DefaultRuntimeDrainTimeout in go/core/pkg/env/runtime.go, which must
# stay below Substrate's worker drain budget.
DEFAULT_DRAIN_TIMEOUT_SECONDS = 1200.0


def drain_timeout_seconds() -> float:
    """Return the controller-provided drain timeout, or its default when unset."""
    value = os.environ.get(DRAIN_TIMEOUT_ENV, "").strip()
    if not value:
        return DEFAULT_DRAIN_TIMEOUT_SECONDS
    seconds = _parse_go_duration(value)
    if seconds is None or seconds <= 0:
        logger.warning("ignoring invalid %s=%r; using %ss", DRAIN_TIMEOUT_ENV, value, DEFAULT_DRAIN_TIMEOUT_SECONDS)
        return DEFAULT_DRAIN_TIMEOUT_SECONDS
    return seconds
