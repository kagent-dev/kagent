import { RuntimeState, RuntimeOperation } from "@/generated/kagent/api/v1/runtime_pb";
import { AgentService } from "@/generated/kagent/api/v1/agents_pb";
import type { Agent } from "@/api/domain/agents";
import { randomId } from "@/api/randomId";
import { KAGENT_API_VERSION } from "@/api/grpc/wire";
import { ActorState, SnapshotStorageState, type WorkerSchema, type ActorSchema } from "@/generated/api/ateapi/v1/ateapi_pb";
import type { ActorTemplateSchema } from "@/generated/api/ateapi/v1/ateapi_pb";
import { AccessRequestService, AccessRequestSchema, SessionAccessSchema, type BlockerReportSchema, type AccessRequest } from "@/generated/kagent/api/v1/access_requests_pb";
import { ScheduledRunService, ScheduledRunSchema, ScheduledRunExecutionSchema, ScheduledRunExecutionState, type ScheduledRun } from "@/generated/kagent/api/v1/scheduled_runs_pb";
/**
 * The mock backend, as a gRPC transport.
 *
 * The controller's application API is gRPC now, so the fixtures have to be served
 * over the same thing the app calls: a `Transport`. `setApiTransport` in
 * `@/api/transport` substitutes the one every operation goes through, which means
 * the fake sits exactly where the network used to and *no service worker is in the
 * path at all* for the API.
 *
 * That is a better arrangement than intercepting the request, not merely a
 * cheaper one. A service worker cannot see a request it does not proxy, and
 * answering gRPC-Web on the wire means reimplementing length-prefixed framing and
 * trailers — a lot of machinery whose only product is a byte stream that connect
 * immediately decodes back into the object this file already has. Returning the
 * message is the whole job.
 *
 * ## Why this is hand-written and not `createRouterTransport`
 *
 * Connect ships `createRouterTransport`, which serves real service
 * implementations in-process and would give typed handlers for free. It is the
 * right tool for the unit suite (`src/api/operations.test.ts` uses it) and the
 * wrong one here, for a reason worth writing down before someone converts this
 * file to it: a router transport round-trips every message through protobuf
 * serialisation, and `google.protobuf.Struct` cannot encode `undefined`. Every
 * resource here travels inside a `StructuredObject`, whose `value` is a Struct —
 * and a form draft produces an `undefined` field easily (an optional input nobody
 * filled in). So a create that a real gRPC-Web call accepts would throw inside the
 * fake, and the error would look like a fixture bug while being a serialisation
 * one. Handing the message over by reference sidesteps the whole class.
 *
 * ## What it answers, and what it refuses
 *
 * A call is dispatched on `service.typeName/method.name`, so the table below reads
 * as the controller's own API surface — `kagent.api.v1.ModelService/ListModelConfigs`
 * and so on. An RPC with no entry answers `Unimplemented` naming itself, and
 * `stream` throws for the same reason: nothing in this app streams over gRPC yet,
 * and a silently empty stream is a fixture that lies.
 *
 * ## The three axes still apply
 *
 * Every call goes through `settle()`, so `?mock=slow` waits, `?mock=error` fails
 * and `?mock=empty` empties — see `scenario.ts`. Failure is a `ConnectError`
 * rather than an invented shape, so the pages see the same `ApiError` they would
 * see from a real failure (`fromConnectError` in `@/api/ApiError`), and a
 * single-resource read under `empty` answers `NotFound` because that — not an
 * empty body — is the state a detail page has to handle.
 *
 * ## The transforms are not this file's business
 *
 * `setApiTransport` substitutes the *inner* transport, and `withApiInterceptors`
 * in `@/api/transport` wraps whichever one is in force — so the bearer token and
 * every registered request transform have already been applied by the time a call
 * arrives here, exactly as they are in production. That matters for one fake in
 * particular: a share link is spent by a transform putting `X-Share-Token` on the
 * call, and `GetSession` refuses a token it never issued. Applying the transforms
 * again here would be a second implementation of the same thing, and two
 * implementations drift — so the header is simply read from the call.
 *
 * ## Counting what a page asked for
 *
 * Calls are tallied per RPC on `window.__kagentMockCalls`, because a browser test
 * that wants to know whether a page polled has nothing else to look at: under a
 * substituted transport there is no request on the wire to observe. See
 * `publishCallCounts` at the foot of this file.
 */

import { create } from "@bufbuild/protobuf";
import type {
  DescMessage,
  DescMethodUnary,
  JsonObject,
  MessageInitShape,
  MessageShape,
} from "@bufbuild/protobuf";
import { timestampFromDate } from "@bufbuild/protobuf/wkt";
import { parseSchedule } from "@/components/scheduled-runs/scheduleTiming";
import { Code, ConnectError } from "@connectrpc/connect";
import type { Transport, UnaryResponse } from "@connectrpc/connect";
import { HarnessService } from "@/generated/kagent/api/v1/harnesses_pb";
import { AgentTemplateService } from "@/generated/kagent/api/v1/agent_templates_pb";
import { ModelService } from "@/generated/kagent/api/v1/models_pb";
import { ToolService } from "@/generated/kagent/api/v1/tools_pb";
import { PromptTemplateService } from "@/generated/kagent/api/v1/prompts_pb";
import { EgressPolicyService } from "@/generated/kagent/api/v1/egress_policies_pb";
import { SandboxTemplateService } from "@/generated/kagent/api/v1/sandbox_templates_pb";
import {
  destinationProblems,
  specProblems,
  type EgressPolicy,
  type EgressPolicyResource,
} from "@/api/domain/egressPolicies";
import {
  SystemService,
} from "@/generated/kagent/api/v1/system_pb";
import {
  CheckpointService,
  CheckpointState as PbCheckpointState,
} from "@/generated/kagent/api/v1/checkpoints_pb";
import {
  SessionService,
  type SessionSchema,
} from "@/generated/kagent/api/v1/sessions_pb";
import type { ResourceReferenceSchema } from "@/generated/kagent/api/v1/common_pb";
import type {
  AgentInstance,
  AgentInstanceOperation,
  AgentInstanceState,
} from "@/api/domain/agentInstances";
import type { Harness } from "@/api/domain/harnesses";
import type { AgentTemplate } from "@/api/domain/agentTemplates";
import type {
  SubstrateActorEntry,
  SubstrateActorTemplateEntry,
  SubstrateWorkerEntry,
  SubstrateWorkerPoolEntry,
} from "@/api/domain/substrate";
import type { ModelConfig, ModelConfigSpec } from "@/api/domain/models";
import type { PromptTemplateDetail } from "@/api/domain/prompts";
import {
  SCENARIO_DELAY_MS,
  currentAuthScenario,
  currentScenario,
  type MockScenario,
} from "./scenario";
import {
  MOCK_INSTANCE_CREATOR,
  mockNamespaces,
  mockSandboxTemplates,
  mockProviderModels,
  mockProviders,
  mockSubstrateInventory,
  mockTools,
} from "./fixtures";
import {
  agentInstanceRef,
  allAgentInstances,
  allAgentTemplates,
  allAgents,
  saveAgent,
  allEgressPolicies,
  saveEgressPolicy,
  deleteEgressPolicy,
  allModels,
  allPromptDetails,
  allPromptSummaries,
  allToolServers,
  markDeleted,
  allHarnesses,
  saveHarness,
  promptRef,
  saveAgentInstance,
  saveAgentTemplate,
  createInstanceShare,
  instanceShareForToken,
  readInstanceShares,
  revokeInstanceShare,
  updateInstanceShare,
  type MockInstanceShare,
  saveModel,
  savePrompt,
  saveToolServer,
  checkpointById,
  deleteCheckpoint,
  generatedCheckpointName,
  readCheckpoints,
  renameCheckpoint,
  saveCheckpoint,
} from "./state";
import type { MockCheckpoint, Seed } from "./state";
import { mockForkTranscript, mockLatestTaskId } from "@/api/conversation/mockConversationClient";

/** What a fake is told about the call it is answering. */
interface MockCall {
  /** The scenario in force. `error` never reaches a fake; `empty` does. */
  readonly scenario: MockScenario;
  /** Which fixtures the resource lists start from. */
  readonly seed: Seed;
  /** The call's headers, after any request transform has run. */
  readonly headers: Record<string, string>;
  /** `Service/Method`, for messages that should say what failed. */
  readonly rpc: string;
}

/** A fake, with its input and output types erased so one table can hold them all. */
type Fake = (input: never, call: MockCall) => unknown;

const fakes = new Map<string, Fake>();

/**
 * Registers the fake for one RPC.
 *
 * Bound to the method *descriptor* rather than to a string, which is what makes
 * the compiler check every field of every fixture against the generated messages:
 * a renamed proto field breaks `yarn typecheck` here instead of rendering as a
 * blank column in a browser.
 */
function on<I extends DescMessage, O extends DescMessage>(
  method: DescMethodUnary<I, O>,
  fake: (
    input: MessageShape<I>,
    call: MockCall,
  ) => MessageInitShape<O> | Promise<MessageInitShape<O>>,
): void {
  fakes.set(rpcName(method), fake as Fake);
}

const rpcName = (method: { parent: { typeName: string }; name: string }) =>
  `${method.parent.typeName}/${method.name}`;

// ---------------------------------------------------------------------------
// The transport
// ---------------------------------------------------------------------------

/**
 * The fixtures, as the transport the API layer calls through.
 *
 * Not installed by importing it — `startMockBackend` does that, and only when the
 * app was started in mock mode. Nothing here makes fixtures the default.
 */
export const mockTransport: Transport = {
  async unary<I extends DescMessage, O extends DescMessage>(
    method: DescMethodUnary<I, O>,
    signal: AbortSignal | undefined,
    timeoutMs: number | undefined,
    header: HeadersInit | undefined,
    input: MessageInitShape<I>,
    // `contextValues` is deliberately not taken. The operation id travels in it, and
    // the only thing that read it here was the transform handling that now lives in
    // `withApiInterceptors` — a fake that dispatches on the method needs nothing else.
  ): Promise<UnaryResponse<I, O>> {
    const rpc = rpcName(method);
    const fake = fakes.get(rpc);
    if (!fake) {
      throw new ConnectError(
        `The mock backend has no fake for ${rpc}. Add one in src/mocks/transport.ts ` +
          `rather than letting the call answer with something plausible.`,
        Code.Unimplemented,
      );
    }

    countCall(rpc);

    const message = create(method.input, input);
    const headers = headerRecord(header);

    const scenario = await settle(signal, timeoutMs);
    if (scenario === "error") {
      throw new ConnectError(
        `The mock backend was asked to fail: ${rpc} answered Internal.`,
        Code.Internal,
      );
    }

    // `?fail=create:a,b` fails the creates of resources named a or b, for a run where only some fail.
    const failedCreates = new URLSearchParams(window.location.search).get("fail")?.match(/^create:(.+)$/)?.[1].split(",");
    if (failedCreates && /\/Create/.test(rpc) && failedCreates.includes((message as { ref?: { name?: string } }).ref?.name ?? "")) {
      throw new ConnectError("The mock backend was asked to fail this create.", Code.Internal);
    }

    // `?fail=models` fails only the model list, for a page that reads it beside others.
    if (
      new URLSearchParams(window.location.search).get("fail") === "models" &&
      rpc === rpcName(ModelService.method.listModelConfigs)
    ) {
      throw new ConnectError("The mock backend was asked to fail the model list.", Code.Internal);
    }

    // Namespace discovery and models can be denied independently of the resource lists.
    if (scenario === "denied" && (
      rpc === rpcName(SystemService.method.listNamespaces) ||
      rpc === rpcName(ModelService.method.listModelConfigs)
    )) {
      throw new ConnectError("Not authorized", Code.PermissionDenied);
    }
    // A read-only caller: every write is refused.
    if (scenario === "denied" && /\/(Create|Update|Delete)/.test(rpc)) {
      throw new ConnectError(`Not authorized to call ${rpc}`, Code.PermissionDenied);
    }

    // `fresh` is `empty` plus what the chart installs, so fakes see it as `empty` with a seed.
    const seed: Seed = scenario === "fresh" ? "chart" : scenario === "empty" ? "none" : "all";
    const result = await fake(message as never, {
      scenario: scenario === "fresh" ? "empty" : scenario,
      seed,
      headers,
      rpc,
    });
    const output = create(method.output, result as MessageInitShape<O>);

    return {
      stream: false,
      service: method.parent,
      method,
      header: new Headers(),
      trailer: new Headers(),
      message: output,
    };
  },

  /**
   * Refused, loudly.
   *
   * No operation in this app streams over gRPC — conversation is A2A over HTTP and has its
   * own fake (`@/api/conversation/mockConversationClient`). Answering with an empty stream would
   * let a future streaming call look like it worked and returned nothing.
   */
  stream(method) {
    return Promise.reject(
      new ConnectError(
        `The mock backend does not serve streams: ${rpcName(method)} was called. ` +
          `Nothing in this app streams over gRPC yet.`,
        Code.Unimplemented,
      ),
    );
  },
};

/**
 * Waits out the scenario's delay and reports which scenario applied.
 *
 * The call's deadline is honoured rather than ignored: a fixture slower than the
 * client's own timeout must time out here too, or `?mock=slow` would be the one
 * scenario that behaves better against the fake than against a cluster.
 */
async function settle(
  signal: AbortSignal | undefined,
  timeoutMs: number | undefined,
): Promise<MockScenario> {
  const scenario = currentScenario();
  const delay = SCENARIO_DELAY_MS[scenario];

  if (timeoutMs !== undefined && delay >= timeoutMs) {
    await sleep(timeoutMs, signal);
    throw new ConnectError(
      `The mock backend took longer than ${timeoutMs}ms to answer.`,
      Code.DeadlineExceeded,
    );
  }

  await sleep(delay, signal);
  return scenario;
}

/** A delay a cancelled call does not outlive. */
function sleep(ms: number, signal: AbortSignal | undefined): Promise<void> {
  return new Promise((resolve, reject) => {
    if (signal?.aborted) {
      reject(new ConnectError("The call was cancelled.", Code.Canceled));
      return;
    }

    const timer = window.setTimeout(() => {
      signal?.removeEventListener("abort", abort);
      resolve();
    }, ms);

    function abort() {
      window.clearTimeout(timer);
      reject(new ConnectError("The call was cancelled.", Code.Canceled));
    }

    signal?.addEventListener("abort", abort, { once: true });
  });
}

function headerRecord(header: HeadersInit | undefined): Record<string, string> {
  const record: Record<string, string> = {};
  new Headers(header).forEach((value, key) => {
    record[key] = value;
  });
  return record;
}

// ---------------------------------------------------------------------------
// Shared shapes
// ---------------------------------------------------------------------------

/** A resource in the envelope the controller wraps custom resources in. */
function structured(kind: string, value: object, apiVersion = KAGENT_API_VERSION) {
  // `google.protobuf.Struct` is a `JsonObject` in the generated types, so a
  // fixture goes in exactly as it is written.
  return { apiVersion, kind, value: value as JsonObject };
}

/** The object inside an envelope a write sent. */
function valueOf<T>(
  resource: { value?: JsonObject } | undefined,
  what: string,
): T {
  if (!resource?.value) {
    throw new ConnectError(`A ${what} was expected in the request.`, Code.InvalidArgument);
  }
  return resource.value as T;
}

/** The inverse of `refString`: a `namespace/name` string as the message's two fields. */
const refPair = (ref: string) => {
  const slash = ref.indexOf("/");
  return slash === -1
    ? { namespace: "", name: ref }
    : { namespace: ref.slice(0, slash), name: ref.slice(slash + 1) };
};

const refString = (ref: { namespace: string; name: string } | undefined) =>
  `${ref?.namespace ?? ""}/${ref?.name ?? ""}`;

/** `namespace/name` split back into a reference message. */
function splitRef(ref: string): MessageInitShape<typeof ResourceReferenceSchema> {
  const slash = ref.indexOf("/");
  if (slash === -1) return { namespace: "", name: ref };
  return { namespace: ref.slice(0, slash), name: ref.slice(slash + 1) };
}

/** A timestamp, or nothing at all when the fixture has no date. */
function stamp(iso: string | undefined) {
  return iso ? timestampFromDate(new Date(iso)) : undefined;
}

const notFound = (what: string) =>
  new ConnectError(`No ${what} exists.`, Code.NotFound);

// ---------------------------------------------------------------------------
// Agents
// ---------------------------------------------------------------------------

function modelMessage(model: ModelConfig) {
  const ref = splitRef(model.ref);
  return {
    ref,
    resource: structured("ModelConfig", {
      apiVersion: KAGENT_API_VERSION,
      kind: "ModelConfig",
      metadata: { name: ref.name, namespace: ref.namespace },
      spec: model.spec,
    }),
  };
}

const specOf = (resource: { value?: JsonObject } | undefined) =>
  valueOf<{ spec?: ModelConfigSpec }>(resource, "model configuration").spec ??
  ({} as ModelConfigSpec);

on(ModelService.method.listModelConfigs, (_input, call) => ({
  modelConfigs: allModels(call.seed).map(modelMessage),
}));

on(ModelService.method.getModelConfig, (input, call) => {
  const wanted = refString(input.ref);
  const found = allModels(call.seed).find((model) => model.ref === wanted);
  if (!found) throw notFound(`model configuration ${wanted}`);
  return { modelConfig: modelMessage(found) };
});

on(ModelService.method.createModelConfig, (input) => ({
  // The API key is accepted and never echoed back, which is what write-only means.
  modelConfig: modelMessage(saveModel(refString(input.ref), specOf(input.resource))),
}));

on(ModelService.method.updateModelConfig, (input) => ({
  modelConfig: modelMessage(saveModel(refString(input.ref), specOf(input.resource))),
}));

on(ModelService.method.deleteModelConfig, (input) => {
  markDeleted(refString(input.ref));
  return {};
});

/**
 * The providers the controller ships with.
 *
 * `models.providers` merges these with the configured ones, so the fixtures are
 * split the same way the controller splits them rather than served twice from one
 * list. Every fixture provider is a stock one today; one marked `configured`
 * flows into the other RPC without this file changing.
 */
// Stock providers and their models ship with the controller, so even an empty install serves them.
on(ModelService.method.listSupportedModelProviders, () => ({
  providers: mockProviders
    .filter((provider) => provider.source !== "configured")
    .map((provider) => ({
      name: provider.name,
      type: provider.type,
      requiredParams: provider.requiredParams,
      optionalParams: provider.optionalParams,
    })),
}));

on(ModelService.method.listConfiguredProviders, (_input, call) => ({
  providers:
    call.scenario === "empty"
      ? []
      : mockProviders
          .filter((provider) => provider.source === "configured")
          .map((provider) => ({
            name: provider.name,
            type: provider.type,
            endpoint: provider.endpoint ?? "",
          })),
}));

on(ModelService.method.listSupportedModels, () => ({
  providers: Object.entries(mockProviderModels).map(([provider, models]) => ({
    provider,
    models: models.map((model) => ({
      name: model.name,
      functionCalling: model.function_calling,
    })),
  })),
}));

/**
 * One provider's catalogue.
 *
 * No operation id reaches this RPC today; it is served because the controller
 * serves it, so a deployment that overrides an operation to call it finds a fake
 * rather than an `Unimplemented`.
 */
on(ModelService.method.listProviderModels, (input) => ({
  provider: input.providerName,
  models: (mockProviderModels[input.providerName] ?? []).map((model) => model.name),
}));

// ---------------------------------------------------------------------------
// Tool servers
// ---------------------------------------------------------------------------

on(ToolService.method.listToolServers, (_input, call) => ({
  toolServers:
    allToolServers(call.seed).map((server) => ({
          ref: server.ref,
          groupKind: server.groupKind,
          discoveredTools: server.discoveredTools,
        })),
}));

on(ToolService.method.listTools, (_input, call) => ({
  // Each row is a `database.Tool` marshalled to JSON, so the fixture is already
  // exactly what belongs inside the envelope — snake-cased names included.
  tools: call.scenario === "empty" ? [] : mockTools.map((tool) => ({
    resource: structured("Tool", tool),
  })),
}));

on(ToolService.method.createToolServer, (input) => {
  const server = valueOf<{ metadata?: { name?: string; namespace?: string } }>(
    input.resource,
    "tool server",
  );
  saveToolServer(server.metadata);
  // The RPC answers with the created resource rather than with a list row, which
  // is what the client assembles the row from.
  return {
    resource: structured(input.type, server),
  };
});

on(ToolService.method.deleteToolServer, (input) => {
  markDeleted(refString(input.ref));
  return {};
});

// ---------------------------------------------------------------------------
// Prompt libraries
// ---------------------------------------------------------------------------

const promptMessage = (detail: PromptTemplateDetail) => ({
  ref: { namespace: detail.namespace, name: detail.name },
  data: detail.data,
});

/**
 * Honours the namespace filter, because the controller does.
 *
 * It *requires* one and answers an error without it, and listing across
 * namespaces is a fan-out because the API has no wildcard. A fixture that ignored
 * the filter returned every library for each namespace asked about, so the
 * combined list showed each one repeated once per namespace on the cluster.
 */
on(PromptTemplateService.method.listPromptTemplates, (input, call) => ({
  promptTemplates:
    call.scenario === "empty"
      ? []
      : allPromptSummaries()
          .filter((row) => !input.namespace || row.namespace === input.namespace)
          .map((row) => ({
            ref: { namespace: row.namespace, name: row.name },
            keyCount: row.keyCount,
            keys: row.keys ?? [],
          })),
}));

on(PromptTemplateService.method.getPromptTemplate, (input, call) => {
  const wanted = refString(input.ref);
  const found =
    call.scenario === "empty"
      ? undefined
      : allPromptDetails().find((detail) => promptRef(detail) === wanted);
  if (!found) throw notFound(`prompt library ${wanted}`);
  return { promptTemplate: promptMessage(found) };
});

on(PromptTemplateService.method.createPromptTemplate, (input) => ({
  promptTemplate: promptMessage(
    savePrompt({
      namespace: input.ref?.namespace ?? "",
      name: input.ref?.name ?? "",
      data: input.data,
    }),
  ),
}));

on(PromptTemplateService.method.updatePromptTemplate, (input) => ({
  // An edit to a seeded library is recorded the way a create is, so the next read
  // returns what was saved rather than the fixture.
  promptTemplate: promptMessage(
    savePrompt({
      namespace: input.ref?.namespace ?? "",
      name: input.ref?.name ?? "",
      data: input.data,
    }),
  ),
}));

on(PromptTemplateService.method.deletePromptTemplate, (input) => {
  markDeleted(refString(input.ref));
  return {};
});

// ---------------------------------------------------------------------------
// Agent instances
// ---------------------------------------------------------------------------

/**
 * The two enums, back the way they arrive on the wire.
 *
 * The mirror of the conversion in `@/api/grpc/operations`, and written out in full
 * for the same reason: keyed by the generated enum, so a member added to the proto
 * fails `yarn typecheck` here rather than being served as a zero.
 */
const PB_STATE_BY_NAME: Record<AgentInstanceState, RuntimeState> = {
  unspecified: RuntimeState.UNSPECIFIED,
  creating: RuntimeState.CREATING,
  ready: RuntimeState.READY,
  suspended: RuntimeState.SUSPENDED,
  failed: RuntimeState.FAILED,
  deleting: RuntimeState.DELETING,
  deleted: RuntimeState.DELETED,
  // A state this client does not recognise cannot be sent back as anything but
  // the zero value; there is no number to invent. The fixtures never use it.
  unknown: RuntimeState.UNSPECIFIED,
};

const PB_OPERATION_BY_NAME: Record<AgentInstanceOperation, RuntimeOperation> = {
  unspecified: RuntimeOperation.NONE,
  create: RuntimeOperation.CREATE,
  suspend: RuntimeOperation.SUSPEND,
  resume: RuntimeOperation.RESUME,
  delete: RuntimeOperation.DELETE,
  revert: RuntimeOperation.REVERT,
  upgrade: RuntimeOperation.UPGRADE,
  unknown: RuntimeOperation.NONE,
};

function agentInstanceMessage(
  row: AgentInstance,
): MessageInitShape<typeof SessionSchema> {
  return {
    id: row.id,
    contextId: row.id,

    // Empty is what an unnamed conversation carries on the wire — proto3 has no
    // absent string — so it goes back empty rather than omitted, and the client
    // turns it into a title rather than treating it as a gap.
    name: row.name,
    creator: row.creator,
    agent: row.agent ? { ref: splitRef(row.agent) } : undefined,
    // Proto3 cannot carry an absent string, so an unset field goes back as the
    // empty one the controller would also send — and `orUndefined` on the client
    // turns it back into "not reported".
    preparedRevision: row.preparedRevision ?? "",
    a2aAuthority: row.a2aAuthority ?? "",
    state: PB_STATE_BY_NAME[row.state],
    operation: PB_OPERATION_BY_NAME[row.operation],
    failure: row.failure
      ? { reason: row.failure.reason ?? "", message: row.failure.message ?? "" }
      : undefined,
    createdAt: stamp(row.createdAt),
    updatedAt: stamp(row.updatedAt),
  };
}

/** Required Kubernetes target namespaces must be DNS-1123 labels. */
const DNS_1123_LABEL = /^[a-z0-9]([-a-z0-9]*[a-z0-9])?$/;

function requireNamespace(namespace: string): string {
  if (namespace.length > 63 || !DNS_1123_LABEL.test(namespace)) {
    throw new ConnectError(
      `namespace is invalid: "${namespace}" is not a DNS-1123 label.`,
      Code.InvalidArgument,
    );
  }
  return namespace;
}

/**
 * Optional resource names must be DNS-1123 subdomains when set.
 * An instance reports its Agent as `namespace/name`; the name field of a
 * resource reference accepts only the name component.
 */
const DNS_1123_SUBDOMAIN = /^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$/;

function requireOptionalName(field: string, value: string | undefined): string {
  const given = value ?? "";
  if (given === "") return "";
  if (given.length > 253 || !DNS_1123_SUBDOMAIN.test(given)) {
    throw new ConnectError(
      `${field} is invalid: "${given}" is not a DNS-1123 subdomain. ` +
        `It is a bare name within the request's namespace, not a namespace/name reference.`,
      Code.InvalidArgument,
    );
  }
  return given;
}

/** The name half of a `namespace/name` ref, which is what the filters match on. */

/**
 * The name check the controller performs: `validateName`.
 *
 * Empty is valid and means unnamed. Surrounding whitespace is refused rather than
 * trimmed, the bound is counted in runes, and control characters are refused —
 * every rule in the controller's own words, because a fixture more permissive than
 * the backend is a fixture that hides the bug it exists to catch. That is trap 55,
 * which cost this codebase a whole green browser suite over a missing `request_id`.
 */
const MOCK_MAX_NAME_LENGTH = 200;
// eslint-disable-next-line no-control-regex
const MOCK_CONTROL_CHARACTERS = /[\u0000-\u001f\u007f-\u009f]/;

function requireInstanceName(name: string): string {
  if (name === "") return name;
  if (name.trim() !== name) {
    throw new ConnectError(
      "name must not have leading or trailing whitespace",
      Code.InvalidArgument,
    );
  }
  if ([...name].length > MOCK_MAX_NAME_LENGTH) {
    throw new ConnectError(
      `name must be at most ${MOCK_MAX_NAME_LENGTH} characters`,
      Code.InvalidArgument,
    );
  }
  if (MOCK_CONTROL_CHARACTERS.test(name)) {
    throw new ConnectError(
      "name must not contain control characters",
      Code.InvalidArgument,
    );
  }
  return name;
}

/** The id check the controller performs: `validateIdentity` parses a UUID. */
const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;

function requireInstanceId(id: string): string {
  if (!UUID.test(id)) {
    throw new ConnectError(
      `AgentInstance identifier is invalid: "${id}" is not a UUID.`,
      Code.InvalidArgument,
    );
  }
  return id;
}

/** The controller's own page sizes, so a request it would refuse is refused here. */
const INSTANCE_DEFAULT_PAGE_SIZE = 50;
const INSTANCE_MAX_PAGE_SIZE = 100;

/**
 * One instance, or the `NotFound` the controller answers with.
 *
 * `empty` means the same thing it means everywhere else here: a single-resource
 * read finds nothing, because that — and not an empty body — is the state a detail
 * page has to handle.
 */
function instanceFor(id: string, call: MockCall): AgentInstance {
  const found =
    call.scenario === "empty"
      ? undefined
      : allAgentInstances().find(
        (row) => agentInstanceRef(row) === id,
        );
  if (!found) throw notFound(`AgentInstance ${id}`);
  /*
   * Somebody else's conversation is not found, not forbidden.
   *
   * The controller resolves every single-instance read through
   * `GetSessionForUser` — `WHERE id = $1 AND user_id = $2`
   * — so an instance created by another user simply is not there as far as this
   * caller is concerned, and the A2A gateway reads through the same call. Every
   * lifecycle operation, the rename and the delete go through here, so all of them
   * inherit the rule, exactly as they do on a cluster.
   *
   * This is the fixture rule that makes the agent page's "cannot be opened" honest:
   * without it the mock would happily open a conversation the controller refuses,
   * and the page could claim a link works when it does not.
   */
  if (found.creator !== MOCK_INSTANCE_CREATOR) {
    throw notFound(`AgentInstance ${id}`);
  }
  return found;
}

on(SessionService.method.listSessions, (input, call) => {
  // With a share link, the one conversation the link opens: how a page that
  // holds only the link learns which conversation it is.
  const share = shareFor(call);
  if (share) {
    return { sessions: [sharedInstanceMessage(instanceFor(share.agentInstanceId, call))], page: {} };
  }
  if (call.scenario === "empty") return { sessions: [], page: {} };

  const pageSize = input.page?.limit ? input.page.limit : INSTANCE_DEFAULT_PAGE_SIZE;
  if (pageSize < 0 || pageSize > INSTANCE_MAX_PAGE_SIZE) {
    throw new ConnectError(
      `page limit must be between 1 and ${INSTANCE_MAX_PAGE_SIZE}`,
      Code.InvalidArgument,
    );
  }

  const agentFilter = input.agent ? `${requireNamespace(input.agent.namespace)}/${requireOptionalName("agent", input.agent.name)}` : "";

  const matching = allAgentInstances().filter((row) => {
    // Somebody else's instances are excluded unless asked for, which is what the
    // controller does with the authenticated user. Mock mode has nobody signed in,
    // so every caller is treated as one fixed person — see `MOCK_INSTANCE_CREATOR`.
    if (!input.allCreators && row.creator !== MOCK_INSTANCE_CREATOR) return false;

    if (agentFilter && row.agent !== agentFilter) {
      return false;
    }
    return true;
  });

  // The token is the id to resume after — opaque to the client, which only ever
  // hands it back. The controller base64s it; there is nothing to gain by copying
  // the encoding, and a fake that did would still be unable to prove it matched.
  const after = input.page?.pageToken ?? "";
  const start = after ? matching.findIndex((row) => row.id === after) + 1 : 0;
  const page = matching.slice(start, start + pageSize);
  const more = start + pageSize < matching.length;

  return {
    sessions: page.map(agentInstanceMessage),
    page: { nextPageToken: more ? (page[page.length - 1]?.id ?? "") : "" },
  };
});

/**
 * The share a call's `X-Share-Token` names, or `undefined` when it carries none.
 *
 * A token that resolves to nothing is refused rather than ignored, as the
 * controller's interceptor refuses it before any handler runs.
 */
/**
 * What a share link's holder learns of the conversation behind it: which one it
 * is and which agent serves it. Its runtime state and activity since it was
 * shared are its owner's, and the controller leaves them out.
 */
function sharedInstanceMessage(row: AgentInstance): MessageInitShape<typeof SessionSchema> {
  const { id, name, agent, createdAt } = agentInstanceMessage(row);
  return { id, name, agent, createdAt };
}

function shareFor(call: MockCall): MockInstanceShare | undefined {
  const token = call.headers["x-share-token"];
  if (!token) return undefined;
  const share = instanceShareForToken(token);
  if (!share) throw new ConnectError("invalid or expired share token", Code.PermissionDenied);
  return share;
}

on(SessionService.method.getSession, (input, call) => {
  const id = requireInstanceId(input.sessionId);
  const share = shareFor(call);
  if (share && share.agentInstanceId !== id) {
    throw new ConnectError("share link does not grant access to this conversation", Code.PermissionDenied);
  }
  const instance = instanceFor(id, call);
  // Present even when it grants only reading, which is what tells a page the
  // record was read through a link.
  return share
    ? { session: sharedInstanceMessage(instance), share: { allowFork: share.allowFork } }
    : { session: agentInstanceMessage(instance) };
});

// Fixture runtimes never crash, so a revert returns the Session unchanged.
on(SessionService.method.revertSession, (input, call) => ({
  session: agentInstanceMessage(instanceFor(requireInstanceId(input.sessionId), call)),
}));

on(SessionService.method.createSession, (input, call) => {
  const namespace = requireNamespace(input.agent?.namespace ?? "");
  if (!input.agent?.name.trim()) throw new ConnectError("an Agent is required", Code.InvalidArgument);
  const requestId = input.requestId;
  if (
    requestId === "" ||
    requestId.trim() !== requestId ||
    requestId.length > 128
  ) {
    throw new ConnectError(
      "request_id must be 1-128 characters without surrounding whitespace",
      Code.InvalidArgument,
    );
  }
  // Validated on create as well as on rename, because the controller validates it in
  // both places — a form that could smuggle a name past create and only meet the
  // rule on the second edit would be a form tested against the wrong backend.
  const name = requireInstanceName(input.name ?? "");
  if (call.scenario === "error") {
    // The controller's own refusal for an Agent whose prepared revision is not ready,
    // which is the failure a reader is most likely to meet.
    throw new ConnectError(
      `no ready prepared revision for ${input.agent?.name}`,
      Code.FailedPrecondition,
    );
  }

  const created = {
    // A UUID, because the controller parses one: `validateIdentity` rejects
    // anything else, so a fixture id shaped differently would pass here and fail
    // against a cluster — which is this codebase's most expensive recurring bug.
    id: randomId(),
    name,
    creator: MOCK_INSTANCE_CREATOR,
    agent: `${namespace}/${input.agent?.name}`,
    preparedRevision: "rev-mock",
    a2aAuthority: `${input.agent?.name}.${namespace}.svc.cluster.local:8080`,
    state: "ready" as const,
    operation: "unspecified" as const,
    createdAt: new Date().toISOString(),
    updatedAt: new Date().toISOString(),
  };
  saveAgentInstance(created);
  return { session: agentInstanceMessage(created) };
});

on(SessionService.method.updateSessionName, (input, call) => {
  const instance = instanceFor(
    requireInstanceId(input.sessionId),
    call,
  );
  const name = requireInstanceName(input.name);
  return {
    session: agentInstanceMessage(
      saveAgentInstance({
        ...instance,
        name,
        // The rename writes the column, and the controller stamps the row.
        updatedAt: new Date().toISOString(),
      }),
    ),
  };
});

/*
 * Checkpoints, kept in `state.ts` the way the controller keeps them in a table.
 *
 * The boundary is read from the conversation itself rather than invented: the conversation
 * marks a message as checkpointed by matching its turn against `headTaskId`, so a
 * fixture that made one up would leave the mark on nothing.
 */
const checkpointMessage = (row: MockCheckpoint) => ({
  id: row.id,
  sessionId: row.agentInstanceId,
  name: row.name,
  headTaskId: row.headTaskId,
  state: PbCheckpointState.READY,
  createdAt: timestampFromDate(new Date(row.createdAt)),
});

on(CheckpointService.method.createCheckpoint, (input, call) => {
  const instance = instanceFor(requireInstanceId(input.sessionId), call);
  const headTaskId = mockLatestTaskId(instance.id);
  if (input.expectedHeadTaskId !== headTaskId) {
    throw new ConnectError("Conversation advanced beyond the expected task", Code.FailedPrecondition);
  }
  const checkpoint = saveCheckpoint({
    id: randomId(),
    agentInstanceId: instance.id,
    name: generatedCheckpointName({ agentInstanceId: instance.id, headTaskId }),
    headTaskId,
    createdAt: new Date().toISOString(),
  });
  return { checkpoint: checkpointMessage(checkpoint) };
});

on(CheckpointService.method.updateCheckpointName, (input) => {
  const renamed = renameCheckpoint(input.checkpointId, input.name);
  if (!renamed) throw notFound(`Checkpoint ${input.checkpointId}`);
  return { checkpoint: checkpointMessage(renamed) };
});

on(CheckpointService.method.deleteCheckpoint, (input) => {
  if (!deleteCheckpoint(input.checkpointId)) throw notFound(`Checkpoint ${input.checkpointId}`);
  return {};
});

on(CheckpointService.method.listCheckpoints, (input, call) => {
  const instance = instanceFor(requireInstanceId(input.sessionId), call);
  return { checkpoints: readCheckpoints(instance.id).map(checkpointMessage), page: {} };
});

/*
 * The fork copies the source's record under a new id and takes the checkpoint's name,
 * exactly as the controller's `InsertForkedAgentInstance` does — and copies the
 * transcript up to the checkpoint's turn, which is what makes forking an earlier
 * boundary mean anything.
 */
/** Forks by request id, so a retry answers with the fork it began, as the controller does. */
const forkRequests = new Map<string, { checkpointId: string; instanceId: string }>();

on(CheckpointService.method.forkSession, (input, call) => {
  // A token that names no share is refused here, as everywhere else.
  const share = shareFor(call);
  // Through a link the reader names no snapshot: the link says where to start.
  const source = share
    ? { id: share.agentInstanceId, headTaskId: share.headTaskId, name: "" }
    : forkSourceOf(input.checkpointId);
  if (share && (!share.allowFork || input.checkpointId)) {
    throw new ConnectError("This share link does not allow continuing the conversation", Code.PermissionDenied);
  }
  const key = share ? `share:${share.id}` : input.checkpointId;
  // A retry continues the fork it began, even once its snapshot is gone.
  const begun = forkRequests.get(input.requestId);
  if (begun) {
    if (begun.checkpointId !== key) {
      throw new ConnectError("request_id was already used for a different Session", Code.AlreadyExists);
    }
    return { session: agentInstanceMessage(instanceFor(begun.instanceId, call)) };
  }
  if (!source) throw notFound(`Checkpoint ${input.checkpointId}`);
  const original = instanceFor(source.id, call);
  const now = new Date().toISOString();
  const forked = saveAgentInstance({
    ...original,
    id: randomId(),
    name: source.name || original.name,
    creator: MOCK_INSTANCE_CREATOR,
    state: "ready",
    operation: "unspecified",
    createdAt: now,
    updatedAt: now,
  });
  mockForkTranscript(original.id, forked.id, source.headTaskId);
  forkRequests.set(input.requestId, { checkpointId: key, instanceId: forked.id });
  return { session: agentInstanceMessage(forked) };
});

/** The conversation and turn a snapshot forks from, while the snapshot exists. */
function forkSourceOf(checkpointId: string) {
  const checkpoint = checkpointById(checkpointId);
  return checkpoint && { id: checkpoint.agentInstanceId, headTaskId: checkpoint.headTaskId, name: checkpoint.name };
}

on(SessionService.method.deleteSession, (input, call) => {
  const instance = instanceFor(
    requireInstanceId(input.sessionId),
    call,
  );
  markDeleted(agentInstanceRef(instance));
  // The record as it stood, which is what the controller answers with: the caller
  // asked for it to go and is told what went.
  return { session: agentInstanceMessage(instance) };
});

on(SessionService.method.listSessionShares, (input, call) => {
  const instance = instanceFor(
    requireInstanceId(input.sessionId),
    call,
  );
  return {
    shares: readInstanceShares()
      .filter((share) => share.agentInstanceId === instance.id)
      .map(instanceShareMessage),
    page: {},
  };
});

/** The controller's refusal to share a conversation with no finished turn. */
const SHARE_EMPTY_MESSAGE = "There is nothing to share yet: wait for the first reply";

on(SessionService.method.createSessionShare, (input, call) => {
  const instance = instanceFor(
    requireInstanceId(input.sessionId),
    call,
  );
  const headTaskId = mockLatestTaskId(instance.id);
  // A conversation nobody has spoken in has nothing to show or continue from.
  if (!headTaskId) {
    throw new ConnectError(SHARE_EMPTY_MESSAGE, Code.FailedPrecondition);
  }
  const share = createInstanceShare(instance.id, headTaskId, input.allowFork);
  if (!share) throw new ConnectError("This Session is already shared", Code.AlreadyExists);
  return { share: instanceShareMessage(share), token: share.token };
});

on(SessionService.method.updateSessionShare, (input) => {
  const current = readInstanceShares().find((share) => share.id === input.shareId);
  if (!current) throw new ConnectError(`share ${input.shareId} not found`, Code.NotFound);
  const headTaskId = mockLatestTaskId(current.agentInstanceId) ?? current.headTaskId;
  const allowFork = input.allowFork ?? current.allowFork;
  // Allowing it saves the agent's state where the share stands.
  if (allowFork && !current.allowFork && !input.refresh && headTaskId !== current.headTaskId) {
    throw new ConnectError(
      "Update the shared conversation before allowing people to continue it",
      Code.FailedPrecondition,
    );
  }
  const share = updateInstanceShare(current.id, {
    allowFork,
    ...(input.refresh ? { headTaskId, sharedAt: new Date().toISOString() } : {}),
  });
  return { share: instanceShareMessage(share ?? current) };
});

on(SessionService.method.revokeSessionShare, (input) => {
  if (!revokeInstanceShare(input.shareId)) {
    throw new ConnectError(`share ${input.shareId} not found`, Code.NotFound);
  }
  return {};
});

const instanceShareMessage = (share: MockInstanceShare) => ({
  id: share.id,
  sessionId: share.agentInstanceId,
  token: share.token,
  allowFork: share.allowFork,
  // The fixture's transcript is live, so "moved on" is read off its latest turn.
  outOfDate: mockLatestTaskId(share.agentInstanceId) !== share.headTaskId,
  sharedAt: timestampFromDate(new Date(share.sharedAt)),
  createdAt: timestampFromDate(new Date(share.createdAt)),
});

// ---------------------------------------------------------------------------
// Harnesses and agent templates
// ---------------------------------------------------------------------------

on(HarnessService.method.listHarnesses, (input, call) => {
  const scope = input.namespace.trim();
  return {
    harnesses: allHarnesses(call.seed)
      .filter((harness) => scope === "" || harness.namespace === scope)
      .map(harnessMessage),
  };
});

const agentTemplateMessage = (template: AgentTemplate) => ({
  ref: { namespace: template.namespace, name: template.name },
  resource: structured("AgentTemplate", template.resource as unknown as JsonObject),
  modelConfigRef: refPair(template.modelConfigRef),
  description: template.description,
});

/** The template at this ref, or the controller's own `NotFound`. */
function templateFor(namespace: string, name: string, seed: Seed): AgentTemplate {
  const found = allAgentTemplates(seed).find(
    (template) => template.namespace === namespace && template.name === name,
  );
  if (!found) {
    throw new ConnectError(`AgentTemplate ${namespace}/${name} not found`, Code.NotFound);
  }
  return found;
}

/**
 * Turns a written resource into the record the list serves.
 *
 * The denormalised fields — `modelConfigRef`, `description` — are recomputed from
 * the spec rather than taken from the caller, because on a cluster the controller
 * computes them. A fixture that echoed what it was handed would let the two drift
 * and would agree with a client that had built them wrongly.
 */
/**
 * A written harness, as this backend will answer it back.
 *
 * The controller derives `runtime` and `workloadImage` from the spec, so the mock
 * computes them from the written resource as well.
 */
function harnessFromResource(namespace: string, name: string, resource: JsonObject): Harness {
  const spec = (resource.spec ?? {}) as {
    kagent?: unknown;
    codex?: unknown;
    claude?: unknown;
    workload?: { image?: string };
  };
  const runtime = ["kagent", "codex", "claude", "byo"].find(
    (key) => (spec as Record<string, unknown>)[key] !== undefined,
  );
  return {
    ref: `${namespace}/${name}`,
    namespace,
    name,
    runtime: runtime ?? "",
    workloadImage: spec.workload?.image ?? "",
    resource: {
      ...(resource as unknown as Harness["resource"]),
      metadata: {
        ...((resource.metadata ?? {}) as unknown as Harness["resource"]["metadata"]),
        name,
        namespace,
      },
    },
  };
}

function templateFromResource(
  namespace: string,
  name: string,
  resource: JsonObject,
): AgentTemplate {
  const spec = (resource.spec ?? {}) as unknown as AgentTemplate["resource"]["spec"];
  return {
    ref: `${namespace}/${name}`,
    namespace,
    name,
    modelConfigRef: spec.modelConfig?.name ? `${spec.modelConfig.namespace || namespace}/${spec.modelConfig.name}` : "",
    description: spec.description ?? "",
    // Recomputed by `saveAgentTemplate` from the labels; whatever is passed here is
    // replaced.
    resource: {
      ...(resource as unknown as AgentTemplate["resource"]),
      metadata: {
        ...((resource.metadata ?? {}) as unknown as AgentTemplate["resource"]["metadata"]),
        name,
        namespace,
      },
    },
  };
}

on(AgentTemplateService.method.listAgentTemplates, (input, call) => {
  const scope = input.namespace.trim();
  return {
    agentTemplates: allAgentTemplates(call.seed)
      .filter((template) => scope === "" || template.namespace === scope)
      .map(agentTemplateMessage),
  };
});

on(AgentTemplateService.method.getAgentTemplate, (input, call) => ({
  agentTemplate: agentTemplateMessage(
    templateFor(requireNamespace(input.ref?.namespace ?? ""), input.ref?.name ?? "", call.seed),
  ),
}));

/**
 * The CRD's own rules, refused here rather than accepted and forgotten.
 *
 * A fixture that took anything would let a form ship that builds a resource a
 * cluster rejects — which is the failure this backend exists to catch, and the one
 * that is invisible until somebody tries it for real. Mirrors
 * `go/api/v1alpha3/harness_types.go`: the image is optional except for BYO, which
 * also needs a command, and the substrate policy is required.
 */
function admitHarnessSpec(value: JsonObject) {
  const spec = (value.spec ?? {}) as {
    byo?: unknown;
    workload?: { image?: string; command?: string[] };
    substrate?: { workerPoolRef?: { name?: string }; snapshotPolicy?: { location?: string } };
  };
  const adapters = ["kagent", "codex", "claude", "byo"].filter(
    (key) => (spec as Record<string, unknown>)[key] !== undefined,
  );
  if (adapters.length !== 1) {
    throw new ConnectError(
      "exactly one of kagent, codex, claude, or byo must be specified",
      Code.InvalidArgument,
    );
  }
  const image = spec.workload?.image;
  if (image !== undefined && !/^[^\s@]+@sha256:[a-f0-9]{64}$/.test(image)) {
    throw new ConnectError(
      "spec.workload.image must be pinned by sha256 digest",
      Code.InvalidArgument,
    );
  }
  if (spec.byo !== undefined && image === undefined) {
    throw new ConnectError("BYO harnesses must specify workload.image", Code.InvalidArgument);
  }
  if (spec.byo !== undefined && (spec.workload?.command ?? []).length === 0) {
    throw new ConnectError("BYO harnesses must specify workload.command", Code.InvalidArgument);
  }
  if (!spec.substrate?.workerPoolRef?.name) {
    throw new ConnectError("workerPoolRef name must not be empty", Code.InvalidArgument);
  }
  if (!/^[^\s]+$/.test(spec.substrate.snapshotPolicy?.location ?? "")) {
    throw new ConnectError("spec.substrate.snapshotPolicy.location is required", Code.InvalidArgument);
  }
}

function harnessMessage(harness: Harness) {
  return {
    ref: { namespace: harness.namespace, name: harness.name },
    resource: structured("Harness", harness.resource as unknown as JsonObject),
    runtime: harness.runtime,
    workloadImage: harness.workloadImage,
  };
}

on(HarnessService.method.createHarness, (input, call) => {
  const namespace = requireNamespace(input.ref?.namespace ?? "");
  const name = input.ref?.name ?? "";
  if (name === "") {
    throw new ConnectError("Harness namespace and name are required", Code.InvalidArgument);
  }
  if (call.scenario === "error") {
    throw new ConnectError("the mock backend was asked to fail", Code.Internal);
  }
  if (allHarnesses(call.seed).some((row) => row.namespace === namespace && row.name === name)) {
    throw new ConnectError(`Harness ${namespace}/${name} already exists`, Code.AlreadyExists);
  }
  const value = (input.resource?.value ?? {}) as JsonObject;
  admitHarnessSpec(value);
  const created = harnessFromResource(namespace, name, value);
  const metadata = { ...created.resource.metadata, resourceVersion: "1" };
  return { harness: harnessMessage(saveHarness({ ...created, resource: { ...created.resource, metadata } })) };
});

// Replaces spec and labels only, and refuses a stale resourceVersion as the controller does.
on(HarnessService.method.updateHarness, (input, call) => {
  const namespace = requireNamespace(input.ref?.namespace ?? "");
  const name = input.ref?.name ?? "";
  if (call.scenario === "error") {
    throw new ConnectError("the mock backend was asked to fail", Code.Internal);
  }
  const previous = allHarnesses().find((row) => row.namespace === namespace && row.name === name);
  if (!previous) throw new ConnectError(`Harness ${namespace}/${name} not found`, Code.NotFound);
  const value = (input.resource?.value ?? {}) as JsonObject;
  const metadata = (value.metadata ?? {}) as { name?: string; namespace?: string; resourceVersion?: string; labels?: Record<string, string> };
  if ((metadata.name && metadata.name !== name) || (metadata.namespace && metadata.namespace !== namespace)) {
    throw new ConnectError("resource metadata must match the request ref", Code.InvalidArgument);
  }
  const stored = previous.resource.metadata.resourceVersion;
  if (metadata.resourceVersion && stored && metadata.resourceVersion !== stored) {
    throw new ConnectError("Harness was modified; reload and retry", Code.Aborted);
  }
  admitHarnessSpec(value);
  const next = harnessFromResource(namespace, name, { ...value, metadata: {} });
  return {
    harness: harnessMessage(
      saveHarness({
        ...next,
        resource: {
          ...next.resource,
          metadata: {
            ...previous.resource.metadata,
            labels: metadata.labels,
            resourceVersion: String((Number(stored) || 1) + 1),
          },
        },
      }),
    ),
  };
});

on(HarnessService.method.deleteHarness, (input) => {
  const namespace = requireNamespace(input.ref?.namespace ?? "");
  const name = input.ref?.name ?? "";
  if (!allHarnesses().some((row) => row.namespace === namespace && row.name === name)) {
    throw new ConnectError(`Harness ${namespace}/${name} not found`, Code.NotFound);
  }
  markDeleted(`${namespace}/${name}`);
  return {};
});

on(AgentTemplateService.method.createAgentTemplate, (input, call) => {
  const namespace = requireNamespace(input.ref?.namespace ?? "");
  const name = input.ref?.name ?? "";
  if (name === "") {
    throw new ConnectError("AgentTemplate namespace and name are required", Code.InvalidArgument);
  }
  if (call.scenario === "error") {
    throw new ConnectError("the mock backend was asked to fail", Code.Internal);
  }
  if (allAgentTemplates(call.seed).some((row) => row.namespace === namespace && row.name === name)) {
    throw new ConnectError(`AgentTemplate ${namespace}/${name} already exists`, Code.AlreadyExists);
  }
  const value = (input.resource?.value ?? {}) as JsonObject;
  return {
    agentTemplate: agentTemplateMessage(
      saveAgentTemplate(templateFromResource(namespace, name, value)),
    ),
  };
});

on(AgentTemplateService.method.updateAgentTemplate, (input, call) => {
  const namespace = requireNamespace(input.ref?.namespace ?? "");
  const name = input.ref?.name ?? "";
  // Reads first, so updating something that is not there fails the way it would on
  // a cluster rather than quietly creating it.
  templateFor(namespace, name, call.seed);
  if (call.scenario === "error") {
    throw new ConnectError("the mock backend was asked to fail", Code.Internal);
  }
  const value = (input.resource?.value ?? {}) as JsonObject;
  return {
    agentTemplate: agentTemplateMessage(
      saveAgentTemplate(templateFromResource(namespace, name, value)),
    ),
  };
});

on(AgentTemplateService.method.deleteAgentTemplate, (input, call) => {
  const namespace = requireNamespace(input.ref?.namespace ?? "");
  const name = input.ref?.name ?? "";
  templateFor(namespace, name, call.seed);
  markDeleted(`${namespace}/${name}`);
  return {};
});

// ---------------------------------------------------------------------------
// Cluster
// ---------------------------------------------------------------------------

on(SystemService.method.listNamespaces, (_input, call) => ({
  namespaces: call.seed === "all" ? mockNamespaces : call.seed === "chart" ? mockNamespaces.filter((row) => row.name === "kagent") : [],
}));

/** Kubernetes namespace scope for workers and pools. */
function substrateScope(namespace: string) {
  const scope = namespace.trim();
  return (rowNamespace: string | undefined) =>
    scope === "" || !rowNamespace || rowNamespace === scope;
}

function substrateWorkerPoolMessage(pool: SubstrateWorkerPoolEntry) {
  return {
    ref: { namespace: pool.namespace, name: pool.name },
    resource: structured("WorkerPool", {
      apiVersion: "ate.dev/v1",
      kind: "WorkerPool",
      metadata: { namespace: pool.namespace, name: pool.name },
      spec: { replicas: pool.replicas ?? 0, workerImage: pool.ateomImage ?? "" },
    }, "ate.dev/v1"),
  };
}

function substrateActorTemplateMessage(
  template: SubstrateActorTemplateEntry,
): MessageInitShape<typeof ActorTemplateSchema> {
  return {
    metadata: {
      atespace: template.atespace,
      name: template.name,
    },
    status: {
      goldenSnapshotStatus: {
        goldenTag: template.goldenTag
          ? { atespace: template.goldenTag.split("/")[0], name: template.goldenTag.split("/")[1] }
          : undefined,
        errorMessage: template.phase === "Failed" ? "Golden snapshot failed" : "",
      },
    },
    workerSelector: {
      matchLabels: template.workerSelector
        ? Object.fromEntries(template.workerSelector.split(",").map((label) => label.split("=")))
        : {},
    },
  };
}

function substrateActorMessage(
  actor: SubstrateActorEntry,
): MessageInitShape<typeof ActorSchema> {
  return {
    metadata: {
      name: actor.actorId,
      atespace: actor.atespace ?? "",
      version: BigInt(actor.version ?? 0),
    },
    actorTemplate: {
      atespace: actor.actorTemplateAtespace ?? "",
      name: actor.actorTemplateName ?? "",
    },
    status: {
      state: actor.status === "Paused" ? ActorState.SUSPENDED : ActorState[
        actor.status.replace(/^ACTOR_STATE_/, "").toUpperCase() as keyof typeof ActorState
      ] ?? ActorState.UNSPECIFIED,
      workerAssignment: actor.ateomPodName ? {
        workerNamespace: actor.ateomPodNamespace ?? "",
        workerPod: actor.ateomPodName,
        workerPodIps: actor.ateomPodIp ? [actor.ateomPodIp] : [],
        workerPool: actor.workerPoolName ?? "",
      } : undefined,
      snapshots: [
        ...(actor.latestSnapshot ? [{
          generation: 1,
          durableSnapshot: { state: SnapshotStorageState.COMPLETED, object: { snapshotUri: actor.latestSnapshot } },
        }] : []),
        ...(actor.status === "Paused" ? [{ generation: 2, locality: "worker-node" }] : []),
        ...(actor.inProgressSnapshot ? [{
          generation: 3,
          uuid: actor.inProgressSnapshot,
          durableSnapshot: { state: SnapshotStorageState.PENDING },
        }] : []),
      ],
    },
  };
}

function substrateWorkerMessage(worker: SubstrateWorkerEntry): MessageInitShape<typeof WorkerSchema> {
  return {
    workerNamespace: worker.workerNamespace,
    workerPool: worker.workerPool,
    workerPod: worker.workerPod,
    metadata: { version: BigInt(worker.version ?? 0) },
    status: {
      ips: worker.ip ? [worker.ip] : [],
      allocated: {
        // Worker allocation includes actors from every atespace.
        actors: mockSubstrateInventory.actors.filter((actor) =>
          actor.ateomPodNamespace === worker.workerNamespace && actor.ateomPodName === worker.workerPod
        ).length,
      },
    },
  };
}

/** Simulate upstream pagination; clients treat the fixture token as opaque. */
function substratePage<T>(rows: T[], pageSize: number, pageToken: string) {
  const start = Number.parseInt(pageToken, 10) || 0;
  const limit = pageSize > 0 ? pageSize : 50;
  const end = Math.min(start + limit, rows.length);
  return {
    rows: rows.slice(start, end),
    nextPageToken: end < rows.length ? String(end) : "",
  };
}

// Kubernetes only, like the controller, so it answers whatever ate-api is doing.
on(SystemService.method.listWorkerPools, (input, call) => {
  // `fresh` keeps the pool the chart's harness needs; `empty` has none.
  if (call.seed === "none") return { workerPools: [] };
  const inScope = substrateScope(input.namespace);
  return {
    workerPools: mockSubstrateInventory.workerPools
      .filter((pool) => inScope(pool.namespace) && (call.seed === "all" || pool.name === "kagent-default"))
      .map(substrateWorkerPoolMessage),
  };
});

on(SystemService.method.getSubstrateSummary, (input, call) => {
  if (call.scenario === "empty") return {};

  const status = mockSubstrateInventory;
  const inScope = substrateScope(input.namespace);
  const actors = status.actors.filter((actor) => (!input.atespace || actor.atespace === input.atespace));
  const workers = status.workers.filter((worker) => inScope(worker.workerNamespace));

  const statusCounts = new Map<ActorState, number>();
  for (const actor of actors) {
    const state = substrateActorMessage(actor).status?.state ?? ActorState.UNSPECIFIED;
    statusCounts.set(state, (statusCounts.get(state) ?? 0) + 1);
  }
  const busyWorkerCount = workers.filter((worker) =>
    (substrateWorkerMessage(worker).status?.allocated?.actors ?? 0) > 0
  ).length;

  /*
   * The error and the complete counts together, which is a state the controller really
   * does produce — worth spelling out, because a fixture that models an impossible one
   * makes every assertion resting on it worthless.
   *
   * `GetSubstrateSummary` makes three independent ate-api reads and none of them gates
   * the others, so a walk that fails keeps whatever it had already tallied and the
   * reads beside it still answer in full. This is that: the actor walk failed fetching
   * a token after counting everything it could reach, and the template listing and the
   * worker walk succeeded. Before those reads were made independent, one failure zeroed
   * every count, and this shape could not have occurred.
   */
  return {
    ateApiError: status.ateApiError ?? "",
    workerPools: status.workerPools
      .filter((pool) => inScope(pool.namespace))
      .map(substrateWorkerPoolMessage),
    actorTemplates: status.actorTemplates
      .filter((template) => (!input.atespace || template.atespace === input.atespace))
      .map(substrateActorTemplateMessage),
    actorCount: BigInt(actors.length),
    workerCount: BigInt(workers.length),
    runningActorCount: BigInt(
      actors.filter((actor) => actor.status.toLowerCase() === "running").length,
    ),
    busyWorkerCount: BigInt(busyWorkerCount),
    actorStatusCounts: [...statusCounts]
      .sort(([left], [right]) => left - right)
      .map(([state, count]) => ({ state, count: BigInt(count) })),
    computedAt: timestampFromDate(new Date()),
  };
});

on(SystemService.method.listSubstrateActors, (input, call) => {
  if (call.scenario === "empty") return {};
  const actors = mockSubstrateInventory.actors.filter((actor) => !input.atespace || actor.atespace === input.atespace);
  const page = substratePage(actors, input.page?.limit ?? 0, input.page?.pageToken ?? "");
  return {
    actors: page.rows.map(substrateActorMessage),
    page: { nextPageToken: page.nextPageToken },
    computedAt: timestampFromDate(new Date()),
  };
});

on(SystemService.method.listSubstrateWorkers, (input, call) => {
  if (call.scenario === "empty") return {};
  const inScope = substrateScope(input.namespace);
  // Substrate pages before kagent applies the namespace filter.
  const page = substratePage(mockSubstrateInventory.workers, input.page?.limit ?? 0, input.page?.pageToken ?? "");
  return {
    workers: page.rows.filter((worker) => inScope(worker.workerNamespace)).map(substrateWorkerMessage),
    page: { nextPageToken: page.nextPageToken },
    computedAt: timestampFromDate(new Date()),
  };
});

/**
 * The build, obviously fake.
 *
 * No operation calls it yet. It says "mock" rather than a plausible version number
 * because a version string is exactly the sort of thing that gets pasted into a
 * bug report.
 */

on(SystemService.method.getVersion, () => ({
  kagentVersion: "0.0.0-mock",
  gitCommit: "mockmock",
  buildDate: "1970-01-01T00:00:00Z",
}));

/**
 * Who is signed in, kept consistent with the `?auth=` axis.
 *
 * Nothing calls this RPC yet — the app reads oauth2-proxy's `/oauth2/userinfo`,
 * which `handlers.ts` answers — but the two must not be able to disagree, so both
 * read the same scenario. `unsecured` reports nobody, because in mock mode there
 * is no backend to have signed in to.
 */
on(SystemService.method.getCurrentUser, () => {
  const claims: JsonObject =
    currentAuthScenario() === "authenticated"
      ? {
          email: "alice@example.com",
          preferred_username: "alice",
          groups: ["platform"],
        }
      : {};
  return { claims };
});

// ---------------------------------------------------------------------------
// Counting calls, for the browser suite
// ---------------------------------------------------------------------------

/**
 * How many times each RPC has been called during this page's life.
 *
 * Published on `window` because a browser test asking "did the page poll?" has
 * nothing else to look at: there is no request on the wire under a substituted
 * transport, and `page.on("request")` never fires. Counting operations is also
 * what those tests actually mean — "polling refreshed everything on the page" is
 * a statement about reads, not about HTTP.
 *
 * ## Why every key is seeded
 *
 * Seeded with a zero for every registered fake, and never created on demand. A
 * counter that sprang into existence on first read would answer `0` for a
 * misspelled RPC name, and a test whose subject silently reads zero forever is
 * worse than no test — that exact failure is recorded in the handoff, from the
 * other direction, as an instrument that passed a feature which had stopped
 * working. So an unknown key is absent, and the helper that reads these
 * (`playwright/helpers/mockCalls.ts`) treats absent as an error.
 */
const callCounts: Record<string, number> = {};

/** Where the counts live, for the browser suite to read. */
export const MOCK_CALLS_PROPERTY = "__kagentMockCalls";

function countCall(rpc: string): void {
  // Only counts what was registered. An unregistered RPC has already thrown
  // `Unimplemented` by the time this runs, so there is nothing to record.
  if (rpc in callCounts) callCounts[rpc] += 1;
}

function publishCallCounts(): void {
  for (const rpc of fakes.keys()) callCounts[rpc] = 0;
  if (typeof window === "undefined") return;
  (window as unknown as Record<string, unknown>)[MOCK_CALLS_PROPERTY] = callCounts;
}

// Runs once, after every fake above has been registered — which is why it is the
// last thing in the file.
publishCallCounts();

/**
 * The next occurrence, as the controller stamps it: none while paused. Only daily
 * schedules in UTC are worked out here; any other schedule has no next run in mock mode.
 */
function mockNextExecution(config: ScheduledRun["config"]) {
  if (!config || config.paused) return undefined;
  const timing = parseSchedule(config.schedule);
  if (timing.frequency !== "daily" || (config.timeZone || "UTC") !== "UTC") return undefined;
  const [hour, minute] = timing.time.split(":").map(Number);
  const now = new Date();
  const next = new Date(now);
  next.setUTCHours(hour, minute, 0, 0);
  if (next <= now) next.setUTCDate(next.getUTCDate() + 1);
  return timestampFromDate(next);
}

// Scheduling fixtures do not run agents. Manual triggers remain pending.
const scheduledRuns = [1, 2, 3].map((n) => create(ScheduledRunSchema, {
  id: `c686bd1d-9124-4e96-8df7-00000000000${n}`,
  etag: `d686bd1d-9124-4e96-8df7-00000000000${n}`,
  creator: MOCK_INSTANCE_CREATOR,
  agent: { namespace: "kagent", name: "k8s-agent-7f3a91c" },
  config: { name: n === 1 ? "Daily cluster report" : `Schedule ${n}`, schedule: n === 2 ? "0 6 1 1 *" : "0 9 * * *", timeZone: "UTC", prompt: "Summarize cluster health.", executionTimeout: { seconds: 900n } },
  createdAt: stamp("2026-09-01T09:00:00Z"),
  // The yearly one; the daily ones get theirs below.
  nextExecutionTime: n === 2 ? timestampFromDate(new Date(Date.UTC(new Date().getUTCFullYear() + 1, 0, 1, 6))) : undefined,
}));
for (const schedule of scheduledRuns) schedule.nextExecutionTime ??= mockNextExecution(schedule.config);
/*
 * One already deleted, because a delete now leaves the detail page and a reload resets
 * these fixtures — so the state a held link lands on had no way to be read otherwise.
 * Absent from the list, since `listScheduledRuns` drops what is deleted.
 */
scheduledRuns.push(create(ScheduledRunSchema, {
  id: "c686bd1d-9124-4e96-8df7-000000000004",
  etag: "d686bd1d-9124-4e96-8df7-000000000004",
  creator: MOCK_INSTANCE_CREATOR,
  agent: { namespace: "kagent", name: "k8s-agent-7f3a91c" },
  config: { name: "Retired sweep", schedule: "0 9 * * *", timeZone: "UTC", prompt: "Summarize cluster health.", executionTimeout: { seconds: 900n } },
  createdAt: stamp("2026-09-01T09:00:00Z"),
  deletedAt: stamp("2026-09-02T09:00:00Z"),
}));
const scheduleExecutions = Array.from({ length: 26 }, (_, i) => create(ScheduledRunExecutionSchema, {
  id: `a686bd1d-9124-4e96-8df7-${String(i).padStart(12, "0")}`,
  scheduledRunId: scheduledRuns[0].id,
  creator: MOCK_INSTANCE_CREATOR,
  trigger: { case: "scheduledTime", value: stamp("2026-09-01T09:00:00Z")! },
  prompt: "Summarize cluster health.", createdAt: stamp("2026-09-01T09:00:00Z"),
  deadline: stamp("2026-09-01T09:15:00Z"), completedAt: stamp(i === 1 ? "2026-09-01T09:15:00Z" : "2026-09-01T09:01:00Z"),
  state: i === 1 ? ScheduledRunExecutionState.TIMED_OUT : ScheduledRunExecutionState.SUCCEEDED,
  failureReason: i === 1 ? "Execution deadline exceeded" : "",
  sessionId: "6f1c9d20-1b7a-4a1e-9a3f-2c0d8e5b1a44", taskId: `mock-scheduled-task-${i}`,
}));
const scheduleRequests = new Map<string, ScheduledRun>();
function scheduledRunFor(id: string, call: MockCall) {
  const schedule = call.scenario !== "empty" && scheduledRuns.find((row) => row.id === id);
  if (!schedule) throw notFound("schedule");
  return schedule;
}
function schedulePage<T extends { id: string }>(rows: T[], page: { limit: number; pageToken: string } | undefined) {
  const start = page?.pageToken ? rows.findIndex((row) => row.id === page.pageToken) + 1 : 0;
  const size = page?.limit || 25;
  const result = rows.slice(start, start + size);
  return { rows: result, page: { nextPageToken: start + size < rows.length ? result[result.length - 1].id : "" } };
}
on(ScheduledRunService.method.listScheduledRuns, (input, call) => {
  const page = schedulePage(call.scenario === "empty" ? [] : scheduledRuns.filter((row) => !row.deletedAt), input.page);
  return { scheduledRuns: page.rows, page: page.page };
});
on(ScheduledRunService.method.getScheduledRun, (input, call) => ({ scheduledRun: scheduledRunFor(input.scheduledRunId, call) }));
on(ScheduledRunService.method.createScheduledRun, (input) => {
  const prior = scheduleRequests.get(input.requestId);
  if (prior) return { scheduledRun: prior };
  if (!input.requestId || !input.config?.prompt.trim() || !input.agent?.name || !input.agent.namespace) {
    throw new ConnectError("A prompt, request ID and an agent in one namespace are required", Code.InvalidArgument);
  }
  const schedule = create(ScheduledRunSchema, {
    id: randomId(), etag: randomId(), creator: MOCK_INSTANCE_CREATOR,
    agent: input.agent, config: input.config,
    createdAt: timestampFromDate(new Date()), nextExecutionTime: mockNextExecution(input.config),
  });
  scheduledRuns.unshift(schedule);
  scheduleRequests.set(input.requestId, schedule);
  return { scheduledRun: schedule };
});
on(ScheduledRunService.method.updateScheduledRun, (input, call) => {
  const schedule = scheduledRunFor(input.scheduledRunId, call);
  if (schedule.deletedAt) throw new ConnectError("Schedule was deleted", Code.FailedPrecondition);
  if (schedule.etag !== input.etag) throw new ConnectError("Schedule changed. Reopen the editor and retry.", Code.Aborted);
  schedule.config = input.config;
  schedule.nextExecutionTime = mockNextExecution(input.config);
  schedule.etag = randomId();
  return { scheduledRun: schedule };
});
on(ScheduledRunService.method.deleteScheduledRun, (input, call) => {
  const schedule = scheduledRunFor(input.scheduledRunId, call);
  schedule.deletedAt ??= timestampFromDate(new Date());
  schedule.nextExecutionTime = undefined;
  return { scheduledRun: schedule };
});
on(ScheduledRunService.method.triggerScheduledRun, (input, call) => {
  const schedule = scheduledRunFor(input.scheduledRunId, call);
  if (schedule.deletedAt) throw new ConnectError("Schedule was deleted", Code.FailedPrecondition);
  const prior = scheduleExecutions.find((row) => row.scheduledRunId === schedule.id && row.trigger.case === "manualRequestId" && row.trigger.value === input.requestId);
  if (prior) return { execution: prior };
  const execution = create(ScheduledRunExecutionSchema, {
    id: randomId(), scheduledRunId: schedule.id, creator: MOCK_INSTANCE_CREATOR,
    trigger: { case: "manualRequestId", value: input.requestId }, prompt: schedule.config?.prompt,
    state: ScheduledRunExecutionState.PENDING, createdAt: timestampFromDate(new Date()),
  });
  scheduleExecutions.unshift(execution);
  return { execution };
});
on(ScheduledRunService.method.listScheduledRunExecutions, (input, call) => {
  const page = schedulePage(call.scenario === "empty" ? [] : scheduleExecutions.filter((row) => row.scheduledRunId === input.scheduledRunId), input.page);
  return { executions: page.rows, page: page.page };
});

// Access requests behind the report_blocker cards in the "Weekly numbers" conversation.
const accessRequestId = (n: number) => `e1f0c2a4-5b6d-4e7f-8a9b-${String(n).padStart(12, "0")}`;
/** `egress.DroppedCovered`: the Agent's policy covers the origin, so the session's own grant is dropped. */
const DROPPED_COVERED = "The agent's egress policy already allows this origin";
const WEEKLY_AGENT = "analytics/reporting-agent-9d4e2f1";
const WEEKLY_SESSION = "5a3c8e17-4b92-4d05-9f61-8c2e7a03b4d9";
/** `agent|origin` pairs an Agent's own egress policy allows, as if someone applied its YAML. */
const agentEgress = new Set([`${WEEKLY_AGENT}|https://pastebin.com:443`]);
/** `session_egress_grant` rows. */
const sessionGrants = [
  { sessionId: WEEKLY_SESSION, key: "https://api.hubapi.com:443", createdAt: stamp("2026-11-30T08:30:00Z") },
  { sessionId: WEEKLY_SESSION, key: "https://pastebin.com:443", createdAt: stamp("2026-11-30T08:40:00Z") },
  { sessionId: WEEKLY_SESSION, key: "http://metrics-gateway.observability.svc.cluster.local:9090", createdAt: stamp("2026-11-30T08:45:00Z") },
];
interface MockAccessRequest {
  /** The Agent the request is for, as `namespace/name`. */
  agent: string;
  accessRequest: AccessRequest;
  reports: MessageInitShape<typeof BlockerReportSchema>[];
  agentPolicyYaml: string;
  warning: string;
}
/** The backend's YAML for the weekly agent; `policy` is its name for the origin. */
const weeklyYaml = (policy: string, origin: string) => `apiVersion: api.kagent.dev/v1alpha3
kind: EgressPolicy
metadata:
  name: ${policy}
  namespace: analytics
spec:
  destinations:
    - origin: ${origin}
# Then add the policy to Agent ${WEEKLY_AGENT}:
# spec:
#   egressPolicyRefs:
#     - name: ${policy}
`;
function weeklyRequest(n: number, key: string, target: string, reason: string, policy: string, warning = ""): MockAccessRequest {
  return {
    agent: WEEKLY_AGENT,
    accessRequest: create(AccessRequestSchema, { id: accessRequestId(n), key }),
    agentPolicyYaml: weeklyYaml(policy, key),
    warning,
    reports: [{ id: `f2a1b3c4-0000-4000-8000-${String(n).padStart(12, "0")}`, sessionId: WEEKLY_SESSION,
      target, reason }],
  };
}
const accessRequests: MockAccessRequest[] = [
  weeklyRequest(40, "https://api.stripe.com:443", "https://api.stripe.com/v1/charges", "I need last week's charges for the revenue table.",
    "reporting-agent-9d4e2f1-egress-11df05"),
  weeklyRequest(41, "https://api.hubapi.com:443", "https://api.hubapi.com/crm/v3/objects/deals", "I need the deal counts.", "reporting-agent-9d4e2f1-egress-7672fa"),
  weeklyRequest(42, "https://pastebin.com:443", "https://pastebin.com/api/api_post.php", "I want to share the table as a link.", "reporting-agent-9d4e2f1-egress-34c362"),
  weeklyRequest(43, "http://metrics.analytics.svc:9090", "http://metrics.analytics.svc:9090/api/v1/query", "I need the error-rate series.",
    "reporting-agent-9d4e2f1-egress-3020cf",
    "metrics.analytics.svc is inside the cluster or a private network. Allowing it lets the agent reach that service."),
];
function accessRequestFor(id: string, call: MockCall) {
  const found = call.scenario !== "empty" && accessRequests.find((row) => row.accessRequest.id === id);
  if (!found) throw new ConnectError("Access request not found", Code.NotFound);
  return found;
}
const agentAllows = (agent: string, key: string) => agentEgress.has(`${agent}|${key}`);
const ownGrant = (sessionId: string, key: string) => sessionGrants.find((g) => g.sessionId === sessionId && g.key === key);
/** `Sessions` in `service/accessrequest/egress.go`. The mock caller may update every Agent. */
function sessionAccess({ agent: agentRef, accessRequest: r }: MockAccessRequest, sessionId: string) {
  const agent = agentAllows(agentRef, r.key);
  const own = Boolean(ownGrant(sessionId, r.key));
  const droppedReason = agent && own ? DROPPED_COVERED : "";
  return create(SessionAccessSchema, { unblocked: agent || own, droppedReason, canGrant: (own && !droppedReason) || (!own && !agent) });
}
on(AccessRequestService.method.getAccessRequest, (input, call) => {
  const entry = accessRequestFor(input.accessRequestId, call);
  return {
    accessRequest: entry.accessRequest,
    reports: entry.reports.map((r) => ({ ...r, sessionAccess: sessionAccess(entry, r.sessionId ?? "") })),
    agentPolicyYaml: entry.agentPolicyYaml,
    warning: entry.warning,
  };
});
// `GrantForSession` in `service/accessrequest/review.go`.
on(AccessRequestService.method.grantForSession, (input, call) => {
  const entry = accessRequestFor(input.accessRequestId, call);
  const { key } = entry.accessRequest;
  if (!entry.reports.some((r) => r.sessionId === input.sessionId)) {
    throw new ConnectError(`Session ${input.sessionId} has no report of yours on this access request`, Code.FailedPrecondition);
  }
  const state = sessionAccess(entry, input.sessionId);
  if (state.droppedReason) throw new ConnectError(state.droppedReason, Code.FailedPrecondition);
  if (!state.canGrant) throw new ConnectError(`Session ${input.sessionId} already allows ${key}`, Code.FailedPrecondition);
  if (!ownGrant(input.sessionId, key)) {
    sessionGrants.push({ sessionId: input.sessionId, key, createdAt: timestampFromDate(new Date()) });
  }
  return {};
});
// Only the session creator: `instanceFor` answers not found to anyone else, as `requireCreator` does.
on(AccessRequestService.method.listSessionGrants, (input, call) => {
  const instance = instanceFor(input.sessionId, call);
  const grants = sessionGrants.filter((g) => g.sessionId === input.sessionId)
    .sort((a, b) => a.key.localeCompare(b.key))
    .map(({ key, createdAt }) => ({ key, createdAt,
      droppedReason: agentAllows(instance.agent ?? "", key) ? DROPPED_COVERED : "" }));
  return { grants };
});
on(AccessRequestService.method.revokeSessionGrant, (input, call) => {
  instanceFor(input.sessionId, call);
  const index = sessionGrants.findIndex((g) => g.sessionId === input.sessionId && g.key === input.key);
  if (index >= 0) sessionGrants.splice(index, 1);
  return {};
});

const agentMessage = (agent: Agent) => ({ ref: { namespace: agent.namespace, name: agent.name }, resource: structured("Agent", agent.resource) });
function agentFor(namespace: string, name: string, seed: Seed): Agent {
  const found = allAgents(seed).find(agent => agent.namespace === namespace && agent.name === name);
  if (!found) throw notFound("Agent");
  return found;
}
on(AgentService.method.listAgents, (input, call) => ({ agents: allAgents(call.seed).filter(agent => !input.namespace || agent.namespace === input.namespace).map(agentMessage) }));
on(AgentService.method.getAgent, (input, call) => ({ agent: agentMessage(agentFor(input.ref?.namespace ?? "", input.ref?.name ?? "", call.seed)) }));
function writeAgent(ref: {namespace: string; name: string} | undefined, value: JsonObject | undefined, seed: Seed, previous?: Agent): Agent {
  const namespace = requireNamespace(ref?.namespace ?? "");
  const name = requireOptionalName("agent", ref?.name);
  const resource = value as unknown as Agent["resource"];
  const spec = resource?.spec;
  if (!name || !spec || !spec.template || Number(spec.template.inline !== undefined) + Number(spec.template.ref !== undefined) !== 1 || (spec.template.ref && !spec.template.ref.name) || !spec.harnessRef?.name) {
    throw new ConnectError("Choose exactly one inline or ref template source and a Harness reference", Code.InvalidArgument);
  }
  const status = reconciledStatus(namespace, spec, seed, previous);
  return {ref: `${namespace}/${name}`, namespace, name, resource: {metadata: {...resource.metadata, namespace, name, generation: status?.observedGeneration}, spec, status}};
}
/**
 * What the controller reports once it has reconciled a written Agent (`controller/status.go`):
 * a missing ref fails ResolvedRefs and blocks later stages, and the last good revision survives.
 */
function reconciledStatus(namespace: string, spec: Agent["resource"]["spec"], seed: Seed, previous?: Agent): Agent["resource"]["status"] {
  const generation = (previous?.resource.status?.observedGeneration ?? 0) + 1;
  const desiredRevision = `rev-${stableHash(JSON.stringify(spec))}`;
  const latest = previous?.resource.status?.latestSuccessfulRevision;
  const condition = (type: string, ok: boolean, reason: string, message: string) =>
    ({type, status: ok ? "True" : "False", reason, message});
  const accepted = condition("Accepted", true, "Accepted", "Agent explicitly selects its template and harness");
  const missing = spec.template.ref && !allAgentTemplates(seed).some(row => row.namespace === namespace && row.name === spec.template.ref?.name)
    ? `AgentTemplate ${spec.template.ref.name} not found`
    : !allHarnesses(seed).some(row => row.namespace === namespace && row.name === spec.harnessRef.name)
      ? `Harness ${spec.harnessRef.name} not found` : undefined;
  if (missing) {
    return {observedGeneration: generation, desiredRevision, latestSuccessfulRevision: latest, conditions: [
      accepted,
      condition("ResolvedRefs", false, "ReferenceResolutionFailed", missing),
      condition("Compatible", false, "Blocked", "blocked by ResolvedRefs"),
      condition("Ready", false, "Blocked", "blocked by ResolvedRefs"),
      ...egressCondition(namespace, spec, generation),
    ]};
  }
  return {observedGeneration: generation, desiredRevision, latestSuccessfulRevision: desiredRevision, conditions: [
    accepted,
    condition("ResolvedRefs", true, "Resolved", "All runtime references resolved"),
    condition("Compatible", true, "Compatible", "Resolved configuration is compatible with the Harness"),
    condition("Ready", true, "Ready", "ActorTemplate golden snapshot is ready"),
    ...egressCondition(namespace, spec, generation),
  ]};
}
/** `EgressPoliciesApplied`, set only when the Agent references policies. Never affects Ready. */
function egressCondition(namespace: string, spec: Agent["resource"]["spec"], observedGeneration: number) {
  const refs = spec.egressPolicyRefs ?? [];
  if (refs.length === 0) return [];
  const missing = refs.filter((ref) => !allEgressPolicies().some((row) => row.namespace === namespace && row.name === ref.name));
  // Matches the controller: one issue per missing policy, each prefixed with its namespace/name.
  const message = missing.map((ref) => `${namespace}/${ref.name}: egresspolicies.api.kagent.dev "${ref.name}" not found`).join("; ");
  return [missing.length
    ? { type: "EgressPoliciesApplied", status: "False", reason: "EgressPolicyNotFound", message, observedGeneration }
    : { type: "EgressPoliciesApplied", status: "True", reason: "Applied", message: "All egress grants are admitted", observedGeneration }];
}
function stableHash(text: string): string {
  let hash = 0;
  for (const char of text) hash = (hash * 31 + char.charCodeAt(0)) >>> 0;
  return hash.toString(16).padStart(8, "0");
}
on(AgentService.method.createAgent, (input, call) => {
  const agent = writeAgent(input.ref, input.resource?.value, call.seed);
  if (allAgents(call.seed).some(row => row.ref === agent.ref)) throw new ConnectError("Agent already exists", Code.AlreadyExists);
  return {agent: agentMessage(saveAgent(agent))};
});
on(AgentService.method.updateAgent, (input, call) => {
  const previous = agentFor(input.ref?.namespace ?? "", input.ref?.name ?? "", call.seed);
  const agent = writeAgent(input.ref, input.resource?.value, call.seed, previous);
  return {agent: agentMessage(saveAgent(agent))};
});
on(AgentService.method.deleteAgent, (input, call) => {
  const agent = agentFor(input.ref?.namespace ?? "", input.ref?.name ?? "", call.seed);
  markDeleted(`Agent:${agent.ref}`);
  return {};
});

// ---------------------------------------------------------------------------
// Egress policies and sandbox templates
// ---------------------------------------------------------------------------

const egressPolicyMessage = (policy: EgressPolicy) => ({
  ref: { namespace: policy.namespace, name: policy.name },
  resource: structured("EgressPolicy", policy.resource),
});

function egressPolicyFor(namespace: string, name: string): EgressPolicy {
  const found = allEgressPolicies().find((row) => row.namespace === namespace && row.name === name);
  if (!found) throw new ConnectError(`EgressPolicy ${namespace}/${name} not found`, Code.NotFound);
  return found;
}

/** The CRD's schema and CEL rules, refused the way the API server refuses them. */
function admittedEgressPolicy(
  ref: { namespace?: string; name?: string } | undefined,
  value: JsonObject | undefined,
): EgressPolicy {
  const namespace = requireNamespace(ref?.namespace ?? "");
  const name = requireOptionalName("egress policy", ref?.name);
  if (!name) throw new ConnectError("EgressPolicy name is required", Code.InvalidArgument);
  const resource = value as unknown as EgressPolicyResource | undefined;
  const spec = { ...resource?.spec, destinations: resource?.spec?.destinations ?? [] };
  const problems = [...specProblems(spec), ...spec.destinations.flatMap(destinationProblems)];
  if (problems.length > 0) {
    throw new ConnectError(`EgressPolicy.api.kagent.dev "${name}" is invalid: ${problems.join(" ")}`, Code.InvalidArgument);
  }
  return {
    ref: `${namespace}/${name}`,
    namespace,
    name,
    resource: {
      apiVersion: KAGENT_API_VERSION,
      kind: "EgressPolicy",
      metadata: { ...resource?.metadata, name, namespace },
      spec,
    },
  };
}

on(EgressPolicyService.method.listEgressPolicies, (input, call) => {
  if (call.scenario === "empty") return { egressPolicies: [] };
  const scope = input.namespace.trim();
  return {
    egressPolicies: allEgressPolicies()
      .filter((row) => scope === "" || row.namespace === scope)
      .map(egressPolicyMessage),
  };
});

on(EgressPolicyService.method.getEgressPolicy, (input) => ({
  egressPolicy: egressPolicyMessage(egressPolicyFor(input.ref?.namespace ?? "", input.ref?.name ?? "")),
}));

on(EgressPolicyService.method.createEgressPolicy, (input) => {
  const policy = admittedEgressPolicy(input.ref, input.resource?.value);
  if (allEgressPolicies().some((row) => row.ref === policy.ref)) {
    throw new ConnectError(`EgressPolicy ${policy.ref} already exists`, Code.AlreadyExists);
  }
  const metadata = { ...policy.resource.metadata, resourceVersion: undefined, generation: 1 };
  return { egressPolicy: egressPolicyMessage(saveEgressPolicy({ ...policy, resource: { ...policy.resource, metadata } })) };
});

// Replaces spec and labels only, and refuses a stale resourceVersion as the controller does.
on(EgressPolicyService.method.updateEgressPolicy, (input) => {
  const previous = egressPolicyFor(input.ref?.namespace ?? "", input.ref?.name ?? "");
  const next = admittedEgressPolicy(input.ref, input.resource?.value);
  const sent = next.resource.metadata.resourceVersion;
  if (sent && sent !== previous.resource.metadata.resourceVersion) {
    throw new ConnectError("EgressPolicy was modified; reload and retry", Code.Aborted);
  }
  return {
    egressPolicy: egressPolicyMessage(
      saveEgressPolicy({
        ...previous,
        resource: {
          ...previous.resource,
          metadata: {
            ...previous.resource.metadata,
            labels: next.resource.metadata.labels,
            generation: (previous.resource.metadata.generation ?? 1) + 1,
          },
          spec: next.resource.spec,
        },
      }),
    ),
  };
});

on(EgressPolicyService.method.deleteEgressPolicy, (input) => {
  deleteEgressPolicy(egressPolicyFor(input.ref?.namespace ?? "", input.ref?.name ?? ""));
  return {};
});

on(SandboxTemplateService.method.listSandboxTemplates, (input, call) => {
  if (call.scenario === "empty") return { sandboxTemplates: [] };
  const scope = input.namespace.trim();
  return {
    sandboxTemplates: mockSandboxTemplates
      .filter((row) => scope === "" || row.namespace === scope)
      .map((row) => ({
        ref: { namespace: row.namespace, name: row.name },
        resource: structured("SandboxTemplate", row.resource),
        workloadImage: "",
      })),
  };
});
