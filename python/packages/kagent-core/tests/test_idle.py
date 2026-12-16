"""Idle wakeup reporting on a virtual clock."""

import asyncio
from uuid import uuid4

import grpc
import pytest

from kagent.core.a2a._idle import IdleMonitor

TIMEOUT = 300.0
LEASE_SECONDS = 120.0


class Clock:
    """Resolve monitor sleeps only when a test advances virtual time."""

    def __init__(self):
        self.now = 0.0
        self.delays = []
        self._sleepers = []

    async def sleep(self, delay):
        self.delays.append(delay)
        sleeper = (self.now + delay, asyncio.get_running_loop().create_future())
        self._sleepers.append(sleeper)
        try:
            await sleeper[1]
        finally:
            self._sleepers.remove(sleeper)

    @property
    def pending(self):
        return len(self._sleepers)

    async def advance(self, delay):
        await settle()
        target = self.now + delay
        while due := sorted((s for s in self._sleepers if s[0] <= target and not s[1].done()), key=lambda s: s[0]):
            self.now = due[0][0]
            due[0][1].set_result(None)
            await settle()
        self.now = target

    async def run_until_idle(self, limit=1000):
        """Advance through every pending sleep, as a long real wait would."""
        for _ in range(limit):
            await settle()
            if not self._sleepers:
                return
            await self.advance(min(s[0] for s in self._sleepers) - self.now)
        raise AssertionError("monitor kept sleeping")


async def settle():
    for _ in range(20):
        await asyncio.sleep(0)


def rpc_error(code):
    return grpc.aio.AioRpcError(code, grpc.aio.Metadata(), grpc.aio.Metadata(), details=code.name)


class Controller:
    """Record idle reports, answering each with the next scripted outcome."""

    def __init__(self, *outcomes):
        self.session_id = str(uuid4())
        self.identity_valid = True
        self.reports = []
        self.report_times = []
        self.outcomes = list(outcomes)
        self.clock = Clock()

    async def read_session_id(self):
        if not self.identity_valid:
            raise ValueError("template preparation")
        return self.session_id

    async def report(self, session_id):
        self.reports.append(session_id)
        self.report_times.append(self.clock.now)
        outcome = self.outcomes.pop(0) if self.outcomes else grpc.StatusCode.OK
        if callable(outcome):
            outcome = outcome()
        if outcome != grpc.StatusCode.OK:
            raise rpc_error(outcome)

    def monitor(self, timeout=TIMEOUT, jitter=lambda: 1.0):
        return IdleMonitor(timeout, self.read_session_id, self.report, sleep=self.clock.sleep, jitter=jitter)


async def test_wakeup_reports_idle_after_timeout():
    controller = Controller()
    monitor = controller.monitor()
    await monitor.on_ready()
    await controller.clock.advance(TIMEOUT - 1)
    assert controller.reports == []
    await controller.clock.advance(1)
    assert controller.reports == [controller.session_id]
    assert controller.clock.pending == 0


@pytest.mark.parametrize("timeout", [None, 0, -1])
async def test_disabled_timeout_never_arms(timeout):
    controller = Controller()
    monitor = controller.monitor(timeout=timeout)
    await monitor.on_ready()
    activity = monitor.begin()
    activity.settled()
    activity()
    assert controller.clock.pending == 0
    await controller.clock.advance(10 * TIMEOUT)
    assert controller.reports == []


async def test_wakeup_without_session_identity_does_not_arm():
    controller = Controller()
    controller.identity_valid = False
    monitor = controller.monitor()
    await monitor.on_ready()
    assert controller.clock.pending == 0


async def test_identity_is_read_on_every_probe():
    # A golden snapshot prepared without identity wakes as a real session.
    controller = Controller()
    controller.identity_valid = False
    monitor = controller.monitor()
    await monitor.on_ready()
    controller.identity_valid = True
    controller.session_id = str(uuid4())
    await monitor.on_ready()
    await controller.clock.advance(TIMEOUT)
    assert controller.reports == [controller.session_id]


@pytest.mark.parametrize("wake", ["probe", "unsettled end"])
async def test_restored_timer_never_reports_another_session(wake):
    # A snapshot with an armed timer is restored into another session.
    controller = Controller()
    monitor = controller.monitor()
    if wake == "probe":
        await monitor.on_ready()
    else:
        monitor.begin()()
        await settle()
    controller.session_id = str(uuid4())
    await controller.clock.advance(TIMEOUT)
    assert controller.reports == []
    await monitor.on_ready()
    await controller.clock.advance(TIMEOUT)
    assert controller.reports == [controller.session_id]


async def test_duplicate_probe_while_idle_restarts_timer():
    controller = Controller()
    monitor = controller.monitor()
    await monitor.on_ready()
    await controller.clock.advance(TIMEOUT / 2)
    await monitor.on_ready()
    assert controller.clock.pending == 1
    await controller.clock.advance(TIMEOUT / 2)
    assert controller.reports == []
    await controller.clock.advance(TIMEOUT / 2)
    assert controller.report_times == [1.5 * TIMEOUT]


async def test_duplicate_probe_while_active_is_ignored():
    controller = Controller()
    monitor = controller.monitor()
    await monitor.on_ready()
    end = monitor.begin()
    await monitor.on_ready()
    await settle()
    assert controller.clock.pending == 0
    end()
    await controller.clock.advance(TIMEOUT)
    assert len(controller.reports) == 1


async def test_long_turn_does_not_report():
    controller = Controller()
    monitor = controller.monitor()
    await monitor.on_ready()
    end = monitor.begin()
    await controller.clock.advance(10 * TIMEOUT)
    assert controller.reports == []
    end.settled()
    end()
    await controller.clock.advance(10 * TIMEOUT)
    assert controller.reports == []


async def test_unsettled_end_starts_fresh_timer():
    controller = Controller()
    monitor = controller.monitor()
    await monitor.on_ready()
    await controller.clock.advance(TIMEOUT / 2)
    end = monitor.begin()
    await controller.clock.advance(TIMEOUT)
    end()
    end()  # Ending twice must not release another admission.
    await controller.clock.advance(TIMEOUT - 1)
    assert controller.reports == []
    await controller.clock.advance(1)
    assert controller.report_times == [2.5 * TIMEOUT]


async def test_overlapping_activity_arms_only_after_last_end():
    controller = Controller()
    monitor = controller.monitor()
    request = monitor.begin()
    execution = monitor.begin()
    request()
    await controller.clock.advance(2 * TIMEOUT)
    assert controller.clock.pending == 0
    execution()
    await controller.clock.advance(TIMEOUT)
    assert len(controller.reports) == 1


async def test_settlement_after_last_end_disarms():
    # A non-blocking send may settle its boundary after execution returns.
    controller = Controller()
    monitor = controller.monitor()
    execution = monitor.begin()
    execution()
    await settle()
    assert controller.clock.pending == 1
    execution.settled()
    await controller.clock.advance(2 * TIMEOUT)
    assert controller.reports == []


async def test_admission_clears_previous_settlement():
    controller = Controller()
    monitor = controller.monitor()
    end = monitor.begin()
    end.settled()
    end()
    monitor.begin()()
    await controller.clock.advance(TIMEOUT)
    assert len(controller.reports) == 1


async def test_settlement_after_ended_overlapping_request_counts():
    # An overlapping cancellation may end, for example with TaskNotFound,
    # before the turn settles.
    controller = Controller()
    monitor = controller.monitor()
    turn = monitor.begin()
    monitor.begin()()
    turn.settled()
    turn()
    await controller.clock.advance(10 * TIMEOUT)
    assert controller.reports == []


async def test_settlement_after_newer_admission_is_ignored():
    # A turn's settlement can be recorded after the next request is admitted.
    controller = Controller()
    monitor = controller.monitor()
    turn = monitor.begin()
    following = monitor.begin()
    turn.settled()
    turn()
    following()
    await controller.clock.advance(TIMEOUT)
    assert len(controller.reports) == 1


async def test_busy_session_retries_past_dispatch_lease():
    controller = Controller()
    controller.outcomes = [
        lambda: (
            grpc.StatusCode.OK
            if controller.clock.now > TIMEOUT + LEASE_SECONDS + 30
            else [grpc.StatusCode.FAILED_PRECONDITION, grpc.StatusCode.ABORTED][len(controller.reports) % 2]
        )
    ] * 100
    monitor = controller.monitor()
    await monitor.on_ready()
    await controller.clock.run_until_idle()
    assert controller.report_times[-1] > TIMEOUT + LEASE_SECONDS
    assert controller.clock.delays[:8] == [TIMEOUT, 1, 2, 4, 8, 16, 30, 30]
    assert max(controller.clock.delays[1:]) == 30
    assert controller.clock.pending == 0
    assert len(controller.reports) == len(controller.clock.delays)


async def test_retry_backoff_is_jittered_within_upper_half():
    controller = Controller(*[grpc.StatusCode.UNAVAILABLE] * 8)
    monitor = controller.monitor(jitter=lambda: 0.0)
    await monitor.on_ready()
    await controller.clock.run_until_idle()
    assert controller.clock.delays[1:] == [0.5, 1, 2, 4, 8, 15, 15, 15]


@pytest.mark.parametrize(
    "code",
    [
        grpc.StatusCode.UNAVAILABLE,
        grpc.StatusCode.DEADLINE_EXCEEDED,
        grpc.StatusCode.ABORTED,
        grpc.StatusCode.FAILED_PRECONDITION,
        grpc.StatusCode.RESOURCE_EXHAUSTED,
        grpc.StatusCode.CANCELLED,
        grpc.StatusCode.INTERNAL,
        grpc.StatusCode.UNKNOWN,
        grpc.StatusCode.UNIMPLEMENTED,
    ],
)
async def test_retryable_report_failure_retries(code):
    controller = Controller(code)
    monitor = controller.monitor()
    await monitor.on_ready()
    await controller.clock.run_until_idle()
    assert len(controller.reports) == 2


@pytest.mark.parametrize(
    "code",
    [
        grpc.StatusCode.OK,
        grpc.StatusCode.NOT_FOUND,
        grpc.StatusCode.PERMISSION_DENIED,
        grpc.StatusCode.INVALID_ARGUMENT,
        grpc.StatusCode.UNAUTHENTICATED,
    ],
)
async def test_final_report_outcome_stops_reporting(code):
    controller = Controller(code, *[grpc.StatusCode.UNAVAILABLE] * 5)
    monitor = controller.monitor()
    await monitor.on_ready()
    await controller.clock.run_until_idle()
    assert len(controller.reports) == 1


async def test_admission_during_retries_stops_reporting():
    controller = Controller(*[grpc.StatusCode.ABORTED] * 10)
    monitor = controller.monitor()
    await monitor.on_ready()
    await controller.clock.advance(TIMEOUT + 3)
    assert len(controller.reports) == 3
    end = monitor.begin()
    await controller.clock.advance(10 * TIMEOUT)
    assert len(controller.reports) == 3
    end.settled()
    end()
    await controller.clock.run_until_idle()
    assert len(controller.reports) == 3


async def test_close_cancels_pending_timer():
    controller = Controller()
    monitor = controller.monitor()
    await monitor.on_ready()
    await monitor.aclose()
    assert controller.clock.pending == 0


@pytest.mark.parametrize(
    ("outcome", "accepted"),
    [
        (grpc.StatusCode.OK, True),
        (grpc.StatusCode.NOT_FOUND, False),
        (grpc.StatusCode.PERMISSION_DENIED, False),
        (grpc.StatusCode.UNAUTHENTICATED, False),
    ],
)
async def test_report_now_reports_once_when_the_timer_is_disabled(outcome, accepted):
    controller = Controller(outcome)
    monitor = controller.monitor(timeout=None)

    assert await monitor.report_now() is accepted

    assert controller.reports == [controller.session_id]


async def test_report_now_retries_a_busy_session_until_accepted():
    controller = Controller(grpc.StatusCode.FAILED_PRECONDITION)
    monitor = controller.monitor(timeout=None)

    report = asyncio.create_task(monitor.report_now())
    await controller.clock.run_until_idle()

    assert await report is True
    assert controller.reports == [controller.session_id, controller.session_id]


async def test_report_now_replaces_an_armed_countdown():
    controller = Controller()
    monitor = controller.monitor()
    await monitor.on_ready()

    assert await monitor.report_now() is True

    await controller.clock.advance(10 * TIMEOUT)
    assert controller.reports == [controller.session_id]


async def test_report_now_without_session_identity_is_not_accepted():
    controller = Controller()
    controller.identity_valid = False

    assert await controller.monitor(timeout=None).report_now() is False

    assert controller.reports == []


async def test_disabled_timer_still_counts_work_until_it_ends():
    controller = Controller()
    monitor = controller.monitor(timeout=None)
    send = monitor.begin()
    cancel = monitor.begin()
    inactive = asyncio.create_task(monitor.wait_inactive())

    send()
    await settle()
    assert not inactive.done(), "a disabled timer still counts admitted work"
    cancel()

    async with asyncio.timeout(5):
        await inactive
    assert controller.clock.pending == 0


async def test_monitor_without_work_is_inactive():
    async with asyncio.timeout(5):
        await Controller().monitor().wait_inactive()
