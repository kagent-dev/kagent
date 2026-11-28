package a2agateway

import (
	"errors"
	"testing"

	a2atype "github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2asrv"
	"github.com/stretchr/testify/require"

	sessionsvc "github.com/kagent-dev/kagent/go/core/internal/service/session"
)

func newRecoveryTestGateway(t *testing.T, store *gatewayTestStore, runtime *gatewayTestRuntime, automatic bool) a2asrv.RequestHandler {
	t.Helper()
	authorizer := &gatewayTestAuthorizer{}
	interactions := sessionsvc.NewInteractionService(store, gatewayTestAgents{store, authorizer}, newTestSessions(store, authorizer), false, automatic)
	return New(interactions, &gatewayTestDialer{client: gatewayTestClient(t, runtime)}, gatewayTestURL)
}

func TestCancelOfCrashedTurn(t *testing.T) {
	t.Run("Given automatic recovery and a turn whose runtime crashed, when a client cancels it, assert that the failed turn is returned without contacting the runtime", func(t *testing.T) {
		session := gatewayTestSession()
		current := &a2atype.Task{ID: "task", ContextID: session.ContextId, Status: a2atype.TaskStatus{State: a2atype.TaskStateWorking}}
		store := &gatewayTestStore{session: session, task: current}
		store.onRevert = func() { current.Status.State = a2atype.TaskStateFailed }
		runtime := &gatewayTestRuntime{cancelErr: errors.New("crashed runtime cannot be resumed")}

		result, err := newRecoveryTestGateway(t, store, runtime, true).CancelTask(gatewayTestContext(), &a2atype.CancelTaskRequest{ID: current.ID})

		require.NoError(t, err)
		require.Equal(t, a2atype.TaskStateFailed, result.Status.State)
		require.Equal(t, 1, store.reverts)
		require.Zero(t, runtime.cancelCalls)
	})
	for _, scenario := range []struct {
		name      string
		automatic bool
		reverts   int
	}{
		{"Given automatic recovery and a healthy runtime, when a client cancels a turn, assert that the runtime receives the cancellation", true, 1},
		{"Given automatic recovery is disabled, when a client cancels a turn, assert that the runtime receives the cancellation without a revert", false, 0},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			session := gatewayTestSession()
			current := &a2atype.Task{ID: "task", ContextID: session.ContextId, Status: a2atype.TaskStatus{State: a2atype.TaskStateWorking}}
			canceled := &a2atype.Task{ID: "task", ContextID: session.ContextId, Status: a2atype.TaskStatus{State: a2atype.TaskStateCanceled}}
			store := &gatewayTestStore{session: session, task: current}
			runtime := &gatewayTestRuntime{task: canceled}

			_, err := newRecoveryTestGateway(t, store, runtime, scenario.automatic).CancelTask(gatewayTestContext(), &a2atype.CancelTaskRequest{ID: current.ID})

			require.NoError(t, err)
			require.Equal(t, scenario.reverts, store.reverts)
			require.Equal(t, 1, runtime.cancelCalls)
		})
	}
}
