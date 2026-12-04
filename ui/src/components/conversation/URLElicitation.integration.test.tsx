import { create } from "@bufbuild/protobuf";
import { Code, ConnectError, createRouterTransport } from "@connectrpc/connect";
import { ThemeProvider } from "@emotion/react";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, describe, expect, it } from "vitest";
import { resetConversationClient, setConversationClientFactory, useConversation } from "@/api";
import { A2AGrpcConversationClient } from "@/api/conversation/a2aGrpcConversationClient";
import { HITL_EXTENSION_URI } from "@/api/conversation/hitl";
import { setApiTransport } from "@/api/transport";
import { A2AService, Role, TaskSchema, TaskState, type SendMessageRequest } from "@/generated/a2a_pb";
import { themeFor } from "@/theme/theme";
import { AskUserPrompt } from "./AskUserPrompt";
import { URLElicitationRecord } from "./URLElicitationRecord";

const conversation = { id: "session-1", agent: "team-a/assistant" };
const metadata = { [HITL_EXTENSION_URI]: {
  type: "url_elicitation_request", id: "confirmation-1", server: "calendar",
  url: "https://login.example/connect?state=opaque", nested: { subagent_name: "planner" },
} };

function Panel() {
  const controller = useConversation(conversation);
  return <ThemeProvider theme={themeFor("dark")}>
    {controller.pendingQuestion ? <AskUserPrompt request={controller.pendingQuestion} isBusy={controller.phase === "streaming"} onAnswer={controller.answerQuestion} onToolApproval={controller.answerToolApproval} onURLElicitation={controller.answerURLElicitation} onDismiss={controller.dismissQuestion} /> : null}
    {controller.messages.flatMap((message) => message.parts.map((part, index) => part.kind === "url_elicitation" ? <URLElicitationRecord key={`${message.id}:${index}`} part={part} /> : null))}
  </ThemeProvider>;
}

afterEach(() => {
  resetConversationClient();
  setApiTransport(undefined);
});

describe("URL elicitation over A2A", () => {
  it.each([["I've completed this", "accept"], ["Decline", "decline"], ["Cancel", "cancel"]])("resumes the original task with %s and preserves its history", async (label, action) => {
    const task = create(TaskSchema, {
      id: "task-1", contextId: conversation.id,
      status: { state: TaskState.INPUT_REQUIRED, message: {
        messageId: "url-request", role: Role.AGENT, metadata, extensions: [HITL_EXTENSION_URI],
        parts: [{ content: { case: "text", value: "Protocol fallback must stay hidden" } }],
      } },
    });
    const received: SendMessageRequest[] = [];
    let activeHeader: string | null = null;
    setApiTransport(createRouterTransport(({ service }) => {
      service(A2AService, {
        listTasks: () => ({ tasks: [task] }),
        sendStreamingMessage: async function* (request, context) {
          received.push(request);
          activeHeader = context.requestHeader.get("A2A-Extensions");
          task.history.push(task.status!.message!, request.message!);
          task.status = { ...task.status!, state: TaskState.COMPLETED, message: undefined };
          yield { payload: { case: "task", value: task } };
        },
      });
    }));
    setConversationClientFactory(() => new A2AGrpcConversationClient());
    const view = render(<Panel />);
    await screen.findByRole("link", { name: "Open link" });
    expect(screen.queryByText("Protocol fallback must stay hidden")).toBeNull();
    fireEvent.click(screen.getByRole("link", { name: "Open link" }));
    expect(received).toHaveLength(0);
    fireEvent.click(screen.getByRole("button", { name: label }));
    await waitFor(() => expect(received).toHaveLength(1));
    expect(received[0].message).toMatchObject({ taskId: "task-1", extensions: [HITL_EXTENSION_URI], metadata: {
      [HITL_EXTENSION_URI]: { type: "url_elicitation_response", id: "confirmation-1", action },
    } });
    expect(activeHeader).toBe(HITL_EXTENSION_URI);
    await waitFor(() => expect(screen.queryByTestId("conversation-awaiting-reply")).toBeNull());
    expect(await screen.findAllByTestId("conversation-url-elicitation-record")).toHaveLength(1);
    view.unmount();
    render(<Panel />);
    expect(await screen.findAllByTestId("conversation-url-elicitation-record")).toHaveLength(1);
    expect(screen.getByText("Requested by planner")).toBeTruthy();
    expect(screen.queryByRole("link")).toBeNull();
    expect(screen.queryByText("Protocol fallback must stay hidden")).toBeNull();
  });

  it("restores the request after a rejected reply", async () => {
    const task = create(TaskSchema, { id: "task-1", contextId: conversation.id, status: {
      state: TaskState.INPUT_REQUIRED, message: { role: Role.AGENT, metadata, extensions: [HITL_EXTENSION_URI] },
    } });
    let attempts = 0;
    setApiTransport(createRouterTransport(({ service }) => {
      service(A2AService, {
        listTasks: () => ({ tasks: [task] }),
        // eslint-disable-next-line require-yield
        sendStreamingMessage: async function* () {
          attempts++;
          throw new ConnectError("request was refused", Code.InvalidArgument);
        },
      });
    }));
    setConversationClientFactory(() => new A2AGrpcConversationClient());
    render(<Panel />);
    fireEvent.click(await screen.findByRole("button", { name: "I've completed this" }));
    await waitFor(() => expect(attempts).toBe(1));
    await waitFor(() => expect(screen.getByRole("button", { name: "I've completed this" })).toBeEnabled());
    expect(screen.queryByTestId("conversation-url-elicitation-record")).toBeNull();
  });
});
