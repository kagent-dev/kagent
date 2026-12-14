import { ThemeProvider } from "@emotion/react";
import { render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { themeFor } from "@/theme/theme";
import { AppExtensionsProvider } from "@/appExtensions";
import type { ConversationPartRendererProps } from "@/appExtensions";
import type { ConversationMessage } from "@/api";
import { ConversationMessageItem } from "./ConversationMessageItem";

describe("ConversationMessageItem interaction layout", () => {
  it("renders a JSON DataPart as the agent's structured result, not a tool result", () => {
    render(
      <ThemeProvider theme={themeFor("dark")}>
        <ConversationMessageItem
          message={{
            id: "answer-1",
            role: "agent",
            createdAt: "2026-09-03T00:00:00Z",
            parts: [
              {
                kind: "data",
                dataKind: "structured_output",
                data: { status: "success", payload: { customerId: "12345" } },
                mediaType: "application/json",
                metadata: { "kagent.dev/a2a/output-schema-sha256": "abc123456789" },
              },
            ],
          }}
        />
      </ThemeProvider>,
    );

    expect(screen.getByTestId("conversation-structured-output")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Copy JSON" })).toBeInTheDocument();
    expect(screen.queryByTestId("conversation-tool-result")).not.toBeInTheDocument();
  });

  it("gives a short user-carried ask_user record the full notification lane", () => {
    render(
      <ThemeProvider theme={themeFor("dark")}>
        <ConversationMessageItem
          message={{
            id: "answer-1",
            role: "user",
            createdAt: "2026-09-03T00:00:00Z",
            parts: [
              {
                kind: "ask_user",
                interaction: {
                  questions: [
                    { question: "Continue?", choices: ["Yes", "No"], multiple: false },
                  ],
                  answers: [["No"]],
                },
              },
            ],
          }}
        />
      </ThemeProvider>,
    );

    expect(getComputedStyle(screen.getByTestId("conversation-message-content")).width).toBe("100%");
    expect(getComputedStyle(screen.getByTestId("conversation-message")).justifyItems).toBe("start");
  });

  it("draws a tool decision in the full lane, where its prompt stood", () => {
    render(
      <ThemeProvider theme={themeFor("dark")}>
        <ConversationMessageItem
          message={{
            id: "decision-1",
            role: "user",
            createdAt: "2026-09-03T00:00:00Z",
            parts: [
              {
                kind: "tool_approval",
                approval: {
                  tools: [{ id: "approval-1", name: "delete_pod", args: {} }],
                  decisions: [{ id: "approval-1", approved: false }],
                },
              },
            ],
          }}
        />
      </ThemeProvider>,
    );

    expect(getComputedStyle(screen.getByTestId("conversation-message-content")).width).toBe("100%");
    expect(getComputedStyle(screen.getByTestId("conversation-message")).justifyItems).toBe("start");
  });
});

describe("ConversationMessageItem part renderers", () => {
  const message: ConversationMessage = {
    id: "answer-1",
    role: "agent",
    taskId: "task-1",
    createdAt: "2026-09-03T00:00:00Z",
    parts: [
      { kind: "text", text: "Hello **there**" },
      { kind: "data", dataKind: "tool_call", data: { name: "lookup", id: "call_1", args: {} } },
    ],
  };

  function renderMessage(ui: React.ReactNode) {
    return render(<ThemeProvider theme={themeFor("dark")}>{ui}</ThemeProvider>);
  }

  it("uses an extension's renderer for its key and the core one for the rest", () => {
    const TextRenderer = ({ part, role, messageId, taskId, conversationId }: ConversationPartRendererProps<"text">) => (
      <p data-testid="custom-text">{[part.text, role, messageId, taskId, conversationId].join("|")}</p>
    );

    renderMessage(
      <AppExtensionsProvider
        extensions={[{ id: "x", name: "X", conversationPartRenderers: { text: TextRenderer } }]}
      >
        <ConversationMessageItem message={message} conversationId="conversation-1" />
      </AppExtensionsProvider>,
    );

    expect(screen.getByTestId("custom-text")).toHaveTextContent(
      "Hello **there**|agent|answer-1|task-1|conversation-1",
    );
    expect(screen.queryByTestId("conversation-message-text")).not.toBeInTheDocument();
    expect(screen.getByTestId("conversation-tool-call")).toBeInTheDocument();
  });

  it("renders the core text part when no extension replaces text", () => {
    renderMessage(<ConversationMessageItem message={message} />);

    expect(screen.getByTestId("conversation-message-text")).toContainHTML("<strong>there</strong>");
  });

  it("draws the agent's reply straight on the page, with no card around it", () => {
    renderMessage(<ConversationMessageItem message={message} />);

    const reply = getComputedStyle(screen.getByTestId("conversation-message-text"));
    expect(reply.padding).toBe("0px");
    expect(reply.borderStyle).not.toBe("solid");
    expect(reply.backgroundColor).toBe("rgba(0, 0, 0, 0)");
  });

  it("never hands an empty text part to an extension renderer", () => {
    const TextRenderer = () => <p data-testid="custom-text" />;
    renderMessage(
      <AppExtensionsProvider
        extensions={[{ id: "x", name: "X", conversationPartRenderers: { text: TextRenderer } }]}
      >
        <ConversationMessageItem message={{ ...message, parts: [{ kind: "text", text: "" }] }} />
      </AppExtensionsProvider>,
    );

    expect(screen.queryByTestId("custom-text")).not.toBeInTheDocument();
    expect(screen.getByTestId("conversation-message-pending")).toBeInTheDocument();
  });
});

describe("ConversationMessageItem sent time", () => {
  const message: ConversationMessage = {
    id: "question-1",
    role: "user",
    createdAt: "2026-11-20T14:41:00.000Z",
    parts: [{ kind: "text", text: "Why is checkout crashlooping?" }],
  };
  const sentAt = new Date(message.createdAt!);

  function renderMessage(ui: React.ReactNode) {
    return render(<ThemeProvider theme={themeFor("dark")}>{ui}</ThemeProvider>);
  }

  it("shows when it was sent beside the sender's label", () => {
    renderMessage(<ConversationMessageItem message={message} sentAt={sentAt} />);

    const time = screen.getByTestId("conversation-message-time");
    expect(time).toHaveAttribute("dateTime", "2026-11-20T14:41:00.000Z");
    expect(time.textContent).toMatch(/\d{1,2}[:.]\d{2}/);
    expect(time.parentElement).toHaveTextContent("You");
  });

  it("shows no time for a continuation, which has no label to sit beside", () => {
    renderMessage(<ConversationMessageItem message={message} sentAt={sentAt} isContinuation />);

    expect(screen.queryByTestId("conversation-message-time")).not.toBeInTheDocument();
  });
});
