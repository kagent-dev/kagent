import { render, screen } from "@testing-library/react";
import { ThemeProvider } from "@emotion/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { themeFor } from "@/theme/theme";

const { list } = vi.hoisted(() => ({ list: vi.fn() }));

vi.mock("@/api", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@/api")>()),
  apiClient: { agentInstances: { shares: { list } } },
}));

import { SNAPSHOT_DELETE_LINKS_UNKNOWN, SNAPSHOT_DELETE_MESSAGE, SnapshotDeleteMessage } from "./SnapshotDeleteMessage";

const CREATED = "2026-12-01T10:30:00Z";

const renderMessage = (instanceId?: string) =>
  render(
    <ThemeProvider theme={themeFor("dark")}>
      <SnapshotDeleteMessage instanceId={instanceId} checkpointId="cp-1" />
    </ThemeProvider>,
  );

describe("SnapshotDeleteMessage", () => {
  beforeEach(() => vi.clearAllMocks());

  it("names the links that fork from this snapshot and no others", async () => {
    list.mockResolvedValue([
      { id: "fork-link", agentInstanceId: "conv-1", forkCheckpointId: "cp-1", createdAt: CREATED },
      { id: "other-snapshot", agentInstanceId: "conv-1", forkCheckpointId: "cp-2" },
      { id: "read-link", agentInstanceId: "conv-1" },
    ]);
    renderMessage("conv-1");

    const links = await screen.findByTestId("snapshot-delete-links");
    expect(links).toHaveTextContent(
      `This share link will become read-only: fork-link (created ${new Date(CREATED).toLocaleString()})`,
    );
    expect(links).not.toHaveTextContent("other-snapshot");
    expect(links).not.toHaveTextContent("read-link");
    expect(list).toHaveBeenCalledWith("conv-1");
  });

  it("names a link by its id alone when it carries no creation time", async () => {
    list.mockResolvedValue([{ id: "fork-link", agentInstanceId: "conv-1", forkCheckpointId: "cp-1", createdAt: "" }]);
    renderMessage("conv-1");

    const links = await screen.findByTestId("snapshot-delete-links");
    expect(links).toHaveTextContent("This share link will become read-only: fork-link");
    expect(links).not.toHaveTextContent("created");
  });

  it("says nothing about links when none fork from this snapshot", async () => {
    list.mockResolvedValue([{ id: "read-link", agentInstanceId: "conv-1" }]);
    const { container } = renderMessage("conv-1");

    await vi.waitFor(() => expect(list).toHaveBeenCalled());
    expect(container).toHaveTextContent(SNAPSHOT_DELETE_MESSAGE);
    expect(screen.queryByTestId("snapshot-delete-links")).not.toBeInTheDocument();
  });

  it.each([
    ["the links cannot be read", "conv-1"],
    ["the snapshot's conversation is not known yet", undefined],
  ])("still states the consequence when %s", async (_name, instanceId) => {
    list.mockRejectedValue(new Error("refused"));
    renderMessage(instanceId);

    expect(await screen.findByTestId("snapshot-delete-links")).toHaveTextContent(SNAPSHOT_DELETE_LINKS_UNKNOWN);
  });
});
