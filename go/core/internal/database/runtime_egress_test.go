package database

import (
	"context"
	"fmt"
	"slices"
	"testing"

	a2apb "github.com/a2aproject/a2a-go/v2/a2apb/v1"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
	"github.com/kagent-dev/kagent/go/core/internal/egress"
	"github.com/kagent-dev/kagent/go/core/pkg/egresspolicy"
)

func TestRuntimeEgressRetainsSourceAndListsSuspendedActors(t *testing.T) {
	client := NewClient(setupTestDB(t), "public")
	ctx := t.Context()
	revision := RuntimeRevision{Revision: "agent", Namespace: "team-a", AgentName: "scratch", AgentUID: "old-uid", SourceSnapshot: []byte(`{}`), AgentCard: &a2apb.AgentCard{}, ActorTemplateAtespace: "team-a", ActorTemplateName: "runtime", TokenPassthroughTargets: []egresspolicy.GatewayTarget{{Origin: "https://model.example.com:443", Header: "authorization"}}, EgressDestinations: []string{"https://model.example.com:443"}}
	upsertErr := client.UpsertAgentDefinition(ctx, AgentDefinition{Namespace: "team-a", AgentName: "scratch", AgentUID: "old-uid", DesiredRevision: "agent"})
	require.NoError(t, upsertErr)
	require.NoError(t, recordErr(client.RecordRuntimeRevision(ctx, revision, RecordRevisionOptions{Ready: true})))
	instance, _, err := client.CreateSession(ctx, newSessionRequest(uuid.NewString(), "scratch", "kagent", ""), "request")
	require.NoError(t, err)
	pendingTargets, err := client.ListRuntimeEgressSourceTargets(ctx, RuntimeEgressSource{Kind: RuntimeEgressAgent, Namespace: "team-a", Name: "scratch"}, "", 10)
	require.NoError(t, err)
	require.Empty(t, pendingTargets, "unissued creations cannot have actors")
	op, err := client.BeginSessionOperation(ctx, instance.Id, apiv1.RuntimeOperation_RUNTIME_OPERATION_CREATE, false)
	require.NoError(t, err)
	executor := uuid.New()
	claimed, err := client.ClaimSessionOperation(ctx, instance.Id, op.ID, executor)
	require.NoError(t, err)
	require.True(t, claimed)
	pendingTargets, err = client.ListRuntimeEgressSourceTargets(ctx, RuntimeEgressSource{Kind: RuntimeEgressAgent, Namespace: "team-a", Name: "scratch"}, "", 10)
	require.NoError(t, err)
	require.Len(t, pendingTargets, 1, "a claimed creation may already have allocated an actor")
	require.Empty(t, pendingTargets[0].ActorUID, "creation has not yet persisted the actor UID")
	_, err = client.FinishSessionOperation(ctx, instance.Id, op.ID, executor, "actor.example.com", "actor-uid", "")
	require.NoError(t, err)
	op, err = client.BeginSessionOperation(ctx, instance.Id, apiv1.RuntimeOperation_RUNTIME_OPERATION_SUSPEND, false)
	require.NoError(t, err)
	executor = uuid.New()
	claimed, err = client.ClaimSessionOperation(ctx, instance.Id, op.ID, executor)
	require.NoError(t, err)
	require.True(t, claimed)
	_, err = client.FinishSessionOperation(ctx, instance.Id, op.ID, executor, "", "", "")
	require.NoError(t, err)
	// A recreated Agent must not transfer authorization to an old pinned session.
	upsertErr = client.UpsertAgentDefinition(ctx, AgentDefinition{Namespace: "team-a", AgentName: "scratch", AgentUID: "new-uid", DesiredRevision: "pending"})
	require.NoError(t, upsertErr)
	sandbox, options := sandboxFixture(t, client, "sandbox")
	created, _, err := client.CreateSandbox(ctx, sandbox, "sandbox", options)
	require.NoError(t, err)
	sandboxOp, err := client.BeginSandboxOperation(ctx, created.Id, apiv1.RuntimeOperation_RUNTIME_OPERATION_CREATE)
	require.NoError(t, err)
	claimed, err = client.ClaimSandboxOperation(ctx, created.Id, sandboxOp.ID, uuid.New())
	require.NoError(t, err)
	require.True(t, claimed)
	// Both kinds deliberately share a name; source filtering must preserve kind.
	for _, test := range []struct {
		source RuntimeEgressSource
		want   string
	}{
		{RuntimeEgressSource{Kind: RuntimeEgressAgent, Namespace: "team-a", Name: "scratch"}, instance.Id},
		{RuntimeEgressSource{Kind: RuntimeEgressSandbox, Namespace: "team-a", Name: "scratch"}, created.Id},
		{RuntimeEgressSource{Kind: RuntimeEgressAgent, Namespace: "other", Name: "scratch"}, ""},
		{RuntimeEgressSource{Kind: RuntimeEgressAgent, Namespace: "team-a", Name: "unrelated"}, ""},
	} {
		targets, err := client.ListRuntimeEgressSourceTargets(ctx, test.source, "", 10)
		require.NoError(t, err)
		if test.want == "" {
			require.Empty(t, targets)
		} else {
			require.Len(t, targets, 1)
			require.Equal(t, test.want, targets[0].ID)
			if test.source.Kind == RuntimeEgressAgent {
				require.Equal(t, "actor-uid", targets[0].ActorUID)
			} else {
				require.Empty(t, targets[0].ActorUID)
			}
		}
	}
	for _, kind := range []RuntimeEgressSourceKind{"", "typo"} {
		_, err := client.ListRuntimeEgressSourceTargets(ctx, RuntimeEgressSource{Kind: kind, Namespace: "team-a", Name: "scratch"}, "", 10)
		require.Error(t, err)
	}
	// Page multiple allocated instances of one source without visiting other kinds.
	sandbox.Id = uuid.NewString()
	secondSandbox, _, err := client.CreateSandbox(ctx, sandbox, "second-sandbox", options)
	require.NoError(t, err)
	sandboxOp, err = client.BeginSandboxOperation(ctx, secondSandbox.Id, apiv1.RuntimeOperation_RUNTIME_OPERATION_CREATE)
	require.NoError(t, err)
	claimed, err = client.ClaimSandboxOperation(ctx, secondSandbox.Id, sandboxOp.ID, uuid.New())
	require.NoError(t, err)
	require.True(t, claimed)
	source := RuntimeEgressSource{Kind: RuntimeEgressSandbox, Namespace: "team-a", Name: "scratch"}
	first, err := client.ListRuntimeEgressSourceTargets(ctx, source, "", 1)
	require.NoError(t, err)
	require.Len(t, first, 1)
	second, err := client.ListRuntimeEgressSourceTargets(ctx, source, first[0].ID, 1)
	require.NoError(t, err)
	require.Len(t, second, 1)
	require.ElementsMatch(t, []string{created.Id, secondSandbox.Id}, []string{first[0].ID, second[0].ID})
	last, err := client.ListRuntimeEgressSourceTargets(ctx, source, second[0].ID, 1)
	require.NoError(t, err)
	require.Empty(t, last)
	_, err = client.BeginSessionOperation(ctx, instance.Id, apiv1.RuntimeOperation_RUNTIME_OPERATION_DELETE, false)
	require.NoError(t, err)
	remaining, err := client.ListRuntimeEgressSourceTargets(ctx, RuntimeEgressSource{Kind: RuntimeEgressAgent, Namespace: "team-a", Name: "scratch"}, "", 10)
	require.NoError(t, err)
	require.Empty(t, remaining)
}

func TestRuntimeEgressTokenOriginsAreNotGrants(t *testing.T) {
	many := make([]string, 257)
	for i := range many {
		many[i] = fmt.Sprintf("https://model-%d.example.com", i)
	}
	for _, test := range []struct {
		name    string
		origins []string
	}{
		{"more origins than policy rules", many},
		{"different protocols on the same port", []string{"http://model.example.com:443", "https://model.example.com:443"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			client := NewClient(setupTestDB(t), "public")
			ctx := t.Context()
			var targets []egresspolicy.GatewayTarget
			for _, origin := range test.origins {
				targets = append(targets, egresspolicy.GatewayTarget{Origin: origin, Header: "authorization"})
			}
			require.NoError(t, recordErr(client.RecordRuntimeRevision(ctx, RuntimeRevision{
				Revision: "revision", Namespace: "team", AgentName: "source", AgentUID: "uid",
				SourceSnapshot: []byte(`{}`), AgentCard: &a2apb.AgentCard{}, ActorTemplateAtespace: "team", ActorTemplateName: "runtime",
				TokenPassthroughTargets: targets,
			}, RecordRevisionOptions{})))
			policy, _, err := client.GetRuntimeEgressPolicy(ctx, instanceFixture(t, client, RuntimeEgressAgent, "revision"), "revision")
			require.NoError(t, err)
			require.Empty(t, policy.Destinations, "token origins constrain credentials without granting network access")
		})
	}
}

func TestRuntimeEgressCanonicalTokenOriginWithholdsCredentials(t *testing.T) {
	client := NewClient(setupTestDB(t), "public")
	ctx := t.Context()
	err := client.UpsertAgentDefinition(ctx, AgentDefinition{Namespace: "team", AgentName: "source", AgentUID: "uid", EgressGrant: egress.Access{
		Destinations: []string{"https://model.example.com"},
		Credentials:  []egress.Credential{{Origin: "https://model.example.com", Header: "authorization", URI: "ate-secret://k8s.io/default/team/model/token"}},
	}})
	require.NoError(t, err)
	require.NoError(t, recordErr(client.RecordRuntimeRevision(ctx, RuntimeRevision{
		Revision: "revision", Namespace: "team", AgentName: "source", AgentUID: "uid",
		SourceSnapshot: []byte(`{}`), AgentCard: &a2apb.AgentCard{}, ActorTemplateAtespace: "team", ActorTemplateName: "runtime",
		TokenPassthroughTargets: []egresspolicy.GatewayTarget{{Origin: "https://MODEL.example.com.", Header: "Authorization"}},
	}, RecordRevisionOptions{})))
	policy, _, err := client.GetRuntimeEgressPolicy(ctx, instanceFixture(t, client, RuntimeEgressAgent, "revision"), "revision")
	require.NoError(t, err)
	require.Equal(t, []string{"https://model.example.com:443"}, policy.Destinations)
	require.Empty(t, policy.Credentials)
}

func TestSourceGrantsDetermineEffectivePolicy(t *testing.T) {
	for _, kind := range []RuntimeEgressSourceKind{RuntimeEgressAgent, RuntimeEgressSandbox} {
		t.Run(string(kind), func(t *testing.T) {
			client := NewClient(setupTestDB(t), "public")
			ctx := t.Context()
			upsert := func(uid string, grants egress.Access) error {
				if kind == RuntimeEgressAgent {
					return client.UpsertAgentDefinition(ctx, AgentDefinition{Namespace: "team", AgentName: "source", AgentUID: uid, EgressGrant: grants})
				}
				return client.UpsertSandboxTemplateDefinition(ctx, SandboxTemplateDefinition{Namespace: "team", SandboxTemplateName: "source", SandboxTemplateUID: uid, EgressGrant: grants})
			}
			base := egress.Access{}
			if kind == RuntimeEgressAgent {
				base = egress.Access{Destinations: []string{"https://model.example.com:443"}, Credentials: []egress.Credential{{Origin: "https://model.example.com:443", Header: "authorization", URI: "ate-secret://k8s.io/default/team/model/token"}}}
			}
			initial := egress.Access{Destinations: []string{"https://tickets.example.com"}, Credentials: []egress.Credential{{Origin: "https://tickets.example.com", Header: "Authorization", Prefix: "Bearer ", URI: "ate-secret://k8s.io/default/team/tickets/token"}}}
			err := upsert("uid", egress.Access{})
			require.NoError(t, err)
			err = upsert("uid", initial)
			require.NoError(t, err)
			canonical, err := egress.CanonicalAccess(initial.Destinations, initial.Credentials, nil)
			require.NoError(t, err)
			err = upsert("uid", canonical)
			require.NoError(t, err)
			if kind == RuntimeEgressAgent {
				require.NoError(t, recordErr(client.RecordRuntimeRevision(ctx, RuntimeRevision{Revision: "revision", Namespace: "team", AgentName: "source", AgentUID: "uid", SourceSnapshot: []byte(`{}`), AgentCard: &a2apb.AgentCard{}, EgressDestinations: base.Destinations, Credentials: base.Credentials, ActorTemplateAtespace: "team", ActorTemplateName: "runtime"}, RecordRevisionOptions{})))
			} else {
				require.NoError(t, recordErr(client.RecordSandboxRevision(ctx, SandboxRevision{RuntimeArtifact: RuntimeArtifact{Revision: "revision", Namespace: "team", ActorTemplateAtespace: "team", ActorTemplateName: "runtime"}, SandboxTemplateName: "source", SandboxTemplateUID: "uid", SourceSnapshot: []byte(`{}`)}, RecordRevisionOptions{})))
			}
			instance := instanceFixture(t, client, kind, "revision")
			assertPolicy := func(grants egress.Access) {
				t.Helper()
				policy, _, err := client.GetRuntimeEgressPolicy(ctx, instance, "revision")
				require.NoError(t, err)
				expected, err := egress.MergeAccess(base, grants)
				require.NoError(t, err)
				require.True(t, slices.Equal(expected.Destinations, policy.Destinations))
				require.True(t, slices.Equal(expected.Credentials, policy.Credentials))
			}
			assertPolicy(canonical)
			err = upsert("uid", egress.Access{Destinations: []string{"invalid"}})
			require.Error(t, err)
			assertPolicy(canonical)
			if kind == RuntimeEgressAgent {
				conflict := egress.Access{Destinations: append(slices.Clone(base.Destinations), canonical.Destinations...), Credentials: append(slices.Clone(canonical.Credentials), egress.Credential{Origin: base.Destinations[0], Header: "authorization", URI: "ate-secret://k8s.io/default/team/other/token"})}
				err = upsert("uid", conflict)
				require.NoError(t, err)
				policy, _, err := client.GetRuntimeEgressPolicy(ctx, instance, "revision")
				require.NoError(t, err)
				expected, err := egress.MergeAccess(base, canonical)
				require.NoError(t, err)
				require.Equal(t, expected, policy, "older revisions retain nonconflicting grants")
			}
			if kind == RuntimeEgressAgent {
				require.NoError(t, client.RetireAgentIdentities(ctx, "team", "source"))
			} else {
				require.NoError(t, client.RetireSandboxTemplateIdentities(ctx, "team", "source"))
			}
			assertPolicy(egress.Access{})
			err = upsert("uid", canonical)
			require.NoError(t, err)
			assertPolicy(canonical)
			err = upsert("replacement", canonical)
			require.NoError(t, err)
			assertPolicy(egress.Access{})
			err = upsert("replacement", canonical)
			require.NoError(t, err)
			_, _, err = client.GetRuntimeEgressPolicy(ctx, uuid.NewString(), "revision")
			require.ErrorIs(t, err, ErrNotFound)
		})
	}
}

func TestSourceGrantsRollbackWithInvalidRevision(t *testing.T) {
	client := NewClient(setupTestDB(t), "public")
	ctx := t.Context()
	grants := egress.Access{Destinations: []string{"https://tickets.example.com:443"}}
	definition := AgentDefinition{Namespace: "team", AgentName: "source", AgentUID: "uid", EgressGrant: grants}
	err := client.UpsertAgentDefinition(ctx, definition)
	require.NoError(t, err)
	require.NoError(t, recordErr(client.RecordRuntimeRevision(ctx, RuntimeRevision{Revision: "agent", Namespace: "team", AgentName: "source", AgentUID: "uid", SourceSnapshot: []byte(`{}`), AgentCard: &a2apb.AgentCard{}, ActorTemplateAtespace: "team", ActorTemplateName: "agent"}, RecordRevisionOptions{})))
	require.NoError(t, recordErr(client.RecordSandboxRevision(ctx, SandboxRevision{RuntimeArtifact: RuntimeArtifact{Revision: "sandbox", Namespace: "team", ActorTemplateAtespace: "team", ActorTemplateName: "sandbox"}, SandboxTemplateName: "scratch", SandboxTemplateUID: "sandbox", SourceSnapshot: []byte(`{}`)}, RecordRevisionOptions{})))
	instance := instanceFixture(t, client, RuntimeEgressAgent, "agent")
	for _, uid := range []string{"uid", "replacement"} {
		definition.AgentUID, definition.DesiredRevision, definition.EgressGrant = uid, "sandbox", egress.Access{}
		err = client.UpsertAgentDefinition(ctx, definition)
		require.ErrorIs(t, err, ErrConflict)
		policy, _, err := client.GetRuntimeEgressPolicy(ctx, instance, "agent")
		require.NoError(t, err)
		require.Equal(t, grants.Destinations, policy.Destinations, "failed upsert must roll back grants and retirement")
		require.Empty(t, policy.Credentials)
	}
}

func TestRuntimeEgressMalformedInputsFailClosed(t *testing.T) {
	for _, test := range []struct{ name, statement string }{
		{"grant credentials", `UPDATE agent_definition SET grant_credentials = '[{"hostname":"legacy.example.com"}]'`},
		{"grant origin", `UPDATE agent_definition SET grant_destinations = ARRAY['invalid']`},
		{"pinned credentials", `UPDATE runtime_revision SET credentials = '[{"hostname":"legacy.example.com"}]'`},
		{"token target", `UPDATE runtime_revision SET token_passthrough_targets = '[{"origin":"invalid","header":"authorization"}]'`},
		{"missing typed revision", `DELETE FROM agent_revision`},
	} {
		t.Run(test.name, func(t *testing.T) {
			pool := setupTestDB(t)
			client := NewClient(pool, "public")
			ctx := t.Context()
			err := client.UpsertAgentDefinition(ctx, AgentDefinition{Namespace: "team", AgentName: "source", AgentUID: "uid"})
			require.NoError(t, err)
			require.NoError(t, recordErr(client.RecordRuntimeRevision(ctx, RuntimeRevision{Revision: "revision", Namespace: "team", AgentName: "source", AgentUID: "uid", SourceSnapshot: []byte(`{}`), AgentCard: &a2apb.AgentCard{}, ActorTemplateAtespace: "team", ActorTemplateName: "runtime"}, RecordRevisionOptions{})))
			instance := instanceFixture(t, client, RuntimeEgressAgent, "revision")
			_, err = pool.Exec(ctx, test.statement)
			require.NoError(t, err)
			_, _, err = client.GetRuntimeEgressPolicy(ctx, instance, "revision")
			require.Error(t, err)
		})
	}
}

func TestReadAdmittedGrantsScopesIdentity(t *testing.T) {
	for _, kind := range []RuntimeEgressSourceKind{RuntimeEgressAgent, RuntimeEgressSandbox} {
		t.Run(string(kind), func(t *testing.T) {
			client := NewClient(setupTestDB(t), "public")
			ctx := t.Context()
			var read func(context.Context, string, string) (egress.Access, error)
			var retire func(context.Context, string, string) error
			upsert := func(uid string, grants egress.Access) error {
				if kind == RuntimeEgressAgent {
					return client.UpsertAgentDefinition(ctx, AgentDefinition{Namespace: "team", AgentName: "source", AgentUID: uid, EgressGrant: grants})
				}
				return client.UpsertSandboxTemplateDefinition(ctx, SandboxTemplateDefinition{Namespace: "team", SandboxTemplateName: "source", SandboxTemplateUID: uid, EgressGrant: grants})
			}
			if kind == RuntimeEgressAgent {
				read, retire = client.GetAgentEgressGrant, client.RetireAgentIdentities
			} else {
				read, retire = client.GetSandboxEgressGrant, client.RetireSandboxTemplateIdentities
			}
			grants := egress.Access{Destinations: []string{"https://tickets.example.com:443"}}
			require.NoError(t, upsert("uid", grants))
			got, err := read(ctx, "team", "uid")
			require.NoError(t, err)
			require.Equal(t, grants.Destinations, got.Destinations)
			for _, scope := range [][2]string{{"team", "new"}, {"other", "uid"}} {
				got, err = read(ctx, scope[0], scope[1])
				require.NoError(t, err)
				require.Empty(t, got.Destinations)
			}
			require.NoError(t, retire(ctx, "team", "source"))
			got, err = read(ctx, "team", "uid")
			require.NoError(t, err)
			require.Empty(t, got.Destinations, "retired grants must not be resurrected")
			require.NoError(t, upsert("replacement", grants))
			got, err = read(ctx, "team", "uid")
			require.NoError(t, err)
			require.Empty(t, got.Destinations, "grants belong to the exact source UID")
		})
	}
}

func TestActorJWTGrantPersistenceAndRevocation(t *testing.T) {
	c := NewClient(setupTestDB(t), "public")
	grant := egress.Access{Destinations: []string{"https://mcp.example.com:443"}, Credentials: []egress.Credential{{Origin: "https://mcp.example.com:443", Header: "authorization", Prefix: "Bearer ", ActorJWT: &egress.ActorJWT{Audiences: []string{"mcp"}, ExpirationSeconds: 900}}}}
	definition := AgentDefinition{Namespace: "team", AgentName: "source", AgentUID: "uid", EgressGrant: grant}
	require.NoError(t, c.UpsertAgentDefinition(t.Context(), definition))
	require.NoError(t, recordErr(c.RecordRuntimeRevision(t.Context(), RuntimeRevision{Revision: "actor-token", Namespace: "team", AgentName: "source", AgentUID: "uid", SourceSnapshot: []byte(`{}`), AgentCard: &a2apb.AgentCard{}, ActorTemplateAtespace: "team", ActorTemplateName: "runtime"}, RecordRevisionOptions{})))
	instance := instanceFixture(t, c, RuntimeEgressAgent, "actor-token")
	policy, _, err := c.GetRuntimeEgressPolicy(t.Context(), instance, "actor-token")
	require.NoError(t, err)
	require.Equal(t, grant, policy)
	definition.EgressGrant = egress.Access{}
	require.NoError(t, c.UpsertAgentDefinition(t.Context(), definition))
	policy, _, err = c.GetRuntimeEgressPolicy(t.Context(), instance, "actor-token")
	require.NoError(t, err)
	require.Empty(t, policy.Credentials, "live policy removal revokes Actor token injection on existing revisions")
}

// instanceFixture inserts a ready runtime instance pinned to revision.
func instanceFixture(t *testing.T, client *Client, kind RuntimeEgressSourceKind, revision string) string {
	t.Helper()
	id := uuid.NewString()
	_, err := client.db.Exec(t.Context(), `
		INSERT INTO runtime_instance (id, kind, user_id, request_id, prepared_revision, state)
		VALUES ($1::uuid, $2, 'alice', $1::text, $3, 'RUNTIME_STATE_READY')
	`, id, string(kind), revision)
	require.NoError(t, err)
	return id
}

func TestSessionEgressGrants(t *testing.T) {
	const origin = "https://api.github.com:443"
	setup := func(t *testing.T) (*Client, *apiv1.Session, *apiv1.Session) {
		client := NewClient(setupTestDB(t), "public")
		sessionFixture(t, client, t.Context(), "team-a", "revision", "assistant", "kagent")
		var sessions []*apiv1.Session
		for _, request := range []string{"first", "second"} {
			session, _, err := client.CreateSession(t.Context(), newSessionRequest(uuid.NewString(), "assistant", "kagent", ""), request)
			require.NoError(t, err)
			_, err = finishSessionOperation(t.Context(), client, session.Id, apiv1.RuntimeOperation_RUNTIME_OPERATION_CREATE, "actor.example.com")
			require.NoError(t, err)
			sessions = append(sessions, session)
		}
		return client, sessions[0], sessions[1]
	}

	t.Run("Given two sessions of one Agent, when an origin is granted to the first, assert that only the first allows it", func(t *testing.T) {
		client, granted, other := setup(t)
		target, err := client.AddSessionEgressGrant(t.Context(), granted.Id, "https://api.github.com")
		require.NoError(t, err)
		require.Equal(t, RuntimeEgressTarget{ID: granted.Id, Revision: "revision", Namespace: "team-a", Atespace: "team-a", TemplateName: "revision-actor-template", ActorUID: "actor-" + granted.Id}, target)
		_, err = client.AddSessionEgressGrant(t.Context(), granted.Id, origin)
		require.NoError(t, err, "repeating a grant is a no-op")
		policy, destinations, err := client.GetRuntimeEgressPolicy(t.Context(), granted.Id, "revision")
		require.NoError(t, err)
		require.Equal(t, []string{origin}, policy.Destinations)
		require.Equal(t, []egress.SessionGrantStatus{{Origin: origin}}, destinations)
		policy, destinations, err = client.GetRuntimeEgressPolicy(t.Context(), other.Id, "revision")
		require.NoError(t, err)
		require.Empty(t, policy.Destinations)
		require.Empty(t, destinations)
	})

	t.Run("Given a session grant, when the Agent grants the origin with a credential, assert that the session grant is dropped and the credential kept", func(t *testing.T) {
		client, session, _ := setup(t)
		_, err := client.AddSessionEgressGrant(t.Context(), session.Id, origin)
		require.NoError(t, err)
		credential := egress.Credential{Origin: origin, Header: "authorization", URI: "ate-secret://k8s.io/default/team-a/github/token"}
		require.NoError(t, client.UpsertAgentDefinition(t.Context(), AgentDefinition{Namespace: "team-a", AgentName: "assistant", AgentUID: "assistant-uid", DesiredRevision: "revision",
			EgressGrant: egress.Access{Destinations: []string{origin}, Credentials: []egress.Credential{credential}}}))
		policy, destinations, err := client.GetRuntimeEgressPolicy(t.Context(), session.Id, "revision")
		require.NoError(t, err)
		require.Equal(t, []string{origin}, policy.Destinations)
		require.Equal(t, []egress.Credential{credential}, policy.Credentials)
		require.Equal(t, []egress.SessionGrantStatus{{Origin: origin, DroppedReason: egress.DroppedCovered}}, destinations)
	})

	t.Run("Given a session grant, when the session is deleted, assert that its destinations are removed and new grants refused", func(t *testing.T) {
		client, session, _ := setup(t)
		_, err := client.AddSessionEgressGrant(t.Context(), session.Id, origin)
		require.NoError(t, err)
		require.NoError(t, deleteSession(t.Context(), client, session.Id))
		remaining, err := queryOne(t.Context(), client.db, `SELECT count(*)::int FROM session_egress_grant`, pgx.RowTo[int])
		require.NoError(t, err)
		require.Zero(t, remaining)
		_, err = client.AddSessionEgressGrant(t.Context(), session.Id, origin)
		require.ErrorIs(t, err, ErrNotFound)
		_, _, err = client.GetRuntimeEgressPolicy(t.Context(), session.Id, "revision")
		require.ErrorIs(t, err, ErrNotFound)
	})

	t.Run("Given two origins granted to a session, when listing them, assert that each is returned in origin order", func(t *testing.T) {
		client, session, other := setup(t)
		for _, grant := range []string{"https://example.com", origin} {
			_, err := client.AddSessionEgressGrant(t.Context(), session.Id, grant)
			require.NoError(t, err)
		}
		rows, err := client.ListSessionEgressGrants(t.Context(), session.Id)
		require.NoError(t, err)
		require.Len(t, rows, 2)
		require.Equal(t, []string{origin, "https://example.com:443"}, []string{rows[0].Origin, rows[1].Origin})
		require.False(t, rows[0].CreatedAt.IsZero())
		rows, err = client.ListSessionEgressGrants(t.Context(), other.Id)
		require.NoError(t, err)
		require.Empty(t, rows)
	})

	t.Run("Given a session grant, when it is revoked twice, assert that the policy drops it, it stays listed as revoked, and each revoke returns the actor target", func(t *testing.T) {
		client, session, _ := setup(t)
		_, err := client.AddSessionEgressGrant(t.Context(), session.Id, origin)
		require.NoError(t, err)
		want := RuntimeEgressTarget{ID: session.Id, Revision: "revision", Namespace: "team-a", Atespace: "team-a", TemplateName: "revision-actor-template", ActorUID: "actor-" + session.Id}
		for range 2 {
			target, err := client.RevokeSessionEgressGrant(t.Context(), session.Id, origin)
			require.NoError(t, err)
			require.Equal(t, want, target)
		}
		policy, destinations, err := client.GetRuntimeEgressPolicy(t.Context(), session.Id, "revision")
		require.NoError(t, err)
		require.Empty(t, policy.Destinations)
		require.Empty(t, destinations)
		requireListedGrants(t, client, session.Id, map[string]bool{origin: true})
	})

	t.Run("Given a revoked session grant, when it is deleted, assert that it is no longer listed", func(t *testing.T) {
		client, session, _ := setup(t)
		_, err := client.AddSessionEgressGrant(t.Context(), session.Id, origin)
		require.NoError(t, err)
		_, err = client.RevokeSessionEgressGrant(t.Context(), session.Id, origin)
		require.NoError(t, err)
		require.NoError(t, client.DeleteRevokedSessionEgressGrant(t.Context(), session.Id, origin))
		requireListedGrants(t, client, session.Id, map[string]bool{})
	})

	t.Run("Given a revoked session grant, when it is granted again and then deleted, assert that the grant is kept and allowed", func(t *testing.T) {
		client, session, _ := setup(t)
		_, err := client.AddSessionEgressGrant(t.Context(), session.Id, origin)
		require.NoError(t, err)
		_, err = client.RevokeSessionEgressGrant(t.Context(), session.Id, origin)
		require.NoError(t, err)
		_, err = client.AddSessionEgressGrant(t.Context(), session.Id, origin)
		require.NoError(t, err)
		require.NoError(t, client.DeleteRevokedSessionEgressGrant(t.Context(), session.Id, origin))
		requireListedGrants(t, client, session.Id, map[string]bool{origin: false})
		policy, destinations, err := client.GetRuntimeEgressPolicy(t.Context(), session.Id, "revision")
		require.NoError(t, err)
		require.Equal(t, []string{origin}, policy.Destinations)
		require.Equal(t, []egress.SessionGrantStatus{{Origin: origin}}, destinations)
	})

	t.Run("Given a session grant, when the Agent identity is retired, assert that the grant is dropped and new grants are refused", func(t *testing.T) {
		client, session, _ := setup(t)
		_, err := client.AddSessionEgressGrant(t.Context(), session.Id, origin)
		require.NoError(t, err)
		policy, _, err := client.GetRuntimeEgressPolicy(t.Context(), session.Id, "revision")
		require.NoError(t, err)
		require.Equal(t, []string{origin}, policy.Destinations, "the grant applies while the identity is active")
		require.NoError(t, client.RetireAgentIdentities(t.Context(), "team-a", "assistant"))
		policy, destinations, err := client.GetRuntimeEgressPolicy(t.Context(), session.Id, "revision")
		require.NoError(t, err)
		require.Empty(t, policy.Destinations)
		require.Equal(t, []egress.SessionGrantStatus{{Origin: origin, DroppedReason: "The agent was deleted or replaced"}}, destinations)
		_, err = client.AddSessionEgressGrant(t.Context(), session.Id, "https://example.com:443")
		require.ErrorIs(t, err, ErrAgentRetired)
		requireListedGrants(t, client, session.Id, map[string]bool{origin: false})
	})

	t.Run("Given no session row, when revoking a grant from it, assert that it fails as not found", func(t *testing.T) {
		client, _, _ := setup(t)
		_, err := client.RevokeSessionEgressGrant(t.Context(), uuid.NewString(), origin)
		require.ErrorIs(t, err, ErrNotFound)
	})

	t.Run("Given a session, when granting an origin with a path, assert that it is refused before storage", func(t *testing.T) {
		client, session, _ := setup(t)
		_, err := client.AddSessionEgressGrant(t.Context(), session.Id, "https://api.github.com/repos")
		require.Error(t, err)
		_, destinations, err := client.GetRuntimeEgressPolicy(t.Context(), session.Id, "revision")
		require.NoError(t, err)
		require.Empty(t, destinations)
	})
}

// requireListedGrants asserts a session's listed origins and whether each is revoked.
func requireListedGrants(t *testing.T, client *Client, sessionID string, want map[string]bool) {
	t.Helper()
	rows, err := client.ListSessionEgressGrants(t.Context(), sessionID)
	require.NoError(t, err)
	got := map[string]bool{}
	for _, row := range rows {
		got[row.Origin] = row.Revoked
	}
	require.Equal(t, want, got)
}
