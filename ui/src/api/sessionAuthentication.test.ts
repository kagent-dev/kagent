import { Code, ConnectError, createRouterTransport } from "@connectrpc/connect";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { A2AService } from "@/generated/a2a_pb";
import { SystemService } from "@/generated/kagent/api/v1/system_pb";
import { onSessionAuthentication } from "./sessionAuthentication";
import { serviceClient, setApiTransport } from "./transport";

const sessionChanged = vi.fn();
let unsubscribe: () => void;

beforeEach(() => {
  unsubscribe = onSessionAuthentication(sessionChanged);
});

afterEach(() => {
  unsubscribe();
  sessionChanged.mockClear();
  setApiTransport(undefined);
});

it.each([
  { code: Code.Unauthenticated, header: undefined, notifications: 1 },
  { code: Code.PermissionDenied, header: undefined, notifications: 0 },
  { code: Code.Unauthenticated, header: "Authorization", notifications: 0 },
  { code: Code.Unauthenticated, header: "X-Share-Token", notifications: 0 },
])("reports cookie-session rejection for code $code and credential header $header", async ({
  code, header, notifications,
}) => {
  setApiTransport(createRouterTransport((router) => router.service(SystemService, {
    listNamespaces() { throw new ConnectError("rejected", code); },
  })));

  await expect(serviceClient(SystemService).listNamespaces({}, {
    headers: header ? { [header]: "test-credential" } : undefined,
  })).rejects.toMatchObject({ code });
  expect(sessionChanged).toHaveBeenCalledTimes(notifications);
});

it("reports an expired cookie session in a stream trailer", async () => {
  setApiTransport(createRouterTransport((router) => router.service(A2AService, {
    async *subscribeToTask() {
      yield {};
      throw new ConnectError("session expired", Code.Unauthenticated);
    },
  })));
  const stream = serviceClient(A2AService).subscribeToTask({})[Symbol.asyncIterator]();

  expect((await stream.next()).done).toBe(false);
  expect(sessionChanged).not.toHaveBeenCalled();
  await expect(stream.next()).rejects.toMatchObject({ code: Code.Unauthenticated });
  expect(sessionChanged).toHaveBeenCalledOnce();
});

it("recovers after a protected request sent after the rejection succeeds", async () => {
  let finishRead: () => void = () => {};
  const pendingRead = new Promise<void>((resolve) => { finishRead = resolve; });
  const readStarted = vi.fn();
  setApiTransport(createRouterTransport((router) => router.service(SystemService, {
    listNamespaces: async () => {
      readStarted();
      await pendingRead;
      return {};
    },
    getVersion: () => ({}),
    getCurrentUser() { throw new ConnectError("expired", Code.Unauthenticated); },
  })));
  const client = serviceClient(SystemService);
  const inFlight = client.listNamespaces({});
  await vi.waitFor(() => expect(readStarted).toHaveBeenCalledOnce());
  await expect(client.getCurrentUser({})).rejects.toMatchObject({ code: Code.Unauthenticated });
  finishRead();
  await inFlight;
  await client.getVersion({});
  await client.listNamespaces({}, { headers: { Authorization: "Bearer other" } });
  expect(sessionChanged.mock.calls).toEqual([["rejected"]]);

  await client.listNamespaces({});
  await expect(client.getCurrentUser({})).rejects.toMatchObject({ code: Code.Unauthenticated });
  expect(sessionChanged.mock.calls).toEqual([["rejected"], ["accepted"], ["rejected"]]);
});
