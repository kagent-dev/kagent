package accessrequest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"google.golang.org/protobuf/types/known/timestamppb"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
	"sigs.k8s.io/yaml"

	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
	"github.com/kagent-dev/kagent/go/api/v1alpha3"
	"github.com/kagent-dev/kagent/go/core/internal/database"
	"github.com/kagent-dev/kagent/go/core/internal/egress"
	"github.com/kagent-dev/kagent/go/core/internal/service/serviceerrors"
	"github.com/kagent-dev/kagent/go/core/internal/substrate"
)

// sessionGrantStore stores a session's egress grants and reads the policy they add to.
type sessionGrantStore interface {
	egress.PolicyStore
	GetSessionEgressTarget(ctx context.Context, sessionID string) (database.RuntimeEgressTarget, error)
	AddSessionEgressGrant(ctx context.Context, sessionID, origin string) (database.RuntimeEgressTarget, error)
	ListSessionEgressGrants(ctx context.Context, sessionID string) ([]database.SessionEgressGrant, error)
	RevokeSessionEgressGrant(ctx context.Context, sessionID, origin string) (database.RuntimeEgressTarget, error)
	DeleteRevokedSessionEgressGrant(ctx context.Context, sessionID, origin string) error
}

// sessionEgress is one session's egress: it judges targets against the session's effective
// policy at the revision its actor runs, and grants and revokes origins for that session.
type sessionEgress struct {
	store  sessionGrantStore
	actors substrate.EgressClient
}

// Triage returns nil when the target names no host. It must not resolve or fetch the target.
func (h sessionEgress) Triage(ctx context.Context, target, sessionID string) (*Finding, error) {
	origin, isHost := egress.OriginOf(target)
	switch {
	case !isHost:
		return nil, nil
	case origin == nil:
		return &Finding{Verdict: NotGrantable}, nil
	}
	access, _, err := h.policy(ctx, sessionID)
	if err != nil {
		return nil, fmt.Errorf("failed to get egress policy for session %s: %w", sessionID, err)
	}
	verdict := Blocked
	if access.Allows(origin) {
		verdict = NoBlockFound
	}
	return &Finding{Verdict: verdict, Key: origin.String()}, nil
}

// agentPolicy is YAML for an EgressPolicy that allows the key in every session of the Agent,
// then the Agent change as a comment, so the whole text applies. Empty when the key cannot be allowed.
func agentPolicy(request database.AccessRequest) string {
	origin, _ := egress.OriginOf(request.Key)
	if origin == nil {
		return ""
	}
	agent := agentOf(request)
	policy := v1alpha3.EgressPolicy{
		TypeMeta:   metav1.TypeMeta{APIVersion: v1alpha3.GroupVersion.String(), Kind: v1alpha3.EgressPolicyKind},
		ObjectMeta: metav1.ObjectMeta{Name: policyName(agent.Name, origin), Namespace: agent.Namespace},
		Spec:       v1alpha3.EgressPolicySpec{Destinations: []v1alpha3.EgressDestination{{Origin: origin.String()}}},
	}
	out, _ := yaml.Marshal(policy) // a struct of strings always marshals
	return fmt.Sprintf("%s# Then add the policy to Agent %s:\n# spec:\n#   egressPolicyRefs:\n#     - name: %s\n", out, agent, policy.Name)
}

// accessWarning cautions against allowing key at either level, such as a cluster-internal origin.
func accessWarning(key string) string {
	origin, _ := egress.OriginOf(key)
	if origin == nil || !egress.ClusterInternal(origin) {
		return ""
	}
	return origin.Hostname() + " is inside the cluster or a private network. Allowing it lets the agent reach that service."
}

// Access says how key stands in each live session. CanGrant needs mayGrant, and an origin that is
// blocked or whose own grant is in effect, so granting re-applies it.
func (h sessionEgress) Access(ctx context.Context, key string, sessions []string, mayGrant bool) (map[string]*apiv1.SessionAccess, error) {
	origin, _ := egress.OriginOf(key)
	states := map[string]*apiv1.SessionAccess{}
	for _, id := range sessions {
		access, sessionGrants, err := h.policy(ctx, id)
		if errors.Is(err, database.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		state := &apiv1.SessionAccess{Unblocked: origin != nil && access.Allows(origin)}
		own := slices.IndexFunc(sessionGrants, func(d egress.SessionGrantStatus) bool { return d.Origin == key })
		if own >= 0 {
			state.DroppedReason = sessionGrants[own].DroppedReason
		}
		inEffect := own >= 0 && state.DroppedReason == ""
		state.CanGrant = mayGrant && origin != nil && (inEffect || (own < 0 && !state.Unblocked))
		states[id] = state
	}
	return states, nil
}

// Grant commits the store write before the actor apply, so a failed apply is retried by granting again.
func (h sessionEgress) Grant(ctx context.Context, sessionID, key string) error {
	origin, _ := egress.OriginOf(key)
	if origin == nil {
		return serviceerrors.NewFailedPrecondition(key+" cannot be allowed", nil)
	}
	target, err := h.store.AddSessionEgressGrant(ctx, sessionID, origin.String())
	if errors.Is(err, database.ErrNotFound) {
		return serviceerrors.NewFailedPrecondition("Session "+sessionID+" no longer exists", err)
	}
	if errors.Is(err, database.ErrAgentRetired) {
		return serviceerrors.NewFailedPrecondition(egress.DroppedAgentRetired, err)
	}
	if err != nil {
		return serviceerrors.NewInternal("Failed to store the session grant", err)
	}
	return h.apply(ctx, target, "The session grant is stored, but its runtime did not take it yet. Grant it again to retry.")
}

// Grants returns the session's grants in origin order.
func (h sessionEgress) Grants(ctx context.Context, sessionID string) ([]*apiv1.SessionGrant, error) {
	rows, err := h.store.ListSessionEgressGrants(ctx, sessionID)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	_, sessionGrants, err := h.policy(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	grants := make([]*apiv1.SessionGrant, 0, len(rows))
	for _, row := range rows {
		grant := &apiv1.SessionGrant{Key: row.Origin, CreatedAt: timestamppb.New(row.CreatedAt), RemovalPending: row.Revoked}
		if i := slices.IndexFunc(sessionGrants, func(d egress.SessionGrantStatus) bool { return d.Origin == row.Origin }); i >= 0 {
			grant.DroppedReason = sessionGrants[i].DroppedReason
		}
		grants = append(grants, grant)
	}
	return grants, nil
}

// Revoke marks the grant, applies, then deletes it. A failed apply leaves it listed as pending
// removal; revoking again retries, even when no grant is left.
func (h sessionEgress) Revoke(ctx context.Context, sessionID, key string) error {
	origin, err := egress.ParseOrigin(key)
	if err != nil {
		return serviceerrors.NewInvalidArgument("The key is not an origin", err)
	}
	target, err := h.store.RevokeSessionEgressGrant(ctx, sessionID, origin.String())
	if errors.Is(err, database.ErrNotFound) {
		return serviceerrors.NewNotFound("Session not found", err)
	}
	if err != nil {
		return serviceerrors.NewInternal("Failed to remove the session grant", err)
	}
	if err := h.apply(ctx, target, "The session grant is removed, but its runtime did not take the change yet. Remove it again to retry."); err != nil {
		return err
	}
	if err := h.store.DeleteRevokedSessionEgressGrant(ctx, sessionID, origin.String()); err != nil {
		return serviceerrors.NewInternal("Failed to remove the session grant", err)
	}
	return nil
}

// policy reads a session's effective egress at the revision its actor runs, as apply does.
func (h sessionEgress) policy(ctx context.Context, sessionID string) (egress.Access, []egress.SessionGrantStatus, error) {
	target, err := h.store.GetSessionEgressTarget(ctx, sessionID)
	if err != nil {
		return egress.Access{}, nil, err
	}
	return h.store.GetRuntimeEgressPolicy(ctx, target.ID, target.Revision)
}

// apply re-applies egress to the session's actor only. It skips a missing or replaced actor,
// which gets the stored policy when it is created.
func (h sessionEgress) apply(ctx context.Context, target database.RuntimeEgressTarget, failure string) error {
	binding := substrate.ActorBinding{InstanceID: target.ID, Revision: target.Revision, Atespace: target.Atespace, Name: substrate.ActorName(target.ID), TemplateAtespace: target.Atespace, TemplateName: target.TemplateName}
	if err := substrate.ApplyActorEgress(ctx, h.actors, binding, target.ActorUID); err != nil {
		return serviceerrors.NewUnavailable(failure, err)
	}
	return nil
}

// policyName is the Agent's name plus a hash of the origin, so HTTP and HTTPS on one host differ.
func policyName(agent string, origin *url.URL) string {
	sum := sha256.Sum256([]byte(origin.String()))
	suffix := "-egress-" + hex.EncodeToString(sum[:])[:6]
	if limit := validation.DNS1123SubdomainMaxLength - len(suffix); len(agent) > limit {
		agent = strings.TrimRight(agent[:limit], ".-")
	}
	return agent + suffix
}
