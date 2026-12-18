/** Reusable Harness and AgentTemplate resources used to define Agents. */

import { apiClient } from "../client";
import { type AgentTemplate } from "../domain/agentTemplates";
import type { Harness } from "../domain/harnesses";
import { type ApiResource, useApiResource } from "./useApiResource";
import { useAgent } from "./useAgents";
import { useListAcrossNamespaces } from "./useListAcrossNamespaces";

/**
 * The harnesses in one namespace, or in every observed namespace.
 *
 * `HarnessService` reads across namespaces when given an empty one, so "all
 * namespaces" is one request rather than a fan-out.
 */
export function useHarnesses(namespace?: string, enabled = true): ApiResource<Harness[]> {
  return useApiResource(enabled ? ["harnesses.list", namespace ?? ""] : null, () =>
    apiClient.agentBuildingBlocks.harnesses(namespace),
  );
}

/** An Agent's (`namespace/name`) Harness; undefined until known, null when it can't be read. */
export function useAgentHarness(ref?: string): Harness | null | undefined {
  const [namespace, name] = ref?.split("/") ?? [];
  const agent = useAgent(namespace, name);
  const refName = agent.data?.resource.spec?.harnessRef.name;
  const harnesses = useApiResource(refName ? ["harnesses.list", namespace] : null, () =>
    apiClient.agentBuildingBlocks.harnesses(namespace),
  );
  // Known as soon as a read fails or the list lacks the harness, so a caller never loads for good.
  if (agent.error || harnesses.error) return null;
  if (!harnesses.data) return undefined;
  return harnesses.data.find((candidate) => candidate.ref === `${namespace}/${refName}`) ?? null;
}

/** An Agent's (`namespace/name`) harness runtime; undefined until known, null when it can't be read. */
export function useAgentRuntime(ref?: string): string | null | undefined {
  const harness = useAgentHarness(ref);
  return harness ? harness.runtime : harness;
}

/** Whether an Agent (`namespace/name`) takes files; undefined until known. Only the kagent harness does. */
export function useAgentTakesFiles(ref?: string): boolean | undefined {
  const runtime = useAgentRuntime(ref);
  return runtime === undefined ? undefined : runtime === "kagent";
}

/** The agent templates in one namespace, or in every observed namespace. */
export function useAgentTemplates(namespace?: string): ApiResource<AgentTemplate[]> {
  return useApiResource(["agentTemplates.list", namespace ?? ""], () =>
    apiClient.agentBuildingBlocks.agentTemplates(namespace),
  );
}

/** Reads the named namespaces, or every visible namespace when passed null. */
export function useHarnessesAcrossNamespaces(
  namespaces: readonly string[] | null | undefined,
): ApiResource<Harness[]> {
  return useListAcrossNamespaces("harnesses.listAll", namespaces, (namespace) =>
    apiClient.agentBuildingBlocks.harnesses(namespace));
}

/** Reads the named namespaces, or every visible namespace when passed null. */
export function useAgentTemplatesAcrossNamespaces(
  namespaces: readonly string[] | null | undefined,
): ApiResource<AgentTemplate[]> {
  return useListAcrossNamespaces("agentTemplates.listAll", namespaces, (namespace) =>
    apiClient.agentBuildingBlocks.agentTemplates(namespace));
}

/** One agent template, whole. Held back until the route has given us its address. */
export function useAgentTemplate(
  namespace: string | undefined,
  name: string | undefined,
): ApiResource<AgentTemplate> {
  return useApiResource(
    namespace && name ? ["agentTemplates.get", namespace, name] : null,
    () => apiClient.agentBuildingBlocks.agentTemplate(namespace ?? "", name ?? ""),
  );
}
