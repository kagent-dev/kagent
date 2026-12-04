package accessrequest

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
	"github.com/kagent-dev/kagent/go/core/internal/database"
	"github.com/kagent-dev/kagent/go/core/internal/jwttest"
	"github.com/kagent-dev/kagent/go/core/internal/runtimeauth"
	"github.com/kagent-dev/kagent/go/core/internal/substrate"
	"github.com/kagent-dev/kagent/go/core/pkg/auth"
)

const testSessionID = "01938a5e-0000-7000-8000-000000000001"

func TestServiceReport(t *testing.T) {
	scenarios := []struct {
		name       string
		policy     sessionPolicy
		target     string
		storedKind string // only a blocked report joins a request
		finding    *Finding
	}{
		{"an origin that is not granted", sessionPolicy{}, "https://api.github.com/repos/x", "egress", &Finding{Verdict: Blocked, Key: "https://api.github.com:443"}},
		{"a granted origin", sessionPolicy{grants: []string{"https://api.github.com"}}, "https://api.github.com/repos/x", "", &Finding{Verdict: NoBlockFound, Key: "https://api.github.com:443"}},
		{"an IP target", sessionPolicy{}, "http://10.0.0.1:8080/health", "", &Finding{Verdict: NotGrantable}},
		{"a target that names no host", sessionPolicy{}, "kubectl", "", nil},
	}
	for _, s := range scenarios {
		t.Run("Given the session's policy, when the actor reports "+s.name+", assert that the stored report's kind is "+fmt.Sprintf("%q", s.storedKind)+" and the result carries the finding", func(t *testing.T) {
			store := &reportStore{sessionPolicy: s.policy}
			result, err := NewService(store).Report(actorContext(t), Input{Target: s.target})
			require.NoError(t, err)
			require.Equal(t, s.storedKind, store.reports[0].Kind)
			require.Equal(t, s.finding, result.Finding)
		})
	}
	t.Run("Given an actor session, when it reports a blocked origin, assert that the stored report carries the session's Agent UID, namespace, name, and the origin", func(t *testing.T) {
		store := &reportStore{}
		_, err := NewService(store).Report(actorContext(t), Input{Target: "https://api.github.com"})
		require.NoError(t, err)
		got := store.reports[0]
		require.Equal(t, []string{"agent-uid", "team-a", "agent", "https://api.github.com:443"}, []string{got.AgentUID, got.AgentNamespace, got.AgentName, got.Key})
	})
}

// actorContext authenticates the testSessionID actor the way the actor MCP endpoint does.
func actorContext(t *testing.T) context.Context {
	t.Helper()
	issuer := jwttest.New(t)
	verifier, err := substrate.NewActorJWTVerifier(t.Context(), issuer.URL, issuer.CAFile, substrate.RuntimeJWTAudience)
	require.NoError(t, err)
	token := issuer.Token(t, issuer.Claims("team-a", substrate.ActorName(testSessionID), "actor-uid"))
	session, err := runtimeauth.NewAuthenticator(verifier).Authenticate(t.Context(), http.Header{"Authorization": {"Bearer " + token}}, nil)
	require.NoError(t, err)
	return auth.AuthSessionTo(t.Context(), session)
}

// reportStore serves the testSessionID session and keeps the reports it is given.
type reportStore struct {
	sessionPolicy
	reports []database.BlockerReport
}

func (*reportStore) GetSessionForRuntime(context.Context, string, string) (*apiv1.Session, error) {
	return &apiv1.Session{
		Id: testSessionID, Creator: "owner", PreparedRevision: testRevision,
		A2AAuthority: substrate.ActorHost("team-a", substrate.ActorName(testSessionID), ""),
		Agent:        &apiv1.AgentProvenance{Ref: &apiv1.ResourceReference{Namespace: "team-a", Name: "agent"}, Uid: "agent-uid"},
	}, nil
}

func (s *reportStore) AddBlockerReport(_ context.Context, report database.BlockerReport, _ database.ReportLimits) (*database.AccessRequest, error) {
	s.reports = append(s.reports, report)
	return nil, nil
}
