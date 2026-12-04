import { Alert, Skeleton } from "antd";
import { useNavigate, useSearchParams } from "react-router-dom";
import { invoke } from "@/api/operations";
import { useApiResource } from "@/api/hooks/useApiResource";
import { BackLink } from "@/components/form/BackLink";
import { PageFrame } from "@/components/Structure/PageFrame";
import { ScheduledRunForm } from "@/components/scheduled-runs/ScheduledRunForm";
import { buildPath, paths } from "@/router/routes";

/**
 * Create a schedule, blank or as a copy of `?from=<schedule id>`.
 *
 * The fields live in `ScheduledRunForm`, shared with the edit page. This page owns
 * only where the reader goes afterwards: the new schedule, which is the one thing a
 * reader wants next — its cadence, its next firing, and a Run button.
 */
export function ScheduledRunNewPage() {
  const navigate = useNavigate();
  const from = useSearchParams()[0].get("from") || undefined;
  const source = useApiResource(from ? ["scheduledRuns.get", from] : null, () =>
    invoke("scheduledRuns.get", { scheduledRunId: from ?? "" }),
  );
  const copyOf = source.data?.scheduledRun;
  const waiting = Boolean(from) && !source.error && !source.data;

  return (
    <>
      <BackLink to={paths.scheduledRuns} resource="Schedules" />
      <PageFrame
        title="Create schedule"
        description="Run an agent automatically. Each execution starts a new conversation."
      >
        {/* A source that cannot be read still leaves a blank form to fill in. */}
        {from && source.error ? (
          <Alert type="error" showIcon css={{ marginBottom: 16 }} data-testid="schedule-copy"
            title="Could not load the schedule to copy" description={`${source.error.message} Starting from a blank form.`} />
        ) : null}
        {waiting ? (
          <Skeleton active paragraph={{ rows: 8 }} />
        ) : (
          <ScheduledRunForm
            // Remounts if the copy loads after a failed first read, so it is still applied.
            key={`${from ?? "new"}:${copyOf ? "copy" : "blank"}`}
            copyOf={copyOf}
            cancelTo={paths.scheduledRuns}
            onSaved={(saved) => void navigate(buildPath(paths.scheduledRun, { id: saved.id }))}
          />
        )}
      </PageFrame>
    </>
  );
}
