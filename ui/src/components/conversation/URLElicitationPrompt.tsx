import { useRef, useState } from "react";
import { Alert, Button, Space } from "antd";
import type { PendingRequest } from "@/api";
import {
  safeElicitationURL,
  type URLElicitationAction,
  type URLElicitationDetails,
} from "@/api/conversation/hitl";

export function URLElicitationLink({ request }: { request: URLElicitationDetails }) {
  const url = safeElicitationURL(request.url);
  return (
    <div>
      <div>Server: {request.server}</div>
      {request.message ? <p>{request.message}</p> : null}
      {url ? (
        <>
          <div>Destination: {new URL(url).origin}</div>
          <a href={url} target="_blank" rel="noopener noreferrer" referrerPolicy="no-referrer">
            Open link
          </a>
        </>
      ) : <div>This request contains an unsupported URL.</div>}
    </div>
  );
}

export function URLElicitationPrompt({
  request,
  isBusy,
  onDecision,
  onDismiss,
  onAnswered,
}: {
  request: Extract<PendingRequest, { kind: "url_elicitation" }>;
  isBusy: boolean;
  onDecision?: (action: URLElicitationAction) => void;
  onDismiss: () => void;
  onAnswered?: () => void;
}) {
  const sent = useRef(false);
  const [isSent, setSent] = useState(false);
  const valid = Boolean(safeElicitationURL(request.url));
  const disabled = isBusy || isSent || !valid || !onDecision;
  function decide(action: URLElicitationAction) {
    if (sent.current || isBusy || !onDecision || !valid) return;
    sent.current = true;
    setSent(true);
    onDecision(action);
    onAnswered?.();
  }
  return (
    <Alert
      type="warning"
      showIcon
      data-testid="conversation-awaiting-reply"
      data-kind="url_elicitation"
      title={`${request.askedBy ?? "The agent"} needs you to complete an external interaction`}
      description={
        <div>
          <URLElicitationLink request={request} />
          <p>Complete the interaction in the other tab, then confirm here to continue.</p>
          <Space wrap>
            <Button type="primary" disabled={disabled} onClick={() => decide("accept")}>
              I&apos;ve completed this
            </Button>
            <Button disabled={disabled} onClick={() => decide("decline")}>
              Decline
            </Button>
            <Button
              disabled={isBusy || isSent}
              onClick={() => valid && onDecision ? decide("cancel") : onDismiss()}
            >
              Cancel
            </Button>
          </Space>
        </div>
      }
    />
  );
}
