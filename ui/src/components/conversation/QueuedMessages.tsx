import { useState } from "react";
import { Button, Input } from "antd";
import { useTheme } from "@emotion/react";

export interface QueuedMessage {
  id: string;
  text: string;
  revision?: number;
}

export function QueuedMessages({
  messages,
  onEdit,
  onDelete,
  onContinue,
}: {
  messages: readonly QueuedMessage[];
  onEdit: (id: string, text: string) => void;
  onDelete: (id: string) => void;
  onContinue?: () => void;
}) {
  const theme = useTheme();
  const [editingId, setEditingId] = useState<string>();
  const [draft, setDraft] = useState("");
  if (!messages.length) return null;

  return (
    <section aria-label="Queued messages" data-testid="queued-messages" css={{ display: "grid", gap: theme.space(2) }}>
      {messages.map((message, index) => editingId === message.id ? (
        <div key={message.id} css={{ display: "grid", gap: theme.space(1) }}>
          <Input.TextArea
            aria-label={`Edit queued message ${index + 1}`}
            autoSize={{ minRows: 1, maxRows: 4 }}
            value={draft}
            onChange={(event) => setDraft(event.target.value)}
          />
          <div css={{ display: "flex", gap: theme.space(1) }}>
            <Button size="small" disabled={!draft.trim()} onClick={() => {
              onEdit(message.id, draft);
              setEditingId(undefined);
            }}>Save</Button>
            <Button size="small" onClick={() => setEditingId(undefined)}>Cancel</Button>
          </div>
        </div>
      ) : (
        <div key={message.id} css={{ display: "flex", alignItems: "start", gap: theme.space(2), padding: theme.space(2), borderRadius: theme.radius.md, background: theme.color.bgElevated }}>
          <div css={{ flex: 1, minWidth: 0, whiteSpace: "pre-wrap", overflowWrap: "anywhere" }}>
            <div css={{ color: theme.color.textMuted, fontSize: 12, marginBottom: theme.space(1) }}>Queued message {index + 1}</div>
            {message.text}
          </div>
          <Button size="small" aria-label={`Edit queued message ${index + 1}`} onClick={() => {
            setDraft(message.text);
            setEditingId(message.id);
          }}>Edit</Button>
          <Button size="small" aria-label={`Delete queued message ${index + 1}`} onClick={() => onDelete(message.id)}>Delete</Button>
        </div>
      ))}
      {onContinue ? <Button size="small" onClick={onContinue}>Continue queued messages</Button> : null}
    </section>
  );
}
