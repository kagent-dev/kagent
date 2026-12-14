import type { Checkpoint } from "@/api";

/**
 * What a snapshot is called on screen.
 *
 * Shared by the mark on the transcript and the record it opens, because both hand it to
 * an extension point as `label` — and a contribution mounted at both would otherwise
 * print two different names for one snapshot.
 *
 * The fallback is for the one case the controller sends nothing: the name column is
 * `NOT NULL` and a cleared name is restored to a generated one, so an empty name means
 * a response this client did not expect rather than a boundary nobody has named.
 */
export function snapshotLabel(checkpoint: Checkpoint): string {
  return checkpoint.name || `Snapshot ${checkpoint.id.slice(0, 8)}`;
}

/**
 * The name given to a snapshot saved only so a share link has something to fork from.
 *
 * Nobody named it, and the controller's generated name is two ids. This one says why
 * the snapshot exists and when, and it is what the link's row, the mark on the
 * transcript and a reader's forked copy are then all called.
 */
export function sharedSnapshotName(at: Date): string {
  return `Shared ${at.toLocaleString(undefined, { dateStyle: "medium", timeStyle: "short" })}`;
}
