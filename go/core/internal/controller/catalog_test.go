package controller

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"istio.io/istio/pkg/kube/krt"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	kagentv1alpha3 "github.com/kagent-dev/kagent/go/api/v1alpha3"
	"github.com/kagent-dev/kagent/go/core/internal/gatewaycatalog"
	"github.com/kagent-dev/kagent/go/core/internal/translator"
)

func TestAgentStatusWarnsAboutMissingGatewayEntries(t *testing.T) {
	references := translator.CatalogReferences{Models: []string{"gpt-5"}, MCPServers: []string{"github"}}
	modelWarning := `model "gpt-5" is not in the catalog`
	serverWarning := `MCP server "github" is not in the catalog`

	for _, scenario := range []struct {
		name    string
		catalog *CatalogSnapshot
		want    []string
	}{
		{name: "a catalog without either entry", catalog: &CatalogSnapshot{Models: []string{"gpt-4"}, MCPServers: []string{"gitlab"}}, want: []string{"compiled", modelWarning, serverWarning}},
		{name: "an empty catalog", catalog: &CatalogSnapshot{}, want: []string{"compiled", modelWarning, serverWarning}},
		{name: "a catalog with both entries", catalog: &CatalogSnapshot{Models: []string{"gpt-5"}, MCPServers: []string{"github"}}, want: []string{"compiled"}},
		{name: "a catalog whose model pattern serves the model", catalog: &CatalogSnapshot{Models: []string{"claude-*", "gpt-*"}, MCPServers: []string{"github"}}, want: []string{"compiled"}},
		{name: "a catalog whose model pattern serves other models only", catalog: &CatalogSnapshot{Models: []string{"claude-*"}, MCPServers: []string{"github"}}, want: []string{"compiled", modelWarning}},
		{name: "a catalog with the model only", catalog: &CatalogSnapshot{Models: []string{"gpt-5"}, MCPServers: []string{"github-enterprise"}}, want: []string{"compiled", serverWarning}},
		{name: "no catalog snapshot yet", catalog: nil, want: []string{"compiled"}},
	} {
		t.Run("Given a ready Agent that names a catalog model and a catalog MCP server and "+scenario.name+", when its status is computed, assert that it warns about exactly the missing entries", func(t *testing.T) {
			fixture := newCatalogStatusFixture(t, references, scenario.catalog)

			status := fixture.AssertThatStatusHasWarnings(scenario.want)

			require.True(t, apimeta.IsStatusConditionTrue(status.Conditions, kagentv1alpha3.AgentConditionReady), "a missing entry must not block the Agent")
			require.Len(t, status.Conditions, 5, "the warning must not add a condition")
			require.Equal(t, fixture.state.Target.RevisionID.String(), status.DesiredRevision)
			require.Equal(t, fixture.state.Target.RevisionID.String(), status.LatestSuccessfulRevision)
		})
	}

	t.Run("Given a ready Agent that names no catalog entry and an empty catalog, when its status is computed, assert that it has no catalog warning", func(t *testing.T) {
		newCatalogStatusFixture(t, translator.CatalogReferences{}, &CatalogSnapshot{}).
			AssertThatStatusHasWarnings([]string{"compiled"})
	})
}

func TestCatalogChangeRewritesAgentStatusWithoutASpecChange(t *testing.T) {
	t.Run("Given an Agent whose catalog model is missing from the catalog, when the catalog gains a pattern that serves it and later loses it, assert that the warning follows the catalog", func(t *testing.T) {
		references := translator.CatalogReferences{Models: []string{"gpt-5"}}
		fixture := newCatalogStatusFixture(t, references, &CatalogSnapshot{})
		fixture.AssertThatStatusHasWarnings([]string{"compiled", `model "gpt-5" is not in the catalog`})

		fixture.catalog.ConditionalUpdateObject(CatalogSnapshot{Models: []string{"gpt-*"}})
		fixture.AssertThatStatusHasWarnings([]string{"compiled"})

		fixture.catalog.ConditionalUpdateObject(CatalogSnapshot{Models: []string{"claude-*"}})
		fixture.AssertThatStatusHasWarnings([]string{"compiled", `model "gpt-5" is not in the catalog`})
	})
}

func TestCatalogWarningsFitTheStatusLimit(t *testing.T) {
	t.Run("Given an Agent with ninety-nine compilation warnings and two missing catalog entries, when its status is computed, assert that the warnings stop at the API limit", func(t *testing.T) {
		references := translator.CatalogReferences{Models: []string{"gpt-5"}, MCPServers: []string{"github"}}
		fixture := newCatalogStatusFixture(t, references, nil)
		var compiled []string
		for i := range 99 {
			compiled = append(compiled, fmt.Sprintf("compiled %d", i))
		}
		fixture.state.Warnings = compiled
		fixture.states.UpdateObject(fixture.state)

		fixture.catalog.ConditionalUpdateObject(CatalogSnapshot{})

		fixture.AssertThatStatusHasWarnings(slices.Concat(compiled, []string{`model "gpt-5" is not in the catalog`}))
	})
}

func TestCatalogPoller(t *testing.T) {
	models := []gatewaycatalog.Resource{
		{ID: "gpt-*", Value: map[string]any{"name": "gpt-*", "provider": "openAI"}, Source: "database"},
		{ID: "claude-catalog", Value: map[string]any{"name": "claude-catalog"}, Source: "file"},
	}
	targets := []gatewaycatalog.Resource{
		{ID: "/tools/mcp:weather", Value: map[string]any{"name": "weather", "endpoint": "/tools/mcp"}},
		{ID: "/tools/mcp:notes", Value: map[string]any{"name": "notes", "endpoint": "/tools/mcp"}},
		{ID: "/github/mcp:github", Value: map[string]any{"name": "github", "endpoint": "/github/mcp"}},
		{ID: "/mcp:legacy", Value: map[string]any{"name": "legacy", "endpoint": "/mcp"}},
	}
	virtualModels := []gatewaycatalog.Resource{{ID: "smart", Value: map[string]any{"name": "smart"}, Source: "database"}}
	want := CatalogSnapshot{Models: []string{"claude-catalog", "gpt-*", "smart"}, MCPServers: []string{"github", "tools"}}

	t.Run("Given a gateway with models, a virtual model and MCP targets, when the catalog is polled, assert that the snapshot holds the names of both kinds of model and one name per MCP entry", func(t *testing.T) {
		fixture := newCatalogPollerFixture(t)
		fixture.gateway.resources = map[string][]gatewaycatalog.Resource{gatewaycatalog.KindModel: models, gatewaycatalog.KindVirtualModel: virtualModels, gatewaycatalog.KindMCPTarget: targets}

		fixture.poller.poll(t.Context())

		require.Equal(t, []CatalogSnapshot{want}, fixture.snapshots.List())
	})

	t.Run("Given a gateway that never answered, when a poll fails, assert that there is still no snapshot", func(t *testing.T) {
		fixture := newCatalogPollerFixture(t)
		fixture.gateway.failure = errors.New("connection refused")

		fixture.poller.poll(t.Context())

		require.Empty(t, fixture.snapshots.List())
	})

	for _, failing := range []string{gatewaycatalog.KindModel, gatewaycatalog.KindVirtualModel, gatewaycatalog.KindMCPTarget} {
		t.Run("Given a snapshot from an earlier poll, when listing "+failing+" fails on the next poll, assert that the last snapshot is kept whole", func(t *testing.T) {
			fixture := newCatalogPollerFixture(t)
			fixture.gateway.resources = map[string][]gatewaycatalog.Resource{gatewaycatalog.KindModel: models, gatewaycatalog.KindVirtualModel: virtualModels, gatewaycatalog.KindMCPTarget: targets}
			fixture.poller.poll(t.Context())
			require.Equal(t, []CatalogSnapshot{want}, fixture.snapshots.List())
			// The half that still answers is now empty; a partial read must not publish it.
			fixture.gateway.resources = nil
			fixture.gateway.failingKind = failing

			fixture.poller.poll(t.Context())

			require.Equal(t, []CatalogSnapshot{want}, fixture.snapshots.List())
		})
	}

	t.Run("Given a snapshot from an earlier poll, when the gateway's catalog is emptied and polled again, assert that the snapshot is replaced by an empty one", func(t *testing.T) {
		fixture := newCatalogPollerFixture(t)
		fixture.gateway.resources = map[string][]gatewaycatalog.Resource{gatewaycatalog.KindModel: models, gatewaycatalog.KindVirtualModel: virtualModels, gatewaycatalog.KindMCPTarget: targets}
		fixture.poller.poll(t.Context())
		fixture.gateway.resources = nil

		fixture.poller.poll(t.Context())

		require.Equal(t, []CatalogSnapshot{{}}, fixture.snapshots.List())
	})

	t.Run("Given a gateway whose catalog changes, when the poller runs, assert that it reads at once, reads again on its interval and stops with its context", func(t *testing.T) {
		fixture := newCatalogPollerFixture(t)
		fixture.gateway.resources = map[string][]gatewaycatalog.Resource{gatewaycatalog.KindModel: models[:1]}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)

		go func() { done <- fixture.poller.Start(ctx) }()

		waitFor(t, func() bool {
			return len(fixture.snapshots.List()) == 1 && len(fixture.snapshots.List()[0].Models) == 1
		})
		fixture.gateway.set(map[string][]gatewaycatalog.Resource{gatewaycatalog.KindModel: models})
		waitFor(t, func() bool { return len(fixture.snapshots.List()[0].Models) == 2 })
		cancel()
		require.NoError(t, <-done)
	})

	t.Run("Given a poller without a positive interval, when it starts, assert that it refuses to run", func(t *testing.T) {
		fixture := newCatalogPollerFixture(t)
		fixture.poller.pollInterval = 0

		require.ErrorContains(t, fixture.poller.Start(t.Context()), "must be positive")
	})
}

type catalogStatusFixture struct {
	t        *testing.T
	state    AgentReconciliation
	states   krt.StaticCollection[AgentReconciliation]
	catalog  krt.StaticCollection[CatalogSnapshot]
	statuses krt.StatusCollection[*kagentv1alpha3.Agent, kagentv1alpha3.AgentStatus]
}

// newCatalogStatusFixture computes the status of one ready Agent that
// compiled with one warning of its own, beside the given catalog snapshot.
func newCatalogStatusFixture(t *testing.T, references translator.CatalogReferences, catalog *CatalogSnapshot) *catalogStatusFixture {
	t.Helper()
	stop := make(chan struct{})
	t.Cleanup(func() { close(stop) })
	opts := krt.NewOptionsBuilder(stop, "gateway-catalog", nil)
	agent := &kagentv1alpha3.Agent{ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "assistant", Generation: 1}}
	fixture := &catalogStatusFixture{t: t, state: AgentReconciliation{
		Agent: agent, Target: &compiledTarget{RevisionID: translator.RevisionID{1}},
		Warnings: []string{"compiled"}, CatalogReferences: references, Golden: goldenProgress{phase: goldenReady},
	}}
	var snapshots []CatalogSnapshot
	if catalog != nil {
		snapshots = append(snapshots, *catalog)
	}
	fixture.states = krt.NewMutableCollection(nil, []AgentReconciliation{fixture.state}, opts.WithName("Reconciliations")...)
	fixture.catalog = krt.NewMutableCollection(nil, snapshots, opts.WithName("CatalogSnapshots")...)
	fixture.statuses = newAgentStatuses(
		krt.NewStaticCollection(nil, []*kagentv1alpha3.Agent{agent}, opts.WithName("Agents")...),
		fixture.states.AsCollection(), fixture.catalog.AsCollection(), opts,
	)
	return fixture
}

func (f *catalogStatusFixture) AssertThatStatusHasWarnings(want []string) kagentv1alpha3.AgentStatus {
	f.t.Helper()
	var status kagentv1alpha3.AgentStatus
	require.Eventually(f.t, func() bool {
		computed := f.statuses.GetKey("team-a/assistant")
		if computed == nil {
			return false
		}
		status = computed.Status
		return len(status.Warnings) == len(want)
	}, time.Second, time.Millisecond)
	require.Equal(f.t, want, status.Warnings)
	return status
}

type catalogPollerFixture struct {
	gateway   *fakeCatalogLister
	snapshots krt.StaticCollection[CatalogSnapshot]
	poller    *CatalogPoller
}

func newCatalogPollerFixture(t *testing.T) *catalogPollerFixture {
	t.Helper()
	stop := make(chan struct{})
	t.Cleanup(func() { close(stop) })
	opts := krt.NewOptionsBuilder(stop, "gateway-catalog-poller", nil)
	gateway := &fakeCatalogLister{}
	snapshots := krt.NewMutableCollection[CatalogSnapshot](nil, nil, opts.WithName("CatalogSnapshots")...)
	return &catalogPollerFixture{gateway: gateway, snapshots: snapshots, poller: NewCatalogPoller(gateway, snapshots, 5*time.Millisecond)}
}

type fakeCatalogLister struct {
	mu          sync.Mutex
	resources   map[string][]gatewaycatalog.Resource
	failure     error
	failingKind string
}

var _ catalogLister = (*fakeCatalogLister)(nil)

func (g *fakeCatalogLister) set(resources map[string][]gatewaycatalog.Resource) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.resources = resources
}

func (g *fakeCatalogLister) List(_ context.Context, kind string) ([]gatewaycatalog.Resource, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.failure != nil {
		return nil, g.failure
	}
	if kind == g.failingKind {
		return nil, errors.New("gateway responded 500")
	}
	return g.resources[kind], nil
}
