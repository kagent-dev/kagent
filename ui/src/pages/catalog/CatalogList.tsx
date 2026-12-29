import type { ReactNode } from "react";
import { Space, Table, Typography } from "antd";
import type { ColumnsType } from "antd/es/table";
import { useTheme } from "@emotion/react";
import { catalogSourceText, isFileEntry, type ApiResource, type Catalog, type CatalogEntry } from "@/api";
import { catalogDelete } from "@/components/catalog/catalogDelete";
import { catalogCopyPath, catalogEditPath } from "@/components/catalog/catalogPaths";
import { CATALOG_KIND_LABELS } from "@/components/catalog/catalogYaml";
import { ReadError } from "@/components/common/ReadError";
import { FilterBar, type FilterDefinition } from "@/components/table/FilterBar";
import { byText, listTableChange, paginationFor, sortOrderFor } from "@/components/table/listTable";
import { actionsColumnTitle } from "@/components/table/actionsColumnTitle";
import { RowActionsMenu } from "@/components/table/RowActionsMenu";
import { linkRow } from "@/components/table/rowClick";
import type { ListView } from "@/components/table/useListView";

const { Text } = Typography;

const PAGE_SIZE = 25;

/** The filter bar and table that every catalog list shares. */
export function CatalogList({ catalog, rows, columns, view, noun, plural, search, filters = [], hint }: {
  catalog: ApiResource<Catalog>;
  /** The entries left after the view's search and filters. */
  rows: CatalogEntry[];
  columns: ColumnsType<CatalogEntry>;
  view: ListView;
  noun: string;
  plural: string;
  search: { label: string; placeholder: string };
  filters?: FilterDefinition[];
  /** How an Agent names one of these. */
  hint: ReactNode;
}) {
  const theme = useTheme();
  const total = catalog.data?.entries.length ?? 0;
  return (
    <Space orientation="vertical" size="middle" css={{ display: "flex" }}>
      <Text css={{ color: theme.color.textMuted }}>
        {hint}
      </Text>
      {catalog.error ? (
        <ReadError resource="the catalog" error={catalog.error} testId="catalog-error" onRetry={catalog.refresh} />
      ) : null}
      <FilterBar
        testId="catalog-filters"
        view={view}
        search={search}
        filters={filters}
        trailing={
          !catalog.error && !catalog.isLoading ? (
            <Text data-testid="catalog-summary" css={{ color: theme.color.textMuted }}>
              {rows.length} of {total} {total === 1 ? noun : plural}
            </Text>
          ) : null
        }
      />
      <Table<CatalogEntry>
        data-testid="catalog-table"
        rowKey={(row) => `${row.kind}/${row.name}`}
        columns={[
          ...columns,
          {
            title: "Kept in",
            key: "source",
            sorter: byText<CatalogEntry>(catalogSourceText),
            sortOrder: sortOrderFor(view, "source"),
            render: (_, row) => catalogSourceText(row),
          },
          {
            title: actionsColumnTitle,
            key: "actions",
            width: 64, align: "center",
            render: (_, row) =>
              // The gateway's file cannot be changed here, and the page of such an entry says so.
              isFileEntry(row) ? null : (
                <RowActionsMenu
                  kind={CATALOG_KIND_LABELS[row.kind]}
                  name={row.name}
                  editTo={catalogEditPath(row)}
                  copyTo={catalogCopyPath(row)}
                  remove={{ ...catalogDelete(row), onDeleted: catalog.refresh }}
                />
              ),
          },
        ]}
        dataSource={catalog.error ? [] : rows}
        loading={catalog.isLoading}
        onChange={listTableChange<CatalogEntry>(view)}
        pagination={paginationFor(view, rows.length, PAGE_SIZE)}
        locale={{
          emptyText: catalog.error || catalog.isLoading ? " " : total === 0 ? `The catalog has no ${plural} yet.` : `No ${plural} match those filters.`,
        }}
        onRow={() => linkRow()}
      />
    </Space>
  );
}
