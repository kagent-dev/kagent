// Package gatewaycatalog passes catalog commands through to the egress gateway,
// which owns the catalog of models and MCP servers. Nothing is stored in kagent.
package gatewaycatalog

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	catalog "github.com/kagent-dev/kagent/go/core/internal/gatewaycatalog"
	"github.com/kagent-dev/kagent/go/core/internal/service/serviceerrors"
	"github.com/kagent-dev/kagent/go/core/pkg/auth"
)

// Resource types of the catalog in authorization decisions. The catalog is not
// namespaced.
const (
	modelResource     = "Model"
	mcpServerResource = "MCPServer"
)

// Gateway is the gateway's configuration API.
type Gateway interface {
	List(ctx context.Context, kind string) ([]catalog.Resource, error)
	Put(ctx context.Context, kind string, values []map[string]any) error
	Delete(ctx context.Context, kind, id string) error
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

func (s *Service) ListModels(ctx context.Context) ([]catalog.Model, error) {
	gateway, err := s.authorized(ctx, auth.VerbList, auth.Resource{Type: modelResource})
	if err != nil {
		return nil, err
	}
	resources, err := gateway.List(ctx, catalog.KindModel)
	if err != nil {
		return nil, gatewayError("list catalog models", err)
	}
	return catalog.Models(resources), nil
}

// ApplyModel creates the model or replaces the one with the same name.
func (s *Service) ApplyModel(ctx context.Context, model catalog.Model) error {
	gateway, err := s.authorized(ctx, auth.VerbUpdate, auth.Resource{Type: modelResource, Name: model.Name})
	if err != nil {
		return err
	}
	if err := gateway.Put(ctx, catalog.KindModel, []map[string]any{catalog.ModelValue(model)}); err != nil {
		return gatewayError(fmt.Sprintf("apply catalog model %q", model.Name), err)
	}
	return nil
}

func (s *Service) DeleteModel(ctx context.Context, name string) error {
	gateway, err := s.authorized(ctx, auth.VerbDelete, auth.Resource{Type: modelResource, Name: name})
	if err != nil {
		return err
	}
	// The gateway's id of a model is its name.
	if err := gateway.Delete(ctx, catalog.KindModel, name); err != nil {
		return gatewayError(fmt.Sprintf("delete catalog model %q", name), err)
	}
	return nil
}

func (s *Service) ListMCPServers(ctx context.Context) ([]catalog.MCPServer, error) {
	gateway, err := s.authorized(ctx, auth.VerbList, auth.Resource{Type: mcpServerResource})
	if err != nil {
		return nil, err
	}
	targets, err := gateway.List(ctx, catalog.KindMCPTarget)
	if err != nil {
		return nil, gatewayError("list catalog MCP servers", err)
	}
	settings, err := gateway.List(ctx, catalog.KindMCPSettings)
	if err != nil {
		return nil, gatewayError("list catalog MCP server settings", err)
	}
	return catalog.MCPServers(targets, settings), nil
}

// ApplyMCPServer creates the entry or replaces it: its listed servers are written,
// then the entry's servers that are no longer listed are deleted, and its settings
// are written or, when none are given, deleted. Servers are written before any is
// deleted, because the gateway drops an entry with its last server. The gateway
// has no transaction across these calls: a failure can leave the entry part-way,
// and applying the same entry again completes it.
func (s *Service) ApplyMCPServer(ctx context.Context, server catalog.MCPServer) error {
	gateway, err := s.authorized(ctx, auth.VerbUpdate, auth.Resource{Type: mcpServerResource, Name: server.Name})
	if err != nil {
		return err
	}
	action := fmt.Sprintf("apply catalog MCP server %q", server.Name)
	// Read the entry before writing it, so only servers that were there are removed.
	existing, err := gateway.List(ctx, catalog.KindMCPTarget)
	if err != nil {
		return gatewayError(action, err)
	}
	values := make([]map[string]any, 0, len(server.Servers))
	listed := make(map[string]bool, len(server.Servers))
	for _, target := range server.Servers {
		values = append(values, catalog.TargetValue(server.Name, target))
		listed[target.Name] = true
	}
	if err := gateway.Put(ctx, catalog.KindMCPTarget, values); err != nil {
		return gatewayError(action, err)
	}
	for _, target := range catalog.EntryTargets(server.Name, existing) {
		if listed[catalog.TargetName(target)] {
			continue
		}
		if err := gateway.Delete(ctx, catalog.KindMCPTarget, target.ID); err != nil {
			return gatewayError(action, err)
		}
	}
	if server.Settings == nil {
		_, err := deleteSettings(ctx, gateway, server.Name)
		return gatewayError(action, err)
	}
	return gatewayError(action, gateway.Put(ctx, catalog.KindMCPSettings, []map[string]any{catalog.SettingsValue(server.Name, server.Settings)}))
}

// DeleteMCPServer deletes every server of the entry, and its settings.
func (s *Service) DeleteMCPServer(ctx context.Context, name string) error {
	gateway, err := s.authorized(ctx, auth.VerbDelete, auth.Resource{Type: mcpServerResource, Name: name})
	if err != nil {
		return err
	}
	action := fmt.Sprintf("delete catalog MCP server %q", name)
	existing, err := gateway.List(ctx, catalog.KindMCPTarget)
	if err != nil {
		return gatewayError(action, err)
	}
	targets := catalog.EntryTargets(name, existing)
	for _, target := range targets {
		if err := gateway.Delete(ctx, catalog.KindMCPTarget, target.ID); err != nil {
			return gatewayError(action, err)
		}
	}
	// Settings can outlive their servers, so they are removed even with no server left.
	hadSettings, err := deleteSettings(ctx, gateway, name)
	if err != nil {
		return gatewayError(action, err)
	}
	if len(targets) == 0 && !hadSettings {
		return serviceerrors.NewNotFound(fmt.Sprintf("Catalog MCP server %q not found", name), nil)
	}
	return nil
}

// deleteSettings deletes the entry's settings and reports whether it had any.
func deleteSettings(ctx context.Context, gateway Gateway, entry string) (bool, error) {
	err := gateway.Delete(ctx, catalog.KindMCPSettings, catalog.SettingsID(entry))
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
	case http.StatusConflict:
		return serviceerrors.NewFailedPrecondition(message, err)
	}
	return serviceerrors.NewUnavailable(message, err)
}
