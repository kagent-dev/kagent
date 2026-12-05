package accessrequest

import (
	"context"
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
		name    string
		policy  sessionPolicy
		target  string
		stored  []database.BlockerReport // only a blocked report is stored
		finding *Finding
	}{
		{"an origin that is not granted", sessionPolicy{}, "https://api.github.com/repos/x", []database.BlockerReport{{
			SessionID: testSessionID, Kind: "egress", Key: "https://api.github.com:443", Target: "https://api.github.com/repos/x", Reason: "reason",
		}}, &Finding{Verdict: Blocked, Key: "https://api.github.com:443"}},
		{"a granted origin", sessionPolicy{grants: []string{"https://api.github.com"}}, "https://api.github.com/repos/x", nil, &Finding{Verdict: NoBlockFound, Key: "https://api.github.com:443"}},
		{"an IP target", sessionPolicy{}, "http://10.0.0.1:8080/health", nil, &Finding{Verdict: NotGrantable}},
		{"a target that names no host", sessionPolicy{}, "kubectl", nil, nil},
	}
	for _, s := range scenarios {
		t.Run("Given the session's policy, when the actor reports "+s.name+", assert that only a blocked report is stored and the result carries the finding", func(t *testing.T) {
			store := &reportStore{sessionPolicy: s.policy}
			result, err := NewService(store, auth.NoopAuthorizer{}, nil).Report(actorContext(t), Input{Target: s.target, Reason: "reason"})
			require.NoError(t, err)
			require.Equal(t, s.stored, store.reports)
			require.Equal(t, s.finding, result.Finding)
		})
	}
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

func (s *reportStore) AddBlockerReport(_ context.Context, report database.BlockerReport, _ int) (*database.AccessRequest, error) {
	s.reports = append(s.reports, report)
	return &database.AccessRequest{ID: "request-1", Kind: report.Kind, Key: report.Key}, nil
}
