package taskstore

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	runtimev1 "github.com/kagent-dev/kagent/go/api/gen/kagent/runtime/v1"
)

const testIdleTimeout = time.Minute

func TestIdleMonitorWakeup(t *testing.T) {
	t.Run("Given a woken session, when the timeout passes without work, assert that the runtime reports idle once", func(t *testing.T) {
		idle := newIdleFixture(t, testIdleTimeout)
		idle.monitor.OnReady()
		idle.clock.Advance(testIdleTimeout - time.Millisecond)
		require.Empty(t, idle.reports(), "the timer must not fire early")
		idle.clock.Advance(time.Millisecond)
		require.Equal(t, []time.Duration{testIdleTimeout}, idle.reports())
		require.Equal(t, []string{idle.session}, idle.sessions())
		idle.clock.Advance(time.Hour)
		require.Len(t, idle.reports(), 1, "an OK report must end the loop")
	})

	t.Run("Given an armed timer, when a duplicate probe arrives while idle, assert that the timer restarts", func(t *testing.T) {
		idle := newIdleFixture(t, testIdleTimeout)
		idle.monitor.OnReady()
		idle.clock.Advance(40 * time.Second)
		idle.monitor.OnReady()
		idle.clock.Advance(30 * time.Second)
		require.Empty(t, idle.reports(), "the earlier wakeup's timer must not fire")
		idle.clock.Advance(30 * time.Second)
		require.Equal(t, []time.Duration{100 * time.Second}, idle.reports())
	})

	t.Run("Given active work, when a duplicate probe arrives, assert that it does not arm a timer", func(t *testing.T) {
		idle := newIdleFixture(t, testIdleTimeout)
		end := idle.monitor.Begin()
		idle.monitor.OnReady()
		idle.clock.Advance(time.Hour)
		require.Empty(t, idle.reports())
		end.Settled()
		end.End()
		idle.clock.Advance(time.Hour)
		require.Empty(t, idle.reports(), "a settled boundary must leave suspension to the turn")
	})

	for _, identity := range []struct {
		name    string
		content *string
	}{
		{name: "missing identity file"},
		{name: "template preparation identity", content: new("template-" + uuid.NewString())},
		{name: "malformed session identity", content: new("session-not-a-uuid")},
	} {
		t.Run("Given a "+identity.name+", when the actor probes readiness, assert that no timer is armed", func(t *testing.T) {
			idle := newIdleFixture(t, testIdleTimeout)
			idle.writeIdentity(identity.content)
			idle.monitor.OnReady()
			require.Zero(t, idle.clock.pending())
			idle.clock.Advance(time.Hour)
			require.Empty(t, idle.reports())
		})
	}

	t.Run("Given a snapshot with an armed timer restored into another session, when the old timer fires, assert that only the new identity is reported after its probe", func(t *testing.T) {
		idle := newIdleFixture(t, testIdleTimeout)
		idle.monitor.OnReady()
		fork := uuid.NewString()
		idle.writeIdentity(new(sessionPrefix + fork))
		idle.clock.Advance(testIdleTimeout)
		require.Empty(t, idle.reports(), "the earlier session must not be reported from the fork")
		idle.monitor.OnReady()
		idle.clock.Advance(testIdleTimeout)
		require.Equal(t, []string{fork}, idle.sessions())
	})

	t.Run("Given a zero timeout, when the actor wakes and runs work, assert that no timer is ever armed", func(t *testing.T) {
		idle := newIdleFixture(t, 0)
		idle.monitor.OnReady()
		idle.monitor.Begin().End()
		require.Zero(t, idle.clock.pending())
		idle.clock.Advance(time.Hour)
		require.Empty(t, idle.reports())
	})

	t.Run("Given a nil monitor, when it is used, assert that it does nothing", func(t *testing.T) {
		var monitor *IdleMonitor
		monitor.OnReady()
		activity := monitor.Begin()
		activity.Settled()
		activity.End()
	})
}

func TestIdleMonitorActivity(t *testing.T) {
	t.Run("Given an armed timer, when a long turn runs past the timeout, assert that no report is made during the turn", func(t *testing.T) {
		idle := newIdleFixture(t, testIdleTimeout)
		idle.monitor.OnReady()
		idle.clock.Advance(10 * time.Second)
		end := idle.monitor.Begin()
		idle.clock.Advance(10 * time.Minute)
		require.Empty(t, idle.reports())
		end.Settled()
		end.End()
		idle.clock.Advance(time.Hour)
		require.Empty(t, idle.reports(), "a settled boundary must not re-arm the timer")
	})

	t.Run("Given an armed timer, when activity ends without a settled boundary, assert that a fresh timeout starts", func(t *testing.T) {
		idle := newIdleFixture(t, testIdleTimeout)
		idle.monitor.OnReady()
		idle.clock.Advance(50 * time.Second)
		end := idle.monitor.Begin()
		idle.clock.Advance(20 * time.Second)
		end.End()
		end.End()
		idle.clock.Advance(testIdleTimeout - time.Millisecond)
		require.Empty(t, idle.reports(), "the timeout must restart when activity ends")
		idle.clock.Advance(time.Millisecond)
		require.Equal(t, []time.Duration{130 * time.Second}, idle.reports(), "a repeated end must not arm a second timer")
	})

	t.Run("Given two overlapping activities, when one settles and the other ends later, assert that the timer stays disarmed", func(t *testing.T) {
		idle := newIdleFixture(t, testIdleTimeout)
		send, cancel := idle.monitor.Begin(), idle.monitor.Begin()
		cancel.End()
		require.Zero(t, idle.clock.pending(), "the timer must wait for all activity to end")
		cancel.Settled()
		send.End()
		idle.clock.Advance(time.Hour)
		require.Empty(t, idle.reports())
	})

	t.Run("Given a settled turn, when a later cancellation ends without a boundary, assert that a fresh timeout starts", func(t *testing.T) {
		idle := newIdleFixture(t, testIdleTimeout)
		send := idle.monitor.Begin()
		send.Settled()
		send.End()
		idle.monitor.Begin().End()
		idle.clock.Advance(testIdleTimeout)
		require.Len(t, idle.reports(), 1)
	})
}

func TestIdleMonitorSettlementOrdering(t *testing.T) {
	t.Run("Given a settling turn, when a new request is admitted before the settlement is recorded and ends without settling, assert that a fresh timeout starts", func(t *testing.T) {
		idle := newIdleFixture(t, testIdleTimeout)
		turn := idle.monitor.Begin()
		next := idle.monitor.Begin()

		turn.Settled()
		turn.End()
		next.End()

		idle.clock.Advance(testIdleTimeout)
		require.Len(t, idle.reports(), 1, "the older turn's settlement must not cover the newer request")
	})

	t.Run("Given an overlapping cancellation that already ended, when the turn settles, assert that the timer stays disarmed", func(t *testing.T) {
		idle := newIdleFixture(t, testIdleTimeout)
		turn := idle.monitor.Begin()
		idle.monitor.Begin().End()

		turn.Settled()
		turn.End()

		idle.clock.Advance(time.Hour)
		require.Empty(t, idle.reports(), "an ended request must not void a later settlement")
	})
}

func TestIdleMonitorReportLoop(t *testing.T) {
	for _, code := range []codes.Code{codes.OK, codes.NotFound, codes.PermissionDenied, codes.InvalidArgument, codes.Unauthenticated} {
		t.Run("Given an expired timer, when ReportIdle returns "+code.String()+", assert that reporting stops", func(t *testing.T) {
			idle := newIdleFixture(t, testIdleTimeout)
			idle.respond(func(int, time.Duration) error { return status.Error(code, "response") })
			idle.monitor.OnReady()
			idle.clock.Advance(testIdleTimeout)
			idle.clock.Advance(time.Hour)
			require.Len(t, idle.reports(), 1)
			require.Zero(t, idle.clock.pending())
		})
	}

	for _, code := range []codes.Code{codes.Unavailable, codes.DeadlineExceeded, codes.Aborted, codes.FailedPrecondition, codes.ResourceExhausted, codes.Canceled, codes.Internal, codes.Unknown, codes.Unimplemented} {
		t.Run("Given an expired timer, when ReportIdle returns "+code.String()+", assert that it retries after a backoff", func(t *testing.T) {
			idle := newIdleFixture(t, testIdleTimeout)
			idle.respond(func(attempt int, _ time.Duration) error {
				if attempt == 1 {
					return status.Error(code, "retry")
				}
				return nil
			})
			idle.monitor.OnReady()
			idle.clock.Advance(testIdleTimeout)
			idle.clock.Advance(firstIdleReportDelay)
			reports := idle.reports()
			require.Len(t, reports, 2)
			require.GreaterOrEqual(t, reports[1]-reports[0], firstIdleReportDelay/2)
		})
	}

	t.Run("Given a live dispatch lease, when ReportIdle keeps yielding past two minutes, assert that the loop outlasts the lease with capped backoff", func(t *testing.T) {
		idle := newIdleFixture(t, testIdleTimeout)
		lease := testIdleTimeout + 3*time.Minute
		idle.respond(func(attempt int, now time.Duration) error {
			switch {
			case now >= lease:
				return nil
			case attempt%2 == 0:
				return status.Error(codes.Aborted, "dispatch active")
			default:
				return status.Error(codes.FailedPrecondition, "dispatch active")
			}
		})
		idle.monitor.OnReady()
		for range 20 {
			idle.clock.Advance(maxIdleReportDelay)
		}
		reports := idle.reports()
		require.GreaterOrEqual(t, reports[len(reports)-1], lease, "the loop must keep retrying past the lease")
		for i := 1; i < len(reports); i++ {
			require.LessOrEqual(t, reports[i]-reports[i-1], maxIdleReportDelay)
		}
		idle.clock.Advance(time.Hour)
		require.Len(t, idle.reports(), len(reports), "an OK report must end the loop")
	})

	t.Run("Given a retrying report loop, when a send is admitted, assert that reporting stops", func(t *testing.T) {
		idle := newIdleFixture(t, testIdleTimeout)
		idle.respond(func(int, time.Duration) error { return status.Error(codes.Unavailable, "controller restarting") })
		idle.monitor.OnReady()
		idle.clock.Advance(testIdleTimeout)
		require.Len(t, idle.reports(), 1)
		end := idle.monitor.Begin()
		idle.clock.Advance(time.Hour)
		require.Len(t, idle.reports(), 1)
		require.Zero(t, idle.clock.pending())
		end.Settled()
		end.End()
		idle.clock.Advance(time.Hour)
		require.Len(t, idle.reports(), 1)
	})

	t.Run("Given an in-flight report, when a send is admitted, assert that the report is canceled and not retried", func(t *testing.T) {
		idle := newIdleFixture(t, testIdleTimeout)
		var end *IdleActivity
		idle.respondContext(func(ctx context.Context) error {
			end = idle.monitor.Begin()
			<-ctx.Done()
			return status.FromContextError(ctx.Err()).Err()
		})
		idle.monitor.OnReady()
		idle.clock.Advance(testIdleTimeout)
		require.NotNil(t, end)
		idle.clock.Advance(time.Hour)
		require.Len(t, idle.reports(), 1)
		require.Zero(t, idle.clock.pending())
	})

	t.Run("Given a retrying report loop, when the actor wakes again, assert that the new wakeup restarts the timer", func(t *testing.T) {
		idle := newIdleFixture(t, testIdleTimeout)
		idle.respond(func(attempt int, _ time.Duration) error {
			if attempt == 1 {
				return status.Error(codes.Unavailable, "controller restarting")
			}
			return nil
		})
		idle.monitor.OnReady()
		idle.clock.Advance(testIdleTimeout)
		idle.monitor.OnReady()
		idle.clock.Advance(testIdleTimeout - time.Millisecond)
		require.Len(t, idle.reports(), 1, "the earlier wakeup's retry must not run")
		idle.clock.Advance(time.Millisecond)
		require.Equal(t, []time.Duration{testIdleTimeout, 2 * testIdleTimeout}, idle.reports())
	})
}

func TestIdleMonitorInactive(t *testing.T) {
	closed := func(ch <-chan struct{}) bool {
		select {
		case <-ch:
			return true
		default:
			return false
		}
	}

	t.Run("Given a monitor without requests, when the runtime asks whether it is inactive, assert that it already is", func(t *testing.T) {
		require.True(t, closed(newIdleFixture(t, testIdleTimeout).monitor.Inactive()))
		var monitor *IdleMonitor
		require.True(t, closed(monitor.Inactive()), "a nil monitor has no work")
	})

	t.Run("Given a disabled idle timer, when a request runs and ends, assert that inactivity follows its end and no timer is armed", func(t *testing.T) {
		idle := newIdleFixture(t, 0)
		activity := idle.monitor.Begin()
		inactive := idle.monitor.Inactive()
		require.False(t, closed(inactive), "a disabled timer still counts admitted work")

		activity.End()

		require.True(t, closed(inactive))
		require.Zero(t, idle.clock.pending())
	})

	t.Run("Given overlapping requests, when they end, assert that inactivity follows only the last", func(t *testing.T) {
		idle := newIdleFixture(t, testIdleTimeout)
		send, cancel := idle.monitor.Begin(), idle.monitor.Begin()
		inactive := idle.monitor.Inactive()

		send.End()
		require.False(t, closed(inactive))
		cancel.End()

		require.True(t, closed(inactive))
	})
}

func TestIdleMonitorReportNow(t *testing.T) {
	for _, scenario := range []struct {
		code     codes.Code
		accepted bool
	}{
		{code: codes.OK, accepted: true},
		{code: codes.NotFound},
		{code: codes.PermissionDenied},
		{code: codes.Unauthenticated},
	} {
		t.Run("Given a disabled idle timer, when the runtime reports now and ReportIdle returns "+scenario.code.String()+", assert that it reports once and whether the report was accepted", func(t *testing.T) {
			idle := newIdleFixture(t, 0)
			idle.respond(func(int, time.Duration) error { return status.Error(scenario.code, "response") })

			accepted := idle.monitor.ReportNow(t.Context())

			require.Equal(t, scenario.accepted, accepted)
			require.Len(t, idle.reports(), 1)
			require.Equal(t, []string{idle.session}, idle.sessions())
		})
	}

	t.Run("Given a busy session, when the runtime reports now, assert that it retries after a backoff until accepted", func(t *testing.T) {
		idle := newIdleFixture(t, 0)
		idle.respond(func(attempt int, _ time.Duration) error {
			if attempt == 1 {
				return status.Error(codes.FailedPrecondition, "turn active")
			}
			return nil
		})
		accepted := make(chan bool, 1)

		go func() { accepted <- idle.monitor.ReportNow(t.Context()) }()

		require.Eventually(t, func() bool { return idle.clock.pending() == 1 }, 5*time.Second, time.Millisecond)
		idle.clock.Advance(firstIdleReportDelay)
		require.True(t, receive(t, accepted))
		reports := idle.reports()
		require.Len(t, reports, 2)
		require.GreaterOrEqual(t, reports[1]-reports[0], firstIdleReportDelay/2)
	})

	t.Run("Given a retrying report, when its context ends, assert that it stops without the report accepted", func(t *testing.T) {
		idle := newIdleFixture(t, 0)
		idle.respond(func(int, time.Duration) error { return status.Error(codes.Unavailable, "controller restarting") })
		ctx, stop := context.WithCancel(t.Context())
		accepted := make(chan bool, 1)
		go func() { accepted <- idle.monitor.ReportNow(ctx) }()
		require.Eventually(t, func() bool { return idle.clock.pending() == 1 }, 5*time.Second, time.Millisecond)

		stop()

		require.False(t, receive(t, accepted))
		require.Len(t, idle.reports(), 1)
	})

	t.Run("Given an armed idle countdown, when the runtime reports now, assert that the countdown does not report again", func(t *testing.T) {
		idle := newIdleFixture(t, testIdleTimeout)
		idle.monitor.OnReady()

		require.True(t, idle.monitor.ReportNow(t.Context()))

		idle.clock.Advance(time.Hour)
		require.Len(t, idle.reports(), 1)
	})

	t.Run("Given no session identity, when the runtime reports now, assert that it is not accepted and nothing is reported", func(t *testing.T) {
		idle := newIdleFixture(t, 0)
		idle.writeIdentity(nil)

		require.False(t, idle.monitor.ReportNow(t.Context()))

		require.Empty(t, idle.reports())
	})
}

func TestStoreReportIdle(t *testing.T) {
	t.Run("Given a session runtime, when it reports idle, assert that the controller receives its session with actor placeholder auth", func(t *testing.T) {
		var got *runtimev1.TaskStoreServiceReportIdleRequest
		var authorization []string
		store := newReadinessStore(t, &readinessServer{idle: func(ctx context.Context, request *runtimev1.TaskStoreServiceReportIdleRequest) {
			got = request
			md, _ := metadata.FromIncomingContext(ctx)
			authorization = md.Get("authorization")
		}}, nil, nil)
		id, err := store.sessionID()
		require.NoError(t, err)
		require.NoError(t, store.ReportIdle(t.Context(), id))
		require.Equal(t, id, got.GetSessionId())
		require.Equal(t, []string{"Bearer placeholder"}, authorization)
	})
}

const sessionPrefix = "session-"

type idleFixture struct {
	t        *testing.T
	clock    *fakeClock
	identity string
	session  string
	monitor  *IdleMonitor

	mu       sync.Mutex
	calls    []time.Duration
	ids      []string
	response func(context.Context, int, time.Duration) error
}

func newIdleFixture(t *testing.T, timeout time.Duration) *idleFixture {
	t.Helper()
	f := &idleFixture{t: t, clock: &fakeClock{}, identity: filepath.Join(t.TempDir(), "name"), session: uuid.NewString()}
	f.writeIdentity(new(sessionPrefix + f.session))
	store := &Store{identityPath: f.identity}
	f.monitor = newIdleMonitor(timeout, store.sessionID, f.report, f.clock, slog.New(slog.DiscardHandler))
	return f
}

// withStore reports idle for store's runtime identity instead of the fixture's.
func (f *idleFixture) withStore(store *Store) *idleFixture {
	f.t.Helper()
	f.identity = store.identityPath
	id, err := store.sessionID()
	require.NoError(f.t, err)
	f.session = id
	f.monitor = newIdleMonitor(f.monitor.timeout, store.sessionID, f.report, f.clock, slog.New(slog.DiscardHandler))
	return f
}

// writeIdentity replaces the runtime identity file; nil removes it.
func (f *idleFixture) writeIdentity(content *string) {
	f.t.Helper()
	if content == nil {
		require.NoError(f.t, os.RemoveAll(f.identity))
		return
	}
	require.NoError(f.t, os.WriteFile(f.identity, []byte(*content), 0o600))
}

func (f *idleFixture) respond(response func(attempt int, now time.Duration) error) {
	f.response = func(_ context.Context, attempt int, now time.Duration) error { return response(attempt, now) }
}

func (f *idleFixture) respondContext(response func(context.Context) error) {
	f.response = func(ctx context.Context, _ int, _ time.Duration) error { return response(ctx) }
}

func (f *idleFixture) report(ctx context.Context, id string) error {
	now := f.clock.now()
	f.mu.Lock()
	f.calls = append(f.calls, now)
	f.ids = append(f.ids, id)
	attempt, response := len(f.calls), f.response
	f.mu.Unlock()
	if response == nil {
		return nil
	}
	return response(ctx, attempt, now)
}

func (f *idleFixture) reports() []time.Duration {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

func (f *idleFixture) sessions() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.ids)
}

// fakeClock runs due callbacks synchronously, in deadline order, from Advance.
type fakeClock struct {
	mu      sync.Mutex
	elapsed time.Duration
	timers  []*fakeTimer
}

type fakeTimer struct {
	at       time.Duration
	callback func()
	done     bool
}

func (c *fakeClock) AfterFunc(delay time.Duration, callback func()) func() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	timer := &fakeTimer{at: c.elapsed + delay, callback: callback}
	c.timers = append(c.timers, timer)
	return func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		stopped := !timer.done
		timer.done = true
		return stopped
	}
}

func (c *fakeClock) Advance(delay time.Duration) {
	c.mu.Lock()
	target := c.elapsed + delay
	c.mu.Unlock()
	for {
		c.mu.Lock()
		var next *fakeTimer
		for _, timer := range c.timers {
			if !timer.done && timer.at <= target && (next == nil || timer.at < next.at) {
				next = timer
			}
		}
		if next == nil {
			c.elapsed = target
			c.mu.Unlock()
			return
		}
		next.done = true
		c.elapsed = next.at
		c.mu.Unlock()
		next.callback()
	}
}

func (c *fakeClock) now() time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.elapsed
}

func (c *fakeClock) pending() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	count := 0
	for _, timer := range c.timers {
		if !timer.done {
			count++
		}
	}
	return count
}
