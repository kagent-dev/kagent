import type { ReactNode } from "react";
import { useTheme } from "@emotion/react";
import type { PendingRequest } from "@/api";
import { MESSAGE_MAX_WIDTH, messageHeaderCss } from "./messageLayout";

/**
 * A tool approval prompt laid out like the message that replaces it once answered,
 * so its rows stay put. Other requests render as they are.
 */
export function PendingFrame({ request, children }: { request: PendingRequest; children: ReactNode }) {
  const theme = useTheme();
  if (request.kind !== "tool_approval") return children;
  return (
    <div
      data-testid="conversation-pending-approval"
      css={{ display: "grid", gap: theme.space(2), gridTemplateColumns: "minmax(0, 1fr)", minWidth: 0 }}
    >
      <div css={messageHeaderCss(theme)}>{request.askedBy ?? "Agent"}</div>
      <div css={{ maxWidth: MESSAGE_MAX_WIDTH, width: "100%", minWidth: 0 }}>{children}</div>
    </div>
  );
}
