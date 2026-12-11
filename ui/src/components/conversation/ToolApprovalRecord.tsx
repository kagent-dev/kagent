import type { ConversationToolApprovalPart } from "@/api";
import { ToolApprovalCard } from "./ToolApprovalCard";

/** The durable transcript form of a completed human approval exchange. */
export function ToolApprovalRecord({ part }: { part: ConversationToolApprovalPart }) {
  const { tools, decisions, askedBy } = part.approval;
  const byId = new Map(tools.map((tool) => [tool.id, tool]));
  const rows = decisions.map((decision) => ({
    tool: byId.get(decision.id) ?? { id: decision.id, name: "Tool", args: {} },
    decision,
  }));
  return (
    <ToolApprovalCard rows={rows} askedBy={askedBy} testId="conversation-tool-approval-record" />
  );
}
