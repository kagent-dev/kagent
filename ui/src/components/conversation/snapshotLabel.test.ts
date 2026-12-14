import { expect, it } from "vitest";
import { sharedSnapshotName } from "./snapshotLabel";

it("names a snapshot saved for a share link by why and when it was saved", () => {
  const at = new Date("2026-12-14T10:30:00");
  const name = sharedSnapshotName(at);

  expect(name).toBe(`Shared ${at.toLocaleString(undefined, { dateStyle: "medium", timeStyle: "short" })}`);
  // What the controller accepts as a snapshot name: no control characters, no
  // space at either end, at most 200 characters.
  expect(name).toMatch(/^[^\p{Z}\p{Cc}](?:[^\p{Cc}]*[^\p{Z}\p{Cc}])?$/u);
  expect(name.length).toBeLessThanOrEqual(200);
});
