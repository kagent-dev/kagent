package client

import (
	"context"

	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
)

// CatalogClient manages the egress gateway's catalog of models and MCP
// servers through the control plane.
type CatalogClient struct {
	client *baseClient
}

func (c *CatalogClient) call(ctx context.Context) (apiv1.CatalogServiceClient, context.Context, context.CancelFunc, error) {
	conn, err := c.client.grpcConnection()
	if err != nil {
		return nil, nil, nil, err
	}
	ctx, cancel := c.client.grpcCallContext(ctx)
	return apiv1.NewCatalogServiceClient(conn), ctx, cancel, nil
}

func (c *CatalogClient) ListModels(ctx context.Context, request *apiv1.ListModelsRequest) (*apiv1.ListModelsResponse, error) {
	service, ctx, cancel, err := c.call(ctx)
	if err != nil {
		return nil, err
	}
	defer cancel()
	return service.ListModels(ctx, request)
}

func (c *CatalogClient) ApplyModel(ctx context.Context, request *apiv1.ApplyModelRequest) (*apiv1.ApplyModelResponse, error) {
	service, ctx, cancel, err := c.call(ctx)
	if err != nil {
		return nil, err
	}
	defer cancel()
	return service.ApplyModel(ctx, request)
}

func (c *CatalogClient) DeleteModel(ctx context.Context, request *apiv1.DeleteModelRequest) (*apiv1.DeleteModelResponse, error) {
	service, ctx, cancel, err := c.call(ctx)
	if err != nil {
		return nil, err
	}
	defer cancel()
	return service.DeleteModel(ctx, request)
}

func (c *CatalogClient) ListMCPServers(ctx context.Context, request *apiv1.ListMCPServersRequest) (*apiv1.ListMCPServersResponse, error) {
	service, ctx, cancel, err := c.call(ctx)
	if err != nil {
		return nil, err
	}
	defer cancel()
	return service.ListMCPServers(ctx, request)
}

func (c *CatalogClient) ApplyMCPServer(ctx context.Context, request *apiv1.ApplyMCPServerRequest) (*apiv1.ApplyMCPServerResponse, error) {
	service, ctx, cancel, err := c.call(ctx)
	if err != nil {
		return nil, err
	}
	defer cancel()
	return service.ApplyMCPServer(ctx, request)
}

func (c *CatalogClient) DeleteMCPServer(ctx context.Context, request *apiv1.DeleteMCPServerRequest) (*apiv1.DeleteMCPServerResponse, error) {
	service, ctx, cancel, err := c.call(ctx)
	if err != nil {
		return nil, err
	}
	defer cancel()
	return service.DeleteMCPServer(ctx, request)
}

func (c *CatalogClient) ListCatalogResources(ctx context.Context, request *apiv1.ListCatalogResourcesRequest) (*apiv1.ListCatalogResourcesResponse, error) {
	service, ctx, cancel, err := c.call(ctx)
	if err != nil {
		return nil, err
	}
	defer cancel()
	return service.ListCatalogResources(ctx, request)
}

func (c *CatalogClient) ApplyCatalogResource(ctx context.Context, request *apiv1.ApplyCatalogResourceRequest) (*apiv1.ApplyCatalogResourceResponse, error) {
	service, ctx, cancel, err := c.call(ctx)
	if err != nil {
		return nil, err
	}
	defer cancel()
	return service.ApplyCatalogResource(ctx, request)
}

func (c *CatalogClient) DeleteCatalogResource(ctx context.Context, request *apiv1.DeleteCatalogResourceRequest) (*apiv1.DeleteCatalogResourceResponse, error) {
	service, ctx, cancel, err := c.call(ctx)
	if err != nil {
		return nil, err
	}
	defer cancel()
	return service.DeleteCatalogResource(ctx, request)
}
