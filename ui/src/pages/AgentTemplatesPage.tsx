import { isPermissionDenied } from "@/api/ApiError";
import { ReadError } from "@/components/common/ReadError";
import { useMemo } from "react";
import { useLocation } from "react-router-dom";
import { Popover, Space, Table, Tooltip, Typography } from "antd";
import type { ColumnsType } from "antd/es/table";
import { RefreshButton } from "@/components/table/RefreshButton";
import { useTheme } from "@emotion/react";
import { FilterBar } from "@/components/table/FilterBar";
import { LayoutTemplate } from "lucide-react";
import { QuickstartEmptyState } from "@/pages/agents/QuickstartEmptyState";
import { useListView } from "@/components/table/useListView";
import {
  byText,
  listTableChange,
  matchesQuery,
  minTableWidth,
  oneLineCell,
  shrinkingLink,
  paginationFor,
  sortOrderFor,
} from "@/components/table/listTable";
import { DescriptionText } from "./AgentsPage";
import { RowActionsMenu } from "@/components/table/RowActionsMenu";
import { actionsColumnTitle } from "@/components/table/actionsColumnTitle";
import { copyPath } from "@/components/table/copyFrom";
import { linkRow } from "@/components/table/rowClick";
import { RowLink } from "@/components/table/RowLink";
import { buildPath, mcpServerReferencesTo, modelTo, paths } from "@/router/routes";
import { backLinkState } from "@/router/backLink";
import { ResourceLink } from "@/components/common/ResourceLink";
import { resourceIcons } from "@/components/common/resourceIcons";
import {
  apiClient,
  referenceLabel,
  useAgentTemplatesAcrossNamespaces,
  countTemplateTools,
  groupToolsByServer,
  indexToolServers,
  useInvalidateAgentTemplates,
  useMcpServers,
  useNamespaces,
  type AgentTemplate,
  type ServerToolGroup,
  type ToolServerResponse,
} from "@/api";

const { Text } = Typography;

const FILTER_IDS: readonly string[] = ["ns"];
const PAGE_SIZE = 25;

/** Read from the spec: the response's `modelConfigRef` leaves out a model from the catalog. */
const modelLabel = (row: AgentTemplate): string => referenceLabel(row.resource.spec.modelConfig, row.namespace);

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
          modelLabel(row),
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
        width: "22%",
        sorter: byText<AgentTemplate>((row) => row.name),
        sortOrder: sortOrderFor(view, "name"),
        render: (_, row) => (
          <RowLink
            to={buildPath(paths.agentTemplateDetail, {
              namespace: row.namespace,
              name: row.name,
            })}
            data-testid={`template-link-${row.name}`}
            title={row.name}
            css={oneLineCell}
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
            <DescriptionText text={row.description} muted={false} />
          ) : (
            <Text css={{ color: theme.color.textMuted }}>—</Text>
          ),
      },
      {
        title: "Model",
        key: "model",
        width: "20%",
        sorter: byText<AgentTemplate>(modelLabel),
        sortOrder: sortOrderFor(view, "model"),
        render: (_, row) => {
          const model = row.resource.spec.modelConfig;
          return model?.name ? (
            <ResourceLink
              mono
              to={modelTo(model, row.namespace)}
              state={backLinkState(location, "Templates")}
              icon={resourceIcons.model}
              data-testid={`template-model-${row.name}`}
              title={modelLabel(row)}
              css={{ ...shrinkingLink, fontSize: 12 }}
            >
              {modelLabel(row)}
            </ResourceLink>
          ) : (
            <Text css={{ fontFamily: theme.font.mono, fontSize: 12 }}>—</Text>
          );
        },
      },
      {
        title: "Tools",
        key: "tools",
        width: 230,
        render: (_, row) => (
          <ToolsCell row={row} serversByRef={serversByRef} serversLoading={mcpServers.isLoading} />
        ),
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
            tableLayout="fixed"
            scroll={{ x: minTableWidth(columns, 180) }}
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

const plural = (count: number, word: string) => `${count} ${word}${count === 1 ? "" : "s"}`;

/** How many tools a template takes from one server. */
function serverToolsLabel(group: ServerToolGroup) {
  if (!group.allTools) return plural(group.selected.length, "tool");
  return group.discovered?.length ? `All ${group.discovered.length} tools` : "All tools";
}

/** A template's tool total over its first server, with the rest behind "+N more". */
function ToolsCell({
  row,
  serversByRef,
  serversLoading,
}: {
  row: AgentTemplate;
  serversByRef: ReadonlyMap<string, ToolServerResponse>;
  serversLoading: boolean;
}) {
  const theme = useTheme();
  const location = useLocation();
  const bindings = row.resource.spec.tools ?? [];
  const muted = { color: theme.color.textMuted, fontSize: 12 };
  if (bindings.length === 0) {
    return <Text data-testid={`template-tool-count-${row.name}`} css={muted}>No tools</Text>;
  }

  const { total, unknownServers } = countTemplateTools(bindings, serversByRef, row.namespace);
  const groups = groupToolsByServer(bindings, serversByRef, row.namespace);
  const subAgents = bindings.flatMap((binding) => (binding.subAgent ? [binding.subAgent] : []));
  const serverLink = (group: ServerToolGroup, testId: string) => {
    const server = { namespace: group.server.namespace || row.namespace, name: group.server.name, groupKind: group.groupKind };
    return (
      <ResourceLink
        mono
        to={mcpServerReferencesTo(server, server.namespace === row.namespace ? row.name : undefined)}
        state={backLinkState(location, "Templates")}
        icon={resourceIcons.mcpServer}
        data-testid={testId}
        title={group.ref}
        css={{ ...shrinkingLink, fontSize: 12 }}
      >
        {server.name}
      </ResourceLink>
    );
  };

  const templateLink = (templateName: string, label: string, testId: string) => (
    <ResourceLink
      mono
      to={buildPath(paths.agentTemplateDetail, { namespace: row.namespace, name: templateName })}
      state={backLinkState(location, "Templates")}
      icon={resourceIcons.template}
      data-testid={testId}
      title={`${row.namespace}/${templateName}`}
      css={{ ...shrinkingLink, fontSize: 12 }}
    >
      {label}
    </ResourceLink>
  );

  // Until the servers load, or when one has no discovered tools on record, a total would be a guess.
  const count =
    unknownServers.length > 0 && serversLoading ? (
      "…"
    ) : unknownServers.length === 0 ? (
      total
    ) : (
      <Tooltip title={`Plus all tools of ${unknownServers.join(", ")}, which could not be counted.`}>
        <span>{total}+</span>
      </Tooltip>
    );
  // Servers first, then agent template tools: each line names where tools come from, never a second count.
  const sources = [
    ...groups.map((group) => ({
      key: `server|${group.groupKind}|${group.ref}`,
      link: (testId: string) => serverLink(group, `${testId}-${group.server.name}`),
      label: serverToolsLabel(group),
    })),
    ...subAgents.map((subAgent) => ({
      key: `template|${subAgent.name}`,
      link: (testId: string) => templateLink(subAgent.templateRef.name, subAgent.name, `${testId}-${subAgent.name}`),
      label: "Agent template tool",
    })),
  ];
  const [first, ...rest] = sources;

  return (
    <div css={{ display: "flex", flexDirection: "column", minWidth: 0, lineHeight: "20px" }}>
      <span>
        <span data-testid={`template-tool-count-${row.name}`}>{count}</span>{" "}
        {total === 1 && unknownServers.length === 0 ? "tool" : "tools"}
      </span>
      <div css={{ display: "flex", alignItems: "center", gap: 6, minWidth: 0, whiteSpace: "nowrap" }}>
        {first?.link(first.key.startsWith("server|") ? `template-tool-server-${row.name}` : `template-tool-subagent-${row.name}`)}
        {rest.length > 0 ? (
          <Popover
            trigger={["hover", "focus"]}
            placement="bottomLeft"
            title={[
              groups.length ? plural(groups.length, "server") : "",
              subAgents.length ? plural(subAgents.length, "agent template tool") : "",
            ].filter(Boolean).join(", ")}
            content={
              <ul css={{ listStyle: "none", margin: 0, padding: 0, display: "grid", gap: 6, maxWidth: 360 }}>
                {sources.map((source) => (
                  <li key={source.key} css={{ display: "flex", alignItems: "center", gap: 12, minWidth: 0 }}>
                    {source.link(source.key.startsWith("server|") ? `template-tool-popover-server-${row.name}` : `template-tool-popover-subagent-${row.name}`)}
                    <Text css={{ ...muted, marginInlineStart: "auto", flexShrink: 0 }}>{source.label}</Text>
                  </li>
                ))}
              </ul>
            }
          >
            <button
              type="button"
              data-testid={`template-tool-servers-more-${row.name}`}
              aria-label={`Show all ${sources.length} tool sources`}
              css={{
                flexShrink: 0,
                font: "inherit",
                fontSize: 12,
                lineHeight: "18px",
                padding: "0 6px",
                borderRadius: 4,
                border: `1px solid ${theme.color.border}`,
                background: "transparent",
                color: theme.color.textMuted,
                cursor: "pointer",
                transition: "none",
                "&:hover": { background: theme.color.navHoverBg, color: theme.color.text },
                "&:active": { background: theme.color.navPressBg, color: theme.color.text },
                "&:focus-visible": { outline: `2px solid ${theme.color.primaryText}`, outlineOffset: 1 },
              }}
            >
              +{rest.length} more
            </button>
          </Popover>
        ) : null}
      </div>
    </div>
  );
}
