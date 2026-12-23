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
import { paths } from "@/router/routes";
import type { ConversationMessage } from "@/api";

// The transcript is the conversation client's, which has its own tests: this page's
// part is what it draws around it and what continuing sends.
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

import { CONTINUE_AS_FORK, NOT_FOUND_DETAIL, NOT_FOUND_TITLE, SharedAgentPage } from "./SharedAgentPage";

const CONTINUE = "shared-agent-continue";

interface ForkCall {
  requestId: string;
  checkpointId: string;
  token: string | null;
}

/** Opens a share link over a controller whose ForkSession answers with `fork`. */
function openSharedPage({
  forkable = true,
  stopped = false,
  name = "",
  fork = () => "forked-session",
}: { forkable?: boolean; stopped?: boolean; name?: string; fork?: (call: ForkCall, attempt: number) => string } = {}) {
  const calls: ForkCall[] = [];
  const session = { id: "conv-1", name, agent: { ref: { namespace: "team-a", name: "assistant" } } };
  setApiTransport(createRouterTransport(({ service }) => {
    service(SessionService, {
      listSessions: (_request, context) => {
        expect(context.requestHeader.get("X-Share-Token")).toBe("tok-abc");
        if (stopped) throw new ConnectError("invalid or expired share token", Code.PermissionDenied);
        return { sessions: [session] };
      },
      getSession: (request, context) => {
        expect(request.sessionId).toBe("conv-1");
        expect(context.requestHeader.get("X-Share-Token")).toBe("tok-abc");
        return { session, share: { allowFork: forkable } };
      },
    });
    service(CheckpointService, {
      forkSession: (request, context) => {
        const call = {
          requestId: request.requestId,
          checkpointId: request.checkpointId,
          token: context.requestHeader.get("X-Share-Token"),
        };
        calls.push(call);
        return { session: { id: fork(call, calls.length) } };
      },
    });
  }));
  render(
    <ThemeProvider theme={themeFor("dark")}>
      <SWRConfig value={{ provider: () => new Map(), shouldRetryOnError: false }}>
        <MemoryRouter initialEntries={["/shared/tok-abc"]}>
          <Routes>
            <Route path={paths.sharedAgent} element={<SharedAgentPage />} />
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

  it("Given a read-only link, when it is opened, then the conversation is shown with nothing to continue it", async () => {
    openSharedPage({ forkable: false });

    expect(await screen.findByTestId("shared-agent-notice")).toHaveTextContent("Shared with you");
    await screen.findByText("Deployed");
    expect(screen.getByTestId("shared-agent-read-only")).toHaveTextContent("This shared conversation is read-only.");
    expect(screen.queryByTestId(CONTINUE)).not.toBeInTheDocument();
    expect(screen.queryByRole("textbox")).not.toBeInTheDocument();
  });

  it("Given a link that allows forking, when the reader continues, then only the link is sent and their copy opens", async () => {
    const calls = openSharedPage();

    const button = await screen.findByTestId(CONTINUE);
    expect(button).toHaveTextContent(CONTINUE_AS_FORK);
    expect(screen.queryByTestId("shared-agent-read-only")).not.toBeInTheDocument();
    fireEvent.click(button);

    expect(await screen.findByTestId("left-for")).toBeInTheDocument();
    expect(calls).toEqual([{ requestId: expect.any(String), checkpointId: "", token: "tok-abc" }]);
  });

  it("Given a link that was stopped, when it is opened, then the page says only that the conversation was not found", async () => {
    openSharedPage({ stopped: true });

    const error = await screen.findByTestId("shared-agent-error");
    expect(error).toHaveTextContent(NOT_FOUND_TITLE);
    expect(error).toHaveTextContent(NOT_FOUND_DETAIL);
    expect(error).not.toHaveTextContent("expired");
    expect(screen.queryByText("Deployed")).not.toBeInTheDocument();
  });

  it("Given a fork that failed halfway, when the reader continues again, then the same request is sent so the controller finishes it", async () => {
    const calls = openSharedPage({
      fork: (_call, attempt) => {
        if (attempt === 1) throw new ConnectError("substrate unavailable", Code.Unavailable);
        return "forked-session";
      },
    });

    fireEvent.click(await screen.findByTestId(CONTINUE));
    expect(await screen.findByTestId("shared-agent-fork-error")).toHaveTextContent("substrate unavailable");
    fireEvent.click(screen.getByTestId(CONTINUE));

    expect(await screen.findByTestId("left-for")).toBeInTheDocument();
    expect(calls[1].requestId).toBe(calls[0].requestId);
  });

  it.each([
    ["names a fork the reader deleted", Code.FailedPrecondition, "request_id belongs to a deleted Session"],
    ["was used for another fork", Code.AlreadyExists, "request_id was already used for a different Session"],
  ])("Given a request the controller says %s, when the reader continues again, then a new request is sent", async (_name, code, message) => {
    const calls = openSharedPage({
      fork: (_call, attempt) => {
        if (attempt === 1) throw new ConnectError(message, code);
        return "forked-session";
      },
    });

    fireEvent.click(await screen.findByTestId(CONTINUE));
    expect(await screen.findByTestId("shared-agent-fork-error")).toHaveTextContent(message);
    fireEvent.click(screen.getByTestId(CONTINUE));

    expect(await screen.findByTestId("left-for")).toBeInTheDocument();
    expect(calls[1].requestId).not.toBe(calls[0].requestId);
  });

  it.each([
    ["the name its owner gave it", "Release checklist", "Release checklist"],
    ["a title from its first message when it has no name", "", "Deploy it"],
  ])("Given a shared conversation, when a reader opens the link, then the page is titled with %s", async (_case, name, title) => {
    openSharedPage({ name });

    expect(await screen.findByRole("heading", { name: title })).toBeInTheDocument();
  });
});
