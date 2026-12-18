import { isPermissionDenied } from "@/api/ApiError";
import { ReadError } from "@/components/common/ReadError";
import { useMemo } from "react";
import { Card, Empty, Space, Tag, Typography } from "antd";
import { useTheme } from "@emotion/react";
import { formatDistanceToNow } from "date-fns";
import { Link } from "react-router-dom";
import { linkInk } from "@/components/common/linkStyles";
import { LayoutDashboard } from "lucide-react";
import { PageFrame } from "@/components/Structure/PageFrame";
import { ReadinessMeter } from "@/components/dashboard/ReadinessMeter";
import { DashboardCard, type DashboardCardStat } from "@/components/dashboard/DashboardCard";
import { ToolsPerServerChart } from "@/components/dashboard/ToolsPerServerChart";
import { GettingStarted } from "@/components/dashboard/GettingStarted";
import { applyNavOverrides, ExtensionSlot, useExtensionNavOverrides } from "@/appExtensions";
import { coreNavItems } from "@/components/Structure/navItems";
import { buildPath, paths } from "@/router/routes";
import {
  agentRevisionState,
  useAgentInstances,
  useAgentTemplatesAcrossNamespaces,
  useAgentsAcrossNamespaces,
  useMcpServers,
  useModels,
  useNamespaces,
  useTools,
  type AgentInstance,
} from "@/api";
import {
  conversationTitle,
  isConversationTitlePending,
} from "@/components/agent-instances/instanceLabels";
import { ConversationTitlePlaceholder } from "@/components/agent-instances/ConversationTitlePlaceholder";
import { useConversationTitles } from "@/api/hooks/useConversationTitles";
import { RefreshButton } from "@/components/table/RefreshButton";
import { QuickstartButton } from "@/pages/agents/QuickstartEmptyState";
import { Rocket } from "lucide-react";

const { Text } = Typography;

/** Most recently created first; agents the cluster gave no timestamp for sort last. */
function byNewest(a: AgentInstance, b: AgentInstance): number {
  const left = a.createdAt ?? "";
  const right = b.createdAt ?? "";
  if (left === right) return 0;
  if (!left) return 1;
  if (!right) return -1;
  return right.localeCompare(left);
}

/**
 * What the cluster currently holds, and what changed in it most recently.
 *
 * Several independent reads back this page, and they are deliberately *not* merged
 * into one all-or-nothing state: if the model list fails, the agent counts
 * already fetched are still true and still worth showing. Each figure reports
 * only what it knows, and the banner names exactly which reads failed.
 */
export function DashboardPage() {
  const theme = useTheme();

  const namespaces = useNamespaces();
  const namespaceNames = useMemo(
    () => namespaces.data?.map((entry) => entry.name),
    [namespaces.data],
  );
  // Agent resources for the tile; conversations for the recent card.
  const namespaceDenied = isPermissionDenied(namespaces.error);
  const definitions = useAgentsAcrossNamespaces(namespaceDenied ? null : namespaceNames);
  const agents = useAgentInstances();
  const models = useModels();
  const servers = useMcpServers();
  const tools = useTools();
  // Read only to tell an empty install apart; the page shows no template figure.
  const templates = useAgentTemplatesAcrossNamespaces(namespaceDenied ? null : namespaceNames);

  const resources = [
    { label: "namespaces", resource: namespaces },
    { label: "agents", resource: definitions },
    { label: "agent templates", resource: templates },
    { label: "conversations", resource: agents },
    { label: "model configurations", resource: models },
    { label: "MCP servers", resource: servers },
    { label: "tools", resource: tools },
  ];
  const failedReads = resources.flatMap(({ label, resource }) =>
    resource.error ? [{ label, error: resource.error, refresh: resource.refresh }] : [],
  );
  const denied = failedReads.filter(({ error }) => isPermissionDenied(error));
  const failures = failedReads.filter(({ error }) => !isPermissionDenied(error));
  const isRefreshing = resources.some((entry) => entry.resource.isValidating);

  // Empty only when namespaces, agents and templates all answered in full with no agents
  // and no templates. The other reads don't hold that decision up.
  const deciders = [namespaces, definitions, templates];
  const decided = deciders.every((resource) => resource.data !== undefined);
  const anyFailed = deciders.some((resource) => resource.error);
  const isEmptyInstall = !anyFailed && decided &&
    definitions.data?.length === 0 && !templates.data?.length;
  // Until that is known the page shows neither view, so neither flashes past.
  const deciding = !anyFailed && !decided;

  async function refreshAll(): Promise<void> {
    await Promise.all(resources.map(async ({ resource }) => {
      try {
        await resource.refresh();
      } catch (error) {
        if (!isPermissionDenied(error)) throw error;
      }
    }));
  }

  // Rows are dropped on failure for the same reason the lists drop them: a
  // failed read must not be rendered as "there is nothing here".
  const agentRows = agents.error ? [] : (agents.data ?? []);
  const readyCount = agentRows.filter((row) => row.state === "ready").length;
  const agentsError = (namespaceDenied ? undefined : namespaces.error) ?? definitions.error;
  const agentList = agentsError ? undefined : definitions.data;
  const readyAgents = agentList?.filter((agent) => agentRevisionState(agent) === "ready").length;
  const agentsHint = agentsError
    ? UNREADABLE
    : readyAgents === undefined || agentList?.length === 0
      ? undefined
      : `${readyAgents.toLocaleString()} ready`;
  const toolCount = tools.error ? undefined : tools.data?.length;
  // Counts on the sidebar's own entries, so a page an extension hides has no card here.
  const navItems = applyNavOverrides(coreNavItems, useExtensionNavOverrides());
  const summaryCards: { key: string; testId: string; stat: DashboardCardStat }[] = [
    {
      key: "agents",
      testId: "stat-agents",
      stat: { value: agentList?.length, isLoading: namespaces.isLoading || definitions.isLoading, hint: agentsHint },
    },
    {
      key: "models",
      testId: "stat-models",
      stat: { value: models.error ? undefined : models.data?.length, isLoading: models.isLoading, hint: models.error ? UNREADABLE : undefined },
    },
    {
      key: "mcpServers",
      testId: "stat-mcp-servers",
      stat: {
        value: servers.error ? undefined : servers.data?.length,
        isLoading: servers.isLoading,
        hint: servers.error ? UNREADABLE : toolCount === undefined || servers.data?.length === 0 ? undefined : (
          <span data-testid="stat-tools">{toolCount === 1 ? "1 tool" : `${toolCount.toLocaleString()} tools`} discovered</span>
        ),
      },
    },
  ];
  const recent = [...agentRows].sort(byNewest).slice(0, 5);
  /*
   * Titles for the unnamed ones among those five.
   *
   * The hook reads one task list per conversation and only for the ones nobody has
   * named, so this is at most five reads and usually fewer — well inside the budget it
   * enforces for the rail, which does the same thing for thirty. Without it a card
   * headed "Recent agent conversations" lists rows called "Untitled", which is true and
   * useless.
   */
  const { titles: derivedTitles, loading: loadingTitles } = useConversationTitles(recent);

  return (
    <PageFrame
      title="Dashboard"
      icon={LayoutDashboard}
      actions={
        <Space size={8}>
          {/* An empty install offers the Quickstart in the page body instead; the hidden button keeps the header from shifting. */}
          <span css={{ visibility: deciding || isEmptyInstall ? "hidden" : undefined }}>
            <QuickstartButton label="Quickstart" icon={<Rocket size={14} aria-hidden />} testId="dashboard-header-quickstart" from="Dashboard" />
          </span>
          <RefreshButton onRefresh={refreshAll} what="Dashboard" loading={isRefreshing} iconOnly />
        </Space>
      }
    >
      <Space orientation="vertical" size={32} css={{ display: "flex" }}>
        {denied.length > 0 ? (
          <ReadError
            resource={listNames(denied.map((entry) => entry.label))}
            error={denied[0].error}
            testId="dashboard-access-denied"
          />
        ) : null}
        {failures.length > 0 ? (
          <ReadError
            resource={listNames(failures.map((entry) => entry.label))}
            error={failures[0].error}
            title="Some of this page could not be loaded"
            description={`Failed to read ${listNames(failures.map((entry) => entry.label))}. Everything else here is current.`}
            testId="dashboard-error"
            onRetry={async () => {
              await Promise.all(failures.map((entry) => entry.refresh()));
            }}
          />
        ) : null}

        {/* Neither view until the install is known, so one never flashes before the other. */}
        {deciding ? null : isEmptyInstall ? (
          <GettingStarted />
        ) : (
          <>
            <div
              data-testid="dashboard-summary-grid"
              css={{
                display: "grid",
                gridTemplateColumns: "repeat(auto-fit, minmax(240px, 1fr))",
                gap: theme.space(4),
              }}
            >
              {/* Ahead of the application's own figures, so a distribution can lead
                  with something of its own without displacing any of them. */}
              <ExtensionSlot id="app_dashboard_dashboardOverview_summaryGrid_leadingCard" />

              {summaryCards.map(({ key, testId, stat }) => {
                const item = navItems.find((entry) => entry.key === key);
                return item ? (
                  <DashboardCard key={key} to={item.path} icon={item.icon} label={item.label} stat={stat} testId={testId} />
                ) : null;
              })}
            </div>

            <div
              css={{
                display: "grid",
                gridTemplateColumns: "repeat(auto-fit, minmax(340px, 1fr))",
                gap: theme.space(4),
              }}
            >
              <Card
                title="Discovered tools per MCP server"
                data-testid="dashboard-tools-card"
                css={{
                  display: "flex",
                  flexDirection: "column",
                  // The chart keeps its own height; spare space beside a taller card sits evenly around it.
                  ".ant-card-body": { flex: 1, display: "flex", flexDirection: "column", justifyContent: "center" },
                }}
              >
                <ToolsPerServerChart
                  servers={servers.error ? [] : (servers.data ?? [])}
                  hasError={servers.error !== undefined}
                  isLoading={servers.isLoading}
                />
              </Card>

              <Card title="Recent agent conversations" data-testid="dashboard-recent-card">
                <Space orientation="vertical" size="middle" css={{ display: "flex" }}>
                  {agents.error ? (
                    <Text
                      data-testid="recent-agents-unavailable"
                      css={{ color: theme.color.textMuted }}
                    >
                      Recent activity is unavailable while conversations cannot be read.
                    </Text>
                  ) : recent.length === 0 ? (
                    agents.isLoading ? null : (
                      <Empty
                        image={Empty.PRESENTED_IMAGE_SIMPLE}
                        data-testid="recent-agents-empty"
                        description="No conversations yet."
                      />
                    )
                  ) : (
                    <>
                      {/* Shown only when something is not ready; a full bar says nothing. */}
                      {readyCount < agentRows.length ? <ReadinessMeter ready={readyCount} total={agentRows.length} /> : null}
                      <ul
                        data-testid="recent-agents"
                        css={{ listStyle: "none", margin: 0, padding: 0 }}
                      >
                        {recent.map((row) => (
                          <RecentAgent
                            key={row.id}
                            row={row}
                            autoTitle={derivedTitles[row.id]}
                            isTitleLoading={isConversationTitlePending(
                              row,
                              derivedTitles[row.id],
                              loadingTitles,
                            )}
                          />
                        ))}
                      </ul>
                    </>
                  )}
                </Space>
              </Card>
            </div>
          </>
        )}
      </Space>
    </PageFrame>
  );
}

const UNREADABLE = "Could not be read";

/** One row of the recent-activity list: which agent it is, whether it came up, and when. */
function RecentAgent({
  row,
  autoTitle,
  isTitleLoading,
}: {
  row: AgentInstance;
  autoTitle?: string;
  isTitleLoading: boolean;
}) {
  const theme = useTheme();
  const title = isTitleLoading ? undefined : conversationTitle(row, autoTitle);
  const agentName = row.agent ?? "template not reported";
  // One line each, so every row is the same height; hover shows the full text.
  const oneLine = { display: "block", overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap" } as const;

  return (
    <li
      data-testid="recent-agent"
      css={{
        display: "flex",
        alignItems: "baseline",
        justifyContent: "space-between",
        gap: theme.space(3),
        padding: `${theme.space(2)} 0`,
        borderBottom: `1px solid ${theme.color.border}`,
        "&:last-of-type": { borderBottom: "none" },
      }}
    >
      <div css={{ flex: 1, minWidth: 0 }}>
        <Link
          to={buildPath(paths.agentConversation, { id: row.id })}
          title={title}
          css={{ ...oneLine, ...linkInk(theme), fontWeight: 500 }}
        >
          {/* The name the reader gave it, the title derived from its first message, or
              "Untitled" and the short id — the same three answers in the same order as
              the rail and the conversations table. This used to be the bare short id,
              on the reasoning that a conversation had no name to show. It does now. */}
          {isTitleLoading ? (
            <ConversationTitlePlaceholder instanceId={row.id} />
          ) : (
            title
          )}
        </Link>
        <Text title={agentName} css={{ ...oneLine, color: theme.color.textMuted, fontSize: 12 }}>
          {agentName}
        </Text>
      </div>
      <div css={{ flexShrink: 0, textAlign: "right" }}>
        {/* Ready is the norm, so only the exception gets a badge. */}
        {row.state === "ready" ? null : <Tag color="warning">Not ready</Tag>}
        <Text css={{ display: "block", color: theme.color.textMuted, fontSize: 12 }}>
          {relativeAge(row.createdAt)}
        </Text>
      </div>
    </li>
  );
}

/** "3 days ago", or an em dash when the cluster gave us no timestamp. */
function relativeAge(timestamp: string | undefined): string {
  if (!timestamp) return "—";
  const parsed = new Date(timestamp);
  if (Number.isNaN(parsed.getTime())) return "—";
  return `${formatDistanceToNow(parsed)} ago`;
}

/** "agents and tools", "agents, MCP servers and tools" — a readable list. */
function listNames(names: string[]): string {
  if (names.length <= 1) return names[0] ?? "";
  return `${names.slice(0, -1).join(", ")} and ${names[names.length - 1]}`;
}
