import { ReadError } from "@/components/common/ReadError";
import { useMemo } from "react";
import { Link, useLocation } from "react-router-dom";
import { Plus } from "lucide-react";
import { Button, Dropdown, Space, Table, Tag, Typography } from "antd";
import type { ColumnsType } from "antd/es/table";
import { useTheme } from "@emotion/react";
import { PageFrame } from "@/components/Structure/PageFrame";
import { resourceIcons } from "@/components/common/resourceIcons";
import { buildPath, paths } from "@/router/routes";
import { backLinkState } from "@/router/backLink";
import { apiClient, parseRef, useCatalogModels, useModels, type ModelConfig } from "@/api";
import { CatalogTabs } from "@/components/catalog/CatalogTabs";
import { useCatalogTab } from "@/components/catalog/useCatalogTab";
import { CatalogModels } from "@/pages/catalog/CatalogModels";
import { RowActionsMenu } from "@/components/table/RowActionsMenu";
import { actionsColumnTitle } from "@/components/table/actionsColumnTitle";
import { copyPath } from "@/components/table/copyFrom";
import { linkRow } from "@/components/table/rowClick";
import { RowLink } from "@/components/table/RowLink";
import { RefreshButton } from "@/components/table/RefreshButton";
import { FilterBar } from "@/components/table/FilterBar";
import { useListView } from "@/components/table/useListView";
import {
  byText,
  listTableChange,
  matchesQuery,
  paginationFor,
  sortOrderFor,
} from "@/components/table/listTable";

const { Text } = Typography;

/** The filters this page offers, by the parameter each is remembered in. */
const FILTERS = ["ns", "provider"] as const;
const FILTER_IDS: readonly string[] = FILTERS;

const PAGE_SIZE = 25;

/**
 * Model configurations.
 *
 * ## Where the narrowing happens, and why it is honest here
 *
 * `ListModelConfigs` takes an **empty request**: no page, no filter, no sort. The
 * whole list arrives in one message, so every row is already in the browser and a
 * search here searches all of them. That is what makes a client-side control truthful
 * on this page and a lie on the substrate page's actor table, which is paged by the
 * server — there, filtering what was fetched would report "no matches" about a row on
 * page nine, which is why those columns offer no sort at all.
 *
 * The page says so itself rather than leaving a reader to assume; `playwright/DEFERRED.md`
 * records the API change the RPC needs before any of this can move server-side.
 *
 * ## What is new here
 *
 * This page had no search box at all — the only way to find a configuration among a
 * cluster's worth of them was to read the table. It now has one, a namespace and a
 * provider filter, a sort on every column and a page control, all held in the URL so
 * a narrowed view can be linked to and survives a reload.
 */
export function ModelsPage() {
  const theme = useTheme();
  const { data, isLoading, error, isEmpty, refresh } = useModels();
  const catalog = useCatalogModels();
  const onCatalog = useCatalogTab(catalog);
  const view = useListView(FILTER_IDS);
  const location = useLocation();

  const models = useMemo(() => data ?? [], [data]);

  /*
   * The filter options come from the rows themselves rather than from the namespace
   * list, because these are the only namespaces that can match: offering one holding
   * no model configurations gives the reader a choice whose only outcome is an empty
   * table.
   */
  const namespaceOptions = useMemo(
    () =>
      [...new Set(models.map((model) => parseRef(model.ref).namespace))]
        .filter(Boolean)
        .sort()
        .map((value) => ({ value })),
    [models],
  );

  const providerOptions = useMemo(
    () =>
      [...new Set(models.map((model) => model.spec.provider))]
        .filter(Boolean)
        .sort()
        .map((value) => ({ value })),
    [models],
  );

  const selectedNamespaces = view.selected("ns");
  const selectedProviders = view.selected("provider");

  const filtered = useMemo(
    () =>
      models.filter((model) => {
        const { namespace, name } = parseRef(model.ref);
        // Nothing chosen means every namespace, which is the default the page opens
        // in — not "no namespaces", which would show an empty table.
        if (selectedNamespaces.length > 0 && !selectedNamespaces.includes(namespace)) {
          return false;
        }
        if (
          selectedProviders.length > 0 &&
          !selectedProviders.includes(model.spec.provider)
        ) {
          return false;
        }
        // Every column the row shows is searchable, so a term a reader can see on
        // screen is a term that finds the row.
        return matchesQuery(view.query, [
          name,
          namespace,
          model.spec.provider,
          model.spec.model,
          model.spec.apiKeySecret,
        ]);
      }),
    [models, selectedNamespaces, selectedProviders, view.query],
  );

  const columns = useMemo<ColumnsType<ModelConfig>>(
    () => [
      {
        title: "Name",
        key: "name",
        sorter: byText<ModelConfig>((row) => parseRef(row.ref).name),
        sortOrder: sortOrderFor(view, "name"),
        render: (_, row) => (
          <RowLink
            to={buildPath(paths.modelDetail, parseRef(row.ref))}
            state={backLinkState(location, "Models")}
            data-testid={`model-link-${parseRef(row.ref).name}`}
          >
            {parseRef(row.ref).name}
          </RowLink>
        ),
      },
      {
        title: "Namespace",
        key: "namespace",
        sorter: byText<ModelConfig>((row) => parseRef(row.ref).namespace),
        sortOrder: sortOrderFor(view, "namespace"),
        render: (_, row) => parseRef(row.ref).namespace || "—",
      },
      {
        title: "Provider",
        key: "provider",
        sorter: byText<ModelConfig>((row) => row.spec.provider),
        sortOrder: sortOrderFor(view, "provider"),
        render: (_, row) => <Tag>{row.spec.provider}</Tag>,
      },
      {
        title: "Model",
        key: "model",
        sorter: byText<ModelConfig>((row) => row.spec.model),
        sortOrder: sortOrderFor(view, "model"),
        render: (_, row) => row.spec.model,
      },
      {
        title: "API key secret",
        key: "secret",
        sorter: byText<ModelConfig>((row) => row.spec.apiKeySecret ?? ""),
        sortOrder: sortOrderFor(view, "secret"),
        render: (_, row) => row.spec.apiKeySecret ?? "—",
      },
      {
        title: actionsColumnTitle,
        key: "actions",
        width: 64, align: "center",
        render: (_, row) => {
          const { namespace, name } = parseRef(row.ref);
          return (
            <RowActionsMenu
              kind="model"
              namespace={namespace}
              name={name}
              editTo={buildPath(paths.modelEdit, { namespace, name })}
              editState={backLinkState(location, "Models")}
              copyTo={copyPath(paths.modelNew, { namespace, name })}
              remove={{ onDelete: () => apiClient.models.remove(namespace, name), onDeleted: refresh }}
            />
          );
        },
      },
    ],
    [refresh, view, location],
  );

  return (
    <PageFrame
      title="Models"
      icon={resourceIcons.model}
      description="Model configurations available to agents."
      actions={
        <Space size={8}>
          {/* The same page-level create the tool server and prompt lists carry. It
              matters more than it looks: the header's create menu is part of the default
              shell, and a distribution that supplies its own layout does not inherit it —
              leaving `/models/new` reachable only by typing the URL. An action on the
              list itself belongs to the page, so it survives whatever frames it. */}
          {onCatalog ? (
            <Dropdown
              trigger={["click"]}
              menu={{
                items: [
                  { key: "Model", label: <Link to={paths.catalogModelNew}>Catalog model</Link> },
                  { key: "VirtualModel", label: <Link to={paths.catalogVirtualModelNew}>Virtual model</Link> },
                ],
              }}
            >
              <Button type="primary" icon={<Plus size={14} />} data-testid="catalog-models-new">
                New catalog model
              </Button>
            </Dropdown>
          ) : (
            <Link to={paths.modelNew}>
              <Button type="primary" icon={<Plus size={14} />} data-testid="models-new">
                New model
              </Button>
            </Link>
          )}
          <RefreshButton
            onRefresh={onCatalog ? catalog.refresh : refresh}
            what="Models"
            loading={onCatalog ? catalog.isLoading : isLoading}
            iconOnly
          />
        </Space>
      }
    >
      <CatalogTabs label="Model configurations" icon={resourceIcons.model} catalog={catalog} catalogList={<CatalogModels catalog={catalog} />}>
        <Space orientation="vertical" size="middle" css={{ display: "flex" }}>
          {error ? (
            <ReadError
              resource="model configurations"
              error={error}
              testId="models-error"
              onRetry={refresh}
            />
          ) : null}

          <FilterBar
            testId="models-filters"
            view={view}
            search={{
              label: "Search model configurations",
              placeholder: "Search names, providers, models and secrets",
            }}
            filters={[
              {
                id: "ns",
                label: "Namespace",
                allLabel: "All namespaces",
                options: namespaceOptions,
              },
              {
                id: "provider",
                label: "Provider",
                allLabel: "All providers",
                options: providerOptions,
              },
            ]}
            trailing={
              // Only a successful load can be counted. Saying "0 of 0" because a
              // request failed would be a claim the page cannot support.
              !error && !isLoading ? (
                <Text data-testid="models-summary" css={{ color: theme.color.textMuted }}>
                  {filtered.length} of {models.length}{" "}
                  {models.length === 1 ? "configuration" : "configurations"}
                </Text>
              ) : null
            }
          />

          <Table<ModelConfig>
            data-testid="models-table"
            rowKey={(row) => row.ref}
            columns={columns}
            dataSource={error ? [] : filtered}
            loading={isLoading}
            onChange={listTableChange<ModelConfig>(view)}
            pagination={paginationFor(view, filtered.length, PAGE_SIZE)}
            locale={{
              emptyText: isEmpty
                ? "No model configurations yet."
                : view.isNarrowed && !error
                  ? "No model configurations match those filters."
                  : " ",
            }}
            onRow={() => linkRow()}
          />
        </Space>
      </CatalogTabs>
    </PageFrame>
  );
}
