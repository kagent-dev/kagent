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
