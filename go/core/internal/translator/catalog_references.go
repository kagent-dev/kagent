package translator

import (
	"slices"

	"github.com/kagent-dev/kagent/go/api/v1alpha3"
)

// CatalogReferences names the entries of the egress gateway's catalog that a compiled
// Agent calls. The names are client configuration, not grants: nothing here says what a
// sandbox may reach. Each list is sorted, holds a name once, and is nil when empty.
type CatalogReferences struct {
	Models     []string
	MCPServers []string
}

// CatalogReferencesOf collects the gateway entries named by an agent and its Shared
// agents, and by models resolved outside that tree, such as a summarizer or memory model.
func CatalogReferencesOf(root *AgentInput, outside ...*ResolvedModelConfig) CatalogReferences {
	var references CatalogReferences
	addModel := func(model *ResolvedModelConfig) {
		if model != nil && model.CatalogModel != "" {
			references.Models = append(references.Models, model.CatalogModel)
		}
	}
	var visit func(*AgentInput)
	visit = func(agent *AgentInput) {
		if agent == nil {
			return
		}
		addModel(agent.ResolvedModelConfig)
		for _, tool := range agent.MCPTools {
			if server := tool.Binding.Server; server.GroupKind() == v1alpha3.MCPServerGroupKind {
				references.MCPServers = append(references.MCPServers, server.Name)
			}
		}
		for _, child := range agent.Shared {
			visit(child.Agent)
		}
	}
	visit(root)
	for _, model := range outside {
		addModel(model)
	}
	slices.Sort(references.Models)
	references.Models = slices.Compact(references.Models)
	slices.Sort(references.MCPServers)
	references.MCPServers = slices.Compact(references.MCPServers)
	return references
}
