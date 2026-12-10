import type { QueuedMessage } from "./QueuedMessages";

const listeners = new Set<() => void>();

/**
 * Queued messages per conversation, kept in memory across page mounts (like a handed-off
 * first message), so leaving a conversation keeps its queue. Nothing sends while no page is mounted.
 * The one copy of every queue: pages read it through `subscribe`, so a late write from an old page lands on the current one.
 */
export const queuedMessageStore = {
  queues: new Map<string, QueuedMessage[]>(),
  // Stopped heads refused after the reader left, for the composer when they return.
  pendingRestores: new Map<string, QueuedMessage>(),
  update(conversationId: string, update: (current: QueuedMessage[]) => QueuedMessage[]) {
    const next = update(queuedMessageStore.queues.get(conversationId) ?? []);
    const queues = new Map(queuedMessageStore.queues);
    if (next.length) queues.set(conversationId, next);
    else queues.delete(conversationId);
    queuedMessageStore.queues = queues;
    listeners.forEach((listener) => listener());
  },
  subscribe(listener: () => void) {
    listeners.add(listener);
    return () => { listeners.delete(listener); };
  },
};
