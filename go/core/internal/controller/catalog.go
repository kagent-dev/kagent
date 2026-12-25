package controller

import (
	"context"
	"fmt"
	"slices"
	"time"

	"istio.io/istio/pkg/kube/krt"
	"sigs.k8s.io/controller-runtime/pkg/manager"

	"github.com/kagent-dev/kagent/go/core/internal/gatewaycatalog"
	"github.com/kagent-dev/kagent/go/core/internal/translator"
	"github.com/kagent-dev/kagent/go/pkg/logging"
)

const (
	catalogSnapshotName = "gateway-catalog"
	// maxAgentWarnings is the MaxItems of AgentStatus.Warnings. A longer list
	// would make the API server refuse the whole status.
	maxAgentWarnings = 100
)

// CatalogSnapshot is what the egress gateway's catalog held when it was
// last read. There is at most one, and none until the first successful read:
// without a snapshot nothing is known to be missing.
type CatalogSnapshot struct {
	// Models are the catalog's model and virtual model names, which may be patterns. Sorted.
	Models []string
	// MCPServers are the catalog's MCP entry names. Sorted.
	MCPServers []string
}

func (CatalogSnapshot) ResourceName() string { return catalogSnapshotName }

func newCatalogSnapshot(models, virtualModels, targets []gatewaycatalog.Resource) CatalogSnapshot {
	var snapshot CatalogSnapshot
	// An Agent names a virtual model like any other.
	for _, model := range slices.Concat(models, virtualModels) {
		// A model without a name is not one an Agent can ask for.
		if name := gatewaycatalog.ResourceName(model); name != "" {
			snapshot.Models = append(snapshot.Models, name)
		}
	}
	slices.Sort(snapshot.Models)
	for _, server := range gatewaycatalog.MCPServers(targets, nil, nil) {
		snapshot.MCPServers = append(snapshot.MCPServers, server.Name)
	}
	snapshot.Models = slices.Compact(snapshot.Models)
	return snapshot
}

func (s CatalogSnapshot) hasModel(name string) bool {
	return slices.ContainsFunc(s.Models, func(model string) bool { return gatewaycatalog.ModelNameMatches(model, name) })
}

// catalogWarnings names each catalog entry an Agent calls that the catalog
// does not have. The Agent is not blocked: the entry may be added later, and the
// gateway, not kagent, decides what a sandbox reaches.
func catalogWarnings(references translator.CatalogReferences, snapshot *CatalogSnapshot) []string {
	if snapshot == nil {
		return nil
	}
	var warnings []string
	for _, model := range references.Models {
		if !snapshot.hasModel(model) {
			warnings = append(warnings, fmt.Sprintf("model %q is not in the catalog", model))
		}
	}
	for _, server := range references.MCPServers {
		if !slices.Contains(snapshot.MCPServers, server) {
			warnings = append(warnings, fmt.Sprintf("MCP server %q is not in the catalog", server))
		}
	}
	return warnings
}

type catalogLister interface {
	List(ctx context.Context, kind string) ([]gatewaycatalog.Resource, error)
}

// CatalogPoller reads the egress gateway's catalog on an interval and
// publishes it for Agent status. The gateway has no change notification, and
// reconciling an Agent never calls the gateway.
type CatalogPoller struct {
	gateway      catalogLister
	snapshots    krt.StaticCollection[CatalogSnapshot]
	pollInterval time.Duration
}

var (
	_ manager.Runnable               = (*CatalogPoller)(nil)
	_ manager.LeaderElectionRunnable = (*CatalogPoller)(nil)
)

func NewCatalogPoller(gateway catalogLister, snapshots krt.StaticCollection[CatalogSnapshot], pollInterval time.Duration) *CatalogPoller {
	return &CatalogPoller{gateway: gateway, snapshots: snapshots, pollInterval: pollInterval}
}

// NeedLeaderElection is true because only the leader writes Agent status.
func (p *CatalogPoller) NeedLeaderElection() bool { return true }

func (p *CatalogPoller) Start(ctx context.Context) error {
	if p.pollInterval <= 0 {
		return fmt.Errorf("gateway catalog poll interval must be positive")
	}
	ticker := time.NewTicker(p.pollInterval)
	defer ticker.Stop()
	for {
		p.poll(ctx)
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

// poll replaces the snapshot after a complete read. A failed read keeps the last
// snapshot: an unreachable gateway says nothing about what its catalog holds.
func (p *CatalogPoller) poll(ctx context.Context) {
	snapshot, err := p.read(ctx)
	if err != nil {
		if ctx.Err() == nil {
			logging.FromContext(ctx).WarnContext(ctx, "failed to read the gateway catalog; keeping the last snapshot", "error", err)
		}
		return
	}
	p.snapshots.ConditionalUpdateObject(snapshot)
}

func (p *CatalogPoller) read(ctx context.Context) (CatalogSnapshot, error) {
	models, err := p.gateway.List(ctx, gatewaycatalog.KindModel)
	if err != nil {
		return CatalogSnapshot{}, err
	}
	virtualModels, err := p.gateway.List(ctx, gatewaycatalog.KindVirtualModel)
	if err != nil {
		return CatalogSnapshot{}, err
	}
	targets, err := p.gateway.List(ctx, gatewaycatalog.KindMCPTarget)
	if err != nil {
		return CatalogSnapshot{}, err
	}
	return newCatalogSnapshot(models, virtualModels, targets), nil
}
