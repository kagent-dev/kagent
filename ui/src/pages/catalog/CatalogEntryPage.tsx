import type { ReactNode } from "react";
import { Alert, Button, Descriptions, Skeleton, Space, Table, Tag, Typography } from "antd";
import type { DescriptionsProps } from "antd";
import { useTheme } from "@emotion/react";
import type { LucideIcon } from "lucide-react";
import { Copy, Pencil } from "lucide-react";
import { Link, useLocation, useNavigate, useParams } from "react-router-dom";
import {
  catalogModelSummary,
  catalogServerPolicies,
  catalogServers,
  catalogSourceLabel,
  findCatalogModel,
  isFileEntry,
  useCatalogMcpServers,
  useCatalogModels,
  useInvalidateCatalog,
  virtualModelRouting,
  type ApiResource,
  type Catalog,
  type CatalogEntry,
  type CatalogServer,
  type VirtualModelTarget,
} from "@/api";
import { CatalogProviderLabel } from "@/components/catalog/CatalogProviderLabel";
import { catalogDelete, FILE_ENTRY_REASON } from "@/components/catalog/catalogDelete";
import { catalogCopyPath, catalogEditPath, catalogListPage } from "@/components/catalog/catalogPaths";
import { CATALOG_KIND_LABELS, catalogYaml, REDACTED } from "@/components/catalog/catalogYaml";
import { ReadError } from "@/components/common/ReadError";
import { ResourceLink } from "@/components/common/ResourceLink";
import { resourceIcons } from "@/components/common/resourceIcons";
import { CodeBlock } from "@/components/conversation/CodeBlock";
import { ReturnBackLink } from "@/components/form/BackLink";
import { PageFrame } from "@/components/Structure/PageFrame";
import { DeleteResourceButton } from "@/components/table/DeleteResourceButton";
import { RefreshButton } from "@/components/table/RefreshButton";
import { backLinkState, useGoBack } from "@/router/backLink";
import { buildPath, paths } from "@/router/routes";

const { Text } = Typography;

const STRATEGIES: Record<string, string> = {
  weighted: "Splits requests by weight",
  failover: "Uses the lowest priority number that is healthy",
  conditional: "Uses the first condition that holds",
  callout: "Asks another service which model to use",
};

const tags = (names: string[]): ReactNode =>
  names.length ? <Space size={4} wrap>{names.map((name) => <Tag key={name}>{name}</Tag>)}</Space> : "None";

/** One catalog model. The address holds the name an Agent asks for, which a wildcard entry may serve. */
export function CatalogModelPage() {
  const { name = "" } = useParams<{ name: string }>();
  const location = useLocation();
  const catalog = useCatalogModels();
  const entry = findCatalogModel(catalog.data?.entries ?? [], name);
  const routing = entry?.kind === "VirtualModel" ? virtualModelRouting(entry) : undefined;
  const model = entry?.kind === "Model" ? catalogModelSummary(entry) : undefined;
  return (
    <EntryPage
      name={name}
      kind={routing ? "Virtual model" : "Catalog model"}
      icon={resourceIcons.model}
      catalog={catalog}
      entry={entry}
      list={catalogListPage("Model")}
      items={[
        ...(entry && entry.name !== name ? [{ key: "entry", label: "Served by", children: entry.name }] : []),
        ...(model
          ? [
              { key: "provider", label: "Provider", children: <CatalogProviderLabel model={model} /> },
              { key: "model", label: "Provider's model", children: model.upstreamModel ?? "Same as requested" },
              ...(model.baseUrl ? [{ key: "baseUrl", label: "Base URL", children: model.baseUrl }] : []),
              { key: "policies", label: "Policies", children: tags(model.policies) },
            ]
          : []),
        ...(routing?.strategy
          ? [{ key: "routing", label: "Routing", children: STRATEGIES[routing.strategy] ?? routing.strategy }]
          : []),
        ...(entry ? [{ key: "source", label: "Kept in", children: catalogSourceLabel(entry.source) }] : []),
      ]}
    >
      {routing?.targets.length ? (
        <Table<VirtualModelTarget>
          data-testid="catalog-model-targets"
          size="small"
          pagination={false}
          // A model can be a target twice, under two conditions.
          rowKey={(target) => `${target.model}|${target.rule}`}
          dataSource={routing.targets}
          columns={[
            {
              title: "Model",
              key: "model",
              render: (_, target) => (
                <ResourceLink mono to={buildPath(paths.catalogModel, { name: target.model })} state={backLinkState(location, name)}>
                  {target.model}
                </ResourceLink>
              ),
            },
            { title: "Used for", key: "rule", dataIndex: "rule" },
          ]}
        />
      ) : null}
    </EntryPage>
  );
}

/** One catalog MCP server. */
export function CatalogMcpServerPage() {
  const { name = "" } = useParams<{ name: string }>();
  const catalog = useCatalogMcpServers();
  const entry = catalog.data?.entries.find((candidate) => candidate.name === name);
  return (
    <EntryPage
      name={name}
      kind="Catalog MCP server"
      icon={resourceIcons.mcpServer}
      catalog={catalog}
      entry={entry}
      list={catalogListPage("MCPServer")}
      items={entry ? [{ key: "policies", label: "Policies", children: tags(catalogServerPolicies(entry)) }] : []}
    >
      {entry ? (
        <Table<CatalogServer>
          data-testid="catalog-mcp-server-targets"
          size="small"
          pagination={false}
          rowKey="name"
          dataSource={catalogServers(entry)}
          columns={[
            { title: "Server", key: "name", dataIndex: "name" },
            { title: "Transport", key: "transport", render: (_, server) => server.transport ?? "—" },
            { title: "Address", key: "address", render: (_, server) => <span css={{ wordBreak: "break-word" }}>{server.address ?? "—"}</span> },
            { title: "Kept in", key: "source", render: (_, server) => catalogSourceLabel(server.source) },
          ]}
        />
      ) : null}
    </EntryPage>
  );
}

function EntryPage({ name, kind, icon, catalog, entry, list, items, children }: {
  name: string;
  kind: string;
  icon: LucideIcon;
  catalog: ApiResource<Catalog>;
  entry: CatalogEntry | undefined;
  /** The page whose catalog tab lists the entry. */
  list: { to: string; label: string };
  items: NonNullable<DescriptionsProps["items"]>;
  children: ReactNode;
}) {
  const theme = useTheme();
  const navigate = useNavigate();
  const invalidate = useInvalidateCatalog();
  const back = useGoBack(list);
  const locked = entry !== undefined && isFileEntry(entry);
  const configured = catalog.data?.configured;
  return (
    <>
      <ReturnBackLink back={back} />
      <PageFrame
        title={name}
        kind={kind}
        icon={icon}
        actions={
          <Space size={8}>
            {entry && !catalog.error ? (
              <>
                {locked ? null : (
                  <DeleteResourceButton
                    kind={CATALOG_KIND_LABELS[entry.kind]}
                    name={entry.name}
                    outlined
                    label="Delete"
                    {...catalogDelete(entry)}
                    onDeleted={async () => {
                      await invalidate().catch(() => {});
                      await navigate(list.to);
                    }}
                  />
                )}
                <Link to={catalogCopyPath(entry)}>
                  <Button icon={<Copy size={14} />} data-testid="catalog-entry-copy">Copy</Button>
                </Link>
                {locked ? null : (
                  <Link to={catalogEditPath(entry)}>
                    <Button type="primary" icon={<Pencil size={14} />} data-testid="catalog-entry-edit">Edit</Button>
                  </Link>
                )}
              </>
            ) : null}
            <RefreshButton onRefresh={catalog.refresh} what="Catalog" loading={catalog.isLoading} iconOnly />
          </Space>
        }
      >
        <Space orientation="vertical" size="middle" css={{ display: "flex" }}>
          {catalog.error ? (
            <ReadError resource="the catalog" error={catalog.error} testId="catalog-entry-error" onRetry={catalog.refresh} />
          ) : catalog.data && !entry ? (
            <Alert
              type="warning"
              showIcon
              data-testid="catalog-entry-not-found"
              title={configured ? `"${name}" is not in the catalog` : "This installation has no catalog"}
              description={configured ? "It may have been deleted. An agent that names it cannot use it until it is added." : undefined}
              action={
                <Link to={list.to}>
                  <Button size="small">Back to {list.label}</Button>
                </Link>
              }
            />
          ) : null}
          {entry ? (
            <>
              <Descriptions bordered column={1} size="small" items={items} styles={{ label: { width: 180 } }} data-testid="catalog-entry-details" />
              {children}
              <div>
                <Text strong>Configuration</Text>
                <Text css={{ display: "block", color: theme.color.textMuted, marginBottom: theme.space(2) }}>
                  The gateway's own configuration. Secrets show as {REDACTED}.{locked ? ` ${FILE_ENTRY_REASON}` : ""}
                </Text>
                <CodeBlock code={catalogYaml(entry)} fence="yaml" testId="catalog-entry-spec" />
              </div>
            </>
          ) : !catalog.error && !catalog.data ? (
            <Skeleton active paragraph={{ rows: 4 }} data-testid="catalog-entry-loading" />
          ) : null}
        </Space>
      </PageFrame>
    </>
  );
}
