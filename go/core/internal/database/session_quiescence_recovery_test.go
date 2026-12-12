package database

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func TestSessionQuiescenceReconcileAttemptsAndRetire(t *testing.T) {
	t.Run("Given expired leases, when workers take over repeatedly, assert that ReconcileAttempts increments on each takeover and resets on finish", func(t *testing.T) {
		client, session := readySessionFixture(t)
		require.NoError(t, client.ReportSessionIdle(t.Context(), session.Id))

		initial, err := client.ClaimSessionQuiescence(t.Context())
		require.NoError(t, err)
		require.Equal(t, 0, initial.ReconcileAttempts)

		for want := 1; want <= 3; want++ {
			expireQuiescenceLease(t, client, session.Id)
			taken, err := client.ClaimSessionQuiescence(t.Context())
			require.NoError(t, err)
			require.Equal(t, want, taken.ReconcileAttempts)
			require.NotEqual(t, initial.ExecutorID, taken.ExecutorID)
			initial = taken
		}

		require.NoError(t, client.FinishSessionQuiescence(t.Context(), initial, nil))

		require.NoError(t, client.ReportSessionIdle(t.Context(), session.Id))
		fresh, err := client.ClaimSessionQuiescence(t.Context())
		require.NoError(t, err)
		require.Equal(t, 0, fresh.ReconcileAttempts, "a fresh request must start with zero takeover attempts")
	})

	t.Run("Given a claimed suspension, when retired, assert that the request and claim clear and admission reopens", func(t *testing.T) {
		client, _ := readySessionFixture(t)
		session, _ := settledCompletionFixture(t, client)

		work, err := client.ClaimSessionQuiescence(t.Context())
		require.NoError(t, err)
		require.ErrorIs(t, client.ReserveSessionDispatch(t.Context(), session.Id, uuid.New(), ""), ErrDispatchSuspending)

		require.NoError(t, client.RetireSessionQuiescence(t.Context(), work))
		require.Equal(t, quiescenceColumns{}, readQuiescenceColumns(t, client, session.Id))

		_, err = client.ClaimSessionQuiescence(t.Context())
		require.ErrorIs(t, err, ErrNotFound)
		require.NoError(t, client.ReserveSessionDispatch(t.Context(), session.Id, uuid.New(), ""))
	})

	t.Run("Given a claim superseded by lease takeover, when the older executor retires it, assert that ErrNotFound is returned and the active claim remains", func(t *testing.T) {
		client, session := readySessionFixture(t)
		require.NoError(t, client.ReportSessionIdle(t.Context(), session.Id))

		first, err := client.ClaimSessionQuiescence(t.Context())
		require.NoError(t, err)
		expireQuiescenceLease(t, client, session.Id)

		second, err := client.ClaimSessionQuiescence(t.Context())
		require.NoError(t, err)
		require.Equal(t, 1, second.ReconcileAttempts)

		require.ErrorIs(t, client.RetireSessionQuiescence(t.Context(), first), ErrNotFound)
		require.ErrorIs(t, client.ReserveSessionDispatch(t.Context(), session.Id, uuid.New(), ""), ErrDispatchSuspending)

		require.NoError(t, client.RetireSessionQuiescence(t.Context(), second))
		require.NoError(t, client.ReserveSessionDispatch(t.Context(), session.Id, uuid.New(), ""))
	})
}
