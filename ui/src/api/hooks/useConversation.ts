/**
 * Conversation state for one agent instance.
 *
 * The transport is reached through the `ConversationClient` port, so this hook — and
 * everything that renders from it — is unchanged when the real A2A client
 * replaces the mock, or when A2A's own version moves under it. That port is what
 * absorbed conversation moving from REST to gRPC-Web: nothing here changed for it except
 * the address, which is now an instance rather than a session.
 *
 * Everything here is stamped with the conversation it belongs to and then
 * *derived* for the one currently being viewed, rather than cleared by an effect
 * when that changes. Clearing after the fact means a render happens first, so
 * switching conversations would flash the previous one's messages under the new
 * one's heading — and an in-flight turn could land in the wrong transcript.
 *
 * ## The reader's own message is this hook's to show
 *
 * It used to wait to be told. `run()` set the turn going and then reacted only to
 * events from the server, so the reader's words appeared only if something echoed
 * them back — and the A2A gateway does not. Measured against the cluster on
 * 2026-08-24: a completed turn emits a `WORKING` frame and a `COMPLETED` frame and
 * no message frame at all, while `ListTasks` afterwards holds the user's message
 * and nothing else. So the words existed on the server and never on the page,
 * until a reload read them back out of history. That is exactly the reported
 * symptom, and it is why the message is appended here, at the moment of sending.
 *
 * It is appended under an id this hook mints and hands to the transport, so
 * whatever comes back for it — an echo from a gateway that does echo, or the same
 * message read out of history later — carries that id and *replaces* it rather
 * than arriving beside it. Optimism without a stable key is how a transcript ends
 * up showing everything twice.
 *
 * ## The turn is a state machine, and it lives next door
 *
 * See `api/conversation/turnMachine.ts`. What matters here is that this file no longer
 * assigns a turn state from four different branches of an event loop, which is how
 * a cancelled turn could be overwritten by a `working` frame that was already in
 * flight when the reader pressed stop.
 */

import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { getConversationClient } from "../conversation";
import { runtimeConfig } from "../runtimeConfig";
import { randomId } from "../randomId";
import { conversationKey } from "../conversation/types";
import { LinkFile, mediaTypeOf } from "../conversation/attachments";
import {
  IDLE_TURN,
  isActive,
  nextTurn,
  turnStateOf,
  type ConversationTurnPhase,
  type TurnEvent,
  type TurnState,
} from "../conversation/turnMachine";
import {
  askUserAnswer,
  answerText,
  toolApprovalAnswer,
  toolApprovalText,
  urlElicitationAnswer,
  urlElicitationText,
  type PendingRequest,
  type ToolApprovalDecision,
  type URLElicitationAction,
} from "../conversation/hitl";
import type {
  ConversationRef,
  ConversationMessage,
  ConversationPart,
  ConversationTurnState,
} from "../conversation/types";

/** What the conversation is doing, from the UI's point of view. */
export type ConversationPhase = "idle" | "streaming";

export interface ConversationController {
  messages: ConversationMessage[];
  /** First load of the transcript, before anything is on screen. */
  isLoadingHistory: boolean;
  /** The transcript could not be loaded at all. */
  historyError?: Error;
  /**
   * Re-reads the transcript and merges anything new into it.
   *
   * For a conversation that two people can write to: a share link that allows replies
   * means the other side's messages arrive with nothing on this side asking for them,
   * and until something does, the page shows a conversation that has moved on without
   * it. Merged rather than assigned, so a read landing while this reader is part-way
   * through their own turn cannot take their message off the screen.
   *
   * Deliberately not the effect that loads the transcript on mount. That one aborts
   * whatever the shared controller is doing, which is right when the conversation
   * changes underneath it and fatal if it runs while a send is in flight — the message
   * is abandoned and nothing says so. This owns a controller of its own and touches
   * nothing else.
   */
  refreshTranscript: () => Promise<void>;
  /** The last turn failed. Cleared when a new turn starts. */
  turnError?: Error;
  /** Lifecycle of the turn in flight, or of the last one to finish. */
  turnState: ConversationTurnState | "idle";
  /**
   * The same turn in the UI's own vocabulary, which draws two distinctions A2A
   * does not: waiting for a first frame is not the same as watching an answer
   * arrive, and the difference between them is a page that looks stalled and a
   * page that looks alive.
   */
  turnPhase: ConversationTurnPhase;
  /** The answer is in and the runtime is still writing a recap of the conversation. */
  recapping?: boolean;
  phase: ConversationPhase;
  /**
   * The turn the agent parked to ask the reader something, if there is one.
   *
   * Not a turn state: it outlives the turn that created it and survives a reload,
   * because the *task* is what stays non-terminal. While it is set the controller
   * refuses every message, so a page that does not show it leaves the reader
   * turned away for a reason nothing on screen explains.
   */
  pendingQuestion?: PendingRequest;
  send: (text: string, files?: readonly File[]) => Promise<void>;
  /**
   * Sends a queued message and reports server acceptance as soon as its task is named.
   * A resend with the same `messageId` is deduped by the gateway if an earlier attempt landed.
   */
  sendQueued: (text: string, files?: readonly File[], onAccepted?: () => void, messageId?: string) => Promise<boolean>;
  cancel: () => Promise<void>;
  /**
   * Gives up a pending question without answering it.
   *
   * Not the only way out any more — `answerQuestion` below is the other, and is
   * the one a reader normally wants. This stays because abandoning is a real
   * intention: the question may no longer be worth answering, and until one of
   * the two happens the conversation accepts nothing else.
   */
  dismissQuestion: () => Promise<void>;
  /**
   * Answers the question the conversation is holding.
   *
   * One entry per question, in the order they were asked — the runtime pairs them
   * positionally. Each is an array because a question may accept several choices;
   * one that did not still gets an array of one.
   */
  answerQuestion: (answers: readonly string[][]) => Promise<void>;
  /** Approves or rejects every tool invocation in the pending request. */
  answerToolApproval: (decisions: readonly ToolApprovalDecision[]) => Promise<void>;
  /** Answers the pending URL elicitation: accept means the reader finished at the link. */
  answerUrlElicitation: (action: URLElicitationAction) => Promise<void>;
  /** Re-sends the message whose turn failed. */
  retry: () => Promise<void>;
  /** The failed turn has nothing to resend, so Retry only clears it and should read "Dismiss". */
  retryDismisses?: boolean;
  /** Clears a failed turn without resending its message. */
  dismissFailure: () => void;
}

/**
 * The loaded transcript, tagged with whose it is.
 *
 * Tagged by the conversation's *key* rather than by the ref object, because the
 * ref is rebuilt on every render from route params — two structurally equal refs
 * are different objects, and comparing them by identity would discard the
 * transcript on every render.
 */
type Transcript =
  | { key: string; messages: ConversationMessage[] }
  | { key: string; error: Error };

interface ConversationSend {
  text: string;
  files?: readonly File[];
  hitl?: Record<string, unknown>;
  displayParts?: ConversationPart[];
  /** Follows this running task as the turn in flight; nothing is sent. */
  attachTo?: string;
}

type ParkedRequest = { key: string; request: PendingRequest };

const NO_MESSAGES: ConversationMessage[] = [];

export function useConversation(conversation: ConversationRef | undefined): ConversationController {
  // The key, not the ref, is what everything below is stamped with and what every
  // dependency list watches — see `Transcript`.
  const key = conversation ? conversationKey(conversation) : undefined;

  const [transcript, setTranscript] = useState<Transcript | null>(null);
  const [turn, setTurn] = useState<TurnState>(IDLE_TURN);
  /*
   * The question the conversation is holding, tagged with whose it is.
   *
   * Separate from the turn because it is not one: the turn that asked has ended,
   * and what remains is a task the controller will not let anything past. It is
   * learned from the history read, from a turn that parks while the page watches,
   * and from a refused send — three routes to the same fact, because a reader can
   * arrive at a parked conversation by any of them.
   */
  const [pending, setPending] = useState<ParkedRequest | null>(
    null,
  );
  const [isDismissing, setDismissing] = useState(false);
  // The conversation whose failed turn has nothing Retry could resend.
  const [nothingToRetry, setNothingToRetry] = useState<string | null>(null);
  // Read from a click handler, outside any render — the same reason `taskRef` is a
  // ref rather than the machine's own copy of the task id.
  const pendingRef = useRef<ParkedRequest | null>(pending);
  useEffect(() => {
    pendingRef.current = pending;
  });

  // Refs, not state: cancelling and cleanup read these outside a render, and a
  // stale closure over them would abort the wrong turn.
  const abortRef = useRef<AbortController | null>(null);
  const lastSentRef = useRef<{
    key: string;
    send: ConversationSend;
    answering: ParkedRequest | null;
    messageId: string;
  } | null>(null);
  /*
   * The task the turn in flight is filed under, for cancelling it.
   *
   * A ref and not part of the machine's state, even though the machine carries it
   * too: `cancel` runs from a click handler, outside any render, and reading it
   * from state there would give it whatever the last render happened to see. The
   * machine's copy is what the UI renders from; this is what the RPC is addressed
   * with, and both are written from the same event.
   */
  const taskRef = useRef<string | undefined>(undefined);
  // Set by the turn in flight; tells its stream to cancel the task once it is named.
  const cancelWhenNamedRef = useRef<(() => void) | null>(null);
  const latestRunRef = useRef<object | null>(null);
  // The transcript on screen, read by a run after it ends, outside any render.
  const messagesRef = useRef<ConversationMessage[]>(NO_MESSAGES);

  // Abort an in-flight turn when the page goes away, so a stream cannot set
  // state on an unmounted component.
  useEffect(() => () => abortRef.current?.abort(), []);

  const run = useCallback(
    async (
      send: ConversationSend,
      answering = pendingRef.current?.key === key ? pendingRef.current : null,
      messageId = randomId(),
      onAccepted?: () => void,
    ): Promise<boolean> => {
      const { text, hitl, displayParts, files, attachTo } = send;
      if (!conversation || !key || (!text.trim() && !files?.length && !attachTo)) return false;

      const controller = new AbortController();
      abortRef.current = controller;
      // A re-attach is recorded too, so Retry re-attaches to that task rather than resending an older message.
      lastSentRef.current = { key, send, answering, messageId };

      /*
       * Every event goes through the machine, and only through the machine.
       *
       * Guarded on the key so a turn that outlives a conversation switch cannot
       * write progress into the transcript the reader is now looking at. The
       * guard is inside the dispatcher rather than at each call site because
       * there are six of them and one missing check is a bug nobody sees.
       */
      const owner = {};
      latestRunRef.current = owner;
      // A run that a newer one has replaced, still closing its stream, must not move the new turn.
      const dispatch = (event: TurnEvent) => {
        if (latestRunRef.current !== owner) return;
        setTurn((current) => (current.key === key ? nextTurn(current, event) : current));
      };

      /*
       * The question this message answers, if the conversation is holding one.
       *
       * Cleared optimistically: a turn that resumes is no longer parked, and leaving
       * the notice up while the agent works on the answer would tell the reader they
       * still owe one. If the send is refused the question is still there, and the
       * refusal path below reads it back rather than guessing.
       */
      if (answering) setPending(null);

      // From idle rather than from whatever the last turn ended as: `start` is the
      // machine's only reset, and beginning it anywhere else would carry the
      // previous turn's error into the retry that was meant to clear it.
      taskRef.current = attachTo;
      // Per run, so a stop pressed on an earlier turn cannot reach a later one.
      let cancelWhenNamed = false;
      // Stop before the task is named also ends re-sending: an attempt the gateway
      // refused was not accepted, and a later accepted one would run a stopped turn.
      const stopResending = new AbortController();
      cancelWhenNamedRef.current = () => {
        cancelWhenNamed = true;
        stopResending.abort();
      };
      setTurn(nextTurn(IDLE_TURN, { type: "start", key }));
      setNothingToRetry(null);
      if (!attachTo) setTranscript((current) =>
        appendLocal(current, key, {
          id: messageId,
          role: "user",
          // An answer belongs to the task it resumes.
          taskId: answering?.request.taskId,
          // HITL decisions still carry fallback prose on the wire, but the transcript
          // renders the structured decision instead of showing protocol text as if it
          // were a new conversation message.
          parts: displayParts ?? [
            ...(text ? [{ kind: "text" as const, text }] : []),
            // A link's URL is already in the text; it gets no chip.
            ...(files ?? []).filter((file) => !(file instanceof LinkFile)).map(
              (file): ConversationPart => ({
                kind: "file",
                name: file.name,
                mediaType: mediaTypeOf(file),
                size: file.size,
                blob: file,
              }),
            ),
          ],
          createdAt: new Date().toISOString(),
        }),
      );

      // The deployment configures how long a stream may go QUIET, not how long
      // an answer may take, so the timer resets on every event rather than
      // capping the turn's total duration. Without it a stream that stops
      // emitting leaves the turn spinning forever.
      /*
       * Whether the turn failed without the server ever taking the message.
       *
       * A message refused outright — the commonest reason being a question already
       * pending — was never accepted by anything, so leaving the reader's optimistic
       * copy on screen would claim a turn that does not exist and vanish on the next
       * reload. It is taken back off, and the failure says why. A turn that fails
       * *after* starting is a different thing and keeps its message: it happened.
       */
      let refused = false;
      // Whether this run's stream named its task; `taskRef` is shared across runs.
      let named = Boolean(attachTo);
      // The task itself failed on the server, as opposed to the stream to it breaking.
      let serverFailed = false;

      const { streamTimeoutMs } = runtimeConfig();
      let idleTimer: ReturnType<typeof setTimeout> | undefined;
      let timedOut = false;
      const awaitNextEvent = () => {
        clearTimeout(idleTimer);
        idleTimer = setTimeout(() => {
          timedOut = true;
          controller.abort();
        }, streamTimeoutMs);
      };

      try {
        awaitNextEvent();

        for await (const event of getConversationClient().send({
          conversation,
          text,
          files,
          messageId,
          taskId: answering?.request.taskId,
          hitl,
          signal: controller.signal,
          stopResending: stopResending.signal,
          attachTo,
        })) {
          if (controller.signal.aborted) break;
          awaitNextEvent();

          // Stopped before the task had a name: drop everything until a frame
          // names it, then cancel it on the server and release the stream.
          if (cancelWhenNamed) {
            if (event.type === "status" && event.taskId) {
              if (!named) {
                named = true;
                onAccepted?.();
              }
              try {
                await getConversationClient().cancel(conversation, event.taskId);
              } catch {
                // Best effort, as in `cancel`.
              }
              controller.abort();
              break;
            }
            // The turn is already canceled, so a refusal is noted, not reported.
            if (event.type === "error") refused = true;
            continue;
          }

          switch (event.type) {
            case "message":
              setTranscript((current) =>
                withMessages(current, key, (messages) =>
                  upsert(messages, event.message),
                ),
              );
              dispatch({ type: "content" });
              break;
            case "delta":
              setTranscript((current) =>
                withMessages(current, key, (messages) =>
                  appendDelta(messages, event.messageId, event.text),
                ),
              );
              dispatch({ type: "content" });
              break;
            case "status":
              if (event.taskId) {
                taskRef.current = event.taskId;
                if (!named) {
                  named = true;
                  onAccepted?.();
                }
              }
              // A turn that parks leaves a question behind it. Recorded here rather
              // than derived from the turn's phase, because the turn ends and the
              // question does not.
              if (event.state === "input_required" && event.taskId) {
                const askedTaskId = event.taskId;
                const asked = event.awaiting ?? {
                  kind: "unknown" as const,
                  taskId: askedTaskId,
                };
                setPending({ key, request: asked });
              }
              if (event.state === "failed") serverFailed = true;
              dispatch({ type: "status", state: event.state, taskId: event.taskId });
              break;
            case "recapping":
              dispatch({ type: "recapping" });
              break;
            case "error":
              dispatch({ type: "error", error: event.error });
              refused = true;
              break;
          }
        }
      } catch (cause: unknown) {
        // A transport that throws rather than yielding an error event is still
        // a failed turn, not a crashed page.
        if (!controller.signal.aborted) {
          // A run stopped early does not own the turn, so its failure stays quiet.
          if (!cancelWhenNamed) dispatch({ type: "error", error: asError(cause) });
          refused = true;
        }
      } finally {
        clearTimeout(idleTimer);
        // Reported here rather than in the catch because aborting breaks the
        // loop without throwing, and a timeout is a failed turn either way —
        // distinct from a user-initiated stop, which is not a failure.
        if (timedOut && !cancelWhenNamed) {
          dispatch({
            type: "timeout",
            error: new Error(
              `The agent stopped responding after ${Math.round(streamTimeoutMs / 1000)}s.`,
            ),
          });
        }
        if (abortRef.current === controller) abortRef.current = null;
        // Nothing was ever filed under this message, so it is taken back off screen
        // — see `refused`. A status frame naming the task is how we know the
        // server started a turn.
        if (refused && !named) {
          setTranscript((current) =>
            withMessages(current, key, (messages) =>
              messages.filter((existing) => existing.id !== messageId),
            ),
          );
          // A refusal usually *is* a question still standing, and this turn may
          // have cleared the notice on its way in. Put back what the server says
          // rather than what this render assumed.
          if (answering)
            setPending((current) =>
              current && current.key !== key ? current : answering,
            );
        }
        // A stream that ended without saying how it went has still ended. The
        // machine leaves an already-finished turn alone, so this cannot overwrite
        // a failure or a cancellation that arrived first.
        if (!cancelWhenNamed) dispatch({ type: "settle" });
      }
      // Re-attaching to a task that failed would show the same failure, so Retry resends the message that started it.
      // With nothing to resend, Retry only clears the failure.
      if (attachTo && serverFailed) {
        const parts = messagesRef.current.find((message) => message.role === "user" && message.taskId === attachTo)?.parts ?? [];
        const startedText = parts.flatMap((part) => (part.kind === "text" ? [part.text] : [])).join("\n");
        const startedFiles = parts.flatMap((part) => {
          if (part.kind !== "file") return [];
          if (part.blob) return [new File([part.blob], part.name, { type: part.mediaType })];
          return part.url ? [new LinkFile(part.url)] : [];
        });
        if (startedText || startedFiles.length) {
          lastSentRef.current = { key, send: { text: startedText, files: startedFiles }, answering: null, messageId: randomId() };
        } else {
          lastSentRef.current = null;
          setNothingToRetry(key);
        }
      }
      return named;
    },
    // Keyed on the address, not the ref object — the ref is rebuilt every render,
    // and depending on it would rebuild `run` (and so the composer's handler) each
    // time. `conversation` is read through that same render's closure, which is
    // correct because a change of address changes the key with it.
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [key],
  );

  useEffect(() => {
    if (!conversation || !key) return;

    // A conversation switch mid-turn must not let the old turn keep writing.
    abortRef.current?.abort();
    abortRef.current = null;

    const controller = new AbortController();

    getConversationClient()
      .history(conversation, { signal: controller.signal })
      .then((history) => {
        if (controller.signal.aborted) return;
        // Merged rather than assigned. A read that lands *after* the reader has
        // already sent something — a slow history behind a fast composer — would
        // otherwise replace the transcript with the server's older copy and take
        // their message off the screen again, which is the very bug this file
        // exists to fix, arriving by a different door.
        setTranscript((current) => mergeHistory(current, key, history.messages));
        setPending(
          history.awaitingReply ? { key, request: history.awaitingReply } : null,
        );
        // Opened mid-reply: that turn is still in flight, so follow it rather than offer Send.
        // Batched with the transcript above, so no render shows a loaded, idle conversation.
        if (history.runningTaskId && !abortRef.current) void run({ text: "", attachTo: history.runningTaskId }, null);
      })
      .catch((cause: unknown) => {
        if (!controller.signal.aborted) {
          setTranscript({ key, error: asError(cause) });
        }
      });

    return () => controller.abort();
    // Keyed on the address rather than on the ref object, which is rebuilt every
    // render: depending on the object would re-read the transcript continuously.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [key]);

  const cancel = useCallback(async () => {
    const controller = abortRef.current;
    if (!controller) return;

    const taskId = taskRef.current;
    setTurn((current) => (current.key === key ? nextTurn(current, { type: "cancel" }) : current));

    // No task yet: the stream stays open until a frame names it, so the server can
    // be told. Aborting now would only disconnect, and the task would finish.
    if (!taskId) {
      cancelWhenNamedRef.current?.();
      cancelWhenNamedRef.current = null;
      abortRef.current = null;
      return;
    }

    controller.abort();
    abortRef.current = null;

    if (conversation && taskId) {
      // Best effort: the turn is already stopped locally, so a transport that
      // cannot confirm the cancellation must not resurface as a page error.
      try {
        await getConversationClient().cancel(conversation, taskId);
      } catch {
        // Intentionally ignored — see above.
      }
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [key]);

  /**
   * Gives up the question the conversation is holding.
   *
   * Unlike `cancel`, this is not best-effort: it is the *only* way out of a parked
   * turn, so a failure has to be reported rather than swallowed. The controller
   * makes that safe — `CancelTask` records the cancellation locally even when the
   * runtime has no record of the task, precisely so a conversation holding a
   * question can always be recovered — and the state is re-read afterwards rather
   * than assumed, because assuming it worked is how a page comes to offer a
   * composer that is still refused.
   */
  const dismissQuestion = useCallback(async () => {
    const parked = pendingRef.current;
    if (!conversation || !key || parked?.key !== key) return;

    setDismissing(true);
    setNothingToRetry(null);
    try {
      await getConversationClient().cancel(conversation, parked.request.taskId);
      const history = await getConversationClient().history(conversation);
      setTranscript((current) => mergeHistory(current, key, history.messages));
      setPending(
        history.awaitingReply ? { key, request: history.awaitingReply } : null,
      );
      setTurn((current) => (current.key === key ? IDLE_TURN : current));
    } catch (cause: unknown) {
      setTurn({ key, phase: "failed", error: asError(cause) });
    } finally {
      setDismissing(false);
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [key]);

  const mine = transcript?.key === key ? transcript : null;
  useEffect(() => {
    messagesRef.current = mine && "messages" in mine ? mine.messages : NO_MESSAGES;
  });
  const activeTurn = turn.key === key ? turn : IDLE_TURN;
  const myQuestion = pending?.key === key ? pending : null;

  const retry = useCallback(
    async () => {
      if (nothingToRetry === key) {
        setTurn((current) => (current.key === key && current.phase === "failed" ? IDLE_TURN : current));
        return;
      }
      const last = lastSentRef.current;
      if (!last || last.key !== key) return;
      await run(last.send, last.answering, last.answering ? last.messageId : undefined);
    },
    [key, nothingToRetry, run],
  );
  const send = useCallback(
    async (text: string, files?: readonly File[]) => { await run({ text, files }); },
    [run],
  );
  // Queued messages are never answers: a parked question is not resumed by them.
  const sendQueued = useCallback(
    async (text: string, files?: readonly File[], onAccepted?: () => void, messageId = randomId()) => {
      const accepted = await run({ text, files }, null, messageId, onAccepted);
      // Unaccepted (refused, aborted or timed out): the caller keeps it, so it leaves the transcript.
      if (!accepted) {
        setTranscript((current) => withMessages(current, key ?? "", (messages) => messages.filter((m) => m.id !== messageId)));
      }
      return accepted;
    },
    [key, run],
  );
  const dismissFailure = useCallback(() => {
    setNothingToRetry(null);
    setTurn((current) => (current.key === key && current.phase === "failed" ? IDLE_TURN : current));
  }, [key]);

  const refreshTranscript = useCallback(async () => {
    if (!conversation || !key) return;
    try {
      const history = await getConversationClient().history(conversation);
      setTranscript((current) => mergeHistory(current, key, history.messages));
      setPending(history.awaitingReply ? { key, request: history.awaitingReply } : null);
    } catch {
      // Silent on purpose: this is a background re-read of something already on
      // screen. A failed poll must not replace a readable transcript with an error,
      // and the next one will either succeed or the reader will notice the
      // conversation has stopped moving.
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [key]);

  /**
   * Sends a structured answer to the question this conversation is holding.
   *
   * The semantic transcript record and wire payload are written from the same
   * choices. The runtime still receives fallback prose, but the reader sees the
   * question and answer as one compact record rather than a protocol message.
   */
  const answerQuestion = useCallback(
    async (answers: readonly string[][]) => {
      const parked = pendingRef.current;
      if (!parked || parked.key !== key || parked.request.kind !== "ask_user") return;
      await run({
        text: answerText(answers),
        hitl: askUserAnswer(parked.request.requestId, answers),
        displayParts: [
          {
            kind: "ask_user",
            interaction: {
              questions: parked.request.questions,
              answers: answers.map((answer) => [...answer]),
              askedBy: parked.request.askedBy,
            },
          },
        ],
      });
    },
    [key, run],
  );

  const answerToolApproval = useCallback(
    async (decisions: readonly ToolApprovalDecision[]) => {
      const parked = pendingRef.current;
      if (!parked || parked.key !== key || parked.request.kind !== "tool_approval") return;
      await run({
        text: toolApprovalText(parked.request.tools, decisions),
        hitl: toolApprovalAnswer(decisions),
        displayParts: [
          {
            kind: "tool_approval",
            approval: {
              tools: parked.request.tools,
              decisions: [...decisions],
              askedBy: parked.request.askedBy,
            },
          },
        ],
      });
    },
    [key, run],
  );

  const answerUrlElicitation = useCallback(
    async (action: URLElicitationAction) => {
      const parked = pendingRef.current;
      if (!parked || parked.key !== key || parked.request.kind !== "url_elicitation") return;
      await run({
        text: urlElicitationText(parked.request.server, action),
        hitl: urlElicitationAnswer(parked.request.requestId, action),
      });
    },
    [key, run],
  );

  return useMemo(
    () => ({
      messages: mine && "messages" in mine ? mine.messages : NO_MESSAGES,
      isLoadingHistory: Boolean(key) && mine === null,
      refreshTranscript,
      historyError: mine && "error" in mine ? mine.error : undefined,
      turnError: activeTurn.error,
      turnState: turnStateOf(activeTurn.phase),
      turnPhase: activeTurn.phase,
      recapping: activeTurn.recapping === true && isActive(activeTurn.phase),
      phase: isActive(activeTurn.phase)
        ? ("streaming" as const)
        : isDismissing
          ? ("streaming" as const)
          : ("idle" as const),
      pendingQuestion: myQuestion?.request,
      send,
      sendQueued,
      cancel,
      dismissQuestion,
      answerQuestion,
      answerToolApproval,
      answerUrlElicitation,
      retry,
      retryDismisses: nothingToRetry === key && activeTurn.phase === "failed",
      dismissFailure,
    }),
    [
      nothingToRetry,
      mine,
      key,
      activeTurn,
      myQuestion,
      isDismissing,
      send,
      sendQueued,
      cancel,
      dismissQuestion,
      answerQuestion,
      answerToolApproval,
      answerUrlElicitation,
      retry,
      dismissFailure,
    ],
  );
}

/** Applies an update to the transcript, but only if it is still the right one. */
function withMessages(
  current: Transcript | null,
  key: string,
  update: (messages: ConversationMessage[]) => ConversationMessage[],
): Transcript | null {
  if (!current || current.key !== key || !("messages" in current)) {
    return current;
  }
  return { key, messages: update(current.messages) };
}

/**
 * Adds a message this client wrote itself, even before history has arrived.
 *
 * The one place a transcript is created rather than updated. Sending is possible
 * while the history read is still in flight — the composer does not wait on it —
 * and a message dropped because there was nowhere to put it yet would be the
 * original bug with extra steps. What lands later is merged onto this rather than
 * replacing it; see `mergeHistory`.
 */
function appendLocal(
  current: Transcript | null,
  key: string,
  message: ConversationMessage,
): Transcript {
  if (current?.key === key && "messages" in current) {
    return { key, messages: upsert(current.messages, message) };
  }
  return { key, messages: [message] };
}

/**
 * The conversation as the server has it, with anything this client added kept.
 *
 * Order is history first, then the local additions in the order they were made:
 * the local ones are always newer, because the only way to have one is to have
 * just sent it. Identity is the message id, which is the same id the transport
 * was told to send — so a message the server has already recorded is recognised
 * as the one on screen rather than appended a second time.
 */
function mergeHistory(
  current: Transcript | null,
  key: string,
  messages: ConversationMessage[],
): Transcript {
  if (current?.key !== key || !current || !("messages" in current)) {
    return { key, messages };
  }
  const known = new Set(messages.map((message) => message.id));
  const extra = current.messages.filter((message) => !known.has(message.id));
  return extra.length === 0 ? { key, messages } : { key, messages: [...messages, ...extra] };
}

/** Adds a message, or replaces one already delivered under the same id. */
function upsert(messages: ConversationMessage[], next: ConversationMessage): ConversationMessage[] {
  const index = messages.findIndex((message) => message.id === next.id);
  if (index === -1) return [...messages, next];
  const copy = messages.slice();
  copy[index] = next;
  return copy;
}

/** Appends streamed text to a message already on screen. */
function appendDelta(
  messages: ConversationMessage[],
  messageId: string,
  chunk: string,
): ConversationMessage[] {
  return messages.map((message) => {
    if (message.id !== messageId) return message;
    const parts = message.parts.slice();
    const first = parts[0];
    if (first?.kind === "text") {
      parts[0] = { ...first, text: first.text + chunk };
    } else {
      parts.push({ kind: "text", text: chunk });
    }
    return { ...message, parts };
  });
}

function asError(cause: unknown): Error {
  return cause instanceof Error ? cause : new Error(String(cause));
}
