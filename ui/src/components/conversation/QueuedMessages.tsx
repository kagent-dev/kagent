import { useLayoutEffect, useRef, useState } from "react";
import { useTheme } from "@emotion/react";
import { Paperclip, X } from "lucide-react";
import { LinkFile } from "@/api/conversation/attachments";

export interface QueuedMessage {
  id: string;
  text: string;
  files: File[];
}

// region Helpers

const tint = (color: string) => `linear-gradient(${color}, ${color})`;
// Caps the row's label and tooltip; restoring still returns the full text.
const clip = (text: string) => (text.length > 200 ? `${text.slice(0, 199)}…` : text);

// Text inset inside a row, border included.
const ROW_TEXT_INSET = 12;
const GAP = 6;
// The rows' focus ring: 2px outline, 1px offset.
const RING = 3;
const QUEUE_MAX_HEIGHT = "40dvh";
const LINE_HEIGHT = 16;
const TEXT_PADDING = 9;

// jsdom has no `animate`, so tests always see the queue settle at once.
const canAnimate = () =>
  typeof Element.prototype.animate === "function" && !window.matchMedia?.("(prefers-reduced-motion: reduce)").matches;

// region Component

/**
 * The queue, floated just above the composer as one opaque block over the transcript's foot.
 * Place it in a positioned parent.
 */
export function QueuedMessages({
  messages,
  onDelete,
  onRestore,
  onEmptied,
  onHeight,
}: {
  messages: readonly QueuedMessage[];
  onDelete: (id: string) => void;
  onRestore: (id: string) => void;
  /** Takes focus after the last queued message is deleted. */
  onEmptied?: () => void;
  /** The room it takes above its parent (0 when empty), so content can clear it. */
  onHeight?: (height: number) => void;
}) {
  const theme = useTheme();
  const sectionRef = useRef<HTMLElement>(null);
  const heightRef = useRef(0);
  const hasMessages = messages.length > 0;
  // Kept mounted, empty, while the block eases shut after its last message leaves.
  const [closing, setClosing] = useState(false);
  const [prevCount, setPrevCount] = useState(messages.length);
  if (prevCount !== messages.length) {
    setPrevCount(messages.length);
    setClosing(!hasMessages && prevCount > 0 && canAnimate());
  }
  const shown = hasMessages || closing;

  // A newly appended message is scrolled into view; one put back at the front is not.
  const listRef = useRef<HTMLDivElement>(null);
  const lastId = messages.at(-1)?.id;
  const shownRef = useRef({ count: messages.length, lastId });
  useLayoutEffect(() => {
    const list = listRef.current;
    const appended = messages.length > shownRef.current.count && lastId !== shownRef.current.lastId;
    if (list && appended) list.scrollTop = list.scrollHeight;
    shownRef.current = { count: messages.length, lastId };
  }, [messages.length, lastId]);

  // Eases the block down to its new height when a message leaves; runs before the height report below.
  useLayoutEffect(() => {
    const section = sectionRef.current;
    const from = heightRef.current;
    const to = hasMessages && section ? section.offsetHeight : 0;
    if (!section || from <= to || !canAnimate()) return;
    const animation = section.animate(
      [
        { height: `${from}px`, overflow: "hidden" },
        { height: `${to}px`, overflow: "hidden" },
      ],
      { duration: 50, easing: "ease-out", fill: hasMessages ? "none" : "forwards" },
    );
    if (!hasMessages) animation.onfinish = () => setClosing(false);
    return () => animation.cancel();
  }, [messages, hasMessages]);

  useLayoutEffect(() => {
    const section = sectionRef.current;
    const report = (height: number) => {
      heightRef.current = height;
      onHeight?.(height);
    };
    if (!section) {
      report(0);
      return;
    }
    const observer = new ResizeObserver(() => report(section.offsetHeight));
    observer.observe(section);
    report(section.offsetHeight);
    return () => observer.disconnect();
  }, [shown, onHeight]);
  if (!shown) return null;

  // Keeps keyboard focus in the list: the next row, else the previous, else `onEmptied`.
  const deleteAt = (id: string, index: number) => {
    onDelete(id);
    requestAnimationFrame(() => {
      const rows = sectionRef.current?.querySelectorAll<HTMLElement>('[data-testid="queued-message-restore"]');
      const next = rows?.[Math.min(index, rows.length - 1)];
      if (next) next.focus();
      else onEmptied?.();
    });
  };

  return (
    <section
      ref={sectionRef}
      aria-label="Queued messages"
      data-testid="queued-messages"
      inert={closing}
      css={{
        position: "absolute",
        insetInline: 0,
        bottom: "100%",
        display: "flex",
        flexDirection: "column",
        // While the height eases down, the spare room opens above the label, not under the rows.
        justifyContent: "flex-end",
        gap: GAP,
        // A long queue scrolls inside, so the block never covers the conversation.
        maxBlockSize: QUEUE_MAX_HEIGHT,
        // One opaque block from just above the label down to the composer, gaps included.
        paddingBlock: GAP,
        // Softer than the rows' edge: about 1.4:1 on the page in light, 1.5:1 in dark.
        borderBlockStart: `1px solid color-mix(in srgb, ${theme.color.border} 70%, ${theme.color.bg})`,
        background: theme.color.bg,
      }}
    >
      <div
        role="heading"
        aria-level={2}
        // Flush left, in line with the transcript's "You" and "Agent" labels; 8px from the divider and from the first row.
        css={{ paddingBlockStart: 2, paddingBlockEnd: 1, fontSize: 12, fontWeight: 500, color: theme.color.textMuted }}
      >
        Queued
      </div>
      {/* Padded by the focus ring's reach and pulled back, so scrolling does not clip it. */}
      <div
        ref={listRef}
        data-testid="queued-messages-list"
        css={{ display: "grid", gap: GAP, minBlockSize: 0, overflowY: "auto", padding: RING, margin: -RING }}
      >
      {messages.map((message, index) => {
        const attachments = message.files.filter((file) => !(file instanceof LinkFile));
        const attachmentNames = attachments.map((file) => file.name).join(", ");
        const label = clip(message.text || attachmentNames);
        const later = messages.length - 1 - index;
        const restoreLabel = `${later ? `Edit this and ${later} later queued message${later > 1 ? "s" : ""}` : "Edit queued message"}${label ? `: ${label}` : ""}`;
        return (
          // Two sibling buttons: the restore button's ::after covers the whole box, and Delete sits above it.
          <div
            key={message.id}
            data-testid="queued-message"
            css={{
              position: "relative",
              display: "flex",
              alignItems: "start",
              gap: theme.space(2),
              paddingInlineStart: ROW_TEXT_INSET - 1,
              // A light edge; the opaque surface is what sets the row off the page.
              border: `1px solid ${theme.color.border}`,
              borderRadius: theme.radius.md,
              backgroundColor: theme.color.bgElevated,
              color: theme.color.textMuted,
              fontSize: 13,
              // Hover is one layer of the row tint, pressed is two; full-strength text keeps 4.5:1 on both.
              "&:has(> [data-restore]:hover)": { backgroundImage: tint(theme.color.rowHoverBg), color: theme.color.text },
              "&:has(> [data-restore]:active)": { backgroundImage: `${tint(theme.color.rowHoverBg)}, ${tint(theme.color.rowHoverBg)}`, color: theme.color.text },
              "&:has(> [data-restore]:focus-visible)": { outline: `2px solid ${theme.color.primaryText}`, outlineOffset: 1 },
            }}
          >
            <button
              type="button"
              data-restore
              data-testid="queued-message-restore"
              aria-label={restoreLabel}
              title={restoreLabel}
              onClick={() => onRestore(message.id)}
              css={{
                flex: 1,
                minWidth: 0,
                alignSelf: "stretch",
                // Whole-pixel lines and equal padding keep the text exactly centred; one line is a 36px row.
                paddingBlock: TEXT_PADDING,
                paddingInline: 0,
                border: "none",
                background: "none",
                color: "inherit",
                font: "inherit",
                lineHeight: `${LINE_HEIGHT}px`,
                textAlign: "start",
                cursor: "pointer",
                whiteSpace: "pre-wrap",
                overflowWrap: "anywhere",
                outline: "none",
                "&::after": { content: '""', position: "absolute", inset: 0, borderRadius: "inherit" },
              }}
            >
              {/* Three lines at most; the full text is in the label, the tooltip and the composer on restore. */}
              {message.text ? (
                <span
                  data-testid="queued-message-text"
                  css={{ display: "-webkit-box", WebkitBoxOrient: "vertical", WebkitLineClamp: 3, overflow: "hidden" }}
                >
                  {message.text}
                </span>
              ) : null}
              {attachments.map((file, index) => (
                <span
                  key={`${file.name}-${index}`}
                  css={{ display: "flex", alignItems: "center", gap: theme.space(1) }}
                >
                  <Paperclip size={13} aria-hidden="true" />
                  {file.name}
                </span>
              ))}
            </button>
            {/* A plain button: antd's adds a click wave, a hover transition and an opaque box. */}
            <button
              type="button"
              aria-label={`Delete queued message${label ? `: ${label}` : ""}`}
              onClick={(event) => {
                event.stopPropagation();
                deleteAt(message.id, index);
              }}
              css={{
                position: "relative",
                zIndex: 1,
                flexShrink: 0,
                display: "inline-flex",
                alignItems: "center",
                justifyContent: "center",
                // The Dictate button's size, centred on the first line of text.
                width: 32,
                height: 32,
                marginBlock: (LINE_HEIGHT + 2 * TEXT_PADDING - 32) / 2,
                padding: 0,
                border: "none",
                borderRadius: theme.radius.sm,
                background: "transparent",
                color: "inherit",
                cursor: "pointer",
                "&:hover": { backgroundImage: tint(theme.color.rowHoverBg) },
                "&:active": { backgroundImage: `${tint(theme.color.rowHoverBg)}, ${tint(theme.color.rowHoverBg)}` },
                "&:focus-visible": { outline: `2px solid ${theme.color.primaryText}`, outlineOffset: 1 },
              }}
            >
              <X size={14} aria-hidden="true" />
            </button>
          </div>
        );
      })}
      </div>
    </section>
  );
}
