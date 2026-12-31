import { createContext } from "react";
import type { ConversationMessage, ConversationPart } from "@/api";

/** The controller's actor MCP server (`translator.ActorMCPServerName`) and its tool. */
const ACTOR_SERVER = "kagent_actor";
const TOOL = "report_blocker";

/** kagent/ADK, Claude and Codex name the tool differently. */
const TOOL_NAMES = new Set([TOOL, `mcp__${ACTOR_SERVER}__${TOOL}`, `${ACTOR_SERVER}.${TOOL}`]);

export const isReportBlockerPart = (part: ConversationPart, dataKind: "tool_call" | "tool_result") =>
  part.kind === "data" && part.dataKind === dataKind && TOOL_NAMES.has(part.data.name as string);

/** What `report_blocker` returns. Written by kagent. */
export interface ReportBlockerResult {
  id?: string;
  status: string;
  message: string;
}

/** What the agent sent to `report_blocker`. Agent-written text. */
export interface ReportBlockerArgs {
  target?: string;
  reason?: string;
}

const MAX_DEPTH = 5;

/** Finds the tool's JSON in a tool result: a JSON string, MCP content or structuredContent, or a result or output field. */
export function reportBlockerResult(value: unknown, depth = 0): ReportBlockerResult | undefined {
  if (depth > MAX_DEPTH || value == null) return undefined;
  if (typeof value === "string") {
    try {
      return reportBlockerResult(JSON.parse(value), depth + 1);
    } catch {
      return undefined;
    }
  }
  if (Array.isArray(value)) {
    for (const item of value) {
      const found = reportBlockerResult(item, depth + 1);
      if (found) return found;
    }
    return undefined;
  }
  if (typeof value !== "object") return undefined;
  const record = value as Record<string, unknown>;
  if (record.isError === true) return undefined;
  if (typeof record.status === "string" && typeof record.message === "string") {
    return {
      id: typeof record.id === "string" && record.id ? record.id : undefined,
      status: record.status,
      message: record.message,
    };
  }
  for (const key of ["structuredContent", "result", "output", "content", "text"]) {
    const found = reportBlockerResult(record[key], depth + 1);
    if (found) return found;
  }
  return undefined;
}

/** Codex nests the arguments under `arguments`; the others send them as is. */
export function reportBlockerArgs(args: unknown): ReportBlockerArgs {
  const record = (typeof args === "object" && args !== null ? args : {}) as Record<string, unknown>;
  const inner = (typeof record.arguments === "object" && record.arguments !== null ? record.arguments : record) as Record<string, unknown>;
  const text = (key: string) => (typeof inner[key] === "string" && inner[key] ? (inner[key] as string) : undefined);
  return { target: text("target"), reason: text("reason") };
}

/** The arguments of each `report_blocker` call in a transcript, by call id. */
export function reportBlockerCalls(messages: readonly ConversationMessage[]): ReadonlyMap<string, ReportBlockerArgs> {
  const calls = new Map<string, ReportBlockerArgs>();
  for (const message of messages) {
    for (const part of message.parts) {
      if (part.kind === "data" && isReportBlockerPart(part, "tool_call") && typeof part.data.id === "string") {
        calls.set(part.data.id, reportBlockerArgs(part.data.args));
      }
    }
  }
  return calls;
}

export interface ReportBlockerContextValue {
  calls: ReadonlyMap<string, ReportBlockerArgs>;
  /** Sends a user message into this conversation. Absent while it cannot take one. */
  send?: (text: string) => Promise<void>;
}

export const ReportBlockerContext = createContext<ReportBlockerContextValue>({ calls: new Map() });
