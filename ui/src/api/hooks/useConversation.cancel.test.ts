import { act, renderHook, waitFor } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { Code, ConnectError, createRouterTransport } from "@connectrpc/connect";
import { A2AService } from "@/generated/a2a_pb";
import { ErrorInfoSchema } from "@/generated/google/rpc/error_details_pb";
import { setApiTransport } from "../transport";
import { A2AGrpcConversationClient } from "../conversation/a2aGrpcConversationClient";
import { resetConversationClient, setConversationClientFactory } from "../conversation";
import type { ConversationClient, ConversationEvent, ConversationMessage } from "../conversation/types";
import { useConversation } from "./useConversation";

const CONVERSATION = { id: "instance-1", agent: "team-a/assistant" };

/** A stream the test feeds by hand, so ordering never depends on timers. */
function controlledStream() {
  const queue: ConversationEvent[] = [];
  let wake: (() => void) | undefined;
  let finished = false;
  const push = (event: ConversationEvent) => {
    queue.push(event);
    wake?.();
  };
  const end = () => {
    finished = true;
    wake?.();
  };
  const iterable = async function* (): AsyncIterable<ConversationEvent> {
    for (;;) {
      if (queue.length) {
        yield queue.shift()!;
      } else if (finished) {
        return;
      } else {
        await new Promise<void>((resolve) => (wake = resolve));
      }
    }
  };
  return { push, end, iterable };
}

function setup() {
  const stream = controlledStream();
  const cancel = vi.fn<ConversationClient["cancel"]>(async () => {});
  let signal: AbortSignal | undefined;
  setConversationClientFactory(() => ({
    protocolVersion: "test",
    history: async () => ({ messages: [] }),
    cancel,
    send: (input) => {
      signal = input.signal;
      return stream.iterable();
    },
  }));
  const hook = renderHook(() => useConversation(CONVERSATION));
  return { stream, cancel, hook, isAborted: () => signal?.aborted };
}

describe("useConversation cancel", () => {
  afterEach(() => resetConversationClient());

  it("cancels the task once the first frame names it, when stop came first", async () => {
    const { stream, cancel, hook, isAborted } = setup();

    await act(async () => {
      void hook.result.current.send("restart the deployment");
    });
    await act(async () => {
      await hook.result.current.cancel();
    });

    // The page answers at once; the server has not been told yet.
    expect(hook.result.current.turnState).toBe("canceled");
    expect(cancel).not.toHaveBeenCalled();

    await act(async () => {
      stream.push({ type: "status", state: "working", taskId: "task-1" });
    });
    await waitFor(() => expect(cancel).toHaveBeenCalledTimes(1));
    expect(cancel).toHaveBeenCalledWith(CONVERSATION, "task-1");

    await act(async () => {
      stream.push({ type: "status", state: "completed", taskId: "task-1" });
      stream.end();
    });
    expect(hook.result.current.turnState).toBe("canceled");
    expect(cancel).toHaveBeenCalledTimes(1);
    expect(isAborted()).toBe(true);
  });

  it("cancels once when the task is already named", async () => {
    const { stream, cancel, hook } = setup();

    await act(async () => {
      void hook.result.current.send("restart the deployment");
    });
    await act(async () => {
      stream.push({ type: "status", state: "working", taskId: "task-1" });
    });
    await act(async () => {
      await hook.result.current.cancel();
    });

    expect(cancel).toHaveBeenCalledTimes(1);
    expect(cancel).toHaveBeenCalledWith(CONVERSATION, "task-1");
    expect(hook.result.current.turnState).toBe("canceled");
  });

  it("sends nothing when the stream ends without ever naming a task", async () => {
    const { stream, cancel, hook } = setup();

    await act(async () => {
      void hook.result.current.send("restart the deployment");
    });
    await act(async () => {
      await hook.result.current.cancel();
    });
    await act(async () => {
      stream.end();
    });

    expect(cancel).not.toHaveBeenCalled();
    expect(hook.result.current.turnState).toBe("canceled");
  });

  it("takes back a refused answer and restores the question when stop came first", async () => {
    const parked = { kind: "unknown" as const, taskId: "parked-task" };
    const cancel = vi.fn<ConversationClient["cancel"]>(async () => {});
    let refuse: (() => void) | undefined;
    setConversationClientFactory(() => ({
      protocolVersion: "test",
      history: async () => ({ messages: [], awaitingReply: parked }),
      cancel,
      send: () =>
        (async function* (): AsyncIterable<ConversationEvent> {
          await new Promise<void>((resolve) => (refuse = resolve));
          yield* [] as ConversationEvent[];
          throw new Error("a question is still waiting");
        })(),
    }));
    const hook = renderHook(() => useConversation(CONVERSATION));
    await waitFor(() => expect(hook.result.current.pendingQuestion).toEqual(parked));

    await act(async () => {
      void hook.result.current.send("my answer");
    });
    await act(async () => {
      await hook.result.current.cancel();
    });
    await act(async () => {
      refuse?.();
    });

    expect(hook.result.current.messages.filter((m) => m.role === "user")).toEqual([]);
    expect(hook.result.current.pendingQuestion).toEqual(parked);
    expect(cancel).not.toHaveBeenCalled();
    expect(hook.result.current.turnPhase).not.toBe("working");
    expect(hook.result.current.turnState).not.toBe("working");
  });

  it("takes back a refused answer when the stream yields an error event after stop", async () => {
    const parked = { kind: "unknown" as const, taskId: "parked-task" };
    let refuse: (() => void) | undefined;
    setConversationClientFactory(() => ({
      protocolVersion: "test",
      history: async () => ({ messages: [], awaitingReply: parked }),
      cancel: async () => {},
      send: () =>
        (async function* (): AsyncIterable<ConversationEvent> {
          await new Promise<void>((resolve) => (refuse = resolve));
          yield { type: "error", error: new Error("a question is still waiting") };
        })(),
    }));
    const hook = renderHook(() => useConversation(CONVERSATION));
    await waitFor(() => expect(hook.result.current.pendingQuestion).toEqual(parked));

    await act(async () => {
      void hook.result.current.send("my answer");
    });
    await act(async () => {
      await hook.result.current.cancel();
    });
    await act(async () => {
      refuse?.();
    });

    expect(hook.result.current.messages.filter((m) => m.role === "user")).toEqual([]);
    expect(hook.result.current.pendingQuestion).toEqual(parked);
    expect(hook.result.current.turnPhase).not.toBe("working");
    expect(hook.result.current.turnState).not.toBe("working");
  });

  it("leaves another conversation's question alone when a refused answer is restored", async () => {
    const other = { id: "instance-2", agent: "team-a/assistant" };
    const q1 = { kind: "unknown" as const, taskId: "task-1" };
    const q2 = { kind: "unknown" as const, taskId: "task-2" };
    let refuse: (() => void) | undefined;
    setConversationClientFactory(() => ({
      protocolVersion: "test",
      history: async (conversation) => ({
        messages: [],
        awaitingReply: conversation.id === CONVERSATION.id ? q1 : q2,
      }),
      cancel: async () => {},
      send: () =>
        (async function* (): AsyncIterable<ConversationEvent> {
          await new Promise<void>((resolve) => (refuse = resolve));
          yield* [] as ConversationEvent[];
          throw new Error("a question is still waiting");
        })(),
    }));
    const hook = renderHook((conversation) => useConversation(conversation), {
      initialProps: CONVERSATION,
    });
    await waitFor(() => expect(hook.result.current.pendingQuestion).toEqual(q1));

    await act(async () => {
      void hook.result.current.send("my answer");
    });
    await act(async () => {
      await hook.result.current.cancel();
    });
    hook.rerender(other);
    await waitFor(() => expect(hook.result.current.pendingQuestion).toEqual(q2));
    await act(async () => {
      refuse?.();
    });

    expect(hook.result.current.pendingQuestion).toEqual(q2);
  });

  it("keeps a new run going when the stream stopped early later throws", async () => {
    const second = controlledStream();
    let failFirst: (() => void) | undefined;
    let sends = 0;
    const cancel = vi.fn<ConversationClient["cancel"]>(async () => {});
    setConversationClientFactory(() => ({
      protocolVersion: "test",
      history: async () => ({ messages: [] }),
      cancel,
      send: () =>
        ++sends === 1
          ? (async function* (): AsyncIterable<ConversationEvent> {
              await new Promise<void>((resolve) => (failFirst = resolve));
              yield* [] as ConversationEvent[];
              throw new Error("the first stream broke");
            })()
          : second.iterable(),
    }));
    const hook = renderHook(() => useConversation(CONVERSATION));

    await act(async () => {
      void hook.result.current.send("first");
    });
    await act(async () => {
      await hook.result.current.cancel();
    });
    await act(async () => {
      void hook.result.current.send("second");
    });
    await act(async () => {
      failFirst?.();
    });

    expect(hook.result.current.turnState).not.toBe("failed");

    await act(async () => {
      second.push({ type: "status", state: "working", taskId: "task-2" });
    });
    expect(hook.result.current.turnState).toBe("working");
    expect(hook.result.current.messages.filter((m) => m.role === "user")).toHaveLength(
      1,
    );
    expect(cancel).not.toHaveBeenCalled();
  });
});

// Stop before the task is named keeps the stream open, so it never aborts the
// send. The real client's retry loop has to end anyway: a later accepted re-send
// would run a turn the reader stopped.
describe("useConversation cancel during a not-accepted retry", () => {
  afterEach(() => {
    vi.useRealTimers();
    resetConversationClient();
    setApiTransport(undefined);
  });

  it("sends nothing more after stop, and takes the unaccepted message back", async () => {
    vi.useFakeTimers();
    let sends = 0;
    setApiTransport(createRouterTransport(({ service }) => {
      service(A2AService, {
        // eslint-disable-next-line require-yield
        sendStreamingMessage: async function* () {
          sends += 1;
          throw new ConnectError("input was not accepted", Code.FailedPrecondition, undefined, [
            { desc: ErrorInfoSchema, value: { reason: "UNSUPPORTED_OPERATION", domain: "a2a-protocol.org",
              metadata: { reason: "KAGENT_SEND_NOT_ACCEPTED", retryAfterMs: "1000" } } },
          ]);
        },
      });
    }));
    setConversationClientFactory(() => new A2AGrpcConversationClient());
    const hook = renderHook(() => useConversation(CONVERSATION));

    await act(async () => {
      void hook.result.current.send("restart the deployment");
      await vi.advanceTimersByTimeAsync(10);
    });
    expect(sends).toBe(1);
    await act(async () => {
      await hook.result.current.cancel();
    });
    expect(hook.result.current.turnState).toBe("canceled");
    await act(async () => {
      await vi.advanceTimersByTimeAsync(30_000);
    });

    expect(sends).toBe(1);
    expect(hook.result.current.turnState).toBe("canceled");
    expect(hook.result.current.messages.filter((m) => m.role === "user")).toEqual([]);
  });
});

describe("useConversation opened mid-reply", () => {
  afterEach(() => resetConversationClient());

  function setupRunning() {
    const stream = controlledStream();
    const cancel = vi.fn<ConversationClient["cancel"]>(async () => {});
    const send = vi.fn<ConversationClient["send"]>(() => stream.iterable());
    setConversationClientFactory(() => ({
      protocolVersion: "test",
      history: async () => ({ messages: [], runningTaskId: "task-9" }),
      cancel,
      send,
    }));
    // A page drains its queue on a loaded, idle conversation, so no render may show one while the task runs.
    let loadedIdle = 0;
    const hook = renderHook(() => {
      const controller = useConversation(CONVERSATION);
      if (!controller.isLoadingHistory && controller.phase === "idle") loadedIdle += 1;
      return controller;
    });
    return { stream, cancel, send, hook, loadedIdle: () => loadedIdle };
  }

  it("follows the running task until it settles, and only then reads as idle", async () => {
    const { stream, send, hook, loadedIdle } = setupRunning();

    await waitFor(() => expect(hook.result.current.isLoadingHistory).toBe(false));
    expect(hook.result.current.phase).toBe("streaming");
    expect(send).toHaveBeenCalledWith(expect.objectContaining({ attachTo: "task-9", text: "" }));
    expect(hook.result.current.messages).toEqual([]);

    await act(async () => {
      stream.push({ type: "status", state: "working", taskId: "task-9" });
    });
    expect(hook.result.current.turnPhase).toBe("working");
    expect(loadedIdle()).toBe(0);

    await act(async () => {
      stream.push({ type: "status", state: "completed", taskId: "task-9" });
      stream.end();
    });
    await waitFor(() => expect(hook.result.current.phase).toBe("idle"));
  });

  it("stops the re-attached task by name", async () => {
    const { cancel, hook } = setupRunning();
    await waitFor(() => expect(hook.result.current.phase).toBe("streaming"));

    await act(async () => {
      await hook.result.current.cancel();
    });

    expect(cancel).toHaveBeenCalledWith(CONVERSATION, "task-9");
    expect(hook.result.current.turnState).toBe("canceled");
  });
});

describe("useConversation retrying a failed re-attach", () => {
  afterEach(() => resetConversationClient());

  it("re-attaches to the same task instead of sending a message", async () => {
    const stream = controlledStream();
    const send = vi.fn<ConversationClient["send"]>()
      .mockImplementationOnce(() => stream.iterable())
      .mockImplementation(() => controlledStream().iterable());
    setConversationClientFactory(() => ({
      protocolVersion: "test",
      history: async () => ({ messages: [], runningTaskId: "task-9" }),
      cancel: async () => {},
      send,
    }));
    const hook = renderHook(() => useConversation(CONVERSATION));
    await waitFor(() => expect(hook.result.current.phase).toBe("streaming"));

    await act(async () => {
      stream.push({ type: "error", error: new Error("stream lost") });
      stream.end();
    });
    await waitFor(() => expect(hook.result.current.turnPhase).toBe("failed"));
    await act(async () => {
      void hook.result.current.retry();
    });

    expect(send).toHaveBeenCalledTimes(2);
    expect(send.mock.calls[1][0]).toMatchObject({ attachTo: "task-9", text: "" });
    expect(hook.result.current.phase).toBe("streaming");
  });
});

describe("useConversation retrying an attached task that failed on the server", () => {
  afterEach(() => resetConversationClient());

  async function failAttachedTask(parts: ConversationMessage["parts"]) {
    const stream = controlledStream();
    const send = vi.fn<ConversationClient["send"]>()
      .mockImplementationOnce(() => stream.iterable())
      .mockImplementation(() => controlledStream().iterable());
    const started = { id: "msg-1", role: "user" as const, parts, createdAt: "2026-01-01T00:00:00Z", taskId: "task-9" };
    setConversationClientFactory(() => ({
      protocolVersion: "test",
      history: async () => ({ messages: [started], runningTaskId: "task-9" }),
      cancel: async () => {},
      send,
    }));
    const hook = renderHook(() => useConversation(CONVERSATION));
    await waitFor(() => expect(hook.result.current.phase).toBe("streaming"));
    await act(async () => {
      stream.push({ type: "status", state: "failed", taskId: "task-9" });
      stream.end();
    });
    await waitFor(() => expect(hook.result.current.turnPhase).toBe("failed"));
    return { send, hook };
  }

  it("resends the message that started the task, attachments included, under a new id", async () => {
    const report = new Blob(["pods"], { type: "text/plain" });
    const { send, hook } = await failAttachedTask([
      { kind: "text", text: "check the pods" },
      { kind: "file", name: "report.txt", mediaType: "text/plain", blob: report },
    ]);
    expect(hook.result.current.retryDismisses).toBe(false);

    await act(async () => {
      void hook.result.current.retry();
    });

    expect(send).toHaveBeenCalledTimes(2);
    const resent = send.mock.calls[1][0];
    expect(resent).toMatchObject({ text: "check the pods" });
    expect(resent.files?.map((file) => [file.name, file.type])).toEqual([["report.txt", "text/plain"]]);
    expect(resent.attachTo).toBeUndefined();
    expect(resent.messageId).not.toBe("msg-1");
  });

  it("offers Dismiss when the message that started the task cannot be recovered", async () => {
    const { send, hook } = await failAttachedTask([{ kind: "file", name: "lost.bin", mediaType: "application/octet-stream" }]);
    expect(hook.result.current.retryDismisses).toBe(true);

    await act(async () => {
      await hook.result.current.retry();
    });

    expect(send).toHaveBeenCalledTimes(1);
    expect(hook.result.current.turnPhase).toBe("idle");
  });
});
