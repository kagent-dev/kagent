import { useEffect, useRef, useState } from "react";
import type { RefObject } from "react";
import type { ConversationRecap } from "@/api";

/** How long the reader must be away from the conversation pane before a recap is offered. */
export const RECAP_IDLE_MS = 180_000;

const INTERACTIONS = ["pointermove", "keydown", "scroll", "focusin"] as const;

/** Whether the reader has just come back, and so whether to show the stored recap. */
export function useAwayRecap({
  recap,
  sentCount = 0,
  target,
  now = Date.now,
  onAway,
}: {
  recap: ConversationRecap | undefined;
  /** Composer sends so far; one after the reader came back dismisses the recap. */
  sentCount?: number;
  /** The whole conversation pane (transcript and composer), whose pointer, key, scroll and focus events count as being here. */
  target: RefObject<HTMLElement | null>;
  /** Injected so tests control the clock. */
  now?: () => number;
  /** Called when the reader comes back from an absence, so the caller can ask for a recap. */
  onAway?: () => void;
}): { returned: boolean; show: boolean; collapsed: boolean; toggle: () => void } {
  // The send count when the reader came back. A later send moves past it, which dismisses.
  const [returnedAtSends, setReturnedAtSends] = useState<number | null>(null);
  // The recap the reader folded to its header; a newer recap, or the next absence, opens it again.
  const [collapsedRecap, setCollapsedRecap] = useState<string | null>(null);
  const sendsRef = useRef(sentCount);
  const nowRef = useRef(now);
  const onAwayRef = useRef(onAway);
  useEffect(() => {
    sendsRef.current = sentCount;
    nowRef.current = now;
    onAwayRef.current = onAway;
  });

  // The pane may mount after this hook does (a transcript still loading has none), so
  // each commit checks whether it has appeared or changed.
  const attached = useRef<{ element: HTMLElement; detach: () => void } | null>(null);
  useEffect(() => {
    const element = target.current;
    if (attached.current?.element === element) return;
    attached.current?.detach();
    attached.current = null;
    if (!element) return;
    // A hidden tab or blurred window raises no interactions, so time spent there ages this.
    let lastInteraction = nowRef.current();
    const onInteraction = () => {
      const time = nowRef.current();
      if (time - lastInteraction >= RECAP_IDLE_MS) {
        setReturnedAtSends(sendsRef.current);
        setCollapsedRecap(null);
        onAwayRef.current?.();
      }
      lastInteraction = time;
    };
    for (const type of INTERACTIONS) element.addEventListener(type, onInteraction, { passive: true });
    attached.current = {
      element,
      detach: () => {
        for (const type of INTERACTIONS) element.removeEventListener(type, onInteraction);
      },
    };
  });
  useEffect(() => () => {
    attached.current?.detach();
    attached.current = null;
  }, []);

  const returned = returnedAtSends === sentCount;
  return {
    returned,
    show: returned && recap !== undefined,
    collapsed: recap !== undefined && collapsedRecap === recap.generatedAt,
    toggle: () => setCollapsedRecap((current) => (recap === undefined || current === recap.generatedAt ? null : recap.generatedAt)),
  };
}
