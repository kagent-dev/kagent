package substrate

import (
	"context"
	"fmt"
	"slices"

	ateapipb "go.ate.dev/substrate/api/ateapi/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/kagent-dev/kagent/go/core/internal/egress"
)

// CheckActorEgressPolicy compiles the instance's policy at revision without applying it, so
// a compiler failure stops lifecycle work before it is issued.
func (c *Client) CheckActorEgressPolicy(ctx context.Context, atespace, instanceID, revision string) error {
	if c.cfg.EgressPolicies == nil {
		return fmt.Errorf("actor egress policy store is required")
	}
	access, _, err := c.cfg.EgressPolicies.GetRuntimeEgressPolicy(ctx, instanceID, revision)
	if err != nil {
		return fmt.Errorf("load intended actor egress: %w", err)
	}
	_, err = compileActorEgressPolicy(ctx, atespace, access, c.cfg.ControlPlaneURL, c.cfg.ClusterDomain, c.cfg.EgressPolicyCompilers)
	return err
}

// EnsureActorEgressPolicy installs current authorization without restarting the
// actor. Read the backend version before the controller's persisted inputs so
// concurrent applications cannot overwrite a newer policy with an old one.
// Conflicts reload both; lifecycle paths never translate Kubernetes.
// Substrate deletes the policy with its Actor.
func (c *Client) EnsureActorEgressPolicy(ctx context.Context, atespace, name, instanceID, revision string) error {
	ctx, cancel := c.callCtx(ctx)
	defer cancel()
	if c.cfg.EgressPolicies == nil {
		return fmt.Errorf("actor egress policy store is required")
	}
	actor := actorRef(atespace, name)
	var rejected error
	for range 5 {
		existing, err := c.GetActorEgressPolicy(ctx, &ateapipb.GetActorEgressPolicyRequest{Actor: actor, Name: "default"})
		if err != nil && status.Code(err) != codes.NotFound {
			return err
		}
		access, _, err := c.cfg.EgressPolicies.GetRuntimeEgressPolicy(ctx, instanceID, revision)
		if err != nil {
			return fmt.Errorf("load intended actor egress: %w", err)
		}
		policy, chainErr := compileActorEgressPolicy(ctx, atespace, access, c.cfg.ControlPlaneURL, c.cfg.ClusterDomain, c.cfg.EgressPolicyCompilers)
		if chainErr == nil {
			chainErr = rejected
		}
		if chainErr != nil {
			// No rules denies all; extensions may have removed built-in access.
			policy = &ateapipb.EgressPolicy{Metadata: &ateapipb.ResourceMetadata{Atespace: atespace, Name: "default"}}
		}
		if existing == nil {
			_, err = c.CreateActorEgressPolicy(ctx, &ateapipb.CreateActorEgressPolicyRequest{Actor: actor, EgressPolicy: policy})
		} else {
			if !proto.Equal(&ateapipb.EgressPolicy{Rules: existing.GetRules()}, &ateapipb.EgressPolicy{Rules: policy.GetRules()}) {
				policy.Metadata = proto.CloneOf(existing.GetMetadata())
				_, err = c.UpdateActorEgressPolicy(ctx, &ateapipb.UpdateActorEgressPolicyRequest{Actor: actor, EgressPolicy: policy})
			}
		}
		if status.Code(err) == codes.AlreadyExists || status.Code(err) == codes.Aborted {
			continue
		}
		if status.Code(err) == codes.InvalidArgument && rejected == nil {
			// Substrate stored nothing, so the Actor still has its previous
			// policy. Kagent's validation should match Substrate's, but if they
			// drift, deny all rather than keep access the policy no longer grants.
			rejected = fmt.Errorf("substrate rejected the actor egress policy: %w", err)
			continue
		}
		if err != nil {
			return err
		}
		if chainErr != nil {
			return fmt.Errorf("denied actor egress: %w", chainErr)
		}
		// A source update may have discovered this instance before its Actor
		// existed. Recheck after applying so creation cannot miss that update.
		latest, _, err := c.cfg.EgressPolicies.GetRuntimeEgressPolicy(ctx, instanceID, revision)
		if err != nil {
			return fmt.Errorf("reload intended actor egress: %w", err)
		}
		if slices.Equal(access.Destinations, latest.Destinations) && slices.EqualFunc(access.Credentials, latest.Credentials, egress.Credential.Equal) {
			return nil
		}
	}
	return status.Error(codes.Aborted, "actor egress policy changed during reconciliation")
}

// EgressClient installs an instance's egress policy on its existing Actor.
type EgressClient interface {
	GetActor(context.Context, string, string) (*ateapipb.Actor, error)
	EnsureActorEgressPolicy(ctx context.Context, atespace, name, instanceID, revision string) error
}

// ApplyActorEgress updates a running or suspended instance Actor's policy. It skips a missing, retemplated, or
// replaced Actor; a new Actor gets the stored policy when it is created. An empty actorUID skips the UID check.
func ApplyActorEgress(ctx context.Context, actors EgressClient, binding ActorBinding, actorUID string) error {
	actor, err := actors.GetActor(ctx, binding.Atespace, binding.Name)
	if status.Code(err) == codes.NotFound {
		return nil
	}
	if err != nil {
		return err
	}
	if !binding.Matches(actor) || (actorUID != "" && actorUID != actor.GetMetadata().GetUid()) {
		return nil
	}
	err = actors.EnsureActorEgressPolicy(ctx, binding.Atespace, binding.Name, binding.InstanceID, binding.Revision)
	if status.Code(err) == codes.NotFound {
		return nil
	}
	return err
}
