/**
 * The conversation port: what the UI needs from a conversation transport, stated
 * without reference to how that transport works.
 *
 * kagent speaks A2A, and A2A is moving to 1.0 — a change of wire types, of
 * streaming envelope, and of client library. Everything the conversation UI renders is
 * defined here instead, in the app's own vocabulary, so that migration replaces
 * one implementation of `ConversationClient` and touches nothing that renders.
 */

import type { AskUserRecord, PendingRequest, ToolApprovalRecord } from "./hitl";

export type ConversationRole = "user" | "agent";

export interface ConversationTextPart {
  kind: "text";
  text: string;
}

/** Structured content: a tool call, its result, or anything else non-prose. */
export interface ConversationDataPart {
  kind: "data";
  /** What the payload represents, so a renderer can pick a component. */
  dataKind:
    | "tool_call"
    | "tool_result"
    | "tool_not_run"
    | "structured_output"
    | "unknown";
  data: Record<string, unknown>;
  /** A2A media type, retained so JSON answers are not mistaken for tool payloads. */
  mediaType?: string;
  /** Includes the output-schema digest attached to a structured terminal result. */
  metadata?: Record<string, unknown>;
}

/** A structured human decision, rendered as an audit-friendly status card. */
export interface ConversationToolApprovalPart {
  kind: "tool_approval";
  approval: ToolApprovalRecord;
}

/** A completed ask-user exchange, rendered without its protocol artifacts. */
export interface ConversationAskUserPart {
  kind: "ask_user";
  interaction: AskUserRecord;
}

/** A file sent with a message, or one the agent sent back. */
export interface ConversationFilePart {
  kind: "file";
  name: string;
  mediaType: string;
  size?: number;
  /** Its bytes. Absent when only its description was kept. */
  blob?: Blob;
  /** A remote address, for a file sent by URL rather than by bytes. */
  url?: string;
}

export type ConversationPart =
  | ConversationTextPart
  | ConversationDataPart
  | ConversationToolApprovalPart
  | ConversationAskUserPart
  | ConversationFilePart;

export interface ConversationMessage {
  id: string;
  role: ConversationRole;
  parts: ConversationPart[];
  /** RFC3339. */
  createdAt: string;
  /** The turn this message belongs to, when the transport groups turns. */
  taskId?: string;
}

/** Lifecycle of one agent turn. */
export type ConversationTurnState =
  | "submitted"
  | "working"
  | "input_required"
  | "completed"
  | "failed"
  | "canceled";

export type ConversationEvent =
  /** A complete message arrived. */
  | { type: "message"; message: ConversationMessage }
  /** More text for a message already delivered — the streaming case. */
  | { type: "delta"; messageId: string; text: string }
  /**
   * The turn changed state.
   *
   * `awaiting` rides along when the turn stopped to ask the reader something, because
   * that is where the payload is on the wire — the question, its choices and the
   * correlation id are the metadata of the very message the status carried. Reported
   * here rather than left to a re-read, so the choices appear as the turn parks
   * rather than only after a reload.
   */
  | { type: "status"; state: ConversationTurnState; taskId?: string; awaiting?: PendingRequest }
  /** The answer is done and the runtime is writing a recap before it ends the stream. */
  | { type: "recapping" }
  /** The turn failed. The stream ends after this. */
  | { type: "error"; error: Error };

/** A conversation identified by UUID. */
export interface ConversationRef {
  /** The Session UUID, also its A2A conversation ID. */
  id: string;
  /** Agent selected for A2A routing, as namespace/name. */
  agent: string;
  /** The Session conversation ID. */
  contextId?: string;
}

/** How a conversation is keyed in a map or a React dependency list. */
export function conversationKey(conversation: ConversationRef): string {
  return conversation.id;
}

export interface SendMessageInput {
  conversation: ConversationRef;
  text: string;
  /** Sent as raw file parts after the text. */
  files?: readonly File[];
  /**
   * The id the caller has already filed this message under.
   *
   * A2A lets the *client* name the message it is sending, and this is why that
   * matters here: the UI puts the reader's words on screen the moment they press
   * send, rather than waiting to be told they exist. Whatever comes back for that
   * message — the gateway echoing it, or a later read of the conversation's
   * history — then carries the same id and replaces what is already there instead
   * of arriving beside it as a second copy.
   *
   * Optional, so a caller with no transcript to keep in step can leave the
   * transport to invent one.
   */
  messageId?: string;
  /**
   * The parked turn this message answers, when it answers one.
   *
   * A turn that called a tool to ask the reader something stops in
   * `input_required` and stays the instance's active task. A message naming it
   * *resumes* that turn rather than opening a second one — which is why answering
   * does not violate the one-turn-per-instance rule the controller enforces, and
   * why the id has to travel: without it the gateway mints a fresh task and the
   * question goes unanswered while the send looks like it worked.
   */
  taskId?: string;
  /**
   * The structured answer to the question that turn asked.
   *
   * Built by `askUserAnswer` in `hitl.ts`, and carried as the message's own
   * metadata. When it is present the message also declares the extension, which the
   * runtime requires before it will read the metadata at all — an answer without
   * that declaration is forwarded as ordinary text and the agent answers nothing.
   */
  hitl?: Record<string, unknown>;
  /** Aborts the turn; the stream ends without an error event. */
  signal?: AbortSignal;
  /**
   * Stops re-sending a message the gateway refused as not accepted, without
   * abandoning an attempt already in flight.
   *
   * Stop pressed before a task is named keeps the stream open, so a task the
   * attempt in flight starts can still be cancelled by name. Re-sending must end
   * there, though: a refused attempt was proven not accepted, and a later one that
   * is accepted would run a turn the reader stopped.
   */
  stopResending?: AbortSignal;
  /** Follows this running task with `SubscribeToTask` instead of sending a message. */
  attachTo?: string;
}

/**
 * A conversation as it stands, which is more than the messages in it.
 *
 * A conversation can be *holding a question*: the agent called a tool that asks the
 * reader something, and its turn parked in `input_required` rather than finishing.
 * That turn is non-terminal, so it keeps the instance's single active-task slot, and
 * the controller refuses any further message until it is answered or given up —
 * `FailedPrecondition`, "the agent is waiting for a reply to its last message".
 *
 * The messages alone cannot say that. The question renders as ordinary agent prose,
 * so a reopened conversation holding one looks finished, and the next thing the
 * reader does is refused for a reason nothing on screen explains. That was reported
 * as an agent that "suddenly stopped working". So the state travels with the
 * transcript.
 */
export interface ConversationHistory {
  messages: ConversationMessage[];
  /**
   * The request the parked turn is holding, when the conversation is holding one.
   *
   * Carries the task id because everything the reader can do about it needs one:
   * answering means sending a message that names this turn, and giving up means
   * cancelling it. What it is *asking* rides along too, when the turn was asked
   * through the HITL extension — see `hitl.ts` for why that is not always.
   */
  awaitingReply?: PendingRequest;
  /** A task still submitted or working, so a page opened mid-reply can re-attach to it. */
  runningTaskId?: string;
}

export interface ConversationClient {
  /**
   * Which transport this is, for display and for support questions.
   *
   * Implementations must treat every `ConversationMessage` they emit as immutable: a
   * consumer stores what it is handed, so mutating a message after yielding it
   * applies the change twice — once through the shared reference and once
   * through the event that reports it.
   */
  readonly protocolVersion: string;
  /** Everything said in this conversation so far, oldest first, and its state. */
  history(
    conversation: ConversationRef,
    options?: { signal?: AbortSignal },
  ): Promise<ConversationHistory>;
  /** Sends a message and streams the agent's turn back as it happens. */
  send(input: SendMessageInput): AsyncIterable<ConversationEvent>;
  /** Asks the agent to stop the named turn. */
  cancel(conversation: ConversationRef, taskId: string): Promise<void>;
}
