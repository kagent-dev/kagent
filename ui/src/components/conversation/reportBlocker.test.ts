import { describe, expect, it } from "vitest";
import type { ConversationMessage, ConversationPart } from "@/api";
import { isReportBlockerPart, reportBlockerArgs, reportBlockerCalls, reportBlockerResult } from "./reportBlocker";

const RESULT = { id: "e1f0c2a4-5b6d-4e7f-8a9b-000000000001", kind: "egress", status: "pending", message: "Tell the user." };
const tool = (dataKind: "tool_call" | "tool_result", name: string): ConversationPart => ({ kind: "data", dataKind, data: { name } });

describe("isReportBlockerPart", () => {
  it.each(["report_blocker", "mcp__kagent_actor__report_blocker", "kagent_actor.report_blocker"])("matches %s", (name) => {
    expect(isReportBlockerPart(tool("tool_result", name), "tool_result")).toBe(true);
  });

  it.each(["mcp__other__report_blocker", "other.report_blocker", "report_blockers"])("ignores %s", (name) => {
    expect(isReportBlockerPart(tool("tool_result", name), "tool_result")).toBe(false);
  });

  it("matches only the asked data kind", () => {
    expect(isReportBlockerPart(tool("tool_call", "report_blocker"), "tool_result")).toBe(false);
  });
});

describe("reportBlockerResult", () => {
  it.each([
    ["MCP text content", { content: [{ type: "text", text: JSON.stringify(RESULT) }], isError: false }],
    ["Claude result blocks", { result: [{ type: "text", text: JSON.stringify(RESULT) }] }],
    ["Codex structured content", { result: { result: { content: [], structuredContent: RESULT }, error: null } }],
    ["a JSON string", { result: JSON.stringify(RESULT) }],
  ])("reads %s", (_, response) => {
    expect(reportBlockerResult(response)).toEqual({ id: RESULT.id, status: "pending", message: "Tell the user." });
  });

  it("drops an empty id", () => {
    expect(reportBlockerResult({ result: { id: "", status: "not_grantable", message: "m" } }))
      .toEqual({ status: "not_grantable", message: "m" });
  });

  it("returns nothing for a tool error or an unknown shape", () => {
    expect(reportBlockerResult({ result: JSON.stringify(RESULT), isError: true })).toBeUndefined();
    expect(reportBlockerResult({ result: "session report limit reached" })).toBeUndefined();
  });
});

describe("reportBlockerCalls", () => {
  it("reads the arguments of each call by id, unwrapping Codex's", () => {
    const message = (id: string, name: string, args: unknown): ConversationMessage => ({
      id, role: "agent", createdAt: "", parts: [{ kind: "data", dataKind: "tool_call", data: { id, name, args } }],
    });
    const calls = reportBlockerCalls([
      message("a", "report_blocker", { target: "https://a.example", reason: "r" }),
      message("b", "kagent_actor.report_blocker", { arguments: { target: "https://b.example" } }),
      message("c", "other_tool", { target: "https://c.example" }),
    ]);
    expect([...calls]).toEqual([
      ["a", { target: "https://a.example", reason: "r" }],
      ["b", { target: "https://b.example", reason: undefined }],
    ]);
  });

  it("ignores arguments that are not text", () => {
    expect(reportBlockerArgs({ target: 3, reason: "" })).toEqual({ target: undefined, reason: undefined });
  });
});
