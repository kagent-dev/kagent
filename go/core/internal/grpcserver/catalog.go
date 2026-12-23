package grpcserver

import (
	"context"

	"google.golang.org/protobuf/types/known/structpb"

	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
	"github.com/kagent-dev/kagent/go/core/internal/gatewaycatalog"
	catalogservice "github.com/kagent-dev/kagent/go/core/internal/service/catalog"
	"github.com/kagent-dev/kagent/go/core/internal/service/serviceerrors"
)

type catalogServer struct {
	apiv1.UnimplementedCatalogServiceServer
	service *catalogservice.Service
}

func (s *catalogServer) ListModels(ctx context.Context, _ *apiv1.ListModelsRequest) (*apiv1.ListModelsResponse, error) {
	models, err := s.service.ListModels(ctx)
	if err != nil {
		return nil, err
	}
	response := &apiv1.ListModelsResponse{Models: make([]*apiv1.Model, 0, len(models))}
	for _, model := range models {
		spec, err := gatewaySpec(model.Spec)
		if err != nil {
			return nil, err
		}
		response.Models = append(response.Models, &apiv1.Model{Name: model.Name, Spec: spec, Source: model.Source, Revision: model.Revision})
	}
	return response, nil
}

func (s *catalogServer) ApplyModel(ctx context.Context, request *apiv1.ApplyModelRequest) (*apiv1.ApplyModelResponse, error) {
	model := request.GetModel()
	if err := s.service.ApplyModel(ctx, gatewaycatalog.Model{Name: model.GetName(), Spec: model.GetSpec().AsMap()}); err != nil {
		return nil, err
	}
	return &apiv1.ApplyModelResponse{Model: &apiv1.Model{Name: model.GetName(), Spec: model.GetSpec()}}, nil
}

func (s *catalogServer) DeleteModel(ctx context.Context, request *apiv1.DeleteModelRequest) (*apiv1.DeleteModelResponse, error) {
	if err := s.service.DeleteModel(ctx, request.GetName()); err != nil {
		return nil, err
	}
	return &apiv1.DeleteModelResponse{}, nil
}

func (s *catalogServer) ListMCPServers(ctx context.Context, _ *apiv1.ListMCPServersRequest) (*apiv1.ListMCPServersResponse, error) {
	servers, err := s.service.ListMCPServers(ctx)
	if err != nil {
		return nil, err
	}
	response := &apiv1.ListMCPServersResponse{McpServers: make([]*apiv1.MCPServer, 0, len(servers))}
	for _, server := range servers {
		entry := &apiv1.MCPServer{Name: server.Name, Servers: make([]*apiv1.MCPServerTarget, 0, len(server.Servers))}
		for _, target := range server.Servers {
			spec, err := gatewaySpec(target.Spec)
			if err != nil {
				return nil, err
			}
			entry.Servers = append(entry.Servers, &apiv1.MCPServerTarget{Name: target.Name, Spec: spec, Source: target.Source, Revision: target.Revision})
		}
		if server.Settings != nil {
			if entry.Settings, err = gatewaySpec(server.Settings); err != nil {
				return nil, err
			}
		}
		if server.Policies != nil {
			if entry.Policies, err = gatewaySpec(server.Policies); err != nil {
				return nil, err
			}
		}
		response.McpServers = append(response.McpServers, entry)
	}
	return response, nil
}

func (s *catalogServer) ApplyMCPServer(ctx context.Context, request *apiv1.ApplyMCPServerRequest) (*apiv1.ApplyMCPServerResponse, error) {
	entry := request.GetMcpServer()
	server := gatewaycatalog.MCPServer{Name: entry.GetName(), Servers: make([]gatewaycatalog.MCPTarget, 0, len(entry.GetServers())), Policies: entry.GetPolicies().AsMap()}
	applied := &apiv1.MCPServer{Name: entry.GetName(), Settings: entry.GetSettings(), Policies: entry.GetPolicies()}
	for _, target := range entry.GetServers() {
		server.Servers = append(server.Servers, gatewaycatalog.MCPTarget{Name: target.GetName(), Spec: target.GetSpec().AsMap()})
		applied.Servers = append(applied.Servers, &apiv1.MCPServerTarget{Name: target.GetName(), Spec: target.GetSpec()})
	}
	// Absent settings clear the entry's settings; a present empty object does not.
	if entry.GetSettings() != nil {
		server.Settings = entry.GetSettings().AsMap()
	}
	if err := s.service.ApplyMCPServer(ctx, server); err != nil {
		return nil, err
	}
	return &apiv1.ApplyMCPServerResponse{McpServer: applied}, nil
}

func (s *catalogServer) DeleteMCPServer(ctx context.Context, request *apiv1.DeleteMCPServerRequest) (*apiv1.DeleteMCPServerResponse, error) {
	if err := s.service.DeleteMCPServer(ctx, request.GetName()); err != nil {
		return nil, err
	}
	return &apiv1.DeleteMCPServerResponse{}, nil
}

func (s *catalogServer) ListCatalogResources(ctx context.Context, request *apiv1.ListCatalogResourcesRequest) (*apiv1.ListCatalogResourcesResponse, error) {
	entries, err := s.service.ListEntries(ctx, request.GetKind())
	if err != nil {
		return nil, err
	}
	response := &apiv1.ListCatalogResourcesResponse{Resources: make([]*apiv1.CatalogResource, 0, len(entries))}
	for _, entry := range entries {
		encoded, err := catalogResource(entry)
		if err != nil {
			return nil, err
		}
		response.Resources = append(response.Resources, encoded)
	}
	return response, nil
}

func (s *catalogServer) ApplyCatalogResource(ctx context.Context, request *apiv1.ApplyCatalogResourceRequest) (*apiv1.ApplyCatalogResourceResponse, error) {
	resource := request.GetResource()
	stored, err := s.service.ApplyEntry(ctx, gatewaycatalog.Entry{Kind: resource.GetKind(), Name: resource.GetName(), Spec: resource.GetSpec().AsInterface()})
	if err != nil {
		return nil, err
	}
	encoded, err := catalogResource(*stored)
	if err != nil {
		return nil, err
	}
	return &apiv1.ApplyCatalogResourceResponse{Resource: encoded}, nil
}

func (s *catalogServer) DeleteCatalogResource(ctx context.Context, request *apiv1.DeleteCatalogResourceRequest) (*apiv1.DeleteCatalogResourceResponse, error) {
	if err := s.service.DeleteEntry(ctx, request.GetKind(), request.GetName()); err != nil {
		return nil, err
	}
	return &apiv1.DeleteCatalogResourceResponse{}, nil
}

func catalogResource(entry gatewaycatalog.Entry) (*apiv1.CatalogResource, error) {
	spec, err := structpb.NewValue(entry.Spec)
	if err != nil {
		return nil, serviceerrors.NewInternal("Failed to encode catalog resource", err)
	}
	return &apiv1.CatalogResource{Kind: entry.Kind, Name: entry.Name, Spec: spec, Source: entry.Source, Revision: entry.Revision}, nil
}

// gatewaySpec encodes the gateway's own configuration, which kagent passes through.
func gatewaySpec(value map[string]any) (*structpb.Struct, error) {
	spec, err := structpb.NewStruct(value)
	if err != nil {
		return nil, serviceerrors.NewInternal("Failed to encode catalog entry", err)
	}
	return spec, nil
}
