import type { ConversationMessage } from "@/api";
import { messageText } from "./messageText";

/** The reader's sent prose, newest first; structured messages (HITL answers) and empty ones are left out. */
export function sentHistory(messages: readonly ConversationMessage[]): string[] {
  return messages
    .filter((message) => message.role === "user" && message.parts.every((part) => part.kind === "text" || part.kind === "file"))
    .map((message) => messageText(message).trim())
    .filter(Boolean)
    .reverse();
}

/**
 * One step through `history` (newest first) from `index`, where -1 is the saved buffer.
 * Returns the new index, or undefined when there is nowhere to go.
 */
export function historyStep(history: readonly string[], index: number, direction: "older" | "newer"): number | undefined {
  const next = direction === "older" ? index + 1 : index - 1;
  return next < -1 || next >= history.length ? undefined : next;
}
