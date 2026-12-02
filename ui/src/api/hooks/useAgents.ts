import { isNotFound, isPermissionDenied } from "../ApiError";
import { isAgentSettling, type Agent } from "../domain/agents";
import { parseRef } from "../domain/common";
import { apiClient } from "../client";
import { type ApiResource, useApiResource } from "./useApiResource";
import { useListAcrossNamespaces } from "./useListAcrossNamespaces";
import { useInvalidateKeys } from "./useInvalidateKeys";

export function useAgent(namespace: string | undefined, name: string | undefined) {
  return useApiResource(
    namespace && name ? ["agents.get", namespace, name] : null,
    () => apiClient.agentBuildingBlocks.agent(namespace!, name!),
    // Re-reads while a revision is being prepared, so a new agent turns ready without a reload.
    { refreshInterval: (agent) => (agent && isAgentSettling(agent) ? 3000 : 0) },
  );
}

/** Reads the named namespaces, or every visible namespace when passed null. */
export function useAgentsAcrossNamespaces(namespaces: readonly string[] | null | undefined): ApiResource<Agent[]> {
  return useListAcrossNamespaces("agents.listAll", namespaces, (namespace) =>
    apiClient.agentBuildingBlocks.agents(namespace));
}

/** Confirms which references no longer exist when a collection read may be filtered. */
export function useMissingAgents(refs: readonly string[]) {
  return useApiResource(refs.length ? ["agents.missing", ...refs] : null, async () => {
    const results = await Promise.all(refs.map(async (ref) => {
      const { namespace, name } = parseRef(ref);
      try {
        await apiClient.agentBuildingBlocks.agent(namespace, name);
        return "present";
      } catch (error) {
        if (isNotFound(error)) return "missing";
        if (isPermissionDenied(error)) return "denied";
        throw error;
      }
    }));
    return {
      missing: refs.filter((_, index) => results[index] === "missing"),
      denied: results.includes("denied"),
    };
  });
}

const KEYS = ["agents."];

/** Re-reads every Agent list and detail on screen. */
export function useInvalidateAgents(): () => Promise<void> {
  return useInvalidateKeys(KEYS);
}
