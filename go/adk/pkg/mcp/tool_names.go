package mcp

import (
	"crypto/sha256"
	"fmt"
	"regexp"
	"strings"

	adkagent "google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/model"
	"google.golang.org/adk/v2/tool"
	"google.golang.org/adk/v2/tool/toolutils"
	"google.golang.org/genai"
)

const (
	maxToolNameLength = 64
	toolNameSeparator = "__"
	defaultPrefix     = "mcp"
)

var (
	nonIdentifierRun        = regexp.MustCompile(`[^a-zA-Z0-9]+`)
	invalidFunctionNameChar = regexp.MustCompile(`[^a-zA-Z0-9_-]`)
)

// serverBasePrefix builds a readable, identifier-safe prefix from the server's
// Kubernetes namespace and configured name, falling back to displayName when unnamed.
func serverBasePrefix(params mcpServerParams) string {
	var parts []string
	if ns := sanitizePrefixSegment(params.Namespace); ns != "" {
		parts = append(parts, ns)
	}
	if name := sanitizePrefixSegment(params.Name); name != "" {
		parts = append(parts, name)
	}
	if len(parts) == 0 {
		if fallback := sanitizePrefixSegment(params.displayName()); fallback != "" {
			parts = append(parts, fallback)
		}
	}
	prefix := strings.Join(parts, "_")
	if prefix == "" {
		return defaultPrefix
	}
	if prefix[0] >= '0' && prefix[0] <= '9' {
		return defaultPrefix + "_" + prefix
	}
	return prefix
}

func sanitizePrefixSegment(raw string) string {
	return strings.Trim(nonIdentifierRun.ReplaceAllString(raw, "_"), "_")
}

// assignServerPrefixes gives each toolset a distinct readable prefix. Servers
// with a unique base prefix keep it unchanged; only colliding base prefixes
// receive a numeric suffix.
func assignServerPrefixes(members []*mcpAppToolset) {
	counts := make(map[string]int, len(members))
	for _, member := range members {
		counts[member.basePrefix]++
	}
	taken := make(map[string]bool, len(members))
	for _, member := range members {
		if counts[member.basePrefix] == 1 {
			taken[member.basePrefix] = true
		}
	}
	nextIndex := make(map[string]int)
	for i, member := range members {
		member.index = i
		if counts[member.basePrefix] == 1 {
			member.prefix = member.basePrefix
			continue
		}
		n := nextIndex[member.basePrefix] + 1
		candidate := fmt.Sprintf("%s_%d", member.basePrefix, n)
		for taken[candidate] {
			n++
			candidate = fmt.Sprintf("%s_%d", member.basePrefix, n)
		}
		nextIndex[member.basePrefix] = n
		taken[candidate] = true
		member.prefix = candidate
	}
}

func buildAliasedName(prefix, origName string, serverIndex int, used map[string]bool) string {
	sanitizedTool := invalidFunctionNameChar.ReplaceAllString(origName, "_")
	candidate := prefix + toolNameSeparator + sanitizedTool
	if len(candidate) <= maxToolNameLength && !used[candidate] {
		return candidate
	}
	sum := sha256.Sum256([]byte(fmt.Sprintf("%d\x00%s\x00%s", serverIndex, prefix, origName)))
	for n := 1; ; n++ {
		suffix := fmt.Sprintf("_%x", sum[:4])
		if n > 1 {
			suffix = fmt.Sprintf("_%x_%d", sum[:4], n)
		}
		avail := maxToolNameLength - len(toolNameSeparator) - len(suffix)
		toolBudget := min(len(sanitizedTool), max(avail-len(prefix), avail/2))
		prefixBudget := min(len(prefix), avail-toolBudget)
		candidate = prefix[:prefixBudget] + toolNameSeparator + sanitizedTool[:toolBudget] + suffix
		if !used[candidate] {
			return candidate
		}
	}
}

// mcpToolsetGroup coordinates collision detection across an agent's MCP
// toolsets so only tool names exposed by more than one server are prefixed.
type mcpToolsetGroup struct {
	members []*mcpAppToolset
}

func bindToolsetGroup(members []*mcpAppToolset) {
	assignServerPrefixes(members)
	group := &mcpToolsetGroup{members: members}
	for _, member := range members {
		member.group = group
	}
}

// toolsFor returns target's tools after resolving name collisions across the
// group. With a discoveryScope, sibling results are cached for the remaining
// toolsets in the same ADK model step.
func (g *mcpToolsetGroup) toolsFor(ctx adkagent.ReadonlyContext, target *mcpAppToolset, scope *discoveryScope) ([]tool.Tool, error) {
	if scope != nil {
		if cached, ok := scope.takePass(g, target); ok {
			return cached, nil
		}
	}
	discovered := make(map[*mcpAppToolset][]tool.Tool, len(g.members))
	for _, member := range g.members {
		if scope != nil && scope.isOmitted(member) {
			continue
		}
		tools, ok, err := member.discoverRaw(ctx, scope)
		if err != nil {
			if member == target || ctx.Err() != nil {
				return nil, err
			}
			continue
		}
		if ok {
			discovered[member] = tools
		}
	}
	exposed, err := g.resolveAliases(discovered)
	if err != nil {
		return nil, err
	}
	for member, tools := range exposed {
		if (scope != nil || member == target) && (scope == nil || !scope.isOmitted(member)) {
			member.discovery.publish(discovered[member], tools)
		}
	}
	if scope != nil {
		scope.storePass(g, target, exposed)
		if scope.isOmitted(target) {
			return nil, nil
		}
	}
	return exposed[target], nil
}

// resolveAliases computes the exposed tools for each discovered member in the
// group, prefixing only tool names exposed by more than one server.
func (g *mcpToolsetGroup) resolveAliases(discovered map[*mcpAppToolset][]tool.Tool) (map[*mcpAppToolset][]tool.Tool, error) {
	counts := make(map[string]int)
	for _, member := range g.members {
		for _, t := range discovered[member] {
			counts[t.Name()]++
		}
	}

	used := make(map[string]bool, len(counts))
	for name, count := range counts {
		if count <= 1 {
			used[name] = true
		}
	}

	results := make(map[*mcpAppToolset][]tool.Tool, len(discovered))
	for _, member := range g.members {
		raw, ok := discovered[member]
		if !ok {
			continue
		}
		exposed := make([]tool.Tool, len(raw))
		for i, t := range raw {
			if counts[t.Name()] <= 1 {
				exposed[i] = t
				continue
			}
			fn, ok := t.(functionTool)
			if !ok {
				return nil, fmt.Errorf("MCP tool %q does not implement the ADK function tool interface", t.Name())
			}
			alias := buildAliasedName(member.prefix, t.Name(), member.index, used)
			used[alias] = true
			exposed[i] = aliasedTool{functionTool: fn, name: alias}
		}
		results[member] = exposed
	}
	return results, nil
}

// aliasedTool changes registration in ADK while delegating approval and
// execution to the existing tool, which uses the original MCP wire name.
type aliasedTool struct {
	functionTool
	name string
}

var _ functionTool = aliasedTool{}

func (a aliasedTool) Name() string { return a.name }

func (a aliasedTool) Declaration() *genai.FunctionDeclaration {
	original := a.functionTool.Declaration()
	if original == nil {
		return nil
	}
	decl := *original
	decl.Name = a.name
	return &decl
}

func (a aliasedTool) ProcessRequest(_ adkagent.Context, req *model.LLMRequest) error {
	return toolutils.PackTool(req, a)
}
