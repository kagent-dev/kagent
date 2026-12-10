package mcp

import (
	"context"
	"fmt"
	"sync"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	adkagent "google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/tool"

	"github.com/kagent-dev/kagent/go/pkg/logging"
)

type discoveryScopeKey struct{}

// WithDiscoveryScope remembers unavailable MCP toolsets for one runner.Run or
// A2A execution, including all its model steps and sub-agent calls. Start a new
// scope for each execution, even when an approval resume reuses InvocationID.
// The scope contains no connections and needs no explicit cleanup.
func WithDiscoveryScope(ctx context.Context) context.Context {
	return context.WithValue(ctx, discoveryScopeKey{}, &discoveryScope{
		omitted: make(map[*mcpAppToolset]bool),
		passes:  make(map[*mcpToolsetGroup]map[*mcpAppToolset][]tool.Tool),
	})
}

type discoveryScope struct {
	mu      sync.Mutex
	omitted map[*mcpAppToolset]bool
	// passes caches one step's resolved tools for sibling toolsets in a group
	// so ADK's per-toolset Tools() loop does not repeat tools/list requests.
	passes map[*mcpToolsetGroup]map[*mcpAppToolset][]tool.Tool
}

func (d *discoveryScope) isOmitted(ts *mcpAppToolset) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.omitted[ts]
}

func (d *discoveryScope) omit(ts *mcpAppToolset) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.omitted[ts] = true
	for _, pass := range d.passes {
		delete(pass, ts)
	}
}

func (d *discoveryScope) takePass(group *mcpToolsetGroup, ts *mcpAppToolset) ([]tool.Tool, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	tools, ok := d.passes[group][ts]
	if ok {
		delete(d.passes[group], ts)
	}
	return tools, ok
}

func (d *discoveryScope) storePass(group *mcpToolsetGroup, caller *mcpAppToolset, results map[*mcpAppToolset][]tool.Tool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	pass := make(map[*mcpAppToolset][]tool.Tool, len(results))
	for member, tools := range results {
		if member != caller && !d.omitted[member] {
			pass[member] = tools
		}
	}
	d.passes[group] = pass
}

// Raw metadata survives SDK cache hits, including pages from incomplete lists.
// Published app names change only after successful discovery and are retained
// after removal for historical result compaction. Visibility is enforced on
// each raw tools/list response, never by these maps.
type mcpAppDiscovery struct {
	mu             sync.Mutex
	listedAppNames map[string]bool
	appToolNames   map[string]bool
}

func (d *mcpAppDiscovery) publish(raw, exposed []tool.Tool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for i, t := range raw {
		rawName := t.Name()
		exposedName := exposed[i].Name()
		if d.listedAppNames[rawName] {
			d.appToolNames[exposedName] = true
		} else {
			delete(d.appToolNames, exposedName)
			delete(d.appToolNames, rawName)
		}
	}
}

type mcpAppToolset struct {
	inner      tool.Toolset
	discovery  *mcpAppDiscovery
	basePrefix string
	prefix     string
	index      int
	group      *mcpToolsetGroup
}

var _ tool.Toolset = (*mcpAppToolset)(nil)

func (m *mcpAppToolset) Name() string { return m.inner.Name() }

func (m *mcpAppToolset) Tools(ctx adkagent.ReadonlyContext) ([]tool.Tool, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	scope, _ := ctx.Value(discoveryScopeKey{}).(*discoveryScope)
	if scope != nil && scope.isOmitted(m) {
		return nil, nil
	}
	if m.group != nil {
		return m.group.toolsFor(ctx, m, scope)
	}
	tools, ok, err := m.discoverRaw(ctx, scope)
	if err != nil || !ok {
		return nil, err
	}
	m.discovery.publish(tools, tools)
	if scope != nil && scope.isOmitted(m) {
		return nil, nil
	}
	return tools, nil
}

func (m *mcpAppToolset) discoverRaw(ctx adkagent.ReadonlyContext, scope *discoveryScope) ([]tool.Tool, bool, error) {
	tools, err := m.inner.Tools(ctx)
	if ctx.Err() != nil {
		return nil, false, ctx.Err()
	}
	if err != nil {
		if scope == nil {
			return nil, false, err
		}
		scope.omit(m)
		logging.FromContext(ctx).WarnContext(ctx, "failed to discover MCP tools; omitting toolset for this invocation", "error", err)
		return nil, false, nil
	}
	return tools, true, nil
}

// MCPAppToolNamesFromToolsets returns successfully discovered MCP App-capable
// tool names, including names retained for historical model-result compaction.
// Call it during model preparation, after Tools has run.
func MCPAppToolNamesFromToolsets(ctx context.Context, toolsets []tool.Toolset) map[string]bool {
	out := make(map[string]bool)
	scope, _ := ctx.Value(discoveryScopeKey{}).(*discoveryScope)
	for _, ts := range toolsets {
		aware, ok := ts.(*mcpAppToolset)
		if !ok || scope != nil && scope.isOmitted(aware) {
			continue
		}
		aware.discovery.mu.Lock()
		for name := range aware.discovery.appToolNames {
			out[name] = true
		}
		aware.discovery.mu.Unlock()
	}
	return out
}

func newMCPAppClient(server string, configuredFilter map[string]bool, discovery *mcpAppDiscovery) *mcpsdk.Client {
	client := newElicitingClient(server, &mcpsdk.ClientOptions{
		Capabilities: mcpUIClientCapabilities(),
		// New-protocol servers subscribe only when a handler is configured.
		// The SDK itself invalidates its list cache on these notifications.
		ToolListChangedHandler: func(context.Context, *mcpsdk.ToolListChangedRequest) {},
	})
	client.AddSendingMiddleware(captureImages)
	client.AddSendingMiddleware(func(next mcpsdk.MethodHandler) mcpsdk.MethodHandler {
		return func(ctx context.Context, method string, req mcpsdk.Request) (mcpsdk.Result, error) {
			if method != "tools/list" {
				return next(ctx, method, req)
			}
			result, err := next(ctx, method, req)
			if err != nil {
				return nil, err
			}
			page, ok := result.(*mcpsdk.ListToolsResult)
			if !ok || page == nil {
				return nil, fmt.Errorf("invalid MCP tools/list result")
			}
			visible := make([]*mcpsdk.Tool, 0, len(page.Tools))
			discovery.mu.Lock()
			for _, t := range page.Tools {
				if t == nil || t.Name == "" || len(configuredFilter) > 0 && !configuredFilter[t.Name] {
					continue
				}
				switch mcpToolKindOf(t.Meta) {
				case mcpToolKindAppInternal:
					continue
				case mcpToolKindApp:
					discovery.listedAppNames[t.Name] = true
				default:
					delete(discovery.listedAppNames, t.Name)
				}
				visible = append(visible, t)
			}
			discovery.mu.Unlock()
			page.Tools = visible
			// ListTools caches this already-filtered response after middleware
			// returns. Preserve its TTL and all other response metadata.
			return page, nil
		}
	})
	return client
}
