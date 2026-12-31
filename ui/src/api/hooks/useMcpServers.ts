import { apiClient } from "../client";
import type { ToolServerResponse, ToolsResponse } from "../domain/mcpServers";
import { type ApiResource, useApiResource } from "./useApiResource";

/** Every MCP / tool server, or with a namespace, those an agent there may reference. */
export function useMcpServers(namespace?: string): ApiResource<ToolServerResponse[]> {
  return useApiResource(["mcpServers.list", namespace ?? ""], () =>
    apiClient.mcpServers.list(namespace),
  );
}

/** Every discovered tool, flattened across servers. */
export function useTools(): ApiResource<ToolsResponse[]> {
  return useApiResource(["tools.list"], () => apiClient.mcpServers.tools());
}
