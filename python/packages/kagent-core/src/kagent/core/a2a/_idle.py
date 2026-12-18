"""Report a session runtime that woke without receiving work."""

from __future__ import annotations

import asyncio
import logging
import random
from collections.abc import Awaitable, Callable

import grpc

logger = logging.getLogger(__name__)

_INITIAL_BACKOFF_SECONDS = 1.0
_MAX_BACKOFF_SECONDS = 30.0
# Busy and transient outcomes, including a control plane that failed, for example
# by losing its database connection during a query. Retries must outlast an
# orphaned dispatch lease or a controller rollout, so the loop has no total budget.
_RETRY_CODES = frozenset(
    {
        grpc.StatusCode.UNAVAILABLE,
        grpc.StatusCode.DEADLINE_EXCEEDED,
        grpc.StatusCode.ABORTED,
        grpc.StatusCode.FAILED_PRECONDITION,
        grpc.StatusCode.RESOURCE_EXHAUSTED,
        grpc.StatusCode.CANCELLED,
        grpc.StatusCode.INTERNAL,
        grpc.StatusCode.UNKNOWN,
        # An older controller may still be serving during a rolling upgrade.
        grpc.StatusCode.UNIMPLEMENTED,
    }
)
_TERMINAL_CODES = frozenset({grpc.StatusCode.NOT_FOUND, grpc.StatusCode.PERMISSION_DENIED})


class IdleActivity:
    """One admitted request. Call it when the request ends."""

    def __init__(self, monitor: IdleMonitor | None = None, admission: int = 0) -> None:
        self._monitor = monitor
        self._admission = admission
        self._ended = False

    def __call__(self) -> None:
        if self._monitor is None or self._ended:
            return
        self._ended = True
        self._monitor._end(self._admission)

    def settled(self) -> None:
        """Record that SettleTask succeeded for this request.

        It is ignored while a request admitted later is still running: that
        request decides whether the runtime is idle when it ends.
        """
        if self._monitor is not None:
            self._monitor._settle(self._admission)


def jittered(backoff: float, sample: float) -> float:
    """Spread a backoff over its upper half for a sample in [0, 1)."""
    return backoff * (0.5 + 0.5 * sample)


def next_backoff(backoff: float) -> float:
    return min(backoff * 2, _MAX_BACKOFF_SECONDS)


class IdleMonitor:
    """Arm one idle timer per wakeup and pause it while local work runs.

    A wakeup is a readiness probe for a valid session identity. Every probe,
    admission, and settled boundary bumps the generation so timers and report
    loops from earlier states stop instead of reporting stale idleness.

    Admitted work is counted even without a timeout, which disables only the
    timer, so a draining runtime can wait for its work to end.
    """

    def __init__(
        self,
        timeout: float | None,
        session_id: Callable[[], Awaitable[str]],
        report: Callable[[str], Awaitable[object]],
        *,
        sleep: Callable[[float], Awaitable[object]] = asyncio.sleep,
        jitter: Callable[[], float] = random.random,
    ) -> None:
        self._timeout = timeout
        self._session_id = session_id
        self._report = report
        self._sleep = sleep
        self._jitter = jitter
        self._generation = 0
        self._active = 0
        self._settled = False
        # Numbers admitted requests; _running holds those not yet ended. A
        # settlement is ignored while a later admitted request still runs.
        self._admissions = 0
        self._running: set[int] = set()
        self._timer: asyncio.Task | None = None
        self._inactive = asyncio.Event()
        self._inactive.set()

    @property
    def enabled(self) -> bool:
        return self._timeout is not None and self._timeout > 0

    async def on_ready(self) -> None:
        """Arm a fresh timer for a session wakeup; probes never fail on it."""
        if not self.enabled:
            return
        # Golden snapshots preserve process memory across sessions and forks,
        # so the identity is read again on every probe.
        session_id = await self._current_session_id()
        if session_id is None or self._active:
            return
        self._arm(session_id)

    def begin(self) -> IdleActivity:
        """Pause idle reporting for admitted work; call the result once it ends."""
        self._active += 1
        self._inactive.clear()
        self._admissions += 1
        self._running.add(self._admissions)
        self._settled = False
        self._disarm()
        return IdleActivity(self, self._admissions)

    def _end(self, admission: int) -> None:
        self._running.discard(admission)
        self._active -= 1
        if self._active:
            return
        self._inactive.set()
        if self.enabled and not self._settled:
            self._arm()

    async def wait_inactive(self) -> None:
        """Wait until no admitted work is in progress."""
        await self._inactive.wait()

    def _settle(self, admission: int) -> None:
        """Leave a settled boundary to post-turn suspension."""
        if any(running > admission for running in self._running):
            return
        self._settled = True
        if self._active == 0:
            # A non-blocking send can settle after its execution ended.
            self._disarm()

    async def aclose(self) -> None:
        timer = self._timer
        self._disarm()
        if timer is not None:
            await asyncio.gather(timer, return_exceptions=True)

    def _arm(self, session_id: str | None = None) -> None:
        """Start a new countdown for session_id, read when it starts if omitted."""
        self._disarm()
        self._timer = asyncio.create_task(self._expire(self._generation, session_id))

    def _disarm(self) -> None:
        self._generation += 1
        if self._timer is not None:
            self._timer.cancel()
            self._timer = None

    def _idle(self, generation: int) -> bool:
        return generation == self._generation and not self._active

    async def _current_session_id(self) -> str | None:
        try:
            return await self._session_id()
        except Exception:  # noqa: BLE001 - template preparation has no session identity
            return None

    async def _expire(self, generation: int, session_id: str | None) -> None:
        assert self._timeout is not None
        if session_id is None:
            session_id = await self._current_session_id()
            if session_id is None:
                return
        await self._sleep(self._timeout)
        await self._report_until_done(session_id, lambda: self._idle(generation))

    async def report_now(self) -> bool:
        """Stop any countdown and report idle until accepted, even when disabled.

        Returns whether the report was accepted, so the control plane will
        suspend this runtime. It is not when the session is gone or the report
        fails for good.
        """
        self._disarm()
        session_id = await self._current_session_id()
        if session_id is None:
            return False
        return await self._report_until_done(session_id, lambda: True)

    async def _report_until_done(self, session_id: str, current: Callable[[], bool]) -> bool:
        """Report idle while current() holds; return whether the report was accepted."""
        backoff = _INITIAL_BACKOFF_SECONDS
        while current():
            # A restored snapshot can run an old timer before its probe. Never
            # report a session that this runtime no longer belongs to.
            if await self._current_session_id() != session_id:
                return False
            if not current():
                return False
            try:
                await self._report(session_id)
            except grpc.aio.AioRpcError as error:
                code = error.code()
                if code not in _RETRY_CODES:
                    # A session that is gone is expected. Any other code stops
                    # reporting without suspending this runtime.
                    log = logger.info if code in _TERMINAL_CODES else logger.error
                    log("idle report stopped: %s %s", code.name, error.details())
                    return False
                logger.debug("idle report deferred: %s %s", code.name, error.details())
            except Exception:
                logger.exception("idle report failed")
                return False
            else:
                logger.info("reported idle session %s", session_id)
                return True
            await self._sleep(jittered(backoff, self._jitter()))
            backoff = next_backoff(backoff)
        return False
