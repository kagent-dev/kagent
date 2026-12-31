package accessrequest

import (
	"context"
	"fmt"

	"github.com/kagent-dev/kagent/go/core/internal/egress"
)

// egressHandler judges targets that name a host against the session revision's
// effective egress policy: its base plus the Agent's grants.
type egressHandler struct {
	grants egress.PolicyStore
}

// Triage returns nil when the target names no host. It must not resolve or fetch the target.
func (h egressHandler) Triage(ctx context.Context, target, revision string) (*Finding, error) {
	origin, isHost := egress.OriginOf(target)
	switch {
	case !isHost:
		return nil, nil
	case origin == nil:
		return &Finding{Verdict: NotGrantable}, nil
	}
	access, err := h.grants.GetRuntimeEgressPolicy(ctx, revision)
	if err != nil {
		return nil, fmt.Errorf("failed to get egress policy for revision %s: %w", revision, err)
	}
	verdict := Blocked
	if access.Allows(origin) {
		verdict = NoBlockFound
	}
	return &Finding{Verdict: verdict, Key: origin.String()}, nil
}
