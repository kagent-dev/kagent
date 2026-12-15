package database

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	a2apb "github.com/a2aproject/a2a-go/v2/a2apb/v1"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	"github.com/kagent-dev/kagent/go/api/bootstrap"
	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
	"github.com/kagent-dev/kagent/go/core/internal/egress"
	"github.com/kagent-dev/kagent/go/core/pkg/egresspolicy"
)

func TestRetireAgentIdentities(t *testing.T) {
	client := NewClient(setupTestDB(t), "public")
	ctx := t.Context()
	sessionFixture(t, client, ctx, "team-a", "revision", "assistant", "kagent")
	sessionFixture(t, client, ctx, "team-b", "other-namespace", "assistant", "kagent")
	sessionFixture(t, client, ctx, "team-a", "other-template", "other", "kagent")
	sessionFixture(t, client, ctx, "team-a", "other-agent", "another", "other")
	for range 2 {
		require.NoError(t, client.RetireAgentIdentities(ctx, "team-a", "assistant"))
	}
	revisions, err := client.ListUnreferencedRuntimeRevisions(ctx)
	require.NoError(t, err)
	require.Len(t, revisions, 1, "retirement must stay within the requested namespace and name")
	require.Equal(t, "revision", revisions[0].Revision)
}

func TestListAgentEgressSourcesBoundsRetiredIdentities(t *testing.T) {
	client := NewClient(setupTestDB(t), "public")
	ctx := t.Context()
	sessionFixture(t, client, ctx, "team-a", "revision", "assistant", "kagent")
	session, _, err := client.CreateSession(ctx, newSessionRequest(uuid.NewString(), "assistant", "kagent", ""), "request")
	require.NoError(t, err)
	_, err = finishSessionOperation(ctx, client, session.Id, apiv1.RuntimeOperation_RUNTIME_OPERATION_CREATE, "actor.example.com")
	require.NoError(t, err)
	for _, definition := range []AgentDefinition{
		{Namespace: "team-a", AgentName: "assistant", AgentUID: "replacement"},
		{Namespace: "team-a", AgentName: "unused", AgentUID: "unused"},
		{Namespace: "team-b", AgentName: "assistant", AgentUID: "other"},
	} {
		require.NoError(t, client.UpsertAgentDefinition(ctx, definition))
	}
	require.NoError(t, client.RetireAgentIdentities(ctx, "team-a", "assistant"))
	require.NoError(t, client.RetireAgentIdentities(ctx, "team-a", "unused"))
	sources, err := client.ListAgentEgressSources(ctx)
	require.NoError(t, err)
	require.Equal(t, []RuntimeEgressSource{
		{Kind: RuntimeEgressAgent, Namespace: "team-a", Name: "assistant"},
		{Kind: RuntimeEgressAgent, Namespace: "team-b", Name: "assistant"},
	}, sources, "include only active sources and retired identities that still have actors")
	require.NoError(t, deleteSession(ctx, client, session.Id))
	sources, err = client.ListAgentEgressSources(ctx)
	require.NoError(t, err)
	require.Equal(t, []RuntimeEgressSource{{Kind: RuntimeEgressAgent, Namespace: "team-b", Name: "assistant"}}, sources)
}

func TestRuntimeRevisionCollectionAfterPairRetirement(t *testing.T) {
	client := NewClient(setupTestDB(t), "public")
	ctx := t.Context()
	sessionFixture(t, client, ctx, "team-a", "revision", "assistant", "kagent")

	// The successful pair must protect both the listing and deletion paths.
	revisions, err := client.ListUnreferencedRuntimeRevisions(ctx)
	require.NoError(t, err)
	require.Empty(t, revisions)
	require.NoError(t, client.DeleteRuntimeRevision(ctx, "revision", "revision-actor-uid"))
	_, err = client.GetRuntimeRevision(ctx, "revision")
	require.NoError(t, err)

	err = client.RetireAgentIdentities(ctx, "team-a", "assistant")
	require.NoError(t, err)
	revisions, err = client.ListUnreferencedRuntimeRevisions(ctx)
	require.NoError(t, err)
	require.Len(t, revisions, 1)
	require.Equal(t, "revision", revisions[0].Revision)
	claimed, err := client.BeginRuntimeRevisionDeletion(ctx, "revision")
	require.NoError(t, err)
	require.NotNil(t, claimed)
	require.NoError(t, client.DeleteRuntimeRevision(ctx, "revision", "revision-actor-uid"))
	_, err = client.GetRuntimeRevision(ctx, "revision")
	require.ErrorIs(t, err, ErrNotFound)
	require.NoError(t, client.DeleteRuntimeRevision(ctx, "revision", "revision-actor-uid"))
}

func TestRuntimeRevisionCollectionPreservesSessionAndCheckpoint(t *testing.T) {
	for _, tc := range []struct {
		name, tagUID, snapshotURI, failure string
	}{
		{name: "ready", tagUID: "tag-uid", snapshotURI: "s3://tags/checkpoint"},
		{name: "failed", failure: "tag creation failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := NewClient(setupTestDB(t), "public")
			ctx := t.Context()
			sessionFixture(t, client, ctx, "team-a", "revision", "assistant", "kagent")
			session, _, err := client.CreateSession(ctx, newSessionRequest(uuid.NewString(), "assistant", "kagent", ""), "session")
			require.NoError(t, err)
			_, err = markSessionReady(ctx, client, session.GetId(), "runtime")
			require.NoError(t, err)
			require.NoError(t, client.RetireAgentIdentities(ctx, "team-a", "assistant"))

			assertRetained := func() {
				t.Helper()
				revisions, err := client.ListUnreferencedRuntimeRevisions(ctx)
				require.NoError(t, err)
				require.Empty(t, revisions)

				claimed, err := client.BeginRuntimeRevisionDeletion(ctx, "revision")
				require.NoError(t, err)
				require.Nil(t, claimed)
				require.NoError(t, client.DeleteRuntimeRevision(ctx, "revision", "revision-actor-uid"))
				_, err = client.GetRuntimeRevision(ctx, "revision")
				require.NoError(t, err)
			}
			assertRetained()
			task := newSessionTask("task", "message")
			task.ContextID = session.GetContextId()
			_, err = client.CreateRuntimeTask(ctx, session.GetId(), taskMutationHash("request"), task, "")
			require.NoError(t, err)
			task.Status.State = a2a.TaskStateCompleted
			require.NoError(t, saveRuntimeTask(t, client, session.GetId(), task, task,
				&SessionTaskSnapshot{Atespace: "team-a", URI: "s3://snapshots/task", Fidelity: "SNAPSHOT_FIDELITY_MEMORY"}))
			checkpoint, _, err := client.ReserveSessionCheckpoint(ctx, &apiv1.Checkpoint{
				Id: uuid.NewString(), SessionId: session.GetId(), HeadTaskId: string(task.ID),
			}, "alice", "checkpoint")
			require.NoError(t, err)
			require.ErrorIs(t, deleteSession(ctx, client, session.GetId()), ErrConflict)
			_, err = client.BeginSessionOperation(ctx, session.GetId(), apiv1.RuntimeOperation_RUNTIME_OPERATION_DELETE, true)
			require.ErrorIs(t, err, ErrConflict, "force must preserve checkpoint ownership")

			// A checkpoint retains the runtime throughout creation, use, and deletion,
			// even after the source session and active template pair are gone.
			assertRetained()
			_, _, err = client.BeginDeleteSessionCheckpoint(ctx, checkpoint.GetId(), "alice")
			require.ErrorIs(t, err, ErrNotFound, "an in-flight checkpoint must not be deleted")
			_, err = client.FinalizeSessionCheckpoint(ctx, checkpoint.GetId(), tc.tagUID, tc.snapshotURI, tc.failure)
			require.NoError(t, err)
			require.NoError(t, deleteSession(ctx, client, session.GetId()))
			assertRetained()
			_, _, err = client.BeginDeleteSessionCheckpoint(ctx, checkpoint.GetId(), "mallory")
			require.ErrorIs(t, err, ErrNotFound, "only the owner can delete the checkpoint")
			_, _, err = client.BeginDeleteSessionCheckpoint(ctx, checkpoint.GetId(), "alice")
			require.NoError(t, err)
			assertRetained()
			// A new store instance must resume a deletion without losing its references.
			restarted := NewClient(sharedDB, "public")
			_, tagUID, err := restarted.BeginDeleteSessionCheckpoint(ctx, checkpoint.GetId(), "alice")
			require.NoError(t, err)
			require.Equal(t, tc.tagUID, tagUID)
			assertRetained()
			require.NoError(t, client.DeleteSessionCheckpoint(ctx, checkpoint.GetId(), "alice"))
			revisions, err := client.ListUnreferencedRuntimeRevisions(ctx)
			require.NoError(t, err)
			require.Len(t, revisions, 1)

			claimed, err := client.BeginRuntimeRevisionDeletion(ctx, "revision")
			require.NoError(t, err)
			require.NotNil(t, claimed)
			require.NoError(t, client.DeleteRuntimeRevision(ctx, "revision", "revision-actor-uid"))
			_, err = client.GetRuntimeRevision(ctx, "revision")
			require.ErrorIs(t, err, ErrNotFound)
		})
	}
}

func TestRuntimeRevisionPairReplacement(t *testing.T) {
	client := NewClient(setupTestDB(t), "public")
	ctx := t.Context()
	sessionFixture(t, client, ctx, "team-a", "old", "assistant", "kagent")
	revision, err := client.GetRuntimeRevision(ctx, "old")
	require.NoError(t, err)
	revision.Revision = "new"
	revision.AgentUID = "replacement-uid"
	revision.ActorTemplateName = "new-actor-template"
	require.NoError(t, recordErr(client.RecordRuntimeRevision(ctx, *revision, RecordRevisionOptions{})))
	pair := AgentDefinition{
		Namespace: "team-a", AgentName: "assistant", AgentUID: revision.AgentUID,
		DesiredRevision: "new",
	}
	upsertErr := client.UpsertAgentDefinition(ctx, pair)
	require.NoError(t, upsertErr)
	request := newSessionRequest(uuid.NewString(), "assistant", "kagent", "")
	_, _, err = client.CreateSession(ctx, request, "session")
	require.ErrorIs(t, err, ErrNotFound, "a replacement must not select the previous template UID")
	require.NoError(t, recordErr(client.RecordRuntimeRevision(ctx, *revision, RecordRevisionOptions{Ready: true})))
	session, _, err := client.CreateSession(ctx, request, "session")
	require.NoError(t, err)
	require.Equal(t, "new", session.GetPreparedRevision())

	// Reconciliation of the same identity must preserve its last success while
	// a new desired revision is still preparing.
	pair.DesiredRevision = "pending"
	upsertErr = client.UpsertAgentDefinition(ctx, pair)
	require.NoError(t, upsertErr)
	retried, created, err := client.CreateSession(ctx, request, "session")
	require.NoError(t, err)
	require.False(t, created)
	require.Equal(t, session.GetId(), retried.GetId())
	require.Equal(t, "new", retried.GetPreparedRevision())
	fresh, created, err := client.CreateSession(ctx, newSessionRequest(uuid.NewString(), "assistant", "kagent", ""), "pending")
	require.NoError(t, err)
	require.True(t, created)
	require.Equal(t, "new", fresh.PreparedRevision)
	revisions, err := client.ListUnreferencedRuntimeRevisions(ctx)
	require.NoError(t, err)
	require.Len(t, revisions, 1)
	require.Equal(t, "old", revisions[0].Revision)
	claimed, err := client.BeginRuntimeRevisionDeletion(ctx, "old")
	require.NoError(t, err)
	require.NotNil(t, claimed)
	require.NoError(t, client.DeleteRuntimeRevision(ctx, "old", "old-actor-uid"))
}

// Pause the real store before or after it locks a revision. Exercise both
// commit orderings without replacing persistence queries with test-only writes.
type runtimeReferenceBarrier struct {
	query      string
	afterQuery bool
	reached    chan struct{}
	resume     chan struct{}
}

func (b *runtimeReferenceBarrier) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, b.query) {
		if !b.afterQuery {
			close(b.reached)
			<-b.resume
		}
		return context.WithValue(ctx, b, true)
	}
	return ctx
}

func (b *runtimeReferenceBarrier) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if b.afterQuery && ctx.Value(b) != nil {
		close(b.reached)
		<-b.resume
	}
}

func TestRuntimeRevisionDeletionSerializesWithReferenceAcquisition(t *testing.T) {
	for _, source := range []string{"session", "reactivated pair", "new pair"} {
		for _, referenceFirst := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/reference_first=%t", source, referenceFirst), func(t *testing.T) {
				pool := setupTestDB(t)
				client := NewClient(pool, "public")
				ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
				defer cancel()
				sessionFixture(t, client, ctx, "team-a", "revision", "assistant", "kagent")
				query := "FROM agent_definition p"
				if source != "session" {
					query = "FOR UPDATE OF r"
					require.NoError(t, client.RetireAgentIdentities(ctx, "team-a", "assistant"))
				}
				barrier := &runtimeReferenceBarrier{query: query, afterQuery: referenceFirst, reached: make(chan struct{}), resume: make(chan struct{})}
				var resume sync.Once
				defer resume.Do(func() { close(barrier.resume) })
				config := pool.Config()
				config.ConnConfig.Tracer = barrier
				creatingPool, err := pgxpool.NewWithConfig(ctx, config)
				require.NoError(t, err)
				t.Cleanup(creatingPool.Close)
				created := make(chan error, 1)
				go func() {
					creating := NewClient(creatingPool, "public")
					if source == "session" {
						_, _, err := creating.CreateSession(ctx, newSessionRequest(uuid.NewString(), "assistant", "kagent", ""), "session")
						created <- err
						return
					}
					pair := AgentDefinition{
						Namespace: "team-a", AgentName: "assistant", AgentUID: "assistant-uid",
						DesiredRevision: "pending",
					}
					if source == "new pair" {
						pair.AgentUID = "replacement-uid"
						pair.DesiredRevision = "revision"
					}
					upsertErr := creating.UpsertAgentDefinition(ctx, pair)
					created <- upsertErr
				}()
				select {
				case <-barrier.reached:
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
				if source == "session" {
					if referenceFirst {
						// Creation holds the definition lock until its reference commits,
						// so retirement must follow creation before GC can claim it.
						resume.Do(func() { close(barrier.resume) })
						require.NoError(t, <-created)
						require.NoError(t, client.RetireAgentIdentities(ctx, "team-a", "assistant"))
						claimed, err := client.BeginRuntimeRevisionDeletion(ctx, "revision")
						require.NoError(t, err)
						require.Nil(t, claimed)
						return
					}
					require.NoError(t, client.RetireAgentIdentities(ctx, "team-a", "assistant"))
				}
				type claimResult struct {
					revision *RuntimeArtifact
					err      error
				}
				claimed := make(chan claimResult, 1)
				go func() {
					r, err := client.BeginRuntimeRevisionDeletion(ctx, "revision")
					claimed <- claimResult{r, err}
				}()
				if referenceFirst {
					// Wait for the actual row-lock wait. The eligibility check
					// must see the reference committed after the wait ends.
					require.Eventually(t, func() bool {
						var waiting bool
						err := pool.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE datname = current_database() AND query LIKE '%FROM runtime_revision WHERE revision = $1 FOR UPDATE%' AND cardinality(pg_blocking_pids(pid)) > 0)").Scan(&waiting)
						return err == nil && waiting
					}, 5*time.Second, 10*time.Millisecond)
					resume.Do(func() { close(barrier.resume) })
					require.NoError(t, <-created)
					result := <-claimed
					require.NoError(t, result.err)
					require.Nil(t, result.revision)
				} else {
					result := <-claimed
					require.NoError(t, result.err)
					require.NotNil(t, result.revision)
					resume.Do(func() { close(barrier.resume) })
					if source == "session" {
						require.ErrorIs(t, <-created, ErrNotFound)
					} else {
						require.ErrorIs(t, <-created, ErrObjectDeleting)
					}
				}
			})
		}
	}
}

func TestRuntimeRevisionClaimPreservesReferencesUntilFinalization(t *testing.T) {
	pool := setupTestDB(t)
	client := NewClient(pool, "public")
	ctx := t.Context()
	sessionFixture(t, client, ctx, "team-a", "revision", "assistant", "kagent")
	pair := AgentDefinition{
		Namespace: "team-a", AgentName: "assistant", AgentUID: "assistant-uid",
		DesiredRevision: "revision",
	}
	require.NoError(t, client.RetireAgentIdentities(ctx, "team-a", "assistant"))
	// A skipped finalization must leave last-good intact for reactivation.
	require.NoError(t, client.DeleteRuntimeRevision(ctx, "revision", "revision-actor-uid"))
	upsertErr := client.UpsertAgentDefinition(ctx, pair)
	require.NoError(t, upsertErr)
	session, _, err := client.CreateSession(ctx, newSessionRequest(uuid.NewString(), "assistant", "kagent", ""), "session")
	require.NoError(t, err)
	require.Equal(t, "revision", session.GetPreparedRevision())
	require.NoError(t, deleteSession(ctx, client, session.GetId()))
	require.NoError(t, client.RetireAgentIdentities(ctx, "team-a", "assistant"))
	original, err := client.GetRuntimeRevision(ctx, "revision")
	require.NoError(t, err)
	claimed, err := client.BeginRuntimeRevisionDeletion(ctx, "revision")
	require.NoError(t, err)
	require.NotNil(t, claimed)
	// Reactivating a retired success pointer and adding a new desired edge are
	// both forbidden, as is overwriting a runtime while deletion is in flight.
	upsertErr = client.UpsertAgentDefinition(ctx, pair)
	require.ErrorIs(t, upsertErr, ErrObjectDeleting)
	pair.AgentUID = "replacement-uid"
	pair.DesiredRevision = "revision"
	upsertErr = client.UpsertAgentDefinition(ctx, pair)
	require.ErrorIs(t, upsertErr, ErrObjectDeleting)
	require.ErrorIs(t, recordErr(client.RecordRuntimeRevision(ctx, *original, RecordRevisionOptions{})), ErrObjectDeleting)
	require.ErrorIs(t, recordErr(client.RecordRuntimeRevision(ctx, *original, RecordRevisionOptions{Ready: true})), ErrObjectDeleting)
	// A new client rediscovers and retries the committed claim after a crash.
	restarted := NewClient(pool, "public")
	revisions, err := restarted.ListUnreferencedRuntimeRevisions(ctx)
	require.NoError(t, err)
	require.Len(t, revisions, 1)
	retry, err := restarted.BeginRuntimeRevisionDeletion(ctx, "revision")
	require.NoError(t, err)
	require.NotNil(t, retry)
	require.Equal(t, claimed.Revision, retry.Revision)
	require.Equal(t, claimed.ActorTemplateUID, retry.ActorTemplateUID)
	require.NoError(t, restarted.DeleteRuntimeRevision(ctx, "revision", "revision-actor-uid"))
	_, err = restarted.GetRuntimeRevision(ctx, "revision")
	require.ErrorIs(t, err, ErrNotFound)
	// The same digest can be prepared again once cleanup has completed.
	original.ActorTemplateUID = "recreated-actor-uid"
	require.NoError(t, recordErr(restarted.RecordRuntimeRevision(ctx, *original, RecordRevisionOptions{})))
	newClaim, err := restarted.BeginRuntimeRevisionDeletion(ctx, "revision")
	require.NoError(t, err)
	require.NotNil(t, newClaim)
	require.NoError(t, restarted.DeleteRuntimeRevision(ctx, "revision", "revision-actor-uid"))
	_, err = restarted.GetRuntimeRevision(ctx, "revision")
	require.NoError(t, err, "a delayed collector must not finalize the new runtime")
	require.NoError(t, restarted.DeleteRuntimeRevision(ctx, "revision", "recreated-actor-uid"))
	require.NoError(t, recordErr(restarted.RecordRuntimeRevision(ctx, *original, RecordRevisionOptions{})))
	upsertErr = restarted.UpsertAgentDefinition(ctx, pair)
	require.NoError(t, upsertErr)
}

func TestRuntimeRevisionFinalizationSerializesWithPairWrites(t *testing.T) {
	for _, operation := range []string{"reactivate", "promote"} {
		for _, finalizeFirst := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/finalize_first=%t", operation, finalizeFirst), func(t *testing.T) {
				pool := setupTestDB(t)
				client := NewClient(pool, "public")
				ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
				defer cancel()
				sessionFixture(t, client, ctx, "team-a", "revision", "assistant", "kagent")
				revision, err := client.GetRuntimeRevision(ctx, "revision")
				require.NoError(t, err)
				require.NoError(t, client.RetireAgentIdentities(ctx, "team-a", "assistant"))
				claimed, err := client.BeginRuntimeRevisionDeletion(ctx, "revision")
				require.NoError(t, err)
				require.NotNil(t, claimed)

				barrier := &runtimeReferenceBarrier{
					query: "FOR UPDATE OF r", reached: make(chan struct{}), resume: make(chan struct{}),
				}
				if operation == "promote" {
					barrier.query = "FROM runtime_revision WHERE revision = $1 FOR UPDATE"
				}
				waitingQuery := "ORDER BY namespace, agent_uid"
				if finalizeFirst {
					barrier.query, barrier.afterQuery = "FROM runtime_revision WHERE revision = $1 FOR UPDATE", true
					waitingQuery = "INSERT INTO agent_definition"
					if operation == "promote" {
						waitingQuery = "FOR UPDATE OF p"
					}
				}
				var resume sync.Once
				defer resume.Do(func() { close(barrier.resume) })
				config := pool.Config()
				config.ConnConfig.Tracer = barrier
				blockedPool, err := pgxpool.NewWithConfig(ctx, config)
				require.NoError(t, err)
				t.Cleanup(blockedPool.Close)
				creating, deleting := NewClient(blockedPool, "public"), client
				if finalizeFirst {
					creating, deleting = client, creating
				}
				pair := AgentDefinition{
					Namespace: "team-a", AgentName: "assistant", AgentUID: "assistant-uid",
					DesiredRevision: "revision",
				}
				created, deleted := make(chan error, 1), make(chan error, 1)
				create := func() {
					if operation == "promote" {
						created <- recordErr(creating.RecordRuntimeRevision(ctx, *revision, RecordRevisionOptions{Ready: true}))
						return
					}
					upsertErr := creating.UpsertAgentDefinition(ctx, pair)
					created <- upsertErr
				}
				finalize := func() { deleted <- deleting.DeleteRuntimeRevision(ctx, "revision", claimed.ActorTemplateUID) }
				if finalizeFirst {
					go finalize()
				} else {
					go create()
				}
				select {
				case <-barrier.reached:
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
				if finalizeFirst {
					go create()
				} else {
					go finalize()
				}
				require.Eventually(t, func() bool {
					var waiting bool
					err := pool.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE datname = current_database() AND query LIKE $1 AND cardinality(pg_blocking_pids(pid)) > 0)", "%"+waitingQuery+"%").Scan(&waiting)
					return err == nil && waiting
				}, 5*time.Second, 10*time.Millisecond)
				resume.Do(func() { close(barrier.resume) })
				if finalizeFirst {
					require.NoError(t, <-created)
				} else {
					require.ErrorIs(t, <-created, ErrObjectDeleting)
				}
				require.NoError(t, <-deleted, "finalization and pair writes must not deadlock")
				upsertErr := client.UpsertAgentDefinition(ctx, pair)
				require.NoError(t, upsertErr)
			})
		}
	}
}

func TestRecordReadyRuntimeRevisionOnlyCurrentActivePair(t *testing.T) {
	pool := setupTestDB(t)
	c := NewClient(pool, "public")
	ctx := t.Context()
	revision := RuntimeRevision{
		Revision: "first", Namespace: "team", AgentName: "assistant", AgentUID: "template-uid",
		AgentCard:      &a2apb.AgentCard{Name: "original"},
		SourceSnapshot: []byte("{}"), EgressDestinations: []string{},
		ActorTemplateAtespace: "team", ActorTemplateName: "first", ActorTemplateUID: "actor-uid",
	}
	pair := AgentDefinition{
		Namespace: revision.Namespace, AgentName: revision.AgentName, AgentUID: revision.AgentUID,
		DesiredRevision: revision.Revision,
	}
	assertAvailableRevision := func(want string) {
		t.Helper()
		session, _, err := c.CreateSession(ctx, &apiv1.Session{
			Id: uuid.NewString(), Creator: "alice",

			Agent: &apiv1.AgentProvenance{Ref: &apiv1.ResourceReference{Namespace: pair.Namespace, Name: pair.AgentName}},
		}, uuid.NewString())
		if want == "" {
			require.ErrorIs(t, err, ErrNotFound)
			return
		}
		require.NoError(t, err)
		require.Equal(t, want, session.PreparedRevision)
	}
	upsertErr := c.UpsertAgentDefinition(ctx, pair)
	require.NoError(t, upsertErr)
	require.NoError(t, recordErr(c.RecordRuntimeRevision(ctx, revision, RecordRevisionOptions{})))
	assertAvailableRevision("")
	stored, err := c.GetRuntimeRevision(ctx, revision.Revision)
	require.NoError(t, err)
	require.Equal(t, "original", stored.AgentCard.Name)

	require.NoError(t, recordErr(c.RecordRuntimeRevision(ctx, revision, RecordRevisionOptions{Ready: true})))
	assertAvailableRevision("first")
	pair.DesiredRevision = "second"
	upsertErr = c.UpsertAgentDefinition(ctx, pair)
	require.NoError(t, upsertErr)
	revision.Revision, revision.ActorTemplateName = "second", "second"
	require.NoError(t, recordErr(c.RecordRuntimeRevision(ctx, revision, RecordRevisionOptions{})))
	assertAvailableRevision("first")
	require.NoError(t, recordErr(c.RecordRuntimeRevision(ctx, revision, RecordRevisionOptions{Ready: true})))
	assertAvailableRevision("second")
	// A delayed report for the old revision must not replace the newer ready revision.
	revision.Revision, revision.ActorTemplateName = "first", "first"
	require.NoError(t, recordErr(c.RecordRuntimeRevision(ctx, revision, RecordRevisionOptions{Ready: true})))
	assertAvailableRevision("second")
	pair.DesiredRevision = "third"
	upsertErr = c.UpsertAgentDefinition(ctx, pair)
	require.NoError(t, upsertErr)
	require.NoError(t, c.RetireAgentIdentities(ctx, pair.Namespace, pair.AgentName))
	revision.Revision, revision.ActorTemplateName = "third", "third"
	require.NoError(t, recordErr(c.RecordRuntimeRevision(ctx, revision, RecordRevisionOptions{Ready: true})))
	assertAvailableRevision("")
	// Reviving the pair must retain the last success, not a report made while retired.
	upsertErr = c.UpsertAgentDefinition(ctx, pair)
	require.NoError(t, upsertErr)
	assertAvailableRevision("second")
	pair.DesiredRevision = "second"
	upsertErr = c.UpsertAgentDefinition(ctx, pair)
	require.NoError(t, upsertErr)
	assertAvailableRevision("second")
}

func TestRuntimeRevisionPersistsCredentialBindings(t *testing.T) {
	client := NewClient(setupTestDB(t), "public")
	revision := RuntimeRevision{Revision: "credential-revision", Namespace: "team", AgentName: "agent", AgentUID: "agent", SourceSnapshot: []byte("{}"), AgentCard: &a2apb.AgentCard{}, EgressDestinations: []string{"https://api.example.com:443"}, ActorTemplateAtespace: "team", ActorTemplateName: "runtime", Credentials: []egress.Credential{{Origin: "https://api.example.com:443", Header: "authorization", Prefix: "Bearer ", URI: "ate-secret://k8s.io/default/team/auth/token"}},
		TokenPassthroughTargets: []egresspolicy.GatewayTarget{{Origin: "https://mcp.example.com:443", Header: "authorization", Prefix: "Bearer "}}}
	require.NoError(t, recordErr(client.RecordRuntimeRevision(t.Context(), revision, RecordRevisionOptions{})))
	got, err := client.GetRuntimeRevision(t.Context(), revision.Revision)
	require.NoError(t, err)
	require.Equal(t, revision.Credentials, got.Credentials)
	require.Equal(t, revision.TokenPassthroughTargets, got.TokenPassthroughTargets)
	revision.Credentials[0].URI = "ate-secret://k8s.io/default/team/other/token"
	require.NoError(t, recordErr(client.RecordRuntimeRevision(t.Context(), revision, RecordRevisionOptions{})))
	unchanged, err := client.GetRuntimeRevision(t.Context(), revision.Revision)
	require.NoError(t, err)
	require.Equal(t, got.Credentials, unchanged.Credentials, "revision credentials are immutable")
}

func TestRuntimeRevisionForwardedHeaders(t *testing.T) {
	for _, scenario := range []struct {
		name      string
		forwarded []string
		want      []string
	}{
		{name: "forwards caller headers", forwarded: []string{"x-region", "x-tenant-id"}, want: []string{"x-region", "x-tenant-id"}},
		{name: "forwards no headers", want: []string{}},
	} {
		t.Run("Given a revision that "+scenario.name+", when it is recorded and read back, assert that the list is preserved", func(t *testing.T) {
			client := NewClient(setupTestDB(t), "public")
			revision := RuntimeRevision{Revision: "forwarded-revision", Namespace: "team", AgentName: "agent", AgentUID: "agent", ForwardedHeaders: scenario.forwarded,
				SourceSnapshot: []byte("{}"), AgentCard: &a2apb.AgentCard{}, EgressDestinations: []string{}, ActorTemplateAtespace: "team", ActorTemplateName: "runtime"}

			require.NoError(t, recordErr(client.RecordRuntimeRevision(t.Context(), revision, RecordRevisionOptions{})))

			got, err := client.GetRuntimeRevision(t.Context(), revision.Revision)
			require.NoError(t, err)
			require.Equal(t, scenario.want, got.ForwardedHeaders)
		})
	}
}

func TestRuntimeRevisionHarnessType(t *testing.T) {
	record := func(t *testing.T, client *Client, harness string) string {
		t.Helper()
		revision := RuntimeRevision{Revision: "harness-revision", Namespace: "team", AgentName: "agent", AgentUID: "agent", HarnessType: harness,
			SourceSnapshot: []byte("{}"), AgentCard: &a2apb.AgentCard{}, EgressDestinations: []string{}, ActorTemplateAtespace: "team", ActorTemplateName: "runtime"}
		require.NoError(t, recordErr(client.RecordRuntimeRevision(t.Context(), revision, RecordRevisionOptions{})))
		got, err := client.GetRuntimeRevision(t.Context(), revision.Revision)
		require.NoError(t, err)
		return got.HarnessType
	}

	t.Run("Given a revision recorded without a harness, when it is observed again with one, assert that the harness is stored", func(t *testing.T) {
		client := NewClient(setupTestDB(t), "public")
		require.Empty(t, record(t, client, ""))

		stored := record(t, client, "codex")

		require.Equal(t, "codex", stored)
	})

	t.Run("Given a revision recorded with a harness, when it is observed again with another or none, assert that the harness is unchanged", func(t *testing.T) {
		client := NewClient(setupTestDB(t), "public")
		require.Equal(t, "codex", record(t, client, "codex"))

		require.Equal(t, "codex", record(t, client, "claude"))
		require.Equal(t, "codex", record(t, client, ""))
	})
}

func TestRuntimeRevisionRejectsMalformedStoredCredentials(t *testing.T) {
	revision, err := toRuntimeRevision(runtimeRevisionRow{
		Revision: "bad-revision",
		Credentials: []egress.Credential{{
			Origin: "*", Header: "authorization", URI: "ate-secret://k8s.io/default/team/auth/token",
		}},
	})
	require.ErrorContains(t, err, "decode runtime revision bad-revision credentials")
	require.ErrorContains(t, err, "exact HTTP(S) DNS origin")
	require.Nil(t, revision)
}

func TestRuntimeRevisionRejectsMalformedStoredTokenPassthroughTargets(t *testing.T) {
	revision, err := toRuntimeRevision(runtimeRevisionRow{
		Revision:                "bad-revision",
		TokenPassthroughTargets: []egresspolicy.GatewayTarget{{Origin: "https://*.example.com", Header: "authorization"}},
	})
	require.ErrorContains(t, err, "decode runtime revision bad-revision tokenPassthrough targets")
	require.Nil(t, revision)
}

func TestRecordReadyRevisionRollsBackOnPromotionFailure(t *testing.T) {
	for _, kind := range []string{"agent", "sandbox"} {
		for _, existing := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/existing=%t", kind, existing), func(t *testing.T) {
				pool := setupTestDB(t)
				client := NewClient(pool, "public")
				ctx := t.Context()
				var record func(string, RecordRevisionOptions) error
				var storedUID func() (string, error)
				switch kind {
				case "agent":
					require.NoError(t, client.UpsertAgentDefinition(ctx, AgentDefinition{Namespace: "team", AgentName: "source", AgentUID: "uid", DesiredRevision: "revision"}))
					record = func(uid string, options RecordRevisionOptions) error {
						return recordErr(client.RecordRuntimeRevision(ctx, RuntimeRevision{Revision: "revision", Namespace: "team", AgentName: "source", AgentUID: "uid", AgentCard: &a2apb.AgentCard{}, SourceSnapshot: []byte(`{}`), ActorTemplateAtespace: "team", ActorTemplateName: "runtime", ActorTemplateUID: uid}, options))
					}
					storedUID = func() (string, error) {
						revision, err := client.GetRuntimeRevision(ctx, "revision")
						if err != nil {
							return "", err
						}
						return revision.ActorTemplateUID, nil
					}
					// Force the final write to fail after the revision has been recorded.
					_, err := pool.Exec(ctx, `ALTER TABLE agent_definition ADD CONSTRAINT reject_promotion CHECK (latest_successful_revision IS NULL)`)
					require.NoError(t, err)
					t.Cleanup(func() {
						if _, err := pool.Exec(context.Background(), `ALTER TABLE agent_definition DROP CONSTRAINT reject_promotion`); err != nil {
							t.Errorf("remove test constraint: %v", err)
						}
					})
				case "sandbox":
					require.NoError(t, client.UpsertSandboxTemplateDefinition(ctx, SandboxTemplateDefinition{Namespace: "team", SandboxTemplateName: "source", SandboxTemplateUID: "uid", DesiredRevision: "revision"}))
					record = func(uid string, options RecordRevisionOptions) error {
						return recordErr(client.RecordSandboxRevision(ctx, SandboxRevision{RuntimeArtifact: RuntimeArtifact{Revision: "revision", Namespace: "team", ActorTemplateAtespace: "team", ActorTemplateName: "runtime", ActorTemplateUID: uid}, SandboxTemplateName: "source", SandboxTemplateUID: "uid", SourceSnapshot: []byte(`{}`)}, options))
					}
					storedUID = func() (string, error) {
						revision, err := client.GetSandboxRevision(ctx, "revision")
						if err != nil {
							return "", err
						}
						return revision.ActorTemplateUID, nil
					}
					_, err := pool.Exec(ctx, `ALTER TABLE sandbox_template_definition ADD CONSTRAINT reject_promotion CHECK (latest_successful_revision IS NULL)`)
					require.NoError(t, err)
					t.Cleanup(func() {
						if _, err := pool.Exec(context.Background(), `ALTER TABLE sandbox_template_definition DROP CONSTRAINT reject_promotion`); err != nil {
							t.Errorf("remove test constraint: %v", err)
						}
					})
				}
				if existing {
					require.NoError(t, record("original", RecordRevisionOptions{}))
				}
				require.ErrorContains(t, record("updated", RecordRevisionOptions{Ready: true}), "reject_promotion")
				uid, err := storedUID()
				if existing {
					require.NoError(t, err)
					require.Equal(t, "original", uid, "a failed promotion must roll back artifact updates")
				} else {
					require.ErrorIs(t, err, ErrNotFound, "a failed promotion must not leave a partially recorded revision")
				}
			})
		}
	}
}

func TestRecordRuntimeRevisionGoldenRetry(t *testing.T) {
	pool := setupTestDB(t)
	client := NewClient(pool, "public")
	ctx := t.Context()
	sessionFixture(t, client, ctx, "team-a", "rev", "assistant", "kagent")
	revision, err := client.GetRuntimeRevision(ctx, "rev")
	require.NoError(t, err)
	failedAt := time.Date(2026, 10, 23, 12, 0, 0, 0, time.UTC)
	record := func(uid string, options RecordRevisionOptions) GoldenRetry {
		t.Helper()
		revision.ActorTemplateUID = uid
		retry, err := client.RecordRuntimeRevision(ctx, *revision, options)
		require.NoError(t, err)
		retry.FailedAt = retry.FailedAt.UTC()
		return retry
	}

	require.Equal(t, GoldenRetry{}, record("uid-1", RecordRevisionOptions{}))
	first := record("uid-1", RecordRevisionOptions{GoldenFailedAt: failedAt})
	require.Equal(t, GoldenRetry{Retries: 1, FailedAt: failedAt, New: true}, first)
	restarted := NewClient(pool, "public")
	again, err := restarted.RecordRuntimeRevision(ctx, *revision, RecordRevisionOptions{GoldenFailedAt: failedAt.Add(time.Hour)})
	require.NoError(t, err)
	again.FailedAt = again.FailedAt.UTC()
	require.Equal(t, GoldenRetry{Retries: 1, FailedAt: failedAt}, again, "repeat reports of one failure must keep its time across restarts")

	require.Equal(t, GoldenRetry{Retries: 1}, record("uid-2", RecordRevisionOptions{}), "a rebuild keeps the retry count but not the old failure time")
	require.Equal(t, GoldenRetry{Retries: 2, FailedAt: failedAt, New: true}, record("uid-2", RecordRevisionOptions{GoldenFailedAt: failedAt}))

	require.Equal(t, GoldenRetry{}, record("uid-built", RecordRevisionOptions{Ready: true}), "a successful build resets the retry state")
	require.Equal(t, GoldenRetry{Retries: 1, FailedAt: failedAt, New: true}, record("uid-failed-later", RecordRevisionOptions{GoldenFailedAt: failedAt}))
}

// recordErr drops the golden retry state for tests that check only the error.
func recordErr(_ GoldenRetry, err error) error {
	return err
}

func TestBootstrapPublicationIsAtomic(t *testing.T) {
	c := NewClient(setupTestDB(t), "public")
	ctx := t.Context()
	id := strings.Repeat("a", 64)
	bundle, err := bootstrap.NewBundle(id, []byte(`{"instruction":"`+strings.Repeat("x", bootstrap.MaxPayloadBytes-64)+`"}`), []byte(`{"name":"agent"}`))
	require.NoError(t, err)
	revision := RuntimeRevision{Revision: id, Namespace: "team-a", AgentName: "agent", AgentUID: "agent-uid", SourceSnapshot: []byte(`{}`), AgentCard: &a2apb.AgentCard{Name: "agent"}, ActorTemplateAtespace: "team-a", ActorTemplateName: "template", ActorTemplateUID: "template-uid", ActorTemplateSpecDigest: "spec"}

	// Given an observed template without a stored revision, when it is recorded,
	// assert that both its binding and the complete bundle become readable.
	_, err = c.GetBootstrapBinding(ctx, "team-a", "template")
	require.ErrorIs(t, err, ErrNotFound)
	_, err = c.RecordRuntimeRevision(ctx, revision, RecordRevisionOptions{Bootstrap: bundle})
	require.NoError(t, err)
	binding, err := c.GetBootstrapBinding(ctx, "team-a", "template")
	require.NoError(t, err)
	require.Equal(t, revision.ActorTemplateUID, binding.ActorTemplateUID)
	require.True(t, proto.Equal(bundle, binding.Bundle))

	// Given a published bundle, when an observation supplies conflicting bytes
	// and a replacement UID, assert that the entire observation rolls back.
	changed, err := bootstrap.NewBundle(id, []byte(`{}`), bundle.AgentCardJson)
	require.NoError(t, err)
	revision.ActorTemplateUID = "replacement"
	_, err = c.RecordRuntimeRevision(ctx, revision, RecordRevisionOptions{Bootstrap: changed})
	require.ErrorIs(t, err, ErrConflict)
	stored, err := c.GetRuntimeRevision(ctx, id)
	require.NoError(t, err)
	require.Equal(t, binding.ActorTemplateUID, stored.ActorTemplateUID)
	binding, err = c.GetBootstrapBinding(ctx, "team-a", "template")
	require.NoError(t, err)
	require.True(t, proto.Equal(bundle, binding.Bundle))

	// Given the same immutable bundle, when a replacement is recorded, assert
	// that a read returns the new UID together with the original bundle.
	_, err = c.RecordRuntimeRevision(ctx, revision, RecordRevisionOptions{Bootstrap: bundle})
	require.NoError(t, err)
	binding, err = c.GetBootstrapBinding(ctx, "team-a", "template")
	require.NoError(t, err)
	require.Equal(t, revision.ActorTemplateUID, binding.ActorTemplateUID)
	require.True(t, proto.Equal(bundle, binding.Bundle))

	// Given a published bundle, when deletion begins, assert that bootstrap
	// cannot read either the binding or payload.
	deleting, err := c.BeginRuntimeRevisionDeletion(ctx, id)
	require.NoError(t, err)
	require.NotNil(t, deleting)
	_, err = c.GetBootstrapBinding(ctx, "team-a", "template")
	require.ErrorIs(t, err, ErrNotFound)
}
