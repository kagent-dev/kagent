package database

import (
	"testing"
	"time"

	a2apb "github.com/a2aproject/a2a-go/v2/a2apb/v1"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
)

// applyAgent stores what one cluster's controller does for a ready "assistant" Agent.
func applyAgent(t *testing.T, client *Client, uid, revision string) {
	t.Helper()
	require.NoError(t, client.UpsertAgentDefinition(t.Context(), AgentDefinition{
		Namespace: "team-a", AgentName: "assistant", AgentUID: uid, DesiredRevision: revision,
	}))
	require.NoError(t, recordErr(client.RecordRuntimeRevision(t.Context(), RuntimeRevision{
		Revision: revision, Namespace: "team-a", AgentName: "assistant", AgentUID: uid, HarnessType: "kagent",
		SourceSnapshot: []byte("{}"), AgentCard: &a2apb.AgentCard{}, EgressDestinations: []string{},
		ActorTemplateAtespace: "team-a", ActorTemplateName: revision + "-template", ActorTemplateUID: revision + "-template-uid",
	}, RecordRevisionOptions{Ready: true})))
}

func startSession(t *testing.T, client *Client) (*apiv1.Session, error) {
	t.Helper()
	session, _, err := client.CreateSession(t.Context(), newSessionRequest(uuid.NewString(), "assistant", "kagent", ""), uuid.NewString())
	return session, err
}

func requireSessionRevision(t *testing.T, client *Client, revision string) {
	t.Helper()
	session, err := startSession(t, client)
	require.NoError(t, err)
	require.Equal(t, revision, session.PreparedRevision)
}

func requireUnreferenced(t *testing.T, client *Client, revisions ...string) {
	t.Helper()
	artifacts, err := client.ListUnreferencedRuntimeRevisions(t.Context())
	require.NoError(t, err)
	var got []string
	for _, artifact := range artifacts {
		got = append(got, artifact.Revision)
	}
	require.ElementsMatch(t, revisions, got)
}

func TestClustersSharingADatabase(t *testing.T) {
	clusters := func(t *testing.T) (*Client, *Client) {
		db := setupTestDB(t)
		return NewClient(db, "public", WithLocalCluster("a")), NewClient(db, "public", WithLocalCluster("b"))
	}

	t.Run("Given B applied an Agent, when A applies it too, assert that each cluster keeps its own definition", func(t *testing.T) {
		a, b := clusters(t)
		applyAgent(t, b, "uid-b", "revision-b")
		applyAgent(t, a, "uid-a", "revision-a")

		requireSessionRevision(t, a, "revision-a")
		requireSessionRevision(t, b, "revision-b")
		requireUnreferenced(t, a)
	})

	t.Run("Given both clusters applied an Agent, when A deletes it, assert that only B starts sessions", func(t *testing.T) {
		a, b := clusters(t)
		applyAgent(t, a, "uid-a", "revision-a")
		applyAgent(t, b, "uid-b", "revision-b")

		require.NoError(t, a.RetireAgentIdentities(t.Context(), "team-a", "assistant"))

		_, err := startSession(t, a)
		require.ErrorIs(t, err, ErrNotFound)
		requireSessionRevision(t, b, "revision-b")
		requireUnreferenced(t, b, "revision-a")
	})

	t.Run("Given a session that B started, when A upgrades it after B's Agent changed, assert that it targets B's new revision", func(t *testing.T) {
		a, b := clusters(t)
		applyAgent(t, a, "uid-a", "revision-a")
		applyAgent(t, b, "uid-b", "revision-b")
		session, err := startSession(t, b)
		require.NoError(t, err)
		_, err = markSessionReady(t.Context(), b, session.Id, "session.example")
		require.NoError(t, err)
		applyAgent(t, b, "uid-b", "revision-b2")

		upgrade, err := a.BeginSessionUpgrade(t.Context(), session.Id)

		require.NoError(t, err)
		require.Equal(t, "revision-b2", upgrade.TargetRevision)
	})

	t.Run("Given an Agent stored without a cluster name, when a named cluster starts a session, assert that it uses that definition", func(t *testing.T) {
		db := setupTestDB(t)
		applyAgent(t, NewClient(db, "public"), "uid", "revision")

		requireSessionRevision(t, NewClient(db, "public", WithLocalCluster("a")), "revision")
	})

	t.Run("Given an Agent stored without a cluster name, when a named cluster stores its recreation, assert that the old one is retired", func(t *testing.T) {
		db := setupTestDB(t)
		applyAgent(t, NewClient(db, "public"), "old-uid", "old-revision")
		a := NewClient(db, "public", WithLocalCluster("a"))

		applyAgent(t, a, "new-uid", "new-revision")

		requireSessionRevision(t, a, "new-revision")
		requireUnreferenced(t, a, "old-revision")
	})

	t.Run("Given an Agent that a cluster claimed, when another cluster applies it, assert that the claim holds", func(t *testing.T) {
		db := setupTestDB(t)
		applyAgent(t, NewClient(db, "public"), "uid-a", "revision-a")
		a, b := NewClient(db, "public", WithLocalCluster("a")), NewClient(db, "public", WithLocalCluster("b"))
		applyAgent(t, a, "uid-a", "revision-a")

		applyAgent(t, b, "uid-b", "revision-b")

		requireSessionRevision(t, a, "revision-a")
		requireSessionRevision(t, b, "revision-b")
	})

	t.Run("Given a cluster without a name shares the database, when a named cluster starts a session, assert that it uses its own definition", func(t *testing.T) {
		db := setupTestDB(t)
		a := NewClient(db, "public", WithLocalCluster("a"))
		applyAgent(t, a, "uid-a", "revision-a")
		applyAgent(t, NewClient(db, "public"), "uid-b", "revision-b")

		requireSessionRevision(t, a, "revision-a")
	})

	t.Run("Given B applied a SandboxTemplate, when A applies it too, assert that B still creates Sandboxes", func(t *testing.T) {
		a, b := clusters(t)
		for _, cluster := range []struct {
			client        *Client
			uid, revision string
		}{{b, "uid-b", "revision-b"}, {a, "uid-a", "revision-a"}} {
			require.NoError(t, cluster.client.UpsertSandboxTemplateDefinition(t.Context(), SandboxTemplateDefinition{
				Namespace: "team-a", SandboxTemplateName: "scratch", SandboxTemplateUID: cluster.uid, DesiredRevision: cluster.revision,
			}))
			require.NoError(t, recordErr(cluster.client.RecordSandboxRevision(t.Context(), SandboxRevision{
				RuntimeArtifact: RuntimeArtifact{Revision: cluster.revision, Namespace: "team-a", ActorTemplateAtespace: "team-a",
					ActorTemplateName: cluster.revision, ActorTemplateUID: cluster.revision + "-template-uid"},
				SandboxTemplateName: "scratch", SandboxTemplateUID: cluster.uid, SourceSnapshot: []byte(`{}`),
			}, RecordRevisionOptions{Ready: true})))
		}

		sandbox, _, err := b.CreateSandbox(t.Context(), &apiv1.Sandbox{
			Id: uuid.NewString(), Creator: "alice",
			SandboxTemplate: &apiv1.ResourceReference{Namespace: "team-a", Name: "scratch"},
		}, "request", SandboxCreateOptions{RequestHash: make([]byte, 32), TemplateUID: "uid-b", TTL: time.Hour})

		require.NoError(t, err)
		require.Equal(t, "revision-b", sandbox.PreparedRevision)
		requireUnreferenced(t, b)
	})
}
