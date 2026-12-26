import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { ThemeProvider } from "@emotion/react";
import { ConfigProvider } from "antd";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { themeFor } from "@/theme/theme";
import type { AgentInstanceShare, Harness } from "@/api";

const { list, create, update, revoke, harness, copyText } = vi.hoisted(() => ({
  list: vi.fn(),
  create: vi.fn(),
  update: vi.fn(),
  revoke: vi.fn(),
  harness: vi.fn(),
  copyText: vi.fn(),
}));

vi.mock("@/api", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@/api")>()),
  apiClient: { agentInstances: { shares: { list, create, update, revoke } } },
}));
vi.mock("@/api/hooks/useAgentBuildingBlocks", () => ({ useAgentHarness: harness }));
vi.mock("@/components/common/copyText", () => ({ copyText }));

import {
  ALLOW_FORK_LABEL,
  CUSTOM_IMAGE_WARNING,
  FORK_CONSENT,
  SAVING_STATE,
  SHARE_OUT_OF_DATE,
  SHARE_UP_TO_DATE,
  ShareDialog,
} from "./ShareDialog";

const stock = { runtime: "kagent", workloadImage: "" } as Harness;

function share(overrides: Partial<AgentInstanceShare> = {}): AgentInstanceShare {
  return {
    id: "share-1",
    agentInstanceId: "conv-1",
    token: "tok",
    allowFork: false,
    outOfDate: false,
    sharedAt: "",
    createdAt: "",
    ...overrides,
  };
}

function renderDialog() {
  render(
    <ThemeProvider theme={themeFor("dark")}>
      <ConfigProvider theme={{ token: { motion: false } }}>
        <ShareDialog conversation={{ id: "conv-1", agent: "team-a/assistant" }} open onClose={vi.fn()} />
      </ConfigProvider>
    </ThemeProvider>,
  );
}

const allowFork = () => screen.findByTestId("share-allow-fork");
const copyLink = async () => fireEvent.click(await screen.findByTestId("share-copy-link"));

describe("ShareDialog", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    list.mockResolvedValue([]);
    create.mockImplementation((_id: string, options?: { allowFork?: boolean }) =>
      Promise.resolve(share({ allowFork: Boolean(options?.allowFork) })),
    );
    harness.mockReturnValue(stock);
    copyText.mockResolvedValue(true);
  });

  it("shares read-only on Copy link by default, and copies the link without showing it", async () => {
    renderDialog();

    expect(await screen.findByTestId("share-status")).toHaveTextContent(SHARE_UP_TO_DATE);
    expect(await allowFork()).not.toBeChecked();
    expect(screen.getByText(ALLOW_FORK_LABEL)).toBeInTheDocument();
    expect(screen.queryByTestId("share-settings")).not.toBeInTheDocument();
    await copyLink();

    await waitFor(() => expect(copyText).toHaveBeenCalledWith(expect.stringMatching(/\/shared\/tok$/)));
    expect(create).toHaveBeenCalledWith("conv-1", { allowFork: false });
    expect(harness).not.toHaveBeenCalled();
    expect(screen.getByTestId("share-dialog")).not.toHaveTextContent("/shared/tok");
    expect(await screen.findByTestId("share-settings")).toBeInTheDocument();
  });

  it("says what continuing copies before the link is made, and shares with it allowed", async () => {
    renderDialog();

    fireEvent.click(await allowFork());
    expect(screen.getByTestId("share-fork-consent")).toHaveTextContent(FORK_CONSENT);
    expect(create).not.toHaveBeenCalled();
    await copyLink();

    await waitFor(() => expect(create).toHaveBeenCalledWith("conv-1", { allowFork: true }));
  });

  it.each([
    ["a custom image on the kagent runtime", { runtime: "kagent", workloadImage: "registry/app:1" }, true],
    ["a runtime the reader brought", { runtime: "byo", workloadImage: "" }, true],
    ["a Harness that cannot be read", null, true],
    ["the stock kagent image", stock, false],
  ])("warns about stored credentials for %s", async (_case, value, warns) => {
    harness.mockReturnValue(value);
    renderDialog();

    fireEvent.click(await allowFork());

    if (warns) expect(screen.getByTestId("share-custom-image-warning")).toHaveTextContent(CUSTOM_IMAGE_WARNING);
    else expect(screen.queryByTestId("share-custom-image-warning")).not.toBeInTheDocument();
  });

  it("copies the existing link again without making another share", async () => {
    list.mockResolvedValue([share()]);
    renderDialog();

    await copyLink();

    await waitFor(() => expect(copyText).toHaveBeenCalledWith(expect.stringMatching(/\/shared\/tok$/)));
    expect(create).not.toHaveBeenCalled();
  });

  it("says a share is out of date and updates it under the same link", async () => {
    list.mockResolvedValue([share({ outOfDate: true })]);
    update.mockResolvedValue(share());
    renderDialog();

    expect(await screen.findByTestId("share-status")).toHaveTextContent(SHARE_OUT_OF_DATE);
    fireEvent.click(screen.getByTestId("share-update"));

    await waitFor(() => expect(screen.getByTestId("share-status")).toHaveTextContent(SHARE_UP_TO_DATE));
    expect(update).toHaveBeenCalledWith("share-1", { refresh: true });
  });

  it("applies the fork choice to an existing share at once", async () => {
    list.mockResolvedValue([share()]);
    update.mockResolvedValue(share({ allowFork: true }));
    renderDialog();

    fireEvent.click(await allowFork());

    await waitFor(() => expect(update).toHaveBeenCalledWith("share-1", { allowFork: true }));
    expect(await allowFork()).toBeChecked();
  });

  it("makes the owner update an out-of-date share before allowing a fork, and never before forbidding one", async () => {
    list.mockResolvedValue([share({ outOfDate: true })]);
    renderDialog();
    expect(await allowFork()).toBeDisabled();
  });

  it("lets the owner forbid forking on an out-of-date share", async () => {
    list.mockResolvedValue([share({ outOfDate: true, allowFork: true })]);
    update.mockResolvedValue(share({ outOfDate: true }));
    renderDialog();

    fireEvent.click(await allowFork());

    await waitFor(() => expect(update).toHaveBeenCalledWith("share-1", { allowFork: false }));
  });

  it("stops sharing from the settings and returns to an unshared dialog", async () => {
    list.mockResolvedValue([share({ allowFork: true })]);
    revoke.mockResolvedValue(undefined);
    renderDialog();

    fireEvent.click(await screen.findByTestId("share-settings"));
    fireEvent.click(screen.getByTestId("share-stop"));

    await waitFor(() => expect(revoke).toHaveBeenCalledWith("share-1"));
    expect(await allowFork()).not.toBeChecked();
    expect(screen.queryByTestId("share-settings")).not.toBeInTheDocument();
  });

  it.each([
    ["with continuing allowed", true, true],
    ["read-only", false, false],
  ])("while a share %s is being made, says the state is being saved only when it is", async (_case, forking, saving) => {
    // Never settles: the dialog is read while the share is still being made.
    create.mockReturnValue(new Promise(() => {}));
    renderDialog();

    if (forking) fireEvent.click(await allowFork());
    await copyLink();

    await waitFor(() => expect(create).toHaveBeenCalled());
    if (saving) expect(screen.getByTestId("share-saving")).toHaveTextContent(SAVING_STATE);
    else expect(screen.queryByTestId("share-saving")).not.toBeInTheDocument();
  });

  it("says the state is being saved while a share that allows continuing is updated", async () => {
    list.mockResolvedValue([share({ allowFork: true, outOfDate: true })]);
    update.mockReturnValue(new Promise(() => {}));
    renderDialog();

    fireEvent.click(await screen.findByTestId("share-update"));

    expect(await screen.findByTestId("share-saving")).toHaveTextContent(SAVING_STATE);
  });

  it("shows why a share could not be made", async () => {
    create.mockRejectedValue(new Error("The agent is still replying"));
    renderDialog();

    await copyLink();

    expect(await screen.findByTestId("share-error")).toHaveTextContent("The agent is still replying");
    expect(copyText).not.toHaveBeenCalled();
  });
});
