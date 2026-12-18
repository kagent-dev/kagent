import { useEffect, useState } from "react";
import { Typography } from "antd";
import { apiClient, type AgentInstanceShare } from "@/api";

const { Text } = Typography;

/** What deleting a snapshot costs, said in both places a reader confirms it. */
export const SNAPSHOT_DELETE_MESSAGE =
  "The saved runtime goes with it and nothing brings it back. Conversations already forked from here are kept.";

/** Said when the links cannot be read: the consequence still holds. */
export const SNAPSHOT_DELETE_LINKS_UNKNOWN =
  "Share links that let people fork from this snapshot become read-only.";

/**
 * A link as its owner can recognise it: when it was made, beside the id the share
 * dialog lists it under. The id alone is a UUID nobody remembers making.
 */
function linkLabel(share: AgentInstanceShare): string {
  const created = share.createdAt ? new Date(share.createdAt) : undefined;
  return created && !Number.isNaN(created.getTime())
    ? `${share.id} (created ${created.toLocaleString()})`
    : share.id;
}

/**
 * The delete confirmation for a snapshot, naming the share links it affects.
 *
 * A link that lets people fork names one snapshot, and deleting that snapshot
 * leaves the link able to read and nothing else. The owner is the only one who
 * can know that before it happens, so it is said here rather than discovered by
 * whoever was sent the link.
 *
 * Read when the confirmation opens rather than held by the page: it is needed
 * only by somebody about to delete, and a list read earlier could be stale.
 */
export function SnapshotDeleteMessage({
  instanceId,
  checkpointId,
}: {
  /** Absent for a boundary whose record has not been read yet. */
  instanceId?: string;
  checkpointId: string;
}) {
  /** `undefined` while reading, `null` when the read failed. */
  const [links, setLinks] = useState<string[] | null>();

  useEffect(() => {
    if (!instanceId) return;
    let active = true;
    apiClient.agentInstances.shares
      .list(instanceId)
      .then((shares) => {
        if (!active) return;
        setLinks(
          shares.filter((share) => share.forkCheckpointId === checkpointId).map(linkLabel),
        );
      })
      .catch(() => {
        if (active) setLinks(null);
      });
    return () => {
      active = false;
    };
  }, [instanceId, checkpointId]);

  const unknown = !instanceId || links === null;
  return (
    <>
      {SNAPSHOT_DELETE_MESSAGE}
      {unknown ? (
        <Text data-testid="snapshot-delete-links" css={{ display: "block", marginBlockStart: 8 }}>
          {SNAPSHOT_DELETE_LINKS_UNKNOWN}
        </Text>
      ) : links?.length ? (
        <Text data-testid="snapshot-delete-links" css={{ display: "block", marginBlockStart: 8 }}>
          {links.length === 1
            ? "This share link will become read-only: "
            : "These share links will become read-only: "}
          {links.join(", ")}
        </Text>
      ) : null}
    </>
  );
}
