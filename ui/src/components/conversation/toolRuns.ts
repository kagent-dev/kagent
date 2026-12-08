import type { ConversationDataPart, ConversationMessage, ConversationPart } from "@/api";

const TOOL_KINDS: ReadonlySet<string> = new Set(["tool_call", "tool_result", "tool_not_run"]);

export function isToolPart(part: ConversationPart): part is ConversationDataPart {
  return part.kind === "data" && TOOL_KINDS.has(part.dataKind);
}

const isToolOnly = (message: ConversationMessage) =>
  message.role === "agent" && message.parts.length > 0 && message.parts.every(isToolPart);

/**
 * Folds back-to-back agent messages holding only tool parts into the first one, so a
 * call and its result share one message. Messages in different turns or checkpoints stay apart.
 */
export function mergeToolMessages(
  messages: readonly ConversationMessage[],
  checkpointByMessage: ReadonlyMap<string, string>,
): ConversationMessage[] {
  const merged: ConversationMessage[] = [];
  for (const message of messages) {
    const previous = merged.at(-1);
    if (
      previous &&
      isToolOnly(previous) &&
      isToolOnly(message) &&
      previous.taskId === message.taskId &&
      checkpointByMessage.get(previous.id) === checkpointByMessage.get(message.id)
    ) {
      merged[merged.length - 1] = { ...previous, parts: [...previous.parts, ...message.parts] };
      continue;
    }
    merged.push(message);
  }
  return merged;
}

/** Why a call has no result: its turn is still going, it was rejected, or the turn ended without one. */
export type MissingResult = "running" | "not run" | "no result";

/** One tool use: its call, and whatever answered it. Either side can be missing. */
export type ToolUse = { call?: ConversationDataPart; result?: ConversationDataPart; missing?: MissingResult };

/** Each call, and each result no call claimed, mapped to its use. A claimed result is drawn with its call. */
export type ToolPairing = ReadonlyMap<ConversationDataPart, ToolUse>;

/**
 * Pairs each result with its call by `id`, or by name when the runtime sent no id.
 * `parts` is one whole turn, so a rejecting approval decision can mark its call "not run".
 * Tool parts `draws` rejects are skipped, so an extension-drawn call claims no result.
 */
export function pairToolParts(
  parts: readonly ConversationPart[],
  isLive: boolean,
  draws: (part: ConversationDataPart) => boolean = () => true,
): Map<ConversationDataPart, ToolUse> {
  const uses: ToolUse[] = [];
  const rejected = new Set<string>();
  for (const part of parts) {
    if (part.kind === "tool_approval") {
      for (const decision of part.approval.decisions) {
        if (decision.approved) continue;
        rejected.add(`id:${decision.id}`);
        const name = part.approval.tools.find((tool) => tool.id === decision.id)?.name;
        if (name) rejected.add(`name:${name}`);
      }
      continue;
    }
    if (!isToolPart(part) || !draws(part)) continue;
    if (part.dataKind === "tool_call") {
      uses.push({ call: part });
      continue;
    }
    const match = uses.find(
      (use) =>
        use.call &&
        !use.result &&
        (part.data.id !== undefined ? use.call.data.id === part.data.id : use.call.data.name === part.data.name),
    );
    if (match) match.result = part;
    else uses.push({ result: part });
  }

  const pairing = new Map<ConversationDataPart, ToolUse>();
  for (const use of uses) {
    if (use.call && !use.result) {
      const { id, name } = use.call.data;
      const isRejected = id !== undefined ? rejected.has(`id:${String(id)}`) : rejected.has(`name:${String(name)}`);
      use.missing = isLive ? "running" : isRejected ? "not run" : "no result";
    }
    pairing.set((use.call ?? use.result)!, use);
  }
  return pairing;
}

/**
 * Pairs tool parts across each whole task, since an approval splits a call and its result into separate messages.
 * A local approval answer has no task yet, so it joins the task before it. Only the last task can be live.
 */
export function pairTaskTools(
  messages: readonly ConversationMessage[],
  isLive: boolean,
  draws?: (part: ConversationDataPart) => boolean,
): ToolPairing {
  const byTask = new Map<string, ConversationPart[]>();
  let key: string | undefined;
  for (const message of messages) {
    if (!(key && !message.taskId && message.parts.some((part) => part.kind === "tool_approval"))) {
      key = message.taskId ?? message.id;
    }
    const parts = byTask.get(key) ?? [];
    parts.push(...message.parts);
    byTask.set(key, parts);
  }
  const pairing = new Map<ConversationDataPart, ToolUse>();
  for (const [task, parts] of byTask) {
    for (const [part, use] of pairToolParts(parts, isLive && task === key, draws)) pairing.set(part, use);
  }
  return pairing;
}
