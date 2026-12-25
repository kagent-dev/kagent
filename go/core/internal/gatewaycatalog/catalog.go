package gatewaycatalog

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
)

// Keys of a resource value that identify it. An entry's spec is the value
// without them.
const (
	nameKey     = "name"
	idKey       = "id"
	endpointKey = "endpoint"
)

// MCPTarget is one upstream MCP server behind a catalog entry. Spec is the
// gateway's mcp.target value without its name and endpoint.
type MCPTarget struct {
	Name     string         `json:"name"`
	Spec     map[string]any `json:"spec"`
	Source   string         `json:"source,omitempty"`
	Revision string         `json:"revision,omitempty"`
}

// MCPServer is one MCP entry of the catalog: the targets the gateway serves
// together at the entry's endpoint, and the settings and policies of that endpoint.
// Its JSON is the spec of the entry.
type MCPServer struct {
	Name    string      `json:"-"`
	Servers []MCPTarget `json:"servers"`
	// Settings are nil when the entry has none; empty settings are still settings.
	Settings map[string]any `json:"settings,omitzero"`
	// Policies are the gateway's mcp.policy values by policy name.
	Policies map[string]any `json:"policies,omitzero"`
	// Revision is one for all of the entry's gateway resources. MCPServers sets it.
	Revision string `json:"-"`
}

// MCPServerKind is the one kind of Entry that is several gateway resources. Read and
// write it as an MCPServer.
const MCPServerKind = "MCPServer"

// Entry is one entry of the catalog.
type Entry struct {
	Kind string
	Name string
	// Spec is the gateway's own configuration without the entry's name.
	Spec any
	// Source is empty for an MCPServer: each of its servers has its own.
	Source string
	// Revision changes whenever the entry does. It is empty for one from the
	// gateway's file, and for an MCPServer that was not read from the gateway.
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

// entryKinds are in listing order. They leave out the gateway kinds that configure the gateway's listeners, routes and own API: every sandbox's egress
// runs through them. llm.settings holds nothing but that listener configuration.
var entryKinds = []entryKind{
	{kind: "Model", gateway: KindModel, named: true},
	{kind: "VirtualModel", gateway: KindVirtualModel, named: true},
	{kind: MCPServerKind},
	{kind: "ModelProvider", gateway: KindProvider, named: true},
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

// GatewayKind is the gateway's kind for a kind of Entry, or "" for an MCPServer.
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

// Entries reads entries of one kind from the gateway's resources, in name order. The policies of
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
			entry.Name, entry.Spec = ResourceName(resource), without(resource.Value, nameKey)
		}
		if entry.Name == "" {
			continue // nothing can refer to it
		}
		entries = append(entries, entry)
	}
	slices.SortStableFunc(entries, func(a, b Entry) int { return cmp.Compare(a.Name, b.Name) })
	return entries, nil
}

// FindResource returns the resource behind the entry, or none when there is none. The
// gateway's id of a model can differ from its name, and two models can share a name: the
// entry's spec then says which one it is with its id, and without one FindResource fails.
func FindResource(entry Entry, resources []Resource) (*Resource, error) {
	kind, err := lookupEntryKind(entry.Kind)
	if err != nil {
		return nil, err
	}
	var found []Resource
	for _, resource := range resources {
		if kind.named && ResourceName(resource) == entry.Name || !kind.named && resource.ID == entry.Name {
			found = append(found, resource)
		}
	}
	if len(found) > 1 {
		spec, _ := entry.Spec.(map[string]any)
		at := slices.IndexFunc(found, func(resource Resource) bool { return resource.ID == spec[idKey] })
		if at < 0 {
			return nil, fmt.Errorf("the catalog has %d entries of kind %s named %q", len(found), entry.Kind, entry.Name)
		}
		found = found[at:]
	}
	if len(found) == 0 {
		return nil, nil
	}
	return &found[0], nil
}

// WithModelID returns the model's value with the id the gateway stored it under, unless
// the value sets one. Without it the gateway would give the model its name as a new id.
func WithModelID(value any, stored Resource) any {
	fields, ok := value.(map[string]any)
	if _, set := fields[idKey]; !ok || set || stored.Kind != KindModel || stored.ID == ResourceName(stored) {
		return value
	}
	fields = maps.Clone(fields)
	fields[idKey] = stored.ID
	return fields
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

// ResourceName is the name a resource's value holds, such as a model's, or a
// target's within its entry.
func ResourceName(resource Resource) string {
	return resource.field(nameKey)
}

// ParseMCPServer reads an MCPServer entry. An unknown field is an error, so a
// misspelled key is not silently dropped. The source and revision of a server are
// the gateway's to set and are ignored, so a listed entry can be applied again.
func ParseMCPServer(entry Entry) (MCPServer, error) {
	data, err := json.Marshal(entry.Spec)
	if err != nil {
		return MCPServer{}, fmt.Errorf("invalid MCPServer spec: %w", err)
	}
	server := MCPServer{Name: entry.Name}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&server); err != nil {
		return MCPServer{}, fmt.Errorf("invalid MCPServer spec: %w", err)
	}
	if len(server.Servers) == 0 {
		return MCPServer{}, errors.New("an MCPServer needs at least one server")
	}
	seen := make(map[string]bool, len(server.Servers))
	for i := range server.Servers {
		target := &server.Servers[i]
		target.Source, target.Revision = "", ""
		_, setsName := target.Spec[nameKey]
		_, setsEndpoint := target.Spec[endpointKey]
		switch {
		case len(target.Name) > maxServerName || !serverName.MatchString(target.Name):
			return MCPServer{}, fmt.Errorf("invalid server name %q: use at most %d letters, digits, '-', '_' and '.'", target.Name, maxServerName)
		case seen[target.Name]:
			return MCPServer{}, fmt.Errorf("two servers are named %q", target.Name)
		case target.Spec == nil:
			return MCPServer{}, fmt.Errorf("server %q has no spec", target.Name)
		case setsName || setsEndpoint:
			return MCPServer{}, fmt.Errorf("the spec of server %q must not set name or endpoint; the entry supplies both", target.Name)
		}
		seen[target.Name] = true
	}
	return server, nil
}

const maxServerName = 63

// serverName keeps ":" out of a server's name: the gateway's id of a target is its
// endpoint and name joined by one.
var serverName = regexp.MustCompile(`^[A-Za-z0-9]([-A-Za-z0-9_.]*[A-Za-z0-9])?$`)

// Entry is the server as an entry, the reverse of ParseMCPServer.
func (s MCPServer) Entry() (Entry, error) {
	data, err := json.Marshal(s)
	if err != nil {
		return Entry{}, fmt.Errorf("encode MCPServer %q: %w", s.Name, err)
	}
	var spec map[string]any
	if err := json.Unmarshal(data, &spec); err != nil {
		return Entry{}, fmt.Errorf("encode MCPServer %q: %w", s.Name, err)
	}
	return Entry{Kind: MCPServerKind, Name: s.Name, Spec: spec, Revision: s.Revision}, nil
}

// MCPServers groups mcp.target resources into the catalog's MCP entries, in name
// order with each entry's targets in name order, and attaches each entry's
// settings and policies. Targets at a path that is not one entry's are left out: no Agent can
// name them.
func MCPServers(targets, settings, policies []Resource) []MCPServer {
	entries := map[string]*MCPServer{}
	parts := map[string][]Resource{} // each entry's gateway resources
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
		parts[name] = append(parts[name], target)
		entry.Servers = append(entry.Servers, MCPTarget{
			Name: ResourceName(target), Spec: without(target.Value, nameKey, endpointKey),
			Source: target.Source, Revision: target.Revision,
		})
	}
	for _, resource := range settings {
		if entry := entries[settingsEntry(resource)]; entry != nil {
			entry.Settings = without(resource.Value, endpointKey)
			parts[entry.Name] = append(parts[entry.Name], resource)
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
			parts[name] = append(parts[name], resource)
		}
		slices.SortStableFunc(entry.Servers, func(a, b MCPTarget) int { return cmp.Compare(a.Name, b.Name) })
		entry.Revision = combinedRevision(parts[name])
		servers = append(servers, *entry)
	}
	return servers
}

// combinedRevision is one revision for several resources: it changes when any of them
// does, or when one is added or removed. It is built from their revisions and not
// their values, which can hold secrets.
func combinedRevision(resources []Resource) string {
	lines := make([]string, 0, len(resources))
	for _, resource := range resources {
		lines = append(lines, fmt.Sprintf("%q %q %q %q", resource.Kind, resource.ID, resource.Source, resource.Revision))
	}
	slices.Sort(lines)
	sum := sha256.Sum256([]byte(strings.Join(lines, "\n")))
	return hex.EncodeToString(sum[:8])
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
