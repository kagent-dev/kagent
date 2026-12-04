package controller

import (
	"context"
	"fmt"

	"github.com/hashicorp/go-multierror"
	"golang.org/x/sync/errgroup"

	"github.com/kagent-dev/kagent/go/core/internal/database"
	"github.com/kagent-dev/kagent/go/core/internal/substrate"
)

type actorEgressStore interface {
	ListRuntimeEgressSourceTargets(context.Context, database.RuntimeEgressSource, string, int) ([]database.RuntimeEgressTarget, error)
}

// applySourceEgress updates every allocated actor, including suspended actors and
// former source UIDs. Preparation retries the source on failure, even when its
// grants are unchanged. Continue past individual failures so one unavailable
// actor cannot prevent revocation on the others.
func applySourceEgress(ctx context.Context, store actorEgressStore, actors substrate.EgressClient, source database.RuntimeEgressSource) error {
	const pageSize = 100
	var failures *multierror.Error
	after := ""
	for {
		targets, err := store.ListRuntimeEgressSourceTargets(ctx, source, after, pageSize)
		if err != nil {
			return multierror.Append(failures, fmt.Errorf("failed to list %s %s/%s actors: %w", source.Kind, source.Namespace, source.Name, err)).ErrorOrNil()
		}
		var group errgroup.Group
		group.SetLimit(16)
		for _, target := range targets {
			group.Go(func() error {
				if err := applyActorEgress(ctx, actors, target); err != nil {
					return fmt.Errorf("failed to apply actor %s egress: %w", target.ID, err)
				}
				return nil
			})
		}
		if err := group.Wait(); err != nil {
			failures = multierror.Append(failures, err)
		}
		if len(targets) < pageSize {
			return failures.ErrorOrNil()
		}
		after = targets[len(targets)-1].ID
	}
}

func applyActorEgress(ctx context.Context, actors substrate.EgressClient, target database.RuntimeEgressTarget) error {
	binding := substrate.ActorBinding{InstanceID: target.ID, Revision: target.Revision, Atespace: target.Atespace, Name: substrate.ActorName(target.ID), TemplateAtespace: target.Atespace, TemplateName: target.TemplateName}
	return substrate.ApplyActorEgress(ctx, actors, binding, target.ActorUID)
}
