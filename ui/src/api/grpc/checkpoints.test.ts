import { afterEach, expect, it } from "vitest";
import { Code, ConnectError, createRouterTransport } from "@connectrpc/connect";
import { CheckpointService, CheckpointState } from "@/generated/kagent/api/v1/checkpoints_pb";
import { ErrorInfoSchema } from "@/generated/google/rpc/error_details_pb";
import { SessionService } from "@/generated/kagent/api/v1/sessions_pb";
import { setApiTransport } from "../transport";
import { defaultOperations } from "./operations";

afterEach(() => setApiTransport(undefined));

it("retries only a pending snapshot with the original request and task", async () => {
  const calls: string[][] = [];
  setApiTransport(createRouterTransport((router) => {
    router.service(CheckpointService, {
      createCheckpoint(request) {
        calls.push([request.requestId, request.expectedHeadTaskId]);
        if (calls.length === 1) {
          throw new ConnectError("snapshot pending", Code.FailedPrecondition, undefined, [
            { desc: ErrorInfoSchema, value: { domain: "kagent.dev", reason: "KAGENT_CHECKPOINT_SNAPSHOT_PENDING" } },
          ]);
        }
        return { checkpoint: { id: "checkpoint", sessionId: request.sessionId, headTaskId: request.expectedHeadTaskId, state: CheckpointState.READY } };
      },
    });
  }));
  const result = await defaultOperations["agentInstances.checkpoints.create"]({ id: "instance", requestId: "request", expectedHeadTaskId: "turn-a" }, {});
  expect(result.agentInstanceId).toBe("instance");
  expect(result.headTaskId).toBe("turn-a");
  expect(calls).toEqual([["request", "turn-a"], ["request", "turn-a"]]);
});

it("forks through Session RPCs and reads the new conversation identity", async () => {
  setApiTransport(createRouterTransport((router) => {
    router.service(CheckpointService, {
      forkSession(request) {
        expect(request).toMatchObject({ checkpointId: "checkpoint", requestId: "fork-request" });
        return { session: { id: "forked-session", contextId: "forked-session", name: "Saved turn" } };
      },
    });
  }));
  const result = await defaultOperations["agentInstances.checkpoints.fork"]({ checkpointId: "checkpoint", requestId: "fork-request" }, {});
  expect(result).toMatchObject({ id: "forked-session", contextId: "forked-session", name: "Saved turn" });
});

it.each(["KAGENT_CHECKPOINT_CONVERSATION_ADVANCED", undefined])("does not retry %s", async (reason) => {
  let calls = 0;
  setApiTransport(createRouterTransport((router) => {
    router.service(CheckpointService, {
      createCheckpoint() {
        calls++;
        throw new ConnectError("cannot checkpoint", Code.FailedPrecondition, undefined, reason ? [
          { desc: ErrorInfoSchema, value: { domain: "kagent.dev", reason } },
        ] : []);
      },
    });
  }));
  await expect(defaultOperations["agentInstances.checkpoints.create"]({ id: "instance", requestId: "request", expectedHeadTaskId: "turn-a" }, {})).rejects.toMatchObject({ reason });
  expect(calls).toBe(1);
});

it("forks through a share link only when the caller passes its token", async () => {
  const calls: { requestId: string; token: string | null }[] = [];
  setApiTransport(createRouterTransport((router) => {
    router.service(CheckpointService, {
      forkSession(request, context) {
        calls.push({ requestId: request.requestId, token: context.requestHeader.get("X-Share-Token") });
        return { session: { id: "forked-session" } };
      },
    });
  }));
  const fork = defaultOperations["agentInstances.checkpoints.fork"];
  await fork({ checkpointId: "checkpoint", requestId: "fork-request", shareToken: "tok-abc" }, {});
  // The retry of a fork already begun: same request, no link.
  await fork({ checkpointId: "checkpoint", requestId: "fork-request" }, {});
  expect(calls).toEqual([
    { requestId: "fork-request", token: "tok-abc" },
    { requestId: "fork-request", token: null },
  ]);
});

it("creates a share that names the snapshot readers may fork from, and lists it", async () => {
  const created: string[] = [];
  setApiTransport(createRouterTransport((router) => {
    router.service(SessionService, {
      createSessionShare(request) {
        created.push(request.forkCheckpointId);
        return { share: { id: "share", sessionId: request.sessionId, forkCheckpointId: request.forkCheckpointId }, token: "tok" };
      },
      listSessionShares: () => ({ shares: [
        { id: "fork-link", sessionId: "instance", forkCheckpointId: "checkpoint" },
        { id: "read-link", sessionId: "instance" },
      ] }),
    });
  }));
  const forkable = await defaultOperations["agentInstances.shares.create"]({ id: "instance", forkCheckpointId: "checkpoint" }, {});
  const readOnly = await defaultOperations["agentInstances.shares.create"]({ id: "instance" }, {});
  expect(created).toEqual(["checkpoint", ""]);
  expect(forkable.share.forkCheckpointId).toBe("checkpoint");
  expect(readOnly.share.forkCheckpointId).toBeUndefined();
  expect(await defaultOperations["agentInstances.shares.list"]({ id: "instance" }, {})).toMatchObject([
    { id: "fork-link", forkCheckpointId: "checkpoint" },
    { id: "read-link", forkCheckpointId: undefined },
  ]);
});

it("reports what a share link grants on the conversation read through it", async () => {
  const sessions: Record<string, object> = {
    forkable: { share: { forkCheckpointId: "checkpoint", forkHeadTaskId: "turn-a", forkCheckpointName: "Before deploy" } },
    "read-only": { share: {} },
    own: {},
  };
  setApiTransport(createRouterTransport((router) => {
    router.service(SessionService, {
      getSession: (request) => ({ session: { id: request.sessionId, ...sessions[request.sessionId] } }),
    });
  }));
  const get = (id: string) => defaultOperations["agentInstances.get"]({ id }, {});
  expect((await get("forkable")).share).toEqual({ forkCheckpointId: "checkpoint", forkHeadTaskId: "turn-a", forkCheckpointName: "Before deploy" });
  // A grant with nothing in it still says the record was read through a link.
  expect((await get("read-only")).share).toEqual({});
  expect((await get("own")).share).toBeUndefined();
});

it("lists every page of share links, not only the first", async () => {
  const tokens: string[] = [];
  setApiTransport(createRouterTransport((router) => {
    router.service(SessionService, {
      listSessionShares(request) {
        const token = request.page?.pageToken ?? "";
        tokens.push(token);
        return token === ""
          ? { shares: [{ id: "first", sessionId: "instance" }], page: { nextPageToken: "first" } }
          : { shares: [{ id: "second", sessionId: "instance", forkCheckpointId: "checkpoint" }], page: {} };
      },
    });
  }));
  const shares = await defaultOperations["agentInstances.shares.list"]({ id: "instance" }, {});
  expect(shares.map((share) => share.id)).toEqual(["first", "second"]);
  expect(tokens).toEqual(["", "first"]);
});
