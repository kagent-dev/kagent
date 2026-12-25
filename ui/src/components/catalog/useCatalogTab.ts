import { useSearchParams } from "react-router-dom";
import type { ApiResource, Catalog } from "@/api";

export const CATALOG_TAB = "catalog";

/** Whether the address asks for the catalog's tab and there is a catalog to show. */
export function useCatalogTab(catalog: ApiResource<Catalog>): boolean {
  const [params] = useSearchParams();
  return params.get("tab") === CATALOG_TAB && catalog.data?.configured !== false;
}
