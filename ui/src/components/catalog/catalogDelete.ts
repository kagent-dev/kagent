import { apiClient, type CatalogEntry } from "@/api";

/** How every page deletes an entry: only as it was shown, so not one that someone has just changed. */
export function catalogDelete(entry: CatalogEntry) {
  return {
    description: "Agents and virtual models that name it stop working. This cannot be undone.",
    onDelete: () => apiClient.catalog.remove(entry),
  };
}

export const FILE_ENTRY_REASON = "Part of this entry is in the gateway's config file, so it can only be changed there.";
