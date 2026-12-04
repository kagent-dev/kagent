package database

import (
	"testing"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
)

func TestSessionUpgradeAdmission(t *testing.T) {
	t.Run("Given a ready Session behind its Agent, when an upgrade begins without a target, assert that the latest revision is pinned and sends are refused", func(t *testing.T) {
		fixture := newUpgradeFixture(t)

		upgrade, err := fixture.client.BeginSessionUpgrade(t.Context(), fixture.session.Id, "")

		require.NoError(t, err)
		require.Equal(t, "third", upgrade.TargetRevision)
		require.Equal(t, apiv1.RuntimeOperation_RUNTIME_OPERATION_UPGRADE, upgrade.Instance.Operation)
		require.Equal(t, apiv1.RuntimeState_RUNTIME_STATE_READY, upgrade.Instance.State)
		require.Equal(t, "first", upgrade.Instance.PreparedRevision)
		err = fixture.client.ReserveSessionDispatch(t.Context(), fixture.session.Id, uuid.New(), uuid.NewString())
		require.ErrorIs(t, err, ErrConflict)
	})

	t.Run("Given an admitted upgrade, when the same upgrade is requested again, assert that it joins the admitted generation", func(t *testing.T) {
		fixture := newUpgradeFixture(t)
		admitted := fixture.begin("second")

		implicit, implicitErr := fixture.client.BeginSessionUpgrade(t.Context(), fixture.session.Id, "")
		explicit, explicitErr := fixture.client.BeginSessionUpgrade(t.Context(), fixture.session.Id, "second")

		require.NoError(t, implicitErr)
		require.NoError(t, explicitErr)
		require.Equal(t, admitted.ID, implicit.ID)
		require.Equal(t, admitted.ID, explicit.ID)
		require.Equal(t, "second", implicit.TargetRevision, "a request without a target joins whatever is in progress")
	})

	t.Run("Given an admitted upgrade, when another target is requested, assert that the request conflicts and the pin is unchanged", func(t *testing.T) {
		fixture := newUpgradeFixture(t)
		admitted := fixture.begin("second")

		_, err := fixture.client.BeginSessionUpgrade(t.Context(), fixture.session.Id, "third")

		require.ErrorIs(t, err, ErrConflict)
		joined := fixture.begin("")
		require.Equal(t, admitted.ID, joined.ID)
		require.Equal(t, "second", joined.TargetRevision)
	})

	t.Run("Given a Session on its Agent's latest revision, when an upgrade begins, assert that no operation starts", func(t *testing.T) {
		fixture := newUpgradeFixture(t)
		fixture.commit(fixture.begin(""))

		upgrade, err := fixture.client.BeginSessionUpgrade(t.Context(), fixture.session.Id, "")

		require.NoError(t, err)
		require.Empty(t, upgrade.TargetRevision)
		require.Equal(t, apiv1.RuntimeOperation_RUNTIME_OPERATION_NONE, upgrade.Instance.Operation)
		require.Equal(t, "third", upgrade.Instance.PreparedRevision)
	})

	for _, scenario := range []struct {
		name   string
		target func(*upgradeFixture) string
	}{
		{name: "a revision of another Agent", target: func(f *upgradeFixture) string {
			sessionFixture(f.t, f.client, f.t.Context(), "team-a", "foreign", "other", "kagent")
			return "foreign"
		}},
		{name: "an unknown revision", target: func(*upgradeFixture) string { return "missing" }},
	} {
		t.Run("Given a ready Session, when an upgrade targets "+scenario.name+", assert that it is refused and the Session stays idle", func(t *testing.T) {
			fixture := newUpgradeFixture(t)

			_, err := fixture.client.BeginSessionUpgrade(t.Context(), fixture.session.Id, scenario.target(fixture))

			require.ErrorIs(t, err, ErrFailedPrecondition)
			fixture.assertIdleOn("first")
		})
	}

	for _, state := range []a2a.TaskState{a2a.TaskStateWorking, a2a.TaskStateInputRequired, a2a.TaskStateAuthRequired} {
		t.Run("Given a Session with a turn in "+string(state)+", when an upgrade begins, assert that it is refused and the Session stays idle", func(t *testing.T) {
			fixture := newUpgradeFixture(t)
			fixture.givenTask(state)

			_, err := fixture.client.BeginSessionUpgrade(t.Context(), fixture.session.Id, "")

			require.ErrorIs(t, err, ErrFailedPrecondition)
			fixture.assertIdleOn("first")
		})
	}

	t.Run("Given a Session whose last turn completed, when an upgrade begins, assert that it is admitted", func(t *testing.T) {
		fixture := newUpgradeFixture(t)
		fixture.givenTask(a2a.TaskStateCompleted)

		upgrade, err := fixture.client.BeginSessionUpgrade(t.Context(), fixture.session.Id, "")

		require.NoError(t, err)
		require.Equal(t, "third", upgrade.TargetRevision)
	})
}

func TestSessionUpgradePinsTargetRevision(t *testing.T) {
	t.Run("Given a superseded revision no Session uses, when an upgrade targets it, assert that cleanup cannot collect it", func(t *testing.T) {
		fixture := newUpgradeFixture(t)
		require.Contains(t, fixture.unreferenced(), "second")

		fixture.begin("second")

		require.NotContains(t, fixture.unreferenced(), "second")
		require.NotContains(t, fixture.unreferenced(), "first")
	})

	t.Run("Given an upgrade that issued no runtime work, when it is aborted, assert that the target is released and the Session stays on its revision", func(t *testing.T) {
		fixture := newUpgradeFixture(t)
		upgrade := fixture.begin("second")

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

		fixture.commit(fixture.begin("second"))

		require.Contains(t, fixture.unreferenced(), "first")
		require.NotContains(t, fixture.unreferenced(), "second")
	})
}

func TestSessionUpgradeCompletion(t *testing.T) {
	snapshot := SessionTaskSnapshot{Atespace: "team-a", URI: "s3://snapshots/upgraded", Fidelity: "SNAPSHOT_FIDELITY_VOLUMES"}

	t.Run("Given a claimed upgrade, when its executor commits, assert that the Session runs the target and the last turn restores the upgraded snapshot", func(t *testing.T) {
		fixture := newUpgradeFixture(t)
		task := fixture.givenTask(a2a.TaskStateCompleted)
		upgrade, executor := fixture.claim(fixture.begin(""))

		session, err := fixture.client.FinishSessionUpgrade(t.Context(), fixture.session.Id, upgrade.ID, executor, snapshot)

		require.NoError(t, err)
		require.Equal(t, "third", session.PreparedRevision)
		require.Equal(t, apiv1.RuntimeState_RUNTIME_STATE_READY, session.State)
		require.Equal(t, apiv1.RuntimeOperation_RUNTIME_OPERATION_NONE, session.Operation)
		fixture.assertIdleOn("third")
		uri, err := queryOne(t.Context(), fixture.client.db, `
			SELECT snapshot_uri FROM session_task WHERE id = $1
		`, pgx.RowTo[string], string(task.ID))
		require.NoError(t, err)
		require.Equal(t, snapshot.URI, uri)
		require.NoError(t, fixture.client.ReserveSessionDispatch(t.Context(), fixture.session.Id, uuid.New(), uuid.NewString()))
	})

	t.Run("Given a claimed upgrade, when another executor commits, assert that it conflicts and the upgrade stays pending", func(t *testing.T) {
		fixture := newUpgradeFixture(t)
		upgrade, _ := fixture.claim(fixture.begin(""))

		_, err := fixture.client.FinishSessionUpgrade(t.Context(), fixture.session.Id, upgrade.ID, uuid.New(), snapshot)

		require.ErrorIs(t, err, ErrConflict)
		joined := fixture.begin("")
		require.Equal(t, upgrade.ID, joined.ID)
		require.Equal(t, "first", joined.Instance.PreparedRevision)
	})

	t.Run("Given a claimed upgrade, when it is released as unissued preparation, assert that it conflicts and the upgrade stays pending", func(t *testing.T) {
		fixture := newUpgradeFixture(t)
		upgrade, _ := fixture.claim(fixture.begin(""))

		_, err := fixture.client.AbortSessionUpgrade(t.Context(), fixture.session.Id, upgrade.ID, uuid.Nil)

		require.ErrorIs(t, err, ErrConflict, "possibly issued runtime work is never discarded as preparation")
		require.Equal(t, upgrade.ID, fixture.begin("").ID)
	})

	t.Run("Given a claimed upgrade, when its executor reports the rollback, assert that the Session is idle on its original revision", func(t *testing.T) {
		fixture := newUpgradeFixture(t)
		upgrade, executor := fixture.claim(fixture.begin(""))

		session, err := fixture.client.AbortSessionUpgrade(t.Context(), fixture.session.Id, upgrade.ID, executor)

		require.NoError(t, err)
		require.Equal(t, "first", session.PreparedRevision)
		fixture.assertIdleOn("first")
		_, err = fixture.client.FinishSessionUpgrade(t.Context(), fixture.session.Id, upgrade.ID, executor, snapshot)
		require.ErrorIs(t, err, ErrConflict, "the aborted generation cannot commit later")
	})

	t.Run("Given a claimed upgrade, when the Session is deleted, assert that deletion supersedes it and releases the target", func(t *testing.T) {
		fixture := newUpgradeFixture(t)
		upgrade, executor := fixture.claim(fixture.begin("second"))

		deletion, err := fixture.client.BeginSessionOperation(t.Context(), fixture.session.Id, apiv1.RuntimeOperation_RUNTIME_OPERATION_DELETE, false)

		require.NoError(t, err, "an upgrade creates nothing, so even an issued one cannot block Delete")
		require.Equal(t, apiv1.RuntimeOperation_RUNTIME_OPERATION_DELETE, deletion.Instance.Operation)
		require.Contains(t, fixture.unreferenced(), "second")
		_, err = fixture.client.FinishSessionUpgrade(t.Context(), fixture.session.Id, upgrade.ID, executor, snapshot)
		require.ErrorIs(t, err, ErrConflict)
	})
}

func TestSessionUpgradeEgressTarget(t *testing.T) {
	source := RuntimeEgressSource{Kind: RuntimeEgressAgent, Namespace: "team-a", Name: "assistant"}

	t.Run("Given an upgrade in progress, when egress targets are listed, assert that the Session is listed under its target revision", func(t *testing.T) {
		fixture := newUpgradeFixture(t)
		fixture.begin("second")

		targets, err := fixture.client.ListRuntimeEgressSourceTargets(t.Context(), source, "", 10)

		require.NoError(t, err)
		require.Len(t, targets, 1)
		require.Equal(t, "second", targets[0].Revision)
		require.Equal(t, "second-actor-template", targets[0].TemplateName)
	})

	t.Run("Given no upgrade, when egress targets are listed, assert that the Session is listed under its own revision", func(t *testing.T) {
		fixture := newUpgradeFixture(t)

		targets, err := fixture.client.ListRuntimeEgressSourceTargets(t.Context(), source, "", 10)

		require.NoError(t, err)
		require.Len(t, targets, 1)
		require.Equal(t, "first", targets[0].Revision)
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

		require.Equal(t, "third", owned.AvailableRevision)
		require.Equal(t, "third", byID.AvailableRevision)
		require.Len(t, listed, 1)
		require.Equal(t, "third", listed[0].AvailableRevision)
	})

	t.Run("Given a Session upgraded to the latest revision, when it is read, assert that no newer revision is reported", func(t *testing.T) {
		fixture := newUpgradeFixture(t)
		fixture.commit(fixture.begin(""))

		session, err := fixture.client.GetSession(t.Context(), fixture.session.Id, "alice")

		require.NoError(t, err)
		require.Equal(t, "third", session.PreparedRevision)
		require.Empty(t, session.AvailableRevision)
	})
}

// upgradeFixture is a ready Session on revision "first" of an Agent that has
// since published "second" and then "third", its latest.
type upgradeFixture struct {
	t       *testing.T
	client  *Client
	session *apiv1.Session
}

func newUpgradeFixture(t *testing.T) *upgradeFixture {
	t.Helper()
	client := NewClient(setupTestDB(t), "public")
	sessionFixture(t, client, t.Context(), "team-a", "first", "assistant", "kagent")
	session, _, err := client.CreateSession(t.Context(), newSessionRequest(uuid.NewString(), "assistant", "kagent", ""), uuid.NewString())
	require.NoError(t, err)
	session, err = markSessionReady(t.Context(), client, session.Id, "agent.example")
	require.NoError(t, err)
	sessionFixture(t, client, t.Context(), "team-a", "second", "assistant", "kagent")
	sessionFixture(t, client, t.Context(), "team-a", "third", "assistant", "kagent")
	return &upgradeFixture{t: t, client: client, session: session}
}

func (f *upgradeFixture) begin(target string) *SessionUpgrade {
	f.t.Helper()
	upgrade, err := f.client.BeginSessionUpgrade(f.t.Context(), f.session.Id, target)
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
