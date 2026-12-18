package taskstore

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	runtimev1 "github.com/kagent-dev/kagent/go/api/gen/kagent/runtime/v1"
)

const (
	// The wait between ReportIdle attempts doubles from firstIdleReportDelay up
	// to maxIdleReportDelay. Retries have no overall limit: they must outlast an
	// orphaned two-minute dispatch or a controller rollout.
	firstIdleReportDelay = time.Second
	maxIdleReportDelay   = 30 * time.Second
)

// ReportIdle makes one call asking the control plane to suspend this session's
// idle runtime. The caller owns retries.
func (s *Store) ReportIdle(ctx context.Context, sessionID string) error {
	ctx, cancel := s.callContext(ctx)
	defer cancel()
	_, err := s.client.TaskStoreService().ReportIdle(ctx,
		&runtimev1.TaskStoreServiceReportIdleRequest{SessionId: sessionID}, grpc.WaitForReady(true))
	return err
}

// idleClock schedules callbacks. Tests replace it to control time.
type idleClock interface {
	AfterFunc(delay time.Duration, callback func()) (stop func() bool)
}

type systemClock struct{}

func (systemClock) AfterFunc(delay time.Duration, callback func()) func() bool {
	return time.AfterFunc(delay, callback).Stop
}

// IdleMonitor asks the control plane to suspend a session runtime that is awake
// but has no work. It counts down timeout, then calls ReportIdle until the
// control plane accepts the request.
//
// The countdown:
//   - starts when the runtime wakes (OnReady), and when the last request ends
//     without settling a task.
//   - stops when a send or CancelTask is admitted (Begin).
//   - stays stopped after a task settles, because the control plane then
//     suspends the runtime itself.
//
// It counts admitted requests even when timeout is nonpositive, which disables
// only the countdown, so a draining runtime can wait for its work to end (see
// Inactive). A nil monitor does nothing.
type IdleMonitor struct {
	// timeout is how long the runtime may be awake without work.
	timeout time.Duration
	// sessionID reads the runtime's current session identity.
	sessionID func() (string, error)
	// report makes one ReportIdle call.
	report func(ctx context.Context, sessionID string) error
	// clock schedules the countdown and report retries.
	clock  idleClock
	logger *slog.Logger

	// mu guards the fields below. It is never held during a report call.
	mu sync.Mutex
	// generation numbers the current countdown. A timer callback may already be
	// running when its countdown is stopped or replaced, so each callback keeps
	// its own number and does nothing once generation differs.
	generation uint64
	// active counts sends and cancellations that were admitted and have not
	// ended. The runtime can only be idle while it is zero.
	active int
	// settled is true once SettleTask succeeds for the current requests. The
	// control plane then suspends the runtime, so no countdown is needed. Each
	// admitted request resets it.
	settled bool
	// admissions numbers admitted requests, and running holds the numbers of
	// those not yet ended. A settlement is ignored while a request admitted
	// after the settling one is still running: that request decides.
	admissions uint64
	running    map[uint64]struct{}
	// stop stops the latest countdown or retry timer, which may have fired.
	stop func() bool
	// cancel cancels report attempts, including one in flight. It is nil unless
	// the countdown has expired and reporting is in progress.
	cancel context.CancelFunc
	// inactive is closed when active returns to zero. It is nil until Inactive
	// is called while a request is in progress.
	inactive chan struct{}
}

// NewIdleMonitor returns a monitor that reports through store. It does not
// start counting down until OnReady.
func NewIdleMonitor(store *Store, timeout time.Duration, logger *slog.Logger) *IdleMonitor {
	return newIdleMonitor(timeout, store.sessionID, store.ReportIdle, systemClock{}, logger)
}

func newIdleMonitor(timeout time.Duration, sessionID func() (string, error), report func(context.Context, string) error, clock idleClock, logger *slog.Logger) *IdleMonitor {
	return &IdleMonitor{timeout: timeout, sessionID: sessionID, report: report, clock: clock, logger: logger}
}

func (m *IdleMonitor) enabled() bool {
	return m != nil && m.timeout > 0
}

// OnReady starts a new countdown. Substrate probes readiness each time the
// runtime wakes.
//
// It reads the session identity on every call, because a golden snapshot carries
// process memory into other sessions and forks. Template preparation and local
// runs have no session identity, so they never count down. A probe while a
// request is in progress is ignored.
func (m *IdleMonitor) OnReady() {
	if !m.enabled() {
		return
	}
	id, err := m.sessionID()
	if err != nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.active != 0 {
		return
	}
	m.armLocked(id)
}

// IdleActivity is one admitted request. Its methods are safe on nil.
type IdleActivity struct {
	monitor   *IdleMonitor
	admission uint64
	end       func()
}

// End records that the request ended. Calling it more than once has no effect.
func (a *IdleActivity) End() {
	if a != nil {
		a.end()
	}
}

// Settled records that SettleTask succeeded for this request. Call it before
// End. It is ignored while a request admitted later is still running: that
// request decides whether the runtime is idle when it ends.
func (a *IdleActivity) Settled() {
	if a == nil {
		return
	}
	m := a.monitor
	m.mu.Lock()
	defer m.mu.Unlock()
	for admission := range m.running {
		if admission > a.admission {
			return
		}
	}
	m.settled = true
}

// Begin records an admitted request and stops the countdown and any reporting.
// The caller must end the returned activity when the request ends. It returns
// nil for a nil monitor.
func (m *IdleMonitor) Begin() *IdleActivity {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	m.active++
	m.admissions++
	admission := m.admissions
	if m.running == nil {
		m.running = make(map[uint64]struct{})
	}
	m.running[admission] = struct{}{}
	m.settled = false
	m.disarmLocked()
	m.mu.Unlock()
	return &IdleActivity{monitor: m, admission: admission, end: sync.OnceFunc(func() { m.end(admission) })}
}

// end records that a request ended. Only the last one can start a countdown.
func (m *IdleMonitor) end(admission uint64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.running, admission)
	m.active--
	if m.active != 0 {
		return
	}
	if m.inactive != nil {
		close(m.inactive)
		m.inactive = nil
	}
	if m.settled || !m.enabled() {
		return
	}
	// No task settled, so nothing else will suspend this runtime.
	id, err := m.sessionID()
	if err != nil {
		return
	}
	m.armLocked(id)
}

// Inactive returns a channel that is closed once no admitted request is in
// progress. It is already closed for a nil monitor or one without requests.
func (m *IdleMonitor) Inactive() <-chan struct{} {
	if m == nil {
		return closedChannel
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.active == 0 {
		return closedChannel
	}
	if m.inactive == nil {
		m.inactive = make(chan struct{})
	}
	return m.inactive
}

var closedChannel = func() chan struct{} {
	ch := make(chan struct{})
	close(ch)
	return ch
}()

// disarmLocked stops the countdown and any reporting. Callers hold mu.
func (m *IdleMonitor) disarmLocked() {
	m.generation++
	if m.stop != nil {
		m.stop()
		m.stop = nil
	}
	if m.cancel != nil {
		m.cancel()
		m.cancel = nil
	}
}

// armLocked replaces the countdown with a new one for session id. Callers hold mu.
func (m *IdleMonitor) armLocked(id string) {
	m.disarmLocked()
	generation := m.generation
	m.stop = m.clock.AfterFunc(m.timeout, func() { m.expire(generation, id) })
}

// currentLocked reports whether generation is still the latest countdown and no
// request is in progress. Callers hold mu.
func (m *IdleMonitor) currentLocked(generation uint64) bool {
	return m.generation == generation && m.active == 0
}

// expire runs when a countdown reaches zero and begins reporting.
func (m *IdleMonitor) expire(generation uint64, id string) {
	m.mu.Lock()
	if !m.currentLocked(generation) {
		m.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	m.stop, m.cancel = nil, cancel
	m.mu.Unlock()
	m.attempt(ctx, generation, id, firstIdleReportDelay)
}

// attempt makes one ReportIdle call. It schedules another after delay if the
// error is retryable, and otherwise stops reporting.
func (m *IdleMonitor) attempt(ctx context.Context, generation uint64, id string, delay time.Duration) {
	retry, _ := m.reportOnce(ctx, id)
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.currentLocked(generation) {
		return
	}
	if !retry {
		m.cancel()
		m.cancel = nil
		return
	}
	next := min(2*delay, maxIdleReportDelay)
	m.stop = m.clock.AfterFunc(jitter(delay), func() {
		m.mu.Lock()
		current := m.currentLocked(generation)
		m.mu.Unlock()
		if current {
			m.attempt(ctx, generation, id, next)
		}
	})
}

// ReportNow stops any countdown, then calls ReportIdle until the control plane
// accepts it, even when the countdown is disabled. It reports whether the
// report was accepted, so the control plane will suspend this runtime. It
// returns false when the session is gone, the report fails for good, or ctx
// ends. A nil monitor reports nothing.
func (m *IdleMonitor) ReportNow(ctx context.Context) (accepted bool) {
	if m == nil {
		return false
	}
	m.mu.Lock()
	m.disarmLocked()
	m.mu.Unlock()
	id, err := m.sessionID()
	if err != nil {
		return false
	}
	for delay := firstIdleReportDelay; ; delay = min(2*delay, maxIdleReportDelay) {
		if retry, accepted := m.reportOnce(ctx, id); !retry {
			return accepted
		}
		wait := make(chan struct{})
		stop := m.clock.AfterFunc(jitter(delay), func() { close(wait) })
		select {
		case <-wait:
		case <-ctx.Done():
			stop()
			return false
		}
	}
}

// reportOnce makes one ReportIdle call for session id. It reports whether a
// later call may succeed, and whether the control plane accepted this one. The
// countdown and ReportNow schedule retries.
func (m *IdleMonitor) reportOnce(ctx context.Context, id string) (retry, accepted bool) {
	// A restored snapshot can carry a report into another session or fork.
	// Never report a session that this runtime no longer belongs to.
	current, err := m.sessionID()
	if err == nil && current == id {
		err = m.report(ctx, id)
	} else {
		err = status.Error(codes.PermissionDenied, "runtime session identity changed")
	}
	switch code := status.Code(err); {
	case retryableIdleReport(code):
		m.logger.DebugContext(ctx, "retry idle runtime report", "code", code.String(), "error", err)
		return true, false
	case code == codes.OK:
		// Suspension is queued.
		return false, true
	case code == codes.NotFound, code == codes.PermissionDenied:
		// This runtime's session is gone.
		m.logger.InfoContext(ctx, "idle runtime report stopped", "code", code.String(), "error", err)
		return false, false
	default:
		m.logger.ErrorContext(ctx, "report idle runtime", "code", code.String(), "error", err)
		return false, false
	}
}

// retryableIdleReport reports whether a later ReportIdle call may succeed.
func retryableIdleReport(code codes.Code) bool {
	switch code {
	case codes.Aborted, codes.FailedPrecondition:
		// The session is busy.
		return true
	case codes.Unavailable, codes.DeadlineExceeded, codes.ResourceExhausted, codes.Canceled:
		// The control plane is unreachable, overloaded, or restarting.
		return true
	case codes.Internal, codes.Unknown:
		// The control plane failed, for example by losing its database
		// connection during a query.
		return true
	case codes.Unimplemented:
		// An older controller may still be serving during a rolling upgrade.
		return true
	default:
		return false
	}
}
