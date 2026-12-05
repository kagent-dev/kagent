package database

import (
	"fmt"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
)

const testRequestLimit = 20

func TestAddBlockerReportDeduplication(t *testing.T) {
	t.Run("Given no access request, when a session reports a key, assert that one access request holds the report's text", func(t *testing.T) {
		db := setupTestDB(t)
		session := reportingSession(t, db)
		result, err := NewClient(db, "public").AddBlockerReport(t.Context(), blockedReport(session, "https://api.github.com:443"), testRequestLimit)
		require.NoError(t, err)
		require.Equal(t, &AccessRequest{ID: result.ID, Kind: "egress", Key: "https://api.github.com:443"}, result)
		require.Equal(t, []storedAccessRequest{{SessionID: session, Kind: "egress", Key: "https://api.github.com:443", Target: "https://api.github.com:443", Reason: "reason"}}, readAccessRequests(t, db))
	})
	t.Run("Given a session's access request, when the session reports the key again, assert that it joins the request and keeps the first text", func(t *testing.T) {
		db := setupTestDB(t)
		client := NewClient(db, "public")
		session := reportingSession(t, db)
		first, err := client.AddBlockerReport(t.Context(), blockedReport(session, "key"), testRequestLimit)
		require.NoError(t, err)
		again := blockedReport(session, "key")
		again.Target, again.Reason = "later target", "later reason"
		second, err := client.AddBlockerReport(t.Context(), again, testRequestLimit)
		require.NoError(t, err)
		require.Equal(t, first, second)
		require.Equal(t, []storedAccessRequest{{SessionID: session, Kind: "egress", Key: "key", Target: "key", Reason: "reason"}}, readAccessRequests(t, db))
	})
	t.Run("Given a session's access request, when another session of the Agent reports the same key, assert that it opens its own request", func(t *testing.T) {
		db := setupTestDB(t)
		client := NewClient(db, "public")
		first, err := client.AddBlockerReport(t.Context(), blockedReport(reportingSession(t, db), "key"), testRequestLimit)
		require.NoError(t, err)
		second, err := client.AddBlockerReport(t.Context(), blockedReport(reportingSession(t, db), "key"), testRequestLimit)
		require.NoError(t, err)
		require.NotEqual(t, first.ID, second.ID)
		require.Len(t, readAccessRequests(t, db), 2)
	})
	t.Run("Given no access request, when one session reports the same key concurrently, assert that every report joins one request", func(t *testing.T) {
		db := setupTestDB(t)
		client := NewClient(db, "public")
		session := reportingSession(t, db)
		ids := make(chan string, 10)
		var wg sync.WaitGroup
		for range 10 {
			wg.Go(func() {
				result, err := client.AddBlockerReport(t.Context(), blockedReport(session, "key"), testRequestLimit)
				if assert.NoError(t, err) {
					ids <- result.ID
				}
			})
		}
		wg.Wait()
		close(ids)
		first := <-ids
		for id := range ids {
			require.Equal(t, first, id)
		}
		require.Len(t, readAccessRequests(t, db), 1)
	})
	t.Run("Given no session row, when a report arrives for it, assert that it fails as not found and stores nothing", func(t *testing.T) {
		db := setupTestDB(t)
		_, err := NewClient(db, "public").AddBlockerReport(t.Context(), blockedReport(uuid.NewString(), "key"), testRequestLimit)
		require.ErrorIs(t, err, ErrNotFound)
		require.Empty(t, readAccessRequests(t, db))
	})
	t.Run("Given a deleted session, when a report arrives for it, assert that it fails as not found and stores nothing", func(t *testing.T) {
		db := setupTestDB(t)
		session := reportingSession(t, db)
		_, err := db.Exec(t.Context(), `UPDATE runtime_instance SET state = 'RUNTIME_STATE_DELETED' WHERE id = $1`, session)
		require.NoError(t, err)
		_, err = NewClient(db, "public").AddBlockerReport(t.Context(), blockedReport(session, "key"), testRequestLimit)
		require.ErrorIs(t, err, ErrNotFound)
		require.Empty(t, readAccessRequests(t, db))
	})
}

func TestAddBlockerReportSessionLimit(t *testing.T) {
	t.Run("Given a session at its access request limit, when it reports a new key, assert that it is refused and a report on an existing key is not", func(t *testing.T) {
		db := setupTestDB(t)
		client := NewClient(db, "public")
		session := reportingSession(t, db)
		for i := range 3 {
			_, err := client.AddBlockerReport(t.Context(), blockedReport(session, fmt.Sprint(i)), 3)
			require.NoError(t, err)
		}
		_, err := client.AddBlockerReport(t.Context(), blockedReport(session, "new"), 3)
		require.ErrorIs(t, err, ErrAccessRequestLimit)
		require.Len(t, readAccessRequests(t, db), 3)
		_, err = client.AddBlockerReport(t.Context(), blockedReport(session, "0"), 3)
		require.NoError(t, err)
		_, err = client.AddBlockerReport(t.Context(), blockedReport(reportingSession(t, db), "new"), 3)
		require.NoError(t, err, "the limit is per session")
	})
	t.Run("Given one session, when it reports many new keys concurrently, assert that it opens exactly its limit", func(t *testing.T) {
		db := setupTestDB(t)
		client := NewClient(db, "public")
		session := reportingSession(t, db)
		var wg sync.WaitGroup
		for i := range 12 {
			wg.Go(func() {
				if _, err := client.AddBlockerReport(t.Context(), blockedReport(session, fmt.Sprint(i)), 5); err != nil {
					assert.ErrorIs(t, err, ErrAccessRequestLimit)
				}
			})
		}
		wg.Wait()
		require.Len(t, readAccessRequests(t, db), 5)
	})
}

func TestAccessRequestLifetime(t *testing.T) {
	t.Run("Given a session with an access request, when the session is deleted, assert that the request and its text are removed", func(t *testing.T) {
		client, session := deletionSessionFixture(t)
		kept := reportingSession(t, client.db)
		for _, id := range []string{session.Id, kept} {
			_, err := client.AddBlockerReport(t.Context(), blockedReport(id, "key"), testRequestLimit)
			require.NoError(t, err)
		}
		operation, err := client.BeginSessionOperation(t.Context(), session.Id, apiv1.RuntimeOperation_RUNTIME_OPERATION_DELETE, true)
		require.NoError(t, err)
		finishAdmittedDeletion(t, client, operation)
		remaining := readAccessRequests(t, client.db)
		require.Len(t, remaining, 1)
		require.Equal(t, kept, remaining[0].SessionID, "another session's request stays")
	})
}

func TestAccessRequestConstraints(t *testing.T) {
	db := setupTestDB(t)
	session := reportingSession(t, db)
	insert := `INSERT INTO access_request (id, session_id, kind, key, target, reason) VALUES (gen_random_uuid(), $1, $2, $3, 'target', 'reason')`
	_, err := db.Exec(t.Context(), insert, session, "egress", "key")
	require.NoError(t, err)
	scenarios := []struct {
		name               string
		session, kind, key string
	}{
		{"a second access request for the session's key", session, "egress", "key"},
		{"an unknown session", uuid.NewString(), "egress", "other"},
		{"an empty kind", session, "", "other"},
		{"an empty key", session, "egress", ""},
	}
	for _, s := range scenarios {
		t.Run("Given an access request, when inserting "+s.name+", assert that the insert fails", func(t *testing.T) {
			_, err := db.Exec(t.Context(), insert, s.session, s.kind, s.key)
			require.Error(t, err)
		})
	}
}

func reportingSession(t *testing.T, db dbExecutor) string {
	t.Helper()
	id := uuid.NewString()
	insertReadySessionFixture(t, db, id, uuid.NewString(), []byte{})
	return id
}

func blockedReport(session, key string) BlockerReport {
	return BlockerReport{SessionID: session, Kind: "egress", Key: key, Target: key, Reason: "reason"}
}

type storedAccessRequest struct {
	SessionID, Kind, Key, Target, Reason string
}

func readAccessRequests(t *testing.T, db dbExecutor) []storedAccessRequest {
	t.Helper()
	rows, err := queryMany(t.Context(), db, `
        SELECT session_id::text AS session_id, kind, key, target, reason FROM access_request ORDER BY id
    `, pgx.RowToStructByName[storedAccessRequest])
	require.NoError(t, err)
	return rows
}

func TestGetAccessRequest(t *testing.T) {
	client := NewClient(setupTestDB(t), "public")
	ctx := t.Context()
	sessionFixture(t, client, ctx, "team-a", "revision", "assistant", "kagent")
	session, _, err := client.CreateSession(ctx, newSessionRequest(uuid.NewString(), "assistant", "kagent", "name"), "request")
	require.NoError(t, err)
	opened, err := client.AddBlockerReport(ctx, blockedReport(session.Id, "https://api.github.com:443"), testRequestLimit)
	require.NoError(t, err)
	t.Run("Given alice's session has an access request, when alice reads it, assert that it holds the report's text and the session's Agent", func(t *testing.T) {
		got, err := client.GetAccessRequest(ctx, opened.ID, "alice")
		require.NoError(t, err)
		require.Equal(t, &StoredAccessRequest{
			AccessRequest: AccessRequest{ID: opened.ID, Kind: "egress", Key: "https://api.github.com:443"},
			SessionID:     session.Id, Target: "https://api.github.com:443", Reason: "reason",
			AgentNamespace: "team-a", AgentName: "assistant",
		}, got)
	})
	t.Run("Given alice's session has an access request, when bob reads it, assert that it is not found", func(t *testing.T) {
		_, err := client.GetAccessRequest(ctx, opened.ID, "bob")
		require.ErrorIs(t, err, ErrNotFound)
	})
	t.Run("Given no access request, when alice reads one, assert that it is not found", func(t *testing.T) {
		_, err := client.GetAccessRequest(ctx, uuid.NewString(), "alice")
		require.ErrorIs(t, err, ErrNotFound)
	})
	t.Run("Given alice's session is deleted, when alice reads its access request, assert that it is not found", func(t *testing.T) {
		require.NoError(t, deleteSession(ctx, client, session.Id))
		_, err := client.GetAccessRequest(ctx, opened.ID, "alice")
		require.ErrorIs(t, err, ErrNotFound)
	})
}
