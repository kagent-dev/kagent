/**
 * A conversation transport with no backend behind it.
 *
 * It replays a scripted turn — status, a tool call, its result, streamed text —
 * so the conversation UI can be built and demonstrated against every rendering case
 * before the real A2A client exists, and so those cases stay reachable
 * afterwards without a cluster.
 *
 * This is mock infrastructure that happens to live beside the port it
 * implements, which is why it reads the conversation scenario from `src/mocks`: the
 * alternative is a second copy of that contract, and two copies drift. The real
 * client will never import any of it.
 */

import { currentConversationScenario } from "@/mocks/scenario";
import { allAgentInstances, instanceShareForToken } from "@/mocks/state";
import { ApiError } from "../ApiError";
import { agentInstanceShareToken } from "../shareToken";
import { HITL_EXTENSION_URI, type PendingRequest, type ToolApprovalDecision } from "./hitl";
import { conversationKey } from "./types";
import type {
  ConversationClient,
  ConversationRef,
  ConversationEvent,
  ConversationHistory,
  ConversationMessage,
  ConversationPart,
  SendMessageInput,
} from "./types";
import { LinkFile, mediaTypeOf } from "./attachments";

const TIMING = {
  ok: { step: 300, word: 45 },
  // Slow enough that a turn can be reliably cancelled mid-stream, which is the
  // only way to test cancelling at all.
  slow: { step: 1_200, word: 400 },
  error: { step: 300, word: 45 },
  asks: { step: 300, word: 45 },
  "asks-text": { step: 300, word: 45 },
  approves: { step: 300, word: 45 },
} as const;

/**
 * What the scripted `ask_user` turn asks.
 *
 * Two questions, one single-choice and one multi, because the payload's `multiple`
 * flag decides how each renders and how many answers go back — and a fixture with
 * one question of one kind leaves the other half of that untested.
 */
const QUESTION = "Which pizza toppings would you like? You can choose more than one.";
const TOPPINGS = ["Pepperoni", "Mushroom", "Pineapple"];
const SIZE_QUESTION = "What size pizza would you like?";
const SIZES = ["Small", "Medium", "Large"];
/** The one-field variant: no choices offered, so the agent wants prose. */
const NOTE_QUESTION = "What should I put on the order note?";
/** The correlation id, which a real answer echoes verbatim. */
const REQUEST_ID = "adk-mock-ask-1";
/** What the `approves` turn asks permission to run. */
const APPROVAL_TOOLS = [
  { id: "restart", name: "k8s_rollout_restart", args: { namespace: "shop", resource: "deployment/checkout" } },
  { id: "scale", name: "k8s_scale", args: { namespace: "shop", resource: "deployment/cart", replicas: 0 } },
];

/** Where the scripted turn gives up when the scenario asks it to fail. */
const FAILURE_MESSAGE =
  "The agent stopped responding. The connection to the runtime was lost.";

/**
 * Where this fixture says what it is doing, for the browser suite to wait on — the
 * same instrument `src/mocks/transport.ts` publishes for RPC calls, and for the same
 * reason: under a substituted transport there is no request on the wire to watch.
 * Counters rather than a boolean, so a waiter can name the turn it means.
 */
export const MOCK_CONVERSATION_PROPERTY = "__kagentMockConversation";

export interface MockConversationActivity {
  /** Turns this fixture has begun streaming since the page loaded. */
  started: number;
  /** Turns it has stopped streaming — completed, failed, parked, or cancelled. */
  finished: number;
}

const activity: MockConversationActivity = { started: 0, finished: 0 };

/**
 * Called from the constructor rather than at module load: this module is imported in
 * every build and instantiated only in mock mode.
 */
function publishActivity(): void {
  if (typeof window === "undefined") return;
  (window as unknown as Record<string, unknown>)[MOCK_CONVERSATION_PROPERTY] = activity;
}

/** A promise the browser suite may set to hold history reads until it resolves. */
export const MOCK_HISTORY_GATE_PROPERTY = "__kagentMockHistoryGate";

function historyGate(): Promise<unknown> | undefined {
  if (typeof window === "undefined") return undefined;
  return (window as unknown as Record<string, Promise<unknown> | undefined>)[
    MOCK_HISTORY_GATE_PROPERTY
  ];
}

export class MockConversationClient implements ConversationClient {
  readonly protocolVersion = "mock";

  /** Per-conversation transcript, so history reflects what was actually said. */
  private readonly transcripts = new Map<string, ConversationMessage[]>();
  private turn = 0;

  /**
   * Distinguishes this client's turns from those of any earlier one.
   *
   * The turn counter restarts with each new client, but transcripts now outlive
   * it — so without this, the first turn after a reload reuses the message ids
   * of the first turn before it, and React sees two children with the same key.
   */
  private readonly runId = Math.random().toString(36).slice(2, 10);

  constructor() {
    publishActivity();
  }

  async history(
    conversation: ConversationRef,
    options: { signal?: AbortSignal } = {},
  ): Promise<ConversationHistory> {
    await delay(250, options.signal);
    await historyGate();
    refuseAnInvalidShare(conversation);
    const conversationId = conversationKey(conversation);
    // An instance that was talked to before opens with that conversation in it; a
    // brand-new one opens empty. Both are states the UI has to render.
    //
    // Snapshots, not the stored objects: a consumer keeps what it is handed, and
    // this client goes on mutating its own copies as turns stream.
    return {
      messages: this.transcriptFor(conversationId).map(snapshot),
      // A parked turn outlives the page that watched it park, exactly as it does on
      // a cluster: the controller keeps the task non-terminal, so a reload lands
      // back in a conversation that is still holding a question.
      awaitingReply: loadParked(conversationId),
    };
  }

  /**
   * One turn, counted at both ends. Kept out of the script below because `finally` is
   * the one place that sees every ending — completed, refused, failed, parked, or
   * cancelled by a consumer that stopped iterating.
   */
  async *send(input: SendMessageInput): AsyncIterable<ConversationEvent> {
    activity.started += 1;
    try {
      // A link's URL is already in the text; like the real client, it gets no chip.
      yield* this.stream({ ...input, files: input.files?.filter((file) => !(file instanceof LinkFile)) });
    } finally {
      activity.finished += 1;
    }
  }

  private async *stream(input: SendMessageInput): AsyncIterable<ConversationEvent> {
    const { conversation, text, signal } = input;
    const conversationId = conversationKey(conversation);
    const scenario = currentConversationScenario();
    const timing = TIMING[scenario];

    /*
     * The controller refuses a message while a question is pending, and so does
     * this -- a Session can own only one active task. A fixture that accepted it
     * would let a
     * build that never shows the parked state pass every browser test, which is
     * how the reported conversation came to look like an agent that had broken.
     */
    /*
     * The gateway refuses a message for an instance that is not ready, and so does
     * this. It answers `UnsupportedOperation` naming the state -- see the precondition
     * in `InteractionService.resolveSend`.
     *
     * Added because its absence made a real property untestable rather than merely
     * untested: a page that sends into a suspended conversation without resuming it
     * first gets a refusal on a cluster and a perfectly good answer here, so every
     * browser test passed either way. Both products resume before sending; without
     * this, nothing checks that they do.
     */
    const instance = allAgentInstances().find(
      (row) =>
        row.id === conversation.id,
    );
    if (instance && instance.state !== "ready") {
      yield {
        type: "error",
        error: new ApiError(
          `agent instance is ${instance.state}, not ready; resume it before sending`,
          { kind: "http", status: 400, url: "A2AService/SendStreamingMessage" },
        ),
      };
      return;
    }

    const parked = loadParked(conversationId);
    if (parked && input.taskId !== parked.taskId) {
      yield {
        type: "error",
        error: new ApiError(
          "the agent is waiting for a reply to its last message; answer it, or cancel that task to start a new one",
          { kind: "http", status: 400, url: "A2AService/SendStreamingMessage" },
        ),
      };
      return;
    }

    if (parked) {
      /*
       * The answer resumes the parked turn rather than opening a new one.
       *
       * That is the gateway's own rule: a parked task already *is* the instance's
       * active-task slot, so a message naming it continues that turn and the
       * one-turn-per-instance invariant holds untouched. A message that does not
       * name it is refused above, in the controller's own words.
      */
      const answered = this.transcriptFor(conversationId);
      const structured = readAnswer(input.hitl);
      const decisions = parked.kind === "tool_approval" ? readDecisions(input.hitl) : undefined;
      const reply: ConversationMessage = {
        id: input.messageId ?? `${parked.taskId}-answer`,
        role: "user",
        parts: decisions && parked.kind === "tool_approval"
          ? [{ kind: "tool_approval", approval: { tools: parked.tools, decisions, askedBy: parked.askedBy } }]
          : structured && parked.kind === "ask_user" && structured.id === parked.requestId
            ? [
                {
                  kind: "ask_user",
                  interaction: {
                    questions: parked.questions,
                    answers: structured.answers,
                    askedBy: parked.askedBy,
                  },
                },
              ]
            : [{ kind: "text", text }],
        createdAt: new Date().toISOString(),
        taskId: parked.taskId,
      };
      answered.push(reply);
      // An approved tool runs, as on the controller, so its call settles with a result.
      if (decisions && parked.kind === "tool_approval") {
        for (const tool of parked.tools) {
          if (!decisions.some((decision) => decision.id === tool.id && decision.approved)) continue;
          answered.push(
            dataMessage(`${parked.taskId}-${tool.id}-result`, parked.taskId, "tool_result", {
              id: tool.callId ?? tool.id,
              name: tool.name,
              response: { output: `${tool.name} finished.` },
            }),
          );
        }
      }
      /*
       * What the agent understood, which is not the same as what it received.
       *
       * The runtime reads the structured answer only from a message that both
       * declares the extension and carries the payload under its URI; anything else
       * reaches the agent as ordinary prose, the turn resumes, and the reply reads
       * as though it worked. So the acknowledgement here says which happened — that
       * silent failure is the reason this fixture bothers to check.
       */
      const acknowledgement = message(
        `${parked.taskId}-ack`,
        "agent",
        decisions
          ? `Noted: ${decisions.filter((decision) => decision.approved).length} of ${decisions.length} tools approved.`
          : structured && parked.kind === "ask_user" && structured.id === parked.requestId
            ? `Noted: **${structured.answers.map((a) => a.join(", ")).join("; ")}**.`
            : parked.kind === "access_request"
              ? "I can reach the sources now. The weekly numbers table is ready."
              : `I did not catch a choice in that.`,
        parked.taskId,
      );
      answered.push(acknowledgement);
      this.persist(conversationId);
      clearParked(conversationId);

      yield { type: "status", state: "working", taskId: parked.taskId };
      if (await stopped(signal, timing.step)) return;
      yield { type: "message", message: snapshot(acknowledgement) };
      yield { type: "status", state: "completed", taskId: parked.taskId };
      return;
    }

    this.turn += 1;
    const taskId = `mock-${this.runId}-task-${this.turn}`;
    const transcript = this.transcriptFor(conversationId);

    /*
     * The reader's own message is *recorded* and never *announced*.
     *
     * That asymmetry is the whole point, and it is copied from the cluster rather
     * than chosen. Measured against the A2A gateway on 2026-08-24: a live turn
     * emits two frames — `WORKING` then `COMPLETED` — and no message frame of any
     * kind, while `ListTasks` afterwards holds the user's message and nothing
     * else. So a backend remembers what the reader said and never says it back.
     *
     * This client used to yield it as an event, and that single line of
     * generosity kept the whole browser suite green over the defect it existed to
     * catch: the transcript looked right in fixtures and was empty of the reader's
     * words on a cluster, until they reloaded. A fixture more permissive than the
     * backend is a fixture that hides the bug it is for.
     */
    const userMessage = message(input.messageId ?? `${taskId}-user`, "user", text, taskId);
    // Described, not stored: sessionStorage holds JSON, and a reload shows the chip
    // without a download link.
    const files = (input.files ?? []).map(
      (file): ConversationPart => ({
        kind: "file",
        name: file.name,
        mediaType: mediaTypeOf(file),
        size: file.size,
      }),
    );
    userMessage.parts = [...(text ? userMessage.parts : []), ...files];
    transcript.push(userMessage);
    this.persist(conversationId);
    yield { type: "status", state: "submitted", taskId };

    if (await stopped(signal, timing.step)) return;
    yield { type: "status", state: "working", taskId };

    if (scenario === "error") {
      // Fail after the turn is visibly under way, which is the case worth
      // rendering: the user has already seen it start.
      if (await stopped(signal, timing.step)) return;
      yield { type: "error", error: new Error(FAILURE_MESSAGE) };
      return;
    }

    if (scenario === "approves") {
      // The agent calls two tools that need permission, and the turn parks on the request.
      const tools = APPROVAL_TOOLS.map((tool) => ({ ...tool, id: `adk-${taskId}-${tool.id}`, callId: `call-${taskId}-${tool.id}` }));
      const calls: ConversationMessage = {
        id: `${taskId}-calls`,
        role: "agent",
        taskId,
        createdAt: new Date().toISOString(),
        parts: tools.map((tool) => ({
          kind: "data",
          dataKind: "tool_call",
          data: { id: tool.callId, name: tool.name, args: tool.args },
        })),
      };
      transcript.push(calls);
      this.persist(conversationId);
      yield { type: "message", message: snapshot(calls) };
      const request: PendingRequest = { kind: "tool_approval", taskId, tools };
      saveParked(conversationId, request);
      yield { type: "status", state: "input_required", taskId, awaiting: request };
      return;
    }

    const toolCall = dataMessage(`${taskId}-tool-call`, taskId, "tool_call", {
      id: `call-${taskId}`,
      name: "k8s_get_pods",
      args: { namespace: "kagent" },
    });
    transcript.push(toolCall);
    this.persist(conversationId);
    yield { type: "message", message: snapshot(toolCall) };

    if (await stopped(signal, timing.step)) return;

    const toolResult = dataMessage(`${taskId}-tool-result`, taskId, "tool_result", {
      id: `call-${taskId}`,
      name: "k8s_get_pods",
      response: { output: "3 pods running in kagent" },
    });
    transcript.push(toolResult);
    this.persist(conversationId);
    yield { type: "message", message: snapshot(toolResult) };

    if (await stopped(signal, timing.step)) return;

    // Streamed prose: an empty message first, then deltas — mirroring how a real
    // transport delivers a response the UI has to append to rather than replace.
    //
    // The announcement is a snapshot, not the transcript's own object: this
    // method goes on to mutate `reply` as chunks arrive, and handing the
    // consumer that same reference would apply the first chunk twice — once
    // through the shared object, once through the delta event.
    const reply = message(`${taskId}-reply`, "agent", "", taskId);
    transcript.push(reply);
    this.persist(conversationId);
    yield { type: "message", message: snapshot(reply) };

    // Markdown, because a real agent writes it and this page renders it — a plain-prose
    // fixture would leave the whole `MarkdownMessage` path unexercised by every browser
    // test, which is how it could break without anything failing.
    const answer = [
      "There are **3 pods** running in the `kagent` namespace:",
      "",
      "- `kagent-controller` — the reconciler",
      "- `kagent-ui` — this page",
      "- `kagent-tools` — the tool server",
      "",
      ...(text ? [`You asked: "${text}".`] : []),
      ...(input.files?.length
        ? ["", `You attached: ${input.files.map((file) => file.name).join(", ")}.`]
        : []),
    ].join("\n");
    for (const chunk of answer.match(/\S+\s*/g) ?? []) {
      if (await stopped(signal, timing.word)) return;
      appendText(reply, chunk);
      yield { type: "delta", messageId: reply.id, text: chunk };
    }

    // Committed once the reply is whole rather than per chunk: a partial answer
    // is not something a backend would have recorded as the turn's result.
    this.persist(conversationId);

    // An agent-sent file, so its chip has something to render.
    if (input.files?.length) {
      const report: ConversationMessage = {
        id: `${taskId}-file`,
        role: "agent",
        taskId,
        createdAt: new Date().toISOString(),
        parts: [
          {
            kind: "file",
            name: "summary.txt",
            mediaType: "text/plain",
            size: 12,
            blob: new Blob(["3 pods ready"], { type: "text/plain" }),
          },
        ],
      };
      transcript.push(report);
      this.persist(conversationId);
      yield { type: "message", message: snapshot(report) };
    }

    if (scenario === "asks" || scenario === "asks-text") {
      /*
       * The turn ends by asking rather than by finishing.
       *
       * The real transport receives a raw call and fallback prose here, then
       * normalises both away. This mock implements the same ConversationClient boundary,
       * so the structured pending request below is the only representation.
       */
      const questions =
        scenario === "asks-text"
          ? [{ question: NOTE_QUESTION, choices: [], multiple: false }]
          : [
              { question: SIZE_QUESTION, choices: SIZES, multiple: false },
              { question: QUESTION, choices: TOPPINGS, multiple: true },
            ];

      this.persist(conversationId);
      const request: PendingRequest = {
        kind: "ask_user",
        taskId,
        requestId: REQUEST_ID,
        questions,
      };
      saveParked(conversationId, request);
      // The payload rides on the status, as it does on the wire — the choices are
      // the metadata of the message this status carried.
      yield { type: "status", state: "input_required", taskId, awaiting: request };
      return;
    }

    yield { type: "status", state: "completed", taskId };
  }

  /**
   * Acknowledges the stop. Nothing is added to the transcript: the turn is
   * already over locally, and a note appended here would be invisible until the
   * next time history was fetched — a message that materialises on reload and
   * was never in the conversation the user watched. The UI reports a cancelled
   * turn from its own state instead.
   */
  async cancel(conversation: ConversationRef, taskId: string): Promise<void> {
    await delay(120);
    /*
     * Giving up the question frees the conversation, which is the controller's own
     * behaviour and the only way out of a parked turn: `CancelTask` records the
     * cancellation locally even when the runtime cannot help, precisely so a
     * conversation holding a question can always be recovered.
     */
    const conversationId = conversationKey(conversation);
    if (loadParked(conversationId)?.taskId === taskId) clearParked(conversationId);
  }

  private transcriptFor(conversationId: string): ConversationMessage[] {
    const existing = this.transcripts.get(conversationId);
    if (existing) return existing;
    const fresh = loadTranscript(conversationId) ?? SEEDED_TRANSCRIPTS[conversationId]?.() ?? [];
    this.transcripts.set(conversationId, fresh);
    return fresh;
  }

  /** Records the conversation so far, the way a real backend would have. */
  private persist(conversationId: string): void {
    saveTranscript(conversationId, this.transcripts.get(conversationId) ?? []);
  }
}

/**
 * Where a conversation lives between page loads.
 *
 * `sessionStorage`, not memory alone: a real backend remembers what was said, so
 * a mock that forgets on reload would make the UI look broken in a way the
 * product is not. Scoped to the tab, so it starts clean for every browser
 * context — which is what keeps one test's conversation out of the next one's.
 */
const STORAGE_PREFIX = "kagent.mockConversation.";

/**
 * Where a pending question lives between page loads.
 *
 * Beside the transcript and not inside it, because a pending interaction is task
 * state rather than a message. The raw protocol call and prose do not render; what
 * has to survive is the request and the fact that the *turn* never ended.
 */
const PARKED_PREFIX = "kagent.mockConversation.parked.";

function loadParked(conversationId: string): PendingRequest | undefined {
  try {
    const raw = window.sessionStorage.getItem(PARKED_PREFIX + conversationId);
    // Null is never touched, so a seeded wait applies; "" is a cleared one.
    if (raw === null) return SEEDED_PARKED[conversationId];
    return raw ? (JSON.parse(raw) as PendingRequest) : undefined;
  } catch {
    return undefined;
  }
}

function saveParked(conversationId: string, request: PendingRequest): void {
  try {
    window.sessionStorage.setItem(PARKED_PREFIX + conversationId, JSON.stringify(request));
  } catch {
    // Not being able to persist costs the parked state a reload, nothing more.
  }
}

/**
 * The structured answer, as the runtime would read it.
 *
 * Both conditions, because the runtime applies both: the payload has to be under the
 * extension's own URI, and it has to say what it is. Returns nothing otherwise, which
 * is what the runtime does — silently.
 */
function readAnswer(
  hitl: Record<string, unknown> | undefined,
): { id: string; answers: string[][] } | undefined {
  const payload = hitl?.[HITL_EXTENSION_URI];
  if (typeof payload !== "object" || payload === null) return undefined;
  const body = payload as Record<string, unknown>;
  if (body.type !== "ask_user_response" || typeof body.id !== "string") return undefined;
  const answers = Array.isArray(body.answers)
    ? body.answers.map((entry) => {
        const value = (entry as Record<string, unknown>)?.answer;
        return Array.isArray(value) ? value.map(String) : [];
      })
    : [];
  return { id: body.id, answers };
}

/** A tool approval answer, as the runtime reads it. */
function readDecisions(hitl: Record<string, unknown> | undefined): ToolApprovalDecision[] | undefined {
  const payload = hitl?.[HITL_EXTENSION_URI] as Record<string, unknown> | undefined;
  if (payload?.type !== "tool_approval_response" || !Array.isArray(payload.approvals)) return undefined;
  return payload.approvals.map((entry: Record<string, unknown>) => ({
    id: String(entry.id),
    approved: entry.approved === true,
    ...(typeof entry.rejection_reason === "string" ? { rejectionReason: entry.rejection_reason } : {}),
  }));
}

function clearParked(conversationId: string): void {
  try {
    window.sessionStorage.setItem(PARKED_PREFIX + conversationId, "");
  } catch {
    // See above.
  }
}

function loadTranscript(conversationId: string): ConversationMessage[] | null {
  try {
    const raw = window.sessionStorage.getItem(STORAGE_PREFIX + conversationId);
    return raw ? (JSON.parse(raw) as ConversationMessage[]) : null;
  } catch {
    // Storage can be unavailable or hold something unparseable; either way the
    // conversation simply starts from its seed.
    return null;
  }
}

function saveTranscript(conversationId: string, messages: ConversationMessage[]): void {
  try {
    // Bytes don't survive JSON, so a reloaded file chip is described only, as with user files.
    const withoutBytes = JSON.stringify(messages, (_, value) => (value instanceof Blob ? undefined : value));
    window.sessionStorage.setItem(STORAGE_PREFIX + conversationId, withoutBytes);
  } catch {
    // Not being able to persist costs the transcript a reload, nothing more.
  }
}

/**
 * What the fixture backend needs to fake a checkpoint, which only this file knows.
 *
 * A checkpoint is a turn boundary and a fork is the transcript up to one, so both
 * are questions about the conversation — and the conversation lives here rather than
 * in `src/mocks/state.ts`. The alternative was the transport reaching into this
 * file's storage keys, which is the same coupling with nothing naming it.
 */
export function mockTranscriptOf(conversationId: string): ConversationMessage[] {
  return loadTranscript(conversationId) ?? SEEDED_TRANSCRIPTS[conversationId]?.() ?? [];
}

/** The turn a checkpoint taken now would sit at, or nothing if nothing was said. */
export function mockLatestTaskId(conversationId: string): string {
  const messages = mockTranscriptOf(conversationId);
  for (let index = messages.length - 1; index >= 0; index -= 1) {
    const taskId = messages[index].taskId;
    if (taskId) return taskId;
  }
  return "";
}

/**
 * Copies the source's transcript up to and including one turn, as a fork's history.
 *
 * Truncating is what makes a fork of an earlier boundary different from a fork of
 * the latest one, and it is the behaviour the whole feature rests on — a fixture
 * that copied the lot would let a broken cutoff look right.
 */
export function mockForkTranscript(
  sourceId: string,
  forkId: string,
  headTaskId: string,
): void {
  const messages = mockTranscriptOf(sourceId);
  let end = -1;
  for (let index = messages.length - 1; index >= 0 && end === -1; index -= 1) {
    if (messages[index].taskId === headTaskId) end = index;
  }
  saveTranscript(forkId, end === -1 ? messages : messages.slice(0, end + 1));
}

/**
 * Conversations that already exist when the app opens.
 *
 * Built fresh per call so one test's turns cannot leak into the next.
 */
const SEEDED_TRANSCRIPTS: Record<string, () => ConversationMessage[]> = {
  // Keyed by `instance-id`, which is what a conversation is addressed
  // by now — the same key `conversationKey` builds. This is the first instance in
  // `mockAgentInstances`, so the fixture agent a reader opens first has a
  // conversation already in it.
  "6f1c9d20-1b7a-4a1e-9a3f-2c0d8e5b1a44": () => [
    message("seed-1-user", "user", "Why is checkout crashlooping?", "seed-task-1"),
    dataMessage("seed-1-call", "seed-task-1", "tool_call", {
      id: "call-seed-1",
      name: "k8s_get_events",
      // Out of alphabetical order on purpose. These args reach the app as a protobuf
      // `Struct`, whose field order is whatever the sender emitted — for a Go map, a
      // different order every marshal. A fixture in tidy order would let a renderer
      // that prints the wire order look correct while the real page reshuffled.
      args: { resource: "deployment/checkout", namespace: "shop" },
    }),
    dataMessage("seed-1-result", "seed-task-1", "tool_result", {
      id: "call-seed-1",
      name: "k8s_get_events",
      // Deliberately the other spelling. The controller sends `output`, which the
      // live turn above uses; this seeded history keeps `result` so both shapes
      // stay exercised — a renderer that only understood one of them showed a
      // page of real tool output as `{}`.
      response: {
        result: "BackOff: liveness probe failed on :8080/healthz",
        isError: false,
      },
    }),
    message(
      "seed-1-reply",
      "agent",
      [
        "The checkout deployment is failing its liveness probe on port 8080. The container starts, but /healthz never returns 200, so the kubelet restarts it.",
        "",
        "```mermaid",
        "flowchart TD",
        "  A[Container starts] --> B{/healthz returns 200?}",
        "  B -- yes --> C[Ready]",
        "  B -- no --> D[Kubelet restarts container]",
        "  D --> A",
        "```",
      ].join("\n"),
      "seed-task-1",
    ),
  ],
  // A report_blocker result in each state, wrapped the way each harness sends it.
  "5a3c8e17-4b92-4d05-9f61-8c2e7a03b4d9": () => [
    message("seed-3-user", "user", "Build the weekly numbers table.", "seed-task-3"),
    ...blockerCall("pending", "mcp__kagent_actor__report_blocker",
      { target: "https://api.stripe.com/v1/charges", error: "curl: (56) CONNECT tunnel failed, response 403", reason: "I need last week's charges for the revenue table." },
      { result: [{ type: "text", text: JSON.stringify({ id: accessRequestId(40), kind: "egress", status: "pending",
        message: "https://api.stripe.com:443 is not granted to this agent. Tell the user what you need and end your turn. The user will tell you when to try again." }) }] }),
    ...blockerCall("session-grant", "kagent_actor.report_blocker",
      { arguments: { target: "https://api.hubapi.com/crm/v3/objects/deals", error: "403 Forbidden", reason: "I need the deal counts." } },
      { result: { result: { content: [], structuredContent: { id: accessRequestId(41), kind: "egress", status: "pending",
        message: "https://api.hubapi.com:443 is not granted to this agent." } }, error: null } }),
    ...blockerCall("agent-policy", "report_blocker",
      { target: "https://pastebin.com/api/api_post.php", error: "403 Forbidden", reason: "I want to share the table as a link." },
      { content: [{ type: "text", text: JSON.stringify({ id: accessRequestId(42), kind: "egress", status: "pending",
        message: "https://pastebin.com:443 is not granted to this agent." }) }], isError: false }),
    ...blockerCall("cluster-internal", "report_blocker",
      { target: "http://metrics.analytics.svc:9090/api/v1/query", error: "403 Forbidden", reason: "I need the error-rate series." },
      { result: JSON.stringify({ id: accessRequestId(43), kind: "egress", status: "pending", message: "http://metrics.analytics.svc:9090 is not granted to this agent." }) }),
    ...blockerCall("no-host", "report_blocker",
      { target: "secret/warehouse-credentials", error: "secret not found", reason: "I need the warehouse login to run the query." },
      { result: { status: "not_grantable", message: "kagent can only grant network access, so the user has to fix this another way. Tell the user what you need and end your turn." } }),
    ...blockerCall("not-grantable", "report_blocker",
      { target: "http://169.254.169.254/latest/meta-data", error: "connection refused", reason: "I want the instance region." },
      { result: { kind: "egress", status: "not_grantable", message: "No grant can allow this target. Tell the user what you need and end your turn." } }),
    ...blockerCall("no-block-found", "report_blocker",
      { target: "https://api.github.com/repos/kagent-dev/kagent", error: "502 Bad Gateway", reason: "I need the star count." },
      { result: { kind: "egress", status: "no_block_found", message: "Policy allows https://api.github.com:443. If you called a different scheme, host, or port, report the exact URL you called. Otherwise the failure is not access; treat it as an outage." } }),
    message("seed-3-reply", "agent", "Some sources are blocked. I asked for access to the ones I need.", "seed-task-3"),
  ],
  /*
   * An *unnamed* conversation with something said in it.
   *
   * Here so the derived title has anything to derive from. A conversation nobody
   * has named is titled from its first message, and that is only free where the
   * transcript has already been read — which is this page and nowhere else. With
   * every seeded transcript belonging to a named conversation, the fallback would
   * be unreachable and untestable while looking implemented.
   */
  "2b6e0c45-8a71-4f39-9d02-3c85f1a7e6d0": () => [
    message(
      "seed-2-user",
      "user",
      "Summarise last night's deploy for the incident channel, and note anything that rolled back",
      "seed-task-2",
    ),
    message(
      "seed-2-reply",
      "agent",
      "Two services rolled at 23:40; both reached ready. Nothing rolled back.",
      "seed-task-2",
    ),
    // One turn with a done, a failed and an unanswered tool, so every row state shows in one group.
    message("seed-4-user", "user", "Check the checkout pods, logs and metrics", "seed-task-4"),
    {
      id: "seed-4-calls",
      role: "agent",
      taskId: "seed-task-4",
      createdAt: new Date().toISOString(),
      parts: [
        { kind: "data", dataKind: "tool_call", data: { id: "call-seed-4a", name: "k8s_get_pods", args: { namespace: "shop" } } },
        { kind: "data", dataKind: "tool_call", data: { id: "call-seed-4b", name: "k8s_get_logs", args: { namespace: "shop", pod: "checkout-7d9f" } } },
        { kind: "data", dataKind: "tool_call", data: { id: "call-seed-4c", name: "prometheus_query", args: { query: "rate(http_requests_total{app=\"checkout\"}[5m])" } } },
      ],
    },
    dataMessage("seed-4-result-a", "seed-task-4", "tool_result", {
      id: "call-seed-4a",
      name: "k8s_get_pods",
      response: { output: "NAME            READY   STATUS             RESTARTS\ncheckout-7d9f   0/1     CrashLoopBackOff   12" },
    }),
    dataMessage("seed-4-result-b", "seed-task-4", "tool_result", {
      id: "call-seed-4b",
      name: "k8s_get_logs",
      response: { isError: true, output: "pods \"checkout-7d9f\" is forbidden: cannot get logs in namespace \"shop\"" },
    }),
    message("seed-4-reply", "agent", "Checkout is crashlooping. I could not read its logs, and the metrics query never answered.", "seed-task-4"),
    // An approval splits a call from its result, and a rejected call never gets one.
    message("seed-3-user", "user", "Restart the checkout pods and scale the cart down to zero", "seed-task-3"),
    {
      id: "seed-3-calls",
      role: "agent",
      taskId: "seed-task-3",
      createdAt: new Date().toISOString(),
      parts: [
        {
          kind: "data",
          dataKind: "tool_call",
          data: { id: "call-seed-3a", name: "k8s_rollout_restart", args: { namespace: "shop", resource: "deployment/checkout" } },
        },
        {
          kind: "data",
          dataKind: "tool_call",
          data: { id: "call-seed-3b", name: "k8s_scale", args: { namespace: "shop", resource: "deployment/cart", replicas: 0 } },
        },
      ],
    },
    {
      id: "seed-3-approval",
      role: "user",
      taskId: "seed-task-3",
      createdAt: new Date().toISOString(),
      parts: [
        {
          kind: "tool_approval",
          approval: {
            tools: [
              {
                id: "adk-seed-3a",
                callId: "call-seed-3a",
                name: "k8s_rollout_restart",
                args: { namespace: "shop", resource: "deployment/checkout" },
              },
              {
                id: "adk-seed-3b",
                callId: "call-seed-3b",
                name: "k8s_scale",
                args: { namespace: "shop", resource: "deployment/cart", replicas: 0 },
              },
            ],
            decisions: [
              { id: "adk-seed-3a", approved: true },
              { id: "adk-seed-3b", approved: false, rejectionReason: "Cart must stay up" },
            ],
          },
        },
      ],
    },
    dataMessage("seed-3-result", "seed-task-3", "tool_result", {
      id: "call-seed-3a",
      name: "k8s_rollout_restart",
      response: { output: "deployment.apps/checkout restarted" },
    }),
    message("seed-3-reply", "agent", "I restarted checkout. I left the cart running, as you asked.", "seed-task-3"),
  ],
};

const accessRequestId = (n: number) => `e1f0c2a4-5b6d-4e7f-8a9b-${String(n).padStart(12, "0")}`;

/** Turns that end waiting, as a cluster would serve them on first load. */
const SEEDED_PARKED: Record<string, PendingRequest> = {
  // The blocked turn ends AUTH_REQUIRED on the pending report_blocker results.
  "5a3c8e17-4b92-4d05-9f61-8c2e7a03b4d9": {
    kind: "access_request",
    taskId: "seed-task-3",
    requests: [
      { id: accessRequestId(40), kind: "egress", key: "https://api.stripe.com:443" },
      { id: accessRequestId(41), kind: "egress", key: "https://api.hubapi.com:443" },
      { id: accessRequestId(42), kind: "egress", key: "https://pastebin.com:443" },
      { id: accessRequestId(43), kind: "egress", key: "http://metrics.analytics.svc:9090" },
    ],
  },
};

function message(
  id: string,
  role: ConversationMessage["role"],
  text: string,
  taskId: string,
): ConversationMessage {
  return {
    id,
    role,
    taskId,
    createdAt: new Date().toISOString(),
    parts: [{ kind: "text", text }],
  };
}

/** A report_blocker call and its result, as two agent messages. */
function blockerCall(slug: string, name: string, args: Record<string, unknown>, response: Record<string, unknown>) {
  const id = `call-blocker-${slug}`;
  return [
    dataMessage(`seed-3-${slug}-call`, "seed-task-3", "tool_call", { id, name, args }),
    dataMessage(`seed-3-${slug}-result`, "seed-task-3", "tool_result", { id, name, response }),
  ];
}

function dataMessage(
  id: string,
  taskId: string,
  dataKind: "tool_call" | "tool_result",
  data: Record<string, unknown>,
): ConversationMessage {
  return {
    id,
    role: "agent",
    taskId,
    createdAt: new Date().toISOString(),
    parts: [{ kind: "data", dataKind, data }],
  };
}

function appendText(target: ConversationMessage, chunk: string): void {
  const first = target.parts[0];
  if (first?.kind === "text") first.text += chunk;
}

/** A detached copy, safe to hand out for a message this client still mutates. */
function snapshot(message: ConversationMessage): ConversationMessage {
  return { ...message, parts: message.parts.map((part) => ({ ...part })) };
}

function delay(ms: number, signal?: AbortSignal): Promise<void> {
  return new Promise((resolve) => {
    const timer = setTimeout(resolve, ms);
    signal?.addEventListener(
      "abort",
      () => {
        clearTimeout(timer);
        resolve();
      },
      { once: true },
    );
  });
}

/**
 * Waits, then reports whether the caller gave up while we waited.
 *
 * The wait itself is interruptible, so cancelling a turn stops it now rather
 * than at the end of the current step — which for the slow scenario would be
 * over a second of a button that looks stuck.
 */
async function stopped(signal: AbortSignal | undefined, ms: number): Promise<boolean> {
  await delay(ms, signal);
  return signal?.aborted === true;
}

/**
 * Refuses a conversation opened with a share token the backend never issued.
 *
 * The fixture enforcing what the controller enforces, for the reason this codebase
 * keeps rediscovering: a mock that served the conversation to *any* token would let
 * a build that mangled or dropped the token pass every fixture-backed test, and the
 * miss would read on screen as success.
 *
 * What it cannot check is the header. This client is a client-side fake — it builds
 * no request — so it reads the registration directly rather than seeing what
 * travelled. Proving the header reaches a backend needs the live suite; that gap is
 * recorded in `playwright/DEFERRED.md` rather than papered over here.
 */
function refuseAnInvalidShare(conversation: ConversationRef): void {
  const token = agentInstanceShareToken(conversation.id);
  if (!token) return;

  const share = instanceShareForToken(token);
  if (!share || share.agentInstanceId !== conversation.id) {
    throw new ApiError("invalid or expired share token", {
      kind: "http",
      status: 403,
      url: "AgentInstanceService/share",
    });
  }
}
