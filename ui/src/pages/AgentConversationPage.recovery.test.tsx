import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { ThemeProvider } from "@emotion/react";
import { useEffect } from "react";
import { MemoryRouter, Route, Routes, useNavigate } from "react-router-dom";
import { SWRConfig } from "swr";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createRouterTransport } from "@connectrpc/connect";
import { SessionService } from "@/generated/kagent/api/v1/sessions_pb";
import { CheckpointService, CheckpointState } from "@/generated/kagent/api/v1/checkpoints_pb";
import { RuntimeOperation, RuntimeState } from "@/generated/kagent/api/v1/runtime_pb";
import { setApiTransport } from "@/api/transport";
import { ApiError, SEND_NOT_ACCEPTED, TURN_ACTIVE, type ConversationController } from "@/api";
import { themeFor } from "@/theme/theme";
import { queuedMessageStore } from "@/components/conversation/queuedMessageStore";
import { AgentConversationPage } from "./AgentConversationPage";

/*
 * Crash recovery as the conversation page shows it: read from the stored Session, plus an
 * explicit Recover for a recovery that does not finish and for sends the gateway
 * keeps refusing. Recover calls RevertSession, so it works whether or not the
 * controller recovers on send.
 */

// Only the A2A conversation controller is faked; Session reads go through the real hooks and client.
const conversation = {
  messages: [],
  isLoadingHistory: false,
  turnState: "idle",
  turnPhase: "idle",
  phase: "idle",
  refreshTranscript: vi.fn(() => Promise.resolve()),
  send: vi.fn(),
  sendQueued: vi.fn(),
  cancel: vi.fn(),
  dismissQuestion: vi.fn(),
  answerQuestion: vi.fn(),
  answerToolApproval: vi.fn(),
  retry: vi.fn(),
  dismissFailure: vi.fn(),
} as unknown as ConversationController;

vi.mock("@/api", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@/api")>()),
  useConversation: () => conversation,
  useAgentRuntime: () => "kagent",
}));

const ID = "6f1c9d20-1b7a-4a1e-9a3f-2c0d8e5b1a44";
const LIFECYCLE_POLL_MS = 1_000;

type Lifecycle = {
  state: RuntimeState;
  operation: RuntimeOperation;
  failure?: { reason: string; message: string };
};

const READY: Lifecycle = { state: RuntimeState.READY, operation: RuntimeOperation.NONE };
const RECOVERING: Lifecycle = {
  state: RuntimeState.FAILED,
  operation: RuntimeOperation.REVERT,
  failure: { reason: "RuntimeCrashed", message: "runtime crashed" },
};
const LOST: Lifecycle = {
  state: RuntimeState.FAILED,
  operation: RuntimeOperation.NONE,
  failure: { reason: "RuntimeLost", message: "The Session runtime no longer exists." },
};

let lifecycle: Lifecycle;
let checkpointState: CheckpointState | undefined;
let getSession: ReturnType<typeof vi.fn>;
let revertSession: ReturnType<typeof vi.fn>;
/** What a revert leaves stored; READY unless a test says otherwise. */
let afterRevert: Lifecycle;

function session() {
  return {
    id: ID,
    contextId: ID,
    creator: "alice@example.com",
    agent: { ref: { namespace: "kagent", name: "assistant" }, uid: "agent-uid" },
    ...lifecycle,
  };
}

let navigateTo: (path: string) => void;
function CaptureNavigate() {
  const navigate = useNavigate();
  useEffect(() => { navigateTo = navigate; }, [navigate]);
  return null;
}

function renderPage() {
  setApiTransport(createRouterTransport(({ service }) => {
    service(SessionService, {
      getSession: (getSession = vi.fn(() => ({ session: session() }))),
      revertSession: (revertSession = vi.fn(() => {
        lifecycle = afterRevert;
        return { session: session() };
      })),
      listSessions: () => ({ sessions: [session()] }),
    });
    service(CheckpointService, {
      listCheckpoints: () => ({
        checkpoints: checkpointState === undefined
          ? []
          : [{ id: "checkpoint-1", sessionId: ID, headTaskId: "task-1", state: checkpointState }],
      }),
    });
  }));
  const page = () => (
    <ThemeProvider theme={themeFor("dark")}>
      <SWRConfig value={{ provider: () => new Map(), shouldRetryOnError: false, revalidateOnFocus: false }}>
        <MemoryRouter initialEntries={[`/agents/${ID}/conversation`]}>
          <CaptureNavigate />
          <Routes>
            <Route path="/agents/:id/conversation" element={<AgentConversationPage />} />
          </Routes>
        </MemoryRouter>
      </SWRConfig>
    </ThemeProvider>
  );
  const rendered = render(page());
  return { ...rendered, refresh: () => rendered.rerender(page()) };
}

const composer = () => screen.getByTestId("conversation-input");

async function tick(ms: number) {
  await act(async () => {
    vi.advanceTimersByTime(ms);
  });
}

beforeEach(() => {
  // Only intervals are faked: the page's polls are intervals, and SWR and the
  // transport keep their real timeouts and promises.
  vi.useFakeTimers({ toFake: ["setInterval", "clearInterval"] });
  checkpointState = undefined;
  afterRevert = READY;
  (conversation as { turnError?: Error }).turnError = undefined;
  (conversation as { phase: string }).phase = "idle";
  (conversation as { turnPhase: string }).turnPhase = "idle";
  (conversation as { pendingQuestion?: unknown }).pendingQuestion = undefined;
  vi.mocked(conversation.send).mockReset();
  vi.mocked(conversation.sendQueued).mockReset();
  vi.mocked(conversation.sendQueued).mockResolvedValue(true);
  vi.mocked(conversation.cancel).mockReset();
  vi.mocked(conversation.retry).mockReset();
  vi.mocked(conversation.dismissFailure).mockReset();
  queuedMessageStore.queues = new Map();
  queuedMessageStore.pendingRestores.clear();
});

afterEach(() => {
  vi.restoreAllMocks();
  vi.useRealTimers();
  setApiTransport(undefined);
});

describe("a crash recovery in progress", () => {
  it("says the conversation is recovering and enables the composer once it is ready", async () => {
    lifecycle = RECOVERING;
    renderPage();
    expect(await screen.findByText("Recovering this conversation after a crash")).toBeInTheDocument();
    expect(composer()).toBeDisabled();

    // The stored revert operation keeps the lifecycle poll running.
    lifecycle = READY;
    const reads = getSession.mock.calls.length;
    await tick(LIFECYCLE_POLL_MS);
    await waitFor(() => expect(getSession.mock.calls.length).toBeGreaterThan(reads));

    await waitFor(() => expect(composer()).toBeEnabled());
    expect(screen.queryByTestId("conversation-not-ready")).not.toBeInTheDocument();
  });
});

describe("queued messages", () => {
  it("waits for each response to finish and sends queued text in order", async () => {
    lifecycle = READY;
    const firstFile = new File(["data"], "first.txt", { type: "text/plain" });
    let finishFirst!: (accepted: boolean) => void;
    let finishSecond!: (accepted: boolean) => void;
    vi.mocked(conversation.sendQueued)
      .mockImplementationOnce((_text, _files, onAccepted) => {
        (conversation as { phase: string }).phase = "streaming";
        onAccepted?.();
        return new Promise<boolean>((resolve) => { finishFirst = resolve; });
      })
      .mockImplementationOnce((_text, _files, onAccepted) => {
        (conversation as { phase: string }).phase = "streaming";
        onAccepted?.();
        return new Promise<boolean>((resolve) => { finishSecond = resolve; });
      });
    const page = renderPage();
    (conversation as { phase: string }).phase = "streaming";
    page.refresh();
    await waitFor(() => expect(composer()).toBeEnabled());
    fireEvent.change(screen.getByTestId("conversation-file-input"), { target: { files: [firstFile] } });
    fireEvent.change(composer(), { target: { value: "one" } });
    fireEvent.keyDown(composer(), { key: "Enter", code: "Enter", keyCode: 13 });
    fireEvent.change(composer(), { target: { value: "two" } });
    fireEvent.keyDown(composer(), { key: "Enter", code: "Enter", keyCode: 13 });
    expect(screen.getByText("one")).toBeInTheDocument();
    expect(screen.getByText("two")).toBeInTheDocument();

    (conversation as { phase: string }).phase = "idle";
    page.refresh();
    await waitFor(() => expect(conversation.sendQueued).toHaveBeenCalledTimes(1));
    expect(conversation.sendQueued).toHaveBeenLastCalledWith("one", [firstFile], expect.any(Function), expect.any(String));
    expect(screen.getAllByTestId("queued-message")).toHaveLength(1);
    expect(screen.getByText("two")).toBeInTheDocument();
    await act(async () => { finishFirst(true); });
    await act(async () => { await Promise.resolve(); });
    (conversation as { phase: string }).phase = "idle";
    page.refresh();
    await waitFor(() => expect(conversation.sendQueued).toHaveBeenCalledTimes(2));
    expect(conversation.sendQueued).toHaveBeenLastCalledWith("two", [], expect.any(Function), expect.any(String));
    expect(screen.queryByTestId("queued-messages")).toBeNull();
    await act(async () => { finishSecond(true); });
  });

  it("restores queued text and files ahead of the current draft when Stop is clicked", async () => {
    lifecycle = READY;
    const queuedFile = new File(["queued"], "queued.txt", { type: "text/plain" });
    const draftFile = new File(["draft"], "draft.txt", { type: "text/plain" });
    let finishCancellation!: () => void;
    vi.mocked(conversation.cancel).mockImplementation(() => new Promise<void>((resolve) => { finishCancellation = resolve; }));
    const page = renderPage();
    (conversation as { phase: string }).phase = "streaming";
    page.refresh();
    await waitFor(() => expect(composer()).toBeEnabled());
    fireEvent.change(screen.getByTestId("conversation-file-input"), { target: { files: [queuedFile] } });
    fireEvent.change(composer(), { target: { value: "queued message" } });
    fireEvent.keyDown(composer(), { key: "Enter", code: "Enter", keyCode: 13 });
    fireEvent.change(screen.getByTestId("conversation-file-input"), { target: { files: [draftFile] } });
    fireEvent.change(composer(), { target: { value: "draft below" } });
    fireEvent.click(screen.getByTestId("conversation-cancel"));
    (conversation as { phase: string }).phase = "idle";
    page.refresh();
    expect(conversation.sendQueued).not.toHaveBeenCalled();
    expect(composer()).toHaveValue("queued message\ndraft below");
    expect(screen.getAllByTestId("attachment-name").map((node) => node.textContent)).toEqual(["queued.txt", "draft.txt"]);
    expect(screen.queryByTestId("queued-messages")).toBeNull();
    await act(async () => { finishCancellation(); });
    expect(conversation.sendQueued).not.toHaveBeenCalled();
    expect(composer()).toHaveValue("queued message\ndraft below");
  });

  it("moves a clicked queued message and every later one above the draft, leaving earlier ones queued", async () => {
    lifecycle = READY;
    const queuedFile = new File(["queued"], "queued.txt", { type: "text/plain" });
    const page = renderPage();
    (conversation as { phase: string }).phase = "streaming";
    page.refresh();
    await waitFor(() => expect(composer()).toBeEnabled());
    for (const text of ["one", "two", "three"]) {
      if (text === "three") fireEvent.change(screen.getByTestId("conversation-file-input"), { target: { files: [queuedFile] } });
      fireEvent.change(composer(), { target: { value: text } });
      fireEvent.keyDown(composer(), { key: "Enter", code: "Enter", keyCode: 13 });
    }
    fireEvent.change(composer(), { target: { value: "draft" } });
    expect(screen.getByRole("button", { name: "Edit this and 2 later queued messages: one" })).toBeInTheDocument();

    fireEvent.click(screen.getByRole("button", { name: "Edit this and 1 later queued message: two" }));

    expect(composer()).toHaveValue("two\nthree\ndraft");
    expect(screen.getAllByTestId("attachment-name").map((node) => node.textContent)).toEqual(["queued.txt"]);
    expect(screen.getAllByTestId("queued-message").map((node) => node.textContent)).toEqual(["one"]);
    expect(screen.getByRole("button", { name: "Edit queued message: one" })).toBeInTheDocument();
  });

  it.each([
    { outcome: "refuses", accept: false, restored: "in flight" },
    { outcome: "accepts", accept: true, restored: "" },
  ])("after Stop on an in-flight queued send, restores it only when the server $outcome it", async ({ accept, restored }) => {
    lifecycle = READY;
    let finishSend!: (named: boolean) => void;
    let acceptSend!: () => void;
    vi.mocked(conversation.sendQueued).mockImplementationOnce((_text, _files, onAccepted) => {
      (conversation as { phase: string }).phase = "streaming";
      acceptSend = () => onAccepted?.();
      return new Promise<boolean>((resolve) => { finishSend = resolve; });
    });
    const page = renderPage();
    (conversation as { phase: string }).phase = "streaming";
    page.refresh();
    await waitFor(() => expect(composer()).toBeEnabled());
    fireEvent.change(composer(), { target: { value: "in flight" } });
    fireEvent.keyDown(composer(), { key: "Enter", code: "Enter", keyCode: 13 });
    (conversation as { phase: string }).phase = "idle";
    page.refresh();
    await waitFor(() => expect(conversation.sendQueued).toHaveBeenCalledTimes(1));
    page.refresh();

    fireEvent.click(screen.getByTestId("conversation-cancel"));
    expect(composer()).toHaveValue("");

    if (accept) acceptSend();
    (conversation as { phase: string }).phase = "idle";
    await act(async () => { finishSend(accept); });
    page.refresh();

    expect(composer()).toHaveValue(restored);
    expect(screen.queryByTestId("queued-messages")).toBeNull();
    expect(conversation.sendQueued).toHaveBeenCalledTimes(1);
  });

  it("keeps a refused queued message at the head of the queue and sends it once on Retry", async () => {
    lifecycle = READY;
    const page = renderPage();
    (conversation as { phase: string }).phase = "streaming";
    page.refresh();
    await waitFor(() => expect(composer()).toBeEnabled());
    fireEvent.change(composer(), { target: { value: "retry me" } });
    fireEvent.keyDown(composer(), { key: "Enter", code: "Enter", keyCode: 13 });
    fireEvent.change(composer(), { target: { value: "send after retry" } });
    fireEvent.keyDown(composer(), { key: "Enter", code: "Enter", keyCode: 13 });
    (conversation as { phase: string }).phase = "idle";
    vi.mocked(conversation.sendQueued).mockImplementationOnce(async () => {
      (conversation as { turnPhase: string }).turnPhase = "failed";
      (conversation as { turnError?: Error }).turnError = new Error("runtime refused the message");
      return false;
    });
    page.refresh();
    await waitFor(() => expect(conversation.sendQueued).toHaveBeenCalledTimes(1));
    const [, , , messageId] = vi.mocked(conversation.sendQueued).mock.calls[0];
    await waitFor(() => expect(screen.getAllByTestId("queued-message")).toHaveLength(2));
    expect(screen.getAllByTestId("queued-message").map((node) => node.textContent)).toEqual(["retry me", "send after retry"]);

    let finishRetry!: (accepted: boolean) => void;
    vi.mocked(conversation.sendQueued).mockImplementationOnce((_text, _files, onAccepted) => {
      (conversation as { turnPhase: string }).turnPhase = "idle";
      (conversation as { turnError?: Error }).turnError = undefined;
      (conversation as { phase: string }).phase = "streaming";
      onAccepted?.();
      return new Promise<boolean>((resolve) => { finishRetry = resolve; });
    });
    fireEvent.click(within(await screen.findByTestId("conversation-turn-error")).getByRole("button", { name: "Retry" }));
    expect(conversation.retry).not.toHaveBeenCalled();
    expect(conversation.sendQueued).toHaveBeenCalledTimes(2);
    expect(conversation.sendQueued).toHaveBeenLastCalledWith("retry me", [], expect.any(Function), messageId);
    page.refresh();
    expect(screen.getAllByTestId("queued-message").map((node) => node.textContent)).toEqual(["send after retry"]);

    (conversation as { phase: string }).phase = "idle";
    await act(async () => { finishRetry(true); });
    page.refresh();
    await waitFor(() => expect(conversation.sendQueued).toHaveBeenCalledTimes(3));
    expect(conversation.sendQueued).toHaveBeenLastCalledWith("send after retry", [], expect.any(Function), expect.any(String));
  });

  it("offers Dismiss instead of Retry once the reader took a refused queued message back", async () => {
    lifecycle = READY;
    const page = renderPage();
    (conversation as { phase: string }).phase = "streaming";
    page.refresh();
    await waitFor(() => expect(composer()).toBeEnabled());
    fireEvent.change(composer(), { target: { value: "take me back" } });
    fireEvent.keyDown(composer(), { key: "Enter", code: "Enter", keyCode: 13 });
    (conversation as { phase: string }).phase = "idle";
    vi.mocked(conversation.sendQueued).mockImplementationOnce(async () => {
      (conversation as { turnPhase: string }).turnPhase = "failed";
      (conversation as { turnError?: Error }).turnError = new Error("runtime refused the message");
      return false;
    });
    page.refresh();
    await waitFor(() => expect(screen.getAllByTestId("queued-message")).toHaveLength(1));
    fireEvent.click(screen.getByRole("button", { name: "Edit queued message: take me back" }));
    expect(composer()).toHaveValue("take me back");

    const alert = await screen.findByTestId("conversation-turn-error");
    expect(within(alert).queryByRole("button", { name: "Retry" })).toBeNull();
    fireEvent.click(within(alert).getByRole("button", { name: "Dismiss" }));
    expect(conversation.retry).not.toHaveBeenCalled();
    expect(conversation.dismissFailure).toHaveBeenCalledOnce();
    expect(conversation.sendQueued).toHaveBeenCalledTimes(1);
  });

  it("queues a composer send behind a refused queued message instead of sending ahead of it", async () => {
    lifecycle = READY;
    const page = renderPage();
    (conversation as { phase: string }).phase = "streaming";
    page.refresh();
    await waitFor(() => expect(composer()).toBeEnabled());
    fireEvent.change(composer(), { target: { value: "first" } });
    fireEvent.keyDown(composer(), { key: "Enter", code: "Enter", keyCode: 13 });
    (conversation as { phase: string }).phase = "idle";
    vi.mocked(conversation.sendQueued).mockImplementationOnce(async () => {
      (conversation as { turnPhase: string }).turnPhase = "failed";
      (conversation as { turnError?: Error }).turnError = new Error("runtime refused the message");
      return false;
    });
    page.refresh();
    await waitFor(() => expect(screen.getAllByTestId("queued-message")).toHaveLength(1));

    fireEvent.change(composer(), { target: { value: "direct" } });
    fireEvent.keyDown(composer(), { key: "Enter", code: "Enter", keyCode: 13 });
    expect(conversation.send).not.toHaveBeenCalled();
    expect(screen.getAllByTestId("queued-message").map((node) => node.textContent)).toEqual(["first", "direct"]);
  });

  it("keeps queued messages when the page unmounts and sends them once it is back", async () => {
    lifecycle = READY;
    const page = renderPage();
    (conversation as { phase: string }).phase = "streaming";
    page.refresh();
    await waitFor(() => expect(composer()).toBeEnabled());
    fireEvent.change(composer(), { target: { value: "keep me" } });
    fireEvent.keyDown(composer(), { key: "Enter", code: "Enter", keyCode: 13 });
    page.unmount();
    (conversation as { phase: string }).phase = "idle";
    expect(conversation.sendQueued).not.toHaveBeenCalled();

    renderPage();
    await waitFor(() => expect(conversation.sendQueued).toHaveBeenCalledWith("keep me", [], expect.any(Function), expect.any(String)));
  });

  it("hands a stopped queued message to the composer on return when it was refused after the reader left", async () => {
    lifecycle = READY;
    let finishSend!: (accepted: boolean) => void;
    vi.mocked(conversation.sendQueued).mockImplementationOnce(() => {
      (conversation as { phase: string }).phase = "streaming";
      return new Promise<boolean>((resolve) => { finishSend = resolve; });
    });
    const page = renderPage();
    (conversation as { phase: string }).phase = "streaming";
    page.refresh();
    await waitFor(() => expect(composer()).toBeEnabled());
    fireEvent.change(composer(), { target: { value: "stopped one" } });
    fireEvent.keyDown(composer(), { key: "Enter", code: "Enter", keyCode: 13 });
    (conversation as { phase: string }).phase = "idle";
    page.refresh();
    await waitFor(() => expect(conversation.sendQueued).toHaveBeenCalledTimes(1));
    page.refresh();
    fireEvent.click(screen.getByTestId("conversation-cancel"));

    act(() => navigateTo("/agents/other/conversation"));
    (conversation as { phase: string }).phase = "idle";
    (conversation as { turnPhase: string }).turnPhase = "canceled";
    await act(async () => { finishSend(false); });
    act(() => navigateTo(`/agents/${ID}/conversation`));
    page.refresh();

    await waitFor(() => expect(composer()).toHaveValue("stopped one"));
    expect(screen.queryByTestId("queued-messages")).toBeNull();
    expect(conversation.sendQueued).toHaveBeenCalledTimes(1);
  });

  it("puts an unaccepted queued message back when the reader leaves mid-send, and resends it under the same id", async () => {
    lifecycle = READY;
    let finishSend!: (accepted: boolean) => void;
    vi.mocked(conversation.sendQueued).mockImplementationOnce(() => {
      (conversation as { phase: string }).phase = "streaming";
      return new Promise<boolean>((resolve) => { finishSend = resolve; });
    });
    const page = renderPage();
    (conversation as { phase: string }).phase = "streaming";
    page.refresh();
    await waitFor(() => expect(composer()).toBeEnabled());
    fireEvent.change(composer(), { target: { value: "carry me" } });
    fireEvent.keyDown(composer(), { key: "Enter", code: "Enter", keyCode: 13 });
    (conversation as { phase: string }).phase = "idle";
    page.refresh();
    await waitFor(() => expect(conversation.sendQueued).toHaveBeenCalledTimes(1));
    const [, , , messageId] = vi.mocked(conversation.sendQueued).mock.calls[0];

    act(() => navigateTo("/agents/other/conversation"));
    // Switching conversations aborts the send before any task is named.
    (conversation as { phase: string }).phase = "idle";
    await act(async () => { finishSend(false); });
    act(() => navigateTo(`/agents/${ID}/conversation`));
    page.refresh();

    await waitFor(() => expect(conversation.sendQueued).toHaveBeenCalledTimes(2));
    expect(conversation.sendQueued).toHaveBeenLastCalledWith("carry me", [], expect.any(Function), messageId);
  });

  it("keeps a message queued on a new page when an old page's refused send comes back late", async () => {
    lifecycle = READY;
    let finishSend!: (accepted: boolean) => void;
    vi.mocked(conversation.sendQueued).mockImplementationOnce(() => new Promise<boolean>((resolve) => { finishSend = resolve; }));
    const old = renderPage();
    (conversation as { phase: string }).phase = "streaming";
    old.refresh();
    await waitFor(() => expect(composer()).toBeEnabled());
    fireEvent.change(composer(), { target: { value: "carry me" } });
    fireEvent.keyDown(composer(), { key: "Enter", code: "Enter", keyCode: 13 });
    (conversation as { phase: string }).phase = "idle";
    old.refresh();
    await waitFor(() => expect(conversation.sendQueued).toHaveBeenCalledTimes(1));
    old.unmount();

    (conversation as { phase: string }).phase = "streaming";
    renderPage();
    await waitFor(() => expect(composer()).toBeEnabled());
    fireEvent.change(composer(), { target: { value: "new one" } });
    fireEvent.keyDown(composer(), { key: "Enter", code: "Enter", keyCode: 13 });
    await act(async () => { finishSend(false); });

    await waitFor(() => expect(screen.getAllByTestId("queued-message").map((node) => node.textContent)).toEqual(["carry me", "new one"]));
  });

  it("does not drain queued messages while an agent question is awaiting an answer", async () => {
    lifecycle = READY;
    const page = renderPage();
    (conversation as { phase: string }).phase = "streaming";
    page.refresh();
    await waitFor(() => expect(composer()).toBeEnabled());
    fireEvent.change(composer(), { target: { value: "ordinary message" } });
    fireEvent.keyDown(composer(), { key: "Enter", code: "Enter", keyCode: 13 });
    (conversation as { phase: string }).phase = "idle";
    (conversation as { pendingQuestion?: unknown }).pendingQuestion = {
      kind: "ask_user",
      taskId: "task-1",
      requestId: "request-1",
      questions: [{ question: "Continue?", choices: [], multiple: false }],
    };
    page.refresh();
    expect(conversation.sendQueued).not.toHaveBeenCalled();
    (conversation as { pendingQuestion?: unknown }).pendingQuestion = undefined;
    page.refresh();
    await waitFor(() => expect(conversation.sendQueued).toHaveBeenCalledWith("ordinary message", [], expect.any(Function), expect.any(String)));
  });

  // Sending it would continue the task before access is granted, and the agent would block again.
  it("keeps a queued message queued when the turn ends waiting on access", async () => {
    lifecycle = READY;
    const page = renderPage();
    (conversation as { phase: string }).phase = "streaming";
    page.refresh();
    await waitFor(() => expect(composer()).toBeEnabled());
    fireEvent.change(composer(), { target: { value: "after the fetch" } });
    fireEvent.keyDown(composer(), { key: "Enter", code: "Enter", keyCode: 13 });
    (conversation as { phase: string }).phase = "idle";
    (conversation as { pendingQuestion?: unknown }).pendingQuestion = {
      kind: "access_request",
      taskId: "task-1",
      requests: [{ id: "req-1", kind: "egress", key: "https://api.github.com:443" }],
    };
    page.refresh();
    await act(async () => { await Promise.resolve(); });

    expect(conversation.sendQueued).not.toHaveBeenCalled();
    expect(conversation.send).not.toHaveBeenCalled();
    expect(screen.getAllByTestId("queued-message").map((node) => node.textContent)).toEqual([expect.stringContaining("after the fetch")]);
    expect(composer()).toBeEnabled();
  });
});

describe("a crash recovery that does not finish", () => {
  it("offers Recover, which reverts the Session and enables the composer", async () => {
    lifecycle = RECOVERING;
    renderPage();
    const alert = await screen.findByTestId("conversation-not-ready");
    fireEvent.click(within(alert).getByRole("button", { name: "Recover" }));
    await waitFor(() => expect(revertSession).toHaveBeenCalledTimes(1));
    expect(revertSession.mock.calls[0][0]).toMatchObject({ sessionId: ID });
    await waitFor(() => expect(composer()).toBeEnabled());
  });
});

describe("a send the gateway never accepted", () => {
  const refused = () => new ApiError("The agent's runtime did not accept the message. It may have crashed.", {
    kind: "http", code: "FailedPrecondition", reason: SEND_NOT_ACCEPTED, url: "A2AService/SendStreamingMessage",
  });

  it("says the runtime may have crashed and offers Recover", async () => {
    lifecycle = READY;
    (conversation as { turnError?: Error }).turnError = refused();
    renderPage();
    const alert = await screen.findByTestId("conversation-turn-error");
    expect(alert).toHaveTextContent("The agent's runtime may have crashed");
    fireEvent.click(within(alert).getByRole("button", { name: "Recover" }));
    await waitFor(() => expect(revertSession).toHaveBeenCalledTimes(1));
  });

  it("shows the recorded loss when Recover finds the runtime gone", async () => {
    lifecycle = READY;
    afterRevert = LOST;
    (conversation as { turnError?: Error }).turnError = refused();
    renderPage();
    fireEvent.click(within(await screen.findByTestId("conversation-turn-error")).getByRole("button", { name: "Recover" }));
    expect(await screen.findByText("This conversation's runtime cannot be recovered")).toBeInTheDocument();
  });

  it("offers Recover when an earlier turn left the conversation refusing sends", async () => {
    // A runtime that crashed mid-turn leaves that turn open, so sends are refused as a
    // conflict while the Session still reads READY.
    lifecycle = READY;
    (conversation as { turnError?: Error }).turnError = new ApiError("resource conflict", {
      kind: "http", code: "FailedPrecondition", reason: TURN_ACTIVE, url: "A2AService/SendStreamingMessage",
    });
    renderPage();
    const alert = await screen.findByTestId("conversation-turn-error");
    expect(alert).toHaveTextContent("The agent's runtime may have crashed");
    expect(alert).toHaveTextContent("resource conflict");
    fireEvent.click(within(alert).getByRole("button", { name: "Recover" }));
    await waitFor(() => expect(revertSession).toHaveBeenCalledTimes(1));
  });

  it("leaves Recover to the not-ready alert while a recovery is pending", async () => {
    lifecycle = RECOVERING;
    (conversation as { turnError?: Error }).turnError = refused();
    renderPage();
    await screen.findByTestId("conversation-not-ready");
    const alert = await screen.findByTestId("conversation-turn-error");
    expect(within(alert).queryByRole("button", { name: "Recover" })).not.toBeInTheDocument();
    expect(screen.getAllByRole("button", { name: "Recover" })).toHaveLength(1);
  });

  it("offers only Retry for any other failure", async () => {
    lifecycle = READY;
    (conversation as { turnError?: Error }).turnError = new Error("model unavailable");
    renderPage();
    const alert = await screen.findByTestId("conversation-turn-error");
    expect(within(alert).queryByRole("button", { name: "Recover" })).not.toBeInTheDocument();
    expect(within(alert).getByRole("button", { name: "Retry" })).toBeInTheDocument();
  });
});

describe("a runtime that cannot be recovered", () => {
  it("says so, keeps the composer disabled, and does not poll a state that never changes", async () => {
    lifecycle = LOST;
    renderPage();
    const alert = await screen.findByTestId("conversation-not-ready");
    expect(alert).toHaveTextContent("This conversation's runtime cannot be recovered");
    expect(alert).toHaveTextContent("The Session runtime no longer exists.");
    expect(alert).toHaveTextContent("Start another conversation. This one can still be read.");
    expect(composer()).toBeDisabled();

    const reads = getSession.mock.calls.length;
    await tick(LIFECYCLE_POLL_MS * 3);
    expect(getSession.mock.calls.length).toBe(reads);
  });

  it("offers forking only when a saved snapshot can fork", async () => {
    lifecycle = LOST;
    checkpointState = CheckpointState.READY;
    renderPage();
    await waitFor(() =>
      expect(screen.getByTestId("conversation-not-ready")).toHaveTextContent("fork a saved snapshot from the transcript"),
    );
  });
});
