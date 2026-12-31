/**
 * A running agent, as the v1alpha3 runtime reports it.
 *
 * An `AgentInstance` is not a custom resource — it is a row in the controller's
 * own database, served by `SessionService` in
 * `proto/kagent/api/v1/sessions.proto` and implemented in
 * `go/core/internal/service/session`. So unlike agents, models and prompt libraries,
 * nothing here arrives inside a `StructuredObject`: the proto message *is* the
 * record, and these types mirror it field for field.
 *
 * ## Two enums, spelled as words
 *
 * `state` and `operation` are proto enums, which the generated code represents as
 * numbers. Numbers are the wrong thing to carry into a page: they sort and compare
 * as integers, they mean nothing in a test failure, and a `Record<number, ...>`
 * lookup on a value this build has never heard of yields `undefined` silently.
 * They are converted once, at the client boundary, into the string unions below —
 * and a value outside them becomes `"unknown"` rather than vanishing, so a UI
 * built against an older proto than the cluster says so instead of rendering a
 * blank cell.
 *
 * ## What "unspecified" means, and what it does not
 *
 * The wire distinguishes an omitted operation (`UNSPECIFIED = 0`) from an
 * explicit idle operation (`NONE`). This view model maps both to `"unspecified"`.
 * State `UNSPECIFIED` means the controller did not report a lifecycle state.
 */

/**
 * Where an instance is in its life.
 *
 * The six named values are `RuntimeState` in the proto, in its order.
 * `"unknown"` is this client's, for an enum member added after this build.
 */
export type AgentInstanceState =
  | "unspecified"
  | "creating"
  | "ready"
  | "suspended"
  | "failed"
  | "deleting"
  | "deleted"
  | "unknown";

/**
 * The lifecycle operation currently claimed on an instance, if any.
 *
 * The controller claims one before it acts and clears it when it finishes
 * (`claim`/`finish` in `go/core/internal/service/agentinstance/workflow.go`), so a non-`
 * unspecified` value means something is in flight *right now* — and that a second
 * operation asked for meanwhile will be refused with `Aborted`.
 */
export type AgentInstanceOperation =
  | "unspecified"
  | "create"
  | "suspend"
  | "resume"
  | "delete"
  | "revert"
  | "upgrade"
  | "unknown";

/**
 * Why an instance failed, as the controller recorded it.
 *
 * Both halves are optional because both are proto3 strings: the message can be
 * present with nothing in it, which is a different thing from being absent and is
 * worth telling a reader about rather than papering over.
 */
export interface AgentInstanceFailure {
  /** A short machine-ish cause, e.g. the actor status that blocked the operation. */
  reason?: string;
  /** The full explanation, where there is one. */
  message?: string;
}

/** A summary of a conversation, written by the control plane. */
export interface ConversationRecap {
  text: string;
  /** RFC3339, or empty when the record carried no timestamp. */
  generatedAt: string;
}

/**
 * One conversation with an agent. Mirrors the `AgentInstance` proto message.
 *
 * An instance owns one A2A context and an isolated history, so it holds exactly one
 * thread of turns and a second conversation with the same agent is a second
 * instance. The durable, runnable agent is the `Agent` it was started from.
 */
export interface AgentInstance {
  /** A UUID. The controller rejects anything else — `validateIdentity` parses it. */
  id: string;
  /** A2A context within this instance authority; retained by forks. */
  contextId?: string;
  /**
   * The reader's own title for this conversation. Empty means unnamed.
   *
   * Empty is ordinary rather than a gap: the column was added after the table
   * existed, so every conversation created before it reads back empty, and
   * `CreateAgentInstance` still accepts a create with no name. Never render it raw
   * — `conversationTitle` in `components/agent-instances/instanceLabels` is what
   * turns it, or its absence, into something to put on screen.
   */
  name: string;
  /** Who created it. Empty on a cluster with no authentication in front. */
  creator: string;
  /** `namespace/name` of the Agent it was created from, when recorded. */
  agent?: string;
  /** The runtime revision this instance was prepared against. */
  preparedRevision?: string;
  /** Where its A2A endpoint is served, for a caller that wants to reach it. */
  a2aAuthority?: string;
  state: AgentInstanceState;
  operation: AgentInstanceOperation;
  /** Set only when the controller recorded a failure. */
  failure?: AgentInstanceFailure;
  /** The stored recap, which may be older than the latest message. */
  recap?: ConversationRecap;
  /** A recap is being written. Set only on a read that asked for one. */
  recapPending?: boolean;
  /** RFC3339, or empty when the record carried no timestamp. */
  createdAt: string;
  /** RFC3339, or empty when the record carried no timestamp. */
  updatedAt: string;
  /**
   * What the share link this record was read through grants. Absent on an
   * ordinary read, so its presence also says "this is somebody else's".
   */
  share?: AgentInstanceShareGrant;
}

/**
 * The longest name the controller will store, counted the way it counts.
 *
 * Runes, not bytes — `utf8.RuneCountInString` in `validateName` — so a title in a
 * non-Latin script gets the same number of characters as an English one rather
 * than a third as many.
 */
export const MAX_CONVERSATION_NAME_LENGTH = 200;

/**
 * Every code point Go's `unicode.IsControl` matches: Unicode category Cc.
 *
 * Written as escapes rather than as literal characters, because a source file
 * carrying a NUL is a binary file to every tool that touches it.
 */
// eslint-disable-next-line no-control-regex
const CONTROL_CHARACTERS = /[\u0000-\u001f\u007f-\u009f]/;

/**
 * Why the controller would refuse this name, or `undefined` if it would not.
 *
 * The controller's own rules (`validateName`, `go/core/internal/service/agentinstance/service.go`),
 * copied rather than approximated, so a rename box can say no before the round trip
 * instead of turning an `InvalidArgument` into a red banner.
 *
 * Note what is deliberately *not* done here. Surrounding whitespace is refused
 * rather than trimmed, because the controller refuses it too and because quietly
 * rewriting what somebody typed reads on screen as a rename that did not take. And
 * an empty name is valid: it means unnamed, and it is how a title is cleared.
 */
export function conversationNameProblem(name: string): string | undefined {
  if (name === "") return undefined;
  if (name.trim() !== name) {
    return "A name cannot start or end with a space.";
  }
  // Spread rather than `.length`: a string's length counts UTF-16 units, so an
  // emoji would count double against the controller's rune limit and be refused
  // here at a length the controller accepts.
  if ([...name].length > MAX_CONVERSATION_NAME_LENGTH) {
    return `A name can be at most ${MAX_CONVERSATION_NAME_LENGTH} characters.`;
  }
  if (CONTROL_CHARACTERS.test(name)) {
    return "A name cannot contain control characters.";
  }
  return undefined;
}

/**
 * The share of one instance: a link to the conversation as it was when shared.
 *
 * An instance has at most one. Whoever holds the link reads the conversation up
 * to `sharedAt` and nothing added since, until the owner updates the share.
 */
export interface AgentInstanceShare {
  id: string;
  agentInstanceId: string;
  /** The link's secret. The controller keeps it, so the link can be copied again. */
  token: string;
  /** Whether the link's holder may continue the conversation in a fork of their own. */
  allowFork: boolean;
  /** The conversation has turns the link does not show. */
  outOfDate: boolean;
  /** RFC3339, or empty when the record carried no timestamp. */
  sharedAt: string;
  /** RFC3339, or empty when the record carried no timestamp. */
  createdAt: string;
}

/** What a share link lets its reader do beyond reading. */
interface AgentInstanceShareGrant {
  /** The reader may continue the conversation in a fork of their own. */
  allowFork: boolean;
}
