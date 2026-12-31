package egress

import (
	"context"
	"fmt"
	"slices"
)

// PolicyStore reads a runtime instance's effective policy at a revision it pins. A
// missing or malformed policy is an error, never permission to retain old access.
type PolicyStore interface {
	GetRuntimeEgressPolicy(ctx context.Context, instanceID, revision string) (Access, []SessionGrantStatus, error)
}

// SessionGrantStatus is a session grant evaluated against the Agent's policy:
// its origin, and why it was dropped, or empty when it is in effect.
type SessionGrantStatus struct{ Origin, DroppedReason string }

const (
	// DroppedCovered means the Agent's policy allows the origin, so its rule and credentials win.
	DroppedCovered = "The agent's egress policy already allows this origin"
	// DroppedConflict means the origin does not fit beside the Agent's policy.
	DroppedConflict = "This origin conflicts with the agent's egress policy"
	// DroppedAgentRetired means the session's Agent was deleted or recreated, so no session grant applies.
	DroppedAgentRetired = "The agent was deleted or replaced"
)

// RetiredSessionGrants lists the session's origins as dropped because its Agent identity is retired.
func RetiredSessionGrants(origins []string) []SessionGrantStatus {
	statuses := make([]SessionGrantStatus, 0, len(origins))
	for _, origin := range origins {
		statuses = append(statuses, SessionGrantStatus{Origin: origin, DroppedReason: DroppedAgentRetired})
	}
	return statuses
}

// EffectiveAccess merges the revision base, the grants compatible with it, then the session's grants.
// Session origins must be unique; of two that conflict, the first is kept.
func EffectiveAccess(base, grants Access, session []string) (Access, []SessionGrantStatus, error) {
	filtered, _ := FilterConflicts(base, grants)
	agent, err := MergeAccess(base, filtered)
	if err != nil {
		return Access{}, nil, err
	}
	// Each origin is parsed alone: two session origins may conflict with each other.
	origins := make([]string, 0, len(session))
	var uncovered Access
	for _, raw := range session {
		origin, err := ParseOrigin(raw)
		if err != nil {
			return Access{}, nil, fmt.Errorf("session grant: %w", err)
		}
		origins = append(origins, origin.String())
		if !agent.Allows(origin) {
			uncovered.Destinations = append(uncovered.Destinations, origin.String())
		}
	}
	kept, conflicts := FilterConflicts(agent, uncovered)
	sessionGrants := make([]SessionGrantStatus, 0, len(origins))
	for _, origin := range origins {
		d := SessionGrantStatus{Origin: origin}
		switch {
		case !slices.Contains(uncovered.Destinations, origin):
			d.DroppedReason = DroppedCovered
		case slices.Contains(conflicts, origin):
			d.DroppedReason = DroppedConflict
		}
		sessionGrants = append(sessionGrants, d)
	}
	access, err := MergeAccess(agent, kept)
	return access, sessionGrants, err
}

// MergeAccess validates live grants against the pinned runtime's credentials and
// tokenPassthrough targets. Inputs are never modified.
func MergeAccess(base, grants Access) (Access, error) {
	if len(grants.TokenPassthroughTargets) != 0 {
		return Access{}, fmt.Errorf("egress grants cannot carry tokenPassthrough targets")
	}
	return CanonicalAccess(append(slices.Clone(base.Destinations), grants.Destinations...), append(slices.Clone(base.Credentials), grants.Credentials...), base.TokenPassthroughTargets)
}

// IntersectAccess retains only destinations and complete credential bindings
// present in both inputs. Inputs contain canonical rules; b may be an invalid
// union of otherwise valid policies. Taking a subset of valid a remains valid.
func IntersectAccess(a, b Access) Access {
	var result Access
	for _, origin := range a.Destinations {
		if slices.Contains(b.Destinations, origin) {
			result.Destinations = append(result.Destinations, origin)
		}
	}
	for _, credential := range a.Credentials {
		if slices.Contains(result.Destinations, credential.Origin) && slices.ContainsFunc(b.Credentials, credential.Equal) {
			result.Credentials = append(result.Credentials, credential)
		}
	}
	return result
}

// FilterConflicts retains grants compatible with a valid base and caller-token
// origins. Inputs must be individually canonical and valid. The base wins;
// sorted grant order determines which rules fit when the combined limits are
// exceeded. A conflicting credential does not remove its network destination.
// Neither input is modified; dropped origins are sorted and deduplicated.
func FilterConflicts(base, grants Access) (Access, []string) {
	if _, err := MergeAccess(base, grants); err == nil {
		return grants, nil
	}
	var result Access
	var dropped []string
	for _, origin := range grants.Destinations {
		candidate := Access{Destinations: append(slices.Clone(result.Destinations), origin)}
		if _, err := MergeAccess(base, candidate); err != nil {
			dropped = append(dropped, origin)
		} else {
			result = candidate
		}
	}
	for _, credential := range grants.Credentials {
		if !slices.Contains(result.Destinations, credential.Origin) {
			continue
		}
		candidate := Access{
			Destinations: result.Destinations,
			Credentials:  append(slices.Clone(result.Credentials), credential),
		}
		if _, err := MergeAccess(base, candidate); err != nil {
			dropped = append(dropped, credential.Origin)
		} else {
			result = candidate
		}
	}
	slices.Sort(dropped)
	return result, slices.Compact(dropped)
}
