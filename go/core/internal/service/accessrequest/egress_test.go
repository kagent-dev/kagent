package accessrequest

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kagent-dev/kagent/go/core/internal/egress"
)

const testRevision = "rev-1"

// sessionPolicy serves the revision base plus grants only for testSessionID at
// testRevision, so triage that reads another session or revision fails.
type sessionPolicy struct{ base, grants []string }

func (p sessionPolicy) GetRuntimeEgressPolicy(_ context.Context, id, revision string) (egress.Access, error) {
	if id != testSessionID || revision != testRevision {
		return egress.Access{}, fmt.Errorf("unknown session %q at %q", id, revision)
	}
	base, err := egress.CanonicalAccess(p.base, nil, nil)
	if err != nil {
		return egress.Access{}, err
	}
	grants, err := egress.CanonicalAccess(p.grants, nil, nil)
	if err != nil {
		return egress.Access{}, err
	}
	return egress.EffectiveAccess(base, grants)
}

func TestEgressTriage(t *testing.T) {
	scenarios := []struct {
		name   string
		policy sessionPolicy
		target string
		want   *Finding // nil when the egress handler does not claim the report
	}{
		{"an origin that is not granted", sessionPolicy{grants: []string{"https://github.com"}}, "https://api.github.com/repos/x", &Finding{Verdict: Blocked, Key: "https://api.github.com:443"}},
		{"a granted origin", sessionPolicy{grants: []string{"https://api.github.com"}}, "https://api.github.com/repos/x", &Finding{Verdict: NoBlockFound, Key: "https://api.github.com:443"}},
		{"an origin under a wildcard grant", sessionPolicy{grants: []string{"https://*.github.com"}}, "api.github.com", &Finding{Verdict: NoBlockFound, Key: "https://api.github.com:443"}},
		{"an MCP server origin in the revision base", sessionPolicy{base: []string{"https://mcp.example.com"}}, "https://mcp.example.com/mcp", &Finding{Verdict: NoBlockFound, Key: "https://mcp.example.com:443"}},
		{"an unparseable URL", sessionPolicy{}, "https://exa mple.com/%zz", &Finding{Verdict: NotGrantable}},
		{"an IP target", sessionPolicy{}, "http://10.0.0.1:8080/health", &Finding{Verdict: NotGrantable}},
		{"an internal DNS name", sessionPolicy{}, "http://metadata.google.internal/computeMetadata/v1", &Finding{Verdict: Blocked, Key: "http://metadata.google.internal:80"}},
		{"a bare word without a dot", sessionPolicy{}, "kubectl", nil},
		{"a Kubernetes resource", sessionPolicy{}, "pods/team-a", nil},
	}
	for _, s := range scenarios {
		verdict := "no finding"
		if s.want != nil {
			verdict = string(s.want.Verdict)
		}
		t.Run(fmt.Sprintf("Given the session's policy, when the agent reports %s, assert that the egress handler finds %s", s.name, verdict), func(t *testing.T) {
			finding, err := egressHandler{grants: s.policy}.Triage(t.Context(), s.target, testSessionID, testRevision)
			require.NoError(t, err)
			require.Equal(t, s.want, finding)
		})
	}
}
