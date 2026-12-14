import { fireEvent, render, screen } from "@testing-library/react";
import { ThemeProvider } from "@emotion/react";
import { MemoryRouter, Route, Routes } from "react-router-dom";
import { SWRConfig } from "swr";
import { afterEach, describe, expect, it, vi } from "vitest";
import { Code, ConnectError, createRouterTransport } from "@connectrpc/connect";
import { CheckpointService } from "@/generated/kagent/api/v1/checkpoints_pb";
import { SessionService } from "@/generated/kagent/api/v1/sessions_pb";
import { setApiTransport } from "@/api/transport";
import { themeFor } from "@/theme/theme";
import type { ConversationMessage } from "@/api";

// The transcript is the conversation client's, which has its own tests: this page's
// part is what it draws around it and what Fork sends.
vi.mock("@/api/hooks/useConversation", () => ({
  useConversation: () => ({
    messages: [
      { id: "u1", role: "user", taskId: "turn-a", parts: [{ kind: "text", text: "Deploy it" }], createdAt: "2026-01-01T00:00:00Z" },
      { id: "a1", role: "agent", taskId: "turn-a", parts: [{ kind: "text", text: "Deployed" }], createdAt: "2026-01-01T00:00:01Z" },
    ] satisfies ConversationMessage[],
    isLoadingHistory: false,
    turnPhase: "idle",
    phase: "idle",
    refreshTranscript: vi.fn(),
  }),
}));
vi.mock("@/api/hooks/useLiveTranscript", () => ({ useLiveTranscript: vi.fn() }));

import { SharedAgentPage } from "./SharedAgentPage";

const CHECKPOINT = "22222222-2222-4222-8222-222222222222";
const FORK_BUTTON = `conversation-checkpoint-fork-${CHECKPOINT}`;

interface ForkCall {
  requestId: string;
  token: string | null;
}

/** Opens the shared page over a controller whose ForkSession answers with `fork`. */
function openSharedPage({
  forkable = true,
  name = "",
  fork = () => "forked-session",
}: { forkable?: boolean; name?: string; fork?: (call: ForkCall, attempt: number) => string } = {}) {
  const calls: ForkCall[] = [];
  setApiTransport(createRouterTransport(({ service }) => {
    service(SessionService, {
      getSession: (request, context) => {
        expect(context.requestHeader.get("X-Share-Token")).toBe("tok-abc");
        return { session: {
          id: request.sessionId,
          name,
          agent: { ref: { namespace: "team-a", name: "assistant" } },
          share: forkable ? { forkCheckpointId: CHECKPOINT, forkHeadTaskId: "turn-a", forkCheckpointName: "Before deploy" } : {},
        } };
      },
    });
    service(CheckpointService, {
      forkSession: (request, context) => {
        expect(request.checkpointId).toBe(CHECKPOINT);
        const call = { requestId: request.requestId, token: context.requestHeader.get("X-Share-Token") };
        calls.push(call);
        return { session: { id: fork(call, calls.length) } };
      },
    });
  }));
  render(
    <ThemeProvider theme={themeFor("dark")}>
      <SWRConfig value={{ provider: () => new Map(), shouldRetryOnError: false }}>
        <MemoryRouter initialEntries={["/shared/agent/conv-1/tok-abc"]}>
          <Routes>
            <Route path="/shared/agent/:id/:token" element={<SharedAgentPage />} />
            <Route path="*" element={<LocationProbe />} />
          </Routes>
        </MemoryRouter>
      </SWRConfig>
    </ThemeProvider>,
  );
  return calls;
}

/** Stands in for wherever the fork opens, so leaving the shared page is observable. */
function LocationProbe() {
  return <div data-testid="left-for" />;
}

describe("SharedAgentPage", () => {
  afterEach(() => setApiTransport(undefined));

  it("Given a read-only link, when it is opened, then nothing offers a fork", async () => {
    openSharedPage({ forkable: false });

    expect(await screen.findByTestId("shared-agent-notice")).toHaveTextContent("read-only");
    await screen.findByText("Deployed");
    expect(screen.queryByTestId(FORK_BUTTON)).not.toBeInTheDocument();
  });

  it("Given a link that allows forking, when the reader forks, then the link is spent and their copy opens", async () => {
    const calls = openSharedPage();

    expect(await screen.findByTestId("shared-agent-notice")).toHaveTextContent(
      "You can fork it from the marked snapshot to continue in your own copy.",
    );
    expect(await screen.findByTestId(`conversation-checkpoint-subtitle-${CHECKPOINT}`)).toHaveTextContent("Before deploy");
    // The snapshot is the owner's: a reader forks it and does nothing else to it.
    expect(screen.queryByTestId(`conversation-checkpoint-delete-${CHECKPOINT}`)).not.toBeInTheDocument();
    expect(screen.queryByTestId(`conversation-checkpoint-rename-${CHECKPOINT}`)).not.toBeInTheDocument();
    expect(screen.queryByTestId(`conversation-checkpoint-share-${CHECKPOINT}`)).not.toBeInTheDocument();
    fireEvent.click(screen.getByTestId(FORK_BUTTON));

    expect(await screen.findByTestId("left-for")).toBeInTheDocument();
    expect(calls).toEqual([{ requestId: expect.any(String), token: "tok-abc" }]);
  });

  it("Given a fork that failed halfway, when the reader forks again, then the same request is sent so the controller finishes it", async () => {
    const calls = openSharedPage({
      fork: (_call, attempt) => {
        if (attempt === 1) throw new ConnectError("substrate unavailable", Code.Unavailable);
        return "forked-session";
      },
    });

    fireEvent.click(await screen.findByTestId(FORK_BUTTON));
    expect(await screen.findByTestId("shared-agent-fork-error")).toHaveTextContent("substrate unavailable");
    fireEvent.click(screen.getByTestId(FORK_BUTTON));

    expect(await screen.findByTestId("left-for")).toBeInTheDocument();
    // The link every time: the controller finishes a begun fork even when the
    // link has since been revoked, so the page has no reason to withhold it.
    expect(calls.map((call) => call.token)).toEqual(["tok-abc", "tok-abc"]);
    expect(calls[1].requestId).toBe(calls[0].requestId);
  });

  it.each([
    ["names a fork the reader deleted", Code.FailedPrecondition, "request_id belongs to a deleted Session"],
    ["was used for another fork", Code.AlreadyExists, "request_id was already used for a different Session"],
  ])("Given a request the controller says %s, when the reader forks again, then a new request is sent", async (_name, code, message) => {
    const calls = openSharedPage({
      fork: (_call, attempt) => {
        if (attempt === 1) throw new ConnectError(message, code);
        return "forked-session";
      },
    });

    fireEvent.click(await screen.findByTestId(FORK_BUTTON));
    expect(await screen.findByTestId("shared-agent-fork-error")).toHaveTextContent(message);
    fireEvent.click(screen.getByTestId(FORK_BUTTON));

    expect(await screen.findByTestId("left-for")).toBeInTheDocument();
    expect(calls[1].requestId).not.toBe(calls[0].requestId);
  });

  it("Given a link that no longer allows forking, when the reader forks, then the refusal is shown and nothing else is tried", async () => {
    const calls = openSharedPage({
      fork: () => {
        throw new ConnectError("invalid or expired share token", Code.PermissionDenied);
      },
    });

    fireEvent.click(await screen.findByTestId(FORK_BUTTON));

    expect(await screen.findByTestId("shared-agent-fork-error")).toHaveTextContent("invalid or expired share token");
    expect(calls).toEqual([{ requestId: expect.any(String), token: "tok-abc" }]);
    expect(screen.queryByTestId("left-for")).not.toBeInTheDocument();
  });

  it.each([
    ["the name its owner gave it", "Release checklist", "Release checklist"],
    ["a title from its first message when it has no name", "", "Deploy it"],
  ])("Given a shared conversation, when a reader opens the link, then the page is titled with %s", async (_case, name, title) => {
    openSharedPage({ name });

    expect(await screen.findByRole("heading", { name: title })).toBeInTheDocument();
  });
});
