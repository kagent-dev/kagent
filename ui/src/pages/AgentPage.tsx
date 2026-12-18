import { useMemo, useState, type ReactNode } from "react";
import { Link, useNavigate, useParams } from "react-router-dom";
import { Alert, Button, Checkbox, Select, Skeleton, Space, Switch, Table, Tabs, Tooltip, Typography } from "antd";
import type { ColumnsType } from "antd/es/table";
import toast from "react-hot-toast";
import { Copy, LayoutDashboard, MessageSquarePlus, MessagesSquare, Pencil } from "lucide-react";
import { useTheme } from "@emotion/react";
import { checkboxStyles } from "@/components/agent/controlStyles";
import { resourceIcons } from "@/components/common/resourceIcons";
import { AgentRail } from "@/components/agent/AgentRail";
import { AgentStatusTag } from "@/components/agent/AgentStatusTag";
import { AgentSchedules } from "@/components/agent/AgentSchedules";
import { useAgentSchedules } from "@/components/agent/useAgentSchedules";
import { AgentStructure, AgentStructureSkeleton } from "@/components/agent/AgentStructure";
import { agentSurfaceRow, agentSurfaceToFoot } from "@/components/conversation/agentSurface";
import { PageFrame } from "@/components/Structure/PageFrame";
import { buildPath, paths } from "@/router/routes";
import { useUrlState, useUrlStateWriter } from "@/router/useUrlState";
import {
  ExtensionSlot,
  useExtensionAgentLinks,
  useExtensionAgentPageTabs,
  useExtensionTableColumns,
  withExtensionColumns,
} from "@/appExtensions";
import {
  apiClient,
  agentUpdateFailedReason,
  isNotFound,
  newConversationBlockedReason,
  useAgentConversations,
  useAgent,
  useInvalidateAgents,
  type AgentInstance,
} from "@/api";
import { useConversationTitles } from "@/api/hooks/useConversationTitles";
import { agentPageUrl, agentUrl } from "@/components/agent/agentUrl";
import { byNewestFirst } from "@/components/agent-instances/conversationOrder";
import { StateTag, ValueOrNotReported } from "@/components/agent-instances/InstanceTags";
import {
  conversationTitle,
  isConversationTitlePending,
  shortInstanceId,
  shortRelativeAge,
} from "@/components/agent-instances/instanceLabels";
import { RenameConversationDialog } from "@/components/agent-instances/RenameConversationDialog";
import { ConversationTitlePlaceholder } from "@/components/agent-instances/ConversationTitlePlaceholder";
import { DeleteResourceButton } from "@/components/table/DeleteResourceButton";
import { RowActionsMenu } from "@/components/table/RowActionsMenu";
import { copyPath } from "@/components/table/copyFrom";
import { FilterBar } from "@/components/table/FilterBar";
import { useListView, type SortState } from "@/components/table/useListView";
import { linkRow } from "@/components/table/rowClick";
import { RowLink } from "@/components/table/RowLink";
import {
  byText,
  listTableChange,
  matchesQuery,
  paginationFor,
  sortOrderFor,
} from "@/components/table/listTable";
import { actionsColumnTitle } from "@/components/table/actionsColumnTitle";
import { CORE_AGENT_PAGE_TABS, mergeAgentPageTabs, type CoreAgentPageTabKey } from "@/components/agent/agentPageTabs";
import { SlotErrorBoundary } from "@/appExtensions/SlotErrorBoundary";

const { Text, Title } = Typography;

/** A muted field name with its value below it, for the row under the page title. */
function MetaField({ label, children }: { label: string; children: ReactNode }) {
  const theme = useTheme();
  return (
    <span css={{ display: "inline-flex", flexDirection: "column", alignItems: "flex-start", gap: theme.space(1), minWidth: 0 }}>
      <span>{label}</span>
      {/* One height and font size for every value, so a tag and plain text share a centre line. */}
      <span css={{ color: theme.color.text, display: "inline-flex", alignItems: "center", height: 24, fontSize: 12, lineHeight: 1 }}>{children}</span>
    </span>
  );
}

const coreTabOrder = (key: CoreAgentPageTabKey) =>
  CORE_AGENT_PAGE_TABS.find((tab) => tab.key === key)!.order;
const FILTER_IDS: readonly string[] = ["state"];
const PAGE_SIZE = 25;
const PAGE_SIZES = [10, 25, 50, 100];
// Most recently active first until the reader picks another order.
const DEFAULT_SORT: SortState = { column: "updatedAt", direction: "desc" };

/** An Agent definition and the conversations pinned to its revisions. */
export function AgentPage() {
  const theme = useTheme();
  const navigate = useNavigate();
  const { namespace, name } = useParams<{ namespace: string; name: string }>();
  const view = useListView(FILTER_IDS, DEFAULT_SORT);
  const definition = useAgent(namespace, name);
  const invalidateAgents = useInvalidateAgents();
  const conversations = useAgentConversations(namespace, name);
  const agent = definition.data;
  const [tab, setTab] = useUrlState("tab", "overview");
  const extensionTabs = useExtensionAgentPageTabs();
  // An unknown `?tab=` shows the default tab.
  const activeTab =
    CORE_AGENT_PAGE_TABS.some((core) => core.key === tab) || extensionTabs.some((ext) => ext.key === tab)
      ? tab
      : "overview";
  const schedules = useAgentSchedules({ namespace: namespace ?? "", name: name ?? "" });
  const agentMissing = definition.error !== undefined && isNotFound(definition.error);

  /*
   * Memoised rather than defaulted inline: `?? []` builds a new array on every
   * render while the read is in flight, and everything below depends on it — so the
   * filter, the state options and the columns would all rebuild continuously, and
   * antd rebuilds a table's internal column state whenever its columns change.
   */
  // Newest first, so the title reads cover the newest conversations, as in the rail. The table sorts itself.
  const rows = useMemo(
    () => [...(conversations.data?.all ?? [])].sort(byNewestFirst),
    [conversations.data],
  );
  const openableIds = useMemo(
    () => conversations.data && new Set(conversations.data.own.map((row) => row.id)),
    [conversations.data],
  );

  // Titled the way the rail titles them, from the same cached reads.
  const { titles: derivedTitles, loading: loadingTitles } = useConversationTitles(rows);
  const isTitlePending = useMemo(
    () => (row: AgentInstance) =>
      isConversationTitlePending(row, derivedTitles[row.id], loadingTitles),
    [derivedTitles, loadingTitles],
  );
  const titleOf = useMemo(
    () => (row: AgentInstance) =>
      conversationTitle(row, derivedTitles[row.id], isTitlePending(row)),
    [derivedTitles, isTitlePending],
  );

  const stateOptions = useMemo(() => {
    // Built from the rows rather than from the enum: offering all eight states on a
    // list of three conversations gives a reader six choices that produce nothing.
    const seen = [...new Set(rows.map((row) => row.state))].sort();
    return seen.map((state) => ({ value: state }));
  }, [rows]);

  const selectedStates = view.selected("state");
  const writeUrl = useUrlStateWriter();
  // Only the reader's own conversations by default; `?show=all` lists everyone's.
  const [shown] = useUrlState("show", "mine");
  const ownOnly = shown !== "all";
  const setOwnOnly = (next: boolean) => writeUrl({ show: next ? null : "all", page: null });
  const [sizeParam] = useUrlState("size", String(PAGE_SIZE));
  const setPageSize = (next: string) => writeUrl({ size: next === String(PAGE_SIZE) ? null : next, page: null });

  const filtered = useMemo(
    () =>
      rows.filter((row) => {
        if (ownOnly && openableIds && !openableIds.has(row.id)) return false;
        if (selectedStates.length > 0 && !selectedStates.includes(row.state)) {
          return false;
        }
        // The id as well as the title: an id is what a bug report or a log line
        // carries, and it is the only handle an untitled conversation has.
        return matchesQuery(view.query, [
          titleOf(row),
          row.id,
          row.creator,
        ]);
      }),
    [rows, ownOnly, openableIds, selectedStates, view.query, titleOf],
  );
  const showAll = sizeParam === "all";
  const parsedSize = Number(sizeParam);
  const pageSize = showAll ? Math.max(filtered.length, 1) : PAGE_SIZES.includes(parsedSize) ? parsedSize : PAGE_SIZE;

  /**
   * Where a conversation row leads.
   *
   * A distribution serving its own conversation page redirects it through
   * `agentLinks.fromInstancesList` — which is where instance rows are listed now — and
   * a contribution that throws or answers with nothing falls back to this
   * application's own route rather than to a dead link.
   */
  const { fromInstancesList } = useExtensionAgentLinks();
  const conversationPath = (row: AgentInstance) => {
    const own = agentUrl.conversation({ id: row.id });
    if (!fromInstancesList) return own;
    try {
      const destination = fromInstancesList(row);
      return destination.trim() === "" ? own : destination;
    } catch {
      return own;
    }
  };

  const blockedReason = agent ? newConversationBlockedReason(agent) : undefined;
  const updateFailedReason = agent ? agentUpdateFailedReason(agent) : undefined;

  /*
   * Goes to the new-conversation page rather than creating one here.
   *
   * Creating on the click is what left nine empty conversations on the live cluster —
   * every visit that changed its mind kept its instance, and an instance holds a
   * prepared revision that is not collected when the last one referencing it goes. The
   * create now belongs to the first message; see `AgentNewConversationPage`.
   */
  function startConversation(): void {
    if (namespace && name) navigate(buildPath(paths.agentNewConversation, { namespace, name }));
  }

  async function removeAgent(): Promise<void> {
    if (namespace && name) await apiClient.agentBuildingBlocks.removeAgent(namespace, name);
  }

  /*
   * The same picking behaviour the rail has, on the table.
   *
   * A reader clearing out an agent will do it from whichever surface they are on, and
   * one that offers it while the other does not is a difference they have to learn.
   * Only their own conversations can be ticked: an instance is scoped to its creator on
   * write, so offering a checkbox beside somebody else's would be offering a delete
   * that is refused.
   */
  const [selectedIds, setSelectedIds] = useState<readonly string[]>([]);
  const [isBulkDeleting, setBulkDeleting] = useState(false);
  const [renaming, setRenaming] = useState<AgentInstance>();
  // Every own row the filters leave, across all pages; a ticked row the filters hide is not selected.
  const selectableIds = useMemo(
    () => filtered.filter((row) => openableIds?.has(row.id) ?? true).map((row) => row.id),
    [filtered, openableIds],
  );
  const selection = useMemo(
    () => selectedIds.filter((id) => selectableIds.includes(id)),
    [selectedIds, selectableIds],
  );
  const allSelected = selectableIds.length > 0 && selection.length === selectableIds.length;

  async function deleteSelected(force = false): Promise<void> {
    setBulkDeleting(true);
    try {
      const targets = rows.filter((row) => selection.includes(row.id));
      await Promise.all(
        targets.map((row) => apiClient.agentInstances.remove(row.id, { force })),
      );
      await conversations.refresh();
      setSelectedIds([]);
    } finally {
      setBulkDeleting(false);
    }
  }

  const extensionColumns = useExtensionTableColumns<AgentInstance>(
    "app_agents_agentsList_table",
  );

  const columns = useMemo<ColumnsType<AgentInstance>>(
    () => [
      {
        title: "Conversation",
        key: "name",
        sorter: byText<AgentInstance>(titleOf),
        sortOrder: sortOrderFor(view, "name"),
        render: (_, row) => {
          const title = titleOf(row);
          const shown = isTitlePending(row) ? (
            <ConversationTitlePlaceholder instanceId={row.id} width="9em" />
          ) : (
            title
          );
          // Until the read lands nothing is known about who may open what, so
          // nothing is claimed: treating an unread answer as "not yours" would
          // strip the links off a list that is about to be perfectly openable.
          const openable = openableIds === undefined || openableIds.has(row.id);

          return (
            <Space size={8}>
              {openable ? (
                <RowLink
                  to={conversationPath(row)}
                  aria-label={`Open conversation ${title}`}
                  data-testid={`conversation-link-${row.id}`}
                >
                  {shown}
                </RowLink>
              ) : (
                /* No link, deliberately. `GetAgentInstance` is scoped to its
                   creator and the A2A gateway reads through the same call, so this
                   conversation answers NotFound to everyone but the person who
                   started it. A link here would be an invitation to a 404. */
                <Tooltip
                  title="Only the conversation’s creator can open it. Other callers need a share link."
                >
                  <Text
                    data-testid={`conversation-unopenable-${row.id}`}
                    css={{ color: theme.color.textMuted }}
                  >
                    {shown}
                  </Text>
                </Tooltip>
              )}
              <ExtensionSlot
                id="app_agents_agentsList_agentListItem_badge"
                context={{ agentName: row.id, namespace: row.agent?.split("/")[0] ?? "" }}
              />
            </Space>
          );
        },
      },
      {
        title: "ID",
        key: "id",
        width: 130,
        render: (_, row) => (
          // The same copy button as the header's revision, with the tooltip on the text only.
          <Text
            copyable={{ text: row.id, tooltips: ["Copy conversation ID", "Copied"], onCopy: () => toast.success("Conversation ID copied") }}
            css={{ fontFamily: theme.font.mono, fontSize: 12, whiteSpace: "nowrap" }}
            data-testid={`conversation-id-${row.id}`}
          >
            <Tooltip title={row.id}>
              <span>{shortInstanceId(row.id)}</span>
            </Tooltip>
          </Text>
        ),
      },
      {
        title: "State",
        key: "state",
        width: 130,
        render: (_, row) => <StateTag state={row.state} testId={`state-${row.id}`} />,
      },
      {
        title: "Creator ID",
        key: "creator",
        width: 180,
        sorter: byText<AgentInstance>((row) => row.creator),
        sortOrder: sortOrderFor(view, "creator"),
        render: (_, row) => <ValueOrNotReported value={row.creator} />,
      },
      {
        // `updatedAt` rather than `createdAt`: the question a list of conversations
        // answers is "which one was I last in", and the controller stamps this on
        // every transition.
        title: "Last active",
        key: "updatedAt",
        width: 140,
        onHeaderCell: () => ({ style: { whiteSpace: "nowrap" } }),
        sorter: byText<AgentInstance>((row) => row.updatedAt),
        sortOrder: sortOrderFor(view, "updatedAt"),
        // Clearing returns to the newest-first default, so the click cycle starts there.
        sortDirections: ["descend", "ascend"],
        render: (_, row) =>
          row.updatedAt ? (
            <Tooltip title={row.updatedAt}>
              <Text css={{ fontSize: 12, whiteSpace: "nowrap" }}>{shortRelativeAge(row.updatedAt)}</Text>
            </Tooltip>
          ) : (
            <ValueOrNotReported value={undefined} />
          ),
      },
      ...withExtensionColumns([], extensionColumns),
      {
        title: actionsColumnTitle,
        key: "actions",
        width: 64,
        align: "center",
        render: (_, row) => {
          // Both writes are scoped to the creator exactly as the read is, so somebody
          // else's conversation gets no menu.
          const mine = openableIds === undefined || openableIds.has(row.id);
          return mine ? (
            <RowActionsMenu
              kind="conversation"
              name={row.id}
              label={titleOf(row)}
              editLabel="Rename"
              onEdit={() => setRenaming(row)}
              remove={{
                forceLabel: "Stop active turns and delete",
                onDelete: (force) => apiClient.agentInstances.remove(row.id, { force }),
                onDeleted: conversations.refresh,
              }}
            />
          ) : null;
        },
      },
    ],
    // `conversationPath` is rebuilt every render and closes only over the extension link, which
    // is stable for the life of the app, so it is deliberately not a dependency:
    // antd rebuilds a table's internal column state whenever this array changes.
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [conversations.refresh, openableIds, theme, extensionColumns, view, titleOf, isTitlePending],
  );

  const othersCount = rows.filter(
    (row) => openableIds !== undefined && !openableIds.has(row.id),
  ).length;

  return (
    <PageFrame>
      {/* The rail is the navigation within an agent, so this page keeps it like every other
          agent surface. Nothing is current here, so it highlights nothing. */}
      <div
        data-testid="agent-surface"
        css={{
          display: "flex",
          ...agentSurfaceRow,
          // The same top and rail height as the conversation pages.
          ...agentSurfaceToFoot(theme.layout.headerHeight),
          // `flex-start` so the sticky rail keeps its own height and stays put on scroll.
          alignItems: "flex-start",
        }}
      >
        {namespace ? (
          <AgentRail
            instanceRef={{}}
            agentTitle={{
              primary: name ?? namespace,
              secondary: namespace,
            }}
            agentHref={agentPageUrl({ namespace, name })}
            // Known from the URL here, so the switcher can leave this agent out of its
            // own list without waiting for a conversation that does not exist.
            agentRef={{ namespace: namespace ?? "", name }}
            instances={{ ...conversations, data: conversations.data?.own }}
            onNewConversation={startConversation}
          />
        ) : null}

      <Space
        orientation="vertical"
        size="large"
        css={{ display: "flex", flex: 1, minWidth: 0, paddingBlockEnd: "var(--agent-surface-scroll-end)" }}
      >
        <header
          data-testid="agent-header"
          css={{
            display: "grid",
            gap: theme.space(3),
            padding: `${theme.space(4)} ${theme.space(5)}`,
            background: theme.color.surfaceCard,
            border: `1px solid ${theme.color.border}`,
            borderRadius: theme.radius.lg,
          }}
        >
          <div
            css={{
              display: "flex",
              flexWrap: "wrap",
              alignItems: "center",
              justifyContent: "space-between",
              columnGap: theme.space(4),
              rowGap: theme.space(3),
            }}
          >
            <Title level={4} css={{ margin: 0, minWidth: 0, wordBreak: "break-word" }} data-testid="agent-name">
              {name}
            </Title>
            <div
              data-testid="agent-actions"
              css={{ display: "flex", flexWrap: "wrap", alignItems: "center", gap: theme.space(2) }}
            >
              {agent ? (
                <>
                  <DeleteResourceButton kind="agent" name={agent.name} label="Delete agent" outlined
                    onDelete={removeAgent}
                    // Navigate first: re-reading here would flash "does not exist" for the deleted agent.
                    onDeleted={() => {
                      navigate(paths.agents);
                      void invalidateAgents().catch(() => {});
                    }}
                    description="Stops new conversations. Existing conversations keep their prepared revisions. Agent templates and harnesses are preserved."
                  />
                  {/* A wide gap and a rule keep the destructive action away from the other two. */}
                  <span
                    aria-hidden
                    css={{
                      width: 1,
                      height: 24,
                      background: theme.color.borderStrong,
                      marginInline: theme.space(3),
                      // When the buttons wrap, a lone rule reads as a stray mark; the gap stays.
                      "@media (max-width: 900px)": { background: "transparent" },
                    }}
                  />
                  <Link to={copyPath(paths.agentNew, agent)}>
                    <Button icon={<Copy size={14} />} data-testid="agent-copy">New agent from this</Button>
                  </Link>
                  <Link to={buildPath(paths.agentEdit, { namespace: agent.namespace, name: agent.name })}>
                    <Button icon={<Pencil size={14} />} data-testid="agent-edit">Edit agent</Button>
                  </Link>
                </>
              ) : null}
              <Button
                type="primary"
                icon={<MessageSquarePlus size={14} />}
                onClick={startConversation}
                data-testid="agent-new-chat"
              >
                New conversation
              </Button>
            </div>
          </div>
            <div
              css={{
                display: "flex",
                flexWrap: "wrap",
                alignItems: "center",
                columnGap: theme.space(3),
                rowGap: theme.space(1),
                color: theme.color.textMuted,
                fontSize: 12,
              }}
            >
              <MetaField label="Status">
                {agent ? (
                  <AgentStatusTag agent={agent} testId="agent-revision-state" />
                ) : (
                  <Skeleton.Button active size="small" css={{ width: 56, height: 22 }} />
                )}
              </MetaField>
              <MetaField label="Namespace">{namespace}</MetaField>
              {agent ? (
                <MetaField label="Revision">
                  {agent.resource.status?.latestSuccessfulRevision ? (
                    // Shortened, with the full value in a tooltip on the text only and one copy away.
                    <Text
                      copyable={{ text: agent.resource.status.latestSuccessfulRevision, onCopy: () => toast.success("Revision copied") }}
                      css={{ fontFamily: theme.font.mono, fontSize: 12 }}
                      data-testid="agent-revision"
                    >
                      <Tooltip title={agent.resource.status.latestSuccessfulRevision}>
                        <span>
                          {agent.resource.status.latestSuccessfulRevision.length > 12
                            ? `${agent.resource.status.latestSuccessfulRevision.slice(0, 12)}…`
                            : agent.resource.status.latestSuccessfulRevision}
                        </span>
                      </Tooltip>
                    </Text>
                  ) : (
                    <span>None yet</span>
                  )}
                </MetaField>
              ) : null}
            </div>
        </header>

        {agentMissing ? (
          <Alert
            type="warning"
            showIcon
            title="This Agent does not exist"
            description={`No Agent ${name ?? ""} was found in ${namespace ?? "that namespace"}. Existing conversations keep running — an instance runs from the revision it was built against — but no new ones can be started and this page has nothing to describe.`}
            data-testid="agent-template-missing"
            action={
              <Link to={paths.agents}>
                <Button size="small">All agents</Button>
              </Link>
            }
          />
        ) : definition.error ? (
          <Alert
            type="error"
            showIcon
            title="Could not load this Agent"
            description={definition.error.message}
            data-testid="agent-template-error"
            action={
              <Button size="small" onClick={() => void definition.refresh()}>
                Try again
              </Button>
            }
          />
        ) : null}

        {blockedReason ? (
          <Alert
            type="warning"
            showIcon
            data-testid="agent-cannot-start"
            data-blocked-reason={blockedReason}
            title="No new conversation can be started with this agent"
            // The controller's own words: an Agent with no successful revision answers
            // FailedPrecondition, and naming the reason is what tells a reader whether
            // to wait or to go and look at the template.
            description={blockedReason}
          />
        ) : null}

        {updateFailedReason ? (
          <Alert
            type="warning"
            showIcon
            data-testid="agent-update-failed"
            data-update-failed-reason={updateFailedReason}
            title="The latest change to this agent failed. Conversations still use the last good revision."
            // Nothing is blocked here, because conversations keep the last good revision, so
            // the status tag's tooltip was the only place this showed up. The message is
            // the controller's Ready condition, which is already redacted for status.
            description={updateFailedReason}
          />
        ) : null}

        {conversations.error ? (
          <Alert
            type="error"
            showIcon
            title="Could not load this agent's conversations"
            description={conversations.error.message}
            data-testid="conversations-error"
            action={
              <Button size="small" onClick={() => void conversations.refresh()}>
                Try again
              </Button>
            }
          />
        ) : null}

        {/* The wide read is authorised separately from the list and the controller
            refuses the request outright when it is not allowed, rather than quietly
            narrowing it. Answering with the reader's own conversations and saying so
            is better than answering with nothing — but it must be said, or a partial
            list reads as the whole one. */}
        {conversations.data?.widerReadRefused && !ownOnly ? (
          <Alert
            type="info"
            showIcon
            title="Showing only the conversations you started"
            description={`Reading everyone's conversations is authorised separately from the list, and that request was refused: ${conversations.data.widerReadRefused}`}
            data-testid="conversations-own-only"
          />
        ) : null}

        <Tabs
          data-testid="agent-activity-tabs"
          activeKey={activeTab}
          onChange={setTab}
          items={mergeAgentPageTabs([
            { order: coreTabOrder("overview"), tab: {
              key: "overview",
              label: "Overview",
              icon: <LayoutDashboard size={14} aria-hidden />,
              children: agent ? (
                <AgentStructure key={`${agent.namespace}/${agent.name}`} agent={agent} />
              ) : definition.isLoading ? (
                <AgentStructureSkeleton />
              ) : null,
            } },
            { order: coreTabOrder("conversations"), tab: {
              key: "conversations",
              label: conversations.data ? `Conversations (${rows.length})` : "Conversations",
              icon: <MessagesSquare size={14} aria-hidden />,
              children: (
                <Space orientation="vertical" size="middle" css={{ display: "flex" }}>

                <FilterBar
                  testId="conversations-filters"
                  view={view}
                  search={{
                    label: "Search conversations by name, id or who started them",
                    placeholder: "Search conversations",
                  }}
                  filters={[
                    {
                      id: "state",
                      label: "State",
                      allLabel: "Any state",
                      options: stateOptions,
                      minWidth: 180,
                    },
                  ]}
                  afterFilters={
                    othersCount > 0 || conversations.data?.widerReadRefused ? (
                      <label css={{ display: "inline-flex", alignItems: "center", gap: theme.space(2), cursor: "pointer", whiteSpace: "nowrap" }}>
                        <Switch
                          size="small"
                          checked={ownOnly}
                          onChange={setOwnOnly}
                          data-testid="conversations-own-only-toggle"
                        />
                        Show only your conversations
                      </label>
                    ) : null
                  }
                  trailing={
                    !conversations.error && !conversations.isLoading ? (
                      <Text
                        data-testid="conversations-summary"
                        css={{ color: theme.color.textMuted }}
                      >
                        {filtered.length} of {rows.length}{" "}
                        {rows.length === 1 ? "conversation" : "conversations"}
                      </Text>
                    ) : null
                  }
                />

                {othersCount > 0 && !ownOnly ? (
                  <Alert
                    type="info"
                    showIcon
                    data-testid="conversations-others-note"
                    title={`${othersCount} of these ${othersCount === 1 ? "conversation was" : "conversations were"} started by somebody else`}
                    description="They are listed because this is a shared agent and hiding them would understate what it is doing. They cannot be opened, renamed or deleted from here: the controller reads an instance as its creator, so it answers “not found” to anybody else. A share link from the person who started one is the only other way in."
                  />
                ) : null}

                {/* Always drawn once there are rows, so ticking one moves nothing below it.
                    One tri-state box, as in the rail: "Select all", then the count. */}
                {!conversations.error && rows.length > 0 ? (
                  <div
                    data-testid="conversations-bulk-bar"
                    css={{
                      display: "flex",
                      alignItems: "center",
                      gap: theme.space(3),
                      minHeight: 32,
                      flexWrap: "wrap",
                    }}
                  >
                    <Checkbox
                      checked={allSelected}
                      indeterminate={selection.length > 0 && !allSelected}
                      disabled={selectableIds.length === 0}
                      onChange={() => setSelectedIds(allSelected ? [] : selectableIds)}
                      data-testid="conversations-select-all"
                      css={checkboxStyles(theme)}
                    >
                      <Text data-testid="conversations-selection-count" css={{ color: theme.color.textMuted }}>
                        {selection.length > 0 ? `${selection.length} selected` : "Select all"}
                      </Text>
                    </Checkbox>
                    {selection.length > 0 ? (
                      <DeleteResourceButton
                        kind="conversations"
                        name={`${selection.length} selected`}
                        label="Delete selected"
                        outlined
                        disabled={isBulkDeleting}
                        forceLabel="Stop active turns and delete"
                        onDelete={deleteSelected}
                        onDeleted={() => undefined}
                        description="Everything said in them goes too, and none of it can be recovered. The workers they hold are released."
                      />
                    ) : null}
                    <label css={{ display: "inline-flex", alignItems: "center", gap: theme.space(2), marginInlineStart: "auto", color: theme.color.textMuted }}>
                      Rows per page
                      <Select
                        size="small"
                        value={showAll ? "all" : String(pageSize)}
                        onChange={setPageSize}
                        data-testid="conversations-page-size"
                        popupMatchSelectWidth={false}
                        options={[
                          ...PAGE_SIZES.map((size) => ({ value: String(size), label: String(size) })),
                          // "All" only once the rows run past one page, or while it is chosen.
                          ...(showAll || filtered.length > pageSize ? [{ value: "all", label: "Show all" }] : []),
                        ]}
                      />
                    </label>
                  </div>
                ) : null}

                <Table<AgentInstance>
                  data-testid="conversations-table"
                  scroll={{ x: "max-content" }}
                  /* A bigger target than antd's default 16px box.

                     The row is selected by hitting a square barely larger than the tick drawn
                     inside it, which is a miss more often than it should be — and the cell
                     around it is already the width of a column, so the space costs nothing.
                     The padding is on the wrapper rather than the box, so the clickable area
                     grows without the tick itself changing size. */
                  css={{
                    "& .ant-table-selection-column .ant-checkbox-wrapper": {
                      padding: theme.space(2),
                      margin: `-${theme.space(2)}`,
                    },
                    "& .ant-table-selection-column .ant-checkbox .ant-checkbox-inner": {
                      width: 18,
                      height: 18,
                    },
                  }}
                  rowSelection={{
                    selectedRowKeys: selection,
                    // The bar above holds select all, across every page.
                    hideSelectAll: true,
                    // Kept across pages: antd's `onChange` reports only the rows it knows.
                    preserveSelectedRowKeys: true,
                    onChange: (keys) => setSelectedIds(keys.map(String)),
                    // Somebody else's conversation cannot be deleted from here, so it cannot be
                    // ticked either — a checkbox that leads to a refusal is worse than none.
                    getCheckboxProps: (row) => ({
                      disabled: !(openableIds?.has(row.id) ?? true),
                    }),
                  }}
                  rowKey={(row) => row.id}
                  columns={columns}
                  dataSource={conversations.error ? [] : filtered}
                  loading={conversations.isLoading}
                  onChange={listTableChange<AgentInstance>(view)}
                  pagination={paginationFor(view, filtered.length, pageSize)}
                  locale={{
                    emptyText: conversations.error
                      ? " "
                      : view.isNarrowed
                        ? "No conversations match those filters."
                        : conversations.data
                          ? "No conversations with this agent yet. Start one with “New conversation”."
                          : " ",
                  }}
                  onRow={(row) => (openableIds === undefined || openableIds.has(row.id) ? linkRow() : {})}
                />

                {renaming ? (
                  <RenameConversationDialog instance={renaming} onClose={() => setRenaming(undefined)} />
                ) : null}
                </Space>
              ),
            } },
            { order: coreTabOrder("schedules"), tab: {
              key: "schedules",
              label: schedules.rows ? `Schedules (${schedules.rows.length})` : "Schedules",
              icon: <resourceIcons.schedule size={14} aria-hidden />,
              children:
                namespace && name ? <AgentSchedules agent={{ namespace, name }} /> : null,
            } },
          ], extensionTabs.map(({ key, order, label, icon, Component }) => ({ order, tab: {
            key,
            label,
            icon,
            // A crashing contribution empties its own tab, not the whole page.
            children: agent ? (
              <SlotErrorBoundary key={`${agent.namespace}/${agent.name}`}>
                <Component agent={agent} />
              </SlotErrorBoundary>
            ) : definition.isLoading ? (
              <AgentStructureSkeleton />
            ) : null,
          } })))}
        />
      </Space>
      </div>
    </PageFrame>
  );
}
