import { useState } from "react";
import { Alert, Button, Card, Skeleton } from "antd";
import { Link, useNavigate, useParams, useSearchParams } from "react-router-dom";
import {
  apiClient,
  isFileEntry,
  useCatalogMcpServers,
  useCatalogModels,
  useInvalidateCatalog,
  type ApiResource,
  type Catalog,
  type CatalogEntry,
  type CatalogKind,
  type CatalogWrite,
} from "@/api";
import { CatalogEntryForm } from "@/components/catalog/CatalogEntryForm";
import { FILE_ENTRY_REASON } from "@/components/catalog/catalogDelete";
import { catalogEntryPath, catalogListPage } from "@/components/catalog/catalogPaths";
import { CATALOG_KIND_LABELS, CATALOG_STARTERS, catalogYaml } from "@/components/catalog/catalogYaml";
import { ReadError } from "@/components/common/ReadError";
import { resourceIcons } from "@/components/common/resourceIcons";
import { BackLink } from "@/components/form/BackLink";
import { toastSaved, type SaveOutcome } from "@/components/form/saveToast";
import { PageFrame } from "@/components/Structure/PageFrame";
import { CopyNotice } from "@/components/table/CopyNotice";
import { copyName } from "@/components/table/copyFrom";

const iconOf = (kind: CatalogKind) => (kind === "MCPServer" ? resourceIcons.mcpServer : resourceIcons.model);

function Loading() {
  return (
    <Card css={(theme) => ({ maxWidth: theme.layout.formWidth })}>
      <Skeleton active paragraph={{ rows: 8 }} data-testid="catalog-form-loading" />
    </Card>
  );
}

/** What both forms do with an entry. */
function useCatalogWrite(kind: CatalogKind, outcome: SaveOutcome) {
  const navigate = useNavigate();
  const invalidate = useInvalidateCatalog();
  return {
    onSubmit: async (entry: CatalogWrite) => {
      await apiClient.catalog.apply(entry);
      await invalidate().catch(() => {});
      toastSaved(outcome, CATALOG_KIND_LABELS[kind], entry.name);
    },
    onSaved: (name: string) => void navigate(catalogEntryPath(kind, name)),
  };
}

export function CatalogEntryNewPage({ kind }: { kind: CatalogKind }) {
  const models = useCatalogModels();
  const servers = useCatalogMcpServers();
  const catalog = kind === "MCPServer" ? servers : models;
  const from = useSearchParams()[0].get("from") ?? undefined;
  const write = useCatalogWrite(kind, "created");
  const label = CATALOG_KIND_LABELS[kind];
  const list = catalogListPage(kind);
  const entries = catalog.data?.entries ?? [];
  const source = from === undefined ? undefined : entries.find((entry) => entry.kind === kind && entry.name === from);
  return (
    <>
      <BackLink to={list.to} resource={list.label} />
      <PageFrame title={`New ${label}`} icon={iconOf(kind)} description="Served by the egress gateway with its own credentials. Any agent can name it.">
        {catalog.data?.configured === false ? (
          <NoCatalog list={list} />
        ) : !catalog.data && !catalog.error ? (
          <Loading />
        ) : (
          <>
            {from !== undefined ? (
              <CopyNotice
                kind={label}
                from={{ name: from }}
                notFound={!catalog.error && !source}
                error={catalog.error?.message}
                loaded={Boolean(source)}
                mountedBlank={false}
                testId="catalog-copy"
              />
            ) : null}
            <CatalogEntryForm
              kind={kind}
              initial={{ name: source ? copyName(source.name.replaceAll("*", "")) : "", yaml: source ? catalogYaml(source) : CATALOG_STARTERS[kind] }}
              taken={entries.map((entry) => entry.name)}
              // Only an edit starts from a revision that can go stale.
              onReadLatest={() => Promise.resolve(undefined)}
              cancelTo={list.to}
              {...write}
            />
          </>
        )}
      </PageFrame>
    </>
  );
}

export function CatalogEntryEditPage({ list }: { list: "models" | "mcpServers" }) {
  const models = useCatalogModels();
  const servers = useCatalogMcpServers();
  const catalog = list === "models" ? models : servers;
  const { name = "" } = useParams<{ name: string }>();
  // An exact name only: an address under a wildcard names no entry to edit.
  const entry = catalog.data?.entries.find((candidate) => candidate.name === name);
  return <EditPage key={name} name={name} kind={entry?.kind ?? (list === "models" ? "Model" : "MCPServer")} entry={entry} catalog={catalog} />;
}

function EditPage({ name, kind, entry, catalog }: {
  name: string;
  kind: CatalogKind;
  entry: CatalogEntry | undefined;
  catalog: ApiResource<Catalog>;
}) {
  const write = useCatalogWrite(kind, "saved");
  const list = catalogListPage(kind);
  return (
    <>
      <BackLink to={list.to} resource={list.label} />
      <PageFrame title={`Edit ${name}`} icon={iconOf(kind)}>
        {catalog.data?.configured === false ? (
          <NoCatalog list={list} />
        ) : catalog.error && !entry ? (
          <ReadError resource="the catalog" error={catalog.error} testId="catalog-form-load-error" onRetry={catalog.refresh} />
        ) : !catalog.data ? (
          <Loading />
        ) : (
          <EditForm name={name} kind={kind} entry={entry} list={list} write={write} />
        )}
      </PageFrame>
    </>
  );
}

function EditForm({ name, kind, entry, list, write }: {
  name: string;
  kind: CatalogKind;
  entry: CatalogEntry | undefined;
  list: { to: string; label: string };
  write: ReturnType<typeof useCatalogWrite>;
}) {
  // Kept once found: a refresh that no longer lists the entry must not take the edit away.
  const [opened, setOpened] = useState(entry);
  if (!opened && entry) setOpened(entry);
  if (!opened) {
    return (
      <Alert
        type="warning"
        showIcon
        data-testid="catalog-form-not-found"
        title={`"${name}" is not in the catalog`}
        action={<Link to={list.to}><Button size="small">Back to {list.label}</Button></Link>}
      />
    );
  }
  if (isFileEntry(opened)) {
    return <Alert type="info" showIcon data-testid="catalog-form-locked" title={`"${name}" cannot be edited here`} description={FILE_ENTRY_REASON} />;
  }
  return (
    <CatalogEntryForm
      kind={kind}
      existing={opened}
      taken={[]}
      onReadLatest={async () => (await apiClient.catalog.list(kind)).entries.find((candidate) => candidate.name === name)}
      cancelTo={catalogEntryPath(kind, name)}
      {...write}
    />
  );
}

function NoCatalog({ list }: { list: { to: string; label: string } }) {
  return (
    <Alert
      type="warning"
      showIcon
      data-testid="catalog-form-no-catalog"
      title="This installation has no catalog"
      action={<Link to={list.to}><Button size="small">Back to {list.label}</Button></Link>}
    />
  );
}
