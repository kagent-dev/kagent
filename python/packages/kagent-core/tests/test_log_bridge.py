import logging
import os
from contextlib import nullcontext
from datetime import datetime, timezone

import pytest
from opentelemetry import trace
from opentelemetry._logs import _internal as logs_internal
from opentelemetry._logs import set_logger_provider
from opentelemetry.instrumentation.utils import suppress_instrumentation
from opentelemetry.sdk._logs import LoggerProvider
from opentelemetry.sdk._logs.export import InMemoryLogRecordExporter, SimpleLogRecordProcessor
from opentelemetry.trace import NonRecordingSpan, SpanContext, TraceFlags
from opentelemetry.util._once import Once

from kagent.core import _logging
from kagent.core._logging import configure_logging
from kagent.core._runtime_config import OTLPConfig, RuntimeConfig, TelemetryConfig
from kagent.core.telemetry import _boot
from kagent.core.telemetry._conv import KagentRuntimeValues

LOGGED_AT = datetime(2026, 12, 11, 10, tzinfo=timezone.utc).timestamp()
TRACE_ID = 0x4BF92F3577B34DA6A3CE929D0E0E4736
SPAN_ID = 0x00F067AA0BA902B7
COLLECTOR = OTLPConfig(endpoint="http://collector:4317")

STDOUT_IN_SPAN = (
    '{"time": "2026-12-11T10:00:00+00:00", "level": "INFO", "logger": "kagent.test", "msg": "session started", '
    '"trace_id": "4bf92f3577b34da6a3ce929d0e0e4736", "span_id": "00f067aa0ba902b7", "trace_flags": "01"}\n'
)


def test_given_the_bridge_is_off_when_a_record_is_logged_in_a_span_assert_that_stdout_is_unchanged_and_nothing_is_exported(
    bridge,
):
    bridge.given_runtime(bridge_logs=False).when_logged(
        logging.INFO, "session started", in_span=True
    ).assert_that_stdout_is(STDOUT_IN_SPAN).assert_that_exported_count(0)


def test_given_the_bridge_is_on_when_a_record_is_logged_in_a_span_assert_that_stdout_is_unchanged(bridge):
    bridge.given_runtime().when_logged(logging.INFO, "session started", in_span=True).assert_that_stdout_is(
        STDOUT_IN_SPAN
    )


@pytest.mark.parametrize(
    ("level", "severity", "text"),
    [
        (logging.DEBUG, 5, "DEBUG"),
        (logging.INFO, 9, "INFO"),
        (logging.WARNING, 13, "WARN"),
        (logging.ERROR, 17, "ERROR"),
    ],
    ids=["DEBUG", "INFO", "WARN", "ERROR"],
)
def test_given_the_bridge_is_on_when_records_are_logged_in_a_span_assert_that_each_export_carries_severity_timestamp_trace_context_body_and_attributes(
    bridge, level, severity, text
):
    [exported] = (
        bridge.given_runtime(level="debug")
        .when_logged(level, "session started", in_span=True, extra={"session_id": "s-1"})
        .assert_that_exported_count(1)
    )
    record = exported.log_record
    assert (record.severity_number.value, record.severity_text) == (severity, text)
    assert record.timestamp == int(LOGGED_AT * 1e9)
    assert (record.trace_id, record.span_id, record.trace_flags) == (TRACE_ID, SPAN_ID, TraceFlags.SAMPLED)
    assert record.body == "session started"
    assert dict(record.attributes) == {"session_id": "s-1"}
    assert exported.instrumentation_scope.name == "kagent.test"


def test_given_the_bridge_is_on_at_warn_when_an_info_and_a_warn_record_are_logged_assert_that_only_the_warn_record_is_written_and_exported(
    bridge,
):
    bridge.given_runtime(level="warn").when_logged(logging.INFO, "hidden").when_logged(logging.WARNING, "visible")
    [exported] = bridge.assert_that_exported_count(1)
    assert exported.log_record.body == "visible"
    assert '"msg": "visible"' in bridge.stdout()
    assert "hidden" not in bridge.stdout()


def test_given_the_bridge_is_on_when_an_opentelemetry_logger_reports_an_export_failure_assert_that_it_is_written_to_stdout_but_not_exported(
    bridge,
):
    bridge.given_runtime().when_logged(
        logging.ERROR, "Exception while exporting logs.", logger="opentelemetry.sdk._shared_internal"
    ).assert_that_exported_count(0)
    assert '"msg": "Exception while exporting logs."' in bridge.stdout()


def test_given_the_bridge_is_on_when_a_library_logs_during_an_export_assert_that_it_is_written_to_stdout_but_not_exported(
    bridge,
):
    bridge.given_runtime(level="debug").when_logged(
        logging.DEBUG, "POST /v1/logs 200", logger="urllib3.connectionpool", during_export=True
    ).assert_that_exported_count(0)
    assert '"msg": "POST /v1/logs 200"' in bridge.stdout()


def test_given_bridge_logs_without_a_logs_exporter_when_a_record_is_logged_assert_that_nothing_is_exported(bridge):
    bridge.given_runtime(logs_exporter=False).when_logged(logging.ERROR, "session failed").assert_that_exported_count(0)


class BridgeFixture:
    def __init__(self, monkeypatch, capsys):
        self.capsys = capsys
        self.output = ""
        self.exporter = InMemoryLogRecordExporter()
        provider = LoggerProvider()
        provider.add_log_record_processor(SimpleLogRecordProcessor(self.exporter))
        monkeypatch.setattr(logs_internal, "_LOGGER_PROVIDER", None)
        monkeypatch.setattr(logs_internal, "_LOGGER_PROVIDER_SET_ONCE", Once())
        monkeypatch.setattr(_boot, "_current", None)
        monkeypatch.setattr(_boot, "_install_providers", lambda identity, config: set_logger_provider(provider))
        monkeypatch.setattr(_boot, "_instrument", lambda names, options: None)
        monkeypatch.setattr(_logging, "_logging_configured", False)
        self.monkeypatch = monkeypatch

    def given_runtime(self, level="info", bridge_logs=True, logs_exporter=True):
        self.monkeypatch.setattr(logging.root, "handlers", [])
        configure_logging(level)
        telemetry = TelemetryConfig(traces=COLLECTOR, bridge_logs=bridge_logs)
        if logs_exporter:
            telemetry.logs.CopyFrom(COLLECTOR)
        _boot.bootstrap(KagentRuntimeValues.ADK_PYTHON, config=RuntimeConfig(name="agent", telemetry=telemetry))
        self.capsys.readouterr()
        return self

    def when_logged(self, level, message, logger="kagent.test", in_span=False, during_export=False, extra=None):
        span = NonRecordingSpan(SpanContext(TRACE_ID, SPAN_ID, is_remote=False, trace_flags=TraceFlags.SAMPLED))
        with (
            trace.use_span(span) if in_span else nullcontext(),
            suppress_instrumentation() if during_export else nullcontext(),
        ):
            logging.getLogger(logger).log(level, message, extra=extra)
        return self

    def stdout(self):
        self.output += self.capsys.readouterr().err
        return self.output

    def assert_that_stdout_is(self, expected):
        assert self.stdout() == expected
        return self

    def assert_that_exported_count(self, count):
        exported = self.exporter.get_finished_logs()
        assert len(exported) == count, [record.log_record.body for record in exported]
        return exported


@pytest.fixture
def bridge(monkeypatch, capsys):
    environment = dict(os.environ)
    for name in tuple(os.environ):
        if name.startswith("OTEL_"):
            monkeypatch.delenv(name)
    level = logging.root.level
    factory = logging.getLogRecordFactory()

    def pinned(*args, **kwargs):
        record = factory(*args, **kwargs)
        record.created = LOGGED_AT
        return record

    logging.setLogRecordFactory(pinned)
    yield BridgeFixture(monkeypatch, capsys)
    logging.setLogRecordFactory(factory)
    logging.root.setLevel(level)
    os.environ.clear()
    os.environ.update(environment)
