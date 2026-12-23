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
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/validation"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	apiauthorization "github.com/kagent-dev/kagent/go/api/authorization"
	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
	"github.com/kagent-dev/kagent/go/api/v1alpha3"
	"github.com/kagent-dev/kagent/go/core/internal/database"
	"github.com/kagent-dev/kagent/go/core/internal/egress"
	"github.com/kagent-dev/kagent/go/core/internal/service/kubecrud"
	"github.com/kagent-dev/kagent/go/core/internal/service/serviceerrors"
	"github.com/kagent-dev/kagent/go/core/pkg/auth"
)

const (
	remA      = "01938a5e-0000-7000-8000-00000000000a"
	githubKey = "https://api.github.com:443"
)

// grants lets each user perform "verb Type namespace" checks; everything else is denied.
// alice and gina reported remA; only gina and dave may update its Agent.
var grants = rules{
	"alice": {"create Session team-a"},
	"dave":  {"update Agent team-a"},
	"gina":  {"create Session team-a", "update Agent team-a"},
}

func TestGetAccessRequest(t *testing.T) {
	t.Run("Given alice and gina reported, when alice gets the access request, assert that she sees only her report and may not grant", func(t *testing.T) {
		f := newReviewFixture(t)
		detail, err := f.service.Get(as(t, "alice"), remA)
		require.NoError(t, err)
		require.Equal(t, []string{"written by alice"}, reasons(detail.GetReports()))
		require.Equal(t, map[string]*apiv1.SessionAccess{sessionOf("alice"): {}}, sessionAccess(detail))
		require.NotEmpty(t, detail.GetAgentPolicyYaml(), "a user who cannot grant still gets the YAML to hand on")
	})
	t.Run("Given gina reported and may update the Agent, when she gets the access request, assert that she sees the request and her report and may grant in her session", func(t *testing.T) {
		f := newReviewFixture(t)
		detail, err := f.service.Get(as(t, "gina"), remA)
		require.NoError(t, err)
		require.Equal(t, &apiv1.AccessRequest{Id: remA, Key: githubKey}, detail.GetAccessRequest())
		require.Equal(t, []*apiv1.BlockerReport{{
			Id: remA + "-gina", SessionId: sessionOf("gina"), Target: githubKey, Reason: "written by gina",
			SessionAccess: &apiv1.SessionAccess{CanGrant: true},
		}}, detail.GetReports())
	})
	t.Run("Given dave may update the Agent but has no report, when he gets the access request, assert that it is not found", func(t *testing.T) {
		f := newReviewFixture(t)
		_, err := f.service.Get(as(t, "dave"), remA)
		requireCode(t, serviceerrors.CodeNotFound, err)
	})
	callers := map[string]context.Context{
		"an actor": auth.AuthSessionTo(t.Context(), principal{ID: "session-1", RuntimeBinding: &auth.RuntimeBinding{SessionID: "1", CreatorID: "gina"}}),
		"a session share holder": auth.ShareContextTo(auth.AuthSessionTo(t.Context(), principal{ID: "visitor"}),
			&auth.ShareContext{UserID: "gina", SessionID: sessionOf("gina")}),
	}
	for name, ctx := range callers {
		t.Run("Given "+name+" acting for gina, when it calls each RPC, assert that every call is refused and nothing changes", func(t *testing.T) {
			f := newReviewFixture(t)
			f.store.grant(sessionOf("gina"), githubKey)
			_, err := f.service.Get(ctx, remA)
			requireCode(t, serviceerrors.CodePermissionDenied, err)
			err = f.service.GrantForSession(ctx, remA, sessionOf("gina"))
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

	t.Run("Given gina may update the Agent, when she grants her session, assert that only her session's actor gets the origin", func(t *testing.T) {
		f := newReviewFixture(t)
		require.NoError(t, f.service.GrantForSession(as(t, "gina"), remA, gina))
		require.Equal(t, []database.SessionEgressGrant{{Origin: githubKey, CreatedAt: grantTime}}, f.store.sessions[gina])
		require.Empty(t, f.store.sessions[sessionOf("alice")])
		require.Equal(t, []string{gina}, f.actors.applied)
		detail, err := f.service.Get(as(t, "gina"), remA)
		require.NoError(t, err)
		require.Equal(t, map[string]*apiv1.SessionAccess{gina: {Unblocked: true, CanGrant: true}}, sessionAccess(detail))
		finding, err := f.service.sessionEgress.Triage(t.Context(), "https://api.github.com/repos/x", gina)
		require.NoError(t, err)
		require.Equal(t, NoBlockFound, finding.Verdict, "a new report from the session is not blocked")
		finding, err = f.service.sessionEgress.Triage(t.Context(), "https://api.github.com/repos/x", sessionOf("alice"))
		require.NoError(t, err)
		require.Equal(t, Blocked, finding.Verdict, "other sessions stay blocked")
	})
	t.Run("Given gina has 101 reports and the oldest is from her session, when she grants that session, assert that its actor gets the origin", func(t *testing.T) {
		f := newReviewFixture(t)
		key := remA + "/gina"
		for i := range 100 {
			f.store.reports[key] = append(f.store.reports[key], database.StoredBlockerReport{ID: fmt.Sprint(i), SessionID: fmt.Sprint("other-", i)})
		}
		require.NoError(t, f.service.GrantForSession(as(t, "gina"), remA, gina))
		require.Equal(t, []string{githubKey}, f.store.origins(gina))
		require.Equal(t, []string{gina}, f.actors.applied)
	})
	t.Run("Given alice reported but cannot update the Agent, when she grants her session, assert that it is denied and nothing is stored", func(t *testing.T) {
		f := newReviewFixture(t)
		err := f.service.GrantForSession(as(t, "alice"), remA, sessionOf("alice"))
		requireCode(t, serviceerrors.CodePermissionDenied, err)
		require.Empty(t, f.store.sessions[sessionOf("alice")])
		require.Empty(t, f.actors.applied)
	})
	t.Run("Given gina may update the Agent, when she grants alice's session, assert that it is refused because she has no report there", func(t *testing.T) {
		f := newReviewFixture(t)
		err := f.service.GrantForSession(as(t, "gina"), remA, sessionOf("alice"))
		requireCode(t, serviceerrors.CodeFailedPrecondition, err)
		require.Empty(t, f.store.sessions[sessionOf("alice")])
	})
	t.Run("Given the actor rejects the policy, when gina grants and then grants again, assert that the retry re-applies the stored grant", func(t *testing.T) {
		f := newReviewFixture(t)
		f.actors.err = errors.New("unavailable")
		err := f.service.GrantForSession(as(t, "gina"), remA, gina)
		requireCode(t, serviceerrors.CodeUnavailable, err)
		require.Equal(t, []string{githubKey}, f.store.origins(gina))
		f.actors.err = nil
		require.NoError(t, f.service.GrantForSession(as(t, "gina"), remA, gina))
		require.Equal(t, []string{gina, gina}, f.actors.applied)
	})
	t.Run("Given the Agent's policy covers gina's own grant, when she gets and grants, assert that the grant shows the drop reason and is refused", func(t *testing.T) {
		f := newReviewFixture(t)
		f.store.grant(gina, githubKey)
		f.store.agentGrants = []string{"https://*.github.com"}
		detail, err := f.service.Get(as(t, "gina"), remA)
		require.NoError(t, err)
		require.Equal(t, map[string]*apiv1.SessionAccess{gina: {Unblocked: true, DroppedReason: egress.DroppedCovered}}, sessionAccess(detail))
		err = f.service.GrantForSession(as(t, "gina"), remA, gina)
		requireCode(t, serviceerrors.CodeFailedPrecondition, err)
		require.Empty(t, f.actors.applied)
	})
	t.Run("Given the Agent's policy allows the origin, when gina grants, assert that it is refused because the session already allows it", func(t *testing.T) {
		f := newReviewFixture(t)
		f.store.agentGrants = []string{githubKey}
		err := f.service.GrantForSession(as(t, "gina"), remA, gina)
		requireCode(t, serviceerrors.CodeFailedPrecondition, err)
		require.Empty(t, f.store.sessions[gina])
	})
	t.Run("Given gina's Agent was recreated, when she grants and lists her session, assert that the grant is refused and an earlier grant shows the drop reason", func(t *testing.T) {
		f := newReviewFixture(t)
		f.store.retired = true
		err := f.service.GrantForSession(as(t, "gina"), remA, gina)
		requireCode(t, serviceerrors.CodeFailedPrecondition, err)
		require.ErrorContains(t, err, "The agent was deleted or replaced")
		require.Empty(t, f.store.sessions[gina])
		require.Empty(t, f.actors.applied)
		f.store.grant(gina, githubKey)
		got, err := f.service.ListSessionGrants(as(t, "gina"), gina)
		require.NoError(t, err)
		require.Equal(t, "The agent was deleted or replaced", got.GetGrants()[0].GetDroppedReason())
	})
	t.Run("Given gina's session was deleted, when she gets and grants, assert that it has no session access and the grant is refused", func(t *testing.T) {
		f := newReviewFixture(t)
		delete(f.store.sessions, gina)
		detail, err := f.service.Get(as(t, "gina"), remA)
		require.NoError(t, err)
		require.Empty(t, sessionAccess(detail))
		err = f.service.GrantForSession(as(t, "gina"), remA, gina)
		requireCode(t, serviceerrors.CodeFailedPrecondition, err)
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
	t.Run("Given alice cannot update the Agent, when she revokes her session's grant twice, assert that it is removed and each revoke re-applies", func(t *testing.T) {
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
	request := database.AccessRequest{AgentNamespace: "team-a", AgentName: "agent", Kind: "egress", Key: githubKey}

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
		f.store.requests[0].Key = "https://*.github.com:443"
		detail, err := f.service.Get(as(t, "gina"), remA)
		require.NoError(t, err)
		require.Empty(t, detail.GetAgentPolicyYaml())
		require.Equal(t, map[string]*apiv1.SessionAccess{sessionOf("gina"): {}}, sessionAccess(detail))
		err = f.service.GrantForSession(as(t, "gina"), remA, sessionOf("gina"))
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
	scheme := runtime.NewScheme()
	require.NoError(t, v1alpha3.AddToScheme(scheme))
	f := &reviewFixture{store: newReviewStore(), actors: &actorStub{}}
	agents := kubecrud.NewService(fake.NewClientBuilder().WithScheme(scheme).Build(), grants, &v1alpha3.Agent{}, &v1alpha3.AgentList{}, "Agent")
	f.service = NewService(f.store, agents, f.actors)
	return f
}

// rules allows each user the listed "verb Type namespace" checks.
type rules map[string][]string

func (r rules) Check(_ context.Context, p auth.Principal, verb auth.Verb, resource auth.Resource) error {
	if slices.Contains(r[p.ID], fmt.Sprintf("%s %s %s", verb, resource.Type, resource.Namespace)) {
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
// Each creator has one live session, sessionOf(creator).
type reviewStore struct {
	reportStore
	requests []database.AccessRequest
	reports  map[string][]database.StoredBlockerReport // by access request and creator: "id/creator"
	// sessions holds each live session's own grants; agentGrants applies to all.
	sessions    map[string][]database.SessionEgressGrant
	agentGrants []string
	// retired marks the Agent deleted or recreated: grants are dropped and new ones refused.
	retired bool
}

func newReviewStore() *reviewStore {
	s := &reviewStore{reports: map[string][]database.StoredBlockerReport{}, sessions: map[string][]database.SessionEgressGrant{}}
	request := database.AccessRequest{ID: remA, AgentNamespace: "team-a", AgentName: "agent", Kind: "egress", Key: githubKey}
	s.requests = append(s.requests, request)
	for _, creator := range []string{"alice", "gina"} {
		s.reports[remA+"/"+creator] = []database.StoredBlockerReport{{ID: remA + "-" + creator, SessionID: sessionOf(creator), Target: githubKey, Reason: "written by " + creator}}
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

// GetAccessRequest lists the viewer's newest 100 reports, as the store does.
func (s *reviewStore) GetAccessRequest(_ context.Context, id, viewer string) (*database.AccessRequest, []database.StoredBlockerReport, error) {
	i := slices.IndexFunc(s.requests, func(r database.AccessRequest) bool { return r.ID == id })
	if i < 0 {
		return nil, nil, database.ErrNotFound
	}
	copied := s.requests[i]
	reports := s.reports[id+"/"+viewer]
	return &copied, reports[max(0, len(reports)-100):], nil
}

func (s *reviewStore) HasBlockerReport(_ context.Context, id, sessionID, creator string) (bool, error) {
	return slices.ContainsFunc(s.reports[id+"/"+creator], func(r database.StoredBlockerReport) bool { return r.SessionID == sessionID }), nil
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

func reasons(reports []*apiv1.BlockerReport) []string {
	var result []string
	for _, r := range reports {
		result = append(result, r.GetReason())
	}
	return result
}

// sessionAccess maps each report's session to its access, skipping deleted sessions.
func sessionAccess(response *apiv1.GetAccessRequestResponse) map[string]*apiv1.SessionAccess {
	access := map[string]*apiv1.SessionAccess{}
	for _, r := range response.GetReports() {
		if r.GetSessionAccess() != nil {
			access[r.GetSessionId()] = r.GetSessionAccess()
		}
	}
	return access
}
