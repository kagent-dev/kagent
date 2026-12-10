import { isPermissionDenied } from "@/api/ApiError";
import { ReadError } from "@/components/common/ReadError";
import { useMemo } from "react";
import { useLocation } from "react-router-dom";
import { Space, Table, Tooltip, Typography } from "antd";
import type { ColumnsType } from "antd/es/table";
import { RefreshButton } from "@/components/table/RefreshButton";
import { useTheme } from "@emotion/react";
import { FilterBar } from "@/components/table/FilterBar";
import { LayoutTemplate } from "lucide-react";
import { QuickstartEmptyState } from "@/pages/agents/QuickstartEmptyState";
import { useListView } from "@/components/table/useListView";
import { byText, listTableChange, matchesQuery, paginationFor, sortOrderFor } from "@/components/table/listTable";
import { RowActionsMenu } from "@/components/table/RowActionsMenu";
import { actionsColumnTitle } from "@/components/table/actionsColumnTitle";
import { copyPath } from "@/components/table/copyFrom";
import { linkRow } from "@/components/table/rowClick";
import { RowLink } from "@/components/table/RowLink";
import { buildPath, mcpServerReferencesTo, paths } from "@/router/routes";
import { backLinkState } from "@/router/backLink";
import { ResourceLink } from "@/components/common/ResourceLink";
import {
  apiClient,
  parseRef,
  useAgentTemplatesAcrossNamespaces,
  bindingGroupKind,
  countTemplateTools,
  indexToolServers,
  useInvalidateAgentTemplates,
  useMcpServers,
  useNamespaces,
  type AgentTemplate,
} from "@/api";

const { Text } = Typography;

const FILTER_IDS: readonly string[] = ["ns"];
const PAGE_SIZE = 25;


/**
 * The templates, as a tab of the agents page.
 *
 * It was a page of its own with its own entry in the sidebar, which put the three
 * halves of one idea in three places: a template, the harness that runs it, and the
 * Agent that references them. They are tabs of one surface now, and this is the part of it
 * that lists templates.
 *
 * It keeps its own refresh and its own "new" button rather than handing them to the
 * shell: each tab reads different things and refreshing the one you are not looking at
 * is a request for nothing.
 */
export function AgentTemplatesTab() {
  const theme = useTheme();
  const location = useLocation();
  const namespaces = useNamespaces();
  const namespaceDenied = isPermissionDenied(namespaces.error);

  const view = useListView(FILTER_IDS);
  const selectedNamespaces = view.selected("ns");

  const namespaceNames = useMemo(
    () => (namespaces.data ?? []).map((entry) => entry.name),
    [namespaces.data],
  );

  // The collection RPC can still list visible resources if namespace discovery is denied.
  const readNamespaces = namespaceDenied ? null : selectedNamespaces.length > 0 ? selectedNamespaces : namespaceNames;
  const invalidateTemplates = useInvalidateAgentTemplates();
  const templates = useAgentTemplatesAcrossNamespaces(readNamespaces);

  const mcpServers = useMcpServers();
  const serversByRef = useMemo(
    () => indexToolServers(mcpServers.data ?? []),
    [mcpServers.data],
  );

  const rows = useMemo(() => templates.data ?? [], [templates.data]);

  /*
   * Narrowed in the browser, because the service narrows nothing.
   *
   * `ListAgentTemplates` takes no page, sort or search parameter — the whole list per
   * namespace is what it returns — so searching here covers every row that was read
   * rather than one page of it. The note under the table says so; a search box that
   * silently covered less than it appeared to is the defect this repo already fixed
   * once on the substrate page.
   */
  const filtered = useMemo(
    () =>
      rows.filter((row) =>
        (!namespaceDenied || selectedNamespaces.length === 0 || selectedNamespaces.includes(row.namespace)) &&
        matchesQuery(view.query, [
          row.name,
          row.namespace,
          row.description ?? "",
          row.modelConfigRef,
        ]),
      ),
    [namespaceDenied, rows, selectedNamespaces, view.query],
  );

  const namespaceFailure = namespaceDenied ? undefined : namespaces.error;
  const loadFailure = namespaceFailure ?? templates.error;
  // Only a complete, unfiltered read can say there are none. Until the namespaces land the
  // read answers empty at once, so it can't be trusted yet.
  const listed = (namespaces.data !== undefined || namespaceDenied) && templates.data !== undefined;
  const showEmpty = !loadFailure && listed && !view.isNarrowed &&
    rows.length === 0;

  const columns = useMemo<ColumnsType<AgentTemplate>>(
    () => [
      {
        title: "Template",
        key: "name",
        // Sortable like the Agents tab's columns.
        sorter: byText<AgentTemplate>((row) => row.name),
        sortOrder: sortOrderFor(view, "name"),
        render: (_, row) => (
          <RowLink
            to={buildPath(paths.agentTemplateDetail, {
              namespace: row.namespace,
              name: row.name,
            })}
            data-testid={`template-link-${row.name}`}
          >
            {row.name}
          </RowLink>
        ),
      },
      {
        title: "Description",
        key: "description",
        render: (_, row) =>
          row.description ? (
            row.description
          ) : (
            <Text css={{ color: theme.color.textMuted }}>—</Text>
          ),
      },
      {
        title: "Model",
        key: "model",
        sorter: byText<AgentTemplate>((row) => row.modelConfigRef ?? ""),
        sortOrder: sortOrderFor(view, "model"),
        render: (_, row) => {
          const model = parseRef(row.modelConfigRef);
          return model.name ? (
            <ResourceLink
              mono
              to={buildPath(paths.modelDetail, { namespace: model.namespace || row.namespace, name: model.name })}
              state={backLinkState(location, "Templates")}
              data-testid={`template-model-${row.name}`}
              css={{ fontSize: 12 }}
            >
              {row.modelConfigRef}
            </ResourceLink>
          ) : (
            <Text css={{ fontFamily: theme.font.mono, fontSize: 12 }}>—</Text>
          );
        },
      },
      {
        title: "Tools",
        key: "tools",
        width: 220,
        render: (_, row) => {
          const bindings = row.resource.spec.tools ?? [];
          if (bindings.length === 0) return 0;
          const { total, unknownServers } = countTemplateTools(bindings, serversByRef, row.namespace);
          // Until the servers load, or when one has no discovered tools on record, a total would be a guess.
          const count =
            unknownServers.length > 0 && mcpServers.isLoading ? (
              <Text css={{ color: theme.color.textMuted }}>…</Text>
            ) : unknownServers.length === 0 ? (
              total
            ) : (
              <Tooltip title={`Plus all tools of ${unknownServers.join(", ")}, which could not be counted.`}>
                <span>{total}+</span>
              </Tooltip>
            );
          const servers = [
            ...new Map(
              bindings.flatMap(({ mcp }) => {
                if (!mcp?.server.name) return [];
                const server = {
                  namespace: mcp.server.namespace || row.namespace,
                  name: mcp.server.name,
                  groupKind: bindingGroupKind(mcp.server),
                };
                return [[`${server.groupKind}|${server.namespace}/${server.name}`, server] as const];
              }),
            ).values(),
          ];
          // Reads "23 from kagent-tool-server" and wraps between server names.
          return (
            <div css={{ display: "flex", flexWrap: "wrap", alignItems: "baseline", columnGap: 6, rowGap: 2 }}>
              <span data-testid={`template-tool-count-${row.name}`} css={{ fontVariantNumeric: "tabular-nums" }}>{count}</span>
              {servers.map((server, index) => (
                <span key={`${server.groupKind}|${server.namespace}/${server.name}`} css={{ minWidth: 0 }}>
                  {/* "from" stays with the first name, so a wrap never strands it. */}
                  {index === 0 ? <Text css={{ color: theme.color.textMuted, fontSize: 12, marginRight: 6 }}>from</Text> : null}
                  <ResourceLink
                    mono
                    to={mcpServerReferencesTo(server, server.namespace === row.namespace ? row.name : undefined)}
                    state={backLinkState(location, "Templates")}
                    data-testid={`template-tool-server-${row.name}-${server.name}`}
                    css={{ fontSize: 12 }}
                  >
                    {server.name}
                  </ResourceLink>
                  {index < servers.length - 1 ? <Text css={{ color: theme.color.textMuted, fontSize: 12 }}>,</Text> : null}
                </span>
              ))}
            </div>
          );
        },
      },
      {
        title: actionsColumnTitle,
        key: "actions",
        width: 64, align: "center",
        render: (_, row) => (
          <RowActionsMenu
            kind="agent template"
            namespace={row.namespace}
            name={row.name}
            editLabel="Open"
            editTo={buildPath(paths.agentTemplateDetail, { namespace: row.namespace, name: row.name })}
            copyTo={copyPath(paths.agentTemplateNew, row)}
            remove={{
              onDelete: () => apiClient.agentBuildingBlocks.removeAgentTemplate(row.namespace, row.name),
              /* The agents list reads templates under a key of its own, so refreshing
                 this list alone leaves an agent there that nothing runs. */
              onDeleted: invalidateTemplates,
            }}
          />
        ),
      },
    ],
    [invalidateTemplates, location, mcpServers.isLoading, serversByRef, theme.color.textMuted, theme.font.mono, view],
  );

  // The tool counts come from the server list, so refreshing the tab reloads it too.
  const refreshThisTab = async () => {
    const results = await Promise.allSettled([templates.refresh(), mcpServers.refresh()]);
    const failed = results.find((result) => result.status === "rejected");
    if (failed) throw failed.reason;
  };

  return (
    <Space orientation="vertical" size="middle" css={{ display: "flex" }}>
        {loadFailure ? (
          <ReadError
            resource="agent templates"
            error={loadFailure}
            testId="templates-error"
            onRetry={namespaceFailure ? namespaces.refresh : templates.refresh}
          />
        ) : null}

        <FilterBar
          testId="templates-filters"
          view={view}
          search={{
            label: "Search agent templates",
            placeholder: "Search names, descriptions, models and harnesses",
          }}
          filters={[
            {
              id: "ns",
              label: "Namespace",
              allLabel: "All namespaces",
              options: (namespaceDenied ? [...new Set(rows.map((row) => row.namespace))] : namespaceNames).map((value) => ({ value })),
            },
          ]}
          trailing={
            <Space size={8}>
              {/* Only a successful load can be counted: "0 of 0" because a request
                  failed would be a claim the page cannot support. */}
              {!loadFailure && !templates.isLoading ? (
                <Text data-testid="templates-summary" css={{ color: theme.color.textMuted }}>
                  {filtered.length} of {rows.length}{" "}
                  {rows.length === 1 ? "template" : "templates"}
                </Text>
              ) : null}
              {/* Beside the controls that narrow this list, and it refreshes this list:
                  a control in a table's own filter row that quietly re-read two other
                  tabs would be doing more than it appears to. */}
              <RefreshButton onRefresh={refreshThisTab} what="Templates" iconOnly />
            </Space>
          }
        />

        {showEmpty ? (
          <QuickstartEmptyState
            testId="templates-empty"
            icon={LayoutTemplate}
            title="No agent templates yet"
            description="Create agent templates with the Quickstart."
          />
        ) : (
          <Table<AgentTemplate>
            data-testid="templates-table"
            rowKey={(row) => row.ref}
            columns={columns}
            // A failure has its own banner above; leaving the rows out keeps the table
            // from also claiming the namespace holds nothing.
            dataSource={loadFailure ? [] : filtered}
            loading={templates.isLoading}
            onChange={listTableChange<AgentTemplate>(view)}
            pagination={paginationFor(view, filtered.length, PAGE_SIZE)}
            locale={{
              emptyText: loadFailure
                ? " "
                : view.isNarrowed
                  ? "No agent templates match those filters."
                  : " ",
            }}
            onRow={() => linkRow()}
          />
        )}
    </Space>
  );
}
