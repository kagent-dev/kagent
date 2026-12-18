import { isPermissionDenied } from "@/api/ApiError";
import { ReadError } from "@/components/common/ReadError";
import { useMemo } from "react";
import { Link, useLocation } from "react-router-dom";
import { Alert, Button, Skeleton, Space, Table, Tag, Typography } from "antd";
import type { ColumnsType } from "antd/es/table";
import { useTheme } from "@emotion/react";
import { RefreshButton } from "@/components/table/RefreshButton";
import { RowActionsMenu } from "@/components/table/RowActionsMenu";
import { actionsColumnTitle } from "@/components/table/actionsColumnTitle";
import { copyPath } from "@/components/table/copyFrom";
import { buildPath, paths } from "@/router/routes";
import { backLinkState } from "@/router/backLink";
import { ResourceLink } from "@/components/common/ResourceLink";
import { resourceIcons } from "@/components/common/resourceIcons";
import type { LucideIcon } from "lucide-react";
import {
  agentDescription,
  agentRevisionState,
  apiClient,
  harnessRefName,
  templateRefName,
  useAgentInstances,
  useAgentTemplatesAcrossNamespaces,
  useAgentsAcrossNamespaces,
  useInvalidateAgents,
  useNamespaces,
  type Agent,
} from "@/api";
import { agentNewConversationUrl } from "@/components/agent/agentUrl";
import { AgentStatusTag } from "@/components/agent/AgentStatusTag";
import { FilterBar } from "@/components/table/FilterBar";
import { Bot } from "lucide-react";
import { QuickstartEmptyState } from "@/pages/agents/QuickstartEmptyState";
import { useListView } from "@/components/table/useListView";
import { linkRow } from "@/components/table/rowClick";
import { RowLink } from "@/components/table/RowLink";
import {
  byNumber,
  byText,
  listTableChange,
  minTableWidth,
  oneLineCell,
  shrinkingLink,
  matchesQuery,
  paginationFor,
  sortOrderFor,
} from "@/components/table/listTable";

const { Text } = Typography;

const FILTER_IDS: readonly string[] = ["ns"];
const PAGE_SIZE = 25;

export function AgentsTab() {
  const theme = useTheme();
  const view = useListView(FILTER_IDS);
  const selectedNamespaces = view.selected("ns");
  const namespaces = useNamespaces();
  const namespaceDenied = isPermissionDenied(namespaces.error);

  const namespaceNames = useMemo(
    () => (namespaces.data ?? []).map((entry) => entry.name),
    [namespaces.data],
  );

  // The collection RPC can still list visible resources if namespace discovery is denied.
  const readNamespaces = namespaceDenied ? null : selectedNamespaces.length > 0 ? selectedNamespaces : namespaceNames;
  const definitions = useAgentsAcrossNamespaces(readNamespaces);
  const invalidateAgents = useInvalidateAgents();
  // Referenced templates carry the description a shared-template Agent shows.
  const templateNamespaces = useMemo(
    () => [...new Set((definitions.data ?? [])
      .filter((agent) => agent.resource.spec.template.ref)
      .map((agent) => agent.namespace))],
    [definitions.data],
  );
  const templates = useAgentTemplatesAcrossNamespaces(templateNamespaces);
  const descriptions = useMemo(
    () => new Map((definitions.data ?? []).map((agent) => [agent.ref, agentDescription(agent, templates.data)])),
    [definitions.data, templates.data],
  );
  const namespaceFailure = namespaceDenied ? undefined : namespaces.error;
  const loadFailure = namespaceFailure ?? definitions.error;
  const conversations = useAgentInstances(true);

  const conversationCounts = useMemo(() => {
    const counts = new Map<string, number>();
    for (const instance of conversations.data ?? []) {
      if (instance.agent) counts.set(instance.agent, (counts.get(instance.agent) ?? 0) + 1);
    }
    return counts;
  }, [conversations.data]);

  const agents = useMemo(() => definitions.data ?? [], [definitions.data]);
  // Only a complete, unfiltered read can say there are none; the namespace list must land
  // first, since the read over no namespaces answers empty at once.
  const showEmpty = !loadFailure && (namespaces.data !== undefined || namespaceDenied) &&
    definitions.data !== undefined && !view.isNarrowed && agents.length === 0;

  const refreshThisTab = async () => {
    await Promise.all([definitions.refresh(), templates.refresh(), conversations.refresh()]);
  };

  const visibleNamespaces = useMemo(
    () => [...new Set(agents.map((agent) => agent.namespace))],
    [agents],
  );

  const orphanedConversations = useMemo(() => {
    if (!readNamespaces || !definitions.data || !conversations.data) return 0;
    const known = new Set(agents.map((agent) => agent.ref));
    return conversations.data.filter((instance) => {
      const namespace = instance.agent?.split("/")[0];
      if (namespace && !readNamespaces.includes(namespace)) return false;
      return !instance.agent || !known.has(instance.agent);
    }).length;
  }, [agents, conversations.data, definitions.data, readNamespaces]);

  const namespaceOptions = useMemo(
    () => (namespaceDenied ? visibleNamespaces : namespaceNames).map((value) => ({ value })),
    [namespaceDenied, namespaceNames, visibleNamespaces],
  );

  const filtered = useMemo(() => {
    const matching = agents.filter((agent) =>
      (!namespaceDenied || selectedNamespaces.length === 0 || selectedNamespaces.includes(agent.namespace)) &&
      matchesQuery(view.query, [
        agent.name,
        agent.namespace,
        templateRefName(agent),
        harnessRefName(agent),
        descriptions.get(agent.ref),
      ]),
    );
    if (!view.sort) matching.sort((left, right) => left.name.localeCompare(right.name));
    return matching;
  }, [agents, descriptions, namespaceDenied, selectedNamespaces, view]);

  const columns = useMemo<ColumnsType<Agent>>(
    () => [
      {
        title: "Agent",
        key: "name",
        sorter: byText<Agent>((row) => row.name),
        sortOrder: sortOrderFor(view, "name"),
        render: (_, row) => (
          <div>
            <RowLink
              to={agentNewConversationUrl(row) ?? paths.agents}
              data-testid={`agent-link-${row.namespace}-${row.name}`}
              title={row.name}
              css={oneLineCell}
            >
              {row.name}
            </RowLink>
            <DescriptionText text={descriptions.get(row.ref)} />
          </div>
        ),
      },
      {
        title: "Namespace",
        key: "namespace",
        width: "14%",
        ellipsis: true,
        sorter: byText<Agent>((row) => row.namespace),
        sortOrder: sortOrderFor(view, "namespace"),
        render: (_, row) => (
          <Text title={row.namespace} css={{ ...oneLineCell, fontFamily: theme.font.mono, fontSize: 12 }}>
            {row.namespace}
          </Text>
        ),
      },
      {
        title: "Template",
        key: "template",
        width: "15%",
        ellipsis: true,
        sorter: byText<Agent>((row) => templateRefName(row) ?? ""),
        sortOrder: sortOrderFor(view, "template"),
        render: (_, row) => (
          <SourceCell
            refName={templateRefName(row)}
            testId={`agent-template-${row.ref}`}
            path={paths.agentTemplateDetail}
            icon={resourceIcons.template}
            namespace={row.namespace}
          />
        ),
      },
      {
        title: "Harness",
        key: "harness",
        width: "13%",
        ellipsis: true,
        sorter: byText<Agent>((row) => harnessRefName(row) ?? ""),
        sortOrder: sortOrderFor(view, "harness"),
        render: (_, row) => (
          <SourceCell
            refName={harnessRefName(row)}
            testId={`agent-harness-${row.ref}`}
            path={paths.harness}
            icon={resourceIcons.harness}
            namespace={row.namespace}
          />
        ),
      },
      {
        title: "Status",
        key: "status",
        width: 100,
        sorter: byText<Agent>((row) => agentRevisionState(row)),
        sortOrder: sortOrderFor(view, "status"),
        render: (_, row) => <AgentStatusTag agent={row} testId={`agent-revision-${row.ref}`} />,
      },
      {
        title: conversations.widerReadRefused !== undefined ? "Your conversations" : "Visible conversations",
        key: "conversations",
        width: 200,
        onHeaderCell: () => ({ style: { whiteSpace: "nowrap" } }),
        sorter: byNumber<Agent>((row) => conversationCounts.get(row.ref) ?? 0),
        sortOrder: sortOrderFor(view, "conversations"),
        render: (_, row) => {
          // No count until the read lands: a confident 0 would claim nobody talked to it.
          if (!conversations.error && !conversations.data) {
            return (
              <span data-testid={`agent-conversations-loading-${row.ref}`} aria-label="Counting conversations">
                <Skeleton.Input active size="small" style={{ width: 96, minWidth: 0, height: 14, verticalAlign: "middle" }} />
              </span>
            );
          }
          if (!conversations.data) {
            return (
              <Text css={{ color: theme.color.textMuted, fontSize: 12 }} data-not-reported="true">
                Not counted
              </Text>
            );
          }
          const count = conversationCounts.get(row.ref) ?? 0;
          return (
            <Text data-testid={`agent-conversations-${row.ref}`}>
              {count} {count === 1 ? "conversation" : "conversations"}
            </Text>
          );
        },
      },
      {
        title: actionsColumnTitle,
        key: "actions",
        width: 64, align: "center",
        render: (_, row) => (
          <RowActionsMenu
            kind="agent"
            namespace={row.namespace}
            name={row.name}
            editTo={buildPath(paths.agentEdit, { namespace: row.namespace, name: row.name })}
            copyTo={copyPath(paths.agentNew, row)}
            remove={{
              description: "New conversations stop. Existing ones keep running. Agent templates and harnesses stay.",
              onDelete: () => apiClient.agentBuildingBlocks.removeAgent(row.namespace, row.name),
              onDeleted: invalidateAgents,
            }}
          />
        ),
      },
    ],
    [conversationCounts, conversations.data, conversations.error, conversations.widerReadRefused, descriptions, invalidateAgents, theme, view],
  );


  return (
    <Space orientation="vertical" size="middle" css={{ display: "flex" }}>
      {/* A transient namespace lookup failure still blocks the default list. */}
      {loadFailure ? (
        <ReadError
          resource="agents"
          error={loadFailure}
          testId="agents-error"
          onRetry={namespaceFailure ? namespaces.refresh : definitions.refresh}
        />
      ) : null}

      {templates.error ? (
        <ReadError
          resource="agent descriptions"
          error={templates.error}
          testId="agent-descriptions-error"
          title="Some agent descriptions could not be loaded"
          type="warning"
        />
      ) : null}

      {conversations.error && !loadFailure ? (
        <ReadError
          resource="conversation counts"
          error={conversations.error}
          testId="agents-counts-error"
          onRetry={conversations.refresh}
          title="Could not count conversations"
          description={`${conversations.error.message} The agents below are from a separate read and are complete.`}
          type="warning"
        />
      ) : null}

      {conversations.widerReadRefused !== undefined && !conversations.error ? (
        <Alert type="info" showIcon title="Showing your conversations only" data-testid="agents-owned-conversations" />
      ) : null}

      {orphanedConversations > 0 ? (
        <Alert
          type="info"
          showIcon
          data-testid="agents-orphaned-conversations"
          title={`${orphanedConversations} ${orphanedConversations === 1 ? "conversation belongs" : "conversations belong"} to no agent here`}
          description="Their agent was deleted. They still run on the revision they started with."
          action={
            <Link to={paths.agentsUnmapped} data-testid="agents-orphaned-link">
              <Button size="small">View them</Button>
            </Link>
          }
        />
      ) : null}

      <FilterBar
        testId="agents-filters"
        view={view}
        search={{
          label: "Search agents by name, template or harness",
          placeholder: "Search agents",
        }}
        filters={[
          {
            id: "ns",
            label: "Namespace",
            allLabel: "All namespaces",
            options: namespaceOptions,
          },
        ]}
        trailing={
          <Space size={8}>
            {!loadFailure && !definitions.isLoading ? (
              <Text data-testid="agents-summary" css={{ color: theme.color.textMuted }}>
                {filtered.length} of {agents.length} {agents.length === 1 ? "agent" : "agents"}
              </Text>
            ) : null}
            <RefreshButton onRefresh={refreshThisTab} what="Agents" iconOnly />
          </Space>
        }
      />

      {showEmpty ? (
        <QuickstartEmptyState
          testId="agents-empty"
          icon={Bot}
          title="No agents yet"
          description="Create agents with the Quickstart."
        />
      ) : (
        <Table<Agent>
          data-testid="agents-table"
          rowKey={(row) => row.ref}
          columns={columns}
          dataSource={loadFailure ? [] : filtered}
          // Held for the templates too: their descriptions grow rows, and a late
          // shift moves a row out from under the pointer mid-click.
          loading={definitions.isLoading || templates.isLoading}
          onChange={listTableChange<Agent>(view)}
          pagination={paginationFor(view, filtered.length, PAGE_SIZE)}
          tableLayout="fixed"
          scroll={{ x: minTableWidth(columns, 200) }}
          locale={{
            emptyText: !loadFailure && view.isNarrowed ? "No agents match those filters." : " ",
          }}
          onRow={(row) => (agentNewConversationUrl(row) ? linkRow() : {})}
        />
      )}
    </Space>
  );
}

/** A description cut to two lines, with the full text in a tooltip only when cut. */
export function DescriptionText({ text, muted = true }: { text?: string; muted?: boolean }) {
  const theme = useTheme();
  if (!text) return null;
  return (
    <Typography.Paragraph
      ellipsis={{ rows: 2, tooltip: { title: text, placement: "topLeft" } }}
      css={{
        "&&": {
          margin: 0,
          ...(muted ? { color: theme.color.textMuted, fontSize: 12, lineHeight: "18px" } : {}),
        },
      }}
    >
      {text}
    </Typography.Paragraph>
  );
}

/** A shared resource's name, or an Inline tag when the Agent carries the spec itself. */
function SourceCell({
  refName,
  testId,
  path,
  icon,
  namespace,
}: {
  refName?: string;
  testId: string;
  path: string;
  icon: LucideIcon;
  namespace: string;
}) {
  const location = useLocation();
  // The row's own click ignores links, so this opens the resource rather than a conversation.
  return refName ? (
    <ResourceLink
      mono
      to={buildPath(path, { namespace, name: refName })}
      state={backLinkState(location, "Agents")}
      data-testid={testId}
      data-source="reference"
      icon={icon}
      title={refName}
      css={{ ...shrinkingLink, fontSize: 12 }}
    >
      {refName}
    </ResourceLink>
  ) : (
    <Tag data-testid={testId} data-source="inline" css={{ marginInlineEnd: 0 }}>
      Inline
    </Tag>
  );
}
