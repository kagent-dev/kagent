package session

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
	ateapipb "go.ate.dev/substrate/api/ateapi/v1"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
	"github.com/kagent-dev/kagent/go/core/internal/database"
	"github.com/kagent-dev/kagent/go/core/internal/substrate"
	"github.com/kagent-dev/kagent/go/pkg/telemetry/conv"
	"github.com/kagent-dev/kagent/go/pkg/telemetry/telemetrytest"
)

const (
	resumeTestSession  = "6f1c1a54-6a0c-4b8e-8f43-1f1b5d1c9e01"
	resumeTestAtespace = "team-a"
	resumeTestTemplate = "assistant"
	resumeTestUID      = "actor-uid"
)

func TestResumeRecovery(t *testing.T) {
	for _, scenario := range []struct {
		name        string
		state       ateapipb.ActorState
		uid         string
		missing     bool
		deleted     bool
		wantResumes int
	}{
		{name: "the recorded actor is RESUMING", state: ateapipb.ActorState_ACTOR_STATE_RESUMING, wantResumes: 1},
		{name: "the actor is already RUNNING", state: ateapipb.ActorState_ACTOR_STATE_RUNNING},
		{name: "the actor is SUSPENDED", state: ateapipb.ActorState_ACTOR_STATE_SUSPENDED},
		{name: "a replacement actor is RESUMING", state: ateapipb.ActorState_ACTOR_STATE_RESUMING, uid: "replacement"},
		{name: "the actor is missing", missing: true},
		{name: "the session was deleted", deleted: true},
	} {
		t.Run("Given "+scenario.name+", when an interrupted delivery queues recovery, assert that only the same RESUMING actor is resumed", func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				actors := newResumeTestActors(scenario.state)
				if scenario.uid != "" {
					actors.uid = scenario.uid
				}
				actors.missing = scenario.missing
				fixture := newResumeFixture(t, actors)
				fixture.store.deleted = scenario.deleted

				fixture.workflow.QueueResumeRecovery(t.Context(), resumeTestSession)
				fixture.waitIdle(t)

				require.Equal(t, scenario.wantResumes, actors.resumeCalls())
				require.Zero(t, fixture.drops(t, conv.KagentSessionResumeDropReasonRetryBudgetExhausted))
			})
		})
	}

	t.Run("Given a RESUMING actor, when recovery resumes it, assert that the attempt has the 60s resume budget", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			actors := newResumeTestActors(ateapipb.ActorState_ACTOR_STATE_RESUMING)
			fixture := newResumeFixture(t, actors)

			fixture.workflow.QueueResumeRecovery(t.Context(), resumeTestSession)
			fixture.waitIdle(t)

			require.Equal(t, resumeRecoveryAttemptTimeout, actors.resumeBudget())
		})
	})

	t.Run("Given a resume that keeps failing, when recovery retries, assert that it stops within the 2m budget and counts the drop", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			actors := newResumeTestActors(ateapipb.ActorState_ACTOR_STATE_RESUMING)
			actors.resumeErr = status.Error(codes.Unavailable, "router busy")
			fixture := newResumeFixture(t, actors)
			started := time.Now()

			fixture.workflow.QueueResumeRecovery(t.Context(), resumeTestSession)
			fixture.waitIdle(t)

			require.Greater(t, actors.resumeCalls(), 3, "retries use capped exponential backoff")
			require.LessOrEqual(t, time.Since(started), resumeRecoveryBudget)
			require.Equal(t, int64(1), fixture.drops(t, conv.KagentSessionResumeDropReasonRetryBudgetExhausted))
			require.Zero(t, fixture.workflow.resumeRecoveryPending())
		})
	})

	t.Run("Given a failed resume, when the actor then leaves RESUMING, assert that recovery stops without another resume", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			actors := newResumeTestActors(ateapipb.ActorState_ACTOR_STATE_RESUMING)
			actors.resumeErr = errors.New("router timeout")
			actors.afterResume = func() { actors.setState(ateapipb.ActorState_ACTOR_STATE_RUNNING) }
			fixture := newResumeFixture(t, actors)

			fixture.workflow.QueueResumeRecovery(t.Context(), resumeTestSession)
			fixture.waitIdle(t)

			require.Equal(t, 1, actors.resumeCalls())
			require.Zero(t, fixture.drops(t, conv.KagentSessionResumeDropReasonRetryBudgetExhausted))
		})
	})

	t.Run("Given a session already queued for recovery, when more deliveries fail for the same session, assert that they coalesce without duplicate resumes or queue drops", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			started := make(chan struct{})
			release := make(chan struct{})
			actors := newResumeTestActors(ateapipb.ActorState_ACTOR_STATE_RESUMING)
			actors.onResume = func(context.Context) {
				close(started)
				<-release
			}
			fixture := newResumeFixture(t, actors)

			fixture.workflow.QueueResumeRecovery(t.Context(), resumeTestSession)
			<-started
			for range resumeRecoveryQueueSize + 5 {
				fixture.workflow.QueueResumeRecovery(t.Context(), resumeTestSession)
			}
			require.Equal(t, 1, fixture.workflow.resumeRecoveryPending())
			require.Zero(t, fixture.drops(t, conv.KagentSessionResumeDropReasonQueueFull))

			close(release)
			fixture.waitIdle(t)
			require.Equal(t, 1, actors.resumeCalls())
		})
	})

	t.Run("Given an in-flight resume attempt, when the worker shuts down, assert that it cancels and waits for the attempt to finish", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			started := make(chan struct{})
			attemptDone := make(chan struct{})
			actors := newResumeTestActors(ateapipb.ActorState_ACTOR_STATE_RESUMING)
			actors.onResume = func(ctx context.Context) {
				close(started)
				<-ctx.Done()
				close(attemptDone)
			}
			store := &resumeTestStore{}
			workflow := NewActorWorkflow(store, actors, make(chan struct{}, 1), nil, time.Minute, nil)
			ctx, cancel := context.WithCancel(t.Context())
			workerDone := make(chan struct{})
			go func() {
				defer close(workerDone)
				workflow.runResumeRecoveries(ctx)
			}()

			workflow.QueueResumeRecovery(t.Context(), resumeTestSession)
			<-started
			cancel()
			<-workerDone

			select {
			case <-attemptDone:
			default:
				t.Fatal("runResumeRecoveries returned before in-flight attempt exited")
			}
			require.Zero(t, workflow.resumeRecoveryPending())
		})
	})

	for _, operation := range []apiv1.RuntimeOperation{
		apiv1.RuntimeOperation_RUNTIME_OPERATION_DELETE,
		apiv1.RuntimeOperation_RUNTIME_OPERATION_SUSPEND,
		apiv1.RuntimeOperation_RUNTIME_OPERATION_REVERT,
	} {
		t.Run("Given a pending "+operation.String()+", when recovery is queued, assert that it never resumes the actor", func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				actors := newResumeTestActors(ateapipb.ActorState_ACTOR_STATE_RESUMING)
				fixture := newResumeFixture(t, actors)
				fixture.store.startOperation(operation)

				fixture.workflow.QueueResumeRecovery(t.Context(), resumeTestSession)
				fixture.waitIdle(t)

				require.Zero(t, actors.resumeCalls())
				require.Zero(t, fixture.drops(t, conv.KagentSessionResumeDropReasonRetryBudgetExhausted), "yielding is not abandonment")
			})
		})
	}

	t.Run("Given an in-flight resume, when the user deletes the session, assert that recovery cancels the resume within the recheck interval and stops", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			actors := newResumeTestActors(ateapipb.ActorState_ACTOR_STATE_RESUMING)
			fixture := newResumeFixture(t, actors)
			canceledAfter := make(chan time.Duration, 1)
			actors.onResume = func(ctx context.Context) {
				started := time.Now()
				fixture.store.startOperation(apiv1.RuntimeOperation_RUNTIME_OPERATION_DELETE)
				<-ctx.Done()
				canceledAfter <- time.Since(started)
			}

			fixture.workflow.QueueResumeRecovery(t.Context(), resumeTestSession)
			fixture.waitIdle(t)

			require.LessOrEqual(t, <-canceledAfter, resumeRecoveryLifecycleCheck, "the delete must not wait for the 60s attempt")
			require.Equal(t, 1, actors.resumeCalls(), "recovery must not retry after yielding")
			require.Zero(t, fixture.drops(t, conv.KagentSessionResumeDropReasonRetryBudgetExhausted))
		})
	})

	t.Run("Given a live send dispatch, when recovery is queued, assert that it leaves the resume to the send", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			actors := newResumeTestActors(ateapipb.ActorState_ACTOR_STATE_RESUMING)
			fixture := newResumeFixture(t, actors)
			fixture.store.reserveDispatch()

			fixture.workflow.QueueResumeRecovery(t.Context(), resumeTestSession)
			fixture.waitIdle(t)

			require.Zero(t, actors.resumeCalls())
			require.Zero(t, fixture.drops(t, conv.KagentSessionResumeDropReasonRetryBudgetExhausted))
		})
	})

	t.Run("Given an in-flight resume, when the user retries the send, assert that recovery cancels its resume and stops", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			actors := newResumeTestActors(ateapipb.ActorState_ACTOR_STATE_RESUMING)
			fixture := newResumeFixture(t, actors)
			actors.onResume = func(ctx context.Context) {
				fixture.store.reserveDispatch()
				<-ctx.Done()
			}

			fixture.workflow.QueueResumeRecovery(t.Context(), resumeTestSession)
			fixture.waitIdle(t)

			require.Equal(t, 1, actors.resumeCalls(), "recovery must not retry after the send takes over")
		})
	})

	t.Run("Given recovery yielding to a retried send, when that send also fails before recovery finishes, assert that recovery runs again and resumes the actor", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			actors := newResumeTestActors(ateapipb.ActorState_ACTOR_STATE_RESUMING)
			fixture := newResumeFixture(t, actors)
			first := true
			actors.onResume = func(ctx context.Context) {
				if !first {
					return
				}
				first = false
				fixture.store.reserveDispatch()
				<-ctx.Done()
				// The retried send fails and is revoked while recovery is still tracked.
				fixture.store.revokeDispatch()
				fixture.workflow.QueueResumeRecovery(t.Context(), resumeTestSession)
			}

			fixture.workflow.QueueResumeRecovery(t.Context(), resumeTestSession)
			fixture.waitIdle(t)

			require.Equal(t, 2, actors.resumeCalls())
			require.Equal(t, ateapipb.ActorState_ACTOR_STATE_RUNNING, actors.currentState())
			require.Zero(t, fixture.drops(t, conv.KagentSessionResumeDropReasonQueueFull))
		})
	})

	t.Run("Given an in-flight resume, when the session cannot be read, assert that the resume continues", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			actors := newResumeTestActors(ateapipb.ActorState_ACTOR_STATE_RESUMING)
			fixture := newResumeFixture(t, actors)
			actors.onResume = func(context.Context) {
				fixture.store.failReads(errors.New("database unavailable"))
				time.Sleep(5 * resumeRecoveryLifecycleCheck)
			}

			fixture.workflow.QueueResumeRecovery(t.Context(), resumeTestSession)
			fixture.waitIdle(t)

			require.Equal(t, 1, actors.resumeCalls())
			require.Equal(t, ateapipb.ActorState_ACTOR_STATE_RUNNING, actors.currentState(), "a failed recheck must not cancel the resume")
		})
	})

	t.Run("Given busy attempt slots, when a recovery waits longer than its budget for one, assert that it still resumes the actor with a full attempt", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			actors := newResumeTestActors(ateapipb.ActorState_ACTOR_STATE_RESUMING)
			fixture := newResumeFixture(t, actors)
			slots := make(chan struct{}, 1)
			slots <- struct{}{}
			done := make(chan struct{})
			go func() {
				defer close(done)
				fixture.workflow.recoverResume(t.Context(), resumeTestSession, slots)
			}()
			time.Sleep(2 * resumeRecoveryBudget)
			require.Zero(t, actors.resumeCalls(), "the recovery must wait for a slot")

			<-slots
			<-done

			require.Equal(t, 1, actors.resumeCalls())
			require.Equal(t, resumeRecoveryAttemptTimeout, actors.resumeBudget())
			require.Zero(t, fixture.drops(t, conv.KagentSessionResumeDropReasonRetryBudgetExhausted))
		})
	})

	t.Run("Given a full recovery queue, when another session delivery fails, assert that it is dropped and counted", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			fixture := newResumeFixture(t, newResumeTestActors(ateapipb.ActorState_ACTOR_STATE_RUNNING))
			fixture.workflow.resumeMu.Lock()
			for i := range resumeRecoveryQueueSize {
				fixture.workflow.resumePending[fmt.Sprintf("existing-%d", i)] = false
			}
			fixture.workflow.resumeMu.Unlock()

			fixture.workflow.QueueResumeRecovery(t.Context(), resumeTestSession)

			require.Equal(t, int64(1), fixture.drops(t, conv.KagentSessionResumeDropReasonQueueFull))
			require.Equal(t, resumeRecoveryQueueSize, fixture.workflow.resumeRecoveryPending())
		})
	})
}

type resumeFixture struct {
	workflow *ActorWorkflow
	store    *resumeTestStore
	reader   *sdkmetric.ManualReader
}

func newResumeFixture(t *testing.T, actors *resumeTestActors) *resumeFixture {
	t.Helper()
	reader := sdkmetric.NewManualReader()
	provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	t.Cleanup(func() { require.NoError(t, provider.Shutdown(context.Background())) })
	store := &resumeTestStore{}
	workflow := NewActorWorkflow(store, actors, make(chan struct{}, 1), nil, time.Minute, provider)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		workflow.runResumeRecoveries(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	return &resumeFixture{workflow: workflow, store: store, reader: reader}
}

// waitIdle lets the bubble's fake clock run every queued recovery to completion.
func (f *resumeFixture) waitIdle(t *testing.T) {
	t.Helper()
	for f.workflow.resumeRecoveryPending() != 0 {
		time.Sleep(time.Second)
		synctest.Wait()
	}
}

func (f *resumeFixture) drops(t *testing.T, reason string) int64 {
	t.Helper()
	data := telemetrytest.Collect(t, f.reader)
	for _, scope := range data.ScopeMetrics {
		for _, sample := range scope.Metrics {
			if sample.Name != conv.KagentSessionResumeAbandoned {
				continue
			}
			for _, point := range sample.Data.(metricdata.Sum[int64]).DataPoints {
				if value, _ := point.Attributes.Value(conv.KagentSessionResumeDropReasonKey); value.AsString() == reason {
					return point.Value
				}
			}
		}
	}
	return 0
}

type resumeTestStore struct {
	workflowStore
	deleted bool

	mu        sync.Mutex
	operation apiv1.RuntimeOperation
	dispatch  bool
	readErr   error
}

// startOperation records a lifecycle operation, as BeginSessionOperation does.
func (s *resumeTestStore) startOperation(operation apiv1.RuntimeOperation) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.operation = operation
}

func (s *resumeTestStore) failReads(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.readErr = err
}

func (s *resumeTestStore) ResumeRecoveryYields(_ context.Context, _, actorUID string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.readErr != nil {
		return false, s.readErr
	}
	operation := s.operation
	if operation == apiv1.RuntimeOperation_RUNTIME_OPERATION_UNSPECIFIED {
		operation = apiv1.RuntimeOperation_RUNTIME_OPERATION_NONE
	}
	return s.deleted || actorUID != resumeTestUID || s.dispatch || operation != apiv1.RuntimeOperation_RUNTIME_OPERATION_NONE, nil
}

// reserveDispatch records a live send dispatch, as ReserveSessionDispatch does.
func (s *resumeTestStore) reserveDispatch() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.dispatch = true
}

// revokeDispatch ends the live send dispatch, as RevokeSessionDispatch does.
func (s *resumeTestStore) revokeDispatch() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.dispatch = false
}

func (s *resumeTestStore) GetSessionGeneration(_ context.Context, id string) (*database.SessionGeneration, error) {
	if s.deleted {
		return nil, database.ErrNotFound
	}
	return &database.SessionGeneration{SessionID: id, ActorUID: resumeTestUID, TemplateAtespace: resumeTestAtespace, TemplateName: resumeTestTemplate}, nil
}

type resumeTestActors struct {
	actorClient
	mu          sync.Mutex
	state       ateapipb.ActorState
	uid         string
	missing     bool
	resumeErr   error
	onResume    func(context.Context)
	afterResume func()
	resumes     int
	budget      time.Duration
}

func newResumeTestActors(state ateapipb.ActorState) *resumeTestActors {
	return &resumeTestActors{state: state, uid: resumeTestUID}
}

func (a *resumeTestActors) actor() *ateapipb.Actor {
	return &ateapipb.Actor{
		Metadata:      &ateapipb.ResourceMetadata{Atespace: resumeTestAtespace, Name: substrate.ActorName(resumeTestSession), Uid: a.uid},
		ActorTemplate: &ateapipb.ObjectRef{Atespace: resumeTestAtespace, Name: resumeTestTemplate},
		Status:        &ateapipb.ActorStatus{State: a.state},
	}
}

func (a *resumeTestActors) GetActor(context.Context, string, string) (*ateapipb.Actor, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.missing {
		return nil, status.Error(codes.NotFound, "actor not found")
	}
	return a.actor(), nil
}

func (a *resumeTestActors) ResumeActor(ctx context.Context, _, _ string) (*ateapipb.Actor, error) {
	a.mu.Lock()
	a.resumes++
	deadline, _ := ctx.Deadline()
	a.budget = time.Until(deadline)
	err, onResume, after := a.resumeErr, a.onResume, a.afterResume
	a.mu.Unlock()
	if onResume != nil {
		onResume(ctx)
	}
	a.mu.Lock()
	if err == nil && ctx.Err() == nil {
		a.state = ateapipb.ActorState_ACTOR_STATE_RUNNING
	}
	actor := a.actor()
	a.mu.Unlock()
	if after != nil {
		after()
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		return nil, err
	}
	return actor, nil
}

func (a *resumeTestActors) currentState() ateapipb.ActorState {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.state
}

func (a *resumeTestActors) setState(state ateapipb.ActorState) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.state = state
}

func (a *resumeTestActors) resumeCalls() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.resumes
}

func (a *resumeTestActors) resumeBudget() time.Duration {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.budget
}
