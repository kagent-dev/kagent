/**
 * The catalog's half of the model and MCP server pickers.
 *
 * A picker's values are strings. A Kubernetes resource is `namespace/name`; a catalog
 * entry is its name behind a prefix no such ref can start with, since both can hold "/".
 */
import {
  catalogNameMatches,
  isCatalogReference,
  isWildcard,
  referenceLabel,
  type CatalogEntry,
  type ObjectReference,
} from "@/api";
import { isValidObjectName } from "@/components/common/resourceName";

const CATALOG_PREFIX = "catalog:";

export interface CatalogOption {
  value: string;
  /** What the option says, and what a search looks through. */
  title: string;
  /** Why it cannot be chosen. */
  disabled?: string;
  entry?: CatalogEntry;
}

/** The picker value of a reference, or undefined when nothing is chosen. */
export function pickerValue(ref: ObjectReference | undefined, ownerNamespace: string): string | undefined {
  if (!ref?.name) return undefined;
  return isCatalogReference(ref) ? CATALOG_PREFIX + ref.name : referenceLabel(ref, ownerNamespace);
}

/** The reference a picker value stands for. `catalogKind` is what the picker's catalog entries are. */
export function referenceFromPicker(value: string, catalogKind: "Model" | "MCPServer"): ObjectReference {
  if (value.startsWith(CATALOG_PREFIX)) return { kind: catalogKind, name: value.slice(CATALOG_PREFIX.length) };
  const slash = value.indexOf("/");
  return slash < 0
    ? { name: value }
    : { name: value.slice(slash + 1), namespace: value.slice(0, slash) };
}

/**
 * The catalog options to offer. A wildcard entry is not a model an Agent can name, so it
 * offers the typed `search` instead when it covers it. `selected` stays listed when the
 * catalog does not have it, or it would show as its raw value.
 */
export function catalogOptions(
  entries: readonly CatalogEntry[],
  { selected, search = "" }: { selected?: ObjectReference; search?: string } = {},
): CatalogOption[] {
  const option = (name: string, entry?: CatalogEntry): CatalogOption => ({ value: CATALOG_PREFIX + name, title: name, entry });
  const options = entries.map((entry): CatalogOption => {
    if (isWildcard(entry.name)) return { ...option(entry.name, entry), disabled: "type a full model name" };
    // The CRD takes only object names here, though the catalog itself takes more.
    if (!isValidObjectName(entry.name)) return { ...option(entry.name, entry), disabled: "an agent cannot use this name" };
    return option(entry.name, entry);
  });
  const add = (name: string) => {
    if (name && !options.some((existing) => existing.title === name)) {
      options.push(option(name, entries.find((entry) => isWildcard(entry.name) && catalogNameMatches(entry.name, name))));
    }
  };
  const typed = search.trim();
  if (isValidObjectName(typed) && entries.some((entry) => isWildcard(entry.name) && catalogNameMatches(entry.name, typed))) add(typed);
  if (selected && isCatalogReference(selected)) add(selected.name);
  return options;
}
