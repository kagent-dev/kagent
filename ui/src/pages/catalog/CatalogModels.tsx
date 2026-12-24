import { useMemo } from "react";
import { Tag } from "antd";
import type { ColumnsType } from "antd/es/table";
import { useLocation } from "react-router-dom";
import { catalogModelSummary, catalogSourceText, virtualModelRouting, type ApiResource, type Catalog, type CatalogEntry } from "@/api";
import { CatalogProviderLabel } from "@/components/catalog/CatalogProviderLabel";
import { catalogProvider } from "@/components/catalog/catalogProviders";
import { byText, matchesQuery, sortOrderFor } from "@/components/table/listTable";
import { RowLink } from "@/components/table/RowLink";
import { useListView } from "@/components/table/useListView";
import { backLinkState } from "@/router/backLink";
import { buildPath, paths } from "@/router/routes";
import { CatalogList } from "./CatalogList";

const FILTER_IDS: readonly string[] = ["provider"];
const VIRTUAL = "Virtual model";

const providerText = (entry: CatalogEntry): string => {
  if (entry.kind === "VirtualModel") return VIRTUAL;
  const { provider, providerIsReference } = catalogModelSummary(entry);
  return !provider || providerIsReference ? (provider ?? "") : catalogProvider(provider).label;
};

/** What answers a request for the entry: the provider's own model, or the models a virtual one routes to. */
const upstreamText = (entry: CatalogEntry): string =>
  entry.kind === "VirtualModel"
    ? virtualModelRouting(entry).targets.map((target) => target.model).join(", ")
    : (catalogModelSummary(entry).upstreamModel ?? "");

const policiesText = (entry: CatalogEntry): string =>
  entry.kind === "Model" ? catalogModelSummary(entry).policies.join(", ") : "";

/** The catalog's models and virtual models. */
export function CatalogModels({ catalog }: { catalog: ApiResource<Catalog> }) {
  const view = useListView(FILTER_IDS);
  const location = useLocation();
  const entries = useMemo(() => catalog.data?.entries ?? [], [catalog.data]);
  const providers = view.selected("provider");
  const rows = entries.filter(
    (entry) =>
      (providers.length === 0 || providers.includes(providerText(entry))) &&
      matchesQuery(view.query, [entry.name, providerText(entry), upstreamText(entry), policiesText(entry), catalogSourceText(entry)]),
  );
  const columns: ColumnsType<CatalogEntry> = [
    {
      title: "Name",
      key: "name",
      sorter: byText<CatalogEntry>((row) => row.name),
      sortOrder: sortOrderFor(view, "name"),
      render: (_, row) => (
        <RowLink
          to={buildPath(paths.catalogModel, { name: row.name })}
          state={backLinkState(location, "Models")}
          data-testid={`catalog-model-link-${row.name}`}
        >
          {row.name}
        </RowLink>
      ),
    },
    {
      title: "Provider",
      key: "provider",
      sorter: byText<CatalogEntry>(providerText),
      sortOrder: sortOrderFor(view, "provider"),
      render: (_, row) =>
        row.kind === "VirtualModel" ? <Tag>{VIRTUAL}</Tag> : <CatalogProviderLabel model={catalogModelSummary(row)} />,
    },
    {
      title: "Provider's model",
      key: "upstream",
      sorter: byText<CatalogEntry>(upstreamText),
      sortOrder: sortOrderFor(view, "upstream"),
      // Without one, the provider is asked for the name in the request.
      render: (_, row) => upstreamText(row) || (row.kind === "Model" ? "Same as requested" : "—"),
    },
    {
      title: "Policies",
      key: "policies",
      sorter: byText<CatalogEntry>(policiesText),
      sortOrder: sortOrderFor(view, "policies"),
      render: (_, row) => policiesText(row) || "—",
    },
  ];
  return (
    <CatalogList
      catalog={catalog}
      rows={rows}
      columns={columns}
      view={view}
      noun="model"
      plural="models"
      search={{ label: "Search catalog models", placeholder: "Search names, providers and policies" }}
      filters={[
        {
          id: "provider",
          label: "Provider",
          allLabel: "All providers",
          options: [...new Set(entries.map(providerText))].filter(Boolean).sort().map((value) => ({ value })),
        },
      ]}
      hint="Models the egress gateway serves with its own credentials. Any agent can name one."
    />
  );
}
