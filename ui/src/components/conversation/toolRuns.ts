import type { ConversationDataPart, ConversationMessage, ConversationPart } from "@/api";

const TOOL_KINDS: ReadonlySet<string> = new Set(["tool_call", "tool_result", "tool_not_run", "unknown"]);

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

/** One tool use: its call, and whatever answered it. Either side can be missing. */
export type ToolUse = { call?: ConversationDataPart; result?: ConversationDataPart };

/** Pairs each result with its call by `id`, or by name when the runtime sent no id. */
export function pairToolParts(parts: readonly ConversationDataPart[]): ToolUse[] {
  const uses: ToolUse[] = [];
  for (const part of parts) {
    if (part.dataKind === "tool_call") {
      uses.push({ call: part });
      continue;
    }
    const match =
      part.dataKind === "unknown"
        ? undefined
        : uses.find(
            (use) =>
              use.call &&
              !use.result &&
              (part.data.id !== undefined
                ? use.call.data.id === part.data.id
                : use.call.data.name === part.data.name),
          );
    if (match) match.result = part;
    else uses.push({ result: part });
  }
  return uses;
}
