import { apiClient } from "../client";
import type { Catalog } from "../domain/catalog";
import { type ApiResource, useApiResource } from "./useApiResource";
import { useInvalidateKeys } from "./useInvalidateKeys";

const KEYS = ["catalog.list"];

/** The catalog's models, virtual ones included: an Agent names both the same way. */
export function useCatalogModels(): ApiResource<Catalog> {
  return useApiResource(["catalog.list", "models"], async () => {
    const [models, virtual] = await Promise.all([apiClient.catalog.list("Model"), apiClient.catalog.list("VirtualModel")]);
    return { configured: models.configured && virtual.configured, entries: [...models.entries, ...virtual.entries] };
  });
}

/** The catalog's MCP servers. */
export function useCatalogMcpServers(): ApiResource<Catalog> {
  return useApiResource(["catalog.list", "mcpServers"], () => apiClient.catalog.list("MCPServer"));
}

/** Re-reads every list of catalog entries, after one was written or deleted. */
export function useInvalidateCatalog(): () => Promise<void> {
  return useInvalidateKeys(KEYS);
}
