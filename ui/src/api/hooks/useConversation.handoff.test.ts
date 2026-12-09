import { act, renderHook } from "@testing-library/react";
import { afterEach, describe, expect, it } from "vitest";
import { resetConversationClient, setConversationClientFactory } from "../conversation";
import type { ConversationEvent } from "../conversation/types";
import { useConversation } from "./useConversation";

const CONVERSATION = { id: "instance-1", agent: "team-a/assistant" };

/** A stream the test feeds and closes by hand. */
function controlledStream() {
  const queue: ConversationEvent[] = [];
  let wake: (() => void) | undefined;
  let finished = false;
  return {
    push: (event: ConversationEvent) => {
      queue.push(event);
      wake?.();
    },
    end: () => {
      finished = true;
      wake?.();
    },
    iterable: async function* (): AsyncIterable<ConversationEvent> {
      for (;;) {
        if (queue.length) yield queue.shift()!;
        else if (finished) return;
        else await new Promise<void>((resolve) => (wake = resolve));
      }
    },
  };
}

describe("useConversation turn hand-off", () => {
  afterEach(() => resetConversationClient());

  it("keeps the next turn working when the previous stream closes after it started", async () => {
    const streams = [controlledStream(), controlledStream()];
    let sent = 0;
    setConversationClientFactory(() => ({
      protocolVersion: "test",
      history: async () => ({ messages: [] }),
      cancel: async () => {},
      send: () => streams[sent++].iterable(),
    }));
    const hook = renderHook(() => useConversation(CONVERSATION));

    await act(async () => {
      void hook.result.current.send("first");
    });
    await act(async () => {
      streams[0].push({ type: "status", state: "completed", taskId: "task-1" });
    });
    expect(hook.result.current.turnPhase).toBe("completed");

    // The queue sends as soon as the phase is idle, while the first stream is still open.
    await act(async () => {
      void hook.result.current.sendQueued("second");
    });
    await act(async () => {
      streams[0].end();
    });
    await act(async () => {
      streams[1].push({ type: "status", state: "working", taskId: "task-2" });
    });

    expect(hook.result.current.turnPhase).toBe("working");
    expect(hook.result.current.phase).toBe("streaming");
  });
});
