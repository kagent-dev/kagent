import { useImperativeHandle, useLayoutEffect, useRef, useState, type Ref, type RefObject } from "react";
import { Button, Input, Space, Tooltip } from "antd";
import type { TextAreaRef } from "antd/es/input/TextArea";
import { useTheme } from "@emotion/react";
import { ListPlus, Mic, Paperclip, Save, Send, Square } from "lucide-react";
import type { ConversationController } from "@/api";
import { ACCEPTED_FILES, LinkFile, attachmentsEnabled, mediaTypeOf, stageFiles, textLinks } from "@/api/conversation/attachments";
import { randomId } from "@/api/randomId";
import { visuallyHidden } from "@/theme/visuallyHidden";
import { AttachmentChip } from "./AttachmentChip";
import { formatBinding, matches, usePageShortcuts, useShortcutBindings, withKeys } from "./shortcuts";
import { historyStep } from "./messageHistory";
import { useDictation, withSpoken, wordGap } from "./useDictation";
import { WindowFileDrop } from "./WindowFileDrop";

// Stable React keys for staged files, which have no id of their own.
const fileKeys = new WeakMap<File, string>();
function fileKey(file: File): string {
  let key = fileKeys.get(file);
  if (!key) fileKeys.set(file, (key = randomId()));
  return key;
}

/** What the page can ask of the box from outside it. */
export type ConversationComposerHandle = {
  focus: () => void;
  restore: (text: string, files: readonly File[]) => void;
};

// Below this content width (28rem) the buttons get their own row under the text.
const NARROW_WIDTH = 448;
// Fits "Send" and "Queue" with their icons.
const SEND_SLOT_WIDTH = 96;
const NO_HISTORY: readonly string[] = [];

const RUNTIME_NAME: Record<string, string> = { codex: "Codex", claude: "Claude", byo: "a custom image" };

/** Why Attach is off for a harness that takes no files. */
function noFilesReason(runtime: string | null | undefined): string {
  const name = runtime ? RUNTIME_NAME[runtime] : undefined;
  return name ? `This agent runs on ${name}, which only takes text.` : "This agent only takes text.";
}

/** Whether the element's content box is narrower than `NARROW_WIDTH`, kept current. */
function useNarrow(ref: RefObject<HTMLElement | null>): boolean {
  const [narrow, setNarrow] = useState(false);
  // A layout effect, so the first paint already has the right layout.
  useLayoutEffect(() => {
    const el = ref.current;
    if (!el) return;
    const style = getComputedStyle(el);
    const padding = parseFloat(style.paddingLeft) + parseFloat(style.paddingRight);
    setNarrow(el.clientWidth - padding < NARROW_WIDTH);
    const observer = new ResizeObserver(([entry]) => setNarrow(entry.contentRect.width < NARROW_WIDTH));
    observer.observe(el);
    return () => observer.disconnect();
  }, [ref]);
  return narrow;
}

/**
 * The message box.
 *
 * While a turn is streaming the send action becomes a stop action rather than
 * sitting disabled: the useful thing to offer someone watching a long answer is
 * a way out of it, not a greyed-out button.
 */
/**
 * Where a message is typed.
 *
 * Takes a `send` rather than the whole controller because the first message of a
 * conversation has nowhere to go yet: there is no session to send it to, and the page
 * uses that message to create one. Both cases are the same box, and this is what lets
 * them be — see `AgentConversationPage`.
 */
export function ConversationComposer({
  send,
  isStreaming = false,
  onCancel,
  onCheckpoint,
  canCheckpoint = false,
  isCheckpointing = false,
  disabled = false,
  holdSend = false,
  variant = "docked",
  autoFocus = false,
  canAttach,
  runtime,
  loading = false,
  keepDraftOnSend = false,
  enqueue,
  onRestoreQueuedMessages,
  history = NO_HISTORY,
  ref,
}: {
  /** This conversation's sent messages, newest first, for ArrowUp/ArrowDown. */
  history?: readonly string[];
  send: (text: string, files: File[]) => Promise<void>;
  enqueue?: (text: string, files: File[]) => boolean;
  onRestoreQueuedMessages?: () => { text: string; files: File[] } | undefined;
  isStreaming?: boolean;
  /** Absent before a conversation exists — there is no stream to stop. */
  onCancel?: ConversationController["cancel"];
  /**
   * Saves the conversation's current turn boundary, so a fork can start from it.
   *
   * The caller pins the latest displayed task. Creation fails if another turn
   * overtakes it while its snapshot is being prepared.
   * Absent on a read-only surface.
   */
  onCheckpoint?: () => void;
  /**
   * Whether there is a boundary to save: something has been said, the turn has
   * finished, and the latest one is not already saved.
   */
  canCheckpoint?: boolean;
  isCheckpointing?: boolean;
  /**
   * Whether the agent can be sent to at all.
   *
   * Disabled rather than absent, because a missing composer reads as a rendering
   * fault where a disabled one — under a message saying why — explains itself. The
   * A2A gateway refuses any call for an instance that is not ready, so a box that
   * accepted text would swallow it.
   */
  disabled?: boolean;
  /** Open for typing, but Send waits: an earlier message is still on its way. */
  holdSend?: boolean;
  /** `docked` sits under a transcript; `inviting` fills an empty page and adds a glow. Otherwise the same box. */
  variant?: "docked" | "inviting";
  /**
   * Take the caret on arrival.
   *
   * For a page whose whole purpose is this box — a conversation that does not exist
   * yet has nothing else to read, so a reader who has to click before typing is being
   * asked to say twice that they came here to talk.
   */
  autoFocus?: boolean;
  /** Whether the harness takes files; undefined while unknown. Only kagent does. */
  canAttach?: boolean;
  /** The harness runtime, so a disabled Attach can say why. */
  runtime?: string | null;
  /** The agent is still loading: every button shows disabled in its final place, Attach included. */
  loading?: boolean;
  /** Leave the text in the box after Send, for a page that navigates away once sent. */
  keepDraftOnSend?: boolean;
  /**
   * A way back to the caret for whatever took it.
   *
   * Answering the agent's question happens in a field inside the transcript, and
   * when that field is finished with, the next thing typed belongs here. Exposed as
   * a handle rather than found in the DOM by the answering component, which has no
   * business knowing this box exists.
   */
  ref?: Ref<ConversationComposerHandle>;
}) {
  const theme = useTheme();
  const [draft, setDraft] = useState("");
  const draftRef = useRef(draft);
  const attachmentsAllowed = attachmentsEnabled();
  const allowAttach = attachmentsAllowed ? canAttach : false;
  // One state so a staging pass sets the files and its error together.
  const [staged, setStaged] = useState<{ files: File[]; error?: string }>({ files: [] });
  const files = allowAttach ? staged.files : [];
  const fileError = staged.error;
  const inputRef = useRef<TextAreaRef>(null);
  // Buttons drop below the text once it wraps, until the box is emptied.
  const [stacked, setStacked] = useState(false);
  const surfaceRef = useRef<HTMLDivElement>(null);
  const narrow = useNarrow(surfaceRef);
  // Attach sits after the field when stacked, so tab order follows the layout.
  const layoutStacked = stacked || narrow;
  const stagedRef = useRef<HTMLDivElement>(null);
  // Keep keyboard focus in place: the next chip, else the message box.
  const removeFile = (file: File, index: number) => {
    setStaged((current) => ({ files: current.files.filter((f) => f !== file) }));
    requestAnimationFrame(() => {
      const chips = stagedRef.current?.querySelectorAll<HTMLElement>('[data-testid="attachment-chip"]');
      const next = chips?.[Math.min(index, chips.length - 1)];
      if (next) next.focus();
      else inputRef.current?.focus();
    });
  };
  const pickerRef = useRef<HTMLInputElement>(null);
  const dictation = useDictation(!disabled);
  const bindings = useShortcutBindings();
  usePageShortcuts({ focusComposer: () => inputRef.current?.focus() });

  // Spoken words go after what was typed. The box is read-only while listening, so
  // each result can rewrite the whole tail; it is editable again once dictation ends.
  function toggleDictation() {
    if (dictation.listening) return dictation.stop();
    const typed = draft;
    dictation.start((spoken, gap) => {
      const next = withSpoken(typed, spoken, gap);
      draftRef.current = next;
      setDraft(next);
    });
    inputRef.current?.focus();
  }

  // The box is read-only while listening, so typing or pasting stops dictation (dropping
  // late results) and goes in after the dictated text, a word apart unless it is punctuation.
  function takeOverFromDictation(text: string) {
    dictation.abort();
    const gap = /^[\p{L}\p{N}]/u.test(text) ? wordGap(navigator.language) : "";
    setDraft((current) => (draftRef.current = withSpoken(current, text, gap)));
  }

  function addFiles(incoming: readonly File[]) {
    if (!incoming.length || disabled || !allowAttach) return;
    setStaged((current) => stageFiles(current.files, incoming));
  }

  // History browsing: the step shown (0 is the newest sent), the buffer from before the first step and the
  // history as it was then, so a message sent mid-browse does not shift the steps.
  // Editing keeps the buffer, so ArrowDown past the newest still brings it back; send or a restore ends browsing.
  type Browse = { index: number; saved: { text: string; files: File[] }; entries: readonly string[] };
  const browseRef = useRef<Browse | null>(null);
  // Set when ArrowUp restored the queue, so the next ArrowUp steps into history.
  const queueRestoredRef = useRef(false);
  // Edits to history entries, shell-style, until a send or a restore. Keyed by position from the oldest,
  // which new messages do not shift, so they carry over to the next browse.
  const editsRef = useRef(new Map<number, string>());
  const editKey = (browsing: Browse, index: number) => browsing.entries.length - 1 - index;
  const entryAt = (browsing: Browse, index: number) => editsRef.current.get(editKey(browsing, index)) ?? browsing.entries[index];
  function rememberEdit(browsing: Browse, text: string) {
    const key = editKey(browsing, browsing.index);
    if (text === browsing.entries[browsing.index]) editsRef.current.delete(key);
    else editsRef.current.set(key, text);
  }
  function endBrowsing() {
    browseRef.current = null;
    queueRestoredRef.current = false;
  }

  // Replaces the box's text and files, caret at the end.
  function setBox(text: string, nextFiles: File[]) {
    draftRef.current = text;
    setDraft(text);
    setStaged({ files: nextFiles });
    // Recomputed for the new text: `onResize` stacks it again if one line still wraps.
    setStacked(text.includes("\n"));
    requestAnimationFrame(() => inputRef.current?.resizableTextArea?.textArea?.setSelectionRange(text.length, text.length));
  }

  function restoreDraft(text: string, restoredFiles: readonly File[]) {
    // While browsing, the box shows a history entry: it is kept only if edited, then the buffer saved before browsing.
    const browsing = browseRef.current;
    const saved = browsing?.saved;
    const parts = browsing
      ? [text, draftRef.current === browsing.entries[browsing.index] ? "" : draftRef.current, browsing.saved.text]
      : [text, draftRef.current];
    endBrowsing();
    editsRef.current.clear();
    const nextDraft = parts.filter(Boolean).join("\n");
    draftRef.current = nextDraft;
    setDraft(nextDraft);
    setStacked(nextDraft.includes("\n"));
    const attachments = allowAttach ? restoredFiles.filter((file) => !(file instanceof LinkFile)) : [];
    if (allowAttach && (attachments.length || saved)) {
      // Checked as incoming, so the restored files are the ones refused over the limit; still shown first.
      setStaged((current) => {
        const kept = saved ? saved.files : current.files;
        const next = stageFiles(kept, attachments);
        return { ...next, files: [...next.files.slice(kept.length), ...kept] };
      });
    }
    requestAnimationFrame(() => {
      const input = inputRef.current?.resizableTextArea?.textArea;
      input?.focus();
      input?.setSelectionRange(nextDraft.length, nextDraft.length);
    });
  }

  useImperativeHandle(ref, () => ({
    focus: () => inputRef.current?.focus(),
    restore: restoreDraft,
  }));

  async function submit() {
    const text = draft.trim();
    if ((!text && !files.length) || disabled || loading) return;
    const sendFiles = allowAttach ? [...files, ...textLinks(text).map((url) => new LinkFile(url))] : files;
    endBrowsing();
    editsRef.current.clear();
    if (isStreaming) {
      if (!enqueue?.(text, sendFiles)) return;
      dictation.abort();
      setDraft("");
      draftRef.current = "";
      setStacked(false);
      setStaged({ files: [] });
      return;
    }
    if (holdSend) return;
    dictation.abort();
    // Cleared before awaiting so the box is ready for the next message
    // immediately, rather than holding text that has already been sent.
    if (!keepDraftOnSend) {
      setDraft("");
      draftRef.current = "";
      setStacked(false);
      setStaged({ files: [] });
    }
    await send(text, sendFiles);
  }

  // Always in its place when attachments are enabled; a harness that takes no files disables it, and the tooltip says why.
  const noFiles = allowAttach === false;
  const attach = !attachmentsAllowed ? null : (
    <>
      <input
        ref={pickerRef}
        type="file"
        multiple
        hidden
        disabled={disabled || loading || noFiles}
        accept={ACCEPTED_FILES}
        data-testid="conversation-file-input"
        onChange={(event) => {
          addFiles([...(event.target.files ?? [])]);
          // Cleared so choosing the same file again still fires a change.
          event.target.value = "";
        }}
      />
      <Tooltip title={noFiles ? noFilesReason(runtime) : "Attach files"}>
        <Button
          data-testid="conversation-attach"
          aria-label="Attach files"
          icon={<Paperclip size={14} />}
          disabled={disabled || loading || noFiles}
          onClick={() => pickerRef.current?.click()}
          css={{ "&:disabled": { opacity: 1 } }}
        />
      </Tooltip>
    </>
  );

  return (
    <div
      data-testid="conversation-composer"
      data-can-attach={allowAttach}
      aria-busy={loading || undefined}
      css={{ display: "grid", gap: theme.space(2) }}
    >
      {loading ? <span css={visuallyHidden}>Loading</span> : null}
      <WindowFileDrop enabled={!!allowAttach && !disabled} onFiles={addFiles} />
      {files.length ? (
        <div
          ref={stagedRef}
          role="group"
          aria-label="Attached files"
          data-testid="conversation-staged-files"
          css={{ display: "flex", flexWrap: "wrap", gap: theme.space(2) }}
        >
          {files.map((file, index) => (
            <AttachmentChip
              key={fileKey(file)}
              file={{ name: file.name, mediaType: mediaTypeOf(file), size: file.size }}
              onRemove={() => removeFile(file, index)}
            />
          ))}
        </div>
      ) : null}
      {fileError ? (
        <div
          role="alert"
          data-testid="conversation-file-error"
          css={{ color: theme.color.dangerText, fontSize: 13 }}
        >
          {fileError}
        </div>
      ) : null}
      {/* The whole surface is the control: a press on its padding focuses the field,
          and the focus ring wraps the buttons too. */}
      <div
        data-testid="conversation-composer-surface"
        ref={surfaceRef}
        data-stacked={layoutStacked}
        onMouseDown={(event) => {
          if (disabled || (event.target as HTMLElement).closest("button, textarea, input, a")) return;
          // Prevented so focus moves once, without the caret flickering.
          event.preventDefault();
          inputRef.current?.focus();
        }}
        css={{
          display: "flex",
          flexWrap: "wrap",
          alignItems: "flex-end",
          gap: theme.space(2),
          padding: theme.space(2),
          borderRadius: theme.radius.lg,
          background: theme.color.bgElevated,
          border: `1px solid ${theme.color.borderStrong}`,
          cursor: disabled ? "not-allowed" : "text",
          transition: "border-color 80ms ease, box-shadow 80ms ease",
          boxShadow: variant === "inviting" ? `0 10px 36px -18px ${theme.color.primary}99` : undefined,
          "&:hover": disabled ? undefined : { borderColor: theme.color.borderHover },
          "&:focus-within": {
            borderColor: theme.color.primaryText,
            boxShadow: `0 0 0 3px ${theme.color.primary}40${
              variant === "inviting" ? `, 0 14px 44px -16px ${theme.color.primary}CC` : ""
            }`,
          },
          "@media (prefers-reduced-motion: reduce)": { transition: "none" },
        }}
      >
        {layoutStacked ? null : attach}
        <Input.TextArea
          ref={inputRef}
          autoFocus={autoFocus}
          data-testid="conversation-input"
          value={draft}
          onChange={(event) => {
            draftRef.current = event.target.value;
            setDraft(event.target.value);
            if (!event.target.value) setStacked(false);
          }}
          onResize={({ height }) => {
            const box = inputRef.current?.resizableTextArea?.textArea;
            if (!box || !height) return;
            const style = getComputedStyle(box);
            const oneLine = ["lineHeight", "paddingTop", "paddingBottom", "borderTopWidth", "borderBottomWidth"]
              .reduce((sum, key) => sum + (parseFloat(style[key as keyof CSSStyleDeclaration] as string) || 0), 0);
            if (box.value && height > oneLine + 4) setStacked(true);
          }}
          onKeyDown={(event) => {
            const { key, ctrlKey, metaKey, altKey, nativeEvent } = event;
            if (nativeEvent.isComposing) return;
            if (matches(bindings.send, nativeEvent)) {
              event.preventDefault();
              void submit();
              return;
            }
            if (dictation.supported && !loading && matches(bindings.dictate, nativeEvent)) {
              event.preventDefault();
              toggleDictation();
              return;
            }
            // While dictating, only a lone character is typing. Ctrl+Alt is AltGr on Windows, so it types.
            if (dictation.listening) {
              if (key === "Escape") {
                event.preventDefault();
                dictation.stop();
                return;
              }
              // An IME's first key ("Process") and an edit key act on the box: unlock it so they land, then stop.
              if (key === "Process" || key === "Backspace" || key === "Delete") {
                if (event.currentTarget instanceof HTMLTextAreaElement) event.currentTarget.readOnly = false;
                dictation.abort();
                return;
              }
              const isShortcut = metaKey || (ctrlKey && !altKey);
              if (key.length !== 1 || isShortcut) return;
              event.preventDefault();
              takeOverFromDictation(key);
              return;
            }
            // Arrows step through sent messages.
            const box = event.currentTarget;
            if (event.shiftKey || altKey || ctrlKey || metaKey) return;
            const browsing = browseRef.current;
            if (event.key === "ArrowUp") {
              // Fresh: only from an empty box or the very start. Once stepping: from the first line.
              const stepping = browsing || queueRestoredRef.current;
              if (stepping ? box.value.slice(0, box.selectionStart).includes("\n") : box.value && box.selectionStart !== 0) return;
              if (!stepping) {
                const restored = onRestoreQueuedMessages?.();
                if (restored) {
                  event.preventDefault();
                  restoreDraft(restored.text, restored.files);
                  queueRestoredRef.current = true;
                  return;
                }
              }
              const current = browsing ?? { index: -1, saved: { text: draftRef.current, files: staged.files }, entries: history };
              const index = historyStep(current.entries, current.index, "older");
              if (index === undefined) return;
              event.preventDefault();
              if (browsing) rememberEdit(browsing, box.value);
              browseRef.current = { ...current, index };
              setBox(entryAt(current, index), []);
            } else if (event.key === "ArrowDown") {
              if (!browsing || box.value.slice(box.selectionEnd).includes("\n")) return;
              const index = historyStep(browsing.entries, browsing.index, "newer");
              if (index === undefined) return;
              event.preventDefault();
              rememberEdit(browsing, box.value);
              if (index >= 0) {
                browseRef.current = { ...browsing, index };
                setBox(entryAt(browsing, index), []);
              } else {
                // Past the newest: the buffer saved before browsing, exactly.
                browseRef.current = null;
                setBox(browsing.saved.text, browsing.saved.files);
              }
            }
          }}
          onPaste={(event) => {
            const text = event.clipboardData.getData("text/plain");
            if (dictation.listening && text) {
              event.preventDefault();
              takeOverFromDictation(text);
              return;
            }
            // Office pastes carry text plus an image rendering of it; keep the text.
            const { files: pasted, types } = event.clipboardData;
            if (!allowAttach || !pasted.length || types.includes("text/plain")) return;
            event.preventDefault();
            addFiles([...pasted]);
          }}
          onPressEnter={(event) => {
            // Enter sends, Shift+Enter breaks the line — the convention every
            // other messaging app uses, so doing otherwise is its own bug report.
            // Enter with ⌘, Ctrl or Alt is left to the configurable shortcuts.
            if (event.shiftKey || event.metaKey || event.ctrlKey || event.altKey) return;
            event.preventDefault();
            void submit();
          }}
          disabled={disabled}
          readOnly={dictation.listening}
          placeholder="Ask the agent something…"
          /* One line to begin with, wherever it is. The inviting variant opened three
             rows deep, which on an empty page made the box look like a form to fill in
             rather than a question to ask; it grows as soon as there is anything to
             grow for. */
          autoSize={{ minRows: 1, maxRows: 6 }}
          css={{
            flex: 1,
            minWidth: 0,
            // Full width above the buttons once the text wraps or the box is narrow.
            ...(layoutStacked ? { flexBasis: "100%" } : {}),
            // The surface draws the edge and the ring, so the field brings neither.
            "&, &:hover, &:focus, &.ant-input:focus-within": {
              background: "transparent",
              border: "none",
              boxShadow: "none",
              resize: "none",
              transition: "none",
            },
            /*
             * Opaque while disabled, not faded.
             *
             * antd fades a disabled control, which over a dark page makes the composer
             * look like it is still loading rather than deliberately unavailable — and
             * the message above it explaining why is then competing with something that
             * looks broken. It keeps its own surface and says its state through the
             * muted text and the cursor instead.
             */
            "&:disabled, &.ant-input-disabled": {
              opacity: 1,
              background: "transparent",
              color: theme.color.textMuted,
              cursor: "not-allowed",
            },
          }}
        />
        {layoutStacked ? attach : null}

        <Space size={8} css={{ marginInlineStart: "auto" }}>
          {/* Its slot is always reserved, so a turn starting or ending never resizes the box.
              No test id while idle, so "Stop is gone" still means the turn is over. */}
          {onCancel ? (
            <Tooltip title={isStreaming ? "Stop" : undefined}>
              <Button
                data-testid={isStreaming ? "conversation-cancel" : undefined}
                aria-label="Stop"
                aria-hidden={!isStreaming || undefined}
                tabIndex={isStreaming ? undefined : -1}
                icon={<Square size={14} />}
                disabled={!isStreaming}
                css={{ visibility: isStreaming ? undefined : "hidden" }}
                onClick={() => void onCancel()}
              />
            </Tooltip>
          ) : null}
          {onCheckpoint ? (
            <Tooltip title="Take a snapshot. You can fork the conversation from one later.">
              {/* Icon only: the box beside it is the point of this row, and a second
                  labelled button took enough width from it to wrap the placeholder and
                  grow the whole composer by a line. */}
              <Button
                data-testid="conversation-checkpoint"
                aria-label="Take a snapshot. You can fork the conversation from one later."
                icon={<Save size={14} />}
                loading={isCheckpointing}
                disabled={disabled || loading || isStreaming || !canCheckpoint}
                onClick={onCheckpoint}
                css={{ "&:disabled": { opacity: 1 } }}
              />
            </Tooltip>
          ) : null}
          {dictation.supported ? (
            <Tooltip title={dictation.listening ? "Stop dictation (Esc)" : withKeys("Dictate", bindings.dictate)}>
              <Button
                data-testid="conversation-dictate"
                aria-label="Dictate"
                aria-pressed={dictation.listening}
                icon={<Mic size={14} />}
                danger={dictation.listening}
                type={dictation.listening ? "primary" : "default"}
                disabled={disabled || loading}
                onClick={toggleDictation}
                css={{ "&:disabled": { opacity: 1 } }}
              />
            </Tooltip>
          ) : null}
          {/* Icon only when narrow, so every button fits on one row; the tooltip names it then.
              Send and Queue share one slot with a fixed minimum width, so neither shifts the row. */}
          {isStreaming && enqueue ? (
            <Tooltip title={`Queue with ${formatBinding({ key: "Enter" })}${bindings.send ? ` or ${formatBinding(bindings.send)}` : ""}. ${formatBinding({ key: "Enter", shift: true })} adds a new line.`}>
              <Button
                type="primary"
                data-testid="conversation-queue"
                aria-label="Queue"
                icon={<ListPlus size={14} />}
                disabled={disabled || loading || (draft.trim() === "" && files.length === 0)}
                css={{ minWidth: narrow ? undefined : SEND_SLOT_WIDTH, "&:disabled": { opacity: 1 } }}
                onClick={() => {
                  inputRef.current?.focus();
                  void submit();
                }}
              >
                {narrow ? null : "Queue"}
              </Button>
            </Tooltip>
          ) : (
            <Tooltip title={`Send with ${formatBinding({ key: "Enter" })}${bindings.send ? ` or ${formatBinding(bindings.send)}` : ""}. ${formatBinding({ key: "Enter", shift: true })} adds a new line.`}>
              <Button
                type="primary"
                data-testid="conversation-send"
                aria-label="Send"
                icon={<Send size={14} />}
                disabled={disabled || loading || holdSend || isStreaming || (draft.trim() === "" && files.length === 0)}
                // Opaque for the same reason as the box: a faded primary button reads as a
                // page still settling rather than a control waiting for input.
                css={{ minWidth: narrow ? undefined : SEND_SLOT_WIDTH, "&:disabled": { opacity: 1 } }}
                onClick={() => {
                  inputRef.current?.focus();
                  void submit();
                }}
              >
                {narrow ? null : "Send"}
              </Button>
            </Tooltip>
          )}
        </Space>
      </div>
      {dictation.error ? (
        <div
          role="alert"
          data-testid="conversation-dictation-error"
          css={{ color: theme.color.dangerText, fontSize: 13 }}
        >
          {dictation.error}
        </div>
      ) : null}
    </div>
  );
}
