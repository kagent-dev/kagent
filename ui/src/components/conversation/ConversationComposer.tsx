import { useImperativeHandle, useLayoutEffect, useRef, useState, type Ref, type RefObject } from "react";
import { Button, Input, Space, Tooltip } from "antd";
import type { TextAreaRef } from "antd/es/input/TextArea";
import { useTheme } from "@emotion/react";
import { Mic, Paperclip, Save, Send, Square } from "lucide-react";
import type { ConversationController } from "@/api";
import { ACCEPTED_FILES, LinkFile, mediaTypeOf, stageFiles, textLinks } from "@/api/conversation/attachments";
import { randomId } from "@/api/randomId";
import { visuallyHidden } from "@/theme/visuallyHidden";
import { AttachmentChip } from "./AttachmentChip";
import { ButtonSkeleton } from "./ButtonSkeleton";
import { formatBinding, matches, usePageShortcuts, useShortcutBindings, withKeys } from "./shortcuts";
import { useDictation, withSpoken, wordGap } from "./useDictation";
import { WindowFileDrop } from "./WindowFileDrop";

// Stable React keys for staged files, which have no id of their own.
const fileKeys = new WeakMap<File, string>();
function fileKey(file: File): string {
  let key = fileKeys.get(file);
  if (!key) fileKeys.set(file, (key = randomId()));
  return key;
}

/** What a page can ask of the box from outside it: put the caret back in it. */
export type ConversationComposerHandle = { focus: () => void };

// Below this content width (28rem) the buttons get their own row under the text.
const NARROW_WIDTH = 448;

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
  loading = false,
  keepDraftOnSend = false,
  ref,
}: {
  send: (text: string, files: File[]) => Promise<void>;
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
  /** The agent is still loading: every button shows as a skeleton in its final box, Attach included. */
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
  // One state so a staging pass sets the files and its error together.
  const [staged, setStaged] = useState<{ files: File[]; error?: string }>({ files: [] });
  const files = canAttach ? staged.files : [];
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
    dictation.start((spoken, gap) => setDraft(withSpoken(typed, spoken, gap)));
    inputRef.current?.focus();
  }

  // The box is read-only while listening, so typing or pasting stops dictation (dropping
  // late results) and goes in after the dictated text, a word apart unless it is punctuation.
  function takeOverFromDictation(text: string) {
    dictation.abort();
    const gap = /^[\p{L}\p{N}]/u.test(text) ? wordGap(navigator.language) : "";
    setDraft((current) => withSpoken(current, text, gap));
  }

  function addFiles(incoming: readonly File[]) {
    if (!incoming.length || disabled || !canAttach) return;
    setStaged((current) => stageFiles(current.files, incoming));
  }

  useImperativeHandle(ref, () => ({ focus: () => inputRef.current?.focus() }), []);

  async function submit() {
    const text = draft.trim();
    if ((!text && !files.length) || isStreaming || disabled || holdSend) return;
    dictation.abort();
    // Cleared before awaiting so the box is ready for the next message
    // immediately, rather than holding text that has already been sent.
    if (!keepDraftOnSend) {
      setDraft("");
      setStacked(false);
      setStaged({ files: [] });
    }
    await send(text, canAttach ? [...files, ...textLinks(text).map((url) => new LinkFile(url))] : files);
  }

  const attach = loading ? (
    <ButtonSkeleton testId="conversation-attach-skeleton" button={<Button icon={<Paperclip size={14} />} />} />
  ) : canAttach ? (
    <>
      <input
        ref={pickerRef}
        type="file"
        multiple
        hidden
        disabled={disabled}
        accept={ACCEPTED_FILES}
        data-testid="conversation-file-input"
        onChange={(event) => {
          addFiles([...(event.target.files ?? [])]);
          // Cleared so choosing the same file again still fires a change.
          event.target.value = "";
        }}
      />
      <Tooltip title="Attach files">
        <Button
          data-testid="conversation-attach"
          aria-label="Attach files"
          icon={<Paperclip size={14} />}
          disabled={disabled}
          onClick={() => pickerRef.current?.click()}
          css={{ "&:disabled": { opacity: 1 } }}
        />
      </Tooltip>
    </>
  ) : null;

  return (
    <div
      data-testid="conversation-composer"
      data-can-attach={canAttach}
      aria-busy={loading || undefined}
      css={{ display: "grid", gap: theme.space(2) }}
    >
      {loading ? <span css={visuallyHidden}>Loading</span> : null}
      <WindowFileDrop enabled={!!canAttach && !disabled} onFiles={addFiles} />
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
            // Only a lone character is typing; shortcuts, composition, Enter and arrows pass through.
            // Ctrl+Alt is AltGr on Windows, so it types.
            const { key, ctrlKey, metaKey, altKey, nativeEvent } = event;
            if (nativeEvent.isComposing) return;
            if (matches(bindings.send, nativeEvent)) {
              event.preventDefault();
              void submit();
              return;
            }
            if (dictation.supported && matches(bindings.dictate, nativeEvent)) {
              event.preventDefault();
              toggleDictation();
              return;
            }
            if (!dictation.listening) return;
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
            if (!canAttach || !pasted.length || types.includes("text/plain")) return;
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
          {loading ? (
            <>
              {onCheckpoint ? (
                <ButtonSkeleton testId="conversation-checkpoint-skeleton" button={<Button icon={<Save size={14} />} />} />
              ) : null}
              {dictation.supported ? (
                <ButtonSkeleton testId="conversation-dictate-skeleton" button={<Button icon={<Mic size={14} />} />} />
              ) : null}
              <ButtonSkeleton
                testId="conversation-send-skeleton"
                button={<Button type="primary" icon={<Send size={14} />}>{narrow ? null : "Send"}</Button>}
              />
            </>
          ) : (
            <>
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
                    disabled={disabled || isStreaming || !canCheckpoint}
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
                    disabled={disabled}
                    onClick={toggleDictation}
                    css={{ "&:disabled": { opacity: 1 } }}
                  />
                </Tooltip>
              ) : null}
              {/* Icon only when narrow, so every button fits on one row; the tooltip names it then. */}
              {isStreaming && onCancel ? (
                <Tooltip title={narrow ? "Stop" : undefined}>
                  <Button
                    data-testid="conversation-cancel"
                    aria-label="Stop"
                    icon={<Square size={14} />}
                    onClick={() => void onCancel()}
                  >
                    {narrow ? null : "Stop"}
                  </Button>
                </Tooltip>
              ) : (
                <Tooltip
                  title={`Send with ${formatBinding({ key: "Enter" })}${bindings.send ? ` or ${formatBinding(bindings.send)}` : ""}. ${formatBinding({ key: "Enter", shift: true })} adds a new line.`}
                >
                  <Button
                    type="primary"
                    data-testid="conversation-send"
                    aria-label="Send"
                    icon={<Send size={14} />}
                    disabled={disabled || holdSend || (draft.trim() === "" && files.length === 0)}
                    // Opaque for the same reason as the box: a faded primary button reads as a
                    // page still settling rather than a control waiting for input.
                    css={{ "&:disabled": { opacity: 1 } }}
                    onClick={() => void submit()}
                  >
                    {narrow ? null : "Send"}
                  </Button>
                </Tooltip>
              )}
            </>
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
