import { Alert, Button, Table, Tag, Tooltip, Typography } from "antd";
import { useTheme } from "@emotion/react";
import { Plus } from "lucide-react";
import { Link } from "react-router-dom";
import { timestampDate, type Timestamp } from "@bufbuild/protobuf/wkt";
import { invoke } from "@/api/operations";
import { useInvalidateScheduledRuns } from "@/api/hooks/useInvalidateScheduledRuns";
import { linkRow } from "@/components/table/rowClick";
import { RowLink } from "@/components/table/RowLink";
import { RowActionsMenu } from "@/components/table/RowActionsMenu";
import { actionsColumnTitle } from "@/components/table/actionsColumnTitle";
import { copyIdPath } from "@/components/table/copyFrom";
import { localZoneName, scheduleDescription } from "@/components/scheduled-runs/scheduleTiming";
import { ScheduleZone } from "@/components/scheduled-runs/ScheduleZone";
import { buildPath, paths } from "@/router/routes";
import type { ScheduledRun } from "@/generated/kagent/api/v1/scheduled_runs_pb";
import type { ScheduledAgentRef } from "./scheduleTargets";
import { useAgentSchedules } from "./useAgentSchedules";

const { Text } = Typography;

function time(value: Timestamp | undefined) {
  return value ? timestampDate(value).toLocaleString() : "—";
}

/**
 * The schedules that run this agent, as a table styled like the conversations tab.
 *
 * Every occurrence starts a fresh conversation, so an agent with a schedule is doing
 * work nobody in its conversation list asked for by hand.
 */
export function AgentSchedules({ agent }: { agent: ScheduledAgentRef }) {
  const theme = useTheme();
  const invalidate = useInvalidateScheduledRuns();
  const { schedules, rows = [] } = useAgentSchedules(agent);

  if (schedules.error) {
    // A failed read is not an empty list: the create action and the "none yet"
    // wording are both withheld, because neither is known to be true.
    return (
      <div data-testid="agent-schedules">
        <Alert
          type="error"
          showIcon
          title="Could not load this agent's schedules"
          description={schedules.error.message}
          data-testid="agent-schedules-error"
          action={
            <Button size="small" onClick={() => void schedules.refresh()}>
              Try again
            </Button>
          }
        />
      </div>
    );
  }

  if (!schedules.isLoading && rows.length === 0) {
    return (
      <div
        data-testid="agent-schedules"
        css={{ display: "flex", flexWrap: "wrap", alignItems: "center", gap: theme.space(3) }}
      >
        <Text data-testid="agent-schedules-empty" css={{ color: theme.color.textMuted }}>
          Nothing runs this agent on a schedule yet.
        </Text>
        {/* Filled, not outlined: a default button's pressed ink comes from
            `colorPrimary`, a fill colour, and measured 1.7:1 on the dark theme. A
            primary button changes its fill and keeps `textOnPrimary` in every state. */}
        <Link to={paths.scheduledRunNew} data-testid="agent-schedules-create">
          <Button type="primary" size="small" icon={<Plus size={14} />}>
            New schedule
          </Button>
        </Link>
      </div>
    );
  }

  return (
    <div data-testid="agent-schedules">
      <Table<ScheduledRun>
        data-testid="agent-schedules-list"
        rowKey="id"
        loading={schedules.isLoading}
        pagination={false}
        scroll={{ x: "max-content" }}
        dataSource={rows}
        onRow={() => linkRow()}
        columns={[
          {
            title: "Name",
            key: "name",
            render: (_, row) => (
              <RowLink
                to={buildPath(paths.scheduledRun, { id: row.id })}
                data-testid={`agent-schedule-link-${row.id}`}
              >
                {row.config?.name || row.id}
              </RowLink>
            ),
          },
          {
            title: "Schedule",
            key: "schedule",
            render: (_, row) =>
              row.config ? (
                <>
                  {scheduleDescription(row.config.schedule)}
                  <ScheduleZone timeZone={row.config.timeZone} />
                </>
              ) : (
                "—"
              ),
          },
          {
            title: "Status",
            key: "status",
            render: (_, row) =>
              row.config?.paused ? <Tag color="warning">Paused</Tag> : <Tag color="success">Active</Tag>,
          },
          {
            title: `Next run (${localZoneName()})`,
            key: "next",
            onHeaderCell: () => ({ style: { whiteSpace: "nowrap" } }),
            render: (_, row) => <span css={{ whiteSpace: "nowrap" }}>{time(row.nextExecutionTime)}</span>,
          },
          {
            title: "Prompt",
            key: "prompt",
            render: (_, row) =>
              row.config?.prompt ? (
                <Tooltip title={row.config.prompt}>
                  <Text css={{ display: "block", maxWidth: 280, color: theme.color.textMuted }} ellipsis>
                    {row.config.prompt}
                  </Text>
                </Tooltip>
              ) : (
                "—"
              ),
          },
          {
            title: actionsColumnTitle,
            key: "actions",
            width: 64,
            align: "center",
            render: (_, row) => (
              <RowActionsMenu
                kind="schedule"
                name={row.id}
                label={row.config?.name || row.id}
                editTo={buildPath(paths.scheduledRunEdit, { id: row.id })}
                copyTo={copyIdPath(paths.scheduledRunNew, row.id)}
                remove={{
                  description: "Stops future executions. Accepted executions continue; history and conversations are retained.",
                  onDelete: async () => {
                    await invoke("scheduledRuns.delete", { scheduledRunId: row.id });
                  },
                  onDeleted: invalidate,
                }}
              />
            ),
          },
        ]}
      />
    </div>
  );
}
