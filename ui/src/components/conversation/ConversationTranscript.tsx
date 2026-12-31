import { useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import type { ReactNode, RefObject } from "react";
import { Alert, Button, Empty, Skeleton, Tag, Tooltip } from "antd";
import { ChevronDown } from "lucide-react";
import { useTheme } from "@emotion/react";
import {
  isSendNotAccepted,
  mayNeedRecovery,
  type ConversationController,
  type ConversationMessage,
  type ConversationTurnPhase,
  type Checkpoint,
  type ConversationRecap,
} from "@/api";
import { AskUserPrompt } from "./AskUserPrompt";
import { PendingFrame } from "./PendingFrame";
import { ConversationMessageItem } from "./ConversationMessageItem";
import { CheckpointDivider } from "./CheckpointDivider";
import { groupByCheckpoint } from "./messageCheckpoints";
import { RecapCard } from "./RecapCard";
import { useAwayRecap } from "./useAwayRecap";
import { foldApprovals, isToolPart, mergeToolMessages, pairTaskTools } from "./toolRuns";
import { useExtensionConversationPartRenderers } from "@/appExtensions";
import { scrollbarStyles } from "@/components/agent/controlStyles";
import { usePageShortcuts, useShortcutBindings, withKeys } from "./shortcuts";

/** Stable, so a transcript with no boundaries does not regroup on every render. */
const EMPTY_CHECKPOINTS: ReadonlyMap<string, string> = new Map();

/**
 * The room a checkpoint's line takes, on top of the gap between two messages.
 *
 * A line drawn at the transcript's own rhythm reads as one more thing said. Pushing
 * the conversation apart around it is what makes it a division rather than an entry —
 * and the space is what tells the reader, before they read the label, that the two
 * halves are not continuous.
 */
const CHECKPOINT_GAP = 4;

/**
 * Less below than above, because below it is not the only space there is: the
 * transcript's own gap to the next message sits under this one, and the two together
 * read as a hole in the conversation rather than a division in it.
 */
const CHECKPOINT_GAP_BELOW = 2;

/**
 * Turn phases worth naming on screen. The rest are transient enough to skip.
 *
 * Keyed on the machine's phase rather than on the A2A task state, which is what
 * separates "asked, nothing back yet" from "the answer is arriving" — the two the
 * transport spells the same way, and the two a reader most wants told apart.
 */
const PHASE_LABEL: Partial<Record<ConversationTurnPhase, string>> = {
  sending: "Sent",
  working: "Working…",
  streaming: "Answering…",
  awaiting_input: "Waiting for you",
  canceled: "Cancelled",
};

// What an expand toggle opens; closest() picks the innermost match.
const EXPANDABLE_ITEM = [
  "[data-testid='conversation-tool-call']",
  "[data-testid='conversation-approval-row']",
  "[data-testid='conversation-tool-group']",
  "[data-testid='conversation-tool-approval-record']",
  "[data-testid='conversation-awaiting-reply']",
].join(", ");
const REVEAL_GAP = 12;

/** Drops the calls an approval prompt is asking about; the prompt lists them, and a message left empty goes too. */
function withoutCalls(messages: ConversationMessage[], calls: ReadonlySet<string> | undefined): ConversationMessage[] {
  if (!calls?.size) return messages;
  return messages.flatMap((message) => {
    const parts = message.parts.filter(
      (part) => !(part.kind === "data" && part.dataKind === "tool_call" && calls.has(String(part.data.id))),
    );
    if (parts.length === message.parts.length) return [message];
    return parts.length ? [{ ...message, parts }] : [];
  });
}

/**
 * The conversation itself: history, the turn in flight, and whatever went wrong.
 *
 * Scrolls to the newest message as content arrives, because a stream that fills
 * in below the fold reads as nothing happening.
 */
export function ConversationTranscript({
  conversation,
  readOnly = false,
  isLoading = false,
  startingMessage,
  conversationId,
  onAnswered,
  onOpenCheckpoint,
  onRenameCheckpoint,
  onFork,
  onDeleteCheckpoint,
  onManageTaskPush,
  onRecover,
  onScrolledToLatest,
  isRecovering = false,
  retryLabel = "Retry",
  footInset = 0,
  checkpointsById,
  checkpointByMessage,
  recap,
  startedAt,
  recapTarget,
  recapPending = false,
  onAway,
  sentCount = 0,
}: {
  /** Bumped each time the reader sends from the composer, which jumps the transcript to its foot. */
  sentCount?: number;
  conversation: ConversationController;
  /** Suppresses replies, approvals, cancellation, and retry controls. */
  readOnly?: boolean;
  /** Keeps the history skeleton visible while the conversation record is resolving. */
  isLoading?: boolean;
  /** A new conversation's first message, shown as sent while it is on its way: there is no history to load. */
  startingMessage?: ConversationMessage;
  /**
   * Opens a saved boundary's record, where its name and the rename live. Absent when
   * read-only, as the two below are, which leaves the line as a mark and nothing more.
   */
  onOpenCheckpoint?: (checkpointId: string) => void;
  /** Names a boundary, and with it the forks taken from it. */
  onRenameCheckpoint?: (checkpointId: string) => void;
  /** Starts a new conversation from a boundary. */
  onFork?: (checkpointId: string) => void;
  /** Drops a boundary and the runtime stored with it. */
  onDeleteCheckpoint?: (checkpointId: string) => void | Promise<void>;
  /** Opens active callbacks for one A2A task. */
  onManageTaskPush?: (taskId: string) => void;
  /**
   * Reverts a runtime that may have crashed, offered when a send is refused as not
   * accepted after every retry, or because an open turn holds the Session. Absent when
   * read-only.
   */
  onRecover?: () => void;
  /** After "Scroll to bottom" is clicked, e.g. to focus the composer. */
  onScrolledToLatest?: () => void;
  /** A revert from `onRecover` is in flight. */
  isRecovering?: boolean;
  /** "Dismiss" when `retry` only clears the failure because its message is gone. */
  retryLabel?: "Retry" | "Dismiss";
  /** Height in px of what floats over the transcript's foot (the queue), kept clear of the last message and the scroll-down button. */
  footInset?: number;
  /** The boundaries the controller has described, for the line to name itself by. */
  checkpointsById?: ReadonlyMap<string, Checkpoint>;
  /** Which boundary each message sits inside, for the messages that sit inside one. */
  checkpointByMessage?: ReadonlyMap<string, string>;
  /** The conversation's stored recap, shown after the last message when the reader returns. */
  recap?: ConversationRecap;
  /** When the conversation began; the recap header says how much it covers. */
  startedAt?: string;
  /** Where activity counts as being in the conversation; the page passes the pane holding the composer too. */
  recapTarget?: RefObject<HTMLElement | null>;
  /** A recap the reader asked for by coming back is still being written. */
  recapPending?: boolean;
  /** Called when the reader comes back from an absence. */
  onAway?: () => void;
  /**
   * An `ask_user` answer has just gone.
   *
   * Forwarded rather than acted on: the composer the caret belongs in afterwards is
   * the page's, not this transcript's.
   */
  onAnswered?: () => void;
  /**
   * The conversation being shown, handed to each message.
   *
   * Only used by contributions at the per-message point: a message id means something
   * to this client, while anything asking a backend about the work behind a message is
   * keyed by the conversation and the turn.
   */
  conversationId?: string;
}) {
  const theme = useTheme();
  const isStarting = Boolean(startingMessage);
  const messages = useMemo(
    () => (conversation.messages.length || !startingMessage ? conversation.messages : [startingMessage]),
    [conversation.messages, startingMessage],
  );
  const partRenderers = useExtensionConversationPartRenderers();
  const isLive = conversation.phase === "streaming" || Boolean(conversation.pendingQuestion);
  /* A boundary falls after the last message of the turn it was taken at, so the
     messages are grouped by turn before they are drawn and the line goes between. */
  const pending = conversation.pendingQuestion;
  const awaitingCalls = useMemo(
    () => (pending?.kind === "tool_approval" ? new Set(pending.tools.map((tool) => tool.callId ?? tool.id)) : undefined),
    [pending],
  );
  const { groups, toolPairing, approvals, labelledBy } = useMemo(() => {
    const byMessage = checkpointByMessage ?? EMPTY_CHECKPOINTS;
    const merged = mergeToolMessages(withoutCalls(messages, awaitingCalls), byMessage);
    // Pairs only the tool parts the core draws; an extension draws the rest itself.
    const pairing = pairTaskTools(merged, isLive, (part) => !partRenderers[part.dataKind]);
    // After pairing, which reads the records to mark denied calls as not run.
    const folded = foldApprovals(merged, (part) => !partRenderers[part.dataKind]);
    // A message holding only results already drawn under their calls has nothing left to show.
    const drawn = folded.messages.filter(
      (message) =>
        message.parts.length === 0 ||
        !message.parts.every((part) => isToolPart(part) && !partRenderers[part.dataKind] && !pairing.has(part)),
    );
    // A message from the same sender in the same turn continues the one above, under its label.
    const labelledBy = new Map<string, string>();
    drawn.forEach((message, i) => {
      const prev = drawn[i - 1];
      const continues = prev && prev.role === message.role && message.taskId && prev.taskId === message.taskId;
      labelledBy.set(message.id, continues ? labelledBy.get(prev.id)! : message.id);
    });
    return { groups: groupByCheckpoint(drawn, byMessage), toolPairing: pairing, approvals: folded.approvals, labelledBy };
  }, [messages, checkpointByMessage, isLive, partRenderers, awaitingCalls]);
  // Read from the drawn messages: a merged tool run keeps only its first message's id.
  const lastMessageByTask = useMemo(() => {
    const last = new Map<string, string>();
    for (const message of groups.flatMap((group) => group.messages)) {
      // An agent message anchors the bell over the user's answer to it.
      if (message.taskId && (message.role === "agent" || !last.has(message.taskId))) last.set(message.taskId, message.id);
    }
    return last;
  }, [groups]);
  const bottomRef = useRef<HTMLDivElement>(null);
  /** The box that scrolls, which is this component's own — see the observer below. */
  const scrollRef = useRef<HTMLDivElement>(null);
  const { returned, show: showRecap, collapsed: recapCollapsed, toggle: toggleRecap } = useAwayRecap({ recap, sentCount, target: recapTarget ?? scrollRef, onAway });
  // 0 for overlay scrollbars, the bar's width for classic ones; `scrollbarGutter: stable` keeps it fixed.
  const [gutter, setGutter] = useState(0);
  useLayoutEffect(() => {
    const el = scrollRef.current;
    if (el) setGutter(el.offsetWidth - el.clientWidth);
  });
  const [isAtBottom, setAtBottom] = useState(true);
  /** How far short of the end still counts as being at it. */
  const AT_BOTTOM_SLACK = 32;
  /*
   * The same fact as `isAtBottom`, readable from a listener.
   *
   * The observers below run outside React's render, so they cannot see the state — a
   * closure over it would hold whatever was true when the effect was set up.
   */
  const pinnedRef = useRef(true);
  const footInsetRef = useRef(footInset);
  useLayoutEffect(() => {
    footInsetRef.current = footInset;
  }, [footInset]);

  /*
   * A return to the foot the reader asked for, still travelling.
   *
   * A smooth scroll passes through every position between where they were and the
   * foot, and each one fires the scroll listener. Read as ordinary scrolling, those
   * intermediate positions say the reader is nowhere near the bottom and unset the
   * pin — which cancels the very journey they requested, and leaves the button back
   * on screen if the animation lands short. So a requested return owns the pin until
   * it arrives, or until the reader takes the scroll back with a gesture of their own.
   */
  const returningRef = useRef(false);

  /*
   * Following the stream, but only when the reader is already at the foot.
   *
   * This transcript is not its own scroll container — it could only become one by
   * being given a height, and the only height available is a guess at the shell's
   * chrome. So the page scrolls and the composer is pinned by the panel around this
   * component.
   *
   * Which leaves following. Doing it unconditionally is right at the bottom and wrong
   * the moment the reader scrolls up to re-read something: yanking them back down
   * mid-sentence is the most irritating thing a conversation view can do. So it is conditional on a
   * sentinel at the foot being in view, and when it is not, a button appears that takes
   * them back.
   */
  /*
   * Whether the reader is at the foot, measured from the scroll position.
   *
   * This was an IntersectionObserver watching a one-pixel sentinel, and it was never
   * reliable: scrolled hard to the end, the sentinel would sometimes not report as
   * intersecting at all, so the button stayed on screen telling a reader already at the
   * bottom to go there. Sub-pixel layout and a sentinel with no height is too fine an
   * edge to ask that question on.
   *
   * The scroll position answers it directly and cannot disagree with itself. The
   * tolerance is what a reader means by "at the bottom" — a line or so short still
   * counts, and without it the button flickers on the last pixel of a smooth scroll.
   */
  useEffect(() => {
    const box = scrollRef.current;
    if (!box) return;
    const atBottom = () =>
      box.scrollHeight - box.scrollTop - box.clientHeight <= AT_BOTTOM_SLACK;
    /*
     * Growth moves the foot away without anybody scrolling. A scroll event arriving
     * mid-growth read that as the reader having left and unset the pin the observer
     * below needs to close the gap — so the button came back, and stayed.
     */
    let lastTop = box.scrollTop;
    const measure = () => {
      const now = atBottom();
      const movedUp = box.scrollTop < lastTop;
      lastTop = box.scrollTop;
      if (returningRef.current) {
        if (!now) return;
        returningRef.current = false;
      }
      // Short of the foot without having scrolled up is growth, not the reader leaving.
      if (pinnedRef.current && !now && !movedUp) return;
      pinnedRef.current = now;
      setAtBottom(now);
    };
    /*
     * The reader's own gesture ends a requested return, whatever it was doing.
     *
     * Without this a return that never arrives — a conversation still growing as fast
     * as the scroll closes on it — would hold the pin forever and the reader could not
     * scroll away. These are the gestures that mean "I am steering now"; a programmatic
     * scroll fires none of them.
     */
    const release = () => {
      returningRef.current = false;
    };
    measure();
    box.addEventListener("scroll", measure, { passive: true });
    box.addEventListener("wheel", release, { passive: true });
    box.addEventListener("touchstart", release, { passive: true });
    box.addEventListener("keydown", release);
    /*
     * A conversation that grows keeps the reader at the foot if that is where they were.
     *
     * Content arrives after layout — a code block, an image, a message still streaming
     * — and each time it does the foot moves further down without anybody scrolling.
     * Measuring alone reported the reader as having left a conversation they had not
     * moved in, and offered them a button back to where they already thought they were.
     *
     * So growth re-pins rather than re-measuring. Only while they were at the foot: a
     * reader who has scrolled up to re-read something is left exactly where they are,
     * which is the whole reason this is conditional.
     */
    const resize = new ResizeObserver(() => {
      if (pinnedRef.current) box.scrollTop = box.scrollHeight;
      else measure();
    });
    resize.observe(box);
    // The content, not only the box: the box's own size rarely changes, and it is the
    // conversation inside it that grows.
    if (box.firstElementChild) resize.observe(box.firstElementChild);
    // Opening an item stops following the foot. It scrolls to show the item, or to the foot when the reader was there, but never past the item's top.
    let reveal: ResizeObserver | undefined;
    let revealTimer: number | undefined;
    const expand = (event: MouseEvent) => {
      const target = event.target as Element;
      // A click anywhere on a closed tool row's tile opens it too.
      const toggle =
        target.closest("button[aria-expanded='false'], button[aria-label='Expand all']") ??
        (target.closest("[data-row-details]") ? null : target.closest("[data-tile-toggle]")?.querySelector(":scope > button[aria-expanded='false']"));
      const item = toggle?.closest(EXPANDABLE_ITEM);
      if (!item) return;
      const wasAtBottom = atBottom();
      pinnedRef.current = false;
      returningRef.current = false;
      reveal?.disconnect();
      window.clearTimeout(revealTimer);
      const fit = () => {
        const view = box.getBoundingClientRect();
        const rect = item.getBoundingClientRect();
        // The queue floats over the foot, so the visible bottom sits above it.
        const bottom = view.bottom - footInsetRef.current;
        const toShow = wasAtBottom ? box.scrollHeight - box.clientHeight - box.scrollTop : rect.bottom - bottom + REVEAL_GAP;
        const by = Math.min(toShow, rect.top - view.top - REVEAL_GAP);
        if (by > 0) box.scrollTop += by;
      };
      const observer = new ResizeObserver(fit);
      observer.observe(item);
      reveal = observer;
      revealTimer = window.setTimeout(() => observer.disconnect(), 400);
    };
    box.addEventListener("click", expand, true);
    return () => {
      box.removeEventListener("click", expand, true);
      reveal?.disconnect();
      window.clearTimeout(revealTimer);
      box.removeEventListener("scroll", measure);
      box.removeEventListener("wheel", release);
      box.removeEventListener("touchstart", release);
      box.removeEventListener("keydown", release);
      resize.disconnect();
    };
    // Re-run once the transcript is on screen: on the first render this component is a
    // loading skeleton and the ref is null, so a mount-only effect attached nothing at
    // all and the button never appeared.
  }, [conversation.isLoadingHistory, conversation.historyError]);

  /*
   * A conversation opens at its end, whatever the reader was doing a moment ago.
   *
   * Following is conditional on being at the foot, which is right for every later
   * message and wrong for the first paint: the transcript arrives scrolled to the top,
   * so the condition is already false by the time it could be consulted, and a reader
   * opening a long conversation landed at its beginning with a button inviting them to
   * the part they wanted. Anchoring once, unconditionally, is what a conversation view does.
   */
  const hasAnchored = useRef(false);
  useEffect(() => {
    const box = scrollRef.current;
    if (!box || hasAnchored.current || conversation.messages.length === 0) return;
    hasAnchored.current = true;
    box.scrollTop = box.scrollHeight;
    pinnedRef.current = true;
    setAtBottom(true);
  }, [conversation.messages.length]);

  // The reader's own send, retry or answer jumps to the foot and re-pins, wherever they were.
  const [answeredCount, setAnsweredCount] = useState(0);
  const jumps = sentCount + answeredCount;
  const act = <T,>(run: (value: T) => Promise<void>) => (value: T) => {
    setAnsweredCount((count) => count + 1);
    void run(value);
  };
  useLayoutEffect(() => {
    const box = scrollRef.current;
    if (!box || !jumps) return;
    box.scrollTop = box.scrollHeight;
    returningRef.current = false;
    pinnedRef.current = true;
    setAtBottom(true);
  }, [jumps]);

  useEffect(() => {
    // Scrolling the box itself rather than asking a sentinel to bring itself into
    // view: `scrollIntoView` walks up to whichever ancestor it decides is scrollable
    // and can move the page instead of the transcript.
    if (isAtBottom && scrollRef.current) {
      scrollRef.current.scrollTop = scrollRef.current.scrollHeight;
    }
    // `isAtBottom` is deliberately not a dependency: it changes as a *result* of
    // scrolling, and reacting to it would scroll again the instant the reader reached
    // the bottom by hand.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [conversation.messages, conversation.turnPhase]);

  function scrollToLatest() {
    const box = scrollRef.current;
    if (!box) return;
    /*
     * Said before it is done, because the reader has already said it.
     *
     * Waiting for the scroll listener to notice leaves the button on screen
     * for the length of a smooth scroll, over a conversation that is
     * visibly travelling to where the button would take it — and if the
     * animation lands a fraction short, it stays. The listener still has
     * the last word: scroll away again and it comes straight back.
     */
    returningRef.current = true;
    pinnedRef.current = true;
    setAtBottom(true);
    /*
     * The foot is a moving target, so the pin is what actually arrives.
     *
     * `scrollHeight` is read once, here, and a message that lands while the
     * animation is running puts the real foot further down than the target
     * — measured at 45px short on both engines, which is more than the
     * tolerance, so the button came back. The pin above is what closes that:
     * the resize observer re-pins on every growth, so the journey ends at
     * whatever the foot has become rather than where it was when asked.
     */
    box.scrollTo({ top: box.scrollHeight, behavior: "smooth" });
  }
  usePageShortcuts({ latest: scrollToLatest });
  const bindings = useShortcutBindings();

  // Both fill the panel like the transcript does, or the composer jumps up while they show.
  if ((isLoading || conversation.isLoadingHistory) && !isStarting) {
    return (
      <div data-testid="conversation-loading" css={{ flex: 1, minHeight: 0 }}>
        <Skeleton active paragraph={{ rows: 4 }} />
      </div>
    );
  }

  if (conversation.historyError) {
    return (
      <div css={{ flex: 1, minHeight: 0 }}>
        <Alert
          type="error"
          showIcon
          data-testid="conversation-history-error"
          title="Could not load this conversation"
          description={conversation.historyError.message}
        />
      </div>
    );
  }

  // A starting conversation reads as sent, like any other send, before its turn exists.
  const statusLabel = PHASE_LABEL[conversation.turnPhase] ?? (isStarting ? PHASE_LABEL.sending : undefined) ?? (returned && recapPending ? "Recapping…" : undefined);

  return (
    <div
      ref={scrollRef}
      /*
       * The transcript scrolls, not the page.
       *
       * It was the surface around it that owned this, which left every surface
       * mounting a transcript to arrange its own scrolling — and the shared
       * conversation, which never did, could not follow a turn to the bottom at all.
       * Owning it here means the box, the sentinel that decides whether the reader is
       * at the foot of it, and the button that takes them back are one thing.
       */
      css={{
        position: "relative",
        flex: 1,
        minHeight: 0,
        overflowY: "auto",
        // Clear of the messages, which run to the right edge — the reader's own align
        // that way, so an unpadded bar sits on top of them.
        // Pulled into the gutter so the messages sit as far from the toggle as the left
        // side does; a classic bar gets a little air on both sides instead.
        scrollbarGutter: "stable",
        paddingInlineEnd: gutter ? theme.space(1) : 10,
        marginInlineEnd: gutter ? 0 : -10,
        ...scrollbarStyles(theme),
      }}
    >
    <div
      data-testid="conversation-transcript"
      css={{
        display: "grid",
        // Not `auto`, which grows to the widest table and scrolls the whole transcript sideways.
        gridTemplateColumns: "minmax(0, 1fr)",
        // Replies have no card, so the space between messages is what separates turns.
        gap: theme.space(6),
        /*
         * Messages sit at the *bottom* of the space, not the top.
         *
         * The transcript is the part of the panel that grows, so a short conversation
         * left its two or three messages at the top with a band of empty space between
         * the last thing said and the box used to reply — the two furthest apart when
         * they are most closely related. Growing downward from the foot is what every
         * conversation does, and it also means a new message appears next to the
         * composer rather than a screen away from it.
         *
         * `min-height: 100%` so this fills the scroll container it is inside: without
         * it the grid is only as tall as its rows and there is nothing to align within.
         */
        alignContent: "end",
        minHeight: "100%",
        // Room under the last message for whatever floats over the foot.
        paddingBlockEnd: footInset || undefined,
      }}
    >
      {messages.length === 0 ? (
        <Empty
          data-testid="conversation-empty"
          description="No messages yet. Ask the agent something."
        />
      ) : (
        /*
         * One flat run of children, each keyed by what it *is* — a message by its id, a
         * line by its checkpoint's.
         *
         * Not a fragment per group keyed by its first message: the grouping changes
         * when the saved boundaries land, so two groups becoming one retired a key and
         * React unmounted and remounted the messages under it. Every rendered mermaid
         * diagram flashed back to its loading state each time the checkpoint list
         * resolved or the reader saved a boundary, because that component holds its
         * render in local state.
         */
        groups.flatMap((group, index) => {
          // TODO: add day separators here once the backend sends a sent time per message (#3746; UI work in 432c174).
          const drawn: ReactNode[] = group.messages.map((message) => {
            const taskId = message.taskId;
            const lastInTask = taskId ? lastMessageByTask.get(taskId) : undefined;
            const isLabelled = labelledBy.get(message.id) === message.id;
            return (
              <ConversationMessageItem
                key={message.id}
                message={message}
                conversationId={conversationId}
                isCheckpointed={Boolean(group.checkpointId)}
                isContinuation={!isLabelled}
                toolPairing={toolPairing}
                approvals={approvals}
                // On the label of the turn's last run of messages.
                onManagePush={
                  taskId && isLabelled && lastInTask && labelledBy.get(lastInTask) === message.id && onManageTaskPush
                    ? () => onManageTaskPush(taskId)
                    : undefined
                }
              />
            );
          });
          const checkpointId = group.checkpointId;
          if (checkpointId) {
            drawn.push(
              <div
                key={`checkpoint-${checkpointId}`}
                css={{
                  // The extra room the line needs, split either side of it. Not on the
                  // last group: a line against the composer would be dividing the
                  // conversation from the box used to continue it.
                  marginBlockStart: theme.space(CHECKPOINT_GAP),
                  marginBlockEnd:
                    index === groups.length - 1 ? 0 : theme.space(CHECKPOINT_GAP_BELOW),
                }}
              >
                <CheckpointDivider
                  checkpointId={checkpointId}
                  checkpoint={checkpointsById?.get(checkpointId)}
                  onOpen={onOpenCheckpoint && (() => onOpenCheckpoint(checkpointId))}
                  onFork={onFork && (() => onFork(checkpointId))}
                  onRename={onRenameCheckpoint && (() => onRenameCheckpoint(checkpointId))}
                  onDelete={onDeleteCheckpoint && (() => onDeleteCheckpoint(checkpointId))}
                />
              </div>,
            );
          }
          return drawn;
        })
      )}

      {showRecap && recap ? <RecapCard recap={recap} startedAt={startedAt} collapsed={recapCollapsed} onToggle={toggleRecap} /> : null}
      {conversation.pendingQuestion && readOnly ? (
        <Alert
          type="info"
          showIcon
          data-testid="conversation-awaiting-owner"
          title="Waiting for the conversation owner to respond"
        />
      ) : conversation.pendingQuestion ? (
        /*
         * The conversation is holding a question, and that has to be said.
         *
         * Rendered as something answerable rather than as a notice. Raw tool JSON
         * and fallback prose are removed at the client boundary, leaving this as
         * the one representation. `info` and deliberately not `error`: nothing
         * went wrong. The agent called a tool that asks the reader something and
         * its turn parked in `input_required`, a state the controller keeps
         * non-terminal on purpose. Colouring it red would be a visible lie.
         */
        <PendingFrame request={conversation.pendingQuestion}>
          <AskUserPrompt
            request={conversation.pendingQuestion}
            isBusy={conversation.phase === "streaming"}
            onAnswer={act(conversation.answerQuestion)}
            onToolApproval={act(conversation.answerToolApproval)}
            onUrlElicitation={act(conversation.answerUrlElicitation)}
            onDismiss={() => void conversation.dismissQuestion()}
            onAnswered={onAnswered}
          />
        </PendingFrame>
      ) : null}

      {/* Below the prompt, so the record that replaces the prompt lands in its place. */}
      {statusLabel ? (
        <Tag
          data-testid="conversation-status"
          data-state={conversation.turnState}
          data-phase={conversation.turnPhase}
          css={{ justifySelf: "start" }}
        >
          {statusLabel}
        </Tag>
      ) : null}

      {conversation.turnError && !conversation.pendingQuestion ? (
        mayNeedRecovery(conversation.turnError) && onRecover && !readOnly ? (
          <Alert
            type="error"
            showIcon
            data-testid="conversation-turn-error"
            title="The agent's runtime may have crashed"
            description={isSendNotAccepted(conversation.turnError)
              ? "The runtime kept refusing this message. Recover restores a crashed runtime from its last snapshot and leaves a running one alone. Then retry the message."
              : `The conversation refused this message: ${conversation.turnError.message}. If an earlier turn is still running, wait and retry. If the runtime crashed, Recover restores it from its last snapshot and leaves a running one alone.`}
            action={
              <span css={{ display: "flex", gap: 8 }}>
                <Button size="small" type="primary" loading={isRecovering} onClick={onRecover}>
                  Recover
                </Button>
                <Button size="small" disabled={isRecovering} onClick={act(conversation.retry)}>
                  {retryLabel}
                </Button>
              </span>
            }
          />
        ) : (
          <Alert
            type="error"
            showIcon
            data-testid="conversation-turn-error"
            title="The agent could not finish this turn"
            description={conversation.turnError.message}
            action={!readOnly && (
              <Button size="small" onClick={act(conversation.retry)}>
                {retryLabel}
              </Button>
            )}
          />
        )
      ) : null}

      {/*
        The scroll target, and nothing more than that now.

        It used to be 112px tall, and had to be: the composer was `position: sticky;
        bottom: 0` inside the same scrolling column, so it floated over the foot of the
        conversation and the last message landed underneath it. The clearance had to sit
        between the conversation and the scroll target, because padding after this
        element scrolls away with it and changes nothing.

        The panel now gives the transcript its own scroll box with the composer below it
        rather than over it, so there is nothing left to clear — and the reserved space
        became exactly what a reader sees as a gap between the last answer and the box
        they reply in. A sentinel still has to exist for the scroll effect to aim at.
      */}
      <div ref={bottomRef} />

    </div>

      {/*
        Anchored to the foot of the transcript, which is what scrolls.

        It was `position: fixed` against the viewport, from when the page was the scroll
        container — so it floated at a measured distance from the bottom of the window
        and had no relationship to the box it belonged to. Sticky inside the scroll box
        keeps it over the conversation on every surface, including a shared one whose
        page is a different shape.
      */}
        <div
          // Stays mounted so it can fade; hidden, it takes no clicks or focus.
          aria-hidden={isAtBottom || undefined}
          css={{
            opacity: isAtBottom ? 0 : 1,
            visibility: isAtBottom ? "hidden" : "visible",
            pointerEvents: isAtBottom ? "none" : undefined,
            transition: "opacity 100ms linear, visibility 100ms linear",
            position: "sticky",
            bottom: `calc(${theme.space(3)} + ${footInset}px)`,
            display: "flex",
            justifyContent: "center",
            // No height of its own, so it does not add a row to the bottom of the
            // conversation while it is visible and take one away when it is not.
            height: 0,
            zIndex: 5,
          }}
        >
          {/* Closed when hidden: the button stays mounted, so no mouseleave would close it. */}
          <Tooltip title={withKeys("Scroll to bottom", bindings.latest)} open={isAtBottom ? false : undefined}>
            <Button
              shape="circle"
              data-testid="conversation-scroll-bottom"
              aria-label="Scroll to bottom"
              icon={<ChevronDown size={15} />}
              onClick={(event) => {
                scrollToLatest();
                // The button hides, so focus leaves it for the caller's target or nowhere.
                event.currentTarget.blur();
                onScrolledToLatest?.();
              }}
              css={{
                transform: "translateY(-100%)",
                boxShadow: `0 6px 18px -6px ${theme.color.bg}`,
                /*
                 * Purple rather than the default grey: it floats over the conversation
                 * rather than sitting in a row of controls, so its edge is the only
                 * thing separating it from whatever is behind it.
                 *
                 * The edge is a diluted brand purple, not the whole of it: at full
                 * strength it read as a control demanding to be used, over a
                 * conversation somebody is trying to read. There is no token between
                 * `primaryText` and the surface, so it is mixed here — the same purple,
                 * a fraction of it.
                 *
                 * Through `&.ant-btn`, because antd's own default-variant rule is more
                 * specific than the emitted class and wins a plain declaration.
                 */
                "&.ant-btn": {
                  color: theme.color.primaryText,
                  borderWidth: 2,
                  // A soft purple halo outside the ring makes it stand out without crowding the chevron.
                  boxShadow: `0 0 0 4px color-mix(in srgb, ${theme.color.primaryText} 22%, transparent), 0 6px 18px -6px ${theme.color.bg}`,
                  borderColor: `color-mix(in srgb, ${theme.color.primaryText} 60%, transparent)`,
                  transition: "none",
                },
                // A purple wash, with hover at half the press. The variant class outranks antd's own hover rule.
                "&.ant-btn.ant-btn-variant-outlined:not(:disabled):hover, &.ant-btn.ant-btn-variant-outlined:not(:disabled):focus-visible":
                  {
                    color: theme.color.primaryText,
                    borderColor: theme.color.primaryText,
                    background: `color-mix(in srgb, ${theme.color.primary} 14%, ${theme.color.bgElevated})`,
                  },
                "&.ant-btn.ant-btn-variant-outlined:not(:disabled):active": {
                  color: theme.color.primaryText,
                  borderColor: theme.color.primaryText,
                  background: `color-mix(in srgb, ${theme.color.primary} 28%, ${theme.color.bgElevated})`,
                },
              }}
            />
          </Tooltip>
        </div>
    </div>
  );
}
