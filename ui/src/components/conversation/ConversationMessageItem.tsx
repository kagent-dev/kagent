import { useMemo, type ComponentType } from "react";
import { Button, Tooltip, Typography } from "antd";
import { Bell } from "lucide-react";
import { useTheme } from "@emotion/react";
import { ExtensionSlot, useExtensionConversationPartRenderers } from "@/appExtensions";
import type { ConversationPartRendererProps, ExtensionConversationPartRenderers } from "@/appExtensions";
import type { ConversationDataPart, ConversationMessage, ConversationPart } from "@/api";
import { DataPartCard, ToolCallCard, ToolCallGroup } from "./ToolCallCard";
import { isToolPart, type ToolApprovals, type ToolPairing } from "./toolRuns";
import { StructuredOutputCard } from "./StructuredOutputCard";
import { MarkdownMessage } from "./MarkdownMessage";
import { ToolApprovalRecord } from "./ToolApprovalRecord";
import { AskUserRecord } from "./AskUserRecord";
import { AttachmentChip } from "./AttachmentChip";
import { isAwaitingContent, messageText } from "./messageText";
import { MESSAGE_MAX_WIDTH, messageHeaderCss } from "./messageLayout";
import { authorTone } from "./authorTone";

const { Text } = Typography;

/**
 * The agent that wrote a reply: its initial in a circle and its name, both in
 * that agent's own colour.
 */
function AuthorLabel({ author }: { author: string }) {
  const theme = useTheme();
  const tone = authorTone(author, theme);
  return (
    <span
      data-testid="conversation-message-author"
      css={{ display: "inline-flex", alignItems: "center", gap: theme.space(1.5), color: tone.text }}
    >
      <span
        aria-hidden
        css={{
          display: "inline-grid",
          placeItems: "center",
          width: 18,
          height: 18,
          borderRadius: "50%",
          background: tone.background,
          border: `1px solid ${tone.border}`,
          fontSize: 10,
          fontWeight: 600,
          textTransform: "uppercase",
        }}
      >
        {author.charAt(0)}
      </span>
      <Text css={{ color: "inherit", fontSize: "inherit", fontWeight: 500 }}>{author}</Text>
    </span>
  );
}

/**
 * One message: prose from the user or the agent, or a tool call and its result.
 *
 * A message can hold several parts, so this renders each part in order rather
 * than picking one shape per message — a turn that calls a tool and then
 * explains itself is one message in the transport's terms.
 *
 * A saved boundary is not drawn here: it falls *between* messages, so the transcript
 * draws `CheckpointDivider` after the turn it was taken at.
 */
export function ConversationMessageItem({
  message,
  conversationId,
  isCheckpointed = false,
  isContinuation = false,
  onManagePush,
  toolPairing,
  approvals,
}: {
  message: ConversationMessage;
  /** The conversation this message belongs to, for the per-message extension point. */
  conversationId?: string;
  /** Whether this message is above the nearest saved boundary, for the browser suite. */
  isCheckpointed?: boolean;
  /** Continues the message above from the same sender and turn, so it has no label of its own. */
  isContinuation?: boolean;
  /** Opens the callback settings for this message's task. */
  onManagePush?: () => void;
  /** Tool calls paired with their results across the whole task. */
  toolPairing?: ToolPairing;
  approvals?: ToolApprovals;
}) {
  const theme = useTheme();
  const isUser = message.role === "user";
  // An answered question or approval takes the full lane, where its prompt stood.
  const isQuestionRecord = message.parts.some((part) => part.kind === "ask_user" || part.kind === "tool_approval");
  const text = messageText(message);
  const partRenderers = useExtensionConversationPartRenderers();
  // Tool parts no extension replaces are drawn as groups, keyed by the index of each run's first part.
  const isCoreToolPart = (part: ConversationPart) => isToolPart(part) && !partRenderers[part.dataKind];
  const toolRuns = useMemo(() => {
    const runs = new Map<number, ConversationDataPart[]>();
    let run: ConversationDataPart[] | undefined;
    for (const [index, part] of message.parts.entries()) {
      if (!isToolPart(part) || partRenderers[part.dataKind]) {
        run = undefined;
        continue;
      }
      if (!run) runs.set(index, (run = []));
      run.push(part);
    }
    return runs;
  }, [message.parts, partRenderers]);

  return (
    <article
      data-testid="conversation-message"
      data-message-id={message.id}
      data-role={message.role}
      data-checkpointed={isCheckpointed || undefined}
      css={{
        display: "grid",
        gap: theme.space(2),
        justifyItems: isUser && !isQuestionRecord ? "end" : "start",
        // Grid tracks default to their content's width; this lets a wide table scroll in its frame instead.
        minWidth: 0,
        gridTemplateColumns: "minmax(0, 1fr)",
      }}
    >
      {/* A continuation keeps the header for extension actions; with none, it takes no space. */}
      <div css={[messageHeaderCss(theme), { "&:empty": { display: "none" } }]}>
        {isContinuation ? null : !isUser && message.author ? (
          <AuthorLabel author={message.author} />
        ) : (
          <Text css={{ color: "inherit", fontSize: "inherit" }}>{isUser ? "You" : "Agent"}</Text>
        )}
        {/* TODO: show the message's sent time here once the backend sends one per message (#3746; UI work in 432c174). */}
        {onManagePush ? (
          <Tooltip title="Task notifications">
            <Button
              type="text"
              size="small"
              icon={<Bell size={14} aria-hidden />}
              aria-label="Task notifications"
              data-testid={`task-push-open-${message.taskId}`}
              onClick={onManagePush}
            />
          </Tooltip>
        ) : null}
        {/* Per-message point: a contribution gets this message's identity and content,
            so it can act on the message it is attached to — plus the turn and
            conversation it belongs to, which is what a backend keyed by turns needs. */}
        <ExtensionSlot
          id="app_agents_agentConversation_agentConversationMessage_additionalActionsButton"
          context={{
            messageId: message.id,
            role: message.role,
            text,
            taskId: message.taskId,
            createdAt: message.createdAt,
            conversationId,
          }}
        />
      </div>

      <div
        data-testid="conversation-message-content"
        css={{
          maxWidth: MESSAGE_MAX_WIDTH,
          // A reply holding a table or code block grows to 1120px; past that, wide tables scroll in their frame.
          "&:has([data-md-table-frame], [data-md-code])": { maxWidth: "min(1120px, 100%)" },
          display: "grid",
          gap: theme.space(2),
          width: isUser && !isQuestionRecord ? "auto" : "100%",
          minWidth: 0,
        }}
      >
        {message.parts.map((part, index) => {
          // Empty text is a reply still streaming in, so nothing renders it yet.
          if (part.kind === "text" && !part.text) return null;
          const key = part.kind === "data" ? part.dataKind : part.kind;
          if (toolRuns.has(index)) return <ToolCallGroup key={index} parts={toolRuns.get(index)!} pairing={toolPairing} approvals={approvals} />;
          if (isCoreToolPart(part)) return null;
          // The key picks a renderer typed for this part; TS cannot correlate the two.
          const Renderer = (partRenderers[key] ?? CORE_PART_RENDERERS[key]) as ComponentType<
            ConversationPartRendererProps
          >;
          return (
            <Renderer
              key={index}
              part={part}
              role={message.role}
              messageId={message.id}
              taskId={message.taskId}
              conversationId={conversationId}
            />
          );
        })}

        {/* A reply that has been announced but has no text yet: without this the
            message would be an invisible gap between the tool result and the
            answer, and the stream would look stalled. */}
        {isAwaitingContent(message) ? (
          <div
            data-testid="conversation-message-pending"
            css={{ color: theme.color.textMuted, fontSize: 13 }}
          >
            …
          </div>
        ) : null}
      </div>
    </article>
  );
}

/** The user's words verbatim in a bubble; the agent's reply as markdown, straight on the page. */
function TextPart({ part, role }: ConversationPartRendererProps<"text">) {
  const theme = useTheme();
  const isUser = role === "user";
  return (
    <div
      data-testid="conversation-message-text"
      css={{
        minWidth: 0,
        padding: isUser ? `${theme.space(2)} ${theme.space(3)}` : 0,
        borderRadius: isUser ? theme.radius.md : undefined,
        background: isUser ? theme.color.primary : undefined,
        // A primary surface takes the primary foreground; the page's text was unreadable on it.
        color: isUser ? theme.color.textOnPrimary : theme.color.text,
        // Only the user's words need pre-wrap; the agent's markdown brings its own breaks.
        whiteSpace: isUser ? "pre-wrap" : undefined,
        wordBreak: "break-word",
      }}
    >
      {isUser ? part.text : <MarkdownMessage>{part.text}</MarkdownMessage>}
    </div>
  );
}

/** A sent or received file, as a download chip on the message's side. */
function FilePart({ part, role }: ConversationPartRendererProps<"file">) {
  return (
    <div css={{ justifySelf: role === "user" ? "end" : "start", maxWidth: "100%" }}>
      <AttachmentChip file={part} />
    </div>
  );
}

/** What renders each part when no extension replaces it. */
const CORE_PART_RENDERERS: Required<ExtensionConversationPartRenderers> = {
  text: TextPart,
  file: FilePart,
  tool_call: ToolCallCard,
  tool_result: ToolCallCard,
  tool_not_run: ToolCallCard,
  unknown: DataPartCard,
  structured_output: StructuredOutputCard,
  tool_approval: ToolApprovalRecord,
  ask_user: AskUserRecord,
};
