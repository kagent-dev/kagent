import { Alert } from "antd";
import type { ConversationURLElicitationPart } from "@/api/conversation/types";
import { urlElicitationText } from "@/api/conversation/hitl";

export function URLElicitationRecord({ part }: { part: ConversationURLElicitationPart }) {
  const { action, server, askedBy } = part.interaction;
  return (
    <Alert
      data-testid="conversation-url-elicitation-record"
      type={action === "accept" ? "success" : "info"}
      title={urlElicitationText(action, server)}
      description={askedBy ? `Requested by ${askedBy}` : undefined}
    />
  );
}
