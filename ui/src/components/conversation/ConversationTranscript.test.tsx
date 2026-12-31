import { ThemeProvider } from "@emotion/react";
import { fireEvent, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { themeFor } from "@/theme/theme";
import type { ConversationController, ConversationMessage } from "@/api";
import { ConversationTranscript } from "./ConversationTranscript";

const message = (id: string, role: "user" | "agent", text: string): ConversationMessage =>
  ({ id, role, taskId: "t1", parts: [{ kind: "text", text }], createdAt: "2026-01-01T00:00:00Z" });

const history = [message("u1", "user", "first"), message("a1", "agent", "reply")];

const controller = (overrides: Partial<ConversationController> = {}) =>
  ({
    messages: history,
    isLoadingHistory: false,
    turnPhase: "idle",
    phase: "idle",
    retry: vi.fn(async () => {}),
    answerToolApproval: vi.fn(async () => {}),
    ...overrides,
  }) as unknown as ConversationController;

/** Renders the transcript with a 1000px conversation in a 200px box, scrolled up to 100. */
function renderScrolledUp(conversation: ConversationController) {
  const page = (props: { conversation: ConversationController; sentCount?: number }) => (
    <ThemeProvider theme={themeFor("dark")}>
      <ConversationTranscript {...props} />
    </ThemeProvider>
  );
  const { container, rerender } = render(page({ conversation }));
  const box = container.firstElementChild as HTMLElement;
  let top = 0;
  Object.defineProperty(box, "scrollHeight", { configurable: true, get: () => 1000 });
  Object.defineProperty(box, "clientHeight", { configurable: true, get: () => 200 });
  Object.defineProperty(box, "scrollTop", {
    configurable: true,
    get: () => top,
    set: (value: number) => {
      top = Math.min(value, 800);
    },
  });
  top = 800;
  fireEvent.scroll(box);
  top = 100;
  fireEvent.scroll(box);
  return { top: () => top, rerender: (props: Parameters<typeof page>[0]) => rerender(page(props)) };
}

describe("ConversationTranscript scrolling", () => {
  it("jumps to the foot when the reader sends, but not when a reply grows while they are scrolled up", () => {
    const view = renderScrolledUp(controller());

    view.rerender({ conversation: controller({ messages: [...history, message("a2", "agent", "more")] }) });
    expect(view.top()).toBe(100);

    view.rerender({ conversation: controller(), sentCount: 1 });
    expect(view.top()).toBe(800);
  });

  it("jumps to the foot when the reader retries a failed turn", () => {
    const conversation = controller({ turnError: new Error("boom") });
    const view = renderScrolledUp(conversation);

    fireEvent.click(screen.getByRole("button", { name: "Retry" }));
    expect(conversation.retry).toHaveBeenCalled();
    expect(view.top()).toBe(800);
  });

  it("jumps to the foot when the reader answers an approval", () => {
    const conversation = controller({
      pendingQuestion: {
        kind: "tool_approval",
        taskId: "t1",
        tools: [{ id: "approval-1", name: "delete_pod", args: {} }],
      },
    });
    const view = renderScrolledUp(conversation);

    fireEvent.click(screen.getByTestId("conversation-approval-approve"));
    expect(conversation.answerToolApproval).toHaveBeenCalled();
    expect(view.top()).toBe(800);
  });
});

describe("ConversationTranscript sent times", () => {
  const sent = (id: string, role: "user" | "agent", taskId: string, createdAt?: Date): ConversationMessage =>
    ({ id, role, taskId, parts: [{ kind: "text", text: id }], createdAt: createdAt?.toISOString() });

  beforeEach(() => {
    vi.useFakeTimers({ toFake: ["Date"] });
    vi.setSystemTime(new Date(2026, 10, 20, 15, 0));
  });
  afterEach(() => vi.useRealTimers());

  it("opens each day above its first message and times each sender's label", () => {
    const messages = [
      sent("u1", "user", "t1", new Date(2026, 10, 19, 12, 0)),
      sent("a1", "agent", "t1", new Date(2026, 10, 19, 12, 1)),
      // The same sender in the same turn continues under the label above.
      sent("a1-more", "agent", "t1", new Date(2026, 10, 19, 12, 2)),
      sent("u2", "user", "t2", new Date(2026, 10, 20, 9, 0)),
      sent("a2", "agent", "t2"),
    ];

    render(
      <ThemeProvider theme={themeFor("dark")}>
        <ConversationTranscript conversation={controller({ messages })} />
      </ThemeProvider>,
    );

    expect(
      screen.getAllByTestId("conversation-day-separator").map((separator) => [
        separator.textContent,
        separator.nextElementSibling?.getAttribute("data-message-id"),
      ]),
    ).toEqual([
      ["Yesterday", "u1"],
      ["Today", "u2"],
    ]);
    expect(
      screen
        .getAllByTestId("conversation-message-time")
        .map((time) => time.closest("article")?.getAttribute("data-message-id")),
    ).toEqual(["u1", "a1", "u2"]);
  });
});
