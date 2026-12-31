import { useTheme } from "@emotion/react";
import { useMemo, useState } from "react";
import { Alert, Button, Descriptions, Space, Table, Tag, Tooltip, Typography } from "antd";
import { formatDistanceToNow } from "date-fns";
import { DataPill } from "@/components/form/DataPill";
import { CalendarClock, ChevronsDownUp, Copy, ChevronsUpDown, ExternalLink, Globe, Pause, Pencil, Play, Plus } from "lucide-react";
import { Link, useNavigate, useParams, useSearchParams } from "react-router-dom";
import { timestampDate, type Timestamp } from "@bufbuild/protobuf/wkt";
import { invoke } from "@/api/operations";
import { randomId } from "@/api/randomId";
import { useApiResource } from "@/api/hooks/useApiResource";
import { useInvalidateScheduledRuns } from "@/api/hooks/useInvalidateScheduledRuns";
import { PageFrame } from "@/components/Structure/PageFrame";
import { ReturnBackLink } from "@/components/form/BackLink";
import { durationLabel } from "@/components/form/duration";
import { DEFAULT_TIMEOUT_SECONDS } from "@/components/scheduled-runs/scheduleDraft";
import { useGoBack } from "@/router/backLink";
import { RefreshButton } from "@/components/table/RefreshButton";
import { SearchInput } from "@/components/table/SearchInput";
import { FilterBar } from "@/components/table/FilterBar";
import { useListView } from "@/components/table/useListView";
import { byText, listTableChange, matchesQuery, sortOrderFor } from "@/components/table/listTable";
import { PageControls, usePageStack } from "@/components/table/PageControls";
import { DeleteResourceButton } from "@/components/table/DeleteResourceButton";
import { clickableRow, linkRow, useExpandedRows } from "@/components/table/rowClick";
import { RowActionsMenu } from "@/components/table/RowActionsMenu";
import { actionsColumnTitle } from "@/components/table/actionsColumnTitle";
import { RowLink } from "@/components/table/RowLink";
import { copyIdPath } from "@/components/table/copyFrom";
import { scheduleDescription, zoneAbbreviation } from "@/components/scheduled-runs/scheduleTiming";
import { ScheduleZone } from "@/components/scheduled-runs/ScheduleZone";
import { linkStyles } from "@/components/common/linkStyles";
import { visuallyHidden } from "@/theme/visuallyHidden";
import { buildPath, paths } from "@/router/routes";
import { useUrlStateWriter } from "@/router/useUrlState";
import { ScheduledRunExecutionState, type ScheduledRun, type ScheduledRunExecution } from "@/generated/kagent/api/v1/scheduled_runs_pb";

/** Locale order, no seconds: "Jan 1, 2027, 1:00 AM" in en-US. */
function exactTime(date: Date) {
  return date.toLocaleString(undefined, { dateStyle: "medium", timeStyle: "short" });
}

function time(value: Timestamp | undefined) {
  return value ? exactTime(timestampDate(value)) : "—";
}

/** "in 3 days", with the exact local time on hover, as the other lists show times. */
function RelativeTime({ value }: { value: Timestamp | undefined }) {
  if (!value) return <>—</>;
  const date = timestampDate(value);
  return <Tooltip title={exactTime(date)}>
    <span css={{ whiteSpace: "nowrap" }}>{formatDistanceToNow(date, { addSuffix: true })}</span>
  </Tooltip>;
}

/** The cadence in words, with the cron it came from on hover. */
function ScheduleText({ cron, truncate }: { cron: string; truncate?: boolean }) {
  const theme = useTheme();
  const description = scheduleDescription(cron);
  const raw = description === `Custom: ${cron}`;
  const code = <code css={{ fontFamily: theme.font.mono }}>{cron}</code>;
  return <Tooltip title={raw ? code : <>{description}<br />{code}</>}>
    <span css={truncate ? { display: "block", maxWidth: 240, overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap" } : undefined}>
      {raw ? <>Custom: {code}</> : description}
    </span>
  </Tooltip>;
}

const FILTER_IDS: readonly string[] = ["ns", "status"];

const statusLabel = (row: ScheduledRun) => row.deletedAt ? "Deleted" : row.config?.paused ? "Paused" : "Active";
const nextMillis = (row: ScheduledRun) => row.nextExecutionTime ? timestampDate(row.nextExecutionTime).getTime() : Infinity;

export function ScheduledRunsPage() {
  const theme = useTheme();
  const invalidate = useInvalidateScheduledRuns();
  const view = useListView(FILTER_IDS);
  const page = usePageStack("schedules", "pages");
  // The RPC takes a page and no filter, so search covers the loaded page only.
  const runs = useApiResource(["scheduledRuns.list", page.current],
    () => invoke("scheduledRuns.list", { page: { limit: 100, pageToken: page.current } }), { refreshInterval: 10000 });

  const scheduledRuns = useMemo(() => runs.data?.scheduledRuns ?? [], [runs.data]);
  const hasNext = Boolean(runs.data?.page?.nextPageToken);
  const paged = hasNext || page.canGoBack;
  // Columns sort only when one page holds every schedule; sorting part of a list misleads.
  const sortBy = (key: string, sorter: (a: ScheduledRun, b: ScheduledRun) => number) =>
    paged ? {} : { sorter, sortOrder: sortOrderFor(view, key) };

  const namespaceOptions = useMemo(
    () => [...new Set(scheduledRuns.map((row) => row.agent?.namespace ?? ""))].filter(Boolean).sort().map((value) => ({ value })),
    [scheduledRuns],
  );
  const selectedNamespaces = view.selected("ns");
  const selectedStatuses = view.selected("status");
  const filtered = useMemo(() => scheduledRuns.filter((row) =>
    (selectedNamespaces.length === 0 || selectedNamespaces.includes(row.agent?.namespace ?? "")) &&
    (selectedStatuses.length === 0 || selectedStatuses.includes(statusLabel(row))) &&
    matchesQuery(view.query, [row.config?.name, row.agent?.name, row.agent?.namespace,
      row.config ? scheduleDescription(row.config.schedule) : undefined, row.config?.schedule, row.config?.timeZone || "UTC", zoneAbbreviation(row.config?.timeZone || "UTC")]),
  ), [scheduledRuns, selectedNamespaces, selectedStatuses, view.query]);

  return <PageFrame title="Schedules" icon={CalendarClock} description="Run an agent automatically. Each execution starts a new conversation, or continues the one its schedule targets."
    actions={<Space size={8}>
      <Link to={paths.scheduledRunNew}>
        <Button type="primary" icon={<Plus size={14} />} data-testid="schedules-new">New schedule</Button>
      </Link>
      <RefreshButton onRefresh={runs.refresh} what="Schedules" loading={runs.isValidating} iconOnly /></Space>}>
    <Space orientation="vertical" css={{ display: "flex", ...linkStyles(theme) }} size="middle">
      {runs.error && <Alert data-testid="schedules-error" type="error" showIcon title="Could not load schedules" description={runs.error.message} />}
      <FilterBar testId="schedules-filters" view={view}
        search={{ label: "Search schedules", placeholder: "Search names, agents and schedules" }}
        filters={[
          { id: "ns", label: "Namespace", allLabel: "All namespaces", options: namespaceOptions },
          { id: "status", label: "Status", allLabel: "Any status", options: [{ value: "Active" }, { value: "Paused" }] },
        ]}
        trailing={!runs.error && !runs.isLoading
          ? <Typography.Text data-testid="schedules-summary" css={{ color: theme.color.textMuted }}>
            {paged ? `${filtered.length} on this page`
              : `${filtered.length} of ${scheduledRuns.length} ${scheduledRuns.length === 1 ? "schedule" : "schedules"}`}
          </Typography.Text> : null} />
      {/* The width floor is what the columns need, and an empty table has no columns to
          fit — so reserving it left the empty state with a horizontal scrollbar under it
          and nothing to scroll to. */}
      <Table<ScheduledRun> rowKey="id" loading={runs.isLoading} pagination={false}
        scroll={filtered.length > 0 ? { x: "max-content" } : undefined}
        data-testid="schedules-table"
        onChange={listTableChange<ScheduledRun>(view)}
        dataSource={runs.error ? [] : filtered} locale={{ emptyText: runs.error
          ? <span data-testid="schedules-unavailable">Schedules unavailable</span>
          : view.isNarrowed && scheduledRuns.length > 0
            ? <span data-testid="schedules-no-match">No schedules match those filters.</span>
            : <span data-testid="schedules-empty">No schedules were found.</span> }} columns={[
          { title: "Name", key: "name", ...sortBy("name", byText<ScheduledRun>((row) => row.config?.name || row.id)),
            render: (_, row) => <RowLink data-testid={`schedule-link-${row.config?.name || row.id}`}
              to={buildPath(paths.scheduledRun, { id: row.id })}>{row.config?.name || row.id}</RowLink> },
          { title: "Agent", key: "agent", ...sortBy("agent", byText<ScheduledRun>((row) => row.agent?.name ?? "")),
            render: (_, row) => row.agent?.name || "—" },
          { title: "Namespace", key: "namespace", ...sortBy("namespace", byText<ScheduledRun>((row) => row.agent?.namespace ?? "")),
            render: (_, row) => row.agent?.namespace || "—" },
          { title: "Schedule", key: "schedule",
            render: (_, row) => row.config ? <>
              <ScheduleText cron={row.config.schedule} truncate />
              <ScheduleZone timeZone={row.config.timeZone} />
            </> : "—" },
          { title: "Status", key: "status", ...sortBy("status", byText<ScheduledRun>(statusLabel)),
            render: (_, row) => scheduleStatusTag(row) },
          { title: "Next execution", key: "next", ...sortBy("next", (a, b) => nextMillis(a) - nextMillis(b)),
            render: (_, row) => <RelativeTime value={row.nextExecutionTime} /> },
          // Last and untitled, as on every other list: a row's actions belong at the
          // end of it, past the data they act on.
          { title: actionsColumnTitle, key: "actions", width: 64, align: "center", render: (_, row) => (
            <RowActionsMenu kind="schedule" name={row.config?.name || row.id}
              editTo={buildPath(paths.scheduledRunEdit, { id: row.id })}
              copyTo={copyIdPath(paths.scheduledRunNew, row.id)}
              remove={{
                description: "Stops future executions. Accepted executions continue; history and conversations are retained.",
                onDelete: async () => { await invoke("scheduledRuns.delete", { scheduledRunId: row.id }); },
                onDeleted: invalidate,
              }} />
          ) },
        ]}
        onRow={() => linkRow()} />
      <PageControls testId="schedules-pages" page={page} hasNext={hasNext}
        onNext={() => page.next(runs.data?.page?.nextPageToken ?? "")} onBack={page.back} isLoading={runs.isLoading} />
    </Space>
  </PageFrame>;
}

export function ScheduledRunPage() {
  const { id } = useParams();
  // Remount action and pagination state when navigating between schedules.
  return id ? <ScheduledRunDetails key={id} id={id} /> : <Alert type="error" title="Missing schedule ID" />;
}

function ScheduledRunDetails({ id }: { id: string }) {
  const theme = useTheme();
  const invalidate = useInvalidateScheduledRuns();
  const navigate = useNavigate();
  const back = useGoBack({ to: paths.scheduledRuns, label: "Schedules" });
  // Which action is in flight, so only that button spins.
  const [busy, setBusy] = useState<"pause" | "trigger">();
  const [actionError, setActionError] = useState<string>();
  const [notice, setNotice] = useState<string>();
  const [triggerRequestId, setTriggerRequestId] = useState<string>();
  const page = usePageStack(id, "pages");
  /* Search in the address, like a list's filters: it describes which rows are being
     looked at, so a reload and a shared link should agree. Typing resets the page,
     because a cursor from the unfiltered list means nothing once narrowed. */
  const [searchParams] = useSearchParams();
  const write = useUrlStateWriter();
  const query = searchParams.get("q") ?? "";
  const setQuery = (next: string) => write({ q: next || null, pages: null });
  const run = useApiResource(["scheduledRuns.get", id], () => invoke("scheduledRuns.get", { scheduledRunId: id }), { refreshInterval: 10000 });
  const history = useApiResource(["scheduledRuns.executions", id, page.current],
    () => invoke("scheduledRuns.executions", { scheduledRunId: id, page: { limit: 25, pageToken: page.current } }), { refreshInterval: 5000 });
  const schedule = run.data?.scheduledRun;
  const sharedSession = Boolean(schedule?.sessionId);
  const config = schedule?.config;
  const disabled = !!busy || !!run.error || !!schedule?.deletedAt;

  const executions = useMemo(() => history.data?.executions ?? [], [history.data]);
  const { rows, revealed } = useMemo(() => searchExecutions(executions, query, sharedSession), [executions, query, sharedSession]);
  /* Seeded with what the search matched out of sight, so the reader can see why a row
     came back — and can still close it. */
  const expanded = useExpandedRows({ keys: revealed, when: query });

  const visibleKeys = rows.map((row) => row.id);

  async function refresh() {
    await Promise.all([run.refresh(), history.refresh()]);
  }

  async function act(operation: "pause" | "trigger") {
    if (!schedule || !config) return;
    setBusy(operation);
    setActionError(undefined);
    setNotice(undefined);
    try {
      if (operation === "pause") {
        await invoke("scheduledRuns.update", { scheduledRunId: id, etag: schedule.etag, config: { ...config, paused: !config.paused } });
      } else {
        // Retained across a failed retry so it cannot queue a second execution.
        const requestId = triggerRequestId ?? randomId();
        setTriggerRequestId(requestId);
        await invoke("scheduledRuns.trigger", { scheduledRunId: id, requestId });
        setTriggerRequestId(undefined);
        page.reset();
        setNotice(schedule.sessionId
          ? "Execution queued. It runs in the schedule's conversation after any earlier executions."
          : "Execution queued. A new conversation will appear when the agent starts.");
      }
    } catch (cause) {
      setActionError(cause instanceof Error ? cause.message : String(cause));
    } finally {
      // A failed refresh must not turn an accepted trigger into a retry.
      try { await refresh(); } catch (cause) {
        setActionError((previous) => previous ?? `Could not refresh: ${cause instanceof Error ? cause.message : String(cause)}`);
      }
      setBusy(undefined);
    }
  }

  /* Top right, not under the description list: there Run sat below the fold on any
     schedule with a few firings. Ordered leaving-to-doing, with the filled Run last
     before Refresh, and Delete not beside it at all. */
  const controls = <div css={{ display: "flex", flexWrap: "wrap", gap: theme.space(2), justifyContent: "flex-end" }}>
    {schedule && <Link to={copyIdPath(paths.scheduledRunNew, id)}>
      <Button data-testid="schedule-copy" icon={<Copy size={14} />}>New schedule from this</Button></Link>}
    <Button data-testid="schedule-edit" icon={<Pencil size={14} />} disabled={disabled}
      onClick={() => void navigate(buildPath(paths.scheduledRunEdit, { id }))}>Edit</Button>
    {/* One control, two labels: it is the same toggle whichever way it reads, so a
        spec drives it by id and asserts the label rather than hunting for one. */}
    <Button data-testid="schedule-pause" icon={config?.paused ? <Play size={14} /> : <Pause size={14} />} disabled={disabled || !config} loading={busy === "pause"}
      onClick={() => void act("pause")}>{config?.paused ? "Resume" : "Pause"}</Button>
    <Button data-testid="schedule-run" type="primary" icon={<Play size={14} />} disabled={disabled || !config} loading={busy === "trigger"}
      onClick={() => void act("trigger")}>Run</Button>
    <RefreshButton onRefresh={refresh} what="Schedule" loading={run.isValidating || history.isValidating} iconOnly />
  </div>;

  /* Its own header: `PageFrame` holds actions at a fixed width, which squeezed this
     title to a letter per line once there were six of them. */
  return <PageFrame>
    <div css={{ display: "flex", flexWrap: "wrap", alignItems: "flex-start",
      justifyContent: "space-between", gap: theme.space(4), marginBottom: theme.space(6) }}>
      <div css={{ flex: "1 1 320px", minWidth: 0 }}>
        <ReturnBackLink back={back} testId="schedule-back" />
        <Typography.Title level={2} css={{ margin: 0, display: "flex", alignItems: "center", gap: theme.space(3) }} data-testid="page-title">
          <CalendarClock size={24} aria-hidden css={{ flexShrink: 0, color: theme.color.textMuted }} />
          {config?.name ? <><span css={visuallyHidden}>Schedule: </span>{config.name}</> : "Schedule"}
        </Typography.Title>
        {/* What the schedule is, in one line under its name: whether it is running,
            how often, and in whose clock. The rest is in the list below. */}
        {schedule && config && <Space size={8} wrap data-testid="schedule-meta" css={{ marginTop: theme.space(2) }}>
          {scheduleStatusTag(schedule)}
          <DataPill>
            <CalendarClock size={12} aria-hidden /> <ScheduleText cron={config.schedule} />
          </DataPill>
          <DataPill>
            <Globe size={12} aria-hidden /> {config.timeZone || "UTC"}
          </DataPill>
        </Space>}
      </div>
      {controls}
    </div>
    <Space orientation="vertical" size="middle" css={{ display: "flex", ...linkStyles(theme) }}>
      {run.error && <Alert type="error" showIcon title="Could not load schedule" description={run.error.message} />}
      {actionError && <Alert type="error" showIcon title="Schedule action failed" description={actionError} />}
      {notice && <Alert type="success" showIcon title={notice} />}
      {schedule?.deletedAt && <Alert data-testid="schedule-deleted-note" type="info" showIcon title="This schedule was deleted. Its execution history is retained." />}
      {schedule && config && <Descriptions data-testid="schedule-detail" bordered column={{ xs: 1, sm: 2 }} items={[
        { key: "agent", label: "Agent", children: schedule.agent
          ? <Link to={buildPath(paths.agent, { namespace: schedule.agent.namespace, name: schedule.agent.name })}>
            {schedule.agent.namespace}/{schedule.agent.name}</Link> : "—" },
        ...(schedule.sessionId ? [{ key: "conversation", label: "Conversation", children:
          <Link data-testid="schedule-conversation" to={buildPath(paths.agentConversation, { id: schedule.sessionId })}>Open conversation</Link> }] : []),
        { key: "next", label: "Next execution", children: <RelativeTime value={schedule.nextExecutionTime} /> },
        { key: "created", label: "Created", children: time(schedule.createdAt) },
        { key: "timeout", label: "Execution timeout", children: durationLabel(config.executionTimeout
          ? Number(config.executionTimeout.seconds) + config.executionTimeout.nanos / 1e9 : DEFAULT_TIMEOUT_SECONDS) },
        { key: "prompt", label: "Prompt", span: 2, children: <Typography.Paragraph css={{ whiteSpace: "pre-wrap", margin: 0 }}>{config.prompt}</Typography.Paragraph> },
      ]} />}
      <Typography.Title level={3}>Execution history</Typography.Title>
      <Typography.Text css={{ color: theme.color.textMuted }}>Times are shown in your local time zone.</Typography.Text>
      <div css={{ display: "flex", flexWrap: "wrap", gap: theme.space(2), alignItems: "center" }}>
        <SearchInput value={query} onChange={setQuery} testId="history-search"
          label="Search execution history" placeholder="Search the history…" />
        <Button data-testid="history-expand-all" disabled={visibleKeys.length === 0}
          icon={expanded.allExpanded(visibleKeys) ? <ChevronsDownUp size={14} /> : <ChevronsUpDown size={14} />}
          onClick={() => expanded.allExpanded(visibleKeys) ? expanded.collapseAll() : expanded.expandAll(visibleKeys)}>
          {expanded.allExpanded(visibleKeys) ? "Collapse all" : "Expand all"}
        </Button>
      </div>
      {history.error && <Alert data-testid="schedule-history-error" type="error" showIcon title="Could not load execution history" description={history.error.message} />}
      <Table<ScheduledRunExecution> rowKey="id" loading={history.isLoading} pagination={false} scroll={{ x: 800 }}
        data-testid="schedule-history"
        // Three different facts, and an id each. A search that matched nothing is not an
        // empty history, and neither is a failed read. Only the third names the page,
        // because only there does the scope explain the answer.
        dataSource={rows} locale={{ emptyText: history.error
          ? <span data-testid="schedule-history-unavailable">History unavailable</span>
          : executions.length === 0
            ? <span data-testid="schedule-history-empty">No executions yet</span>
            : <span data-testid="schedule-history-no-match">Nothing on this page of the history matches that search.</span> }} columns={[
          { title: "Created", key: "created", render: (_, row) => time(row.createdAt) },
          { title: "Trigger", key: "trigger", render: (_, row) => triggerLabel(row) },
          { title: "State", key: "state", render: (_, row) => <>
            {executionStateTag(row.state)}
            {waitingNote(row) && <Typography.Text data-testid="execution-waiting" type="secondary"
              css={{ display: "block", fontSize: 12 }}>{waitingNote(row)}</Typography.Text>}
          </> },
          { title: "Completed", key: "completed", render: (_, row) => time(row.completedAt) },
          { title: "Failure reason", key: "failureReason", render: (_, row) => failureReason(row) },
          { title: "Conversation", key: "conversation", render: (_, row) => conversationStarted(row, sharedSession)
            ? <Link data-testid="execution-conversation" to={buildPath(paths.agentConversation, { id: row.sessionId })}
              css={{ display: "inline-flex", alignItems: "center", gap: 4 }}>
              Open conversation<ExternalLink size={14} /></Link> : "Not started" },
        ]} expandable={{ expandedRowRender: (row) => <Descriptions data-testid="execution-detail" column={1} items={[
          { key: "prompt", label: "Prompt", children: <span css={{ whiteSpace: "pre-wrap" }}>{row.prompt}</span> },
          { key: "deadline", label: "Deadline", children: time(row.deadline) },
          { key: "task", label: "Original task", children: row.taskId || "Not assigned" },
        ]} />,
          // Controlled rather than `expandRowByClick`, so `clickableRow` can let the
          // row's conversation link navigate instead of unfolding the row.
          expandedRowKeys: expanded.keys, onExpand: (open, row) => expanded.set(row.id, open) }}
        onRow={(row) => clickableRow(() => expanded.toggle(row.id))} />
      <PageControls testId="schedule-history-pages" page={page} hasNext={Boolean(history.data?.page?.nextPageToken)}
        onNext={() => page.next(history.data?.page?.nextPageToken ?? "")} onBack={page.back} isLoading={history.isLoading} />
      {/* A sibling of Execution history, not a panel inside a red box. `DeleteResourceButton`
          is already `danger`, so the warning sits on the control that does the destroying;
          a tinted ground on top of that made the quietest thing on the page the loudest. */}
      <div data-testid="schedule-danger" css={{ display: "flex", flexDirection: "column",
        alignItems: "flex-start", gap: theme.space(3), marginTop: theme.space(4) }}>
        <Typography.Title level={3} css={{ margin: 0 }}>Danger zone</Typography.Title>
        {/* `textMuted`, not antd's `type="secondary"`: this theme never overrides that
            token and it measures 2.85:1 on the light page ground. */}
        <Typography.Text css={{ color: theme.color.textMuted }}>
          Deleting this schedule stops future executions. Accepted executions continue; history and conversations are retained.
        </Typography.Text>
        <DeleteResourceButton kind="schedule" name={config?.name || id} label="Delete schedule" outlined disabled={disabled}
          description="Stops future executions. Accepted executions continue; history and conversations are retained."
          onDelete={async () => { await invoke("scheduledRuns.delete", { scheduledRunId: id }); }}
          onDeleted={async () => { await invalidate(); await navigate(paths.scheduledRuns); }} />
      </div>
    </Space>
  </PageFrame>;
}

function scheduleStatusTag(schedule: ScheduledRun) {
  if (schedule.deletedAt) return <Tag>Deleted</Tag>;
  return schedule.config?.paused ? <Tag color="warning">Paused</Tag> : <Tag color="success">Active</Tag>;
}

function triggerLabel(execution: ScheduledRunExecution) {
  switch (execution.trigger.case) {
    case "scheduledTime": return `Scheduled: ${time(execution.trigger.value)}`;
    case "manualRequestId": return "Manual";
    default: return "Unknown";
  }
}

/* Split from the tag so search can match what the reader sees. Matching the enum name
   would leave "Timed out" finding nothing while the screen says exactly that. */
function executionStateLabel(state: ScheduledRunExecutionState) {
  switch (state) {
    case ScheduledRunExecutionState.PENDING: return "Pending";
    case ScheduledRunExecutionState.RUNNING: return "Running";
    case ScheduledRunExecutionState.SUCCEEDED: return "Succeeded";
    case ScheduledRunExecutionState.FAILED: return "Failed";
    case ScheduledRunExecutionState.TIMED_OUT: return "Timed out";
    default: return "Unknown";
  }
}

const STATE_COLOUR: Partial<Record<ScheduledRunExecutionState, string>> = {
  [ScheduledRunExecutionState.RUNNING]: "processing",
  [ScheduledRunExecutionState.SUCCEEDED]: "success",
  [ScheduledRunExecutionState.FAILED]: "error",
  [ScheduledRunExecutionState.TIMED_OUT]: "warning",
};

/* The label carries the state on its own; colour is a second channel, not the only one. */
function executionStateTag(state: ScheduledRunExecutionState) {
  return <Tag color={STATE_COLOUR[state]}>{executionStateLabel(state)}</Tag>;
}

/* The controller reports why an unfinished execution is still waiting in
   `failureReason`. Nothing has failed yet, so it reads as a note on the state. */
function waitingNote(row: ScheduledRunExecution) {
  return row.completedAt ? "" : row.failureReason;
}

function failureReason(row: ScheduledRunExecution) {
  return (row.completedAt && row.failureReason) || "—";
}

/* An execution of a schedule that targets a conversation is linked to it from
   the start, so only its task shows that the prompt reached the conversation. */
function conversationStarted(row: ScheduledRunExecution, sharedSession: boolean) {
  return row.sessionId !== "" && (!sharedSession || row.taskId !== "");
}

/** What a row shows in its columns, and what it shows only once unfolded. */
function executionText(row: ScheduledRunExecution, sharedSession: boolean) {
  return {
    /* Every value as it is rendered, not as it is stored: a timestamp through
       `toLocaleString` and a state through its label, so what is on screen is what
       matches. */
    columns: [time(row.createdAt), triggerLabel(row), executionStateLabel(row.state), waitingNote(row),
      time(row.completedAt), failureReason(row),
      conversationStarted(row, sharedSession) ? "Open conversation" : "Not started"].join(" ").toLowerCase(),
    panel: [row.prompt, time(row.deadline), row.taskId || "Not assigned"].join(" ").toLowerCase(),
  };
}

/**
 * The executions matching `query`, and which of them matched only out of sight.
 *
 * Page-scoped by necessity — the RPC takes a page and no filter — so this narrows what
 * is already loaded. `revealed` is what the caller unfolds: a row returned for a word
 * only its panel contains is a match the reader would otherwise have to guess at.
 */
function searchExecutions(executions: ScheduledRunExecution[], query: string, sharedSession: boolean) {
  const needle = query.trim().toLowerCase();
  if (!needle) return { rows: executions, revealed: [] as string[] };

  const rows: ScheduledRunExecution[] = [];
  const revealed: string[] = [];
  for (const row of executions) {
    const text = executionText(row, sharedSession);
    const inColumns = text.columns.includes(needle);
    if (!inColumns && !text.panel.includes(needle)) continue;
    rows.push(row);
    if (!inColumns) revealed.push(row.id);
  }
  return { rows, revealed };
}
