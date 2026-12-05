package substrate

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"
	ateapipb "go.ate.dev/substrate/api/ateapi/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/kagent-dev/kagent/go/core/internal/egress"
	"github.com/kagent-dev/kagent/go/core/pkg/egresspolicy"
)

type egressPolicyStoreFunc func(context.Context, string, string) (egress.Access, error)

func (f egressPolicyStoreFunc) GetRuntimeEgressPolicy(ctx context.Context, instanceID, revision string) (egress.Access, []egress.SessionGrantStatus, error) {
	access, err := f(ctx, instanceID, revision)
	return access, nil, err
}

var _ egress.PolicyStore = egressPolicyStoreFunc(nil)

func TestEnsureActorEgressPolicyUpdatesCurrentGrants(t *testing.T) {
	fake := &egressPolicyFake{createErr: context.DeadlineExceeded}
	access := egress.Access{Destinations: []string{"https://api.example.com:443"}}
	client := &Client{ControlClient: fake, cfg: Config{ControlPlaneURL: testControlPlaneURL, EgressPolicies: egressPolicyStoreFunc(func(_ context.Context, instance, revision string) (egress.Access, error) {
		require.Equal(t, "instance", instance)
		require.Equal(t, "revision", revision)
		return access, nil
	})}}
	reconcile := func() error {
		return client.EnsureActorEgressPolicy(t.Context(), "team-a", "actor", "instance", "revision")
	}
	require.ErrorIs(t, reconcile(), context.DeadlineExceeded)
	require.NotNil(t, fake.policy, "the server committed before the response was lost")
	fake.createErr = nil
	require.NoError(t, reconcile())
	require.NoError(t, reconcile())
	require.Equal(t, 1, fake.created)
	require.Zero(t, fake.updated)
	require.Equal(t, actorRef("team-a", "actor"), fake.actor)

	access = egress.Access{}
	require.NoError(t, reconcile())
	require.Empty(t, fake.policy.Rules, "removing the grant revokes the existing actor")
	require.Equal(t, 1, fake.updated)
	access = egress.Access{Destinations: []string{"https://api.example.com:443"}, Credentials: []egress.Credential{{Origin: "https://api.example.com:443", Header: "authorization", URI: "ate-secret://k8s.io/default/team-a/auth/token", Prefix: "Bearer "}}}
	require.NoError(t, reconcile())
	require.Equal(t, "Bearer ", fake.policy.Rules[0].GetHttps().GetEffects().GetReplaceHeaders()[0].Prefix)
	access.Credentials[0].URI = "ate-secret://k8s.io/default/team-a/rotated/token"
	require.NoError(t, reconcile())
	require.Equal(t, access.Credentials[0].URI, fake.policy.Rules[0].GetHttps().GetEffects().GetReplaceHeaders()[0].CredentialUri)
	fake.getErr = status.Error(codes.Unavailable, "unavailable")
	require.Equal(t, codes.Unavailable, status.Code(reconcile()))
}

func TestEnsureActorEgressPolicyReloadsAfterConflict(t *testing.T) {
	fake := &egressPolicyFake{}
	access := egress.Access{}
	client := &Client{ControlClient: fake, cfg: Config{ControlPlaneURL: testControlPlaneURL, EgressPolicies: egressPolicyStoreFunc(func(context.Context, string, string) (egress.Access, error) { return access, nil })}}
	reconcile := func() error {
		return client.EnsureActorEgressPolicy(t.Context(), "team-a", "actor", "instance", "revision")
	}
	require.NoError(t, reconcile())
	access.Destinations = []string{"https://revoked.example.com:443"}
	fake.beforeUpdate = func() {
		// Another reconciliation committed revocation after this attempt read the
		// backend version. Retrying must resolve current grants, not replay the allow.
		access = egress.Access{}
		fake.policy.Metadata.Version++
	}
	require.NoError(t, reconcile())
	require.Empty(t, fake.policy.Rules)
	require.Zero(t, fake.updated)
}

func TestEnsureActorEgressPolicyDeniesWhenExtensionFails(t *testing.T) {
	const kept, denied = "https://mcp.example.com:443", "https://denied.example.com:443"
	fake := &egressPolicyFake{}
	access := egress.Access{
		Destinations:            []string{kept, denied},
		TokenPassthroughTargets: []egresspolicy.GatewayTarget{{Origin: kept, Header: "authorization", Prefix: "Bearer "}},
	}
	store := egressPolicyStoreFunc(func(context.Context, string, string) (egress.Access, error) { return access, nil })
	var failure error
	extension := compilerFunc(func(_ context.Context, _ egresspolicy.Input, policy *ateapipb.EgressPolicy) error {
		policy.Rules = slices.DeleteFunc(policy.Rules, func(rule *ateapipb.EgressRule) bool {
			return slices.Contains(rule.GetHttps().GetHostnames(), "denied.example.com")
		})
		policy.Rules[0].GetHttps().Effects = &ateapipb.HttpRuleEffects{ReplaceHeaders: []*ateapipb.CredentialHeader{{Header: "authorization", Prefix: "Bearer ", CredentialUri: "ate-secret://k8s.io/default/team-a/token/value"}}}
		return failure
	})
	client := &Client{ControlClient: fake, cfg: Config{ControlPlaneURL: testControlPlaneURL, EgressPolicies: store, EgressPolicyCompilers: []egresspolicy.Compiler{extension}}}
	reconcile := func() error {
		return client.EnsureActorEgressPolicy(t.Context(), "team-a", "actor", "instance", "revision")
	}

	require.NoError(t, reconcile())
	require.Len(t, fake.policy.GetRules(), 1, "the extension removed a destination")
	failure = errors.New("provider unavailable")
	require.ErrorContains(t, reconcile(), "provider unavailable")
	require.NotNil(t, fake.policy)
	require.Empty(t, fake.policy.GetRules(), "a failed extension denies all egress instead of restoring the built-in policy")
}

func TestEnsureActorEgressPolicyDeniesWhenSubstrateRejectsThePolicy(t *testing.T) {
	const kept, removed = "https://api.example.com:443", "https://removed.example.com:443"
	fake := &egressPolicyFake{}
	access := egress.Access{Destinations: []string{kept, removed}}
	client := &Client{ControlClient: fake, cfg: Config{ControlPlaneURL: testControlPlaneURL, EgressPolicies: egressPolicyStoreFunc(func(context.Context, string, string) (egress.Access, error) { return access, nil })}}
	reconcile := func() error {
		return client.EnsureActorEgressPolicy(t.Context(), "team-a", "actor", "instance", "revision")
	}
	require.NoError(t, reconcile())
	require.Len(t, fake.policy.GetRules(), 2)

	t.Run("Given an Actor with an applied policy, when Substrate rejects its replacement as invalid, assert that the Actor is denied all egress and the rejection is returned", func(t *testing.T) {
		access = egress.Access{Destinations: []string{kept}}
		fake.rejectRules = status.Error(codes.InvalidArgument, "token_exchange.resources: Invalid value")

		err := reconcile()

		require.ErrorContains(t, err, "token_exchange.resources: Invalid value")
		require.Empty(t, fake.policy.GetRules(), "the Actor must not keep the destination the new policy removed")
	})
	t.Run("Given a denied Actor, when Substrate accepts the policy again, assert that the policy is applied", func(t *testing.T) {
		fake.rejectRules = nil

		require.NoError(t, reconcile())

		require.Len(t, fake.policy.GetRules(), 1)
	})
}

type egressPolicyFake struct {
	ateapipb.ControlClient
	// rejectRules is returned for any policy that has rules, as Substrate does
	// for a policy it finds invalid.
	rejectRules       error
	policy            *ateapipb.EgressPolicy
	actor             *ateapipb.ObjectRef
	createErr, getErr error
	created, updated  int
	beforeUpdate      func()
	afterCreate       func()
}

func (f *egressPolicyFake) CreateActorEgressPolicy(_ context.Context, req *ateapipb.CreateActorEgressPolicyRequest, _ ...grpc.CallOption) (*ateapipb.EgressPolicy, error) {
	f.actor = req.Actor
	if f.policy != nil {
		return nil, status.Error(codes.AlreadyExists, "exists")
	}
	if f.rejectRules != nil && len(req.EgressPolicy.GetRules()) > 0 {
		return nil, f.rejectRules
	}
	f.policy = proto.CloneOf(req.EgressPolicy)
	f.policy.Metadata.Uid = "policy-uid"
	f.policy.Metadata.Version = 1
	f.created++
	if f.afterCreate != nil {
		f.afterCreate()
	}
	return proto.CloneOf(f.policy), f.createErr
}

func (f *egressPolicyFake) GetActorEgressPolicy(_ context.Context, req *ateapipb.GetActorEgressPolicyRequest, _ ...grpc.CallOption) (*ateapipb.EgressPolicy, error) {
	if req.GetName() != "default" {
		return nil, status.Error(codes.InvalidArgument, "singleton policy name must be default")
	}
	f.actor = req.Actor
	if f.getErr != nil {
		return nil, f.getErr
	}
	if f.policy == nil {
		return nil, status.Error(codes.NotFound, "missing")
	}
	return proto.CloneOf(f.policy), nil
}

func (f *egressPolicyFake) UpdateActorEgressPolicy(_ context.Context, req *ateapipb.UpdateActorEgressPolicyRequest, _ ...grpc.CallOption) (*ateapipb.EgressPolicy, error) {
	if f.beforeUpdate != nil {
		f.beforeUpdate()
		f.beforeUpdate = nil
	}
	if req.EgressPolicy.Metadata.Version != f.policy.Metadata.Version || req.EgressPolicy.Metadata.Uid != f.policy.Metadata.Uid {
		return nil, status.Error(codes.Aborted, "version conflict")
	}
	if f.rejectRules != nil && len(req.EgressPolicy.GetRules()) > 0 {
		return nil, f.rejectRules
	}
	f.policy = proto.CloneOf(req.EgressPolicy)
	f.policy.Metadata.Version++
	f.updated++
	return proto.CloneOf(f.policy), nil
}

func TestEnsureActorEgressPolicyCatchesUpdateDuringCreation(t *testing.T) {
	fake := &egressPolicyFake{}
	access := egress.Access{Destinations: []string{"https://revoked.example.com:443"}}
	client := &Client{ControlClient: fake, cfg: Config{ControlPlaneURL: testControlPlaneURL, EgressPolicies: egressPolicyStoreFunc(func(context.Context, string, string) (egress.Access, error) { return access, nil })}}
	fake.afterCreate = func() {
		// The controller published revocation, but its actor discovery ran before
		// creation. There is no concurrent Substrate write to cause a CAS conflict.
		access = egress.Access{}
	}
	err := client.EnsureActorEgressPolicy(t.Context(), "team", "actor", "instance", "revision")
	require.NoError(t, err)
	require.Empty(t, fake.policy.Rules)
	require.Equal(t, 1, fake.created)
	require.Equal(t, 1, fake.updated)
}

func TestEnsureActorEgressPolicyRequiresPersistedPolicy(t *testing.T) {
	fake := &egressPolicyFake{}
	unavailable := errors.New("intended policy unavailable")
	client := &Client{ControlClient: fake, cfg: Config{ControlPlaneURL: testControlPlaneURL, EgressPolicies: egressPolicyStoreFunc(func(context.Context, string, string) (egress.Access, error) { return egress.Access{}, unavailable })}}
	err := client.EnsureActorEgressPolicy(t.Context(), "team", "actor", "instance", "revision")
	require.ErrorIs(t, err, unavailable)
	require.Zero(t, fake.created)
	require.Zero(t, fake.updated)
}
