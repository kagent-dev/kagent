package upgradetest

import (
	"context"
	"errors"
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
