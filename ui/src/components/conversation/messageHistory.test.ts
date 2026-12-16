import { describe, expect, it } from "vitest";
import type { ConversationMessage } from "@/api";
import { historyStep, sentHistory } from "./messageHistory";

const message = (id: string, role: "user" | "agent", parts: ConversationMessage["parts"]): ConversationMessage =>
  ({ id, role, parts, createdAt: "2026-01-01T00:00:00Z" }) as ConversationMessage;

describe("sentHistory", () => {
  it("lists the reader's prose newest first, without replies, empty or structured messages", () => {
    const history = sentHistory([
      message("1", "user", [{ kind: "text", text: "first" }]),
      message("2", "agent", [{ kind: "text", text: "a reply" }]),
      message("3", "user", [{ kind: "file", name: "a.txt", mediaType: "text/plain", size: 1 }]),
      message("4", "user", [{ kind: "ask_user", answers: [] } as unknown as ConversationMessage["parts"][number]]),
      message("5", "user", [{ kind: "text", text: " second\nline " }]),
    ]);
    expect(history).toEqual(["second\nline", "first"]);
  });
});

describe("historyStep", () => {
  const history = ["newest", "older", "oldest"];

  it("steps older from the buffer and stops at the oldest", () => {
    expect(historyStep(history, -1, "older")).toBe(0);
    expect(historyStep(history, 1, "older")).toBe(2);
    expect(historyStep(history, 2, "older")).toBeUndefined();
    expect(historyStep([], -1, "older")).toBeUndefined();
  });

  it("steps newer back to the buffer and no further", () => {
    expect(historyStep(history, 2, "newer")).toBe(1);
    expect(historyStep(history, 0, "newer")).toBe(-1);
    expect(historyStep(history, -1, "newer")).toBeUndefined();
  });
});
