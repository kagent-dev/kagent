package upgradetest

import (
	"context"
	"fmt"
	"sync"
	"time"
)

// probe sends one request at a fixed interval until stopped and records every
// failure. Requests run one at a time, so a slow response delays the next one.
type probe struct {
	stop     context.CancelFunc
	done     chan struct{}
	mu       sync.Mutex
	sent     int
	failures []string
}

// startProbe calls request every interval, each with its own timeout.
func startProbe(ctx context.Context, interval, timeout time.Duration, request func(context.Context) error) *probe {
	ctx, cancel := context.WithCancel(ctx)
	p := &probe{stop: cancel, done: make(chan struct{})}
	go func() {
		defer close(p.done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
			requestCtx, cancel := context.WithTimeout(ctx, timeout)
			started := time.Now()
			err := request(requestCtx)
			cancel()
			if ctx.Err() != nil {
				// Stopping cancels the request in flight; it is not a failure.
				return
			}
			p.mu.Lock()
			p.sent++
			if err != nil {
				p.failures = append(p.failures, fmt.Sprintf("%s: %v", started.Format(time.RFC3339Nano), err))
			}
			p.mu.Unlock()
		}
	}()
	return p
}

// finish stops the probe and returns the number of requests and each failure.
func (p *probe) finish() (int, []string) {
	p.stop()
	<-p.done
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.sent, p.failures
}
