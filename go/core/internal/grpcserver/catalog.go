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
	stored, err := s.service.ApplyEntry(ctx, gatewaycatalog.Entry{Kind: resource.GetKind(), Name: resource.GetName(), Spec: resource.GetSpec().AsInterface()}, request.ExpectedRevision)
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
	if err := s.service.DeleteEntry(ctx, request.GetKind(), request.GetName(), request.ExpectedRevision); err != nil {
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
