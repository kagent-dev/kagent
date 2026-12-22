import { useEffect, useRef } from "react";
import type { ConversationPhase } from "./useConversation";
import { useInvalidateConversations } from "./useInvalidateConversations";

/** How often, and how many times, an unnamed conversation is re-read after its turn ends. */
export const NAME_POLL_INTERVAL_MS = 2_000;
export const NAME_POLL_MAX_TRIES = 10;

type Timer = { current: ReturnType<typeof setInterval> | undefined };

/**
 * Re-reads the conversation lists when a turn ends.
 *
 * The summary service names a session about one model call after its turn settles, so an
 * unnamed conversation is re-read on a short, bounded schedule until its name lands. Never
 * mid-turn: a list refresh then re-renders the conversation and can abort the send in flight.
 */
export function useRefreshConversationsOnTurnEnd(
  phase: ConversationPhase,
  conversation?: { id: string; named: boolean },
): void {
  const invalidate = useInvalidateConversations();
  const previous = useRef(phase);
  const timer: Timer = useRef(undefined);
  const id = conversation?.id;
  const named = conversation?.named ?? true;

  useEffect(() => {
    const ended = previous.current === "streaming" && phase !== "streaming";
    previous.current = phase;
    if (phase === "streaming") stopPolling(timer);
    if (!ended) return;
    void invalidate();
    if (!id || named) return;
    stopPolling(timer);
    let tries = 0;
    timer.current = setInterval(() => {
      tries += 1;
      void invalidate();
      if (tries >= NAME_POLL_MAX_TRIES) stopPolling(timer);
    }, NAME_POLL_INTERVAL_MS);
  }, [phase, invalidate, id, named, timer]);

  // Stops once the name lands, and on a conversation change or unmount.
  useEffect(() => {
    if (named) stopPolling(timer);
  }, [named, timer]);
  useEffect(() => () => stopPolling(timer), [id, timer]);
}

function stopPolling(timer: Timer): void {
  clearInterval(timer.current);
  timer.current = undefined;
}
