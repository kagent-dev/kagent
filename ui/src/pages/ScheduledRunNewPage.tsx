import { Skeleton } from "antd";
import { useNavigate, useSearchParams } from "react-router-dom";
import { isApiError, isNotFound } from "@/api/ApiError";
import { invoke } from "@/api/operations";
import { useApiResource } from "@/api/hooks/useApiResource";
import { BackLink } from "@/components/form/BackLink";
import { PageFrame } from "@/components/Structure/PageFrame";
import { resourceIcons } from "@/components/common/resourceIcons";
import { ScheduledRunForm } from "@/components/scheduled-runs/ScheduledRunForm";
import { CopyNotice } from "@/components/table/CopyNotice";
import { useMountedBlank } from "@/components/table/copyFrom";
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
  const [params] = useSearchParams();
  const from = params.get("from") || undefined;
  const source = useApiResource(from ? ["scheduledRuns.get", from] : null, () =>
    invoke("scheduledRuns.get", { scheduledRunId: from ?? "" }),
  );
  const run = source.data?.scheduledRun;
  // The read also returns deleted schedules, which are not there to copy.
  const copyOf = run?.deletedAt ? undefined : run;
  // A malformed id fails validation (400) rather than the lookup, but means the same to the reader.
  const notFound =
    isNotFound(source.error) ||
    (isApiError(source.error) && source.error.status === 400) ||
    (Boolean(source.data) && !copyOf);
  const waiting = Boolean(from) && !source.error && !source.data;
  const mountedBlank = useMountedBlank(from, !waiting, Boolean(copyOf));
  // `?session=<id>` schedules a prompt in that conversation; a copy keeps its source's target.
  const fromConversation = params.get("session") || undefined;
  const sessionId = fromConversation ?? (copyOf?.sessionId || undefined);
  const cancelTo = fromConversation ? buildPath(paths.agentConversation, { id: fromConversation }) : paths.scheduledRuns;

  return (
    <>
      <BackLink to={paths.scheduledRuns} resource="Schedules" />
      <PageFrame
        title="New schedule"
        icon={resourceIcons.schedule}
        description={sessionId
          ? "Send a prompt to a conversation automatically. Each execution continues that conversation."
          : "Run an agent automatically. Each execution starts a new conversation."}
      >
        {from && (
          <CopyNotice
            kind="schedule"
            from={{ name: copyOf?.config?.name || from }}
            notFound={notFound}
            error={source.error?.message}
            loaded={Boolean(copyOf)}
            mountedBlank={mountedBlank}
            testId="schedule-copy"
          />
        )}
        {waiting ? (
          <Skeleton active paragraph={{ rows: 8 }} />
        ) : (
          <ScheduledRunForm
            key={from ?? "new"}
            copyOf={copyOf}
            sessionId={sessionId}
            cancelTo={cancelTo}
            onSaved={(saved) => void navigate(buildPath(paths.scheduledRun, { id: saved.id }))}
          />
        )}
      </PageFrame>
    </>
  );
}
