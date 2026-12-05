import { ThemeProvider } from "@emotion/react";
import { fireEvent, render, screen } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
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

describe("ConversationTranscript report_blocker calls", () => {
  it("draws no message for a lone report_blocker call, whose result card shows it", () => {
    const call = (id: string, name: string): ConversationMessage => ({
      id, role: "agent", taskId: "t1", createdAt: "2026-01-01T00:00:00Z",
      parts: [{ kind: "data", dataKind: "tool_call", data: { id: `call-${id}`, name, args: {} } }],
    });
    render(
      <ThemeProvider theme={themeFor("dark")}>
        <ConversationTranscript
          conversation={controller({ messages: [message("u1", "user", "first"), call("c1", "mcp__kagent_actor__report_blocker"), message("a1", "agent", "reply"), call("c2", "k8s_get_pods")] })}
        />
      </ThemeProvider>,
    );

    const drawn = screen.getAllByTestId("conversation-message").map((article) => article.getAttribute("data-message-id"));
    expect(drawn).toEqual(["u1", "a1", "c2"]);
    expect(screen.getByTestId("conversation-tool-call")).toHaveAttribute("data-tool-name", "k8s_get_pods");
    expect(screen.getByText("Agent")).toBeInTheDocument();
  });
});
