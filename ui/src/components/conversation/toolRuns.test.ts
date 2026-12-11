import { describe, expect, it } from "vitest";
import type { ConversationDataPart, ConversationMessage, ConversationPart } from "@/api";
import { isToolPart, mergeToolMessages, pairTaskTools, pairToolParts } from "./toolRuns";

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
    expect([...pairToolParts([call, orphan, result], false).values()]).toEqual([{ call, result }, { result: orphan }]);
  });

  it("does not treat a plain JSON data part as a tool", () => {
    expect(isToolPart({ kind: "data", dataKind: "unknown", data: { answer: 42 } })).toBe(false);
  });
});

describe("pairTaskTools", () => {
  const call = (id: string, name: string): ConversationDataPart => ({
    kind: "data",
    dataKind: "tool_call",
    data: { id, name, args: {} },
  });
  const agent = (id: string, parts: ConversationPart[], taskId = "t1"): ConversationMessage => ({
    id,
    role: "agent",
    taskId,
    createdAt: "2026-09-03T00:00:00Z",
    parts,
  });
  const restart = call("call-restart", "restart");
  const scale = call("call-scale", "scale");
  // As the controller sends it: decisions answer the approval id, and callId names the call.
  const approval: ConversationMessage = {
    id: "approval",
    role: "user",
    taskId: "t1",
    createdAt: "2026-09-03T00:00:00Z",
    parts: [
      {
        kind: "tool_approval",
        approval: {
          tools: [
            { id: "adk-restart", callId: "call-restart", name: "restart", args: {} },
            { id: "adk-scale", callId: "call-scale", name: "scale", args: {} },
          ],
          decisions: [
            { id: "adk-restart", approved: true },
            { id: "adk-scale", approved: false },
          ],
        },
      },
    ],
  };
  const result: ConversationDataPart = {
    kind: "data",
    dataKind: "tool_result",
    data: { id: "call-restart", name: "restart", response: { output: "restarted" } },
  };
  const messages = [agent("calls", [restart, scale]), approval, agent("result", [result])];

  it("gives a call the result that arrives after an approval, and draws that result nowhere else", () => {
    const pairing = pairTaskTools(messages, false);
    expect(pairing.get(restart)).toEqual({ call: restart, result });
    expect(pairing.has(result)).toBe(false);
  });

  it("marks a call without a result running only while its task is live", () => {
    expect(pairTaskTools(messages, true).get(scale)?.missing).toBe("running");
    expect(pairTaskTools(messages, false).get(scale)?.missing).toBe("not run");
    expect(pairTaskTools([agent("calls", [restart])], false).get(restart)?.missing).toBe("no result");
    expect(pairTaskTools([agent("calls", [restart]), agent("next", [], "t2")], true).get(restart)?.missing).toBe("no result");
  });

  it("keeps a call running while its task's approval answer is the newest message", () => {
    const local = [agent("calls", [restart, scale]), approval];
    expect(pairTaskTools(local, true).get(restart)?.missing).toBe("running");
    expect(pairTaskTools(local, false).get(scale)?.missing).toBe("not run");
  });

  it("leaves a result unclaimed when an extension draws its call", () => {
    const pairing = pairTaskTools(messages, false, (part) => part.dataKind !== "tool_call");
    expect(pairing.get(result)).toEqual({ result });
    expect(pairing.has(restart)).toBe(false);
  });

  it("does not pair a result an extension draws", () => {
    const pairing = pairTaskTools(messages, false, (part) => part.dataKind !== "tool_result");
    expect(pairing.get(restart)).toEqual({ call: restart, missing: "no result" });
    expect(pairing.has(result)).toBe(false);
  });
});
