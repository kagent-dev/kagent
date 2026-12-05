import { createContext, useContext, useMemo } from "react";
import type { ExtensionConversationPartRenderers } from "@/appExtensions";
import { isReportBlockerPart } from "./reportBlocker";
import { agentToolServerKeys, toolsByName, useAgent, useAgentTemplate, useTools, type ConversationDataPart, type ConversationMessage, type ConversationPart, type HitlTool, type ToolApprovalDecision, type ToolsResponse } from "@/api";

const TOOL_KINDS: ReadonlySet<string> = new Set(["tool_call", "tool_result", "tool_not_run"]);

export function isToolPart(part: ConversationPart): part is ConversationDataPart {
  return part.kind === "data" && TOOL_KINDS.has(part.dataKind);
}

/** A tool part the core draws in a tool run: no extension replaces it, and it is not report_blocker's, which draws its own card. */
export const isCoreToolPart = (part: ConversationPart, renderers: ExtensionConversationPartRenderers): part is ConversationDataPart =>
  isToolPart(part) &&
  !renderers[part.dataKind] &&
  !isReportBlockerPart(part, "tool_call") &&
  !isReportBlockerPart(part, "tool_result");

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
        // A decision answers the approval id; the call it rejects is the tool's callId.
        const tool = part.approval.tools.find((candidate) => candidate.id === decision.id);
        rejected.add(`id:${tool?.callId ?? decision.id}`);
        if (tool?.name) rejected.add(`name:${tool.name}`);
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
 * Only the last task can be live.
 */
export function pairTaskTools(
  messages: readonly ConversationMessage[],
  isLive: boolean,
  draws?: (part: ConversationDataPart) => boolean,
): ToolPairing {
  const byTask = new Map<string, ConversationPart[]>();
  let key: string | undefined;
  for (const message of messages) {
    key = message.taskId ?? message.id;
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

export type ToolApproval = { tool: HitlTool; decision: ToolApprovalDecision };
/** Each approved or denied tool call's decision, keyed by call id, so its tool row can show it. */
export type ToolApprovals = ReadonlyMap<string, ToolApproval>;

/**
 * Moves approval records onto the tool calls they decided. A record whose calls all show
 * in a tool group is dropped; one with a call drawn nowhere stays as its own card.
 */
export function foldApprovals(
  messages: ConversationMessage[],
  draws: (part: ConversationDataPart) => boolean = () => true,
): { messages: ConversationMessage[]; approvals: ToolApprovals } {
  // Only calls this view draws: an extension drawing its own never gets the outcome.
  const drawnCalls = new Set<string>();
  for (const message of messages)
    for (const part of message.parts)
      if (part.kind === "data" && part.dataKind === "tool_call" && draws(part)) drawnCalls.add(String(part.data.id));
  const approvals = new Map<string, ToolApproval>();
  const folded = messages.flatMap((message) => {
    const parts = message.parts.filter((part) => {
      if (part.kind !== "tool_approval") return true;
      const { tools, decisions } = part.approval;
      const byId = new Map(tools.map((tool) => [tool.id, tool]));
      const calls = decisions.map((decision) => {
        const tool = byId.get(decision.id);
        return { tool, decision, callId: tool?.callId ?? decision.id };
      });
      if (!calls.every(({ tool, callId }) => tool && drawnCalls.has(callId))) return true;
      for (const { tool, decision, callId } of calls) approvals.set(callId, { tool: tool!, decision });
      return false;
    });
    if (parts.length === message.parts.length) return [message];
    return parts.length ? [{ ...message, parts }] : [];
  });
  return { messages: folded, approvals };
}

const DiscoveredToolsContext = createContext<ReadonlyMap<string, ToolsResponse>>(new Map());

/** Set once by the conversation page; every tool card reads the same lookup. */
export const DiscoveredToolsProvider = DiscoveredToolsContext.Provider;

/** Each tool's server and description, by name; empty outside a conversation that provides it. */
export function useDiscoveredTools(): ReadonlyMap<string, ToolsResponse> {
  return useContext(DiscoveredToolsContext);
}

/**
 * The lookup for one agent (`namespace/name`): tools from the MCP servers its spec binds.
 * A lone match is assumed to be the tool that ran, even for a built-in tool of the same name.
 */
export function useAgentDiscoveredTools(agentRef: string | undefined): Map<string, ToolsResponse> {
  const [namespace, name] = agentRef?.split("/", 2) ?? [];
  const definition = useAgent(namespace, name);
  const templateName = definition.data?.resource.spec.template.ref?.name;
  const template = useAgentTemplate(namespace, templateName);
  const bindings = (definition.data?.resource.spec.template.inline ?? template.data?.resource.spec)?.tools;
  const { data: tools } = useTools();
  return useMemo(
    () => (bindings && tools && namespace ? toolsByName(tools, agentToolServerKeys(bindings, namespace)) : new Map()),
    [bindings, tools, namespace],
  );
}

/** The deny reason input's id, shared by its label and `reasonField`. */
export const denyReasonId = (toolId: string) => `deny-reason-${toolId}`;
