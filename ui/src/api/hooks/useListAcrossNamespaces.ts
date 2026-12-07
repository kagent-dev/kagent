import { useMemo } from "react";
import { type ApiResource, useApiResource } from "./useApiResource";

/**
 * Lists one kind of namespaced resource over the named namespaces, or every visible
 * namespace when passed `null`. Held back while `namespaces` is undefined.
 *
 * More than one namespace is **one** cluster-wide list (an empty namespace), filtered
 * here to the namespaces asked for — never one request per namespace. The list RPCs
 * read across namespaces and filter by the caller's permissions, so a fan-out only
 * multiplied requests by the cluster's namespace count. Every multi-namespace caller
 * shares the cluster-wide key, so pages and tabs reading different namespace sets of
 * the same kind share one read rather than each sending their own.
 */
export function useListAcrossNamespaces<T extends { namespace: string }>(
  operation: string,
  namespaces: readonly string[] | null | undefined,
  list: (namespace: string) => Promise<T[]>,
): ApiResource<T[]> {
  const single = namespaces?.length === 1 ? namespaces[0] : undefined;
  // No namespaces is answered here, with no key: nothing can collide with it, and
  // nothing has to load.
  const none = namespaces?.length === 0;
  const key = namespaces === undefined || none ? null : [operation, single ?? "*"];
  const resource = useApiResource(key, () => list(single ?? ""));

  const wanted = namespaces && namespaces.length > 1 ? namespaces.slice().sort().join(",") : undefined;
  const data = useMemo(() => {
    if (none) return [];
    if (!resource.data || wanted === undefined) return resource.data;
    const only = new Set(wanted.split(","));
    return resource.data.filter((item) => only.has(item.namespace));
  }, [none, resource.data, wanted]);

  return { ...resource, data, isEmpty: !resource.error && data?.length === 0 };
}
