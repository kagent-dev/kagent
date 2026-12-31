package accessrequest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	ateapipb "go.ate.dev/substrate/api/ateapi/v1"
	"google.golang.org/protobuf/types/known/timestamppb"
	"k8s.io/apimachinery/pkg/util/validation"

	apiauthorization "github.com/kagent-dev/kagent/go/api/authorization"
	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
	"github.com/kagent-dev/kagent/go/core/internal/database"
	"github.com/kagent-dev/kagent/go/core/internal/egress"
	"github.com/kagent-dev/kagent/go/core/internal/service/serviceerrors"
	"github.com/kagent-dev/kagent/go/core/pkg/auth"
)

const githubKey = "https://api.github.com:443"

// grants lets each user perform "verb Type namespace" checks; everything else is denied.
// alice, gina and erin each have an access request in their own session. Only gina may grant
// session access; erin and dave may update the Agent, which alone does not let them grant.
var grants = rules{
	"alice": {"create Session team-a"},
	"gina":  {"create Session team-a", "create SessionEgressGrant team-a"},
	"erin":  {"create Session team-a", "update Agent team-a"},
	"dave":  {"update Agent team-a"},
	"nina":  {"create Session team-a", "create SessionEgressGrant team-a " + githubKey},
	"nora":  {"create Session team-a", "create SessionEgressGrant team-a https://registry.example.com:443"},
}

func TestGetAccessRequest(t *testing.T) {
	t.Run("Given alice's session has an access request, when alice gets it, assert that she sees its text and may not grant", func(t *testing.T) {
		f := newReviewFixture(t)
		detail, err := f.service.Get(as(t, "alice"), requestOf("alice"))
		require.NoError(t, err)
		require.Equal(t, &apiv1.AccessRequest{
			Id: requestOf("alice"), Key: githubKey, SessionId: sessionOf("alice"), Target: githubKey, Reason: "written by alice",
			SessionAccess: &apiv1.SessionAccess{},
		}, detail.GetAccessRequest())
		require.NotEmpty(t, detail.GetAgentPolicyYaml(), "a user who cannot grant still gets the YAML to hand on")
	})
	t.Run("Given gina may create session grants, when she gets her access request, assert that she may grant", func(t *testing.T) {
		f := newReviewFixture(t)
		detail, err := f.service.Get(as(t, "gina"), requestOf("gina"))
		require.NoError(t, err)
		require.Equal(t, &apiv1.SessionAccess{CanGrant: true}, detail.GetAccessRequest().GetSessionAccess())
	})
	t.Run("Given erin may update the Agent but not create session grants, when she gets her access request, assert that she may not grant", func(t *testing.T) {
		f := newReviewFixture(t)
		detail, err := f.service.Get(as(t, "erin"), requestOf("erin"))
		require.NoError(t, err)
		require.False(t, detail.GetAccessRequest().GetSessionAccess().GetCanGrant())
	})
	for _, caller := range []string{"dave", "gina"} {
		t.Run("Given alice's access request, when "+caller+" gets it, assert that it is not found", func(t *testing.T) {
			f := newReviewFixture(t)
			_, err := f.service.Get(as(t, caller), requestOf("alice"))
			requireCode(t, serviceerrors.CodeNotFound, err)
		})
	}
	callers := map[string]context.Context{
		"an actor": auth.AuthSessionTo(t.Context(), principal{ID: "session-1", RuntimeBinding: &auth.RuntimeBinding{SessionID: "1", CreatorID: "gina"}}),
		"a session share holder": auth.ShareContextTo(auth.AuthSessionTo(t.Context(), principal{ID: "visitor"}),
			&auth.ShareContext{UserID: "gina", SessionID: sessionOf("gina")}),
	}
	for name, ctx := range callers {
		t.Run("Given "+name+" acting for gina, when it calls each RPC, assert that every call is refused and nothing changes", func(t *testing.T) {
			f := newReviewFixture(t)
			f.store.grant(sessionOf("gina"), githubKey)
			_, err := f.service.Get(ctx, requestOf("gina"))
			requireCode(t, serviceerrors.CodePermissionDenied, err)
			err = f.service.GrantForSession(ctx, requestOf("gina"))
			requireCode(t, serviceerrors.CodePermissionDenied, err)
			_, err = f.service.ListSessionGrants(ctx, sessionOf("gina"))
			requireCode(t, serviceerrors.CodePermissionDenied, err)
			err = f.service.RevokeSessionGrant(ctx, sessionOf("gina"), githubKey)
			requireCode(t, serviceerrors.CodePermissionDenied, err)
			require.Equal(t, []string{githubKey}, f.store.origins(sessionOf("gina")))
			require.Empty(t, f.actors.applied)
		})
	}
}

func TestGrantForSession(t *testing.T) {
	gina := sessionOf("gina")

	t.Run("Given gina may create session grants, when she grants her access request, assert that only her session's actor gets the origin", func(t *testing.T) {
		f := newReviewFixture(t)
		require.NoError(t, f.service.GrantForSession(as(t, "gina"), requestOf("gina")))
		require.Equal(t, []database.SessionEgressGrant{{Origin: githubKey, CreatedAt: grantTime}}, f.store.sessions[gina])
		require.Empty(t, f.store.sessions[sessionOf("alice")])
		require.Equal(t, []string{gina}, f.actors.applied)
		detail, err := f.service.Get(as(t, "gina"), requestOf("gina"))
		require.NoError(t, err)
		require.Equal(t, &apiv1.SessionAccess{Unblocked: true, CanGrant: true}, detail.GetAccessRequest().GetSessionAccess())
		finding, err := f.service.sessionEgress.Triage(t.Context(), "https://api.github.com/repos/x", gina)
		require.NoError(t, err)
		require.Equal(t, NoBlockFound, finding.Verdict, "a new report from the session is not blocked")
		finding, err = f.service.sessionEgress.Triage(t.Context(), "https://api.github.com/repos/x", sessionOf("alice"))
		require.NoError(t, err)
		require.Equal(t, Blocked, finding.Verdict, "other sessions stay blocked")
	})
	for _, user := range []string{"alice", "erin"} {
		t.Run("Given "+user+" may not create session grants, when "+user+" grants their own access request, assert that it is denied and nothing is stored", func(t *testing.T) {
			f := newReviewFixture(t)
			err := f.service.GrantForSession(as(t, user), requestOf(user))
			requireCode(t, serviceerrors.CodePermissionDenied, err)
			require.Empty(t, f.store.sessions[sessionOf(user)])
			require.Empty(t, f.actors.applied)
		})
	}
	t.Run("Given nina may create session grants for only the request's origin, when she grants it, assert that her session gets the origin", func(t *testing.T) {
		f := newReviewFixture(t)
		require.NoError(t, f.service.GrantForSession(as(t, "nina"), requestOf("nina")))
		require.Equal(t, []database.SessionEgressGrant{{Origin: githubKey, CreatedAt: grantTime}}, f.store.sessions[sessionOf("nina")])
	})
	t.Run("Given nora may create session grants for only another origin, when she gets and grants her access request, assert that she may not grant and nothing is stored", func(t *testing.T) {
		f := newReviewFixture(t)
		detail, err := f.service.Get(as(t, "nora"), requestOf("nora"))
		require.NoError(t, err)
		require.False(t, detail.GetAccessRequest().GetSessionAccess().GetCanGrant())
		err = f.service.GrantForSession(as(t, "nora"), requestOf("nora"))
		requireCode(t, serviceerrors.CodePermissionDenied, err)
		require.Empty(t, f.store.sessions[sessionOf("nora")])
		require.Empty(t, f.actors.applied)
	})
	t.Run("Given gina may create session grants, when she grants alice's access request, assert that it is not found and nothing is stored", func(t *testing.T) {
		f := newReviewFixture(t)
		err := f.service.GrantForSession(as(t, "gina"), requestOf("alice"))
		requireCode(t, serviceerrors.CodeNotFound, err)
		require.Empty(t, f.store.sessions[sessionOf("alice")])
	})
	t.Run("Given the actor rejects the policy, when gina grants and then grants again, assert that the retry re-applies the stored grant", func(t *testing.T) {
		f := newReviewFixture(t)
		f.actors.err = errors.New("unavailable")
		err := f.service.GrantForSession(as(t, "gina"), requestOf("gina"))
		requireCode(t, serviceerrors.CodeUnavailable, err)
		require.Equal(t, []string{githubKey}, f.store.origins(gina))
		f.actors.err = nil
		require.NoError(t, f.service.GrantForSession(as(t, "gina"), requestOf("gina")))
		require.Equal(t, []string{gina, gina}, f.actors.applied)
	})
	t.Run("Given the Agent's policy covers gina's own grant, when she gets and grants, assert that the grant shows the drop reason and is refused", func(t *testing.T) {
		f := newReviewFixture(t)
		f.store.grant(gina, githubKey)
		f.store.agentGrants = []string{"https://*.github.com"}
		detail, err := f.service.Get(as(t, "gina"), requestOf("gina"))
		require.NoError(t, err)
		require.Equal(t, &apiv1.SessionAccess{Unblocked: true, DroppedReason: egress.DroppedCovered}, detail.GetAccessRequest().GetSessionAccess())
		err = f.service.GrantForSession(as(t, "gina"), requestOf("gina"))
		requireCode(t, serviceerrors.CodeFailedPrecondition, err)
		require.Empty(t, f.actors.applied)
	})
	t.Run("Given the Agent's policy allows the origin, when gina grants, assert that it is refused because the session already allows it", func(t *testing.T) {
		f := newReviewFixture(t)
		f.store.agentGrants = []string{githubKey}
		err := f.service.GrantForSession(as(t, "gina"), requestOf("gina"))
		requireCode(t, serviceerrors.CodeFailedPrecondition, err)
		require.Empty(t, f.store.sessions[gina])
	})
	t.Run("Given gina's Agent was recreated, when she grants and lists her session, assert that the grant is refused and an earlier grant shows the drop reason", func(t *testing.T) {
		f := newReviewFixture(t)
		f.store.retired = true
		err := f.service.GrantForSession(as(t, "gina"), requestOf("gina"))
		requireCode(t, serviceerrors.CodeFailedPrecondition, err)
		require.ErrorContains(t, err, "The agent was deleted or replaced")
		require.Empty(t, f.store.sessions[gina])
		require.Empty(t, f.actors.applied)
		f.store.grant(gina, githubKey)
		got, err := f.service.ListSessionGrants(as(t, "gina"), gina)
		require.NoError(t, err)
		require.Equal(t, "The agent was deleted or replaced", got.GetGrants()[0].GetDroppedReason())
	})
	t.Run("Given gina's session was deleted, when she gets and grants its access request, assert that it is not found", func(t *testing.T) {
		f := newReviewFixture(t)
		delete(f.store.sessions, gina)
		_, err := f.service.Get(as(t, "gina"), requestOf("gina"))
		requireCode(t, serviceerrors.CodeNotFound, err)
		err = f.service.GrantForSession(as(t, "gina"), requestOf("gina"))
		requireCode(t, serviceerrors.CodeNotFound, err)
		require.Empty(t, f.actors.applied)
	})
}

func TestSessionGrants(t *testing.T) {
	gina := sessionOf("gina")

	t.Run("Given a grant in gina's session, when she lists its grants, assert that the grant shows its key and creation time", func(t *testing.T) {
		f := newReviewFixture(t)
		f.store.grant(gina, githubKey)
		got, err := f.service.ListSessionGrants(as(t, "gina"), gina)
		require.NoError(t, err)
		require.Equal(t, []*apiv1.SessionGrant{{Key: githubKey, CreatedAt: timestamppb.New(grantTime)}}, got.GetGrants())
	})
	t.Run("Given the Agent's policy covers gina's grant, when she lists its grants, assert that the grant shows the drop reason", func(t *testing.T) {
		f := newReviewFixture(t)
		f.store.grant(gina, githubKey)
		f.store.agentGrants = []string{"https://*.github.com"}
		got, err := f.service.ListSessionGrants(as(t, "gina"), gina)
		require.NoError(t, err)
		require.Equal(t, egress.DroppedCovered, got.GetGrants()[0].GetDroppedReason())
	})
	t.Run("Given dave may update the Agent but did not create gina's session, when he lists and revokes, assert that the session is not found and the grant stays", func(t *testing.T) {
		f := newReviewFixture(t)
		f.store.grant(gina, githubKey)
		_, err := f.service.ListSessionGrants(as(t, "dave"), gina)
		requireCode(t, serviceerrors.CodeNotFound, err)
		err = f.service.RevokeSessionGrant(as(t, "dave"), gina, githubKey)
		requireCode(t, serviceerrors.CodeNotFound, err)
		require.Equal(t, []string{githubKey}, f.store.origins(gina))
		require.Empty(t, f.actors.applied)
	})
	t.Run("Given alice may not create session grants, when she revokes her session's grant twice, assert that it is removed and each revoke re-applies", func(t *testing.T) {
		f := newReviewFixture(t)
		alice := sessionOf("alice")
		f.store.grant(alice, githubKey)
		require.NoError(t, f.service.RevokeSessionGrant(as(t, "alice"), alice, githubKey))
		require.NoError(t, f.service.RevokeSessionGrant(as(t, "alice"), alice, githubKey))
		require.Empty(t, f.store.sessions[alice])
		require.Equal(t, []string{alice, alice}, f.actors.applied)
	})
	t.Run("Given the actor rejects the policy, when gina revokes and then revokes again with a working actor, assert that the grant is pending removal and then deleted", func(t *testing.T) {
		f := newReviewFixture(t)
		f.store.grant(gina, githubKey)
		f.actors.err = errors.New("unavailable")
		requireCode(t, serviceerrors.CodeUnavailable, f.service.RevokeSessionGrant(as(t, "gina"), gina, githubKey))
		got, err := f.service.ListSessionGrants(as(t, "gina"), gina)
		require.NoError(t, err)
		require.Equal(t, []*apiv1.SessionGrant{{Key: githubKey, CreatedAt: timestamppb.New(grantTime), RemovalPending: true}}, got.GetGrants())
		finding, err := f.service.sessionEgress.Triage(t.Context(), "https://api.github.com/repos/x", gina)
		require.NoError(t, err)
		require.Equal(t, Blocked, finding.Verdict, "a grant pending removal no longer applies")

		f.actors.err = nil
		require.NoError(t, f.service.RevokeSessionGrant(as(t, "gina"), gina, githubKey))
		got, err = f.service.ListSessionGrants(as(t, "gina"), gina)
		require.NoError(t, err)
		require.Empty(t, got.GetGrants())
		require.Equal(t, []string{gina, gina}, f.actors.applied)
	})
	t.Run("Given a grant in gina's session, when she revokes it by a non-canonical origin, assert that the canonical grant is removed", func(t *testing.T) {
		f := newReviewFixture(t)
		f.store.grant(gina, githubKey)
		require.NoError(t, f.service.RevokeSessionGrant(as(t, "gina"), gina, "https://API.github.com"))
		require.Empty(t, f.store.sessions[gina])
	})
	t.Run("Given a grant in gina's session, when she revokes a key that is not an origin, assert that it is an invalid argument and nothing is applied", func(t *testing.T) {
		f := newReviewFixture(t)
		f.store.grant(gina, githubKey)
		err := f.service.RevokeSessionGrant(as(t, "gina"), gina, "https://api.github.com/repos")
		requireCode(t, serviceerrors.CodeInvalidArgument, err)
		require.Equal(t, []string{githubKey}, f.store.origins(gina))
		require.Empty(t, f.actors.applied)
	})
}

func TestAgentPolicy(t *testing.T) {
	request := database.StoredAccessRequest{AccessRequest: database.AccessRequest{Kind: "egress", Key: githubKey}, AgentNamespace: "team-a", AgentName: "agent"}

	t.Run("Given a public origin, when getting the agent policy, assert that the YAML is an EgressPolicy with the Agent change as a comment", func(t *testing.T) {
		yaml := agentPolicy(request)
		require.Equal(t, `apiVersion: api.kagent.dev/v1alpha3
kind: EgressPolicy
metadata:
  name: agent-egress-0e0da5
  namespace: team-a
spec:
  destinations:
  - origin: https://api.github.com:443
# Then add the policy to Agent team-a/agent:
# spec:
#   egressPolicyRefs:
#     - name: agent-egress-0e0da5
`, yaml)
		require.Empty(t, accessWarning(request.Key))
	})
	t.Run("Given a cluster-internal origin, when getting its warning, assert that it names the host", func(t *testing.T) {
		warning := accessWarning("http://api.team-b.svc.cluster.local:8080")
		require.Equal(t, "api.team-b.svc.cluster.local is inside the cluster or a private network. Allowing it lets the agent reach that service.", warning)
	})
	t.Run("Given a stored wildcard key, when gina gets the request and grants, assert that there is no YAML and nothing is stored", func(t *testing.T) {
		f := newReviewFixture(t)
		f.store.requests[requestOf("gina")].Key = "https://*.github.com:443"
		detail, err := f.service.Get(as(t, "gina"), requestOf("gina"))
		require.NoError(t, err)
		require.Empty(t, detail.GetAgentPolicyYaml())
		require.Equal(t, &apiv1.SessionAccess{}, detail.GetAccessRequest().GetSessionAccess())
		err = f.service.GrantForSession(as(t, "gina"), requestOf("gina"))
		requireCode(t, serviceerrors.CodeFailedPrecondition, err)
		require.Empty(t, f.store.sessions[sessionOf("gina")])
	})
}

func TestPolicyName(t *testing.T) {
	origin, err := egress.ParseOrigin("https://api.github.com")
	require.NoError(t, err)
	t.Run("Given two origins on one host, when naming their policies, assert that the names differ", func(t *testing.T) {
		plain, err := egress.ParseOrigin("http://api.github.com")
		require.NoError(t, err)
		require.NotEqual(t, policyName("agent", origin), policyName("agent", plain))
	})
	t.Run("Given a 253-character Agent name, when naming its policy, assert that the name is a valid 253-character subdomain", func(t *testing.T) {
		long := strings.Repeat("a", 238) + "." + strings.Repeat("b", 14)
		name := policyName(long, origin)
		require.Len(t, name, 252, "the trailing dot of the cut prefix is dropped")
		require.Empty(t, validation.IsDNS1123Subdomain(name))
	})
}

type reviewFixture struct {
	store   *reviewStore
	service *Service
	actors  *actorStub
}

func newReviewFixture(t *testing.T) *reviewFixture {
	t.Helper()
	f := &reviewFixture{store: newReviewStore(), actors: &actorStub{}}
	f.service = NewService(f.store, grants, f.actors)
	return f
}

// rules allows each user the listed "verb Type namespace" checks, or "verb Type namespace name" for one resource.
type rules map[string][]string

func (r rules) Check(_ context.Context, p auth.Principal, verb auth.Verb, resource auth.Resource) error {
	scope := fmt.Sprintf("%s %s %s", verb, resource.Type, resource.Namespace)
	if slices.Contains(r[p.ID], scope) || slices.Contains(r[p.ID], scope+" "+resource.Name) {
		return nil
	}
	return errors.New("denied")
}

func (rules) Scope(context.Context, auth.Principal, auth.Verb, string) (apiauthorization.AuthorizationScope, error) {
	return apiauthorization.AuthorizationScope{Kind: apiauthorization.ScopeNone}, nil
}

type principal auth.Principal

func (p principal) Principal() auth.Principal { return auth.Principal(p) }

func as(t *testing.T, user string) context.Context {
	return auth.AuthSessionTo(t.Context(), principal{ID: user})
}

var grantTime = time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)

// reviewStore keeps access requests and session grants in memory with the store's visibility rules.
// Each creator has one live session, sessionOf(creator), with one access request, requestOf(creator).
type reviewStore struct {
	reportStore
	requests map[string]*database.StoredAccessRequest
	// sessions holds each live session's own grants; agentGrants applies to all.
	sessions    map[string][]database.SessionEgressGrant
	agentGrants []string
	// retired marks the Agent deleted or recreated: grants are dropped and new ones refused.
	retired bool
}

func newReviewStore() *reviewStore {
	s := &reviewStore{requests: map[string]*database.StoredAccessRequest{}, sessions: map[string][]database.SessionEgressGrant{}}
	for _, creator := range []string{"alice", "gina", "erin", "nina", "nora"} {
		s.requests[requestOf(creator)] = &database.StoredAccessRequest{
			AccessRequest: database.AccessRequest{ID: requestOf(creator), Kind: "egress", Key: githubKey},
			SessionID:     sessionOf(creator), Target: githubKey, Reason: "written by " + creator,
			AgentNamespace: "team-a", AgentName: "agent",
		}
		s.sessions[sessionOf(creator)] = nil
	}
	return s
}

func (s *reviewStore) grant(session, origin string) {
	s.sessions[session] = append(s.sessions[session], database.SessionEgressGrant{Origin: origin, CreatedAt: grantTime})
}

// origins returns a session's unrevoked grants, which are the ones its policy applies.
func (s *reviewStore) origins(session string) []string {
	var origins []string
	for _, d := range s.sessions[session] {
		if !d.Revoked {
			origins = append(origins, d.Origin)
		}
	}
	return origins
}

// GetAccessRequest finds a request of a live session that creator created, as the store does.
func (s *reviewStore) GetAccessRequest(_ context.Context, id, creator string) (*database.StoredAccessRequest, error) {
	request, ok := s.requests[id]
	if !ok {
		return nil, database.ErrNotFound
	}
	if _, live := s.sessions[request.SessionID]; !live || request.SessionID != sessionOf(creator) {
		return nil, database.ErrNotFound
	}
	copied := *request
	return &copied, nil
}

func (s *reviewStore) GetSession(_ context.Context, id, user string) (*apiv1.Session, error) {
	if _, live := s.sessions[id]; !live || id != sessionOf(user) {
		return nil, database.ErrNotFound
	}
	return &apiv1.Session{Id: id, Creator: user}, nil
}

func (s *reviewStore) GetSessionEgressTarget(_ context.Context, id string) (database.RuntimeEgressTarget, error) {
	if _, ok := s.sessions[id]; !ok {
		return database.RuntimeEgressTarget{}, database.ErrNotFound
	}
	return target(id), nil
}

func (s *reviewStore) GetRuntimeEgressPolicy(_ context.Context, id, revision string) (egress.Access, []egress.SessionGrantStatus, error) {
	if _, ok := s.sessions[id]; !ok || revision != testRevision {
		return egress.Access{}, nil, database.ErrNotFound
	}
	grants, err := egress.CanonicalAccess(s.agentGrants, nil, nil)
	if err != nil {
		return egress.Access{}, nil, err
	}
	if s.retired {
		access, _, err := egress.EffectiveAccess(egress.Access{}, grants, nil)
		return access, egress.RetiredSessionGrants(s.origins(id)), err
	}
	return egress.EffectiveAccess(egress.Access{}, grants, s.origins(id))
}

func (s *reviewStore) AddSessionEgressGrant(_ context.Context, id, origin string) (database.RuntimeEgressTarget, error) {
	if _, ok := s.sessions[id]; !ok {
		return database.RuntimeEgressTarget{}, database.ErrNotFound
	}
	if s.retired {
		return database.RuntimeEgressTarget{}, database.ErrAgentRetired
	}
	if i := slices.IndexFunc(s.sessions[id], func(d database.SessionEgressGrant) bool { return d.Origin == origin }); i >= 0 {
		s.sessions[id][i].Revoked = false
	} else {
		s.grant(id, origin)
	}
	return target(id), nil
}

func (s *reviewStore) ListSessionEgressGrants(_ context.Context, id string) ([]database.SessionEgressGrant, error) {
	return s.sessions[id], nil
}

func (s *reviewStore) RevokeSessionEgressGrant(_ context.Context, id, origin string) (database.RuntimeEgressTarget, error) {
	if _, ok := s.sessions[id]; !ok {
		return database.RuntimeEgressTarget{}, database.ErrNotFound
	}
	for i := range s.sessions[id] {
		if s.sessions[id][i].Origin == origin {
			s.sessions[id][i].Revoked = true
		}
	}
	return target(id), nil
}

func (s *reviewStore) DeleteRevokedSessionEgressGrant(_ context.Context, id, origin string) error {
	s.sessions[id] = slices.DeleteFunc(s.sessions[id], func(d database.SessionEgressGrant) bool { return d.Origin == origin && d.Revoked })
	return nil
}

func target(session string) database.RuntimeEgressTarget {
	return database.RuntimeEgressTarget{ID: session, Revision: testRevision, Namespace: "team-a", Atespace: "team-a", TemplateName: "runtime", ActorUID: "uid"}
}

// actorStub serves one matching Actor per name and records each policy apply's instance.
// It refuses an apply at any revision but testRevision.
type actorStub struct {
	applied []string
	err     error
}

func (*actorStub) GetActor(_ context.Context, space, name string) (*ateapipb.Actor, error) {
	return &ateapipb.Actor{Metadata: &ateapipb.ResourceMetadata{Atespace: space, Name: name, Uid: "uid"}, ActorTemplate: &ateapipb.ObjectRef{Atespace: space, Name: "runtime"}}, nil
}

func (a *actorStub) EnsureActorEgressPolicy(_ context.Context, _, _, instance, revision string) error {
	if revision != testRevision {
		return fmt.Errorf("unexpected revision %q", revision)
	}
	a.applied = append(a.applied, instance)
	return a.err
}

func sessionOf(creator string) string { return "session-" + creator }

func requireCode(t *testing.T, code serviceerrors.Code, err error) {
	t.Helper()
	require.Equal(t, code, serviceerrors.CodeOf(err), "error: %v", err)
}

func requestOf(creator string) string { return "request-" + creator }
