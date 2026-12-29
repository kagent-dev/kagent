import { saveAgent } from "./state";
/**
 * The fixture backend, exercised through the same entry point the app uses.
 *
 * `api/operations.test.ts` proves the *client* against in-process services. This
 * proves the *fixtures*: that every operation the app can invoke is actually
 * served, that the three scenario axes still work, and that a write can be read
 * back. Those are different failures — a fake that is missing an RPC answers
 * `Unimplemented`, and nothing notices until someone opens the page it belongs to.
 * That is exactly the gap the two deleted REST-path suites existed to close, and
 * it did not go away when the paths did.
 *
 * The scenario is read from the URL here exactly as it is in a browser, so these
 * tests drive it the same way a person does.
 */

import { afterAll, afterEach, beforeAll, beforeEach, describe, expect, it } from "vitest";
import { ApiError } from "@/api/ApiError";
import { clearApiExtensions } from "@/api/extensionPoints";
import { Code, ConnectError } from "@connectrpc/connect";
import { invoke, operationIds } from "@/api/operations";
import type { OperationId, OperationInput } from "@/api/operations";
import { setApiTransport } from "@/api/transport";
import { mockTransport } from "./transport";
import { MOCK_INSTANCE_CREATOR } from "./fixtures";
import {
  DISPOSABLE_CHECKPOINT,
  SEEDED_CHECKPOINT,
  SEEDED_FORK_SHARE,
  SEEDED_FORK_SHARE_TOKEN,
  SEEDED_INSTANCE_SHARE,
} from "./state";

beforeAll(() => setApiTransport(mockTransport));
afterAll(() => setApiTransport(undefined));

/** The scenario, set the way a person sets it: in the URL. */
function setScenario(scenario: "ok" | "empty" | "error"): void {
  window.localStorage.clear();
  window.history.replaceState({}, "", `/?mock=${scenario}`);
}

beforeEach(() => setScenario("ok"));
afterEach(() => clearApiExtensions());

/**
 * A plausible input for every operation.
 *
 * `satisfies` is doing real work: an operation added to `OperationMap` without an
 * entry here fails to compile, so the sweep below cannot silently stop covering
 * the whole surface.
 */
for (const name of ["draft-assistant", "disposable-agent"]) saveAgent({name, namespace:"kagent", ref:`kagent/${name}`, resource:{metadata:{name, namespace:"kagent"},spec:{template:{inline:{description:"Inline fixture"}},harnessRef:{name:"k8s-agent"}}}});

const INPUTS = {
  "agents.list": {namespace:"kagent"},
  "agents.get": {namespace:"kagent", name:"k8s-agent-7f3a91c"},
  "agents.create": {namespace:"kagent", name:"swept-agent", resource:{metadata:{name:"swept-agent",namespace:"kagent"},spec:{template:{ref:{name:"note-taker"}},harnessRef:{name:"k8s-agent"}}}},
  "agents.update": {namespace:"kagent", name:"draft-assistant", resource:{metadata:{name:"draft-assistant",namespace:"kagent"},spec:{template:{inline:{description:"Changed inline"}},harnessRef:{name:"k8s-agent"}}}},
  "agents.delete": {namespace:"kagent", name:"disposable-agent"},

  "scheduledRuns.list": {},
  "scheduledRuns.get": { scheduledRunId: "c686bd1d-9124-4e96-8df7-000000000001" },
  "scheduledRuns.create": { requestId: "sweep-schedule", agent: { namespace: "kagent", name: "k8s-agent-7f3a91c" }, config: { prompt: "Report", schedule: "0 9 * * *" } },
  "scheduledRuns.update": { scheduledRunId: "c686bd1d-9124-4e96-8df7-000000000002", etag: "d686bd1d-9124-4e96-8df7-000000000002", config: { prompt: "Report", schedule: "0 9 * * *" } },
  "scheduledRuns.delete": { scheduledRunId: "c686bd1d-9124-4e96-8df7-000000000003" },
  "scheduledRuns.trigger": { scheduledRunId: "c686bd1d-9124-4e96-8df7-000000000001", requestId: "sweep-trigger" },
  "scheduledRuns.executions": { scheduledRunId: "c686bd1d-9124-4e96-8df7-000000000001" },
  "models.list": {},
  "catalog.list": { kind: "Model" },
  "catalog.apply": { kind: "Model", name: "swept-catalog-model", spec: { provider: "openAI" }, expectedRevision: "" },
  "catalog.delete": { kind: "Model", name: "meta/Llama-4", expectedRevision: "1" },
  "models.get": { namespace: "kagent", name: "default-model-config" },
  "models.create": {
    payload: { ref: "kagent/swept-model", spec: { model: "gpt-4.1", provider: "OpenAI" } },
  },
  "models.update": {
    namespace: "kagent",
    name: "swept-model",
    payload: { ref: "kagent/swept-model", spec: { model: "gpt-4.1", provider: "OpenAI" } },
  },
  "models.delete": { namespace: "kagent", name: "swept-model" },
  "models.providers": {},
  "models.providerModels": {},

  "mcpServers.list": {},
  "mcpServers.create": {
    payload: {
      type: "RemoteMCPServer" as const,
      remoteMCPServer: {
        metadata: { name: "swept-server", namespace: "kagent" },
        spec: {
          description: "a swept server",
          protocol: "STREAMABLE_HTTP" as const,
          url: "https://example.test/mcp",
          headersFrom: [],
        },
      },
    },
  },
  "mcpServers.delete": { namespace: "kagent", name: "swept-server" },
  "tools.list": {},

  "prompts.list": {},
  "prompts.get": { namespace: "kagent", name: "shared-fragments" },
  "prompts.create": {
    payload: { namespace: "kagent", name: "swept-prompts", data: { tone: "brisk" } },
  },
  "prompts.update": {
    namespace: "kagent",
    name: "swept-prompts",
    payload: { data: { tone: "brisker" } },
  },
  "prompts.delete": { namespace: "kagent", name: "swept-prompts" },

  "agentInstances.list": {},
  "agentInstances.get": {

    id: "6f1c9d20-1b7a-4a1e-9a3f-2c0d8e5b1a44",
  },
  "agentInstances.revert": { id: "6f1c9d20-1b7a-4a1e-9a3f-2c0d8e5b1a44" },
  "agentInstances.shares.list": {

    id: "6f1c9d20-1b7a-4a1e-9a3f-2c0d8e5b1a44",
  },
  // A conversation with a reply and no share yet: one has at most one, and
  // one nobody has spoken in has nothing to share.
  "agentInstances.shares.create": {
    id: "2b6e0c45-8a71-4f39-9d02-3c85f1a7e6d0",
  },
  "agentInstances.shares.update": { shareId: SEEDED_FORK_SHARE.id, allowFork: true },
  // The seeded read-only share, not one the sweep created or reads through: the
  // sweep runs everything at once, so stopping those would race it.
  "agentInstances.shares.revoke": { shareId: SEEDED_INSTANCE_SHARE.id },
  "agentInstances.shares.resolve": { token: SEEDED_FORK_SHARE_TOKEN },
  "agentInstances.shares.fork": { token: SEEDED_FORK_SHARE_TOKEN, requestId: "sweep-share-fork" },
  "agentInstances.create": {
    agent: { namespace: "kagent", name: "k8s-agent-7f3a91c" },
    // Required by the controller, and by the fixture backend for the same reason.
    requestId: "swept-create",
  },
  // A different instance again, for the reason above: this sweep runs everything at
  // once, and deleting one another operation is reading would be a race. This one is
  // touched by nothing else here.
  "agentInstances.delete": {

    // The scratch instance, which exists for this. It has to be one the mock caller
    // *created*: deleting is scoped to the creator exactly as reading is, so the
    // barely-written record this used to name — whose creator is nobody — now
    // answers NotFound, which is the controller's behaviour and not a fixture bug.
    id: "9c3b7e18-40d6-4a52-8b71-e2f05c96a3d7",
  },

  "harnesses.list": {},
  "harnesses.create": {
    namespace: "kagent",
    name: "made-up",
    resource: {
      metadata: { name: "made-up", namespace: "kagent" },
      spec: {
        kagent: {},
        substrate: {
          workerPoolRef: { name: "kagent-default" },
          snapshotPolicy: { location: "s3://ate-snapshots/kagent/" },
        },
      },
    },
  },
  // A harness nothing else here touches, so the concurrent sweep cannot race it.
  "harnesses.update": {
    namespace: "analytics",
    name: "reporting",
    resource: {
      metadata: { name: "reporting", namespace: "analytics" },
      spec: {
        kagent: {},
        substrate: {
          workerPoolRef: { name: "kagent-default" },
          snapshotPolicy: { location: "s3://ate-snapshots/kagent/" },
        },
      },
    },
  },
  "harnesses.delete": { namespace: "kagent", name: "made-up" },
  "agentTemplates.list": {},
  "agentTemplates.get": { namespace: "kagent", name: "k8s-agent-7f3a91c" },
  "agentTemplates.create": {
    namespace: "kagent",
    name: "swept-template",
    resource: {
      metadata: { name: "swept-template", namespace: "kagent" },
      spec: { modelConfig: { name: "default-model-config" } },
    },
  },
  "agentTemplates.update": {
    namespace: "kagent",
    name: "note-taker",
    resource: {
      metadata: { name: "note-taker", namespace: "kagent" },
      spec: { modelConfig: { name: "default-model-config" } },
    },
  },
  // A different template again: this sweep runs everything at once, and deleting
  // one another operation is reading would be a race.
  "agentTemplates.delete": { namespace: "kagent", name: "support-triage-2b91d0e" },

  "egressPolicies.list": {},
  "egressPolicies.get": { namespace: "kagent", name: "github-api" },
  "egressPolicies.create": {
    namespace: "kagent",
    name: "swept-policy",
    resource: {
      metadata: { name: "swept-policy", namespace: "kagent" },
      spec: { destinations: [{ origin: "https://swept.example.com" }] },
    },
  },
  // Sent without a resourceVersion, so it races nothing above.
  "egressPolicies.update": {
    namespace: "kagent",
    name: "internal-tools",
    resource: {
      metadata: { name: "internal-tools", namespace: "kagent" },
      spec: { destinations: [{ origin: "https://tools.example.com" }] },
    },
  },
  "egressPolicies.delete": { namespace: "platform", name: "package-mirrors" },
  "sandboxTemplates.list": {},

  "agentInstances.rename": {

    id: "6f1c9d20-1b7a-4a1e-9a3f-2c0d8e5b1a44",
    // A real name rather than an empty one: an empty name is valid and would prove
    // only that the call is wired, where this also proves the validation accepts
    // something a reader would type.
    name: "Renamed by the fixture suite",
  },

  // Forking reads the source and writes a new row, so it races nothing above.
  "agentInstances.fork": {
    id: "6f1c9d20-1b7a-4a1e-9a3f-2c0d8e5b1a44",
    requestId: "fixture-suite-fork",
    name: "Forked by the fixture suite",
  },

  /*
   * The seeded boundary, so forking one has something to fork without ordering this
   * suite: every operation here runs concurrently and none may depend on another.
   */
  "agentInstances.checkpoints.create": {
    id: "6f1c9d20-1b7a-4a1e-9a3f-2c0d8e5b1a44",
    requestId: "fixture-suite-checkpoint",
    expectedHeadTaskId: SEEDED_CHECKPOINT.headTaskId,
  },
  "agentInstances.checkpoints.list": { id: "6f1c9d20-1b7a-4a1e-9a3f-2c0d8e5b1a44" },
  "agentInstances.checkpoints.fork": {
    checkpointId: SEEDED_CHECKPOINT.id,
    requestId: "fixture-suite-checkpoint-fork",
    name: "Forked from a checkpoint by the fixture suite",
  },

  /*
   * The seeded boundary again. The disposable one is deleted below, and a rename
   * racing that delete would fail on a row that is legitimately gone; renaming the
   * seeded one only changes what the concurrent fork ends up titled.
   */
  "agentInstances.checkpoints.rename": {
    checkpointId: SEEDED_CHECKPOINT.id,
    name: "Renamed by the fixture suite",
  },

  // The disposable boundary: deleting the seeded one would race the fork case above.
  "agentInstances.checkpoints.delete": { checkpointId: DISPOSABLE_CHECKPOINT.id },

  "namespaces.list": {},
  "substrate.summary": {},
  "substrate.workerPools": { namespace: "kagent" },
  "substrate.actors": {},
  "substrate.workers": {},
} satisfies { [K in OperationId]: OperationInput<K> };

/** Runs one operation with the input above. */
function run(id: OperationId): Promise<unknown> {
  return invoke(id, INPUTS[id] as never);
}

describe("the fixture backend", () => {
  /*
   * Concurrently, because every call waits out the scenario's delay: serially this
   * would be one delay per operation for no extra coverage.
   */
  it("serves every operation the app can invoke", async () => {
    const failures = await Promise.all(
      operationIds.map(async (id) => {
        try {
          await run(id);
          return null;
        } catch (error) {
          return `${id}: ${(error as Error).message}`;
        }
      }),
    );

    expect(failures.filter(Boolean)).toEqual([]);
  });

  it("serves upstream substrate messages through the UI conversions", async () => {
    const [summary, page] = await Promise.all([
      invoke("substrate.summary", {}),
      invoke("substrate.actors", {}),
    ]);
    expect(summary.actorTemplates[0]).toMatchObject({
      name: "coder-template",
      phase: "Ready",
      workerSelector: "pool=kagent-default",
    });
    expect(summary.workerPools[0]).toMatchObject({ namespace: "kagent", name: "kagent-default", replicas: 3, ateomImage: "ghcr.io/ate-dev/ateom:1.4.0" });
    expect(page.actors.find((actor) => actor.actorId === "actor-7f21")).toMatchObject({
      atespace: "team-a", status: "Running", actorTemplateAtespace: "kagent", actorTemplateName: "coder-template",
    });
    expect(page.actors.find((actor) => actor.actorId === "actor-9c03")?.status).toBe("Suspending");
    expect(summary.actorStatusCounts).toContainEqual({ status: "Suspended", count: 2 });
    expect(summary.actorStatusCounts.some((entry) => entry.status === "Paused")).toBe(false);
    expect(page.actors.find((actor) => actor.actorId === "actor-5d17")?.status).toBe("Paused");
    expect(page.actors.find((actor) => actor.actorId === "actor-c3f5")?.status).toBe("Suspended");
  });

  it("preserves continuation through a worker page with no namespace matches", async () => {
    const first = await invoke("substrate.workers", { namespace: "platform", limit: 1 });
    expect(first.workers).toEqual([]);
    expect(first.nextPageToken).toBeDefined();
    const last = await invoke("substrate.workers", { namespace: "platform", limit: 1, pageToken: first.nextPageToken });
    expect(last.workers).toEqual([]);
    expect(last.nextPageToken).toBeUndefined();
  });

  /*
   * `models.providers` is two RPCs merged, and a merge with nothing on one side is
   * wired rather than exercised — so the fixtures carry one provider of each kind and
   * this asserts both arrive with the right provenance.
   */
  it("merges the providers an operator added with the ones the controller ships", async () => {
    const providers = await invoke("models.providers", {});

    const stock = providers.filter((provider) => provider.source === "stock");
    const configured = providers.filter((provider) => provider.source === "configured");
    expect(stock.length).toBeGreaterThan(0);
    expect(configured).toHaveLength(1);

    // A configured provider is a `ModelProviderConfig` resource, so its name is the
    // resource's name while its type is the provider enum. They differ, where for a
    // stock provider they are the same string — which is exactly what a picker keyed
    // on the wrong one of the two gets wrong.
    expect(configured[0].name).not.toBe(configured[0].type);
    expect(configured[0].endpoint).toBeTruthy();
    // No parameter lists: the controller reports none for a configured provider, and
    // every caller iterates them, so they are empty rather than absent.
    expect(configured[0].requiredParams).toEqual([]);
    expect(configured[0].optionalParams).toEqual([]);

    // The stock RPC must not also report it, or the picker shows it twice.
    expect(stock.map((provider) => provider.name)).not.toContain(configured[0].name);
  });

  it("lists the catalog's entries of one kind, and reports a controller without a catalog as such", async () => {
    const servers = await invoke("catalog.list", { kind: "MCPServer" });
    expect(servers.configured).toBe(true);
    expect(servers.entries.map((entry) => entry.name)).toEqual(["github", "docs"]);
    expect(servers.entries[0].spec).toMatchObject({ settings: { prefixMode: "always" } });

    const refuse = (code: Code) =>
      setApiTransport({ ...mockTransport, unary: () => Promise.reject(new ConnectError("no catalog", code)) });
    try {
      refuse(Code.FailedPrecondition);
      expect(await invoke("catalog.list", { kind: "Model" })).toEqual({ configured: false, entries: [] });
      refuse(Code.Unavailable);
      await expect(invoke("catalog.list", { kind: "Model" })).rejects.toBeInstanceOf(ApiError);
    } finally {
      setApiTransport(mockTransport);
    }
  });

  it("lists only the prompt libraries in the namespace asked about", async () => {
    const scoped = await invoke("prompts.list", { namespace: "platform" });
    expect(scoped.map((row) => ({ namespace: row.namespace, name: row.name }))).toEqual([
      { namespace: "platform", name: "incident-playbooks" },
    ]);

    const all = await invoke("prompts.list", {});
    expect(all.length).toBeGreaterThan(scoped.length);
  });

  describe("agent instance listing", () => {
    it("lists other people's instances only when asked", async () => {
      const mine = await invoke("agentInstances.list", {});
      const everyone = await invoke("agentInstances.list", {

        allCreators: true,
      });

      expect(everyone.length).toBeGreaterThan(mine.length);
      expect(mine.every((row) => row.creator === MOCK_INSTANCE_CREATOR)).toBe(true);
      expect(everyone.some((row) => row.creator !== MOCK_INSTANCE_CREATOR)).toBe(true);
    });

    it("lists conversations from targets in multiple namespaces", async () => {
      const rows = await invoke("agentInstances.list", {});
      expect(new Set(rows.map(row => row.agent?.split("/")[0])).size).toBeGreaterThan(1);
    });
  });

  describe("?mock=empty", () => {
    beforeEach(() => setScenario("empty"));

    it("empties the lists", async () => {
      expect(await invoke("models.list", {})).toEqual([]);
      expect(await invoke("namespaces.list", {})).toEqual([]);
    });

    it("answers a single resource with a 404, which is the state a page renders", async () => {
      await expect(
        invoke("models.get", { namespace: "kagent", name: "default-model-config" }),
      ).rejects.toMatchObject({ status: 404 });
    });
  });

  describe("?mock=error", () => {
    beforeEach(() => setScenario("error"));

    it("fails a read as the API would, and says it was asked to", async () => {
      const error = await invoke("models.list", {}).catch((reason: unknown) => reason);

      expect(error).toBeInstanceOf(ApiError);
      expect((error as ApiError).status).toBe(500);
      expect((error as ApiError).message).toContain("asked to fail");
      // Named so a failing screenshot says which call broke.
      expect((error as ApiError).message).toContain("ModelService/ListModelConfigs");
    });

    it("fails a write too, so a form's failure path is reachable", async () => {
      await expect(
        invoke("models.create", {
          payload: {
            ref: "kagent/never-created",
            spec: { model: "gpt-4.1", provider: "OpenAI" },
          },
        }),
      ).rejects.toBeInstanceOf(ApiError);
    });
  });
});

describe("harness writes follow the CRD", () => {
  const substrate = {
    workerPoolRef: { name: "kagent-default" },
    snapshotPolicy: { location: "s3://ate-snapshots/kagent/" },
  };
  const write = (name: string, spec: Record<string, unknown>, resourceVersion?: string) => ({
    namespace: "kagent",
    name,
    resource: { metadata: { name, namespace: "kagent", resourceVersion }, spec } as never,
  });

  it("accepts a built-in adapter with no image, as the release default", async () => {
    const created = await invoke("harnesses.create", write("rules-default", { codex: {}, substrate }));
    expect(created).toMatchObject({ runtime: "codex", workloadImage: "" });
  });

  it("refuses a bring-your-own harness with no image", async () => {
    await expect(
      invoke("harnesses.create", write("rules-byo", { byo: {}, workload: { command: ["/app"] }, substrate })),
    ).rejects.toMatchObject({ code: "InvalidArgument" });
  });

  it("refuses a missing snapshot location", async () => {
    await expect(
      invoke("harnesses.create", write("rules-snapshot", { kagent: {}, substrate: { workerPoolRef: { name: "p" } } })),
    ).rejects.toMatchObject({ code: "InvalidArgument" });
  });

  it("updates the spec and refuses a stale resourceVersion", async () => {
    const created = await invoke("harnesses.create", write("rules-update", { kagent: {}, substrate }));
    const version = created.resource.metadata.resourceVersion;
    const updated = await invoke("harnesses.update", write("rules-update", { claude: {}, substrate }, version));
    expect(updated.runtime).toBe("claude");

    await expect(
      invoke("harnesses.update", write("rules-update", { kagent: {}, substrate }, version)),
    ).rejects.toMatchObject({ code: "Aborted" });
  });

  it("lists the worker pools in one namespace", async () => {
    const pools = await invoke("substrate.workerPools", { namespace: "kagent" });
    expect(pools.map((pool) => pool.name)).toEqual(["kagent-default"]);
  });
});

describe("shares follow the controller", () => {
  const conversation = SEEDED_FORK_SHARE.agentInstanceId;
  /** Has a reply, and no share of its own unless an earlier test left one. */
  const replied = "2b6e0c45-8a71-4f39-9d02-3c85f1a7e6d0";
  const empty = "d4b02f87-3a55-4c18-9e6b-1f70c9a8e332";
  const shareReadOnly = async () => {
    for (const left of await invoke("agentInstances.shares.list", { id: replied })) {
      await invoke("agentInstances.shares.revoke", { shareId: left.id });
    }
    return invoke("agentInstances.shares.create", { id: replied });
  };
  const fork = (requestId: string, token: string) => invoke("agentInstances.shares.fork", { token, requestId });

  it("lists a conversation's one share with its link", async () => {
    const shares = await invoke("agentInstances.shares.list", { id: conversation });
    expect(shares).toEqual([expect.objectContaining({ id: SEEDED_FORK_SHARE.id, token: SEEDED_FORK_SHARE_TOKEN, allowFork: true })]);
  });

  it("refuses a second share of a conversation", async () => {
    await expect(invoke("agentInstances.shares.create", { id: conversation })).rejects.toMatchObject({ code: "AlreadyExists" });
  });

  it.each([
    ["read-only", false],
    ["to continue from", true],
  ])("refuses to share a conversation nobody has spoken in, %s", async (_case, allowFork) => {
    await expect(invoke("agentInstances.shares.create", { id: empty, allowFork })).rejects.toMatchObject({
      code: "FailedPrecondition",
    });
  });

  it("shows a link's holder which conversation it is, and nothing of how it is running", async () => {
    const shared = await invoke("agentInstances.shares.resolve", { token: SEEDED_FORK_SHARE_TOKEN });
    const owned = await invoke("agentInstances.get", { id: conversation });

    expect(shared).toMatchObject({ id: owned.id, name: owned.name, agent: owned.agent, createdAt: owned.createdAt });
    expect(owned.state).toBe("ready");
    expect(shared.state).not.toBe("ready");
    expect(shared.updatedAt).not.toBe(owned.updatedAt);
  });

  it("resolves a link to its conversation, and no link to none", async () => {
    expect((await invoke("agentInstances.shares.resolve", { token: SEEDED_FORK_SHARE_TOKEN })).id).toBe(conversation);
    await expect(invoke("agentInstances.shares.resolve", { token: "not-a-real-token" })).rejects.toMatchObject({ code: "PermissionDenied" });
  });

  it("continues through a link that allows it, and through no other", async () => {
    const readOnly = await shareReadOnly();
    await expect(fork("read-only-link", readOnly.token)).rejects.toMatchObject({ code: "PermissionDenied" });
    await expect(fork("unknown-link", "not-a-real-token")).rejects.toMatchObject({ code: "PermissionDenied" });

    const forked = await fork("fork-link", SEEDED_FORK_SHARE_TOKEN);
    expect(forked.id).not.toBe(conversation);
    expect((await fork("fork-link", SEEDED_FORK_SHARE_TOKEN)).id).toBe(forked.id);

    await invoke("agentInstances.shares.revoke", { shareId: readOnly.id });
    await expect(invoke("agentInstances.shares.resolve", { token: readOnly.token })).rejects.toMatchObject({ code: "PermissionDenied" });
  });
});
