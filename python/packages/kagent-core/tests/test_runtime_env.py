"""The controller-provided idle timeout environment variable."""

import pytest

from kagent.core._runtime_env import (
    DEFAULT_DRAIN_TIMEOUT_SECONDS,
    DRAIN_TIMEOUT_ENV,
    IDLE_TIMEOUT_ENV,
    drain_timeout_seconds,
    idle_timeout_seconds,
)


@pytest.mark.parametrize(
    ("value", "want"),
    [
        (None, None),
        ("", None),
        ("0s", None),
        ("300s", 300.0),
        ("1.5s", 1.5),
        ("1m30s", 90.0),
        ("500ms", 0.5),
        ("2h", 7200.0),
    ],
)
def test_idle_timeout_reads_go_durations(value, want, monkeypatch):
    if value is None:
        monkeypatch.delenv(IDLE_TIMEOUT_ENV, raising=False)
    else:
        monkeypatch.setenv(IDLE_TIMEOUT_ENV, value)

    assert idle_timeout_seconds() == want


@pytest.mark.parametrize("value", ["soon", "30", "-5s", "5 s", "5x"])
def test_invalid_idle_timeout_disables_reporting(value, monkeypatch, caplog):
    monkeypatch.setenv(IDLE_TIMEOUT_ENV, value)

    assert idle_timeout_seconds() is None
    assert IDLE_TIMEOUT_ENV in caplog.text


@pytest.mark.parametrize(
    ("value", "want"),
    [
        (None, DEFAULT_DRAIN_TIMEOUT_SECONDS),
        ("", DEFAULT_DRAIN_TIMEOUT_SECONDS),
        ("1200s", 1200.0),
        ("1.5s", 1.5),
        ("25m", 1500.0),
    ],
)
def test_drain_timeout_reads_go_durations(value, want, monkeypatch):
    if value is None:
        monkeypatch.delenv(DRAIN_TIMEOUT_ENV, raising=False)
    else:
        monkeypatch.setenv(DRAIN_TIMEOUT_ENV, value)

    assert drain_timeout_seconds() == want


@pytest.mark.parametrize("value", ["soon", "0s", "-5s", "5x"])
def test_invalid_drain_timeout_uses_the_default(value, monkeypatch, caplog):
    monkeypatch.setenv(DRAIN_TIMEOUT_ENV, value)

    assert drain_timeout_seconds() == DEFAULT_DRAIN_TIMEOUT_SECONDS
    assert DRAIN_TIMEOUT_ENV in caplog.text
