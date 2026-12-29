import type { CatalogEntry, CatalogKind } from "@/api";
import { CATALOG_TAB } from "@/components/catalog/useCatalogTab";
import { copyIdPath } from "@/components/table/copyFrom";
import { buildPath, paths } from "@/router/routes";

const NEW: Record<CatalogKind, string> = {
  Model: paths.catalogModelNew,
  VirtualModel: paths.catalogVirtualModelNew,
  MCPServer: paths.catalogMcpServerNew,
};

export const catalogNewPath = (kind: CatalogKind): string => NEW[kind];

export const catalogCopyPath = ({ kind, name }: CatalogEntry): string => copyIdPath(NEW[kind], name);

export const catalogEntryPath = (kind: CatalogKind, name: string): string =>
  buildPath(kind === "MCPServer" ? paths.catalogMcpServer : paths.catalogModel, { name });

export const catalogEditPath = ({ kind, name }: CatalogEntry): string =>
  buildPath(kind === "MCPServer" ? paths.catalogMcpServerEdit : paths.catalogModelEdit, { name });

/** The page whose catalog tab lists entries of the kind. */
export function catalogListPage(kind: CatalogKind): { to: string; label: string } {
  return kind === "MCPServer"
    ? { to: `${paths.mcpServers}?tab=${CATALOG_TAB}`, label: "MCP servers" }
    : { to: `${paths.models}?tab=${CATALOG_TAB}`, label: "Models" };
}
