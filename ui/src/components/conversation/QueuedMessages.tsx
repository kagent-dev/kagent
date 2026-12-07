import { Button } from "antd";
import { useTheme } from "@emotion/react";
import { Paperclip, Trash2 } from "lucide-react";
import { LinkFile } from "@/api/conversation/attachments";

export interface QueuedMessage {
  id: string;
  text: string;
  files: File[];
}

export function QueuedMessages({
  messages,
  onDelete,
}: {
  messages: readonly QueuedMessage[];
  onDelete: (id: string) => void;
}) {
  const theme = useTheme();
  if (!messages.length) return null;

  return (
    <section
      aria-label="Queued messages"
      data-testid="queued-messages"
      css={{ display: "grid", gap: theme.space(2) }}
    >
      <div role="heading" aria-level={2} css={{ fontWeight: 600 }}>
        Queued messages
      </div>
      {messages.map((message) => {
        const attachments = message.files.filter((file) => !(file instanceof LinkFile));
        const attachmentNames = attachments.map((file) => file.name).join(", ");
        const label = message.text || attachmentNames;
        return (
          <div
            key={message.id}
            data-testid="queued-message"
            css={{
              display: "flex",
              alignItems: "start",
              gap: theme.space(2),
              padding: theme.space(2),
              borderRadius: theme.radius.md,
              background: theme.color.bgElevated,
            }}
          >
            <div css={{ flex: 1, minWidth: 0, whiteSpace: "pre-wrap", overflowWrap: "anywhere" }}>
              {message.text ? <div>{message.text}</div> : null}
              {attachments.map((file, index) => (
                <div
                  key={`${file.name}-${index}`}
                  css={{ display: "flex", alignItems: "center", gap: theme.space(1), color: theme.color.textMuted, fontSize: 13 }}
                >
                  <Paperclip size={13} aria-hidden="true" />
                  {file.name}
                </div>
              ))}
            </div>
            <Button
              size="small"
              type="text"
              aria-label={`Delete queued message${label ? `: ${label}` : ""}`}
              icon={<Trash2 size={14} />}
              onClick={() => onDelete(message.id)}
            />
          </div>
        );
      })}
    </section>
  );
}
