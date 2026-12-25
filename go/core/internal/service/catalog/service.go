// Package gatewaycatalog passes catalog commands through to the egress gateway,
// which owns the catalog of models and MCP servers. Nothing is stored in kagent.
package gatewaycatalog

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"

	catalog "github.com/kagent-dev/kagent/go/core/internal/gatewaycatalog"
	"github.com/kagent-dev/kagent/go/core/internal/service/serviceerrors"
	"github.com/kagent-dev/kagent/go/core/pkg/auth"
)

// Gateway is the gateway's configuration API.
type Gateway interface {
	List(ctx context.Context, kind string) ([]catalog.Resource, error)
	Create(ctx context.Context, kind string, value any) ([]catalog.Resource, error)
	Put(ctx context.Context, kind string, values []any) ([]catalog.Resource, error)
	PutID(ctx context.Context, kind, id, revision string, value any) ([]catalog.Resource, error)
	Delete(ctx context.Context, kind, id, revision string) error
}

var _ Gateway = (*catalog.Client)(nil)

type Service struct {
	gateway    Gateway
	authorizer auth.Authorizer
}

// NewService creates the catalog service. A nil gateway means the controller has
// no gateway catalog URL: every operation then fails with a failed precondition.
func NewService(gateway Gateway, authorizer auth.Authorizer) *Service {
	return &Service{gateway: gateway, authorizer: authorizer}
}

// ListEntries lists the entries of one kind, or of every kind when it is empty, with
// their secrets redacted.
func (s *Service) ListEntries(ctx context.Context, kind string) ([]catalog.Entry, error) {
	kinds := catalog.EntryKinds()
	if kind != "" {
		kinds = []string{kind}
	}
	var result []catalog.Entry
	for _, kind := range kinds {
		gateway, gatewayKind, err := s.authorizedEntry(ctx, auth.VerbList, kind, "")
		if err != nil {
			return nil, err
		}
		entries, err := listEntries(ctx, gateway, kind, gatewayKind)
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			result = append(result, catalog.RedactSecrets(entry))
		}
	}
	return result, nil
}

func listEntries(ctx context.Context, gateway Gateway, kind, gatewayKind string) ([]catalog.Entry, error) {
	if kind == catalog.MCPServerKind {
		return listMCPServers(ctx, gateway)
	}
	resources, err := gateway.List(ctx, gatewayKind)
	if err != nil {
		return nil, gatewayError("list catalog "+kind, err)
	}
	entries, err := catalog.Entries(kind, resources)
	if err != nil {
		return nil, serviceerrors.NewInvalidArgument(err.Error(), err)
	}
	return entries, nil
}

// ApplyEntry creates the entry or replaces the one with its name, and returns it as
// applied. A redacted secret keeps its stored value. The gateway names a new
// ModelAPIKey. Secrets are redacted in the result, except a key the gateway generated:
// this is the only time it can be read.
//
// When expected is set, the entry must still have that revision, or not exist when it
// is empty.
func (s *Service) ApplyEntry(ctx context.Context, entry catalog.Entry, expected *string) (*catalog.Entry, error) {
	gateway, gatewayKind, err := s.authorizedEntry(ctx, auth.VerbUpdate, entry.Kind, entry.Name)
	if err != nil {
		return nil, err
	}
	if entry.Kind != catalog.MCPServerKind {
		// Refuse an invalid entry before the gateway is asked about it.
		if _, _, err := catalog.EntryValue(entry); err != nil {
			return nil, serviceerrors.NewInvalidArgument(err.Error(), err)
		}
	}
	var replaced *catalog.Resource
	switch {
	case expected != nil:
		replaced, err = checkRevision(ctx, gateway, gatewayKind, entry, *expected)
	case gatewayKind == catalog.KindModel:
		// Only a model's id can differ from its name, so any other kind needs no lookup.
		replaced, err = findResource(ctx, gateway, gatewayKind, entry)
	}
	if err != nil {
		return nil, err
	}
	if catalog.HoldsRedacted(entry.Spec) {
		if entry, err = restoreSecrets(ctx, gateway, gatewayKind, entry, replaced); err != nil {
			return nil, err
		}
	}
	if entry.Kind == catalog.MCPServerKind {
		server, err := catalog.ParseMCPServer(entry)
		if err != nil {
			return nil, serviceerrors.NewInvalidArgument(err.Error(), err)
		}
		if err := applyMCPServer(ctx, gateway, server); err != nil {
			return nil, err
		}
		applied, err := server.Entry()
		if err != nil {
			return nil, serviceerrors.NewInternal("Failed to read the applied catalog entry", err)
		}
		applied = catalog.RedactSecrets(applied)
		return &applied, nil
	}
	id, value, err := catalog.EntryValue(entry)
	if err != nil {
		return nil, serviceerrors.NewInvalidArgument(err.Error(), err)
	}
	var stored []catalog.Resource
	switch {
	case replaced != nil:
		stored, err = gateway.PutID(ctx, gatewayKind, replaced.ID, writeRevision(replaced, expected), catalog.WithModelID(value, *replaced))
	case id != "":
		stored, err = gateway.PutID(ctx, gatewayKind, id, "", value)
	case expected != nil:
		stored, err = gateway.Create(ctx, gatewayKind, value)
		if catalog.StatusCode(err) == http.StatusConflict { // created since the check above
			return nil, serviceerrors.NewAlreadyExists(fmt.Sprintf("The catalog already has a %s named %q", entry.Kind, entry.Name), err)
		}
	default:
		stored, err = gateway.Put(ctx, gatewayKind, []any{value})
	}
	if refusal := (*catalog.Error)(nil); errors.As(err, &refusal) && refusal.StatusCode == http.StatusInternalServerError {
		// The gateway also answers 500 when the entry needs something it lacks, such as
		// an environment variable, so this is not reported as an unreachable gateway.
		return nil, serviceerrors.NewFailedPrecondition(fmt.Sprintf("Failed to apply catalog %s %q: %s", entry.Kind, entry.Name, refusal.Message), err)
	}
	if err != nil {
		return nil, gatewayError(fmt.Sprintf("apply catalog %s %q", entry.Kind, entry.Name), err)
	}
	entries, err := catalog.Entries(entry.Kind, stored)
	if err != nil || len(entries) != 1 {
		return nil, serviceerrors.NewInternal("Failed to read the applied catalog entry", errors.Join(err, fmt.Errorf("the gateway returned %d entries for one %s", len(entries), entry.Kind)))
	}
	applied := entries[0]
	if !generatesKey(entry) {
		applied = catalog.RedactSecrets(applied)
	}
	return &applied, nil
}

// checkRevision fails unless the entry has the expected revision, or does not exist when
// that is empty. It returns the gateway's resource behind the entry, whose revision the
// write must repeat; an MCPServer has several, so it returns none for one.
func checkRevision(ctx context.Context, gateway Gateway, gatewayKind string, entry catalog.Entry, expected string) (*catalog.Resource, error) {
	kind, name := entry.Kind, entry.Name
	var resource *catalog.Resource
	var revision string
	found := false
	if kind == catalog.MCPServerKind {
		servers, err := listMCPServers(ctx, gateway)
		if err != nil {
			return nil, err
		}
		for _, server := range servers {
			if server.Name == name {
				found, revision = true, server.Revision
			}
		}
	} else {
		var err error
		if resource, err = findResource(ctx, gateway, gatewayKind, entry); err != nil {
			return nil, err
		}
		if resource != nil {
			found, revision = true, resource.Revision
		}
	}
	switch {
	case expected == "" && found:
		return nil, serviceerrors.NewAlreadyExists(fmt.Sprintf("The catalog already has a %s named %q", kind, name), nil)
	case expected != "" && !found:
		return nil, serviceerrors.NewAborted(fmt.Sprintf("The catalog's %s %q was deleted since it was read", kind, name), nil)
	case expected != revision:
		return nil, serviceerrors.NewAborted(fmt.Sprintf("The catalog's %s %q changed since it was read", kind, name), nil)
	}
	return resource, nil
}

// findResource returns the gateway's resource behind an entry of any kind but MCPServer,
// or nil when the catalog has none.
func findResource(ctx context.Context, gateway Gateway, gatewayKind string, entry catalog.Entry) (*catalog.Resource, error) {
	resources, err := gateway.List(ctx, gatewayKind)
	if err != nil {
		return nil, gatewayError(fmt.Sprintf("read catalog %s %q", entry.Kind, entry.Name), err)
	}
	resource, err := catalog.FindResource(entry, resources)
	if err != nil {
		return nil, serviceerrors.NewFailedPrecondition(fmt.Sprintf("Failed to find catalog %s %q: %s", entry.Kind, entry.Name, err), err)
	}
	return resource, nil
}

// writeRevision is the revision a write of the resource depends on: none unless the
// caller expects one, so that otherwise the last write wins.
func writeRevision(resource *catalog.Resource, expected *string) string {
	if expected == nil {
		return ""
	}
	return resource.Revision
}

// restoreSecrets fills the entry's redacted secrets from the entry it replaces, which is
// the one behind replaced when that is known.
func restoreSecrets(ctx context.Context, gateway Gateway, gatewayKind string, entry catalog.Entry, replaced *catalog.Resource) (catalog.Entry, error) {
	var entries []catalog.Entry
	var err error
	if replaced != nil {
		entries, err = catalog.Entries(entry.Kind, []catalog.Resource{*replaced})
	} else {
		entries, err = listEntries(ctx, gateway, entry.Kind, gatewayKind)
	}
	if err != nil {
		return entry, err
	}
	var stored catalog.Entry
	if at := slices.IndexFunc(entries, func(candidate catalog.Entry) bool { return candidate.Name == entry.Name }); at >= 0 {
		stored = entries[at]
	}
	restored, err := catalog.RestoreSecrets(entry, stored)
	if err != nil {
		return entry, serviceerrors.NewInvalidArgument(err.Error(), err)
	}
	return restored, nil
}

// generatesKey reports whether the gateway makes the key of the entry: a ModelAPIKey
// that gives neither a key nor a hash of one.
func generatesKey(entry catalog.Entry) bool {
	spec, _ := entry.Spec.(map[string]any)
	return entry.Kind == "ModelAPIKey" && spec["key"] == nil && spec["keyHash"] == nil
}

// DeleteEntry deletes the entry. When expected is set, the entry must still have that
// revision.
func (s *Service) DeleteEntry(ctx context.Context, kind, name string, expected *string) error {
	gateway, gatewayKind, err := s.authorizedEntry(ctx, auth.VerbDelete, kind, name)
	if err != nil {
		return err
	}
	entry := catalog.Entry{Kind: kind, Name: name}
	var target *catalog.Resource
	switch {
	case expected != nil:
		target, err = checkRevision(ctx, gateway, gatewayKind, entry, *expected)
	case kind != catalog.MCPServerKind:
		target, err = findResource(ctx, gateway, gatewayKind, entry)
	}
	if err != nil {
		return err
	}
	if kind == catalog.MCPServerKind {
		return deleteMCPServer(ctx, gateway, name)
	}
	if target == nil {
		return serviceerrors.NewNotFound(fmt.Sprintf("Catalog %s %q not found", kind, name), nil)
	}
	return gatewayError(fmt.Sprintf("delete catalog %s %q", kind, name), gateway.Delete(ctx, gatewayKind, target.ID, writeRevision(target, expected)))
}

// authorizedEntry returns the gateway, and its kind for the entry's, for a caller that
// may act on the entry. The authorizer sees the entry's kind as the resource type; the
// catalog is not namespaced.
func (s *Service) authorizedEntry(ctx context.Context, verb auth.Verb, kind, name string) (Gateway, string, error) {
	gatewayKind, err := catalog.GatewayKind(kind)
	if err != nil {
		return nil, "", serviceerrors.NewInvalidArgument(err.Error(), err)
	}
	gateway, err := s.authorized(ctx, verb, auth.Resource{Type: kind, Name: name})
	return gateway, gatewayKind, err
}

func listMCPServers(ctx context.Context, gateway Gateway) ([]catalog.Entry, error) {
	targets, err := gateway.List(ctx, catalog.KindMCPTarget)
	if err != nil {
		return nil, gatewayError("list catalog MCPServer", err)
	}
	settings, err := gateway.List(ctx, catalog.KindMCPSettings)
	if err != nil {
		return nil, gatewayError("list catalog MCPServer settings", err)
	}
	policies, err := gateway.List(ctx, catalog.KindMCPPolicy)
	if err != nil {
		return nil, gatewayError("list catalog MCPServer policies", err)
	}
	servers := catalog.MCPServers(targets, settings, policies)
	entries := make([]catalog.Entry, 0, len(servers))
	for _, server := range servers {
		entry, err := server.Entry()
		if err != nil {
			return nil, serviceerrors.NewInternal("Failed to read the catalog", err)
		}
		entries = append(entries, entry)
	}
	return entries, nil
}

// applyMCPServer creates the entry or replaces it: its listed servers are written,
// then the entry's servers that are no longer listed are deleted, and its settings
// are written or, when none are given, deleted. Servers are written before any is
// deleted, because the gateway drops an entry with its last server. The entry's
// policies are written first and those no longer listed are deleted last, so no
// server is served before the rules that limit it. The gateway
// has no transaction across these calls: a failure can leave the entry part-way,
// and applying the same entry again completes it.
func applyMCPServer(ctx context.Context, gateway Gateway, server catalog.MCPServer) error {
	action := fmt.Sprintf("apply catalog MCPServer %q", server.Name)
	// Read the entry before writing it, so only servers that were there are removed.
	existing, err := gateway.List(ctx, catalog.KindMCPTarget)
	if err != nil {
		return gatewayError(action, err)
	}
	existingPolicies, err := gateway.List(ctx, catalog.KindMCPPolicy)
	if err != nil {
		return gatewayError(action, err)
	}
	for _, name := range slices.Sorted(maps.Keys(server.Policies)) {
		if _, err := gateway.PutID(ctx, catalog.KindMCPPolicy, catalog.PolicyID(server.Name, name), "", server.Policies[name]); err != nil {
			return gatewayError(action, err)
		}
	}
	values := make([]any, 0, len(server.Servers))
	listed := make(map[string]bool, len(server.Servers))
	for _, target := range server.Servers {
		values = append(values, catalog.TargetValue(server.Name, target))
		listed[target.Name] = true
	}
	if _, err := gateway.Put(ctx, catalog.KindMCPTarget, values); err != nil {
		return gatewayError(action, err)
	}
	for _, target := range catalog.EntryTargets(server.Name, existing) {
		if listed[catalog.ResourceName(target)] {
			continue
		}
		if err := gateway.Delete(ctx, catalog.KindMCPTarget, target.ID, ""); err != nil {
			return gatewayError(action, err)
		}
	}
	if server.Settings == nil {
		_, err = deleteSettings(ctx, gateway, server.Name)
	} else {
		_, err = gateway.Put(ctx, catalog.KindMCPSettings, []any{catalog.SettingsValue(server.Name, server.Settings)})
	}
	if err != nil {
		return gatewayError(action, err)
	}
	for name, policy := range catalog.EntryPolicies(server.Name, existingPolicies) {
		if _, listed := server.Policies[name]; listed {
			continue
		}
		if err := gateway.Delete(ctx, catalog.KindMCPPolicy, policy.ID, ""); err != nil {
			return gatewayError(action, err)
		}
	}
	return nil
}

// deleteMCPServer deletes every server of the entry, then its settings and policies.
func deleteMCPServer(ctx context.Context, gateway Gateway, name string) error {
	action := fmt.Sprintf("delete catalog MCPServer %q", name)
	existing, err := gateway.List(ctx, catalog.KindMCPTarget)
	if err != nil {
		return gatewayError(action, err)
	}
	targets := catalog.EntryTargets(name, existing)
	for _, target := range targets {
		if err := gateway.Delete(ctx, catalog.KindMCPTarget, target.ID, ""); err != nil {
			return gatewayError(action, err)
		}
	}
	// Settings can outlive their servers, so they are removed even with no server left.
	hadSettings, err := deleteSettings(ctx, gateway, name)
	if err != nil {
		return gatewayError(action, err)
	}
	resources, err := gateway.List(ctx, catalog.KindMCPPolicy)
	if err != nil {
		return gatewayError(action, err)
	}
	policies := catalog.EntryPolicies(name, resources)
	for _, policy := range policies {
		if err := gateway.Delete(ctx, catalog.KindMCPPolicy, policy.ID, ""); err != nil {
			return gatewayError(action, err)
		}
	}
	if len(targets) == 0 && !hadSettings && len(policies) == 0 {
		return serviceerrors.NewNotFound(fmt.Sprintf("Catalog MCPServer %q not found", name), nil)
	}
	return nil
}

// deleteSettings deletes the entry's settings and reports whether it had any.
func deleteSettings(ctx context.Context, gateway Gateway, entry string) (bool, error) {
	err := gateway.Delete(ctx, catalog.KindMCPSettings, catalog.SettingsID(entry), "")
	if catalog.StatusCode(err) == http.StatusNotFound {
		return false, nil
	}
	return err == nil, err
}

// authorized returns the gateway for a caller that may act on the resource.
func (s *Service) authorized(ctx context.Context, verb auth.Verb, resource auth.Resource) (Gateway, error) {
	session, ok := auth.AuthSessionFrom(ctx)
	if !ok {
		return nil, serviceerrors.NewUnauthenticated("Failed to get authenticated principal", fmt.Errorf("no session found"))
	}
	if s == nil || s.authorizer == nil {
		return nil, serviceerrors.NewInternal("Authorization is not configured", nil)
	}
	if err := s.authorizer.Check(ctx, session.Principal(), verb, resource); err != nil {
		return nil, serviceerrors.NewPermissionDenied("Not authorized", err)
	}
	if s.gateway == nil {
		return nil, serviceerrors.NewFailedPrecondition("The gateway catalog is not configured: set gatewayCatalog.url in the controller configuration", nil)
	}
	return s.gateway, nil
}

// gatewayError maps a failed gateway call to a service error. A refusal keeps the
// gateway's own text, which names what is wrong with the entry.
func gatewayError(action string, err error) error {
	if err == nil {
		return nil
	}
	message := "Failed to " + action
	var refusal *catalog.Error
	if !errors.As(err, &refusal) {
		return serviceerrors.NewUnavailable(message+": the gateway could not be reached", err)
	}
	message += ": " + refusal.Message
	switch refusal.StatusCode {
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		return serviceerrors.NewInvalidArgument(message, err)
	case http.StatusNotFound:
		return serviceerrors.NewNotFound(message, err)
	case http.StatusPreconditionFailed:
		return serviceerrors.NewAborted(message, err)
	case http.StatusConflict:
		return serviceerrors.NewFailedPrecondition(message, err)
	}
	return serviceerrors.NewUnavailable(message, err)
}
