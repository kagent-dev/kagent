package controller

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"

	ateapipb "go.ate.dev/substrate/api/ateapi/v1"
	"google.golang.org/protobuf/proto"
	"istio.io/istio/pkg/kube/krt"

	kagentv1alpha3 "github.com/kagent-dev/kagent/go/api/v1alpha3"
	"github.com/kagent-dev/kagent/go/core/internal/egress"
	"github.com/kagent-dev/kagent/go/core/internal/substrate"
	"github.com/kagent-dev/kagent/go/core/internal/translator"
)

// Sandbox preparation uses the same informer graph as Agents. Only observations
// of external work are mutable; compilation never performs I/O.
type sandboxCollections struct {
	states       krt.Collection[sandboxReconciliation]
	observations krt.StaticCollection[sandboxRuntimeObservation]
}

type sandboxReconciliation struct {
	Template             *kagentv1alpha3.SandboxTemplate
	RevisionID           string
	SourceSnapshot       json.RawMessage
	EgressGrant          egress.Access // Requested union, including conflicting grants.
	EgressIssues         []translator.EgressGrantIssue
	EgressConflict       string
	DesiredActorTemplate *ateapipb.ActorTemplate
	CompilationError     string
	Golden               goldenProgress
	Failure              *ReconciliationFailure
}

func (s sandboxReconciliation) ResourceName() string {
	return s.Template.Namespace + "/" + s.Template.Name
}

var _ krt.Equaler[sandboxReconciliation] = sandboxReconciliation{}

func (s sandboxReconciliation) Equals(other sandboxReconciliation) bool {
	if !proto.Equal(s.DesiredActorTemplate, other.DesiredActorTemplate) {
		return false
	}
	s.DesiredActorTemplate, other.DesiredActorTemplate = nil, nil
	return reflect.DeepEqual(s, other)
}

func (s sandboxReconciliation) desiredRevision() string {
	if s.RevisionID != "" {
		return s.RevisionID
	}
	// Unresolved inputs must replace the old desired edge without inventing a
	// runnable revision. Kubernetes generation identifies the requested spec.
	return fmt.Sprintf("pending:%s:%d", s.Template.UID, s.Template.Generation)
}

func (s sandboxReconciliation) canPrepare() bool {
	return s.DesiredActorTemplate != nil && (s.Failure == nil || s.Failure.Retryable)
}

type sandboxRuntimeObservation struct {
	Key        string
	RevisionID string
	Golden     goldenProgress
	Failure    *ReconciliationFailure
}

func (s sandboxRuntimeObservation) ResourceName() string { return s.Key }

func newSandboxCollections(inputs Collections, policy substrate.SandboxPolicy, opts krt.OptionsBuilder) sandboxCollections {
	observations := krt.NewMutableCollection[sandboxRuntimeObservation](nil, nil, opts.WithName("SandboxRuntimeObservations")...)
	states := krt.NewCollection(inputs.SandboxTemplates, func(ctx krt.HandlerContext, template *kagentv1alpha3.SandboxTemplate) *sandboxReconciliation {
		state := &sandboxReconciliation{Template: template}
		if !template.DeletionTimestamp.IsZero() {
			return state
		}
		resolution := translator.CompileEgressPolicies(ctx, translator.Collections{EgressPolicies: inputs.EgressPolicies, Secrets: inputs.Secrets}, template.Namespace, template.Spec.EgressPolicyRefs)
		state.EgressGrant, state.EgressIssues = resolution.Access, resolution.Issues
		// Sandboxes have no pinned model or tool access.
		if _, err := egress.CanonicalAccess(state.EgressGrant.Destinations, state.EgressGrant.Credentials, nil); err != nil {
			state.EgressConflict = err.Error()
		}
		pool, err := translator.ResolveWorkerPool(ctx, translator.Collections{WorkerPools: inputs.WorkerPools, WorkerPoolNamespaces: inputs.WorkerPoolNamespaces}, template.Namespace, template.Spec.Substrate.WorkerPoolRef)
		var missingPool *translator.WorkerPoolNotFoundError
		switch {
		case errors.As(err, &missingPool):
			state.Failure = &ReconciliationFailure{Reason: "WorkerPoolNotFound", Message: "The referenced sandbox WorkerPool does not exist"}
		case err != nil:
			state.Failure = &ReconciliationFailure{Reason: "WorkerPoolNotAllowed", Message: err.Error()}
		default:
			workspace, goldenAccess, err := translator.CompileWorkspace(ctx, inputs.Secrets, template.Namespace, template.Spec.Workspace)
			if err == nil {
				state.DesiredActorTemplate, state.RevisionID, state.SourceSnapshot, err = substrate.SandboxActorTemplate(template, pool.Spec.DefaultSandboxClass(), policy, workspace, goldenAccess)
			}
			if err != nil {
				state.CompilationError = err.Error()
				state.Failure = &ReconciliationFailure{Reason: sandboxPreparationFailed, Message: sandboxPreparationFailureMessage}
			}
		}
		observation := krt.FetchOne(ctx, observations.AsCollection(), krt.FilterKey(state.ResourceName()))
		if observation == nil || observation.RevisionID != state.desiredRevision() {
			return state
		}
		if observation.Failure != nil {
			state.Failure, state.Golden = observation.Failure, observation.Golden
		} else if state.Failure == nil {
			state.Golden = observation.Golden
		}
		return state
	}, opts.WithName("SandboxReconciliations")...)
	return sandboxCollections{states: states, observations: observations}
}
