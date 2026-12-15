package session

import (
	"context"
	"errors"
	"fmt"
	"time"

	"golang.org/x/sync/errgroup"
	"sigs.k8s.io/controller-runtime/pkg/manager"

	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
	"github.com/kagent-dev/kagent/go/core/internal/database"
	"github.com/kagent-dev/kagent/go/pkg/logging"
)

const (
	crashSweepPageSize = 100
	// crashSweepConcurrency bounds the Substrate reads one sweep issues at once.
	crashSweepConcurrency = 8
)

type crashSweepStore interface {
	ListCrashSweepSessions(context.Context, string, int) ([]string, error)
	GetSessionByID(context.Context, string) (*apiv1.Session, error)
}

// CrashSweeper recovers crashed runtimes that no client request reaches. A
// runtime that dies mid-turn leaves its task open, and nothing tells kagent:
// Substrate has no watch, and a client waiting on the task or its push
// notification sends nothing more. Each sweep asks Substrate about every Session
// a crash could leave stuck. For a crashed runtime it fails the interrupted turn
// and publishes its push notification, then restores the runtime; it leaves a
// healthy runtime alone. It also continues recoveries that were admitted but did
// not finish. It runs only with sessions.automaticRecovery.
type CrashSweeper struct {
	store    crashSweepStore
	workflow *ActorWorkflow
	interval time.Duration
}

var _ manager.Runnable = (*CrashSweeper)(nil)
var _ manager.LeaderElectionRunnable = (*CrashSweeper)(nil)
var _ crashSweepStore = (*database.Client)(nil)

func NewCrashSweeper(store crashSweepStore, workflow *ActorWorkflow, interval time.Duration) (*CrashSweeper, error) {
	if interval <= 0 {
		return nil, fmt.Errorf("session automatic recovery interval must be positive")
	}
	return &CrashSweeper{store: store, workflow: workflow, interval: interval}, nil
}

// One replica sweeps, so the Substrate reads are not multiplied by the replica
// count. Admission is idempotent, so an overlap during a leader change is safe.
func (*CrashSweeper) NeedLeaderElection() bool { return true }

func (c *CrashSweeper) Start(ctx context.Context) error {
	ticker := time.NewTicker(c.interval)
	defer ticker.Stop()
	for ctx.Err() == nil {
		c.sweep(ctx)
		select {
		case <-ctx.Done():
		case <-ticker.C:
		}
	}
	return nil
}

// sweep visits every candidate once. It settles all of them before it restores
// any: failing a turn and queueing its push notification is fast, while a restore
// can take as long as a lifecycle operation, so no client waits on another
// Session's restore to learn that its turn failed. A failed Session is logged and
// retried by the next sweep; it never stops the others.
func (c *CrashSweeper) sweep(ctx context.Context) {
	var crashed []string
	var afterID string
	for ctx.Err() == nil {
		ids, err := c.store.ListCrashSweepSessions(ctx, afterID, crashSweepPageSize)
		if err != nil {
			if ctx.Err() == nil {
				logging.FromContext(ctx).ErrorContext(ctx, "list sessions for crash recovery", "error", err)
			}
			break
		}
		admitted := make([]bool, len(ids))
		c.each(ids, func(i int, id string) { admitted[i] = c.settle(ctx, id) })
		for i, id := range ids {
			if admitted[i] {
				crashed = append(crashed, id)
			}
		}
		if len(ids) < crashSweepPageSize {
			break
		}
		afterID = ids[len(ids)-1]
	}
	c.each(crashed, func(_ int, id string) { c.restore(ctx, id) })
}

// each runs visit for every ID, crashSweepConcurrency at a time.
func (*CrashSweeper) each(ids []string, visit func(int, string)) {
	var group errgroup.Group
	group.SetLimit(crashSweepConcurrency)
	for i, id := range ids {
		group.Go(func() error {
			visit(i, id)
			return nil
		})
	}
	_ = group.Wait()
}

// settle fails the open work of a crashed runtime and reports whether its restore
// is due.
func (c *CrashSweeper) settle(ctx context.Context, id string) bool {
	attempt, cancel := context.WithTimeout(ctx, database.RuntimeOperationTimeout)
	defer cancel()
	session, err := c.store.GetSessionByID(attempt, id)
	var admitted bool
	if err == nil {
		admitted, err = c.workflow.settleCrash(attempt, session)
	}
	c.report(ctx, id, err)
	return admitted
}

// restore executes an admitted recovery.
func (c *CrashSweeper) restore(ctx context.Context, id string) {
	attempt, cancel := context.WithTimeout(ctx, database.RuntimeOperationTimeout)
	defer cancel()
	session, err := c.store.GetSessionByID(attempt, id)
	if err == nil {
		_, err = c.workflow.Revert(attempt, session)
	}
	c.report(ctx, id, err)
}

func (c *CrashSweeper) report(ctx context.Context, id string, err error) {
	switch {
	case err == nil, ctx.Err() != nil, errors.Is(err, database.ErrNotFound), errors.Is(err, database.ErrConflict):
		// Shutdown, a deleted Session, or one that another lifecycle operation or
		// attempt owns.
	case errors.Is(err, errRuntimeUnrecoverable):
		logging.FromContext(ctx).WarnContext(ctx, "session runtime is lost", "session_id", id, "error", err)
	default:
		logging.FromContext(ctx).ErrorContext(ctx, "recover crashed session runtime", "session_id", id, "error", err)
	}
}
