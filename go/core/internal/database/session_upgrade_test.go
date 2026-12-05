package database

import (
	"testing"

	"github.com/a2aproject/a2a-go/v2/a2a"
	a2apb "github.com/a2aproject/a2a-go/v2/a2apb/v1"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
)

func TestSessionUpgradeAdmission(t *testing.T) {
	t.Run("Given a ready Session behind its Agent, when an upgrade begins, assert that the latest revision is pinned and sends are refused", func(t *testing.T) {
		fixture := newUpgradeFixture(t)

		upgrade, err := fixture.client.BeginSessionUpgrade(t.Context(), fixture.session.Id)

		require.NoError(t, err)
		require.Equal(t, "second", upgrade.TargetRevision)
		require.Equal(t, apiv1.RuntimeOperation_RUNTIME_OPERATION_UPGRADE, upgrade.Instance.Operation)
		require.Equal(t, apiv1.RuntimeState_RUNTIME_STATE_READY, upgrade.Instance.State)
		require.Equal(t, "first", upgrade.Instance.PreparedRevision)
		err = fixture.client.ReserveSessionDispatch(t.Context(), fixture.session.Id, uuid.New(), uuid.NewString())
		require.ErrorIs(t, err, ErrConflict)
	})

	t.Run("Given an admitted upgrade, when the Agent publishes a newer revision and the upgrade is requested again, assert that it joins the admitted upgrade and keeps its target", func(t *testing.T) {
		fixture := newUpgradeFixture(t)
		admitted := fixture.begin()
		fixture.publish("third")

		joined, err := fixture.client.BeginSessionUpgrade(t.Context(), fixture.session.Id)

		require.NoError(t, err)
		require.Equal(t, admitted.ID, joined.ID)
		require.Equal(t, "second", joined.TargetRevision)
	})

	t.Run("Given a Session on its Agent's latest revision, when an upgrade begins, assert that no operation starts", func(t *testing.T) {
		fixture := newUpgradeFixture(t)
		fixture.commit(fixture.begin())

		upgrade, err := fixture.client.BeginSessionUpgrade(t.Context(), fixture.session.Id)

		require.NoError(t, err)
		require.Empty(t, upgrade.TargetRevision)
		require.Equal(t, apiv1.RuntimeOperation_RUNTIME_OPERATION_NONE, upgrade.Instance.Operation)
		require.Equal(t, "second", upgrade.Instance.PreparedRevision)
	})

	for _, state := range []a2a.TaskState{a2a.TaskStateWorking, a2a.TaskStateInputRequired, a2a.TaskStateAuthRequired} {
		t.Run("Given a Session with a turn in "+string(state)+", when an upgrade begins, assert that it is refused and the Session stays idle", func(t *testing.T) {
			fixture := newUpgradeFixture(t)
			fixture.givenTask(state)

			_, err := fixture.client.BeginSessionUpgrade(t.Context(), fixture.session.Id)

			require.ErrorIs(t, err, ErrFailedPrecondition)
			fixture.assertIdleOn("first")
		})
	}

	t.Run("Given a Session whose last turn completed, when an upgrade begins, assert that it is admitted", func(t *testing.T) {
		fixture := newUpgradeFixture(t)
		fixture.givenTask(a2a.TaskStateCompleted)

		upgrade, err := fixture.client.BeginSessionUpgrade(t.Context(), fixture.session.Id)

		require.NoError(t, err)
		require.Equal(t, "second", upgrade.TargetRevision)
	})
}

func TestSessionUpgradeHarnessAdmission(t *testing.T) {
	t.Run("Given a Session whose Agent now runs on another harness, when an upgrade begins, assert that it is refused and the Session stays on its revision", func(t *testing.T) {
		fixture := newUpgradeFixture(t)
		fixture.publishOn("third", "codex")

		_, err := fixture.client.BeginSessionUpgrade(t.Context(), fixture.session.Id)

		require.ErrorIs(t, err, ErrFailedPrecondition)
		require.ErrorContains(t, err, "kagent")
		require.ErrorContains(t, err, "codex")
		fixture.assertIdleOn("first")
	})

	t.Run("Given a Session on a revision recorded without a harness, when an upgrade begins, assert that it is admitted", func(t *testing.T) {
		fixture := newUpgradeFixtureOn(t, "")

		upgrade, err := fixture.client.BeginSessionUpgrade(t.Context(), fixture.session.Id)

		require.NoError(t, err)
		require.Equal(t, "second", upgrade.TargetRevision)
	})

	t.Run("Given a latest revision recorded without a harness, when an upgrade begins, assert that it is admitted", func(t *testing.T) {
		fixture := newUpgradeFixture(t)
		fixture.publishOn("third", "")

		upgrade, err := fixture.client.BeginSessionUpgrade(t.Context(), fixture.session.Id)

		require.NoError(t, err)
		require.Equal(t, "third", upgrade.TargetRevision)
	})
}

func TestSessionUpgradeAgentIdentity(t *testing.T) {
	t.Run("Given a Session whose Agent was deleted and recreated under the same name, when an upgrade begins, assert that it is refused and the Session stays on its revision", func(t *testing.T) {
		fixture := newUpgradeFixture(t)
		recreated := AgentDefinition{Namespace: "team-a", AgentName: "assistant", AgentUID: "recreated-uid", DesiredRevision: "recreated"}
		require.NoError(t, fixture.client.UpsertAgentDefinition(t.Context(), recreated))
		require.NoError(t, recordErr(fixture.client.RecordRuntimeRevision(t.Context(), RuntimeRevision{
			Revision: "recreated", Namespace: "team-a", AgentName: "assistant", AgentUID: "recreated-uid", HarnessType: "kagent",
			SourceSnapshot: []byte("{}"), AgentCard: &a2apb.AgentCard{}, EgressDestinations: []string{},
			ActorTemplateAtespace: "team-a", ActorTemplateName: "recreated-actor-template", ActorTemplateUID: "recreated-actor-uid",
		}, RecordRevisionOptions{Ready: true})))

		_, err := fixture.client.BeginSessionUpgrade(t.Context(), fixture.session.Id)

		require.ErrorIs(t, err, ErrFailedPrecondition)
		fixture.assertIdleOn("first")
	})
}

func TestSessionUpgradePinsTargetRevision(t *testing.T) {
	t.Run("Given an admitted upgrade, when the Agent publishes a newer revision, assert that cleanup cannot collect the target", func(t *testing.T) {
		fixture := newUpgradeFixture(t)
		fixture.begin()

		fixture.publish("third")

		require.NotContains(t, fixture.unreferenced(), "second")
		require.NotContains(t, fixture.unreferenced(), "first")
	})

	t.Run("Given an upgrade that issued no runtime work, when it is aborted, assert that the target is released and the Session stays on its revision", func(t *testing.T) {
		fixture := newUpgradeFixture(t)
		upgrade := fixture.begin()
		fixture.publish("third")

		session, err := fixture.client.AbortSessionUpgrade(t.Context(), fixture.session.Id, upgrade.ID, uuid.Nil)

		require.NoError(t, err)
		require.Equal(t, "first", session.PreparedRevision)
		require.Nil(t, session.Failure)
		require.Contains(t, fixture.unreferenced(), "second")
		fixture.assertIdleOn("first")
		require.NoError(t, fixture.client.ReserveSessionDispatch(t.Context(), fixture.session.Id, uuid.New(), uuid.NewString()))
	})

	t.Run("Given a committed upgrade, when cleanup lists revisions, assert that the previous revision is released", func(t *testing.T) {
		fixture := newUpgradeFixture(t)

		fixture.commit(fixture.begin())

		require.Contains(t, fixture.unreferenced(), "first")
		require.NotContains(t, fixture.unreferenced(), "second")
	})
}

func TestSessionUpgradeCompletion(t *testing.T) {
	snapshot := SessionTaskSnapshot{Atespace: "team-a", URI: "s3://snapshots/upgraded", Fidelity: "SNAPSHOT_FIDELITY_VOLUMES"}

	t.Run("Given a claimed upgrade, when its executor commits, assert that the Session runs the target and the last turn restores the upgraded snapshot", func(t *testing.T) {
		fixture := newUpgradeFixture(t)
		task := fixture.givenTask(a2a.TaskStateCompleted)
		upgrade, executor := fixture.claim(fixture.begin())

		session, err := fixture.client.FinishSessionUpgrade(t.Context(), fixture.session.Id, upgrade.ID, executor, snapshot)

		require.NoError(t, err)
		require.Equal(t, "second", session.PreparedRevision)
		require.Equal(t, apiv1.RuntimeState_RUNTIME_STATE_READY, session.State)
		require.Equal(t, apiv1.RuntimeOperation_RUNTIME_OPERATION_NONE, session.Operation)
		fixture.assertIdleOn("second")
		uri, err := queryOne(t.Context(), fixture.client.db, `
			SELECT snapshot_uri FROM session_task WHERE id = $1
		`, pgx.RowTo[string], string(task.ID))
		require.NoError(t, err)
		require.Equal(t, snapshot.URI, uri)
		require.NoError(t, fixture.client.ReserveSessionDispatch(t.Context(), fixture.session.Id, uuid.New(), uuid.NewString()))
	})

	t.Run("Given a claimed upgrade, when another executor commits, assert that it conflicts and the upgrade stays pending", func(t *testing.T) {
		fixture := newUpgradeFixture(t)
		upgrade, _ := fixture.claim(fixture.begin())

		_, err := fixture.client.FinishSessionUpgrade(t.Context(), fixture.session.Id, upgrade.ID, uuid.New(), snapshot)

		require.ErrorIs(t, err, ErrConflict)
		joined := fixture.begin()
		require.Equal(t, upgrade.ID, joined.ID)
		require.Equal(t, "first", joined.Instance.PreparedRevision)
	})

	t.Run("Given a claimed upgrade, when it is released as unissued preparation, assert that it conflicts and the upgrade stays pending", func(t *testing.T) {
		fixture := newUpgradeFixture(t)
		upgrade, _ := fixture.claim(fixture.begin())

		_, err := fixture.client.AbortSessionUpgrade(t.Context(), fixture.session.Id, upgrade.ID, uuid.Nil)

		require.ErrorIs(t, err, ErrConflict, "possibly issued runtime work is never discarded as preparation")
		require.Equal(t, upgrade.ID, fixture.begin().ID)
	})

	t.Run("Given a claimed upgrade, when its executor reports the rollback, assert that the Session is idle on its original revision", func(t *testing.T) {
		fixture := newUpgradeFixture(t)
		upgrade, executor := fixture.claim(fixture.begin())

		session, err := fixture.client.AbortSessionUpgrade(t.Context(), fixture.session.Id, upgrade.ID, executor)

		require.NoError(t, err)
		require.Equal(t, "first", session.PreparedRevision)
		fixture.assertIdleOn("first")
		_, err = fixture.client.FinishSessionUpgrade(t.Context(), fixture.session.Id, upgrade.ID, executor, snapshot)
		require.ErrorIs(t, err, ErrConflict, "the aborted generation cannot commit later")
	})

	t.Run("Given a claimed upgrade, when the Session is deleted, assert that deletion supersedes it and releases the target", func(t *testing.T) {
		fixture := newUpgradeFixture(t)
		upgrade, executor := fixture.claim(fixture.begin())
		fixture.publish("third")

		deletion, err := fixture.client.BeginSessionOperation(t.Context(), fixture.session.Id, apiv1.RuntimeOperation_RUNTIME_OPERATION_DELETE, false)

		require.NoError(t, err, "an upgrade creates nothing, so even an issued one cannot block Delete")
		require.Equal(t, apiv1.RuntimeOperation_RUNTIME_OPERATION_DELETE, deletion.Instance.Operation)
		require.Contains(t, fixture.unreferenced(), "second")
		_, err = fixture.client.FinishSessionUpgrade(t.Context(), fixture.session.Id, upgrade.ID, executor, snapshot)
		require.ErrorIs(t, err, ErrConflict)
	})
}

// An upgrade attempt that died can leave the Actor running with nobody to
// repeat the upgrade, so idle suspension must still reach the Session.
func TestInterruptedSessionUpgradeIdleSuspension(t *testing.T) {
	t.Run("Given an upgrade whose attempt ended, when the runtime reports idle and suspension finishes, assert that the upgrade stays pending and the last turn keeps its snapshot", func(t *testing.T) {
		fixture := newUpgradeFixture(t)
		task := fixture.givenTask(a2a.TaskStateCompleted)
		upgrade, executor := fixture.claim(fixture.begin())
		require.NoError(t, fixture.client.ReleaseRuntimeOperation(t.Context(), fixture.session.Id, upgrade.ID, executor))

		require.NoError(t, fixture.client.ReportSessionIdle(t.Context(), fixture.session.Id))
		work, err := fixture.client.ClaimSessionQuiescence(t.Context())
		require.NoError(t, err)
		err = fixture.client.FinishSessionQuiescence(t.Context(), work,
			&SessionTaskSnapshot{Atespace: "team-a", URI: "s3://snapshots/interrupted", Fidelity: "SNAPSHOT_FIDELITY_VOLUMES"})

		require.NoError(t, err)
		require.Equal(t, fixture.session.Id, work.Session.Id)
		require.Equal(t, "second", work.UpgradeTarget)
		uri, err := queryOne(t.Context(), fixture.client.db, `
			SELECT snapshot_uri FROM session_task WHERE id = $1
		`, pgx.RowTo[string], string(task.ID))
		require.NoError(t, err)
		require.Equal(t, "s3://snapshots/idle", uri, "the snapshot may come from the target runtime, which the Session does not run yet")
		joined := fixture.begin()
		require.Equal(t, upgrade.ID, joined.ID)
		require.Equal(t, "second", joined.TargetRevision)
		fixture.commit(joined)
		fixture.assertIdleOn("second")
	})

	t.Run("Given an upgrade nobody claimed, when the runtime reports idle, assert that suspension can claim the Session", func(t *testing.T) {
		fixture := newUpgradeFixture(t)
		fixture.begin()

		require.NoError(t, fixture.client.ReportSessionIdle(t.Context(), fixture.session.Id))
		work, err := fixture.client.ClaimSessionQuiescence(t.Context())

		require.NoError(t, err)
		require.Equal(t, "second", work.UpgradeTarget)
	})

	t.Run("Given an upgrade attempt in flight, when the runtime reports idle, assert that the report conflicts and nothing can be claimed", func(t *testing.T) {
		fixture := newUpgradeFixture(t)
		fixture.claim(fixture.begin())

		err := fixture.client.ReportSessionIdle(t.Context(), fixture.session.Id)

		require.ErrorIs(t, err, ErrConflict)
		_, err = fixture.client.ClaimSessionQuiescence(t.Context())
		require.ErrorIs(t, err, ErrNotFound)
	})

	t.Run("Given idle suspension holding a Session whose upgrade is pending, when an attempt claims the upgrade, assert that it waits until the suspension finishes", func(t *testing.T) {
		fixture := newUpgradeFixture(t)
		upgrade := fixture.begin()
		require.NoError(t, fixture.client.ReportSessionIdle(t.Context(), fixture.session.Id))
		work, err := fixture.client.ClaimSessionQuiescence(t.Context())
		require.NoError(t, err)

		claimed, err := fixture.client.ClaimSessionOperation(t.Context(), fixture.session.Id, upgrade.ID, uuid.New())

		require.NoError(t, err)
		require.False(t, claimed)
		require.NoError(t, fixture.client.FinishSessionQuiescence(t.Context(), work, nil))
		fixture.commit(upgrade)
		fixture.assertIdleOn("second")
	})
}

func TestSessionUpgradeEgressTarget(t *testing.T) {
	source := RuntimeEgressSource{Kind: RuntimeEgressAgent, Namespace: "team-a", Name: "assistant"}

	t.Run("Given an upgrade in progress, when egress targets are listed, assert that the Session is listed under its target revision", func(t *testing.T) {
		fixture := newUpgradeFixture(t)
		fixture.begin()

		targets, err := fixture.client.ListRuntimeEgressSourceTargets(t.Context(), source, "", 10)

		require.NoError(t, err)
		require.Len(t, targets, 1)
		require.Equal(t, "second", targets[0].Revision)
		require.Equal(t, "second-actor-template", targets[0].TemplateName)
	})

	t.Run("Given an upgrade in progress, when an origin is granted to the Session, assert that the grant's actor target is the target revision", func(t *testing.T) {
		fixture := newUpgradeFixture(t)
		fixture.begin()

		target, err := fixture.client.AddSessionEgressGrant(t.Context(), fixture.session.Id, "https://api.example.com")

		require.NoError(t, err)
		require.Equal(t, "second", target.Revision)
		require.Equal(t, "second-actor-template", target.TemplateName)
	})

	t.Run("Given no upgrade, when egress targets are listed, assert that the Session is listed under its own revision", func(t *testing.T) {
		fixture := newUpgradeFixture(t)

		targets, err := fixture.client.ListRuntimeEgressSourceTargets(t.Context(), source, "", 10)

		require.NoError(t, err)
		require.Len(t, targets, 1)
		require.Equal(t, "first", targets[0].Revision)
	})
}

func TestSessionUpgradeEgressPolicy(t *testing.T) {
	t.Run("Given an upgrade to a revision with its own egress, when the Session's policy is read at each revision, assert that pinned revisions give their own base and others are refused", func(t *testing.T) {
		fixture := newUpgradeFixture(t)
		require.NoError(t, fixture.client.UpsertAgentDefinition(t.Context(), AgentDefinition{Namespace: "team-a", AgentName: "assistant", AgentUID: "assistant-uid", DesiredRevision: "third"}))
		require.NoError(t, recordErr(fixture.client.RecordRuntimeRevision(t.Context(), RuntimeRevision{
			Revision: "third", Namespace: "team-a", AgentName: "assistant", AgentUID: "assistant-uid", HarnessType: "kagent",
			SourceSnapshot: []byte("{}"), AgentCard: &a2apb.AgentCard{}, EgressDestinations: []string{"https://api.example.com:443"},
			ActorTemplateAtespace: "team-a", ActorTemplateName: "third-actor-template", ActorTemplateUID: "third-actor-uid",
		}, RecordRevisionOptions{Ready: true})))
		require.Equal(t, "third", fixture.begin().TargetRevision)

		target, _, targetErr := fixture.client.GetRuntimeEgressPolicy(t.Context(), fixture.session.Id, "third")
		prepared, _, preparedErr := fixture.client.GetRuntimeEgressPolicy(t.Context(), fixture.session.Id, "first")
		_, _, unpinnedErr := fixture.client.GetRuntimeEgressPolicy(t.Context(), fixture.session.Id, "second")

		require.NoError(t, targetErr)
		require.Equal(t, []string{"https://api.example.com:443"}, target.Destinations, "the target's base applies before the upgrade commits")
		require.NoError(t, preparedErr)
		require.Empty(t, prepared.Destinations)
		require.ErrorIs(t, unpinnedErr, ErrNotFound, "a revision the Session does not pin has no policy for it")
	})
}

func TestSessionAvailableRevision(t *testing.T) {
	t.Run("Given a Session behind its Agent, when it is read, assert that the newer revision is reported", func(t *testing.T) {
		fixture := newUpgradeFixture(t)

		owned, err := fixture.client.GetSession(t.Context(), fixture.session.Id, "alice")
		require.NoError(t, err)
		byID, err := fixture.client.GetSessionByID(t.Context(), fixture.session.Id)
		require.NoError(t, err)
		listed, err := fixture.client.ListSessions(t.Context(), SessionQuery{UserID: "alice", Limit: 10})
		require.NoError(t, err)

		require.Equal(t, "second", owned.AvailableRevision)
		require.Equal(t, "second", byID.AvailableRevision)
		require.Len(t, listed, 1)
		require.Equal(t, "second", listed[0].AvailableRevision)
	})

	t.Run("Given a Session upgraded to the latest revision, when it is read, assert that no newer revision is reported", func(t *testing.T) {
		fixture := newUpgradeFixture(t)
		fixture.commit(fixture.begin())

		session, err := fixture.client.GetSession(t.Context(), fixture.session.Id, "alice")

		require.NoError(t, err)
		require.Equal(t, "second", session.PreparedRevision)
		require.Empty(t, session.AvailableRevision)
	})
}

// upgradeFixture is a ready Session on revision "first" of an Agent that has
// since published "second", its latest.
type upgradeFixture struct {
	t       *testing.T
	client  *Client
	session *apiv1.Session
}

func newUpgradeFixture(t *testing.T) *upgradeFixture {
	t.Helper()
	return newUpgradeFixtureOn(t, "kagent")
}

// newUpgradeFixtureOn records revision "first" with the given harness type;
// "second" is recorded on kagent.
func newUpgradeFixtureOn(t *testing.T, harness string) *upgradeFixture {
	t.Helper()
	client := NewClient(setupTestDB(t), "public")
	sessionFixture(t, client, t.Context(), "team-a", "first", "assistant", harness)
	session, _, err := client.CreateSession(t.Context(), newSessionRequest(uuid.NewString(), "assistant", "kagent", ""), uuid.NewString())
	require.NoError(t, err)
	session, err = markSessionReady(t.Context(), client, session.Id, "agent.example")
	require.NoError(t, err)
	fixture := &upgradeFixture{t: t, client: client, session: session}
	fixture.publish("second")
	return fixture
}

// publish makes revision the Agent's latest successful revision.
func (f *upgradeFixture) publish(revision string) {
	f.t.Helper()
	f.publishOn(revision, "kagent")
}

// publishOn makes a revision recorded with the given harness type the Agent's
// latest successful revision.
func (f *upgradeFixture) publishOn(revision, harness string) {
	f.t.Helper()
	sessionFixture(f.t, f.client, f.t.Context(), "team-a", revision, "assistant", harness)
}

func (f *upgradeFixture) begin() *SessionUpgrade {
	f.t.Helper()
	upgrade, err := f.client.BeginSessionUpgrade(f.t.Context(), f.session.Id)
	require.NoError(f.t, err)
	return upgrade
}

func (f *upgradeFixture) claim(upgrade *SessionUpgrade) (*SessionUpgrade, uuid.UUID) {
	f.t.Helper()
	executor := uuid.New()
	claimed, err := f.client.ClaimSessionOperation(f.t.Context(), f.session.Id, upgrade.ID, executor)
	require.NoError(f.t, err)
	require.True(f.t, claimed)
	return upgrade, executor
}

func (f *upgradeFixture) commit(upgrade *SessionUpgrade) {
	f.t.Helper()
	upgrade, executor := f.claim(upgrade)
	_, err := f.client.FinishSessionUpgrade(f.t.Context(), f.session.Id, upgrade.ID, executor,
		SessionTaskSnapshot{Atespace: "team-a", URI: "s3://snapshots/committed", Fidelity: "SNAPSHOT_FIDELITY_VOLUMES"})
	require.NoError(f.t, err)
}

// givenTask records a turn whose latest saved state is state.
func (f *upgradeFixture) givenTask(state a2a.TaskState) *a2a.Task {
	f.t.Helper()
	task := newSessionTask(uuid.NewString(), "initial")
	task.ContextID = f.session.ContextId
	_, err := f.client.CreateRuntimeTask(f.t.Context(), f.session.Id, taskMutationHash("initial request"), task, "")
	require.NoError(f.t, err)
	if state != a2a.TaskStateWorking {
		task.Status = a2a.TaskStatus{State: state, Message: a2a.NewMessage(a2a.MessageRoleAgent, a2a.NewTextPart("done"))}
		idle := &SessionTaskSnapshot{Atespace: "team-a", URI: "s3://snapshots/idle", Fidelity: "SNAPSHOT_FIDELITY_VOLUMES"}
		require.NoError(f.t, saveRuntimeTask(f.t, f.client, f.session.Id, task, task, idle))
	}
	return task
}

func (f *upgradeFixture) assertIdleOn(revision string) {
	f.t.Helper()
	session, err := f.client.GetSessionByID(f.t.Context(), f.session.Id)
	require.NoError(f.t, err)
	require.True(f.t, LifecycleIdle(session))
	require.Equal(f.t, revision, session.PreparedRevision)
}

func (f *upgradeFixture) unreferenced() []string {
	f.t.Helper()
	artifacts, err := f.client.ListUnreferencedRuntimeRevisions(f.t.Context())
	require.NoError(f.t, err)
	revisions := make([]string, 0, len(artifacts))
	for _, artifact := range artifacts {
		revisions = append(revisions, artifact.Revision)
	}
	return revisions
}
