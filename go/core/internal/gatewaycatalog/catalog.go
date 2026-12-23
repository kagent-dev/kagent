package gatewaycatalog

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// Keys of a resource value that identify it. An entry's spec is the value
// without them.
const (
	nameKey     = "name"
	endpointKey = "endpoint"
)

// Model is one model of the catalog. Spec is the gateway's llm.model value
// without its name.
type Model struct {
	Name     string
	Spec     map[string]any
	Source   string
	Revision string
}

// MCPTarget is one upstream MCP server behind a catalog entry. Spec is the
// gateway's mcp.target value without its name and endpoint.
type MCPTarget struct {
	Name     string
	Spec     map[string]any
	Source   string
	Revision string
}

// MCPServer is one MCP entry of the catalog: the targets the gateway serves
// together at the entry's endpoint, and the settings and policies of that endpoint.
type MCPServer struct {
	Name     string
	Servers  []MCPTarget
	Settings map[string]any
	// Policies are the gateway's mcp.policy values by policy name.
	Policies map[string]any
}

// Entry is one entry of the catalog that is neither a Model nor an MCPServer.
type Entry struct {
	Kind string
	Name string
	// Spec is the gateway's own configuration without the entry's name.
	Spec     any
	Source   string
	Revision string
}

// entryKind maps a catalog kind to the gateway's.
type entryKind struct {
	kind    string
	gateway string
	// named is true when the gateway keeps the name in the value, rather than
	// taking it as the resource's id.
	named bool
}

// entryKinds leave out the gateway kinds behind a Model or an MCPServer, and those
// that configure the gateway's listeners, routes and own API: every sandbox's egress
// runs through them. llm.settings holds nothing but that listener configuration.
var entryKinds = []entryKind{
	{kind: "ModelProvider", gateway: KindProvider, named: true},
	{kind: "VirtualModel", gateway: KindVirtualModel, named: true},
	{kind: "ModelPolicy", gateway: KindModelPolicy},
	{kind: "ModelAPIKey", gateway: KindAPIKey},
	{kind: "MCPServerPolicy", gateway: KindMCPPolicy},
	{kind: "ModelCatalog", gateway: KindModelCatalog},
}

// EntryKinds are the kinds of Entry, in listing order.
func EntryKinds() []string {
	kinds := make([]string, 0, len(entryKinds))
	for _, kind := range entryKinds {
		kinds = append(kinds, kind.kind)
	}
	return kinds
}

func lookupEntryKind(kind string) (entryKind, error) {
	for _, candidate := range entryKinds {
		if candidate.kind == kind {
			return candidate, nil
		}
	}
	return entryKind{}, fmt.Errorf("unknown catalog kind %q", kind)
}

// GatewayKind is the gateway's kind for a kind of Entry.
func GatewayKind(kind string) (string, error) {
	found, err := lookupEntryKind(kind)
	return found.gateway, err
}

// EntryValue returns the value the gateway stores for the entry, and the id to
// store it under. The id is empty when the gateway decides it.
func EntryValue(entry Entry) (id string, value any, err error) {
	kind, err := lookupEntryKind(entry.Kind)
	if err != nil {
		return "", nil, err
	}
	if kind.gateway == KindModelPolicy || kind.gateway == KindMCPPolicy {
		return entry.Name, entry.Spec, nil
	}
	spec, ok := entry.Spec.(map[string]any)
	if !ok {
		return "", nil, fmt.Errorf("the spec of a %s must be an object", entry.Kind)
	}
	switch {
	case kind.named:
		if _, found := spec[nameKey]; found {
			return "", nil, fmt.Errorf("the spec of a %s must not set name; it takes its name from the entry", entry.Kind)
		}
		return "", withName(spec, entry.Name), nil
	case kind.gateway == KindModelCatalog:
		// The gateway has one and names it itself.
		return "", spec, nil
	}
	return entry.Name, spec, nil
}

// Entries reads entries of one kind from the gateway's resources. The policies of
// single MCP servers are left out: they are part of their MCPServer.
func Entries(kind string, resources []Resource) ([]Entry, error) {
	found, err := lookupEntryKind(kind)
	if err != nil {
		return nil, err
	}
	entries := make([]Entry, 0, len(resources))
	for _, resource := range resources {
		if found.gateway == KindMCPPolicy && strings.HasPrefix(resource.ID, "/") {
			continue
		}
		entry := Entry{Kind: kind, Name: resource.ID, Spec: resource.Value, Source: resource.Source, Revision: resource.Revision}
		if found.named {
			entry.Name, entry.Spec = resource.field(nameKey), without(resource.Value, nameKey)
		}
		entries = append(entries, entry)
	}
	return entries, nil
}

func withName(spec map[string]any, name string) map[string]any {
	value := maps.Clone(spec)
	if value == nil {
		value = map[string]any{}
	}
	value[nameKey] = name
	return value
}

// PolicyID is the gateway's id of an MCP entry's policy.
func PolicyID(entry, policy string) string {
	return EndpointForEntry(entry) + ":" + policy
}

// EntryPolicies returns the entry's policies by name, or nil when it has none.
func EntryPolicies(entry string, policies []Resource) map[string]Resource {
	var result map[string]Resource
	for _, policy := range policies {
		if name, found := strings.CutPrefix(policy.ID, PolicyID(entry, "")); found && name != "" {
			if result == nil {
				result = map[string]Resource{}
			}
			result[name] = policy
		}
	}
	return result
}

// ModelNameMatches reports whether the catalog model name serves the requested
// name: exactly, or by prefix or suffix when the catalog name has "*" at one end.
// So "*" alone serves every name. A "*" in the requested name has no special meaning.
func ModelNameMatches(catalogName, requested string) bool {
	switch {
	case catalogName == requested:
		return true
	case strings.HasSuffix(catalogName, "*"):
		return strings.HasPrefix(requested, strings.TrimSuffix(catalogName, "*"))
	case strings.HasPrefix(catalogName, "*"):
		return strings.HasSuffix(requested, strings.TrimPrefix(catalogName, "*"))
	}
	return false
}

// EndpointForEntry is the gateway path that serves the MCP entry: the entry
// "tools" is the endpoint "/tools/mcp".
func EndpointForEntry(name string) string {
	return "/" + name + "/mcp"
}

// EntryForEndpoint names the MCP entry served at a gateway path. It reports false
// for a path that is not one entry's, such as "/mcp" or "/a/b/mcp".
func EntryForEndpoint(endpoint string) (string, bool) {
	name, found := strings.CutPrefix(endpoint, "/")
	if !found {
		return "", false
	}
	name, found = strings.CutSuffix(name, "/mcp")
	if !found || name == "" || strings.Contains(name, "/") {
		return "", false
	}
	return name, true
}

// ModelValue is the llm.model value the gateway stores for the model.
func ModelValue(model Model) map[string]any {
	return withName(model.Spec, model.Name)
}

// Models reads the catalog's models from llm.model resources, in name order.
// A resource without a name is not a model an Agent can ask for and is left out.
func Models(resources []Resource) []Model {
	models := make([]Model, 0, len(resources))
	for _, resource := range resources {
		name := resource.field(nameKey)
		if name == "" {
			continue
		}
		models = append(models, Model{
			Name: name, Spec: without(resource.Value, nameKey),
			Source: resource.Source, Revision: resource.Revision,
		})
	}
	slices.SortStableFunc(models, func(a, b Model) int { return cmp.Compare(a.Name, b.Name) })
	return models
}

// TargetValue is the mcp.target value the gateway stores for a target of the entry.
func TargetValue(entry string, target MCPTarget) map[string]any {
	value := withName(target.Spec, target.Name)
	value[endpointKey] = EndpointForEntry(entry)
	return value
}

// EntryTargets returns the mcp.target resources that belong to the MCP entry.
func EntryTargets(entry string, targets []Resource) []Resource {
	endpoint := EndpointForEntry(entry)
	var result []Resource
	for _, target := range targets {
		if target.field(endpointKey) == endpoint {
			result = append(result, target)
		}
	}
	return result
}

// TargetName is the name of a target within its entry.
func TargetName(target Resource) string {
	return target.field(nameKey)
}

// MCPServers groups mcp.target resources into the catalog's MCP entries, in name
// order with each entry's targets in name order, and attaches each entry's
// settings and policies. Targets at a path that is not one entry's are left out: no Agent can
// name them.
func MCPServers(targets, settings, policies []Resource) []MCPServer {
	entries := map[string]*MCPServer{}
	for _, target := range targets {
		name, ok := EntryForEndpoint(target.field(endpointKey))
		if !ok {
			continue
		}
		entry := entries[name]
		if entry == nil {
			entry = &MCPServer{Name: name}
			entries[name] = entry
		}
		entry.Servers = append(entry.Servers, MCPTarget{
			Name: TargetName(target), Spec: without(target.Value, nameKey, endpointKey),
			Source: target.Source, Revision: target.Revision,
		})
	}
	for _, resource := range settings {
		if entry := entries[settingsEntry(resource)]; entry != nil {
			entry.Settings = without(resource.Value, endpointKey)
		}
	}
	servers := make([]MCPServer, 0, len(entries))
	for _, name := range slices.Sorted(maps.Keys(entries)) {
		entry := entries[name]
		for policy, resource := range EntryPolicies(name, policies) {
			if entry.Policies == nil {
				entry.Policies = map[string]any{}
			}
			entry.Policies[policy] = resource.Value
		}
		slices.SortStableFunc(entry.Servers, func(a, b MCPTarget) int { return cmp.Compare(a.Name, b.Name) })
		servers = append(servers, *entry)
	}
	return servers
}

// SettingsValue is the mcp.settings value the gateway stores for the entry: the
// settings beside the entry's endpoint.
func SettingsValue(entry string, settings map[string]any) map[string]any {
	value := maps.Clone(settings)
	if value == nil {
		value = map[string]any{}
	}
	value[endpointKey] = EndpointForEntry(entry)
	return value
}

// SettingsID is the gateway's id of the entry's mcp.settings resource: the
// entry's endpoint.
func SettingsID(entry string) string {
	return EndpointForEntry(entry)
}

// settingsEntry names the MCP entry an mcp.settings resource belongs to, or "".
func settingsEntry(resource Resource) string {
	name, _ := EntryForEndpoint(resource.field(endpointKey))
	return name
}

// without copies a value, leaving out the keys that identify it.
func without(value any, keys ...string) map[string]any {
	object, _ := value.(map[string]any)
	spec := maps.Clone(object)
	for _, key := range keys {
		delete(spec, key)
	}
	return spec
}
