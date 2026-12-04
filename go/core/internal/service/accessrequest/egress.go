package accessrequest

import (
	"context"
	"fmt"

	"github.com/kagent-dev/kagent/go/core/internal/egress"
)

// egressHandler judges targets that name a host against the session's effective
// egress policy at its prepared revision: that base plus the Agent's grants.
type egressHandler struct {
	grants egress.PolicyStore
}

// Triage returns nil when the target names no host. It must not resolve or fetch the target.
func (h egressHandler) Triage(ctx context.Context, target, sessionID, revision string) (*Finding, error) {
	origin, isHost := egress.OriginOf(target)
	switch {
	case !isHost:
		return nil, nil
	case origin == nil:
		return &Finding{Verdict: NotGrantable}, nil
	}
	access, err := h.grants.GetRuntimeEgressPolicy(ctx, sessionID, revision)
	if err != nil {
		return nil, fmt.Errorf("failed to get egress policy for session %s: %w", sessionID, err)
	}
	verdict := Blocked
	if access.Allows(origin) {
		verdict = NoBlockFound
	}
	return &Finding{Verdict: verdict, Key: origin.String()}, nil
}
