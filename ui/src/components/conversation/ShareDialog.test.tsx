import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { ThemeProvider } from "@emotion/react";
import { ConfigProvider } from "antd";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { themeFor } from "@/theme/theme";
import type { AgentInstanceShare, Checkpoint, Harness } from "@/api";

const { list, create, harness } = vi.hoisted(() => ({
  list: vi.fn(),
  create: vi.fn(),
  harness: vi.fn(),
}));

vi.mock("@/api", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@/api")>()),
  apiClient: { agentInstances: { shares: { list, create } } },
}));
vi.mock("@/api/hooks/useAgentBuildingBlocks", () => ({ useAgentHarness: harness }));

import { CUSTOM_IMAGE_WARNING, FORK_CONSENT, ShareDialog, type ShareForkSource } from "./ShareDialog";

const snapshot = { id: "cp-1", agentInstanceId: "conv-1", name: "Before deploy", headTaskId: "t1", state: "ready" } as Checkpoint;
const stock = { runtime: "kagent", workloadImage: "" } as Harness;

function renderDialog(fork?: ShareForkSource) {
  render(
    <ThemeProvider theme={themeFor("dark")}>
      <ConfigProvider theme={{ token: { motion: false } }}>
        <ShareDialog conversation={{ id: "conv-1", agent: "team-a/assistant" }} fork={fork} open onClose={vi.fn()} />
      </ConfigProvider>
    </ThemeProvider>,
  );
}

const forkSwitch = () => screen.getByTestId("share-allow-fork");
const createLink = () => fireEvent.click(screen.getByTestId("share-create"));

describe("ShareDialog", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    list.mockResolvedValue([] as AgentInstanceShare[]);
    create.mockResolvedValue({ share: { id: "share-1", agentInstanceId: "conv-1", createdAt: "" }, token: "tok" });
    harness.mockReturnValue(stock);
  });

  it("makes a read-only link by default, without saving a snapshot or reading the Harness", async () => {
    const snapshotLatest = vi.fn();
    renderDialog({ snapshotLatest });

    expect(forkSwitch()).not.toBeChecked();
    expect(screen.queryByTestId("share-fork-consent")).not.toBeInTheDocument();
    createLink();

    await waitFor(() => expect(create).toHaveBeenCalledWith("conv-1", undefined));
    expect(snapshotLatest).not.toHaveBeenCalled();
    expect(harness).not.toHaveBeenCalled();
    expect(await screen.findByTestId("share-fresh-link")).toHaveTextContent("/shared/agent/conv-1/tok");
  });

  it("says what a fork copies, then snapshots the latest turn and names it in the link", async () => {
    const discard = vi.fn();
    const snapshotLatest = vi.fn().mockResolvedValue({ checkpoint: snapshot, discard });
    renderDialog({ snapshotLatest });

    fireEvent.click(forkSwitch());
    expect(screen.getByTestId("share-fork-consent")).toHaveTextContent(FORK_CONSENT);
    createLink();

    await waitFor(() => expect(create).toHaveBeenCalledWith("conv-1", { forkCheckpointId: "cp-1" }));
    expect(snapshotLatest).toHaveBeenCalledTimes(1);
    expect(await screen.findByTestId("share-fresh-link")).toBeInTheDocument();
    expect(discard).not.toHaveBeenCalled();
  });

  it("removes the snapshot it saved when the link cannot be made, and reports why the link failed", async () => {
    const discard = vi.fn().mockRejectedValue(new Error("delete refused"));
    create.mockRejectedValue(new Error("share limit reached"));
    renderDialog({ snapshotLatest: vi.fn().mockResolvedValue({ checkpoint: snapshot, discard }) });

    fireEvent.click(forkSwitch());
    createLink();

    expect(await screen.findByTestId("share-error")).toHaveTextContent("share limit reached");
    expect(discard).toHaveBeenCalledTimes(1);
  });

  it("keeps a snapshot that was already there when the link cannot be made", async () => {
    create.mockRejectedValue(new Error("share limit reached"));
    // No `discard`: the page found the latest turn already saved.
    renderDialog({ snapshotLatest: vi.fn().mockResolvedValue({ checkpoint: snapshot }) });

    fireEvent.click(forkSwitch());
    createLink();

    expect(await screen.findByTestId("share-error")).toHaveTextContent("share limit reached");
    expect(create).toHaveBeenCalledWith("conv-1", { forkCheckpointId: "cp-1" });
  });

  it("creates no link when the snapshot cannot be saved", async () => {
    renderDialog({ snapshotLatest: vi.fn().mockRejectedValue(new Error("snapshot pending")) });

    fireEvent.click(forkSwitch());
    createLink();

    expect(await screen.findByTestId("share-error")).toHaveTextContent("snapshot pending");
    expect(create).not.toHaveBeenCalled();
  });

  it("opened from a snapshot, offers the fork already on and uses that snapshot", async () => {
    const snapshotLatest = vi.fn();
    renderDialog({ checkpoint: snapshot, snapshotLatest });

    expect(forkSwitch()).toBeChecked();
    expect(screen.getByTestId("share-fork-source")).toHaveTextContent("Before deploy");
    createLink();

    await waitFor(() => expect(create).toHaveBeenCalledWith("conv-1", { forkCheckpointId: "cp-1" }));
    expect(snapshotLatest).not.toHaveBeenCalled();
  });

  it.each([
    ["the conversation list", undefined, "Open the conversation to let people fork a copy."],
    ["a streaming reply", { unavailable: "Wait for the agent to finish replying to let people fork a copy." }, "Wait for the agent to finish replying"],
    ["a conversation with no finished turn", {}, "There is no finished turn to fork from yet."],
  ] as const)("cannot offer a fork from %s, says why, and still makes a read-only link", async (_name, fork, reason) => {
    renderDialog(fork);

    expect(forkSwitch()).toBeDisabled();
    expect(screen.getByTestId("share-fork-unavailable")).toHaveTextContent(reason);
    createLink();

    await waitFor(() => expect(create).toHaveBeenCalledWith("conv-1", undefined));
  });

  it.each([
    ["a kagent Harness with its own image", { runtime: "kagent", workloadImage: "example.com/agent:1" }, true],
    ["a bring-your-own Harness", { runtime: "byo", workloadImage: "example.com/agent:1" }, true],
    ["a Harness that cannot be read", null, true],
    ["the stock kagent Harness", stock, false],
    ["a Claude Harness with its own image", { runtime: "claude", workloadImage: "example.com/claude:1" }, false],
  ] as const)("for %s, warns about old Python runtimes: %s", (_name, found, warns) => {
    harness.mockReturnValue(found);
    renderDialog({ snapshotLatest: vi.fn() });

    expect(screen.queryByTestId("share-custom-image-warning")).not.toBeInTheDocument();
    fireEvent.click(forkSwitch());

    expect(harness).toHaveBeenCalledWith("team-a/assistant");
    if (warns) expect(screen.getByTestId("share-custom-image-warning")).toHaveTextContent(CUSTOM_IMAGE_WARNING);
    else expect(screen.queryByTestId("share-custom-image-warning")).not.toBeInTheDocument();
  });

  it("lists what each link grants, naming the snapshot when it is known", async () => {
    list.mockResolvedValue([
      { id: "read", agentInstanceId: "conv-1", createdAt: "" },
      { id: "named", agentInstanceId: "conv-1", forkCheckpointId: "cp-1", createdAt: "" },
      { id: "unnamed", agentInstanceId: "conv-1", forkCheckpointId: "cp-gone", createdAt: "" },
    ] as AgentInstanceShare[]);
    renderDialog({ checkpoints: [snapshot] });

    expect(await screen.findByTestId("share-access-read")).toHaveTextContent("Read-only");
    expect(screen.getByTestId("share-access-named")).toHaveTextContent("Fork from “Before deploy”");
    expect(screen.getByTestId("share-access-unnamed")).toHaveTextContent("Fork from a snapshot");
  });

  it("lists the newest link first, whatever order the controller sent", async () => {
    list.mockResolvedValue([
      { id: "oldest", agentInstanceId: "conv-1", createdAt: "2026-12-01T10:00:00Z" },
      { id: "undated", agentInstanceId: "conv-1", createdAt: "" },
      { id: "newest", agentInstanceId: "conv-1", createdAt: "2026-12-14T10:00:00Z" },
      { id: "middle", agentInstanceId: "conv-1", createdAt: "2026-12-07T10:00:00Z" },
    ] as AgentInstanceShare[]);
    renderDialog();

    await screen.findByTestId("share-access-newest");
    const order = screen.getAllByTestId(/^share-access-/).map((cell) => cell.getAttribute("data-testid"));
    expect(order).toEqual(["share-access-newest", "share-access-middle", "share-access-oldest", "share-access-undated"]);
  });

  it("starts with forking off again after the dialog is closed with it on", async () => {
    renderDialog({ snapshotLatest: vi.fn().mockResolvedValue({ checkpoint: snapshot }) });
    fireEvent.click(forkSwitch());
    expect(forkSwitch()).toBeChecked();

    fireEvent.click(screen.getByRole("button", { name: "Close" }));

    expect(forkSwitch()).not.toBeChecked();
  });

  it("cannot be closed while a link is being made, so its token is not lost", async () => {
    let finish: (value: unknown) => void = () => {};
    create.mockReturnValue(new Promise((resolve) => (finish = resolve)));
    renderDialog();

    createLink();
    await waitFor(() => expect(screen.queryByRole("button", { name: "Close" })).not.toBeInTheDocument());

    finish({ share: { id: "share-1", agentInstanceId: "conv-1", createdAt: "" }, token: "tok" });
    expect(await screen.findByTestId("share-fresh-link")).toHaveTextContent("/shared/agent/conv-1/tok");
    expect(screen.getByRole("button", { name: "Close" })).toBeInTheDocument();
  });
});
