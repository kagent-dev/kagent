package database

import (
	"fmt"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var testReportLimits = ReportLimits{Open: 20, Total: 200}

func TestAddBlockerReportDeduplication(t *testing.T) {
	t.Run("Given no access request, when a session reports, assert that one access request holds the report", func(t *testing.T) {
		db := setupTestDB(t)
		client := NewClient(db, "public")
		result, err := client.AddBlockerReport(t.Context(), claimedReport(reportingSession(t, db), "https://api.github.com:443"), testReportLimits)
		require.NoError(t, err)
		require.Equal(t, &AccessRequest{ID: result.ID, AgentNamespace: "team-a", AgentName: "agent", Kind: "egress", Key: "https://api.github.com:443"}, result)
		require.Equal(t, 1, reportCount(t, db, result.ID))
	})
	t.Run("Given an access request, when another session reports the same key, assert that the access request holds both reports", func(t *testing.T) {
		db := setupTestDB(t)
		client := NewClient(db, "public")
		first, err := client.AddBlockerReport(t.Context(), claimedReport(reportingSession(t, db), "key"), testReportLimits)
		require.NoError(t, err)
		second, err := client.AddBlockerReport(t.Context(), claimedReport(reportingSession(t, db), "key"), testReportLimits)
		require.NoError(t, err)
		require.Equal(t, first.ID, second.ID)
		require.Equal(t, 2, reportCount(t, db, first.ID))
	})
	t.Run("Given an access request, when a recreated Agent with the same name reports the same key, assert that it opens its own request", func(t *testing.T) {
		db := setupTestDB(t)
		client := NewClient(db, "public")
		first, err := client.AddBlockerReport(t.Context(), claimedReport(reportingSession(t, db), "key"), testReportLimits)
		require.NoError(t, err)
		recreated := claimedReport(reportingSession(t, db), "key")
		recreated.AgentUID = "recreated-agent-uid"
		second, err := client.AddBlockerReport(t.Context(), recreated, testReportLimits)
		require.NoError(t, err)
		require.NotEqual(t, first.ID, second.ID)
		require.Equal(t, 1, reportCount(t, db, first.ID))
	})
	t.Run("Given no handler claimed a report, when a session reports it, assert that the report is stored without an access request", func(t *testing.T) {
		db := setupTestDB(t)
		client := NewClient(db, "public")
		session := reportingSession(t, db)
		result, err := client.AddBlockerReport(t.Context(), unclaimedReport(session), testReportLimits)
		require.NoError(t, err)
		require.Nil(t, result)
		require.EqualValues(t, 0, countRows(t, db, `SELECT count(*) FROM access_request`))
		require.EqualValues(t, 1, countRows(t, db, `SELECT count(*) FROM blocker_report WHERE access_request_id IS NULL AND session_id = $1`, session))
	})
	t.Run("Given a session, when it reports, assert that its target, action, error, and reason are stored", func(t *testing.T) {
		db := setupTestDB(t)
		session := reportingSession(t, db)
		_, err := NewClient(db, "public").AddBlockerReport(t.Context(), unclaimedReport(session), testReportLimits)
		require.NoError(t, err)
		stored, err := queryOne(t.Context(), db, `SELECT target, action, error, reason FROM blocker_report WHERE session_id = $1`,
			pgx.RowToStructByName[struct{ Target, Action, Error, Reason string }], session)
		require.NoError(t, err)
		require.Equal(t, struct{ Target, Action, Error, Reason string }{"pods/team-a", "kubectl get pods -n team-a", "error", "reason"}, stored)
	})
	t.Run("Given no access request, when sessions report the same key concurrently, assert that one access request holds every report", func(t *testing.T) {
		db := setupTestDB(t)
		client := NewClient(db, "public")
		sessions := make([]string, 10)
		for i := range sessions {
			sessions[i] = reportingSession(t, db)
		}
		ids := make(chan string, len(sessions))
		var wg sync.WaitGroup
		for _, session := range sessions {
			wg.Go(func() {
				result, err := client.AddBlockerReport(t.Context(), claimedReport(session, "key"), testReportLimits)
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
		require.Equal(t, 10, reportCount(t, db, first))
	})
	t.Run("Given no session row, when a report arrives for it, assert that it fails as not found and stores nothing", func(t *testing.T) {
		db := setupTestDB(t)
		_, err := NewClient(db, "public").AddBlockerReport(t.Context(), claimedReport(uuid.NewString(), "key"), testReportLimits)
		require.ErrorIs(t, err, ErrNotFound)
		require.EqualValues(t, 0, countRows(t, db, `SELECT count(*) FROM blocker_report`))
	})
	t.Run("Given a deleted session, when a report arrives for it, assert that it fails as not found and stores nothing", func(t *testing.T) {
		db := setupTestDB(t)
		session := reportingSession(t, db)
		_, err := db.Exec(t.Context(), `UPDATE runtime_instance SET state = 'RUNTIME_STATE_DELETED' WHERE id = $1`, session)
		require.NoError(t, err)
		_, err = NewClient(db, "public").AddBlockerReport(t.Context(), claimedReport(session, "key"), testReportLimits)
		require.ErrorIs(t, err, ErrNotFound)
		require.EqualValues(t, 0, countRows(t, db, `SELECT count(*) FROM blocker_report`))
	})
}

func TestAddBlockerReportSessionLimits(t *testing.T) {
	t.Run("Given a session at its limit of opened requests and unclaimed reports, when it reports a new key or an unclaimed target, assert that both are refused and a report on an existing access request is not", func(t *testing.T) {
		db := setupTestDB(t)
		client := NewClient(db, "public")
		session := reportingSession(t, db)
		limits := ReportLimits{Open: 3, Total: 10}
		for i := range 2 {
			_, err := client.AddBlockerReport(t.Context(), claimedReport(session, fmt.Sprint(i)), limits)
			require.NoError(t, err)
		}
		_, err := client.AddBlockerReport(t.Context(), unclaimedReport(session), limits)
		require.NoError(t, err)
		_, err = client.AddBlockerReport(t.Context(), claimedReport(session, "new"), limits)
		require.ErrorIs(t, err, ErrOpenRequestLimit)
		_, err = client.AddBlockerReport(t.Context(), unclaimedReport(session), limits)
		require.ErrorIs(t, err, ErrOpenRequestLimit)
		require.EqualValues(t, 2, countRows(t, db, `SELECT count(*) FROM access_request`))
		require.EqualValues(t, 3, countRows(t, db, `SELECT count(*) FROM blocker_report`))
		_, err = client.AddBlockerReport(t.Context(), claimedReport(session, "0"), limits)
		require.NoError(t, err)
	})
	t.Run("Given a session at its total report limit through joined reports, when it reports an existing key or an unclaimed target, assert that both are refused and another session can still join", func(t *testing.T) {
		db := setupTestDB(t)
		client := NewClient(db, "public")
		session := reportingSession(t, db)
		limits := ReportLimits{Open: 10, Total: 3}
		for range 3 {
			_, err := client.AddBlockerReport(t.Context(), claimedReport(session, "key"), limits)
			require.NoError(t, err)
		}
		_, err := client.AddBlockerReport(t.Context(), claimedReport(session, "key"), limits)
		require.ErrorIs(t, err, ErrReportLimit)
		_, err = client.AddBlockerReport(t.Context(), unclaimedReport(session), limits)
		require.ErrorIs(t, err, ErrReportLimit)
		require.EqualValues(t, 3, countRows(t, db, `SELECT count(*) FROM blocker_report`))
		_, err = client.AddBlockerReport(t.Context(), claimedReport(reportingSession(t, db), "key"), limits)
		require.NoError(t, err)
	})
	t.Run("Given one session, when it reports many new keys and unclaimed targets concurrently, assert that it creates exactly its open limit", func(t *testing.T) {
		db := setupTestDB(t)
		client := NewClient(db, "public")
		session := reportingSession(t, db)
		var wg sync.WaitGroup
		for i := range 12 {
			wg.Go(func() {
				report := claimedReport(session, fmt.Sprint(i))
				if i%2 == 0 {
					report = unclaimedReport(session)
				}
				if _, err := client.AddBlockerReport(t.Context(), report, ReportLimits{Open: 5, Total: 100}); err != nil {
					assert.ErrorIs(t, err, ErrOpenRequestLimit)
				}
			})
		}
		wg.Wait()
		require.EqualValues(t, 5, countRows(t, db, `SELECT count(*) FROM blocker_report`))
	})
	t.Run("Given one session, when it sends many unclaimed reports concurrently, assert that it stores exactly its total limit", func(t *testing.T) {
		db := setupTestDB(t)
		client := NewClient(db, "public")
		session := reportingSession(t, db)
		var wg sync.WaitGroup
		for range 12 {
			wg.Go(func() {
				if _, err := client.AddBlockerReport(t.Context(), unclaimedReport(session), ReportLimits{Open: 100, Total: 5}); err != nil {
					assert.ErrorIs(t, err, ErrReportLimit)
				}
			})
		}
		wg.Wait()
		require.EqualValues(t, 5, countRows(t, db, `SELECT count(*) FROM blocker_report`))
	})
}

func TestAccessRequestConstraints(t *testing.T) {
	db := setupTestDB(t)
	insert := `INSERT INTO access_request (id, agent_uid, agent_namespace, agent_name, kind, key, opening_session_id, created_at)
        VALUES (gen_random_uuid(), $1, 'team-a', 'agent', $2, $3, gen_random_uuid(), now())`
	_, err := db.Exec(t.Context(), insert, "agent-uid", "egress", "key")
	require.NoError(t, err)
	scenarios := []struct {
		name                string
		agentUID, kind, key string
	}{
		{"a second access request for the key", "agent-uid", "egress", "key"},
		{"an empty Agent UID", "", "egress", "other"},
		{"an empty kind", "agent-uid", "", "other"},
		{"an empty key", "agent-uid", "egress", ""},
	}
	for _, s := range scenarios {
		t.Run("Given an access request, when inserting "+s.name+", assert that the insert fails", func(t *testing.T) {
			_, err := db.Exec(t.Context(), insert, s.agentUID, s.kind, s.key)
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

func claimedReport(session, key string) BlockerReport {
	report := unclaimedReport(session)
	report.Target, report.Kind, report.Key = key, "egress", key
	return report
}

func unclaimedReport(session string) BlockerReport {
	return BlockerReport{
		SessionID: session, Creator: "owner", AgentUID: "agent-uid", AgentNamespace: "team-a", AgentName: "agent",
		Target: "pods/team-a", Action: "kubectl get pods -n team-a", Error: "error", Reason: "reason",
	}
}

func reportCount(t *testing.T, db *pgxpool.Pool, id string) int {
	t.Helper()
	return int(countRows(t, db, `SELECT count(*) FROM blocker_report WHERE access_request_id = $1`, id))
}

func TestGetAccessRequest(t *testing.T) {
	t.Run("Given reports from two creators, when one creator reads the access request, assert that the request and only their report text are returned", func(t *testing.T) {
		db := setupTestDB(t)
		client := NewClient(db, "public")
		aliceSession := reportingSession(t, db)
		rem := addReportAs(t, client, aliceSession, "alice", "team-a", "agent", "https://api.github.com:443")
		addReportAs(t, client, reportingSession(t, db), "bob", "team-a", "agent", "https://api.github.com:443")

		got, reports, err := client.GetAccessRequest(t.Context(), rem.ID, "alice")
		require.NoError(t, err)
		require.Equal(t, rem, got)
		require.Len(t, reports, 1)
		require.Equal(t, StoredBlockerReport{
			ID: reports[0].ID, SessionID: aliceSession, Target: "https://api.github.com:443", Reason: "reason",
		}, reports[0])
		_, reports, err = client.GetAccessRequest(t.Context(), rem.ID, "carol")
		require.NoError(t, err)
		require.Empty(t, reports)
	})
	t.Run("Given no access request, when reading it, assert that it fails as not found", func(t *testing.T) {
		db := setupTestDB(t)
		_, _, err := NewClient(db, "public").GetAccessRequest(t.Context(), uuid.NewString(), "alice")
		require.ErrorIs(t, err, ErrNotFound)
	})
}

func TestHasBlockerReport(t *testing.T) {
	t.Run("Given alice's oldest of 101 reports is from one session, when checking that session, assert that it is found though GetAccessRequest lists only the newest 100", func(t *testing.T) {
		db := setupTestDB(t)
		client := NewClient(db, "public")
		oldest := reportingSession(t, db)
		rem := addReportAs(t, client, oldest, "alice", "team-a", "agent", "key")
		newer := reportingSession(t, db)
		for range 100 {
			addReportAs(t, client, newer, "alice", "team-a", "agent", "key")
		}
		_, reports, err := client.GetAccessRequest(t.Context(), rem.ID, "alice")
		require.NoError(t, err)
		require.Len(t, reports, 100)
		require.Equal(t, newer, reports[99].SessionID)
		found, err := client.HasBlockerReport(t.Context(), rem.ID, oldest, "alice")
		require.NoError(t, err)
		require.True(t, found)
	})
	t.Run("Given alice reported in one session, when checking another creator or session, assert that neither is found", func(t *testing.T) {
		db := setupTestDB(t)
		client := NewClient(db, "public")
		session := reportingSession(t, db)
		rem := addReportAs(t, client, session, "alice", "team-a", "agent", "key")
		found, err := client.HasBlockerReport(t.Context(), rem.ID, session, "bob")
		require.NoError(t, err)
		require.False(t, found)
		found, err = client.HasBlockerReport(t.Context(), rem.ID, reportingSession(t, db), "alice")
		require.NoError(t, err)
		require.False(t, found)
	})
}

func addReportAs(t *testing.T, client *Client, session, creator, namespace, agent, key string) *AccessRequest {
	t.Helper()
	report := claimedReport(session, key)
	report.Creator = creator
	report.AgentUID, report.AgentNamespace, report.AgentName = namespace+"/"+agent, namespace, agent
	rem, err := client.AddBlockerReport(t.Context(), report, testReportLimits)
	require.NoError(t, err)
	return rem
}
