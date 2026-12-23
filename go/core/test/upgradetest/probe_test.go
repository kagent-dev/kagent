package upgradetest

import (
	"context"
	"errors"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestProbe(t *testing.T) {
	t.Run("Given a server that fails every third request, when the probe finishes, assert that it reports each failure", func(t *testing.T) {
		var calls atomic.Int32
		p := startProbe(t.Context(), time.Millisecond, time.Second, func(context.Context) error {
			if calls.Add(1)%3 == 0 {
				return errors.New("unavailable")
			}
			return nil
		})
		// Requests run one at a time, so the tenth call starts only after the
		// probe records the ninth. Stopping drops only the request in flight.
		require.Eventually(t, func() bool { return calls.Load() >= 10 }, 5*time.Second, time.Millisecond)
		sent, failures := p.finish()
		require.GreaterOrEqual(t, sent, 9)
		require.Len(t, failures, sent/3)
		require.Contains(t, failures[0], "unavailable")
	})
	t.Run("Given a request in flight, when the probe finishes, assert that the canceled request is not a failure", func(t *testing.T) {
		started := make(chan struct{})
		p := startProbe(t.Context(), time.Millisecond, time.Minute, func(ctx context.Context) error {
			close(started)
			<-ctx.Done()
			return ctx.Err()
		})
		<-started
		sent, failures := p.finish()
		require.Zero(t, sent)
		require.Empty(t, failures)
	})
}

func TestRestartsSince(t *testing.T) {
	t.Run("Given a pod that restarted during the install, when the upgrade adds none, assert that it reports no restart", func(t *testing.T) {
		require.Equal(t, map[string]int32{"old": 0, "new": 2}, restartsSince(map[string]int32{"old": 1}, map[string]int32{"old": 1, "new": 2}))
	})
}

func TestConnect(t *testing.T) {
	t.Run("Given a listening controller, when the probe connects, assert that it records no redial", func(t *testing.T) {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, err)
		t.Cleanup(func() { _ = listener.Close() })
		var retries probeRetries

		tcp, err := connect(t.Context(), listener.Addr().String(), &retries)

		require.NoError(t, err)
		_ = tcp.Close()
		require.Empty(t, retries.log)
		require.Zero(t, retries.redial)
	})
	t.Run("Given a controller that starts listening after the first attempt fails, when the probe connects, assert that it redials and records the time", func(t *testing.T) {
		target := refusedTarget(t)
		type listened struct {
			listener net.Listener
			err      error
		}
		listening := make(chan listened, 1)
		go func() {
			time.Sleep(500 * time.Millisecond)
			listener, err := net.Listen("tcp", target)
			listening <- listened{listener, err}
		}()
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		var retries probeRetries

		tcp, err := connect(ctx, target, &retries)

		started := <-listening
		require.NoError(t, started.err)
		t.Cleanup(func() { _ = started.listener.Close() })
		require.NoError(t, err)
		_ = tcp.Close()
		require.Len(t, retries.log, 1)
		require.Contains(t, retries.log[0], "connection refused")
		require.GreaterOrEqual(t, retries.redial, time.Second)
	})
	t.Run("Given a probe that stopped, when the first dial fails, assert that it records no redial", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		var retries probeRetries

		_, err := connect(ctx, refusedTarget(t), &retries)

		require.ErrorIs(t, err, context.Canceled)
		require.Empty(t, retries.log)
		require.Zero(t, retries.redial)
	})
	t.Run("Given a controller that refuses every connection, when the request times out, assert that connect fails and records the time", func(t *testing.T) {
		target := refusedTarget(t)
		ctx, cancel := context.WithTimeout(t.Context(), 1500*time.Millisecond)
		defer cancel()
		var retries probeRetries

		_, err := connect(ctx, target, &retries)

		require.ErrorContains(t, err, "connect until the request timed out")
		require.Len(t, retries.log, 1)
		require.GreaterOrEqual(t, retries.redial, time.Second)
	})
}

// refusedTarget returns a local address that nothing listens on.
func refusedTarget(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	target := listener.Addr().String()
	require.NoError(t, listener.Close())
	return target
}
