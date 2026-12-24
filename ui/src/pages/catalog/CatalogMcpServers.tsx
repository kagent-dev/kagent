import type { ColumnsType } from "antd/es/table";
import { useLocation } from "react-router-dom";
import { catalogServerPolicies, catalogServers, catalogSourceText, type ApiResource, type Catalog, type CatalogEntry } from "@/api";
import { byText, matchesQuery, sortOrderFor } from "@/components/table/listTable";
import { RowLink } from "@/components/table/RowLink";
import { useListView } from "@/components/table/useListView";
import { backLinkState } from "@/router/backLink";
import { buildPath, paths } from "@/router/routes";
import { CatalogList } from "./CatalogList";

const FILTER_IDS: readonly string[] = [];

const serversText = (entry: CatalogEntry) => catalogServers(entry).map(({ name }) => name).join(", ");
const addressText = (entry: CatalogEntry) => catalogServers(entry).flatMap(({ address }) => address ?? []).join(", ");
const policiesText = (entry: CatalogEntry) => catalogServerPolicies(entry).join(", ");

/** The catalog's MCP servers, each of which can put several behind one name. */
export function CatalogMcpServers({ catalog }: { catalog: ApiResource<Catalog> }) {
  const view = useListView(FILTER_IDS);
  const location = useLocation();
  const rows = (catalog.data?.entries ?? []).filter((entry) =>
    matchesQuery(view.query, [entry.name, serversText(entry), addressText(entry), policiesText(entry), catalogSourceText(entry)]),
  );
  const column = (title: string, key: string, text: (entry: CatalogEntry) => string): ColumnsType<CatalogEntry>[number] => ({
    title,
    key,
    sorter: byText<CatalogEntry>(text),
    sortOrder: sortOrderFor(view, key),
    render: (_, row) => <span css={{ wordBreak: "break-word" }}>{text(row) || "—"}</span>,
  });
  const columns: ColumnsType<CatalogEntry> = [
    {
      title: "Name",
      key: "name",
      sorter: byText<CatalogEntry>((row) => row.name),
      sortOrder: sortOrderFor(view, "name"),
      render: (_, row) => (
        <RowLink
          to={buildPath(paths.catalogMcpServer, { name: row.name })}
          state={backLinkState(location, "MCP servers")}
          data-testid={`catalog-mcp-server-link-${row.name}`}
        >
          {row.name}
        </RowLink>
      ),
    },
    column("Servers behind it", "servers", serversText),
    column("Address", "address", addressText),
    column("Policies", "policies", policiesText),
  ];
  return (
    <CatalogList
      catalog={catalog}
      rows={rows}
      columns={columns}
      view={view}
      noun="MCP server"
      plural="MCP servers"
      search={{ label: "Search catalog MCP servers", placeholder: "Search names, addresses and policies" }}
      hint="MCP servers the egress gateway serves with its own credentials. Any agent can name one."
    />
  );
}
