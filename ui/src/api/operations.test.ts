import { RuntimeState, RuntimeOperation } from "@/generated/kagent/api/v1/runtime_pb";
import { ActorState, SnapshotStorageState } from "@/generated/api/ateapi/v1/ateapi_pb";
/**
 * Every operation, exercised against the real gRPC services running in-process.
 *
 * This replaces the two suites that checked REST paths against the fixture
 * backend. They existed because a client method whose endpoint had no handler
 * answered 404 and nothing noticed until someone wired it up; the same risk is
 * here, in a different shape — a method that names the wrong RPC, or reads a field
 * the message does not carry, fails only when a page asks for it.
 *
 * `createRouterTransport` serves the generated service descriptors in-process, so
 * a handler below *is* the controller as far as the client can tell: the message
 * it receives is the one the client encoded, and the message it returns is decoded
 * against the same descriptor. Getting the RPC or a field name wrong fails here.
 *
 * It goes in through `setApiTransport`, which replaces the *inner* transport only —
 * so the app's own interceptors still run above it, and the header-attaching and
 * transform wiring is exercised rather than bypassed. That is the same path the
 * fixtures take, which is the point: a substituted transport that skipped the chain
 * would let mock mode and live mode drift apart silently.
 *
 * What is asserted, deliberately, is *which operation ran, against what identity,
 * and what came back* — not the bytes. A test that pinned the wire format would
 * fail every time buf regenerated and prove nothing about the app.
 */

import { afterEach, describe, expect, it } from "vitest";
import { timestampFromDate } from "@bufbuild/protobuf/wkt";
import { Code, ConnectError, createRouterTransport } from "@connectrpc/connect";
import type { ConnectRouter } from "@connectrpc/connect";
import { ModelService } from "@/generated/kagent/api/v1/models_pb";
import { ToolService } from "@/generated/kagent/api/v1/tools_pb";
import { PromptTemplateService } from "@/generated/kagent/api/v1/prompts_pb";
import {
  SystemService,
} from "@/generated/kagent/api/v1/system_pb";
import {
  SessionService,
} from "@/generated/kagent/api/v1/sessions_pb";
import { CheckpointService } from "@/generated/kagent/api/v1/checkpoints_pb";
import { isNotFound } from "./ApiError";
import { KAGENT_API_VERSION } from "@/api/grpc/wire";
import { apiClient } from "./client";
import { clearApiExtensions } from "./extensionPoints";
import { registerAuthTokenSource, setApiTransport } from "./transport";
import { registerApiTransform } from "./extensionPoints";

/** Installs in-process services as the transport the client calls through. */
function serve(routes: (router: ConnectRouter) => void): void {
  setApiTransport(createRouterTransport(routes));
}

afterEach(() => {
  setApiTransport(undefined);
  clearApiExtensions();
});

describe("model configurations", () => {
  const modelConfigMessage = (name: string, model: string) => ({
    ref: { namespace: "kagent", name },
    resource: {
      apiVersion: KAGENT_API_VERSION,
      kind: "ModelConfig",
      value: {
        apiVersion: KAGENT_API_VERSION,
        kind: "ModelConfig",
        metadata: { name, namespace: "kagent" },
        spec: { model, provider: "OpenAI" },
      },
    },
  });

  it("reads the spec out of the resource and the ref from beside it", async () => {
    serve(({ service }) => {
      service(ModelService, {
        listModelConfigs: () => ({
          modelConfigs: [modelConfigMessage("default", "gpt-4.1")],
        }),
      });
    });

    expect(await apiClient.models.list()).toEqual([
      { ref: "kagent/default", spec: { model: "gpt-4.1", provider: "OpenAI" } },
    ]);
  });

  it("sends a whole ModelConfig resource on create, with the ref beside it", async () => {
    let received: unknown;
    serve(({ service }) => {
      service(ModelService, {
        createModelConfig: (request) => {
          received = request;
          return { modelConfig: modelConfigMessage("new", "gpt-4.1") };
        },
      });
    });

    await apiClient.models.create({
      ref: "kagent/new",
      apiKey: "sk-test",
      spec: { model: "gpt-4.1", provider: "OpenAI" },
    });

    expect(received).toMatchObject({
      ref: { namespace: "kagent", name: "new" },
      apiKey: "sk-test",
      resource: {
        kind: "ModelConfig",
        value: { metadata: { name: "new", namespace: "kagent" } },
      },
    });
  });

  /**
   * `api_key` is `optional string` on the update request, so omitted and empty are
   * different requests: omitted leaves the stored key alone, empty clears it. A
   * form that did not touch the key must not clear it.
   */
  it("omits the api key on update when the caller did not supply one", async () => {
    const seen: Array<string | undefined> = [];
    serve(({ service }) => {
      service(ModelService, {
        updateModelConfig: (request) => {
          seen.push(request.apiKey);
          return { modelConfig: modelConfigMessage("default", "gpt-4.1") };
        },
      });
    });

    const spec = { model: "gpt-4.1", provider: "OpenAI" };
    await apiClient.models.update("kagent", "default", { ref: "kagent/default", spec });
    await apiClient.models.update("kagent", "default", {
      ref: "kagent/default",
      spec,
      apiKey: "",
    });

    expect(seen).toEqual([undefined, ""]);
  });

  /**
   * One list on screen, two RPCs behind it. A picker offering only the stock
   * providers would hide whatever the operator added; one offering only the
   * configured providers would be empty on a fresh install.
   */
  it("merges the stock providers with the configured ones", async () => {
    serve(({ service }) => {
      service(ModelService, {
        listSupportedModelProviders: () => ({
          providers: [
            {
              name: "OpenAI",
              type: "openai",
              requiredParams: ["apiKey"],
              optionalParams: ["baseUrl"],
            },
          ],
        }),
        listConfiguredProviders: () => ({
          providers: [
            { name: "in-house", type: "openai", endpoint: "https://llm.internal" },
          ],
        }),
      });
    });

    expect(await apiClient.models.providers()).toEqual([
      {
        name: "OpenAI",
        type: "openai",
        requiredParams: ["apiKey"],
        optionalParams: ["baseUrl"],
        source: "stock",
      },
      {
        name: "in-house",
        type: "openai",
        requiredParams: [],
        optionalParams: [],
        source: "configured",
        endpoint: "https://llm.internal",
      },
    ]);
  });

  it("asks a configured provider's endpoint for its models, always with refresh", async () => {
    const requests: Array<{ providerName: string; refresh: boolean }> = [];
    serve(({ service }) => {
      service(ModelService, {
        listProviderModels: (request) => {
          requests.push({ providerName: request.providerName, refresh: request.refresh });
          return { provider: request.providerName, models: ["gpt-4.1", "team-a"] };
        },
      });
    });

    expect(await apiClient.models.discoverModels("in-house")).toEqual(["gpt-4.1", "team-a"]);
    expect(requests).toEqual([{ providerName: "in-house", refresh: true }]);
  });

  it("reads a null model list from the controller as no models", async () => {
    serve(({ service }) => {
      service(ModelService, { listProviderModels: () => ({ provider: "in-house" }) });
    });

    expect(await apiClient.models.discoverModels("in-house")).toEqual([]);
  });

  it("surfaces a refused or failed discovery", async () => {
    serve(({ service }) => {
      service(ModelService, {
        listProviderModels: () => {
          throw new ConnectError("endpoint down", Code.Unavailable);
        },
      });
    });

    await expect(apiClient.models.discoverModels("in-house")).rejects.toMatchObject({
      message: expect.stringContaining("endpoint down"),
    });
  });

  it("groups the model catalogue by provider, keeping the names the pickers read", async () => {
    serve(({ service }) => {
      service(ModelService, {
        listSupportedModels: () => ({
          providers: [
            {
              provider: "OpenAI",
              models: [
                { name: "gpt-4.1", functionCalling: true },
                { name: "o4-mini", functionCalling: false },
              ],
            },
          ],
        }),
      });
    });

    expect(await apiClient.models.providerModels()).toEqual({
      OpenAI: [
        { name: "gpt-4.1", function_calling: true },
        { name: "o4-mini", function_calling: false },
      ],
    });
  });
});

describe("tool servers and tools", () => {
  it("lists tool servers with the tools the controller discovered", async () => {
    serve(({ service }) => {
      service(ToolService, {
        listToolServers: () => ({
          toolServers: [
            {
              ref: "kagent/kagent-tool-server",
              groupKind: "RemoteMCPServer.api.kagent.dev",
              discoveredTools: [{ name: "k8s_get_resources", description: "read" }],
            },
          ],
        }),
      });
    });

    expect(await apiClient.mcpServers.list()).toEqual([
      {
        ref: "kagent/kagent-tool-server",
        groupKind: "RemoteMCPServer.api.kagent.dev",
        discoveredTools: [{ name: "k8s_get_resources", description: "read" }],
      },
    ]);
  });

  it("sends the server as a resource whose kind is the server type", async () => {
    let received: unknown;
    serve(({ service }) => {
      service(ToolService, {
        createToolServer: (request) => {
          received = request;
          return {
            resource: {
              apiVersion: KAGENT_API_VERSION,
              kind: "RemoteMCPServer",
              value: { metadata: { name: "extra", namespace: "kagent" } },
            },
          };
        },
      });
    });

    const created = await apiClient.mcpServers.create({
      type: "RemoteMCPServer",
      remoteMCPServer: {
        metadata: { name: "extra", namespace: "kagent" },
        spec: {
          description: "an extra server",
          protocol: "STREAMABLE_HTTP",
          url: "https://tools.internal",
          headersFrom: [],
        },
      },
    });

    expect(received).toMatchObject({
      type: "RemoteMCPServer",
      ref: { namespace: "kagent", name: "extra" },
      resource: { kind: "RemoteMCPServer", apiVersion: KAGENT_API_VERSION },
    });
    expect(created.ref).toBe("kagent/extra");
    expect(created.groupKind).toBe("RemoteMCPServer.api.kagent.dev");
    // Empty because it is: the controller has not handshaken with the server yet,
    // and inventing tools here would put unconfirmed ones on screen.
    expect(created.discoveredTools).toEqual([]);
  });

  /**
   * The tool rows are `database.Tool` marshalled to JSON and carried through the
   * envelope untouched — which is why their field names are snake-cased, and why
   * renaming them here would rename them away from what arrives.
   */
  it("reads a flat tool row straight out of the envelope", async () => {
    serve(({ service }) => {
      service(ToolService, {
        listTools: () => ({
          tools: [
            {
              resource: {
                apiVersion: "kagent.api/v1",
                kind: "Tool",
                value: {
                  id: "k8s_get_resources",
                  server_name: "kagent-tool-server",
                  group_kind: "RemoteMCPServer.api.kagent.dev",
                  created_at: "2026-01-01T00:00:00Z",
                  updated_at: "2026-01-01T00:00:00Z",
                  description: "read resources",
                },
              },
            },
          ],
        }),
      });
    });

    const [tool] = await apiClient.mcpServers.tools();
    expect(tool.id).toBe("k8s_get_resources");
    expect(tool.server_name).toBe("kagent-tool-server");
    expect(tool.deleted_at).toBeUndefined();
  });
});

describe("prompt libraries", () => {
  it("splits the ref into the namespace and name the pages read", async () => {
    serve(({ service }) => {
      service(PromptTemplateService, {
        listPromptTemplates: (request) => ({
          promptTemplates: [
            {
              ref: { namespace: request.namespace || "kagent", name: "house-style" },
              keyCount: 2,
              keys: ["tone", "format"],
            },
          ],
        }),
      });
    });

    expect(await apiClient.prompts.list("kagent")).toEqual([
      { namespace: "kagent", name: "house-style", keyCount: 2, keys: ["tone", "format"] },
    ]);
  });

  it("round-trips the fragments on an update", async () => {
    serve(({ service }) => {
      service(PromptTemplateService, {
        updatePromptTemplate: (request) => ({
          promptTemplate: { ref: request.ref, data: request.data },
        }),
      });
    });

    expect(
      await apiClient.prompts.update("kagent", "house-style", {
        data: { tone: "plain" },
      }),
    ).toEqual({ namespace: "kagent", name: "house-style", data: { tone: "plain" } });
  });
});

describe("the cluster", () => {
  it("lists namespaces with their phase", async () => {
    serve(({ service }) => {
      service(SystemService, {
        listNamespaces: () => ({
          namespaces: [
            { name: "kagent", status: "Active" },
            { name: "retired-team", status: "Terminating" },
          ],
        }),
      });
    });

    const namespaces = await apiClient.namespaces.list();
    // Phase matters to a picker: a Terminating namespace is not a create target.
    expect(namespaces.find((row) => row.name === "retired-team")?.status).toBe(
      "Terminating",
    );
  });

  it("returns the substrate inventory, and a partial-data warning as a warning", async () => {
    serve(({ service }) => {
      service(SystemService, {
        getSubstrateSummary: () => ({
          ateApiError: "ate-api list calls failed",
          workerPools: [
            {
              ref: { namespace: "kagent", name: "pool" },
              resource: {
                apiVersion: "ate.dev/v1", kind: "WorkerPool",
                value: {
                  metadata: { namespace: "kagent", name: "pool" },
                  spec: { replicas: 2, workerImage: "ateom:1" },
                  status: { replicas: 1, readyReplicas: 1 },
                },
              },
            },
          ],
          actorTemplates: [
            {
              metadata: { atespace: "kagent", name: "tpl", uid: "golden-actor" },
              status: {
                goldenSnapshotStatus: {
                  goldenTag: { atespace: "ate-golden", name: "golden" },
                },
              },
              workerSelector: { matchLabels: { zone: "east", pool: "agents" } },
            },
          ],
        }),
        listSubstrateActors: () => ({
          actors: [{
            metadata: { name: "a1", atespace: "kagent", version: 3n },
            actorTemplate: { atespace: "team", name: "tpl", uid: "template-uid" },
            status: {
              state: ActorState.RUNNING,
              workerAssignment: {
                workerNamespace: "kagent",
                workerPod: "worker-0",
                workerPool: "pool",
                workerPodIps: ["10.0.0.1", "fd00::1"],
              },
              snapshots: [
                { generation: 2, uuid: "next-snapshot", durableSnapshot: { state: SnapshotStorageState.PENDING } },
                { generation: 1, durableSnapshot: { state: SnapshotStorageState.COMPLETED, object: { snapshotUri: "s3://snapshot" } } },
              ],
            },
          }],
        }),
      });
    });

    const [summary, actors] = await Promise.all([apiClient.substrate.summary(), apiClient.substrate.actors({})]);
    expect(summary.workerPools).toEqual([{ namespace: "kagent", name: "pool", replicas: 2, ateomImage: "ateom:1" }]);
    expect(summary.actorTemplates[0]).toEqual({
      atespace: "kagent",
      name: "tpl",
      phase: "Ready",
      goldenTag: "ate-golden/golden",
      workerSelector: "pool=agents,zone=east",
    });
    // The request succeeded; the runtime halves may be incomplete. That is a
    // message to put beside the data, not an error to throw.
    expect(summary.ateApiError).toMatch(/ate-api/);
    expect(actors.actors[0]).toEqual({
      actorId: "a1",
      atespace: "kagent",
      status: "Running",
      actorTemplateAtespace: "team",
      actorTemplateName: "tpl",
      ateomPodNamespace: "kagent",
      ateomPodName: "worker-0",
      ateomPodIp: "10.0.0.1",
      latestSnapshot: "s3://snapshot",
      workerPoolName: "pool",
      inProgressSnapshot: "next-snapshot",
      version: 3,
    });
  });

  it.each([
    { goldenSnapshotStatus: undefined, phase: "Pending" },
    { goldenSnapshotStatus: { errorMessage: "warmup failed" }, phase: "Failed" },
    {
      goldenSnapshotStatus: {
        errorMessage: "warmup failed",
        goldenTag: { atespace: "ate-golden", name: "golden" },
      },
      phase: "Failed",
    },
  ])(
    "derives template phase $phase from upstream status",
    async ({ goldenSnapshotStatus, phase }) => {
      serve(({ service }) => {
        service(SystemService, {
          getSubstrateSummary: () => ({
            actorTemplates: [
              {
                metadata: { atespace: "kagent", name: "tpl" },
                status: { goldenSnapshotStatus },
              },
            ],
          }),
        });
      });
      const { actorTemplates } = await apiClient.substrate.summary();
      expect(actorTemplates[0].phase).toBe(phase);
      expect(actorTemplates[0].workerSelector).toBeUndefined();
    },
  );

  it.each([
    [ActorState.UNSPECIFIED, "Unknown"],
    [ActorState.RESUMING, "Resuming"],
    [ActorState.RUNNING, "Running"],
    [ActorState.SUSPENDING, "Suspending"],
    [ActorState.SUSPENDED, "Suspended"],
    [ActorState.CRASHED, "ACTOR_STATE_CRASHED"],
    [ActorState.DELETING, "ACTOR_STATE_DELETING"],
    [ActorState.REVERTING, "Reverting"],
    [99 as ActorState, "99"],
  ])("preserves the actor status label for state %s", async (state, label) => {
    serve(({ service }) => {
      service(SystemService, {
        listSubstrateActors: () => ({
          actors: [{ metadata: { name: "a1" }, status: { state } }],
        }),
      });
    });
    const page = await apiClient.substrate.actors({});
    expect(page.actors[0].status).toBe(label);
  });

  it("rejects worker pools without a resource instead of displaying empty columns", async () => {
    const inventory = () => ({
      workerPools: [{ ref: { namespace: "kagent", name: "pool" } }],
    });
    serve(({ service }) => {
      service(SystemService, { getSubstrateSummary: inventory });
    });
    await expect(apiClient.substrate.summary()).rejects.toMatchObject({ kind: "parse" });
  });

  it.each([
    [ActorState.SUSPENDED, "Paused"],
    [ActorState.RUNNING, "Running"],
  ])("derives pause from snapshot locality only while suspended (%s)", async (state, label) => {
    serve(({ service }) => {
      service(SystemService, {
        listSubstrateActors: () => ({
          actors: [{ metadata: { name: "a1" }, status: {
            state,
            snapshots: [
              { generation: 2, locality: "node-1" },
              { generation: 1, durableSnapshot: { state: SnapshotStorageState.COMPLETED, object: { snapshotUri: "s3://old" } } },
            ],
          } }],
        }),
      });
    });
    const page = await apiClient.substrate.actors({});
    expect(page.actors[0].status).toBe(label);
    expect(page.actors[0].inProgressSnapshot).toBeUndefined();
  });

  // Proto3 cannot tell an unset string from an empty one, and an empty warning
  // renders as a warning with no text in it.
  it("reads an empty warning as no warning", async () => {
    serve(({ service }) => {
      service(SystemService, {
        getSubstrateSummary: () => ({ ateApiError: "" }),
      });
    });
    expect((await apiClient.substrate.summary()).ateApiError).toBeUndefined();
  });

  it("passes independent namespace and atespace filters through", async () => {
    const asked: { namespace: string; atespace: string }[] = [];
    serve(({ service }) => {
      service(SystemService, {
        getSubstrateSummary: (request) => {
          asked.push({ namespace: request.namespace, atespace: request.atespace });
          return {};
        },
      });
    });

    await apiClient.substrate.summary({ namespace: "kagent", atespace: "team-a" });
    await apiClient.substrate.summary();
    expect(asked).toEqual([{ namespace: "kagent", atespace: "team-a" }, { namespace: "", atespace: "" }]);
  });

  it("reads the summary's counts rather than counting rows", async () => {
    serve(({ service }) => {
      service(SystemService, {
        getSubstrateSummary: () => ({
          workerPools: [
            {
              ref: { namespace: "kagent", name: "pool" },
              resource: {
                apiVersion: "ate.dev/v1", kind: "WorkerPool",
                value: {
                  metadata: { namespace: "kagent", name: "pool" },
                  spec: { replicas: 2, workerImage: "ateom:1" },
                  status: { replicas: 1, readyReplicas: 1 },
                },
              },
            },
          ],
          actorTemplates: [
            {
              metadata: { atespace: "kagent", name: "tpl", uid: "golden-actor" },
              status: {
                goldenSnapshotStatus: {
                  goldenTag: { atespace: "ate-golden", name: "golden" },
                },
              },
              workerSelector: { matchLabels: { zone: "east", pool: "agents" } },
            },
          ],
          actorCount: 410110n,
          workerCount: 900n,
          runningActorCount: 12n,
          busyWorkerCount: 11n,
          actorStatusCounts: [
            { state: ActorState.CRASHED, count: 410098n },
            { state: ActorState.RUNNING, count: 12n },
          ],
          computedAt: timestampFromDate(new Date("2026-09-04T12:00:00Z")),
        }),
      });
    });

    const summary = await apiClient.substrate.summary();
    // `int64` on the wire: a count that stayed a bigint formats as "410110n" and
    // arithmetic against it throws.
    expect(summary.workerPools).toEqual([{ namespace: "kagent", name: "pool", replicas: 2, ateomImage: "ateom:1" }]);
    expect(summary.actorTemplates[0].phase).toBe("Ready");
    expect(summary.actorCount).toBe(410110);
    expect(summary.runningActorCount).toBe(12);
    expect(summary.busyWorkerCount).toBe(11);
    expect(summary.actorStatusCounts).toEqual([
      { status: "ACTOR_STATE_CRASHED", count: 410098 },
      { status: "Running", count: 12 },
    ]);
    expect(summary.computedAt).toBe("2026-09-04T12:00:00.000Z");
  });

  // `PageRequest`/`PageResponse`, the shape every other paged read on this API uses.
  it("sends the page size and token, and reads the next token back", async () => {
    const asked: {
      atespace: string;
      limit: number;
      pageToken: string;
    }[] = [];
    serve(({ service }) => {
      service(SystemService, {
        listSubstrateActors: (request) => {
          asked.push({
            atespace: request.atespace,
            limit: request.page?.limit ?? 0,
            pageToken: request.page?.pageToken ?? "",
          });
          return {
            actors: [{
              metadata: { name: "a1", version: 3n },
              status: { state: ActorState.RUNNING },
            }],
            page: { nextPageToken: "cursor-2" },
          };
        },
      });
    });

    const page = await apiClient.substrate.actors({
      atespace: "kagent",
      limit: 100,
      pageToken: "cursor-1",
    });
    expect(asked).toEqual([
      {
        atespace: "kagent",
        limit: 100,
        pageToken: "cursor-1",
      },
    ]);
    expect(page.actors[0].actorId).toBe("a1");
    expect(page.actors[0].status).toBe("Running");
    expect(page.actors[0].version).toBe(3);
    expect(page.actors[0].ateomPodName).toBeUndefined();
    expect(page.nextPageToken).toBe("cursor-2");
  });

  it.each([
    { ips: ["10.0.0.1", "fd00::1"], primary: "10.0.0.1" },
    { ips: ["fd00::1", "10.0.0.1"], primary: "fd00::1" },
    { ips: [], primary: undefined },
    { ips: undefined, primary: undefined },
  ])("reads the worker's primary IP from $ips", async ({ ips, primary }) => {
    serve(({ service }) => {
      service(SystemService, {
        listSubstrateWorkers: () => ({
          workers: [{ workerNamespace: "kagent", workerPool: "pool", workerPod: "w0", status: ips ? { ips } : undefined }],
        }),
      });
    });

    const page = await apiClient.substrate.workers({});
    expect(page.workers[0].ip).toBe(primary);
  });

  // Absent rather than empty, so "there is more" is a question about presence: an
  // empty token sent back as the next page would re-read page one for ever.
  it("reads the last page's empty token as no next page", async () => {
    serve(({ service }) => {
      service(SystemService, {
        listSubstrateWorkers: () => ({
          workers: [{ workerNamespace: "kagent", workerPool: "pool", workerPod: "w0" }],
          page: { nextPageToken: "" },
        }),
      });
    });

    const page = await apiClient.substrate.workers({ limit: 100 });
    expect(page.nextPageToken).toBeUndefined();
    expect(page.workers).toHaveLength(1);
  });
});

/**
 * The seam a deployment reshapes calls through, exercised end to end rather than
 * by calling the appliers directly: a transform that is registered but never
 * reached is the failure worth catching, and it is invisible to a unit test of the
 * registry.
 */
describe("transforms reaching the wire", () => {
  /**
   * The interceptors live above the transport rather than inside it precisely so a
   * substituted one cannot skip them. This is the test that says so: the transport
   * here is a router, not the network, and the bearer token still arrives.
   */
  it("attaches the bearer token through a substituted transport", async () => {
    const seen: Array<string | null> = [];
    serve(({ service }) => {
      service(SystemService, {
        listNamespaces: (_request, context) => {
          seen.push(context.requestHeader.get("Authorization"));
          return { namespaces: [] };
        },
      });
    });

    await apiClient.namespaces.list();
    const undo = registerAuthTokenSource(() => "tok-bearer");
    await apiClient.namespaces.list();
    undo();
    await apiClient.namespaces.list();

    // Nothing before the source is registered, and nothing after it is removed —
    // an empty `Authorization` header is refused outright by some proxies, so the
    // absence matters as much as the presence.
    expect(seen).toEqual([null, "Bearer tok-bearer", null]);
  });

  it("lets a transform target one operation and leave the others alone", async () => {
    const seen: Record<string, string | null> = {};
    serve(({ service }) => {
      service(SystemService, {
        listNamespaces: (_request, context) => {
          seen.namespaces = context.requestHeader.get("X-Tenant");
          return { namespaces: [] };
        },
      });
      service(ModelService, {
        listModelConfigs: (_request, context) => {
          seen.models = context.requestHeader.get("X-Tenant");
          return { modelConfigs: [] };
        },
      });
    });

    registerApiTransform({
      name: "tenant",
      request: (context) =>
        context.endpoint === "models.list"
          ? { ...context, headers: { ...context.headers, "X-Tenant": "eu-1" } }
          : context,
    });

    await apiClient.models.list();
    await apiClient.namespaces.list();
    expect(seen).toEqual({ models: "eu-1", namespaces: null });
  });
});

/*
 * Agent instances differ from everything above in one structural way: an instance
 * is a row in the controller's own database rather than a custom resource, so
 * nothing arrives inside a `StructuredObject` and there is no envelope to unwrap.
 * These cover enum decoding, pagination, and ID-based addressing.
 */
describe("agent instances", () => {
  const INSTANCE_ID = "6f1c9d20-1b7a-4a1e-9a3f-2c0d8e5b1a44";

  function instanceMessage(overrides: Record<string, unknown> = {}) {
    return {
      id: INSTANCE_ID,
      contextId: INSTANCE_ID,
      creator: "alice@example.com",
      agent: { ref: { namespace: "kagent", name: "k8s-agent-7f3a91c" }, uid: "agent-uid" },
      preparedRevision: "rev-7f3a91c",
      a2aAuthority: "k8s-agent.kagent.svc:8080",
      state: RuntimeState.READY,
      operation: RuntimeOperation.NONE,
      createdAt: { seconds: 1767225600n, nanos: 0 },
      updatedAt: { seconds: 1767225600n, nanos: 0 },
      ...overrides,
    };
  }

  it("reads the two enums as words, and the refs as namespace/name", async () => {
    serve(({ service }) => {
      service(SessionService, {
        listSessions: () => ({
          sessions: [
            instanceMessage(),
            instanceMessage({
              id: "b28e4f13-5c66-4d90-8f2b-77a1e9c34d05",
              state: RuntimeState.SUSPENDED,
              operation: RuntimeOperation.RESUME,
            }),
          ],
          page: {},
        }),
      });
    });

    const rows = await apiClient.agentInstances.list();
    // Look up each row by ID because this test covers decoding, not ordering.
    const ready = rows.find((row) => row.id === INSTANCE_ID);
    const suspended = rows.find((row) => row.id.startsWith("b28e"));

    expect(ready?.contextId).toBe(INSTANCE_ID);
    expect(ready?.state).toBe("ready");
    expect(ready?.operation).toBe("unspecified");
    expect(ready?.agent).toBe("kagent/k8s-agent-7f3a91c");
    expect(ready?.createdAt).toBe("2026-01-01T00:00:00.000Z");

    expect(suspended?.state).toBe("suspended");
    expect(suspended?.operation).toBe("resume");
  });

  /*
   * The failure this exists for: a controller newer than this build sends an enum
   * member the generated code has never heard of. The lookup yields `undefined`,
   * and an undefined state renders as an empty cell — a row that looks like the UI
   * failed to read it rather than one whose state this build cannot name.
   */
  it("names an enum value it does not recognise rather than dropping it", async () => {
    serve(({ service }) => {
      service(SessionService, {
        listSessions: () => ({
          // 99 is not a member of either enum. Cast because the generated type
          // describes the proto this build compiled against, which is exactly the
          // assumption under test.
          sessions: [
            instanceMessage({ state: 99, operation: 98 } as Record<string, unknown>),
          ],
          page: {},
        }),
      });
    });

    const [row] = await apiClient.agentInstances.list();
    expect(row.state).toBe("unknown");
    expect(row.operation).toBe("unknown");
  });

  /*
   * Proto3 cannot tell an unset string from an empty one, so every optional field
   * arrives as `""`. Left alone, an instance still being created would render an
   * empty A2A authority as though it had one — a blank where "not reported" belongs.
   */
  it("reports an unset field as absent rather than as an empty string", async () => {
    serve(({ service }) => {
      service(SessionService, {
        listSessions: () => ({
          sessions: [
            instanceMessage({
              agent: undefined,
              preparedRevision: "",
              a2aAuthority: "",
              createdAt: undefined,
              state: RuntimeState.CREATING,
              operation: RuntimeOperation.CREATE,
            }),
          ],
          page: {},
        }),
      });
    });

    const [row] = await apiClient.agentInstances.list();
    expect(row.agent).toBeUndefined();
    expect(row.preparedRevision).toBeUndefined();
    expect(row.a2aAuthority).toBeUndefined();
    expect(row.createdAt).toBe("");
    expect(row.failure).toBeUndefined();
  });

  it("keeps a failure the controller sent with nothing in it", async () => {
    serve(({ service }) => {
      service(SessionService, {
        listSessions: () => ({
          sessions: [
            instanceMessage({
              state: RuntimeState.FAILED,
              // Present, and empty. The message being there is the only signal that
              // something went wrong, so the presence must survive the conversion
              // even when neither half has any text in it.
              failure: { reason: "", message: "" },
            }),
          ],
          page: {},
        }),
      });
    });

    const [row] = await apiClient.agentInstances.list();
    expect(row.failure).toEqual({ reason: undefined, message: undefined });
  });

  /*
   * The list is paged and the page a reader sees must not be the first one only.
   * The controller answers at most 100 rows and hands back a token; a client that
   * ignored it would show a hundred instances out of three hundred and say nothing
   * about the rest.
   */
  it("follows the page token until the controller stops handing one back", async () => {
    const tokensSeen: string[] = [];
    serve(({ service }) => {
      service(SessionService, {
        listSessions: (request) => {
          tokensSeen.push(request.page?.pageToken ?? "");
          if (!request.page?.pageToken) {
            return {
              sessions: [instanceMessage()],
              page: { nextPageToken: "page-2" },
            };
          }
          return {
            sessions: [
              instanceMessage({ id: "b28e4f13-5c66-4d90-8f2b-77a1e9c34d05" }),
            ],
            page: {},
          };
        },
      });
    });

    const rows = await apiClient.agentInstances.list();
    expect(rows).toHaveLength(2);
    expect(tokensSeen).toEqual(["", "page-2"]);
  });

  /*
   * A server that keeps handing back the token it was given would otherwise re-read
   * the same page until the page cap, taking fifty round trips to produce fifty
   * copies of the same rows. Caught where the reason is still legible.
   */
  it("refuses a page token that does not advance", async () => {
    serve(({ service }) => {
      service(SessionService, {
        listSessions: () => ({
          sessions: [instanceMessage()],
          page: { nextPageToken: "stuck" },
        }),
      });
    });

    await expect(apiClient.agentInstances.list()).rejects.toThrow(
      /repeated the same page/,
    );
  });

  it("asks for other people's instances only when told to", async () => {
    const asked: boolean[] = [];
    serve(({ service }) => {
      service(SessionService, {
        listSessions: (request) => {
          asked.push(request.allCreators);
          return { sessions: [], page: {} };
        },
      });
    });

    await apiClient.agentInstances.list();
    await apiClient.agentInstances.list({ allCreators: true });
    expect(asked).toEqual([false, true]);
  });

  it("addresses one instance by id, and reports a missing one as a 404", async () => {
    const asked: { id: string }[] = [];
    serve(({ service }) => {
      service(SessionService, {
        getSession: (request) => {
          asked.push({ id: request.sessionId });
          if (request.sessionId !== INSTANCE_ID) {
            throw new ConnectError("no such instance", Code.NotFound);
          }
          return { session: instanceMessage() };
        },
      });
    });

    const instance = await apiClient.agentInstances.get(INSTANCE_ID);
    expect(instance.id).toBe(INSTANCE_ID);
    expect(asked[0]).toEqual({ id: INSTANCE_ID });

    const missing = await apiClient.agentInstances
      .get("b28e4f13-5c66-4d90-8f2b-77a1e9c34d05")
      .catch((error: unknown) => error);
    expect(isNotFound(missing)).toBe(true);
  });

  it("reverts through the existing Session RPC", async () => {
    let received: string | undefined;
    serve(({ service }) => {
      service(SessionService, {
        revertSession: (request) => {
          received = request.sessionId;
          return { session: instanceMessage({ state: RuntimeState.SUSPENDED }) };
        },
      });
    });
    const reverted = await apiClient.agentInstances.revert(INSTANCE_ID);
    expect(received).toBe(INSTANCE_ID);
    expect(reverted.state).toBe("suspended");
  });

});

describe("session shares", () => {
  it("creates a share that allows forking and reads back its link", async () => {
    serve(({ service }) => {
      service(SessionService, {
        createSessionShare: (request) => {
          expect(request.sessionId).toBe("session");
          expect(request.allowFork).toBe(true);
          return {
            share: { id: "share", sessionId: request.sessionId, token: "token", allowFork: true },
            token: "token",
          };
        },
      });
    });

    const created = await apiClient.agentInstances.shares.create("session", { allowFork: true });
    expect(created).toEqual({
      id: "share",
      agentInstanceId: "session",
      token: "token",
      allowFork: true,
      outOfDate: false,
      sharedAt: "",
      createdAt: "",
    });
  });

  it("resolves a link and forks through it by sending only the link", async () => {
    serve(({ service }) => {
      service(SessionService, {
        listSessions: (_request, context) => {
          expect(context.requestHeader.get("X-Share-Token")).toBe("token");
          return { sessions: [{ id: "session" }] };
        },
      });
      service(CheckpointService, {
        forkSession: (request, context) => {
          expect(context.requestHeader.get("X-Share-Token")).toBe("token");
          expect(request.checkpointId).toBe("");
          expect(request.requestId).toBe("request");
          return { session: { id: "fork" } };
        },
      });
    });

    expect((await apiClient.agentInstances.shares.resolve("token")).id).toBe("session");
    expect((await apiClient.agentInstances.shares.fork("token", "request")).id).toBe("fork");
  });
});
