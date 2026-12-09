package accessrequest

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kagent-dev/kagent/go/core/internal/egress"
)

const testRevision = "rev-1"

// revisionPolicy serves the revision base plus grants only for testRevision,
// so triage that reads another revision fails.
type revisionPolicy struct{ base, grants []string }

func (p revisionPolicy) GetRuntimeEgressPolicy(_ context.Context, revision string) (egress.Access, error) {
	if revision != testRevision {
		return egress.Access{}, fmt.Errorf("unknown revision %q", revision)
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
		policy revisionPolicy
		target string
		want   *Finding // nil when the egress handler does not claim the report
	}{
		{"an origin that is not granted", revisionPolicy{grants: []string{"https://github.com"}}, "https://api.github.com/repos/x", &Finding{Verdict: Blocked, Key: "https://api.github.com:443"}},
		{"a granted origin", revisionPolicy{grants: []string{"https://api.github.com"}}, "https://api.github.com/repos/x", &Finding{Verdict: NoBlockFound, Key: "https://api.github.com:443"}},
		{"an origin under a wildcard grant", revisionPolicy{grants: []string{"https://*.github.com"}}, "api.github.com", &Finding{Verdict: NoBlockFound, Key: "https://api.github.com:443"}},
		{"an MCP server origin in the revision base", revisionPolicy{base: []string{"https://mcp.example.com"}}, "https://mcp.example.com/mcp", &Finding{Verdict: NoBlockFound, Key: "https://mcp.example.com:443"}},
		{"an IP target", revisionPolicy{}, "http://10.0.0.1:8080/health", &Finding{Verdict: NotGrantable}},
		{"a bare word without a dot", revisionPolicy{}, "kubectl", nil},
	}
	for _, s := range scenarios {
		verdict := "no finding"
		if s.want != nil {
			verdict = string(s.want.Verdict)
		}
		t.Run(fmt.Sprintf("Given the session revision's policy, when the agent reports %s, assert that the egress handler finds %s", s.name, verdict), func(t *testing.T) {
			finding, err := egressHandler{grants: s.policy}.Triage(t.Context(), s.target, testRevision)
			require.NoError(t, err)
			require.Equal(t, s.want, finding)
		})
	}
}
