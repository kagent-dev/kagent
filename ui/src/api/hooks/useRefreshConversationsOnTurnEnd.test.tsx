import { act, renderHook, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { SWRConfig } from "swr";
import useSWR from "swr";
import { afterEach, describe, expect, it, vi } from "vitest";
import type { ConversationPhase } from "./useConversation";
import {
  NAME_POLL_INTERVAL_MS,
  NAME_POLL_MAX_TRIES,
  useRefreshConversationsOnTurnEnd,
} from "./useRefreshConversationsOnTurnEnd";

type Props = { phase: ConversationPhase; conversation?: { id: string; named: boolean } };

function setup(initialProps: Props = { phase: "idle" }) {
  const reads = { list: 0, one: 0, other: 0 };
  const wrapper = ({ children }: { children: ReactNode }) => (
    <SWRConfig value={{ provider: () => new Map(), dedupingInterval: 0 }}>{children}</SWRConfig>
  );
  const view = renderHook(
    ({ phase, conversation }: Props) => {
      useSWR(["agentInstances.list", false], async () => ++reads.list, {
        revalidateOnFocus: false,
      });
      useSWR(["agentInstances.get", "a"], async () => ++reads.one, { revalidateOnFocus: false });
      useSWR(["models.list"], async () => ++reads.other, { revalidateOnFocus: false });
      useRefreshConversationsOnTurnEnd(phase, conversation);
    },
    { wrapper, initialProps },
  );
  return { reads, ...view };
}

const advance = (ms: number) => act(() => vi.advanceTimersByTimeAsync(ms));

describe("useRefreshConversationsOnTurnEnd", () => {
  afterEach(() => {
    vi.useRealTimers();
  });

  it("re-reads the conversation reads once when a turn ends, and nothing else", async () => {
    const { reads, rerender } = setup();
    await waitFor(() => expect(reads).toEqual({ list: 1, one: 1, other: 1 }));

    rerender({ phase: "streaming" });
    rerender({ phase: "streaming" });
    expect(reads).toEqual({ list: 1, one: 1, other: 1 });

    rerender({ phase: "idle" });
    await waitFor(() => expect(reads).toEqual({ list: 2, one: 2, other: 1 }));

    rerender({ phase: "idle" });
    expect(reads).toEqual({ list: 2, one: 2, other: 1 });
  });

  describe("an unnamed conversation", () => {
    const unnamed = { id: "a", named: false };

    async function endTurn(conversation: Props["conversation"]) {
      vi.useFakeTimers();
      const view = setup({ phase: "streaming", conversation });
      await advance(0);
      view.rerender({ phase: "idle", conversation });
      await advance(0);
      expect(view.reads.list).toBe(2);
      return view;
    }

    it("re-reads until its name lands, then stops", async () => {
      const { reads, rerender } = await endTurn(unnamed);

      await advance(NAME_POLL_INTERVAL_MS);
      await advance(NAME_POLL_INTERVAL_MS);
      expect(reads.list).toBe(4);

      rerender({ phase: "idle", conversation: { id: "a", named: true } });
      await advance(NAME_POLL_INTERVAL_MS * 5);
      expect(reads.list).toBe(4);
    });

    it("stops once the budget runs out", async () => {
      const { reads } = await endTurn(unnamed);

      await advance(NAME_POLL_INTERVAL_MS * (NAME_POLL_MAX_TRIES + 5));
      expect(reads.list).toBe(2 + NAME_POLL_MAX_TRIES);
    });

    it("stops when it unmounts", async () => {
      const { reads, unmount } = await endTurn(unnamed);

      await advance(NAME_POLL_INTERVAL_MS);
      expect(reads.list).toBe(3);
      unmount();
      await advance(NAME_POLL_INTERVAL_MS * 5);
      expect(reads.list).toBe(3);
    });

    it("stops when the reader moves to another conversation", async () => {
      const { reads, rerender } = await endTurn(unnamed);

      rerender({ phase: "idle", conversation: { id: "b", named: false } });
      await advance(NAME_POLL_INTERVAL_MS * 5);
      expect(reads.list).toBe(2);
    });

    it("is not polled when it already has a name", async () => {
      const { reads } = await endTurn({ id: "a", named: true });

      await advance(NAME_POLL_INTERVAL_MS * 5);
      expect(reads.list).toBe(2);
    });
  });
});
