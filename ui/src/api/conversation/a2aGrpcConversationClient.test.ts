/**
 * The behaviours the conversation client must keep, now that it reads proto rather than JSON.
 *
 * Its predecessor carried a large suite, most of which was about *decoding*: a keyed
 * union with no discriminator, enums spelled as `TASK_STATE_*`, parts with no `kind`,
 * two spellings of `role` in one stream, and frames split across chunk boundaries.
 * None of that exists over gRPC-Web — protobuf-es decodes the wire — so those tests
 * went with the code they guarded.
 *
 * What is tested here is the half that was never about the wire: turning a stream of
 * A2A events into the transcript a reader sees. Every case below was a bug found
 * against a live controller, and none of them is implied by the protocol.
 */

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { Code, ConnectError, createRouterTransport } from "@connectrpc/connect";
import type { ConnectRouter } from "@connectrpc/connect";
import { fromJson } from "@bufbuild/protobuf";
import { ValueSchema } from "@bufbuild/protobuf/wkt";
import {
  A2AService,
  Role,
  TaskState,
  type SendMessageRequest,
} from "@/generated/a2a_pb";
import { ErrorInfoSchema } from "@/generated/google/rpc/error_details_pb";
import { setApiTransport } from "../transport";
import { A2AGrpcConversationClient } from "./a2aGrpcConversationClient";
import { isSendNotAccepted, mayNeedRecovery, SEND_NOT_ACCEPTED, TURN_ACTIVE } from "../ApiError";
import { LinkFile } from "./attachments";
import { A2A_METADATA } from "./a2aMetadata";
import type { ConversationEvent, ConversationMessage } from "./types";

const CONVERSATION = {
  id: "6f1c9d20-1b7a-4a1e-9a3f-2c0d8e5b1a44",
  contextId: "6f1c9d20-1b7a-4a1e-9a3f-2c0d8e5b1a44",
  agent: "team-a/assistant",
};

afterEach(() => setApiTransport(undefined));

function serve(routes: (router: ConnectRouter) => void): void {
  setApiTransport(createRouterTransport(routes));
}

/** A text part, in the oneof shape the proto actually uses. */
const text = (value: string) => ({ content: { case: "text" as const, value } });

/**
 * A structured part, built as a real `google.protobuf.Value`.
 *
 * Not a plain object: `Part.data` is a bare `Value`, which protobuf-es represents as
 * a message with a `kind` oneof rather than flattening to JSON the way it does a
 * `Struct`. A fixture handing over a plain object is rejected outright — which is
 * the point, since the client reading one as if it were JSON is the bug this file
 * caught.
 */
const data = (
  value: Record<string, unknown>,
  options: { mediaType?: string; metadata?: Record<string, unknown> } = {},
) => {
  const partType = "args" in value
    ? "function_call"
    : "response" in value
      ? "function_response"
      : undefined;
  return {
    content: { case: "data" as const, value: fromJson(ValueSchema, value as never) },
    mediaType: options.mediaType ?? "",
    metadata:
      options.metadata ??
      (partType ? { [A2A_METADATA.partType]: partType } : undefined),
  };
};

/** A `working` status update carrying one message. */
function statusFrame(options: {
  taskId?: string;
  state?: TaskState;
  message?: {
    messageId: string;
    role: Role;
    parts: (
      | ReturnType<typeof text>
      | ReturnType<typeof data>
      | { content: { case: "raw"; value: Uint8Array }; filename: string; mediaType: string }
      | { content: { case: "url"; value: string }; filename: string; mediaType: string }
    )[];
    metadata?: Record<string, unknown>;
    extensions?: string[];
  };
  seconds?: bigint;
}) {
  return {
    payload: {
      case: "statusUpdate" as const,
      value: {
        taskId: options.taskId ?? "task-1",
        contextId: CONVERSATION.contextId,
        status: {
          state: options.state ?? TaskState.WORKING,
          message: options.message,
          timestamp: { seconds: options.seconds ?? 1767225600n, nanos: 0 },
        },
      },
    },
  };
}

/** Serves one scripted turn and returns everything the client emitted. */
async function turn(
  frames: unknown[],
  input: Partial<Parameters<A2AGrpcConversationClient["send"]>[0]> = {},
): Promise<ConversationEvent[]> {
  serve(({ service }) => {
    service(A2AService, {
      sendStreamingMessage: async function* () {
        for (const frame of frames) yield frame as never;
        // The gateway always ends a turn on a settled task; a stream without one is cut short.
        const last = frames.at(-1) as { payload?: { value?: { status?: { state?: TaskState } } } } | undefined;
        const state = last?.payload?.value?.status?.state;
        if (state === undefined || state === TaskState.WORKING || state === TaskState.SUBMITTED) {
          yield statusFrame({ state: TaskState.COMPLETED }) as never;
        }
      },
    });
  });

  const events: ConversationEvent[] = [];
  for await (const event of new A2AGrpcConversationClient().send({
    conversation: CONVERSATION,
    text: "why is checkout crashlooping?",
    ...input,
  })) {
    events.push(event);
  }
  return events;
}

/** The messages a turn put on screen, with deltas folded into them as `useConversation` does. */
function transcript(events: readonly ConversationEvent[]): ConversationMessage[] {
  const messages: ConversationMessage[] = [];
  for (const event of events) {
    if (event.type === "message") {
      const at = messages.findIndex((message) => message.id === event.message.id);
      if (at === -1) messages.push(event.message);
      else messages[at] = event.message;
    }
    if (event.type === "delta") {
      const target = messages.find((message) => message.id === event.messageId);
      const first = target?.parts[0];
      if (target && first?.kind === "text") {
        target.parts = [{ kind: "text", text: first.text + event.text }];
      }
    }
  }
  return messages;
}

function textOf(message: ConversationMessage): string {
  return message.parts
    .map((part) => (part.kind === "text" ? part.text : ""))
    .join("");
}

/**
 * What actually goes on the wire when a question is answered.
 *
 * Every assertion here is one of the four ways this fails **silently** — the turn
 * resumes, the agent replies, and the answer either never reached it or reached the
 * wrong question. There is no error to catch, so the request itself is the only
 * thing that can be measured.
 */
describe("A2AGrpcConversationClient.send, answering a question", () => {
  /** Captures the request the client built, and ends the turn. */
  async function sentRequest(
    input: Partial<Parameters<A2AGrpcConversationClient["send"]>[0]> = {},
  ): Promise<SendMessageRequest> {
    let captured: SendMessageRequest | undefined;
    serve(({ service }) => {
      service(A2AService, {
        // The turn ends without frames, which is what leaves the request itself as
        // the only thing to assert on.
        // eslint-disable-next-line require-yield
        sendStreamingMessage: async function* (request) {
          captured = request;
        },
      });
    });
    // Drained so the generator runs to completion; the frames are not the subject.
    for await (const event of new A2AGrpcConversationClient().send({
      conversation: CONVERSATION,
      text: "Medium",
      ...input,
    })) {
      void event;
    }
    if (!captured) throw new Error("the client sent nothing");
    return captured;
  }

  it("activates the extension on the call, which is what makes a question answerable at all", async () => {
    /*
     * Measured on a cluster, and the least obvious thing here: the header matters on
     * the call that *asks*, not on the call that reads. A turn sent without it parks
     * with the question as bare prose and no correlation id — nothing to render and
     * nothing to answer against — and re-reading it with the header does not recover
     * what was never attached. So it goes on every call this client makes.
     */
    let headers: Record<string, string> | undefined;
    serve(({ service }) => {
      service(A2AService, {
        // See above.
        // eslint-disable-next-line require-yield
        sendStreamingMessage: async function* (_request, context) {
          headers = Object.fromEntries(context.requestHeader.entries());
        },
      });
    });
    for await (const event of new A2AGrpcConversationClient().send({
      conversation: CONVERSATION,
      text: "anything",
    })) {
      void event;
    }
    expect(headers?.["a2a-version"]).toBe("1.0");
    expect(headers?.["a2a-extensions"]).toBe("https://kagent.dev/extensions/hitl/v1");
  });

  it("names the parked turn, so the answer resumes it instead of opening another", async () => {
    // Without the task id the gateway mints a fresh one, which it then refuses
    // because a question still stands — or, worse, starts a turn that leaves the
    // question unanswered while the send looks like it worked.
    const request = await sentRequest({ taskId: "parked-task" });
    expect(request.message?.taskId).toBe("parked-task");
  });

  it("declares the extension on the message, or the payload is never read", async () => {
    /*
     * `rawHitlMap` in `go/adk/pkg/a2a/hitl.go` checks `Extensions` before it looks
     * at `Metadata` at all. An answer that omits the declaration is forwarded to
     * the agent as ordinary text: the turn resumes, the agent replies, and the
     * structured answer was never delivered. Nothing reports it.
     */
    const request = await sentRequest({
      taskId: "parked-task",
      hitl: { "https://kagent.dev/extensions/hitl/v1": { type: "ask_user_response" } },
    });
    expect(request.message?.extensions).toEqual([
      "https://kagent.dev/extensions/hitl/v1",
    ]);
  });

  it("carries the answer under the extension's own URI, untouched", async () => {
    const payload = {
      "https://kagent.dev/extensions/hitl/v1": {
        type: "ask_user_response",
        id: "adk-1",
        answers: [{ answer: ["Medium"] }],
      },
    };
    const request = await sentRequest({ taskId: "parked-task", hitl: payload });
    expect(request.message?.metadata).toEqual(payload);
  });

  it("builds no ADK function_response parts — the runtime builds those", async () => {
    // A client-built one is rejected and the message forwarded as plain text, which
    // is the same silent failure again. The parts stay prose.
    const request = await sentRequest({
      taskId: "parked-task",
      hitl: { "https://kagent.dev/extensions/hitl/v1": { type: "ask_user_response" } },
    });
    expect(request.message?.parts).toHaveLength(1);
    expect(request.message?.parts[0]?.content.case).toBe("text");
  });

  it("declares nothing on an ordinary message", async () => {
    // The mirror, and the reason it is its own test: a message that declares the
    // extension with no payload under it, or names a task that is not parked, is
    // refused. An over-eager client would break every normal send.
    const request = await sentRequest();
    expect(request.message?.extensions).toEqual([]);
    expect(request.message?.taskId).toBe("");
  });
});

describe("A2AGrpcConversationClient.send", () => {
  it.each([TaskState.INPUT_REQUIRED, TaskState.AUTH_REQUIRED])(
    "reads tool approval directly from a task snapshot in state %s",
    async (state) => {
      const events = await turn([{
        payload: {
          case: "task",
          value: {
            id: "task-1",
            contextId: CONVERSATION.id,
            status: {
              state,
              message: {
                messageId: "approval-request",
                role: Role.AGENT,
                parts: [text("Allow describe?")],
                extensions: ["https://kagent.dev/extensions/hitl/v1"],
                metadata: {
                  "https://kagent.dev/extensions/hitl/v1": {
                    type: "tool_approval_request",
                    tools: [{ id: "call-1", name: "k8s_describe_resource", args: {} }],
                  },
                },
              },
            },
          },
        },
      }]);
      expect(transcript(events)).toEqual([]);
      expect(events).toContainEqual({
        type: "status",
        state: "input_required",
        taskId: "task-1",
        awaiting: {
          kind: "tool_approval",
          taskId: "task-1",
          tools: [{ id: "call-1", name: "k8s_describe_resource", args: {} }],
          hint: undefined,
          askedBy: undefined,
        },
      });
    },
  );

  it("reads ask-user choices directly from a task snapshot", async () => {
    const events = await turn([{
      payload: {
        case: "task",
        value: {
          id: "task-1",
          status: {
            state: TaskState.INPUT_REQUIRED,
            message: {
              messageId: "ask-request",
              role: Role.AGENT,
              parts: [text("Which database?")],
              extensions: ["https://kagent.dev/extensions/hitl/v1"],
              metadata: {
                "https://kagent.dev/extensions/hitl/v1": {
                  type: "ask_user_request",
                  id: "ask-1",
                  questions: [{ question: "Which database?", choices: ["PostgreSQL"] }],
                },
              },
            },
          },
        },
      },
    }]);
    expect(transcript(events)).toEqual([]);
    expect(events).toContainEqual({
      type: "status", state: "input_required", taskId: "task-1",
      awaiting: {
        kind: "ask_user", taskId: "task-1", requestId: "ask-1",
        questions: [{ question: "Which database?", choices: ["PostgreSQL"], multiple: false }],
        askedBy: undefined,
      },
    });
  });

  it("shows only the interactive card when ask_user parks the turn", async () => {
    const events = await turn([
      {
        payload: {
          case: "artifactUpdate",
          value: {
            taskId: "task-1",
            artifact: {
              artifactId: "ask-call",
              parts: [data({ name: "ask_user", args: { questions: [] } })],
            },
          },
        },
      },
      statusFrame({
        state: TaskState.INPUT_REQUIRED,
        message: {
          messageId: "ask-request",
          role: Role.AGENT,
          parts: [text("What size would you like?")],
          extensions: ["https://kagent.dev/extensions/hitl/v1"],
          metadata: {
            "https://kagent.dev/extensions/hitl/v1": {
              type: "ask_user_request",
              id: "ask-1",
              questions: [{ question: "What size?", choices: ["Large"] }],
            },
          },
        },
      }),
    ]);

    expect(transcript(events)).toEqual([]);
    expect(events).toContainEqual({
      type: "status",
      state: "input_required",
      taskId: "task-1",
      awaiting: {
        kind: "ask_user",
        taskId: "task-1",
        requestId: "ask-1",
        questions: [{ question: "What size?", choices: ["Large"], multiple: false }],
        askedBy: undefined,
      },
    });
  });

  it("does not render ADK's confirmation-required FunctionResponse as an error", async () => {
    const events = await turn([
      statusFrame({
        message: {
          messageId: "confirmation-result",
          role: Role.AGENT,
          parts: [
            data({
              name: "k8s_get_resources",
              response: {
                error:
                  'error tool "k8s_get_resources" requires confirmation, please approve or reject',
              },
            }),
          ],
        },
      }),
    ]);

    expect(transcript(events)).toEqual([]);
  });

  it("keeps a structured approval request out of the message transcript", async () => {
    const events = await turn([
      statusFrame({
        state: TaskState.INPUT_REQUIRED,
        message: {
          messageId: "approval-request",
          role: Role.AGENT,
          parts: [text("Tool request approval")],
          extensions: ["https://kagent.dev/extensions/hitl/v1"],
          metadata: {
            "https://kagent.dev/extensions/hitl/v1": {
              type: "tool_approval_request",
              tools: [{ id: "approval-1", name: "delete_pod", args: {} }],
            },
          },
        },
      }),
    ]);

    expect(transcript(events)).toEqual([]);
    expect(events).toContainEqual({
      type: "status",
      state: "input_required",
      taskId: "task-1",
      awaiting: {
        kind: "tool_approval",
        taskId: "task-1",
        tools: [{ id: "approval-1", name: "delete_pod", args: {} }],
        hint: undefined,
        askedBy: undefined,
      },
    });
  });

  it.each([TaskState.INPUT_REQUIRED, TaskState.AUTH_REQUIRED])(
    "keeps a URL elicitation out of the message transcript in state %s",
    async (state) => {
      const events = await turn([
        statusFrame({
          state,
          message: {
            messageId: "url-request",
            role: Role.AGENT,
            parts: [text("github asks: Sign in https://gateway.example/start")],
            extensions: ["https://kagent.dev/extensions/hitl/v1"],
            metadata: {
              "https://kagent.dev/extensions/hitl/v1": {
                type: "url_elicitation_request",
                id: "confirm-1",
                server: "github",
                message: "Sign in",
                url: "https://gateway.example/start",
              },
            },
          },
        }),
      ]);

      expect(transcript(events)).toEqual([]);
      expect(events).toContainEqual({
        type: "status",
        state: "input_required",
        taskId: "task-1",
        awaiting: {
          kind: "url_elicitation",
          taskId: "task-1",
          requestId: "confirm-1",
          server: "github",
          message: "Sign in",
          url: "https://gateway.example/start",
        },
      });
    },
  );

  it("does not let echoed fallback text replace a locally rendered decision", async () => {
    const events = await turn(
      [
        statusFrame({
          state: TaskState.SUBMITTED,
          message: {
            messageId: "approval-response",
            role: Role.USER,
            parts: [text("Approved: delete_pod")],
            extensions: ["https://kagent.dev/extensions/hitl/v1"],
            metadata: {
              "https://kagent.dev/extensions/hitl/v1": {
                type: "tool_approval_response",
                approvals: [{ id: "approval-1", approved: true }],
              },
            },
          },
        }),
      ],
      { messageId: "approval-response" },
    );

    expect(transcript(events)).toEqual([]);
  });

  it("delivers the user's own message exactly once", async () => {
    const echoed = {
      messageId: "m-user",
      role: Role.USER,
      parts: [text("why is checkout crashlooping?")],
    };
    const events = await turn([
      statusFrame({ state: TaskState.SUBMITTED, message: echoed }),
      // The same message again, which the runtime does send: the transport is what
      // puts it on screen, so delivering it twice printed the reader's own question
      // twice.
      statusFrame({ state: TaskState.WORKING, message: echoed }),
    ]);

    const user = transcript(events).filter((message) => message.role === "user");
    expect(user).toHaveLength(1);
    expect(textOf(user[0])).toBe("why is checkout crashlooping?");
  });

  it("does not deliver the answer twice when an artifact repeats it", async () => {
    // The reply arrives as status text and again as the final artifact.
    const events = await turn([
      statusFrame({
        state: TaskState.COMPLETED,
        message: {
          messageId: "m-agent",
          role: Role.AGENT,
          parts: [text("3 pods are running.")],
        },
      }),
      {
        payload: {
          case: "artifactUpdate" as const,
          value: {
            taskId: "task-1",
            contextId: CONVERSATION.contextId,
            artifact: {
              artifactId: "a-1",
              parts: [text("3 pods are running.")],
            },
            lastChunk: true,
          },
        },
      },
    ]);

    const agent = transcript(events).filter((message) => message.role === "agent");
    expect(agent).toHaveLength(1);
  });

  it("still shows an artifact that says something new", async () => {
    // The dedupe is on the text, not on the shape, so an agent that only ever sends
    // artifacts still works.
    const events = await turn([
      {
        payload: {
          case: "artifactUpdate" as const,
          value: {
            taskId: "task-1",
            contextId: CONVERSATION.contextId,
            artifact: { artifactId: "a-1", parts: [text("Only in the artifact.")] },
            lastChunk: true,
          },
        },
      },
    ]);

    const agent = transcript(events).filter((message) => message.role === "agent");
    expect(agent).toHaveLength(1);
    expect(textOf(agent[0])).toBe("Only in the artifact.");
  });

  it("streams a reply arriving as appended artifact chunks", async () => {
    /*
     * The frames below are the shape captured from the controller on 2026-08-24,
     * for the prompt "Say exactly: alpha beta gamma" — one artifactId for the whole
     * reply, one frame per token, `append` on every frame after the first, and a
     * final frame repeating the whole answer.
     *
     * Read as whole messages under that shared id they replaced one another, so the
     * transcript showed a single token at a time and then the entire answer at the
     * moment the turn completed. That is the reported symptom: streaming that does
     * not preserve what it streamed.
     */
    const chunk = (value: string, flags: { append?: boolean; lastChunk?: boolean } = {}) => ({
      payload: {
        case: "artifactUpdate" as const,
        value: {
          taskId: "task-1",
          contextId: CONVERSATION.contextId,
          artifact: { artifactId: "a-1", parts: [text(value)] },
          ...flags,
        },
      },
    });

    const events = await turn([
      statusFrame({ state: TaskState.WORKING }),
      chunk("alpha"),
      chunk(" beta", { append: true }),
      chunk(" gamma", { append: true }),
      chunk("alpha beta gamma", { lastChunk: true }),
      statusFrame({ state: TaskState.COMPLETED }),
    ]);

    const agent = transcript(events).filter((message) => message.role === "agent");
    expect(agent, "one reply, not one message per token").toHaveLength(1);
    expect(textOf(agent[0])).toBe("alpha beta gamma");

    // And it was *streamed*, not delivered whole at the end. Without this the test
    // above passes on a client that shows nothing until the final frame, which is
    // exactly the behaviour being fixed.
    expect(
      events.filter((event) => event.type === "delta").map((event) => event.text),
      "each appended chunk should reach the transcript as it arrives",
    ).toEqual([" beta", " gamma"]);
  });

  it("delivers appended tool results before the turn completes", async () => {
    const call = data({ id: "call-1", name: "alerts_list_alerts", args: {} });
    const result = data({
      id: "call-1",
      name: "alerts_list_alerts",
      response: { result: "disk full", error: null },
    });
    const frame = (parts: unknown[], append = false) => ({
      payload: {
        case: "artifactUpdate",
        value: {
          taskId: "task-1",
          contextId: CONVERSATION.contextId,
          artifact: { artifactId: "call-1", parts },
          append,
        },
      },
    });
    // No terminal frame: each update must be visible while the task is working.
    const events = await turn([frame([call]), frame([result], true)]);
    const messages = events.filter((event) => event.type === "message");
    expect(messages).toHaveLength(2);
    expect(messages[0].message.parts).toHaveLength(1);
    expect(messages[1].message.parts).toMatchObject([
      { kind: "data", dataKind: "tool_call" },
      { kind: "data", dataKind: "tool_result", data: { response: { result: "disk full" } } },
    ]);
    expect(transcript(events)).toHaveLength(1);
  });

  it("preserves structured parts when text is appended to a mixed artifact", async () => {
    const frame = (parts: unknown[], append = false) => ({
      payload: {
        case: "artifactUpdate",
        value: {
          taskId: "task-1",
          artifact: { artifactId: "mixed", parts },
          append,
        },
      },
    });
    const events = await turn([
      frame([text("Checking ")]),
      frame([data({ id: "call-1", name: "alerts_list_alerts", args: {} })], true),
      frame([text("done")], true),
    ]);
    const messages = transcript(events);
    expect(messages[0].parts).toMatchObject([
      { kind: "text", text: "Checking " },
      { kind: "data", dataKind: "tool_call" },
      { kind: "text", text: "done" },
    ]);
  });

  it.each([{}, { query: { page_size: 10 } }])(
    "preserves streamed invocation arguments when tool output contains params: %j",
    async (args) => {
      const frame = (parts: unknown[], append = false) => ({
        payload: {
          case: "artifactUpdate",
          value: {
            taskId: "task-1",
            artifact: { artifactId: "tools", parts },
            append,
          },
        },
      });
      const events = await turn([
        frame([
          data({ id: "call-1", name: "alerts_list_alerts", args: {} }),
          data({ id: "call-2", name: "alerts_list_alerts", args }),
        ]),
        frame([
          data({
            id: "call-2",
            name: "alerts_list_alerts",
            response: { data: "observed alert", params: { query: { page_size: 1 } } },
          }),
        ], true),
      ]);
      const messages = events.filter((event) => event.type === "message");
      expect(messages[0].message.parts).toMatchObject([
        { data: { id: "call-1", args: {} } },
        { data: { id: "call-2", args } },
      ]);
      expect(messages[0].message.parts[1]).toHaveProperty("data.args", args);
      expect(transcript(events)[0].parts).toMatchObject([
        { data: { id: "call-1", args: {} } },
        { data: { id: "call-2", args } },
        {
          data: {
            id: "call-2",
            response: { data: "observed alert", params: { query: { page_size: 1 } } },
          },
        },
      ]);
      expect(transcript(events)[0].parts[1]).toHaveProperty("data.args", args);
    },
  );

  it("does not double the answer when the last chunk repeats what was streamed", async () => {
    // The closing frame carries the whole reply rather than the last increment, and
    // is not flagged `append` — so it is a replacement. Appending it instead would
    // print the answer one and a half times.
    const chunk = (value: string, flags: { append?: boolean; lastChunk?: boolean } = {}) => ({
      payload: {
        case: "artifactUpdate" as const,
        value: {
          taskId: "task-1",
          contextId: CONVERSATION.contextId,
          artifact: { artifactId: "a-1", parts: [text(value)] },
          ...flags,
        },
      },
    });

    const events = await turn([
      chunk("one "),
      chunk("two", { append: true }),
      chunk("one two", { lastChunk: true }),
    ]);

    const agent = transcript(events).filter((message) => message.role === "agent");
    expect(agent).toHaveLength(1);
    expect(textOf(agent[0]), "not \"one twoone two\"").toBe("one two");
    // The closing frame replaces rather than appends, so it carries no delta.
    expect(
      events.filter((event) => event.type === "delta").map((event) => event.text),
    ).toEqual(["two"]);
  });

  it("keeps text runs on opposite sides of tool activity separate", async () => {
    const artifact = (
      id: string,
      parts: (ReturnType<typeof text> | ReturnType<typeof data>)[],
    ) => ({
      payload: {
        case: "artifactUpdate" as const,
        value: {
          taskId: "task-1",
          artifact: { artifactId: id, parts },
        },
      },
    });
    const events = await turn([
      artifact("text-before", [text("I will inspect it.")]),
      artifact("call-1", [
        data({ name: "command_execution", args: { command: "pwd" } }),
      ]),
      artifact("result-1", [
        data({ name: "command_execution", response: { result: "/workspace" } }),
      ]),
      artifact("text-after", [text("The workspace is ready.")]),
    ]);

    const messages = transcript(events).filter((message) => message.role === "agent");
    expect(messages.map((message) => message.id)).toEqual([
      "text-before",
      "call-1",
      "result-1",
      "text-after",
    ]);
    expect(
      messages.flatMap((message) =>
        message.parts.map((part) => (part.kind === "data" ? part.dataKind : part.kind)),
      ),
    ).toEqual(["text", "tool_call", "tool_result", "text"]);
  });

  it("keeps distinct artifacts even when their text is identical", async () => {
    const artifact = (id: string) => ({
      payload: {
        case: "artifactUpdate" as const,
        value: {
          taskId: "task-1",
          artifact: { artifactId: id, parts: [text("same text")] },
        },
      },
    });
    const events = await turn([artifact("first"), artifact("second")]);

    expect(
      transcript(events)
        .filter((message) => message.role === "agent")
        .map((message) => message.id),
    ).toEqual(["first", "second"]);
  });

  it("names the agent that wrote each reply of a multi-agent run and keeps the replies apart", async () => {
    const artifact = (id: string, author: string, reply: string) => ({
      payload: {
        case: "artifactUpdate" as const,
        value: {
          taskId: "task-1",
          artifact: {
            artifactId: id,
            parts: [text(reply)],
            metadata: { [A2A_METADATA.author]: author },
          },
        },
      },
    });
    const events = await turn([
      artifact("draft", "writer", "A draft."),
      artifact("review-1", "critic_style", "REVISE: shorter."),
      artifact("review-2", "critic_clarity", "APPROVE"),
    ]);

    expect(
      transcript(events)
        .filter((message) => message.role === "agent")
        .map((message) => [message.author, textOf(message)]),
    ).toEqual([
      ["writer", "A draft."],
      ["critic_style", "REVISE: shorter."],
      ["critic_clarity", "APPROVE"],
    ]);
  });

  it("keeps a reply's author when a later chunk replaces it without one", async () => {
    const chunk = (reply: string, extra: { append?: boolean; lastChunk?: boolean; author?: string }) => ({
      payload: {
        case: "artifactUpdate" as const,
        value: {
          taskId: "task-1",
          append: extra.append,
          lastChunk: extra.lastChunk,
          artifact: {
            artifactId: "draft",
            parts: [text(reply)],
            metadata: extra.author ? { [A2A_METADATA.author]: extra.author } : undefined,
          },
        },
      },
    });
    const events = await turn([
      chunk("A", { author: "writer" }),
      chunk(" draft.", { append: true }),
      chunk("A draft.", { lastChunk: true }),
    ]);

    expect(
      transcript(events)
        .filter((message) => message.role === "agent")
        .map((message) => [message.author, textOf(message)]),
    ).toEqual([["writer", "A draft."]]);
  });

  it("leaves the author unset when the runtime does not report one", async () => {
    const events = await turn([
      {
        payload: {
          case: "artifactUpdate" as const,
          value: { taskId: "task-1", artifact: { artifactId: "only", parts: [text("hello")] } },
        },
      },
    ]);

    expect(
      transcript(events)
        .filter((message) => message.role === "agent")
        .map((message) => message.author),
    ).toEqual([undefined]);
  });

  it("labels a tool call and its result distinguishably", async () => {
    const events = await turn([
      statusFrame({
        message: {
          messageId: "call-1",
          role: Role.AGENT,
          parts: [data({ name: "k8s_get_pods", args: { namespace: "shop" } })],
        },
      }),
      statusFrame({
        message: {
          messageId: "result-1",
          role: Role.AGENT,
          parts: [data({ name: "k8s_get_pods", response: { count: 3 } })],
        },
      }),
    ]);

    const parts = transcript(events).flatMap((message) => message.parts);
    const kinds = parts.map((part) => (part.kind === "data" ? part.dataKind : part.kind));
    expect(kinds).toEqual(["tool_call", "tool_result"]);
  });

  it("keeps a streamed JSON result distinct from tool traffic", async () => {
    const result = data(
      { payload: { customerId: "12345" }, status: "success" },
      {
        mediaType: "application/json",
        metadata: { "kagent.dev/a2a/output-schema-sha256": "abc123" },
      },
    );
    const events = await turn([
      {
        payload: {
          case: "artifactUpdate" as const,
          value: {
            taskId: "task-1",
            contextId: CONVERSATION.contextId,
            artifact: { artifactId: "answer", parts: [result] },
            lastChunk: true,
          },
        },
      },
      statusFrame({ state: TaskState.COMPLETED }),
    ]);

    const part = transcript(events)
      .flatMap((message) => message.parts)
      .find((candidate) => candidate.kind === "data");
    expect(part).toEqual({
      kind: "data",
      dataKind: "structured_output",
      data: { payload: { customerId: "12345" }, status: "success" },
      mediaType: "application/json",
      metadata: { "kagent.dev/a2a/output-schema-sha256": "abc123" },
    });
  });

  it('keeps structured output whose user data contains name "ask_user"', async () => {
    const result = data(
      { name: "ask_user", answer: 4 },
      {
        mediaType: "application/json",
        metadata: { "kagent.dev/a2a/output-schema-sha256": "abc123" },
      },
    );
    const events = await turn([
      {
        payload: {
          case: "artifactUpdate" as const,
          value: {
            taskId: "task-1",
            contextId: CONVERSATION.contextId,
            artifact: { artifactId: "answer", parts: [result] },
            lastChunk: true,
          },
        },
      },
      statusFrame({ state: TaskState.COMPLETED }),
    ]);

    const structured = transcript(events)
      .flatMap((message) => message.parts)
      .find(
        (part) => part.kind === "data" && part.dataKind === "structured_output",
      );
    expect(structured).toMatchObject({
      data: { name: "ask_user", answer: 4 },
    });
  });

  it("reports the turn reaching completion", async () => {
    const events = await turn([
      statusFrame({
        state: TaskState.COMPLETED,
        message: { messageId: "m1", role: Role.AGENT, parts: [text("done")] },
      }),
    ]);

    const states = events
      .filter((event) => event.type === "status")
      .map((event) => (event.type === "status" ? event.state : ""));
    expect(states.at(-1)).toBe("completed");
  });

  it("reports a failed turn as failed rather than leaving it working", async () => {
    const events = await turn([
      statusFrame({
        state: TaskState.FAILED,
        message: { messageId: "m1", role: Role.AGENT, parts: [text("no such tool")] },
      }),
    ]);

    const states = events
      .filter((event) => event.type === "status")
      .map((event) => (event.type === "status" ? event.state : ""));
    expect(states.at(-1)).toBe("failed");
  });

  it("routes to the Agent tenant and selects the Session by contextId", async () => {
    let sent: SendMessageRequest | undefined;
    let namespaceHeader: string | null = null;
    let idHeader: string | null = null;

    serve(({ service }) => {
      service(A2AService, {
        // eslint-disable-next-line require-yield
        sendStreamingMessage: async function* (request, context) {
          sent = request;
          namespaceHeader = context.requestHeader.get(
            "x-kagent-agent-instance-namespace",
          );
          idHeader = context.requestHeader.get("x-kagent-agent-instance-id");
        },
      });
    });

    // Drained so the call completes; what is asserted is what the server received.
    for await (const event of new A2AGrpcConversationClient().send({
      conversation: CONVERSATION,
      text: "hello",
    })) {
      expect(event).toBeDefined();
    }

    // Agent routing lives in the request tenant; the old instance headers are absent.
    expect(namespaceHeader).toBeNull();
    expect(idHeader).toBeNull();
    expect(sent?.tenant).toBe(CONVERSATION.agent);
    // The Session ID selects the existing conversation.
    expect(sent?.message?.contextId).toBe(CONVERSATION.contextId);
    expect(sent?.message?.role).toBe(Role.USER);
  });
});

describe("A2AGrpcConversationClient.history", () => {
  it.each([{}, { query: { page_size: 10 } }])(
    "preserves saved invocation arguments when tool output contains params: %j",
    async (args) => {
      serveTasks([
        {
          id: "task-1",
          contextId: CONVERSATION.id,
          status: { state: TaskState.COMPLETED },
          artifacts: [{
            artifactId: "call-1",
            parts: [
              data({ id: "call-1", name: "alerts_list_alerts", args }),
              data({
                id: "call-1",
                name: "alerts_list_alerts",
                response: { data: "observed alert", params: { query: { page_size: 1 } } },
              }),
            ],
          }],
        },
      ]);

      const { messages } = await new A2AGrpcConversationClient().history(CONVERSATION);
      expect(messages[0].parts[0]).toMatchObject({
        dataKind: "tool_call",
        data: { id: "call-1", name: "alerts_list_alerts", args },
      });
      expect(messages[0].parts[0]).toHaveProperty("data.args", args);
      expect(messages[0].parts[1]).toMatchObject({
        dataKind: "tool_result",
        data: { response: { data: "observed alert", params: { query: { page_size: 1 } } } },
      });
    },
  );

  it("routes history and cancellation to the conversation's Agent", async () => {
    const seen: unknown[] = [];
    serve(({ service }) => {
      service(A2AService, {
        listTasks: (request) => {
          seen.push({ tenant: request.tenant, contextId: request.contextId });
          return { tasks: [] };
        },
        cancelTask: (request) => {
          seen.push({ tenant: request.tenant, id: request.id });
          return {};
        },
      });
    });
    const client = new A2AGrpcConversationClient();
    await client.history(CONVERSATION);
    await client.cancel(CONVERSATION, "task-1");
    expect(seen).toEqual([
      { tenant: CONVERSATION.agent, contextId: CONVERSATION.id },
      { tenant: CONVERSATION.agent, id: "task-1" },
    ]);
  });
  function serveTasks(tasks: unknown[]): void {
    serve(({ service }) => {
      service(A2AService, {
        listTasks: () => ({ tasks, nextPageToken: "" }) as never,
      });
    });
  }

  it("keeps each reply's author when a conversation is reloaded", async () => {
    const position = (value: string, author: string) => ({
      [A2A_METADATA.timelinePosition]: value,
      [A2A_METADATA.author]: author,
    });
    serveTasks([
      {
        id: "task-1",
        contextId: CONVERSATION.id,
        status: { state: TaskState.COMPLETED, timestamp: { seconds: 1767225600n } },
        history: [
          {
            messageId: "opening",
            role: Role.USER,
            parts: [text("why the sky is blue")],
            metadata: { [A2A_METADATA.timelinePosition]: "2026-01-01T00:00:00.000000001Z" },
          },
        ],
        artifacts: [
          {
            artifactId: "draft",
            parts: [text("A draft.")],
            metadata: position("2026-01-01T00:00:00.000000002Z", "writer"),
          },
          {
            artifactId: "review",
            parts: [text("APPROVE")],
            metadata: position("2026-01-01T00:00:00.000000003Z", "critic_clarity"),
          },
        ],
      },
    ]);

    const { messages } = await new A2AGrpcConversationClient().history(CONVERSATION);

    expect(
      messages
        .filter((message) => message.role === "agent")
        .map((message) => [message.author, textOf(message)]),
    ).toEqual([
      ["writer", "A draft."],
      ["critic_clarity", "APPROVE"],
    ]);
  });

  it("replays a completed approval as one structured record without protocol text", async () => {
    serveTasks([
      {
        id: "task-1",
        contextId: CONVERSATION.id,
        status: { state: TaskState.COMPLETED, timestamp: { seconds: 1767225600n } },
        history: [
          {
            messageId: "request",
            role: Role.AGENT,
            parts: [text("Tool request approval")],
            extensions: ["https://kagent.dev/extensions/hitl/v1"],
            metadata: {
              "https://kagent.dev/extensions/hitl/v1": {
                type: "tool_approval_request",
                tools: [
                  { id: "approval-1", name: "delete_pod", args: { name: "old" } },
                ],
              },
            },
          },
          {
            messageId: "response",
            role: Role.USER,
            parts: [text("Approved: delete_pod")],
            extensions: ["https://kagent.dev/extensions/hitl/v1"],
            metadata: {
              "https://kagent.dev/extensions/hitl/v1": {
                type: "tool_approval_response",
                approvals: [{ id: "approval-1", approved: true }],
              },
            },
          },
        ],
        artifacts: [],
      },
    ]);

    const { messages } = await new A2AGrpcConversationClient().history(CONVERSATION);
    expect(messages).toEqual([
      expect.objectContaining({
        id: "response",
        role: "user",
        parts: [
          {
            kind: "tool_approval",
            approval: {
              tools: [{ id: "approval-1", name: "delete_pod", args: { name: "old" } }],
              decisions: [{ id: "approval-1", approved: true, rejectionReason: undefined }],
              askedBy: undefined,
            },
          },
        ],
      }),
    ]);
  });

  it("replays a completed URL elicitation as the reader's answer without the request's protocol text", async () => {
    serveTasks([
      {
        id: "task-1",
        contextId: CONVERSATION.id,
        status: { state: TaskState.COMPLETED, timestamp: { seconds: 1767225600n } },
        history: [
          {
            messageId: "request",
            role: Role.AGENT,
            parts: [text("github asks: Sign in https://gateway.example/start")],
            extensions: ["https://kagent.dev/extensions/hitl/v1"],
            metadata: {
              "https://kagent.dev/extensions/hitl/v1": {
                type: "url_elicitation_request",
                id: "confirm-1",
                server: "github",
                url: "https://gateway.example/start",
              },
            },
          },
          {
            messageId: "response",
            role: Role.USER,
            parts: [text("Finished at the link from github")],
            extensions: ["https://kagent.dev/extensions/hitl/v1"],
            metadata: {
              "https://kagent.dev/extensions/hitl/v1": {
                type: "url_elicitation_response",
                id: "confirm-1",
                action: "accept",
              },
            },
          },
        ],
        artifacts: [],
      },
    ]);

    const { messages } = await new A2AGrpcConversationClient().history(CONVERSATION);
    expect(messages).toEqual([
      expect.objectContaining({
        id: "response",
        role: "user",
        parts: [{ kind: "text", text: "Finished at the link from github" }],
      }),
    ]);
  });

  it("keeps earlier tool activity before a positioned approval on reload", async () => {
    const position = (value: string) => ({ [A2A_METADATA.timelinePosition]: value });
    serveTasks([
      {
        id: "task-1",
        contextId: CONVERSATION.id,
        status: { state: TaskState.COMPLETED, timestamp: { seconds: 1767225600n } },
        history: [
          {
            messageId: "opening",
            role: Role.USER,
            parts: [text("List pods and delete one")],
            metadata: position("2025-12-31T23:59:59.000000001Z"),
          },
          {
            messageId: "request",
            role: Role.AGENT,
            parts: [text("Tool request approval")],
            extensions: ["https://kagent.dev/extensions/hitl/v1"],
            metadata: {
              ...position("2026-01-01T00:00:00.000000002Z"),
              "https://kagent.dev/extensions/hitl/v1": {
                type: "tool_approval_request",
                tools: [{ id: "call-1", name: "delete_pod", args: {} }],
              },
            },
          },
          {
            messageId: "approval",
            role: Role.USER,
            parts: [text("Approved: delete_pod")],
            extensions: ["https://kagent.dev/extensions/hitl/v1"],
            metadata: {
              ...position("2026-01-01T00:00:00.000000003Z"),
              "https://kagent.dev/extensions/hitl/v1": {
                type: "tool_approval_response",
                approvals: [{ id: "call-1", approved: true }],
              },
            },
          },
        ],
        artifacts: [
          {
            artifactId: "list-call",
            parts: [data({ id: "list-1", name: "list_pods", args: {} })],
            metadata: position("2025-12-31T23:59:59.000000002Z"),
          },
          {
            artifactId: "list-result",
            parts: [data({ id: "list-1", name: "list_pods", response: { result: "old" } })],
            metadata: position("2025-12-31T23:59:59.000000003Z"),
          },
          {
            artifactId: "call",
            parts: [data({ id: "call-1", name: "delete_pod", args: {} })],
            metadata: position("2026-01-01T00:00:00.000000001Z"),
          },
          {
            artifactId: "result",
            parts: [data({ id: "call-1", name: "delete_pod", response: { result: "deleted" } })],
            metadata: position("2026-01-01T00:00:00.000000004Z"),
          },
        ],
      },
    ]);

    const { messages } = await new A2AGrpcConversationClient().history(CONVERSATION);
    expect(messages.map((message) => message.id)).toEqual([
      "opening", "list-call", "list-result", "call", "approval", "result",
    ]);
  });

  it("replays a completed ask_user exchange as one structured record", async () => {
    serveTasks([
      {
        id: "task-1",
        contextId: CONVERSATION.id,
        status: { state: TaskState.COMPLETED, timestamp: { seconds: 1767225600n } },
        history: [
          {
            messageId: "request",
            role: Role.AGENT,
            parts: [text("What size would you like?")],
            extensions: ["https://kagent.dev/extensions/hitl/v1"],
            metadata: {
              "https://kagent.dev/extensions/hitl/v1": {
                type: "ask_user_request",
                id: "ask-1",
                questions: [{ question: "What size?", choices: ["Small", "Large"] }],
              },
            },
          },
          {
            messageId: "response",
            role: Role.USER,
            parts: [text("Large")],
            extensions: ["https://kagent.dev/extensions/hitl/v1"],
            metadata: {
              "https://kagent.dev/extensions/hitl/v1": {
                type: "ask_user_response",
                id: "ask-1",
                answers: [{ answer: ["Large"] }],
              },
            },
          },
        ],
        artifacts: [
          { artifactId: "call", parts: [data({ name: "ask_user", args: {} })] },
          {
            artifactId: "result",
            parts: [data({ name: "ask_user", response: { result: "Large" } })],
          },
        ],
      },
    ]);

    const { messages } = await new A2AGrpcConversationClient().history(CONVERSATION);
    expect(messages).toEqual([
      expect.objectContaining({
        id: "response",
        role: "user",
        parts: [
          {
            kind: "ask_user",
            interaction: {
              questions: [
                {
                  question: "What size?",
                  choices: ["Small", "Large"],
                  multiple: false,
                },
              ],
              answers: [["Large"]],
              askedBy: undefined,
            },
          },
        ],
      }),
    ]);
  });

  it("renders an unpaired legacy rejection as not run rather than failed", async () => {
    serveTasks([
      {
        id: "task-1",
        contextId: CONVERSATION.id,
        status: { state: TaskState.COMPLETED, timestamp: { seconds: 1767225600n } },
        history: [],
        artifacts: [
          {
            artifactId: "rejected",
            parts: [
              data({
                name: "k8s_get_resources",
                response: { error: 'error tool "k8s_get_resources" call is rejected' },
              }),
            ],
          },
        ],
      },
    ]);

    const { messages } = await new A2AGrpcConversationClient().history(CONVERSATION);
    expect(messages[0].parts).toEqual([
      expect.objectContaining({ kind: "data", dataKind: "tool_not_run" }),
    ]);
  });

  it("renders an unpaired rejection carrying the person's reason as not run", async () => {
    serveTasks([
      {
        id: "task-1",
        contextId: CONVERSATION.id,
        status: { state: TaskState.COMPLETED, timestamp: { seconds: 1767225600n } },
        history: [],
        artifacts: [
          {
            artifactId: "rejected",
            parts: [
              data({
                name: "k8s_get_resources",
                response: {
                  error: "Tool call was rejected by user. Reason: What does this tool do?",
                  isError: true,
                },
              }),
            ],
          },
        ],
      },
    ]);

    const { messages } = await new A2AGrpcConversationClient().history(CONVERSATION);
    expect(messages[0].parts).toEqual([
      expect.objectContaining({ kind: "data", dataKind: "tool_not_run" }),
    ]);
  });

  it("hides a rejected FunctionResponse when the structured decision records it", async () => {
    serveTasks([
      {
        id: "task-1",
        contextId: CONVERSATION.id,
        status: { state: TaskState.COMPLETED, timestamp: { seconds: 1767225600n } },
        history: [
          {
            messageId: "request",
            role: Role.AGENT,
            parts: [text("Tool request approval")],
            extensions: ["https://kagent.dev/extensions/hitl/v1"],
            metadata: {
              "https://kagent.dev/extensions/hitl/v1": {
                type: "tool_approval_request",
                tools: [{ id: "approval-1", name: "delete_pod", args: {} }],
              },
            },
          },
          {
            messageId: "response",
            role: Role.USER,
            parts: [text("Rejected: delete_pod")],
            extensions: ["https://kagent.dev/extensions/hitl/v1"],
            metadata: {
              "https://kagent.dev/extensions/hitl/v1": {
                type: "tool_approval_response",
                approvals: [
                  {
                    id: "approval-1",
                    approved: false,
                    rejection_reason: "Production is serving traffic",
                  },
                ],
              },
            },
          },
        ],
        artifacts: [
          {
            artifactId: "rejected-result",
            parts: [
              data({
                name: "delete_pod",
                response: { error: 'error tool "delete_pod" call is rejected' },
              }),
            ],
          },
        ],
      },
    ]);

    const { messages } = await new A2AGrpcConversationClient().history(CONVERSATION);
    expect(messages).toHaveLength(1);
    expect(messages[0].parts).toEqual([
      expect.objectContaining({
        kind: "tool_approval",
        approval: expect.objectContaining({
          decisions: [
            {
              id: "approval-1",
              approved: false,
              rejectionReason: "Production is serving traffic",
            },
          ],
        }),
      }),
    ]);
  });

  it("orders messages and artifacts by their timeline positions", async () => {
    const position = (value: string) => ({ [A2A_METADATA.timelinePosition]: value });
    serveTasks([
      {
        id: "task-1",
        contextId: CONVERSATION.contextId,
        status: { state: TaskState.COMPLETED, timestamp: { seconds: 1767225600n } },
        history: [
          { messageId: "u0", role: Role.USER, parts: [text("start")], metadata: position("1") },
          { messageId: "u1", role: Role.USER, parts: [text("answer")], metadata: position("4") },
        ],
        artifacts: [
          { artifactId: "a0", parts: [data({ name: "ask_user" })], metadata: position("2") },
          { artifactId: "a1", parts: [text("Which topic?")], metadata: position("3") },
          { artifactId: "a2", parts: [text("Thanks")], metadata: position("5") },
        ],
      },
    ]);

    const { messages } = await new A2AGrpcConversationClient().history(CONVERSATION);
    // The raw ask_user call participates in ordering internally, then is removed
    // from the rendered transcript.
    expect(messages.map((message) => message.id)).toEqual(["u0", "a1", "u1", "a2"]);
  });

  it("replays text on both sides of tool activity in its original order", async () => {
    const position = (value: string) => ({ [A2A_METADATA.timelinePosition]: value });
    serveTasks([
      {
        id: "task-1",
        contextId: CONVERSATION.contextId,
        status: { state: TaskState.COMPLETED, timestamp: { seconds: 1767225600n } },
        history: [
          { messageId: "user", role: Role.USER, parts: [text("inspect")], metadata: position("1") },
        ],
        artifacts: [
          { artifactId: "text-before", parts: [text("I will inspect it.")], metadata: position("2") },
          {
            artifactId: "call",
            parts: [data({ name: "command_execution", args: { command: "pwd" } })],
            metadata: position("3"),
          },
          {
            artifactId: "result",
            parts: [data({ name: "command_execution", response: { result: "/workspace" } })],
            metadata: position("4"),
          },
          { artifactId: "text-after", parts: [text("The workspace is ready.")], metadata: position("5") },
        ],
      },
    ]);

    const { messages } = await new A2AGrpcConversationClient().history(CONVERSATION);
    expect(messages.map((message) => message.id)).toEqual([
      "user",
      "text-before",
      "call",
      "result",
      "text-after",
    ]);
  });

  it("does not use text as identity for positioned artifacts", async () => {
    const position = (value: string) => ({ [A2A_METADATA.timelinePosition]: value });
    serveTasks([
      {
        id: "task-1",
        contextId: CONVERSATION.contextId,
        status: { state: TaskState.COMPLETED, timestamp: { seconds: 1767225600n } },
        history: [
          { messageId: "user", role: Role.USER, parts: [text("repeat")], metadata: position("1") },
        ],
        artifacts: [
          { artifactId: "first", parts: [text("same text")], metadata: position("2") },
          { artifactId: "second", parts: [text("same text")], metadata: position("3") },
        ],
      },
    ]);

    const { messages } = await new A2AGrpcConversationClient().history(CONVERSATION);
    expect(messages.map((message) => message.id)).toEqual(["user", "first", "second"]);
  });

  it("keeps a tool call and its result apart when replaying", async () => {
    // Consecutive agent messages carrying data parts and no text at all: comparing
    // text made them look identical and dropped the result, so a replayed
    // conversation showed every finished tool call still waiting to return.
    serveTasks([
      {
        id: "task-1",
        contextId: CONVERSATION.contextId,
        status: { state: TaskState.COMPLETED, timestamp: { seconds: 1767225600n } },
        history: [
          {
            messageId: "call-1",
            role: Role.AGENT,
            parts: [data({ name: "k8s_get_pods", args: {} })],
          },
          {
            messageId: "result-1",
            role: Role.AGENT,
            parts: [data({ name: "k8s_get_pods", response: { count: 3 } })],
          },
        ],
        artifacts: [],
      },
    ]);

    const { messages } = await new A2AGrpcConversationClient().history(CONVERSATION);
    expect(messages).toHaveLength(2);
  });

  it("dates a replayed message by the turn, not by when it was reopened", async () => {
    serveTasks([
      {
        id: "task-1",
        contextId: CONVERSATION.contextId,
        status: { state: TaskState.COMPLETED, timestamp: { seconds: 1767225600n } },
        history: [{ messageId: "m1", role: Role.USER, parts: [text("hello")] }],
        artifacts: [],
      },
    ]);

    const { messages: [message] } = await new A2AGrpcConversationClient().history(CONVERSATION);
    expect(message.createdAt).toBe("2026-01-01T00:00:00.000Z");
  });

  it("collapses the opening message the gateway repeats", async () => {
    // The first user message appears in `history` and again as the status message.
    serveTasks([
      {
        id: "task-1",
        contextId: CONVERSATION.contextId,
        status: {
          state: TaskState.COMPLETED,
          timestamp: { seconds: 1767225600n },
          message: { messageId: "m1", role: Role.USER, parts: [text("hello")] },
        },
        history: [{ messageId: "m1", role: Role.USER, parts: [text("hello")] }],
        artifacts: [],
      },
    ]);

    const { messages } = await new A2AGrpcConversationClient().history(CONVERSATION);
    expect(messages).toHaveLength(1);
  });

  it("names a message the same thing on a re-read, so a merge can recognise it", async () => {
    /*
     * Reported as a defect: in a conversation several turns long, tabbing away and
     * back put an earlier agent reply underneath the newest one, and a refresh
     * cleared it.
     *
     * The gateway does not name an agent reply, and the id for an unnamed one came
     * from a process-wide counter — so the same reply was `history-1` on one read and
     * `history-2` on the next. `useLiveTranscript` re-reads on `visibilitychange`,
     * the transcript merge treats the id as identity, and a copy that no longer
     * matched was kept as a local addition and appended after everything the server
     * sent. A reload dropped the copy and reset the counter together, which is why it
     * looked like a rendering fault rather than a merge.
     *
     * Asserted across two reads of the *same* task, because one read cannot show it.
     */
    const task = {
      id: "task-1",
      contextId: CONVERSATION.contextId,
      status: { state: TaskState.COMPLETED, timestamp: { seconds: 1767225600n } },
      history: [
        { messageId: "m1", role: Role.USER, parts: [text("how many pods?")] },
        // Unnamed, as an agent reply arrives.
        { role: Role.AGENT, parts: [text("3 pods")] },
      ],
      artifacts: [{ parts: [text("and one pending")] }],
    };

    serveTasks([task]);
    const first = await new A2AGrpcConversationClient().history(CONVERSATION);
    serveTasks([task]);
    const second = await new A2AGrpcConversationClient().history(CONVERSATION);

    expect(second.messages.map((message) => message.id)).toEqual(
      first.messages.map((message) => message.id),
    );
    // And the derived ids are still distinct from each other, or the merge would
    // collapse two different messages into one.
    expect(new Set(first.messages.map((message) => message.id)).size).toBe(
      first.messages.length,
    );
  });

  it("drops an artifact repeating text already in the history", async () => {
    serveTasks([
      {
        id: "task-1",
        contextId: CONVERSATION.contextId,
        status: { state: TaskState.COMPLETED, timestamp: { seconds: 1767225600n } },
        history: [{ messageId: "m1", role: Role.AGENT, parts: [text("3 pods")] }],
        artifacts: [{ artifactId: "a-1", parts: [text("3 pods")] }],
      },
    ]);

    const { messages } = await new A2AGrpcConversationClient().history(CONVERSATION);
    expect(messages).toHaveLength(1);
  });

  it("restores a persisted structured result with its contract metadata", async () => {
    serveTasks([
      {
        id: "task-1",
        contextId: CONVERSATION.contextId,
        status: { state: TaskState.COMPLETED, timestamp: { seconds: 1767225600n } },
        history: [],
        artifacts: [
          {
            artifactId: "answer",
            parts: [
              data(
                { status: "success" },
                {
                  mediaType: "application/json",
                  metadata: { "kagent.dev/a2a/output-schema-sha256": "abc123" },
                },
              ),
            ],
          },
        ],
      },
    ]);

    const { messages } = await new A2AGrpcConversationClient().history(CONVERSATION);
    expect(messages[0]?.parts[0]).toEqual({
      kind: "data",
      dataKind: "structured_output",
      data: { status: "success" },
      mediaType: "application/json",
      metadata: { "kagent.dev/a2a/output-schema-sha256": "abc123" },
    });
  });

  it("coalesces persisted artifact chunks without crossing structured parts", async () => {
    // `append: true` is projected by the gateway as several parts on one artifact.
    // Those are transport chunks, not separate prose blocks, so reopening a task
    // must look like the single message that the live stream accumulated.
    serveTasks([
      {
        id: "task-1",
        contextId: CONVERSATION.contextId,
        status: { state: TaskState.COMPLETED, timestamp: { seconds: 1767225600n } },
        history: [],
        artifacts: [
          {
            artifactId: "a-1",
            parts: [
              text("alpha"),
              text(" beta"),
              data({ name: "lookup", args: {} }),
              text(" gamma"),
              text(" delta"),
            ],
          },
        ],
      },
    ]);

    const { messages } = await new A2AGrpcConversationClient().history(CONVERSATION);
    expect(messages).toHaveLength(1);
    expect(messages[0].parts).toEqual([
      { kind: "text", text: "alpha beta" },
      {
        kind: "data",
        dataKind: "tool_call",
        data: { name: "lookup", args: {} },
        metadata: { [A2A_METADATA.partType]: "function_call" },
      },
      { kind: "text", text: " gamma delta" },
    ]);
  });

  it("follows every page of a long conversation", async () => {
    // A conversation shown with its first page only, saying nothing, is the quiet
    // half-truth this codebase keeps having to undo.
    const page = (id: string, nextPageToken: string) => ({
      tasks: [
        {
          id,
          contextId: CONVERSATION.contextId,
          status: { state: TaskState.COMPLETED, timestamp: { seconds: 1767225600n } },
          history: [{ messageId: `m-${id}`, role: Role.USER, parts: [text(id)] }],
          artifacts: [],
        },
      ],
      nextPageToken,
    });

    serve(({ service }) => {
      service(A2AService, {
        listTasks: ((request: { pageToken: string }) =>
          request.pageToken === ""
            ? page("task-1", "token-2")
            : page("task-2", "")) as never,
      });
    });

    const { messages } = await new A2AGrpcConversationClient().history(CONVERSATION);
    expect(messages.map((message) => textOf(message))).toEqual(["task-1", "task-2"]);
  });
});

describe("A2AGrpcConversationClient files", () => {
  it("sends each file as a raw part, typed by extension when the browser says nothing", async () => {
    let captured: SendMessageRequest | undefined;
    serve(({ service }) => {
      service(A2AService, {
        // eslint-disable-next-line require-yield
        sendStreamingMessage: async function* (request) {
          captured = request;
        },
      });
    });
    const notes = new File(["# hi"], "notes.md", { type: "" });
    for await (const event of new A2AGrpcConversationClient().send({
      conversation: CONVERSATION,
      text: "",
      files: [notes],
    })) {
      void event;
    }
    // Files alone: no empty text part ahead of them.
    expect(captured?.message?.parts).toHaveLength(1);
    const part = captured?.message?.parts[0];
    expect(part?.content.case).toBe("raw");
    expect(part?.filename).toBe("notes.md");
    expect(part?.mediaType).toBe("text/markdown");
    expect(new TextDecoder().decode(part?.content.value as Uint8Array)).toBe("# hi");
  });

  it("sends a link from the text as a url part after the text, with no bytes", async () => {
    let captured: SendMessageRequest | undefined;
    serve(({ service }) => {
      service(A2AService, {
        // eslint-disable-next-line require-yield
        sendStreamingMessage: async function* (request) {
          captured = request;
        },
      });
    });
    const link = "https://files.example/a/report.pdf?sig=abc";
    for await (const event of new A2AGrpcConversationClient().send({
      conversation: CONVERSATION,
      text: `summarize ${link}`,
      files: [new LinkFile(link)],
    })) {
      void event;
    }
    const [text, part] = captured?.message?.parts ?? [];
    expect(text?.content).toEqual({ case: "text", value: `summarize ${link}` });
    expect(part?.content).toEqual({ case: "url", value: link });
    expect(part?.filename).toBe("report.pdf");
    expect(part?.mediaType).toBe("application/pdf");
  });

  it("keeps the chip of an agent-sent link that its text also names", async () => {
    const link = "https://files.example/out/report.pdf";
    const events = await turn([
      statusFrame({
        state: TaskState.WORKING,
        message: {
          messageId: "m-agent-link",
          role: Role.AGENT,
          parts: [
            { content: { case: "text" as const, value: `Your report is ready: ${link}` } },
            { content: { case: "url" as const, value: link }, filename: "report.pdf", mediaType: "application/pdf" },
          ],
        },
      }),
    ]);
    expect(transcript(events)[0]?.parts).toEqual([
      { kind: "text", text: `Your report is ready: ${link}` },
      { kind: "file", name: "report.pdf", mediaType: "application/pdf", url: link },
    ]);
  });

  it("renders a file the agent sent rather than dropping it", async () => {
    const events = await turn([
      statusFrame({
        state: TaskState.WORKING,
        message: {
          messageId: "m-file",
          role: Role.AGENT,
          parts: [
            {
              content: { case: "raw" as const, value: new TextEncoder().encode("ok") },
              filename: "report.csv",
              mediaType: "text/csv",
            },
          ],
        },
      }),
    ]);
    expect(transcript(events)[0]?.parts).toEqual([
      {
        kind: "file",
        name: "report.csv",
        mediaType: "text/csv",
        size: 2,
        blob: expect.any(Blob),
      },
    ]);
  });

  it("shows no chip for a link whose URL is in the message text", async () => {
    const link = "https://files.example/a.pdf";
    const events = await turn([
      statusFrame({
        message: {
          messageId: "m-text-link",
          role: Role.USER,
          parts: [
            { content: { case: "text" as const, value: `summarize ${link}` } },
            { content: { case: "url" as const, value: link }, filename: "a.pdf", mediaType: "application/pdf" },
          ],
        },
      }),
    ]);
    expect(transcript(events)[0]?.parts).toEqual([{ kind: "text", text: `summarize ${link}` }]);
  });

  it("names a linked file by its path and drops non-http links", async () => {
    const events = await turn([
      statusFrame({
        message: {
          messageId: "m-url",
          role: Role.AGENT,
          parts: [
            {
              content: { case: "url" as const, value: "https://files.example/out/report.pdf?sig=abc" },
              filename: "",
              mediaType: "application/pdf",
            },
            { content: { case: "url" as const, value: "javascript:alert(1)" }, filename: "x.pdf", mediaType: "application/pdf" },
            { content: { case: "url" as const, value: "data:text/html,<b>hi</b>" }, filename: "y.html", mediaType: "text/html" },
          ],
        },
      }),
    ]);
    expect(transcript(events)[0]?.parts).toEqual([
      {
        kind: "file",
        name: "report.pdf",
        mediaType: "application/pdf",
        url: "https://files.example/out/report.pdf?sig=abc",
      },
    ]);
  });
});

/**
 * A stream cut by something between the browser and the controller.
 *
 * Measured behind a proxy that closes streams after 60 s without data: the model
 * read a long prompt silently, the browser saw `network error`, and the turn was
 * shown as failed while the task finished on the server.
 */
describe("A2AGrpcConversationClient.send, when the stream breaks", () => {
  const completed = {
    payload: {
      case: "task" as const,
      value: {
        id: "task-1",
        contextId: CONVERSATION.contextId,
        status: { state: TaskState.COMPLETED },
        artifacts: [{ artifactId: "answer", parts: [text("checkout is out of memory")] }],
      },
    },
  };

  /** What `SubscribeToTask` opens with while the task is still running. */
  const snapshot = {
    payload: {
      case: "task" as const,
      value: {
        id: "task-1",
        contextId: CONVERSATION.contextId,
        status: { state: TaskState.WORKING },
      },
    },
  };

  const broken = () => new ConnectError("network error", Code.Unavailable);

  // Re-attaching waits between attempts and judges a stream by how long it lasted,
  // so the clock is driven by the test rather than waited out.
  beforeEach(() => vi.useFakeTimers());
  afterEach(() => vi.useRealTimers());

  async function run(
    sent: () => AsyncGenerator<unknown>,
    subscribe: (attempt: number) => AsyncGenerator<unknown> = async function* () {},
  ) {
    const subscribed: unknown[] = [];
    serve(({ service }) => {
      service(A2AService, {
        sendStreamingMessage: sent as never,
        subscribeToTask: async function* (request) {
          subscribed.push({ tenant: request.tenant, id: request.id });
          for await (const frame of subscribe(subscribed.length)) yield frame as never;
        },
      });
    });
    const events: ConversationEvent[] = [];
    let error: unknown;
    let done = false;
    const turn = (async () => {
      try {
        for await (const event of new A2AGrpcConversationClient().send({
          conversation: CONVERSATION,
          text: "why is checkout crashlooping?",
        })) {
          events.push(event);
        }
      } catch (cause) {
        error = cause;
      } finally {
        done = true;
      }
    })();
    // Ten simulated minutes at most, so a loop that never ends fails the test
    // instead of hanging it.
    for (let second = 0; !done && second < 600; second += 1) {
      await vi.advanceTimersByTimeAsync(1_000);
    }
    expect(done).toBe(true);
    await turn;
    return { events, error, subscribed };
  }

  it("follows the task it already named instead of failing the turn", async () => {
    const { events, error, subscribed } = await run(
      async function* () {
        yield statusFrame({});
        throw new ConnectError("network error", Code.Unknown);
      },
      async function* () {
        yield completed;
      },
    );
    expect(error).toBeUndefined();
    expect(subscribed).toEqual([{ tenant: CONVERSATION.agent, id: "task-1" }]);
    expect(events.at(-1)).toMatchObject({ type: "status", state: "completed", taskId: "task-1" });
    expect(transcript(events).map(textOf)).toContain("checkout is out of memory");
  });

  it("follows the task when the stream closes cleanly before it settles", async () => {
    const { events, error, subscribed } = await run(
      async function* () {
        yield statusFrame({});
      },
      async function* () {
        yield completed;
      },
    );
    expect(error).toBeUndefined();
    expect(subscribed).toEqual([{ tenant: CONVERSATION.agent, id: "task-1" }]);
    expect(events.at(-1)).toMatchObject({ type: "status", state: "completed", taskId: "task-1" });
  });

  it("does not re-attach before the stream has named a task", async () => {
    const { error, subscribed } = await run(async function* () {
      yield* [];
      throw new ConnectError("network error", Code.Unknown);
    });
    expect(error).toBeDefined();
    expect(subscribed).toEqual([]);
  });

  it("surfaces an error the controller decided", async () => {
    const { error, subscribed } = await run(async function* () {
      yield statusFrame({});
      throw new ConnectError("dispatch busy", Code.FailedPrecondition);
    });
    expect(error).toMatchObject({ message: "dispatch busy" });
    expect(subscribed).toEqual([]);
  });

  it("gives up after repeated breaks with nothing in between", async () => {
    const { error, subscribed } = await run(
      async function* () {
        yield statusFrame({});
        throw new ConnectError("network error", Code.Unknown);
      },
      async function* () {
        yield* [];
        throw new ConnectError("network error", Code.Unavailable);
      },
    );
    expect(error).toBeDefined();
    expect(subscribed).toHaveLength(3);
  });

  // The server opens every re-attached stream with the task as it stands, so a
  // path that breaks right after that frame must still run out of attempts. The
  // completed task after twenty attempts only stops a loop that never gives up.
  it("gives up when each re-attach breaks right after the task's snapshot", async () => {
    const { error, subscribed } = await run(
      async function* () {
        yield statusFrame({});
        throw broken();
      },
      async function* (attempt) {
        if (attempt > 20) {
          yield completed;
          return;
        }
        yield snapshot;
        throw broken();
      },
    );
    expect(error).toBeDefined();
    expect(subscribed).toHaveLength(3);
  });

  it("keeps following a task whose re-attached streams are cut for being quiet", async () => {
    const { events, error, subscribed } = await run(
      async function* () {
        yield statusFrame({});
        throw broken();
      },
      async function* (attempt) {
        if (attempt > 4) {
          yield completed;
          return;
        }
        yield snapshot;
        await new Promise((resolve) => setTimeout(resolve, 60_000));
        throw broken();
      },
    );
    expect(error).toBeUndefined();
    expect(subscribed).toHaveLength(5);
    expect(events.at(-1)).toMatchObject({ type: "status", state: "completed", taskId: "task-1" });
  });

  it("gives up on a task stuck in working whose re-attached streams close cleanly", async () => {
    const { error, subscribed } = await run(
      async function* () {
        yield statusFrame({});
      },
      async function* () {
        yield snapshot;
        await new Promise((resolve) => setTimeout(resolve, 15_000));
      },
    );
    expect(error).toBeDefined();
    expect(subscribed).toHaveLength(20);
  });

  it("ends the turn when the stream closes cleanly after a message reply", async () => {
    const { events, error, subscribed } = await run(async function* () {
      yield statusFrame({});
      yield {
        payload: {
          case: "message" as const,
          value: { messageId: "m-1", role: Role.AGENT, parts: [text("done")] },
        },
      };
    });
    expect(error).toBeUndefined();
    expect(subscribed).toEqual([]);
    expect(transcript(events).map(textOf)).toContain("done");
  });

  it("starts counting again after a re-attach that brought news", async () => {
    const { events, error, subscribed } = await run(
      async function* () {
        yield statusFrame({});
        throw broken();
      },
      async function* (attempt) {
        if (attempt > 4) {
          yield completed;
          return;
        }
        yield snapshot;
        yield statusFrame({});
        throw broken();
      },
    );
    expect(error).toBeUndefined();
    expect(subscribed).toHaveLength(5);
    expect(events.at(-1)).toMatchObject({ type: "status", state: "completed", taskId: "task-1" });
  });

  // A reply that started while the stream was down is first seen in the snapshot,
  // as the chunks stored so far. The chunk after it is an increment to that text.
  // The turn stops before the closing chunk, which would replace the text whole
  // and hide the difference.
  it("continues a reply the snapshot showed instead of replacing it", async () => {
    const chunk = (value: string, flags: { append?: boolean } = {}) => ({
      payload: {
        case: "artifactUpdate" as const,
        value: {
          taskId: "task-1",
          contextId: CONVERSATION.contextId,
          artifact: { artifactId: "a-1", parts: [text(value)] },
          ...flags,
        },
      },
    });
    const { events, error } = await run(
      async function* () {
        yield statusFrame({});
        throw broken();
      },
      async function* () {
        yield {
          payload: {
            case: "task" as const,
            value: {
              ...snapshot.payload.value,
              artifacts: [{ artifactId: "a-1", parts: [text("alpha"), text(" beta")] }],
            },
          },
        };
        yield chunk(" gamma", { append: true });
        yield statusFrame({ state: TaskState.COMPLETED });
      },
    );
    expect(error).toBeUndefined();
    const agent = transcript(events).filter((message) => message.role === "agent");
    expect(agent.map(textOf), "not \" gamma\"").toEqual(["alpha beta gamma"]);
  });

  // " gamma" was sent while the second re-attach was waiting, so only the second
  // snapshot has it.
  it("shows what a later snapshot adds to a reply already on screen", async () => {
    const chunk = (value: string, flags: { append?: boolean } = {}) => ({
      payload: {
        case: "artifactUpdate" as const,
        value: {
          taskId: "task-1",
          contextId: CONVERSATION.contextId,
          artifact: { artifactId: "a-1", parts: [text(value)] },
          ...flags,
        },
      },
    });
    const withReply = (...chunks: string[]) => ({
      payload: {
        case: "task" as const,
        value: {
          ...snapshot.payload.value,
          artifacts: [{ artifactId: "a-1", parts: chunks.map(text) }],
        },
      },
    });
    const { events, error } = await run(
      async function* () {
        yield statusFrame({});
        throw broken();
      },
      async function* (attempt) {
        if (attempt === 1) {
          yield withReply("alpha");
          yield chunk(" beta", { append: true });
          throw broken();
        }
        yield withReply("alpha", " beta", " gamma");
        yield chunk(" delta", { append: true });
        yield statusFrame({ state: TaskState.COMPLETED });
      },
    );
    expect(error).toBeUndefined();
    const agent = transcript(events).filter((message) => message.role === "agent");
    expect(agent.map(textOf), "not \"alpha beta delta\"").toEqual(["alpha beta gamma delta"]);
  });

  it("stops waiting to re-attach when the reader presses stop", async () => {
    const subscribed: unknown[] = [];
    serve(({ service }) => {
      service(A2AService, {
        sendStreamingMessage: async function* () {
          yield statusFrame({}) as never;
          throw broken();
        },
        subscribeToTask: async function* () {
          subscribed.push(true);
          yield completed as never;
        },
      });
    });
    const stop = new AbortController();
    const events: ConversationEvent[] = [];
    const turn = (async () => {
      for await (const event of new A2AGrpcConversationClient().send({
        conversation: CONVERSATION,
        text: "why is checkout crashlooping?",
        signal: stop.signal,
      })) {
        events.push(event);
      }
    })();
    const outcome = expect(turn).rejects.toMatchObject({ name: "AbortError" });
    // The stream has broken and the first re-attach is waiting its 500 ms.
    await vi.advanceTimersByTimeAsync(100);
    stop.abort();
    await vi.advanceTimersByTimeAsync(1_000);
    await outcome;
    expect(subscribed).toEqual([]);
  });
});

/*
 * A send that reaches a crashed runtime reverts it on the server and is refused with
 * proof that the message was not accepted. The client sends the identical request
 * again, which is safe because a repeated message ID cannot be accepted twice.
 */
describe("A2AGrpcConversationClient.send, when the gateway did not accept the message", () => {
  /** The error a2a-go writes for kagent's ErrSendNotAccepted. */
  const notAccepted = (metadata: Record<string, string> = { reason: "KAGENT_SEND_NOT_ACCEPTED", retryAfterMs: "100" }, code = Code.FailedPrecondition) =>
    new ConnectError("input was not accepted; retry after the session becomes available", code, undefined, [
      { desc: ErrorInfoSchema, value: { reason: "UNSUPPORTED_OPERATION", domain: "a2a-protocol.org", metadata } },
    ]);

  const completed = statusFrame({ state: TaskState.COMPLETED });

  beforeEach(() => vi.useFakeTimers());
  afterEach(() => vi.useRealTimers());

  async function run(attempt: (n: number) => AsyncGenerator<unknown>, signal?: AbortSignal, stopResending?: AbortSignal) {
    const requests: SendMessageRequest[] = [];
    serve(({ service }) => {
      service(A2AService, {
        sendStreamingMessage: async function* (request) {
          requests.push(request);
          for await (const frame of attempt(requests.length)) yield frame as never;
        },
      });
    });
    const events: ConversationEvent[] = [];
    let error: unknown;
    let done = false;
    const turn = (async () => {
      try {
        for await (const event of new A2AGrpcConversationClient().send({
          conversation: CONVERSATION,
          text: "why is checkout crashlooping?",
          messageId: "msg-local-1",
          signal,
          stopResending,
        })) {
          events.push(event);
        }
      } catch (cause) {
        error = cause;
      } finally {
        done = true;
      }
    })();
    for (let tick = 0; !done && tick < 600; tick += 1) {
      await vi.advanceTimersByTimeAsync(100);
    }
    expect(done).toBe(true);
    await turn;
    return { events, error, requests };
  }

  it("re-sends the identical request until the gateway accepts it", async () => {
    const { events, error, requests } = await run(async function* (n) {
      if (n < 3) throw notAccepted();
      yield completed;
    });
    expect(error).toBeUndefined();
    expect(requests).toHaveLength(3);
    expect(requests.map((request) => request.message?.messageId)).toEqual(["msg-local-1", "msg-local-1", "msg-local-1"]);
    expect(requests[2]).toEqual(requests[0]);
    expect(events.at(-1)).toMatchObject({ type: "status", state: "completed" });
  });

  it("waits as long as the gateway asks before re-sending", async () => {
    const sentAt: number[] = [];
    const { error } = await run(async function* (n) {
      sentAt.push(Date.now());
      if (n === 1) throw notAccepted({ reason: "KAGENT_SEND_NOT_ACCEPTED", retryAfterMs: "1500" });
      yield completed;
    });
    expect(error).toBeUndefined();
    expect(sentAt[1] - sentAt[0]).toBeGreaterThanOrEqual(1_500);
  });

  it("never re-sends once a frame has arrived", async () => {
    const { error, requests } = await run(async function* () {
      yield statusFrame({});
      throw notAccepted();
    });
    expect(error).toMatchObject({ code: "FailedPrecondition" });
    expect(mayNeedRecovery(error)).toBe(false);
    expect(requests).toHaveLength(1);
  });

  it.each([
    ["an earlier turn that is still open", notAccepted({ reason: TURN_ACTIVE }), TURN_ACTIVE],
    ["another metadata reason", notAccepted({ reason: "SOMETHING_ELSE" }), undefined],
    ["no metadata, as for a runtime that cannot be recovered", notAccepted({}), undefined],
    ["another gRPC code", notAccepted(undefined, Code.Unavailable), undefined],
    ["no ErrorInfo", new ConnectError("Session runtime cannot be recovered; start another conversation", Code.FailedPrecondition), undefined],
  ])("does not re-send for %s", async (_, refusal, reason) => {
    const { error, requests } = await run(async function* () {
      yield* [];
      throw refusal;
    });
    expect(error).toBeDefined();
    expect(isSendNotAccepted(error)).toBe(false);
    expect((error as { reason?: string }).reason).toBe(reason);
    expect(mayNeedRecovery(error)).toBe(reason !== undefined);
    expect(requests).toHaveLength(1);
  });

  it("keeps the gateway's words for a busy Session", async () => {
    const { error } = await run(async function* () {
      yield* [];
      throw new ConnectError("resource conflict", Code.FailedPrecondition, undefined, [
        { desc: ErrorInfoSchema, value: { reason: "UNSUPPORTED_OPERATION", domain: "a2a-protocol.org", metadata: { reason: TURN_ACTIVE } } },
      ]);
    });
    expect(error).toMatchObject({ message: "resource conflict", code: "FailedPrecondition", reason: TURN_ACTIVE });
  });

  it("doubles the wait between re-sends, up to two seconds", async () => {
    const sentAt: number[] = [];
    await run(async function* () {
      sentAt.push(Date.now());
      yield* [];
      throw notAccepted();
    });
    const waits = sentAt.slice(1).map((at, i) => at - sentAt[i]);
    expect(waits.slice(0, 6)).toEqual([100, 200, 400, 800, 1_600, 2_000]);
    expect(Math.max(...waits)).toBe(2_000);
  });

  it("surfaces the refusal as not accepted once the retry window is spent", async () => {
    const { error, requests } = await run(async function* () {
      yield* [];
      throw notAccepted();
    });
    expect(error).toMatchObject({ code: "FailedPrecondition", reason: SEND_NOT_ACCEPTED });
    expect(isSendNotAccepted(error)).toBe(true);
    // 100 ms doubling to 2 s within 30 s: 19 sends, rather than one every 100 ms.
    expect(requests).toHaveLength(19);
  });

  it("keeps re-sending while the runtime recovers, and says so when the window is spent", async () => {
    const sentAt: number[] = [];
    const { error } = await run(async function* () {
      sentAt.push(Date.now());
      yield* [];
      throw notAccepted({ reason: "KAGENT_SEND_NOT_ACCEPTED", state: "RECOVERING", retryAfterMs: "1000" });
    });
    expect(error).toMatchObject({ reason: SEND_NOT_ACCEPTED, message: "The agent's runtime is still recovering from a crash." });
    expect(mayNeedRecovery(error)).toBe(true);
    // The gateway's longer delay is the floor, so a recovery costs a few sends.
    expect(sentAt[1] - sentAt[0]).toBeGreaterThanOrEqual(1_000);
  });

  it("stops re-sending once the reader stops before the task is named, mid-wait", async () => {
    const stop = new AbortController();
    const { error, requests } = await run(async function* () {
      // Stop arrives while the client waits to send again.
      setTimeout(() => stop.abort(), 50);
      yield* [];
      throw notAccepted({ reason: "KAGENT_SEND_NOT_ACCEPTED", retryAfterMs: "1000" });
    }, undefined, stop.signal);
    expect(requests).toHaveLength(1);
    // The turn is not aborted: the last refusal ends it, and nothing is running.
    expect(error).toMatchObject({ code: "FailedPrecondition" });
  });

  it("never re-sends a refusal that arrives after the reader stopped", async () => {
    const stop = new AbortController();
    stop.abort();
    const { error, requests } = await run(async function* () {
      yield* [];
      throw notAccepted();
    }, undefined, stop.signal);
    expect(requests).toHaveLength(1);
    expect(error).toMatchObject({ code: "FailedPrecondition" });
  });

  it("stops re-sending when the reader presses stop", async () => {
    const stop = new AbortController();
    // The reader presses stop while the client waits to send a third time.
    const { error, requests } = await run(async function* (n) {
      if (n === 2) setTimeout(() => stop.abort(), 50);
      yield* [];
      throw notAccepted({ reason: "KAGENT_SEND_NOT_ACCEPTED", retryAfterMs: "1000" });
    }, stop.signal);
    expect(error).toMatchObject({ name: "AbortError" });
    expect(requests).toHaveLength(2);
  });
});

describe("a conversation opened mid-reply", () => {
  it("reports the running task and follows it without sending a message", async () => {
    let sends = 0;
    const subscribed: string[] = [];
    serve(({ service }) => {
      service(A2AService, {
        listTasks: () => ({
          tasks: [
            { id: "task-1", contextId: CONVERSATION.id, status: { state: TaskState.COMPLETED } },
            { id: "task-2", contextId: CONVERSATION.id, status: { state: TaskState.WORKING } },
          ],
          nextPageToken: "",
        }) as never,
        sendStreamingMessage: () => {
          sends += 1;
          return (async function* () {})();
        },
        subscribeToTask: async function* (request) {
          subscribed.push(request.id);
          yield statusFrame({ taskId: request.id, state: TaskState.COMPLETED }) as never;
        },
      });
    });
    const client = new A2AGrpcConversationClient();

    const history = await client.history(CONVERSATION);
    const events: ConversationEvent[] = [];
    for await (const event of client.send({ conversation: CONVERSATION, text: "", attachTo: history.runningTaskId })) {
      events.push(event);
    }

    expect(history.runningTaskId).toBe("task-2");
    expect(subscribed).toEqual(["task-2"]);
    expect(sends).toBe(0);
    expect(events.at(-1)).toMatchObject({ type: "status", state: "completed", taskId: "task-2" });
  });
});
