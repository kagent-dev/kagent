import { describe, expect, it } from "vitest";
import type { ConversationDataPart, ConversationMessage } from "@/api";
import { mergeToolMessages, pairToolParts } from "./toolRuns";

const tool = (id: string, dataKind: "tool_call" | "tool_result", taskId = "t1"): ConversationMessage => ({
  id,
  role: "agent",
  taskId,
  createdAt: "2026-09-03T00:00:00Z",
  parts: [{ kind: "data", dataKind, data: { id: "call-1", name: "lookup" } }],
});
const text = (id: string): ConversationMessage => ({
  id,
  role: "agent",
  taskId: "t1",
  createdAt: "2026-09-03T00:00:00Z",
  parts: [{ kind: "text", text: "done" }],
});

describe("mergeToolMessages", () => {
  it("folds back-to-back tool messages of one turn and checkpoint into the first", () => {
    const merged = mergeToolMessages(
      [tool("a", "tool_call"), tool("b", "tool_result"), text("c"), tool("d", "tool_call"), tool("e", "tool_call", "t2")],
      new Map(),
    );
    expect(merged.map((message) => [message.id, message.parts.length])).toEqual([
      ["a", 2],
      ["c", 1],
      ["d", 1],
      ["e", 1],
    ]);
    expect(mergeToolMessages([tool("a", "tool_call"), tool("b", "tool_result")], new Map([["a", "cp"]]))).toHaveLength(2);
  });
});

describe("pairToolParts", () => {
  it("pairs a result with its call by id, and leaves an unmatched result on its own", () => {
    const [call, result] = [tool("a", "tool_call"), tool("b", "tool_result")].map((m) => m.parts[0]) as ConversationDataPart[];
    const orphan: ConversationDataPart = { kind: "data", dataKind: "tool_result", data: { id: "other", name: "x" } };
    expect(pairToolParts([call, orphan, result])).toEqual([{ call, result }, { result: orphan }]);
  });
});
