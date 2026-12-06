import { useImperativeHandle, useRef, useState, type Ref } from "react";
import { Button, Input, Space, Tooltip } from "antd";
import type { TextAreaRef } from "antd/es/input/TextArea";
import { useTheme } from "@emotion/react";
import { Mic, Paperclip, Save, Send, Square } from "lucide-react";
import type { ConversationController } from "@/api";
import { ACCEPTED_FILES, LinkFile, mediaTypeOf, stageFiles, textLinks } from "@/api/conversation/attachments";
import { randomId } from "@/api/randomId";
import { AttachmentChip } from "./AttachmentChip";
import { useDictation, withSpoken } from "./useDictation";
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
  variant = "docked",
  autoFocus = false,
  canAttach,
  enqueue,
  onRestoreQueuedMessages,
  ref,
}: {
  send: (text: string, files: File[]) => Promise<void>;
  enqueue?: (text: string) => boolean;
  onRestoreQueuedMessages?: () => string | undefined;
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
  /**
   * Where this box is and what it has to do there.
   *
   * `docked` sits under a transcript: one control among the things already on screen.
   * `inviting` is the whole of an empty page — nothing else is competing for attention,
   * so the box takes the room and the bigger type instead.
   *
   * Neither draws a rule. `docked` used to, and it was reported as a defect: the panel
   * around this box is sticky, so the line rode over the conversation as it scrolled
   * under it, with a band of empty space above — a divider that looked like a rendering
   * fault rather than a separation. The composer is already separated from the
   * transcript by the fade the page paints behind it, which moves with the scroll
   * instead of cutting across it.
   */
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
  // One state so a staging pass sets the files and its error together.
  const [staged, setStaged] = useState<{ files: File[]; error?: string }>({ files: [] });
  const files = canAttach ? staged.files : [];
  const fileError = staged.error;
  const inputRef = useRef<TextAreaRef>(null);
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

  // Spoken words go after what was typed. The box is read-only while listening, so
  // each result can rewrite the whole tail; it is editable again once dictation ends.
  function toggleDictation() {
    if (dictation.listening) return dictation.stop();
    const typed = draft;
    dictation.start((spoken, gap) => setDraft(withSpoken(typed, spoken, gap)));
    inputRef.current?.focus();
  }

  function addFiles(incoming: readonly File[]) {
    if (!incoming.length || disabled || !canAttach) return;
    setStaged((current) => stageFiles(current.files, incoming));
  }

  useImperativeHandle(ref, () => ({ focus: () => inputRef.current?.focus() }), []);

  async function submit() {
    const text = draft.trim();
    if ((!text && !files.length) || disabled) return;
    if (isStreaming) {
      if (files.length || !text || !enqueue?.(text)) return;
      dictation.abort();
      setDraft("");
      draftRef.current = "";
      return;
    }
    dictation.abort();
    // Cleared before awaiting so the box is ready for the next message
    // immediately, rather than holding text that has already been sent.
    setDraft("");
    draftRef.current = "";
    setStaged({ files: [] });
    await send(text, canAttach ? [...files, ...textLinks(text).map((url) => new LinkFile(url))] : files);
  }

  return (
    <div
      data-testid="conversation-composer"
      data-can-attach={canAttach}
      css={{ display: "grid", gap: theme.space(2) }}
    >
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
      <div css={{ display: "flex", gap: theme.space(2), alignItems: "flex-end" }}>
        {canAttach ? (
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
        ) : null}
        <Input.TextArea
          ref={inputRef}
          autoFocus={autoFocus}
          data-testid="conversation-input"
          value={draft}
          onChange={(event) => {
            draftRef.current = event.target.value;
            setDraft(event.target.value);
          }}
          onKeyDown={(event) => {
            if (
              event.key !== "ArrowUp" || event.shiftKey || event.altKey || event.ctrlKey || event.metaKey ||
              draftRef.current !== "" || !onRestoreQueuedMessages
            ) return;
            const restored = onRestoreQueuedMessages();
            if (restored === undefined) return;
            event.preventDefault();
            draftRef.current = restored;
            setDraft(restored);
            requestAnimationFrame(() => {
              const input = inputRef.current?.resizableTextArea?.textArea;
              input?.focus();
              input?.setSelectionRange(restored.length, restored.length);
            });
          }}
          onPaste={(event) => {
            // Office pastes carry text plus an image rendering of it; keep the text.
            const { files: pasted, types } = event.clipboardData;
            if (!canAttach || !pasted.length || types.includes("text/plain")) return;
            event.preventDefault();
            addFiles([...pasted]);
          }}
          onPressEnter={(event) => {
            // Enter sends, Shift+Enter breaks the line — the convention every
            // other messaging app uses, so doing otherwise is its own bug report.
            if (event.shiftKey) return;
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
            // Bigger type when the box *is* the page, but no extra padding: the panel
            // around it supplies that, and doubling it left the text floating.
            ...(variant === "inviting" ? { fontSize: 15 } : {}),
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
              background: theme.color.bgElevated,
              color: theme.color.textMuted,
              cursor: "not-allowed",
            },
          }}
        />

        <Space size={8}>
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
            <Tooltip title={dictation.listening ? "Stop dictation" : "Dictate"}>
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
          {isStreaming && onCancel ? (
            <>
              <Button
              data-testid="conversation-cancel"
              icon={<Square size={14} />}
              onClick={() => void onCancel()}
            >
              Stop
              </Button>
              {enqueue ? <Button
                type="primary"
                data-testid="conversation-send"
                icon={<Send size={14} />}
                disabled={disabled || draft.trim() === "" || files.length > 0}
                onClick={() => void submit()}
              >Queue</Button> : null}
            </>
          ) : (
            <Button
              type="primary"
              data-testid="conversation-send"
              icon={<Send size={14} />}
              disabled={disabled || (draft.trim() === "" && files.length === 0)}
              // Opaque for the same reason as the box: a faded primary button reads as a
              // page still settling rather than a control waiting for input.
              css={{ "&:disabled": { opacity: 1 } }}
              onClick={() => void submit()}
            >
              Send
            </Button>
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
      {isStreaming && files.length > 0 ? (
        <div role="status" data-testid="conversation-queue-attachment-note" css={{ color: theme.color.textMuted, fontSize: 13 }}>
          Attachments can’t be queued. They’ll stay here until the current response finishes.
        </div>
      ) : null}
    </div>
  );
}
