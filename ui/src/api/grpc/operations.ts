import { RuntimeState, RuntimeOperation } from "@/generated/kagent/api/v1/runtime_pb";
import { AgentService, type Agent as PbAgent } from "@/generated/kagent/api/v1/agents_pb";
import type { Agent, AgentResource } from "../domain/agents";
import { ActorState, type Actor as PbActor, type ActorTemplate as PbActorTemplate, type Worker as PbWorker, SnapshotStorageState } from "@/generated/api/ateapi/v1/ateapi_pb";
import { ScheduledRunService } from "@/generated/kagent/api/v1/scheduled_runs_pb";
/**
 * What each operation id actually calls.
 *
 * One entry per id in `../operations.ts`, each one an RPC on one of the
 * controller's gRPC services plus the conversion between its proto messages and
 * this app's domain types. Nothing above this file names a service or a method.
 *
 * ## The map from ids to RPCs
 *
 * Most ids are a single RPC. These are not, and each is a decision rather than a
 * detail:
 *
 * - **`models.providers`** merges `ListSupportedModelProviders` (the providers the
 *   controller ships with) and `ListConfiguredProviders` (the ones an operator
 *   added). The old REST endpoint returned one list and the UI's provider picker
 *   still wants one; keeping them apart here would mean every caller merging them
 *   itself.
 * - **`mcpServers.list`** is also how a single tool server is read, because
 *   `ToolService` has **no GetToolServer RPC**. Nothing in the app reads one today
 *   — which is why there is no `mcpServers.get` id — and anything that starts to
 *   has to filter the list.
 *
 * ## What is not reachable from here
 *
 * `ListProviderModels` (refresh one provider's catalogue),
 * `ListToolServerTypes`, the MCP-app RPCs
 * (`ListMCPAppTools`, `CallMCPAppTool`, `ReadMCPAppResource`), the
 * `SystemService`'s `GetVersion` and `GetCurrentUser` exist on the controller and
 * have no operation id, because
 * nothing in the app calls them yet. Adding one is a new id here, not a new path
 * anywhere else.
 *
 * `CheckpointService` is reached through the `agentInstances.checkpoints.*` ids, and
 * **`agentInstances.fork`** composes two of them — a checkpoint of the conversation
 * as it stands, then a fork of it. `GetCheckpoint` and `DeleteCheckpoint` have no id:
 * the conversation page reads boundaries from the list and nothing removes one yet.
 */

import { ModelService } from "@/generated/kagent/api/v1/models_pb";
import { ToolService } from "@/generated/kagent/api/v1/tools_pb";
import { PromptTemplateService } from "@/generated/kagent/api/v1/prompts_pb";
import {
  SystemService,
} from "@/generated/kagent/api/v1/system_pb";
import { HarnessService } from "@/generated/kagent/api/v1/harnesses_pb";
import type { Harness as PbHarness } from "@/generated/kagent/api/v1/harnesses_pb";
import { AgentTemplateService } from "@/generated/kagent/api/v1/agent_templates_pb";
import type { AgentTemplate as PbAgentTemplate } from "@/generated/kagent/api/v1/agent_templates_pb";
import { SessionService } from "@/generated/kagent/api/v1/sessions_pb";
import {
  EgressPolicyService,
  type EgressPolicy as PbEgressPolicy,
} from "@/generated/kagent/api/v1/egress_policies_pb";
import {
  SandboxTemplateService,
  type SandboxTemplate as PbSandboxTemplate,
} from "@/generated/kagent/api/v1/sandbox_templates_pb";
import type { SessionShare as PbSessionShare } from "@/generated/kagent/api/v1/sessions_pb";
import type { Session as PbSession } from "@/generated/kagent/api/v1/sessions_pb";
import {
  CheckpointService,
  CheckpointState as PbCheckpointState,
} from "@/generated/kagent/api/v1/checkpoints_pb";
import type { Checkpoint as PbCheckpoint } from "@/generated/kagent/api/v1/checkpoints_pb";
import type { ToolServer as PbToolServer } from "@/generated/kagent/api/v1/tools_pb";
import type {
  SubstrateWorkerPool as PbSubstrateWorkerPool,
} from "@/generated/kagent/api/v1/system_pb";
import type { StructuredObject } from "@/generated/kagent/api/v1/common_pb";
import { ApiError, fromConnectError, isApiError, rethrowIfAborted } from "../ApiError";
import { operationContext, serviceClient } from "../transport";
import {
  KAGENT_API_VERSION,
  isoFrom,
  list,
  orUndefined,
  refToString,
  toNumber,
  unwrap,
  wrap,
} from "./wire";
import type { ModelConfig, ModelConfigSpec, Provider } from "../domain/models";
import type {
  ToolServerResponse,
  ToolsResponse,
} from "../domain/mcpServers";
import type { PromptTemplateDetail, PromptTemplateSummary } from "../domain/prompts";
import type {
  SubstrateActorEntry,
  SubstrateActorTemplateEntry,
  SubstrateWorkerEntry,
  SubstrateWorkerPoolEntry,
} from "../domain/substrate";
import type { Harness } from "../domain/harnesses";
import type {
  AgentTemplate,
  AgentTemplateResource,
} from "../domain/agentTemplates";
import type {
  AgentInstance,
  AgentInstanceOperation,
  AgentInstanceShare,
  AgentInstanceState,
} from "../domain/agentInstances";
import type { Checkpoint, CheckpointState } from "../domain/checkpoints";
import type { EgressRule, EgressPolicy, EgressPolicyResource } from "../domain/egressPolicies";
import type { CatalogEntry, CatalogKind } from "../domain/catalog";
import type { SandboxTemplate, SandboxTemplateResource } from "../domain/sandboxTemplates";
import type {
  ApiOperations,
  OperationCallOptions,
  SubstratePageInput,
} from "../operations";
import { fromJson, toJson, type JsonValue, type MessageShape } from "@bufbuild/protobuf";
import { ValueSchema, type Timestamp } from "@bufbuild/protobuf/wkt";
import { CatalogService, type CatalogResourceSchema } from "@/generated/kagent/api/v1/catalog_pb";
import { createContextValues } from "@connectrpc/connect";
import { getConversationClient } from "../conversation";
import { SHARE_HEADER } from "../shareToken";

/**
 * The call options every RPC is given.
 *
 * `contextValues` is what carries the operation id into the transport, where the
 * interceptor that runs registered transforms can read it — a service and a
 * method are not enough to identify an operation (`models.providers` uses two).
 */
function call(operation: keyof ApiOperations, options: OperationCallOptions) {
  return {
    signal: options.signal,
    contextValues: createContextValues().set(operationContext, operation),
  };
}

/** Turns whatever a call rejected with into an `ApiError` naming the RPC. */
async function rpc<T>(
  name: string,
  signal: AbortSignal | undefined,
  run: () => Promise<T>,
): Promise<T> {
  try {
    return await run();
  } catch (error) {
    rethrowIfAborted(error, signal);
    throw fromConnectError(error, name);
  }
}

// region Models

/** `spec` lives inside the resource; the ref is carried beside it. */
function toModelConfig(
  ref: string,
  resource: StructuredObject | undefined,
  rpcName: string,
): ModelConfig {
  const object = unwrap<{ spec?: ModelConfigSpec }>(
    resource,
    rpcName,
    "model configuration",
  );
  // A ModelConfig with no spec is not something to render as a blank form: the
  // resource exists and the one field the whole screen is about is missing.
  if (!object.spec) {
    throw new ApiError(`The model configuration ${ref} carries no spec.`, {
      kind: "parse",
      url: rpcName,
    });
  }
  return { ref, spec: object.spec };
}

/**
 * The ModelConfig custom resource a write sends.
 *
 * The controller decodes the envelope into a whole `ModelConfig` and keeps only
 * its `spec` (`modelServer.modelConfigSpec`), but it decodes the whole object —
 * so the kind has to be right (`structuredobject.ToGo` rejects a mismatch) and
 * the metadata has to agree with the ref.
 */
function modelConfigResource(ref: string, spec: ModelConfigSpec) {
  const slash = ref.indexOf("/");
  const namespace = slash === -1 ? "" : ref.slice(0, slash);
  const name = slash === -1 ? ref : ref.slice(slash + 1);
  return {
    ref: { namespace, name },
    resource: wrap("ModelConfig", {
      apiVersion: KAGENT_API_VERSION,
      kind: "ModelConfig",
      metadata: { name, namespace },
      spec,
    }),
  };
}

const models: Pick<
  ApiOperations,
  | "models.list"
  | "models.get"
  | "models.create"
  | "models.update"
  | "models.delete"
  | "models.providers"
  | "models.providerModels"
> = {
  "models.list": async (_input, options) => {
    const name = "ModelService/ListModelConfigs";
    const response = await rpc(name, options.signal, () =>
      serviceClient(ModelService).listModelConfigs({}, call("models.list", options)),
    );
    return list(response.modelConfigs).map((entry) =>
      toModelConfig(refToString(entry.ref), entry.resource, name),
    );
  },

  "models.get": async (input, options) => {
    const name = "ModelService/GetModelConfig";
    const response = await rpc(name, options.signal, () =>
      serviceClient(ModelService).getModelConfig(
        { ref: { namespace: input.namespace, name: input.name } },
        call("models.get", options),
      ),
    );
    const entry = required(
      response.modelConfig,
      name,
      `model ${input.namespace}/${input.name}`,
    );
    return toModelConfig(refToString(entry.ref), entry.resource, name);
  },

  "models.create": async (input, options) => {
    const name = "ModelService/CreateModelConfig";
    const { payload } = input;
    const response = await rpc(name, options.signal, () =>
      serviceClient(ModelService).createModelConfig(
        {
          ...modelConfigResource(payload.ref, payload.spec),
          apiKey: payload.apiKey ?? "",
          secrets: payload.secrets ?? [],
        },
        call("models.create", options),
      ),
    );
    const entry = required(response.modelConfig, name, "created model");
    return toModelConfig(refToString(entry.ref), entry.resource, name);
  },

  "models.update": async (input, options) => {
    const name = "ModelService/UpdateModelConfig";
    const ref = `${input.namespace}/${input.name}`;
    const response = await rpc(name, options.signal, () =>
      serviceClient(ModelService).updateModelConfig(
        {
          ...modelConfigResource(ref, input.payload.spec),
          // `optional string` in the proto, so omitting it and sending `""` are
          // different requests: omitted leaves the stored key alone, empty clears
          // it. A form that did not touch the key must not clear it.
          apiKey: input.payload.apiKey === undefined ? undefined : input.payload.apiKey,
          secrets: input.payload.secrets ?? [],
        },
        call("models.update", options),
      ),
    );
    const entry = required(response.modelConfig, name, `updated model ${ref}`);
    return toModelConfig(refToString(entry.ref), entry.resource, name);
  },

  "models.delete": async (input, options) => {
    await rpc("ModelService/DeleteModelConfig", options.signal, () =>
      serviceClient(ModelService).deleteModelConfig(
        { ref: { namespace: input.namespace, name: input.name } },
        call("models.delete", options),
      ),
    );
  },

  "models.providers": async (_input, options) => {
    const client = serviceClient(ModelService);

    // Both lists, in parallel: a picker that offered only the stock providers
    // would silently hide whatever the operator added, and one that offered only
    // the configured ones would be empty on a fresh install.
    const [supported, configured] = await Promise.all([
      rpc("ModelService/ListSupportedModelProviders", options.signal, () =>
        client.listSupportedModelProviders({}, call("models.providers", options)),
      ),
      rpc("ModelService/ListConfiguredProviders", options.signal, () =>
        client.listConfiguredProviders({}, call("models.providers", options)),
      ),
    ]);

    const stock: Provider[] = list(supported.providers).map((provider) => ({
      name: provider.name,
      type: provider.type,
      requiredParams: list(provider.requiredParams),
      optionalParams: list(provider.optionalParams),
      source: "stock",
    }));

    // A configured provider carries no parameter lists — the controller does not
    // report any — so the fields are empty rather than absent, because every
    // caller iterates them.
    const added: Provider[] = list(configured.providers).map((provider) => ({
      name: provider.name,
      type: provider.type,
      requiredParams: [],
      optionalParams: [],
      source: "configured",
      endpoint: orUndefined(provider.endpoint),
    }));

    return [...stock, ...added];
  },

  "models.providerModels": async (_input, options) => {
    const name = "ModelService/ListSupportedModels";
    const response = await rpc(name, options.signal, () =>
      serviceClient(ModelService).listSupportedModels(
        {},
        call("models.providerModels", options),
      ),
    );

    const grouped: Record<string, Array<{ name: string; function_calling: boolean }>> = {};
    for (const provider of list(response.providers)) {
      grouped[provider.provider] = list(provider.models).map((model) => ({
        name: model.name,
        // Snake-cased on purpose: this is the name every picker in the app already
        // reads, and renaming it here would rename it in eight components for no
        // gain.
        function_calling: model.functionCalling,
      }));
    }
    return grouped;
  },
};

// endregion

// region Tool servers

function toToolServerRow(server: PbToolServer): ToolServerResponse {
  return {
    ref: server.ref,
    groupKind: server.groupKind,
    discoveredTools: list(server.discoveredTools).map((tool) => ({
      name: tool.name,
      description: tool.description,
    })),
  };
}

const toolServers: Pick<
  ApiOperations,
  "mcpServers.list" | "mcpServers.create" | "mcpServers.delete" | "tools.list"
> = {
  "mcpServers.list": async (_input, options) => {
    const response = await rpc("ToolService/ListToolServers", options.signal, () =>
      serviceClient(ToolService).listToolServers({}, call("mcpServers.list", options)),
    );
    return list(response.toolServers).map(toToolServerRow);
  },

  "mcpServers.create": async (input, options) => {
    const name = "ToolService/CreateToolServer";
    const { payload } = input;
    const server = payload.remoteMCPServer;

    if (!server) {
      throw new ApiError(
        `A ${payload.type} was asked for, but no ${payload.type} was supplied.`,
        { kind: "parse", url: name },
      );
    }

    const response = await rpc(name, options.signal, () =>
      serviceClient(ToolService).createToolServer(
        {
          type: payload.type,
          ref: {
            namespace: server.metadata.namespace ?? "",
            name: server.metadata.name,
          },
          // The envelope's kind is the server type, which is what the handler
          // checks it against (`decodeCreateToolServerResource`).
          resource: wrap(payload.type, server, KAGENT_API_VERSION),
          secrets: payload.secrets ?? [],
        },
        call("mcpServers.create", options),
      ),
    );

    // The RPC answers with the created resource rather than with a list row, so
    // the row is assembled here. `discoveredTools` is empty because it is: the
    // controller has not handshaken with the server yet, and claiming otherwise
    // would put tools on screen that nothing has confirmed exist.
    const created = response.resource;
    const metadata = (created?.value as { metadata?: { name?: string; namespace?: string } })
      ?.metadata;
    const group = (created?.apiVersion ?? "").split("/")[0];

    return {
      ref: `${metadata?.namespace ?? server.metadata.namespace ?? ""}/${
        metadata?.name ?? server.metadata.name
      }`,
      groupKind: group ? `${created?.kind ?? payload.type}.${group}` : payload.type,
      discoveredTools: [],
    };
  },

  "mcpServers.delete": async (input, options) => {
    await rpc("ToolService/DeleteToolServer", options.signal, () =>
      serviceClient(ToolService).deleteToolServer(
        { ref: { namespace: input.namespace, name: input.name } },
        call("mcpServers.delete", options),
      ),
    );
  },

  "tools.list": async (_input, options) => {
    const name = "ToolService/ListTools";
    const response = await rpc(name, options.signal, () =>
      serviceClient(ToolService).listTools({}, call("tools.list", options)),
    );
    // Each entry wraps a `database.Tool` marshalled to JSON, so the row inside is
    // already exactly `ToolsResponse` — snake-cased names included.
    return list(response.tools).map((tool) =>
      unwrap<ToolsResponse>(tool.resource, name, "tool"),
    );
  },
};

// endregion

// region Prompt libraries

const prompts: Pick<
  ApiOperations,
  "prompts.list" | "prompts.get" | "prompts.create" | "prompts.update" | "prompts.delete"
> = {
  "prompts.list": async (input, options) => {
    const response = await rpc(
      "PromptTemplateService/ListPromptTemplates",
      options.signal,
      () =>
        serviceClient(PromptTemplateService).listPromptTemplates(
          { namespace: input.namespace ?? "" },
          call("prompts.list", options),
        ),
    );
    return list(response.promptTemplates).map((entry): PromptTemplateSummary => ({
      namespace: entry.ref?.namespace ?? "",
      name: entry.ref?.name ?? "",
      keyCount: entry.keyCount,
      keys: list(entry.keys),
    }));
  },

  "prompts.get": async (input, options) => {
    const name = "PromptTemplateService/GetPromptTemplate";
    const response = await rpc(name, options.signal, () =>
      serviceClient(PromptTemplateService).getPromptTemplate(
        { ref: { namespace: input.namespace, name: input.name } },
        call("prompts.get", options),
      ),
    );
    return toPromptDetail(
      required(
        response.promptTemplate,
        name,
        `prompt library ${input.namespace}/${input.name}`,
      ),
    );
  },

  "prompts.create": async (input, options) => {
    const name = "PromptTemplateService/CreatePromptTemplate";
    const { payload } = input;
    const response = await rpc(name, options.signal, () =>
      serviceClient(PromptTemplateService).createPromptTemplate(
        {
          ref: { namespace: payload.namespace, name: payload.name },
          data: payload.data,
        },
        call("prompts.create", options),
      ),
    );
    return toPromptDetail(
      required(response.promptTemplate, name, "created prompt library"),
    );
  },

  "prompts.update": async (input, options) => {
    const name = "PromptTemplateService/UpdatePromptTemplate";
    const response = await rpc(name, options.signal, () =>
      serviceClient(PromptTemplateService).updatePromptTemplate(
        {
          ref: { namespace: input.namespace, name: input.name },
          data: input.payload.data,
        },
        call("prompts.update", options),
      ),
    );
    return toPromptDetail(
      required(
        response.promptTemplate,
        name,
        `prompt library ${input.namespace}/${input.name}`,
      ),
    );
  },

  "prompts.delete": async (input, options) => {
    await rpc("PromptTemplateService/DeletePromptTemplate", options.signal, () =>
      serviceClient(PromptTemplateService).deletePromptTemplate(
        { ref: { namespace: input.namespace, name: input.name } },
        call("prompts.delete", options),
      ),
    );
  },
};

function toPromptDetail(template: {
  ref?: { namespace: string; name: string };
  data: Record<string, string>;
}): PromptTemplateDetail {
  return {
    namespace: template.ref?.namespace ?? "",
    name: template.ref?.name ?? "",
    data: template.data ?? {},
  };
}

// endregion

// region Agent instances

/**
 * The two enums, as the words the domain type carries.
 *
 * Written as complete records keyed by the generated enum, so adding a member to
 * the proto and regenerating breaks `yarn typecheck` here — which is the only
 * place that would otherwise keep quiet about it and render the new state as a
 * blank cell.
 */
const INSTANCE_STATE_BY_ENUM: Record<RuntimeState, AgentInstanceState> = {
  [RuntimeState.UNSPECIFIED]: "unspecified",
  [RuntimeState.CREATING]: "creating",
  [RuntimeState.READY]: "ready",
  [RuntimeState.SUSPENDED]: "suspended",
  [RuntimeState.FAILED]: "failed",
  [RuntimeState.DELETING]: "deleting",
  [RuntimeState.DELETED]: "deleted",
};

const INSTANCE_OPERATION_BY_ENUM: Record<
  RuntimeOperation,
  AgentInstanceOperation
> = {
  [RuntimeOperation.UNSPECIFIED]: "unspecified",
  [RuntimeOperation.NONE]: "unspecified",
  [RuntimeOperation.CREATE]: "create",
  [RuntimeOperation.SUSPEND]: "suspend",
  [RuntimeOperation.RESUME]: "resume",
  [RuntimeOperation.DELETE]: "delete",
  [RuntimeOperation.REVERT]: "revert",
  [RuntimeOperation.UPGRADE]: "upgrade",
};

/**
 * Map a Session protobuf into the existing conversation view model.
 *
 * Nothing is unwrapped here: an instance is a row in the controller's database
 * rather than a custom resource, so there is no `StructuredObject` in the way —
 * this is a rename and a pair of enum conversions, and that is the whole job.
 *
 * The `?? "unknown"` on each enum is not dead code, however much the types make it
 * look so. The generated enum describes the proto this build was compiled against;
 * a newer controller can send a number outside it, and the lookup then yields
 * `undefined`. Falling through to `"unknown"` puts that on screen as an unknown
 * state instead of an empty cell.
 */
function toAgentInstance(instance: PbSession): AgentInstance {
  return {
    id: instance.id,
    contextId: instance.contextId,
    // Carried through as it arrives, empty included: empty means unnamed, which is
    // a state the controller writes deliberately and every row predating the column
    // is in. Turning it into `undefined` here would make every caller handle two
    // spellings of the same fact.
    name: instance.name,
    creator: instance.creator,
    agent: orUndefined(refToString(instance.agent?.ref)),
    preparedRevision: orUndefined(instance.preparedRevision),
    a2aAuthority: orUndefined(instance.a2aAuthority),
    state: INSTANCE_STATE_BY_ENUM[instance.state] ?? "unknown",
    operation: INSTANCE_OPERATION_BY_ENUM[instance.operation] ?? "unknown",
    // Present but empty is a real answer — the controller recorded a failure and
    // said nothing about it — so the message's presence decides this, not its
    // contents. `orUndefined` then keeps the two halves separately absent.
    failure: instance.failure
      ? {
          reason: orUndefined(instance.failure.reason),
          message: orUndefined(instance.failure.message),
        }
      : undefined,
    createdAt: isoFrom(instance.createdAt),
    updatedAt: isoFrom(instance.updatedAt),
  };
}

/**
 * How many pages `agentInstances.list` will follow before giving up.
 *
 * The list is paged — the controller answers at most 100 rows and hands back a
 * token — and a page that showed only the first hundred while saying nothing would
 * be exactly the quiet half-truth this codebase keeps having to undo. So every page
 * is followed.
 *
 * The cap exists because "follow the token until it is empty" trusts the server to
 * eventually clear it, and a server that does not would spin here forever with the
 * page stuck on a spinner. At 100 rows a page this is 5,000 instances, far past any
 * real namespace; reaching it means the token is not advancing, which is a fault
 * worth reporting rather than a list worth truncating.
 */
const INSTANCE_PAGE_LIMIT = 50;

function toAgentInstanceShare(share: PbSessionShare): AgentInstanceShare {
  return {
    id: share.id,
    agentInstanceId: share.sessionId,
    token: share.token,
    allowFork: share.allowFork,
    outOfDate: share.outOfDate,
    sharedAt: isoFrom(share.sharedAt),
    createdAt: isoFrom(share.createdAt),
  };
}

const CHECKPOINT_STATE_FROM_PB: Partial<Record<PbCheckpointState, CheckpointState>> = {
  [PbCheckpointState.UNSPECIFIED]: "unspecified",
  [PbCheckpointState.CREATING]: "creating",
  [PbCheckpointState.READY]: "ready",
  [PbCheckpointState.FAILED]: "failed",
  [PbCheckpointState.DELETING]: "deleting",
};

/**
 * One saved turn boundary.
 *
 * A state this build has not heard of becomes `unknown` rather than `ready`: the
 * the conversation page offers a fork from anything ready, and a newer controller adding a state must
 * not have that read as an invitation.
 */
function toCheckpoint(checkpoint: PbCheckpoint): Checkpoint {
  return {
    id: checkpoint.id,
    agentInstanceId: checkpoint.sessionId,
    name: checkpoint.name,
    headTaskId: checkpoint.headTaskId,
    state: CHECKPOINT_STATE_FROM_PB[checkpoint.state] ?? "unknown",
    createdAt: isoFrom(checkpoint.createdAt),
    failure: checkpoint.failure?.message || undefined,
  };
}

const agentInstances: Pick<
  ApiOperations,
  | "agentInstances.checkpoints.create"
  | "agentInstances.checkpoints.list"
  | "agentInstances.checkpoints.fork"
  | "agentInstances.checkpoints.delete"
  | "agentInstances.checkpoints.rename"
  | "agentInstances.shares.list"
  | "agentInstances.shares.create"
  | "agentInstances.shares.update"
  | "agentInstances.shares.revoke"
  | "agentInstances.shares.resolve"
  | "agentInstances.shares.fork"
  | "agentInstances.list"
  | "agentInstances.get"
  | "agentInstances.create"
  | "agentInstances.rename"
  | "agentInstances.fork"
  | "agentInstances.delete"
  | "agentInstances.revert"
> = {
  "agentInstances.list": async (input, options) => {
    const name = "SessionService/ListSessions";
    const rows: AgentInstance[] = [];
    let pageToken = "";

    for (let page = 0; page < INSTANCE_PAGE_LIMIT; page += 1) {
      const response = await rpc(name, options.signal, () =>
        serviceClient(SessionService).listSessions(
          {
            allCreators: input.allCreators ?? false,
            // Filter by Agent on the server before pagination, so conversations
            // on later pages are included in the results.
            agent: input.agent,
            // No `limit`: the controller's own default (50) is a better answer than
            // a number invented here, and it rejects anything over 100 outright.
            page: { pageToken },
          },
          call("agentInstances.list", options),
        ),
      );

      rows.push(...list(response.sessions).map(toAgentInstance));

      const next = response.page?.nextPageToken ?? "";
      if (!next) return rows;
      // A token that has not changed is a server that is not advancing. Left
      // alone it would re-read the same page until the cap, so it is caught here
      // where the reason is still obvious.
      if (next === pageToken) {
        throw new ApiError(
          "The API repeated the same page of agent instances instead of advancing.",
          { kind: "parse", url: name },
        );
      }
      pageToken = next;
    }

    throw new ApiError(
      `The API offered more than ${INSTANCE_PAGE_LIMIT} pages of agent instances; the list was not read to the end.`,
      { kind: "parse", url: name },
    );
  },

  "agentInstances.create": async (input, options) => {
    const name = "SessionService/CreateSession";
    const response = await rpc(name, options.signal, () =>
      serviceClient(SessionService).createSession(
        {
          agent: input.agent,
          requestId: input.requestId,
          // Optional, and empty means unnamed rather than untitled-by-mistake: a
          // conversation started from a "New conversation" button has nothing to be called
          // yet, and inventing a name for it would be putting words in the reader's
          // mouth that they would then have to clear.
          name: input.name ?? "",
        },
        call("agentInstances.create", options),
      ),
    );
    return toAgentInstance(required(response.session, name, "created agent instance"));
  },

  /*
   * Renaming a conversation, which is the one write on this service that is not a
   * lifecycle operation.
   *
   * It authorises as a write — `AccessUpdate` in the controller's policy — so a
   * read-only share link cannot retitle a conversation for everybody holding the
   * link. And it is scoped to the creator, like every other read of an instance, so
   * a conversation somebody else started cannot be renamed even by a reader who can
   * see it in a list.
   *
   * An empty name is valid and clears the title, returning the conversation to being
   * identified by its id.
   */
  "agentInstances.rename": async (input, options) => {
    const name = "SessionService/UpdateSessionName";
    const response = await rpc(name, options.signal, () =>
      serviceClient(SessionService).updateSessionName(
        { sessionId: input.id, name: input.name },
        call("agentInstances.rename", options),
      ),
    );
    return toAgentInstance(required(response.session, name, "renamed agent instance"));
  },

  /*
   * The boundary a fork can start from, saved where the conversation stands now.
   *
   * Synchronous: the controller copies the runtime snapshot before it answers, so the
   * reply is `ready` or `failed` and never `creating`. A state that is neither is
   * raised here rather than handed on, because everything downstream of a checkpoint
   * assumes it can be forked.
   */
  "agentInstances.checkpoints.create": async (input, options) => {
    const name = "CheckpointService/CreateCheckpoint";
    const deadline = Date.now() + 30_000;
    let created;
    for (;;) {
      options.signal?.throwIfAborted();
      try {
        created = await rpc(name, options.signal, () =>
          serviceClient(CheckpointService).createCheckpoint(
            { sessionId: input.id, requestId: input.requestId, expectedHeadTaskId: input.expectedHeadTaskId },
            call("agentInstances.checkpoints.create", options),
          ),
        );
        break;
      } catch (error) {
        // A retry must keep both the selected boundary and the request identity.
        if (!(error instanceof ApiError) || error.reason !== "KAGENT_CHECKPOINT_SNAPSHOT_PENDING" || Date.now() >= deadline) throw error;
        await new Promise((resolve) => setTimeout(resolve, 250));
      }
    }
    const checkpoint = toCheckpoint(required(created.checkpoint, name, "checkpoint"));
    if (checkpoint.state !== "ready") {
      throw new ApiError(checkpoint.failure || "The snapshot did not become ready.", {
        kind: "http",
        url: name,
        status: 500,
      });
    }
    return checkpoint;
  },

  /*
   * Newest first, because that is the order the conversation page needs them in and the controller
   * does not promise one. One page: a conversation's boundaries are counted in
   * handfuls, and paging a list this short would be machinery with nothing to do.
   */
  "agentInstances.checkpoints.list": async (input, options) => {
    const name = "CheckpointService/ListCheckpoints";
    const response = await rpc(name, options.signal, () =>
      serviceClient(CheckpointService).listCheckpoints(
        { sessionId: input.id },
        call("agentInstances.checkpoints.list", options),
      ),
    );
    return list(response.checkpoints)
      .map(toCheckpoint)
      .sort((left, right) => (right.createdAt ?? "").localeCompare(left.createdAt ?? ""));
  },

  /*
   * The fork of a boundary saved earlier, which is where the history it holds stops.
   *
   * `ForkSession` names the fork after the snapshot, so the conversation page sends no name
   * and takes that. `name` is for the caller that wants something else — duplicating a
   * conversation from the rail, which titles the copy after the conversation — and it
   * costs a second call because the fork RPC has nowhere to put it.
   */
  "agentInstances.checkpoints.fork": async (input, options) => {
    const name = "CheckpointService/ForkSession";
    const forked = await rpc(name, options.signal, () =>
      serviceClient(CheckpointService).forkSession(
        { checkpointId: input.checkpointId, requestId: input.requestId },
        call("agentInstances.checkpoints.fork", options),
      ),
    );
    const instance = toAgentInstance(required(forked.session, name, "forked agent instance"));
    if (!input.name) return instance;
    return agentInstances["agentInstances.rename"]({ id: instance.id, name: input.name }, options);
  },

  /*
   * The name a reader gave a boundary, which the fork of it inherits.
   *
   * Empty is not a no-op: the controller restores its generated default, so the
   * record that comes back is what the boundary is now called rather than what was
   * sent — which is why this answers with the checkpoint instead of nothing.
   */
  "agentInstances.checkpoints.rename": async (input, options) => {
    const name = "CheckpointService/UpdateCheckpointName";
    const response = await rpc(name, options.signal, () =>
      serviceClient(CheckpointService).updateCheckpointName(
        { checkpointId: input.checkpointId, name: input.name },
        call("agentInstances.checkpoints.rename", options),
      ),
    );
    return toCheckpoint(required(response.checkpoint, name, "renamed checkpoint"));
  },

  "agentInstances.checkpoints.delete": async (input, options) => {
    await rpc("CheckpointService/DeleteCheckpoint", options.signal, () =>
      serviceClient(CheckpointService).deleteCheckpoint(
        { checkpointId: input.checkpointId },
        call("agentInstances.checkpoints.delete", options),
      ),
    );
  },

  /*
   * A checkpoint, then a fork of it. The same request id serves both calls, so a
   * retry cannot leave a second checkpoint or a second fork behind.
   */
  "agentInstances.fork": async (input, options) => {
    const source = await agentInstances["agentInstances.get"]({ id: input.id }, options);
    const agent = required(source.agent, "SessionService/GetSession", "agent reference");
    const history = await getConversationClient().history({ id: input.id, agent }, options);
    const expectedHeadTaskId = history.messages.at(-1)?.taskId;
    if (!expectedHeadTaskId) throw new ApiError("There is no completed turn to fork.", { kind: "http", url: "CheckpointService/CreateCheckpoint", status: 400 });
    const checkpoint = await agentInstances["agentInstances.checkpoints.create"](
      { id: input.id, requestId: input.requestId, expectedHeadTaskId },
      options,
    );
    return agentInstances["agentInstances.checkpoints.fork"](
      { checkpointId: checkpoint.id, requestId: input.requestId, name: input.name },
      options,
    );
  },

  /*
   * Deleting takes the conversation with it — the instance is the conversation —
   * so the response's final record is discarded rather than returned: there is
   * nothing left to show, and handing back a row invites rendering one.
   */
  "agentInstances.delete": async (input, options) => {
    await rpc("SessionService/DeleteSession", options.signal, () =>
      serviceClient(SessionService).deleteSession(
        { sessionId: input.id, force: input.force ?? false },
        call("agentInstances.delete", options),
      ),
    );
  },

  "agentInstances.shares.list": async (input, options) => {
    const name = "SessionService/ListSessionShares";
    const response = await rpc(name, options.signal, () =>
      serviceClient(SessionService).listSessionShares(
        { sessionId: input.id },
        call("agentInstances.shares.list", options),
      ),
    );
    return list(response.shares).map(toAgentInstanceShare);
  },

  "agentInstances.shares.create": async (input, options) => {
    const name = "SessionService/CreateSessionShare";
    const response = await rpc(name, options.signal, () =>
      serviceClient(SessionService).createSessionShare(
        { sessionId: input.id, allowFork: input.allowFork ?? false },
        call("agentInstances.shares.create", options),
      ),
    );
    return toAgentInstanceShare(required(response.share, name, "created share"));
  },

  "agentInstances.shares.update": async (input, options) => {
    const name = "SessionService/UpdateSessionShare";
    const response = await rpc(name, options.signal, () =>
      serviceClient(SessionService).updateSessionShare(
        { shareId: input.shareId, refresh: input.refresh ?? false, allowFork: input.allowFork },
        call("agentInstances.shares.update", options),
      ),
    );
    return toAgentInstanceShare(required(response.share, name, "updated share"));
  },

  /*
   * The conversation a link opens. A link carries no conversation id, and with
   * its token the controller answers a list with that one conversation.
   *
   * The header is set here rather than by the share transform, which sends a
   * token only for the conversation it is registered for: this is the call that
   * finds out which one that is.
   */
  "agentInstances.shares.resolve": async (input, options) => {
    const name = "SessionService/ListSessions";
    const response = await rpc(name, options.signal, () =>
      serviceClient(SessionService).listSessions(
        {},
        {
          ...call("agentInstances.shares.resolve", options),
          headers: { [SHARE_HEADER]: input.token },
        },
      ),
    );
    return toAgentInstance(required(list(response.sessions)[0], name, "shared agent instance"));
  },

  /*
   * A fork of somebody else's conversation, through their link. The link names
   * the point to fork from, so no snapshot is sent.
   */
  "agentInstances.shares.fork": async (input, options) => {
    const name = "CheckpointService/ForkSession";
    const forked = await rpc(name, options.signal, () =>
      serviceClient(CheckpointService).forkSession(
        { checkpointId: "", requestId: input.requestId },
        {
          ...call("agentInstances.shares.fork", options),
          headers: { [SHARE_HEADER]: input.token },
        },
      ),
    );
    return toAgentInstance(required(forked.session, name, "forked agent instance"));
  },

  "agentInstances.shares.revoke": async (input, options) => {
    await rpc("SessionService/RevokeSessionShare", options.signal, () =>
      serviceClient(SessionService).revokeSessionShare(
        { shareId: input.shareId },
        call("agentInstances.shares.revoke", options),
      ),
    );
  },

  "agentInstances.get": async (input, options) => {
    const name = "SessionService/GetSession";
    const response = await rpc(name, options.signal, () =>
      serviceClient(SessionService).getSession(
        { sessionId: input.id },
        call("agentInstances.get", options),
      ),
    );
    const instance = toAgentInstance(required(response.session, name, "agent instance"));
    return response.share ? { ...instance, share: { allowFork: response.share.allowFork } } : instance;
  },

  "agentInstances.revert": async (input, options) => {
    const name = "SessionService/RevertSession";
    const response = await rpc(name, options.signal, () =>
      serviceClient(SessionService).revertSession(
        { sessionId: input.id },
        call("agentInstances.revert", options),
      ),
    );
    return toAgentInstance(required(response.session, name, "agent instance"));
  },
};

// endregion

// region Harnesses and agent templates
//
// The two halves an AgentInstance is created from. Both were kubectl-only until
// these services existed, which is why no picker or form could offer them.

/** One `Harness` message as the record every harness picker reads. */
function toHarness(harness: PbHarness): Harness {
  return {
    ref: refToString(harness.ref),
    namespace: harness.ref?.namespace ?? "",
    name: harness.ref?.name ?? "",
    runtime: harness.runtime,
    workloadImage: harness.workloadImage,
    resource: unwrap(
      harness.resource,
      "HarnessService/ListHarnesses",
      `harness ${harness.ref?.name ?? ""}`,
    ),
  };
}

/** One `AgentTemplate` message as the record every template picker reads. */
function toAgentTemplate(template: PbAgentTemplate): AgentTemplate {
  return {
    ref: refToString(template.ref),
    namespace: template.ref?.namespace ?? "",
    name: template.ref?.name ?? "",
    modelConfigRef: refToString(template.modelConfigRef),
    description: template.description,

    resource: templateResource(template, "AgentTemplateService/ListAgentTemplates"),
  };
}

/** The whole custom resource an AgentTemplate form reads and writes. */
function templateResource(template: PbAgentTemplate, rpc: string): AgentTemplateResource {
  return unwrap<AgentTemplateResource>(
    template.resource,
    rpc,
    `agent template ${template.ref?.name ?? ""}`,
  );
}

function toAgent(agent: PbAgent): Agent {
 return {ref: refToString(agent.ref), namespace: agent.ref?.namespace ?? "", name: agent.ref?.name ?? "", resource: unwrap<AgentResource>(agent.resource, "AgentService", "Agent")};
}
const agents: Pick<ApiOperations, "agents.list" | "agents.get" | "agents.create" | "agents.update" | "agents.delete"> = {
  "agents.list": async (input, options) => {
    const response = await rpc(
      "AgentService/ListAgents",
      options.signal,
      () =>
        serviceClient(AgentService).listAgents(
          { namespace: input.namespace ?? "" },
          call("agents.list", options),
        ),
    );
    return list(response.agents).map(toAgent);
  },

  "agents.get": async (input, options) => {
    const name = "AgentService/GetAgent";
    const response = await rpc(name, options.signal, () =>
      serviceClient(AgentService).getAgent(
        { ref: { namespace: input.namespace, name: input.name } },
        call("agents.get", options),
      ),
    );
    return toAgent(
      required(response.agent, name, `agent template ${input.name}`),
    );
  },


  "agents.create": async (input, options) => {
    const name = "AgentService/CreateAgent";
    const response = await rpc(name, options.signal, () =>
      serviceClient(AgentService).createAgent(
        {
          ref: { namespace: input.namespace, name: input.name },
          resource: wrap("Agent", input.resource),
        },
        call("agents.create", options),
      ),
    );
    return toAgent(required(response.agent, name, "created agent template"));
  },

  "agents.update": async (input, options) => {
    const name = "AgentService/UpdateAgent";
    const response = await rpc(name, options.signal, () =>
      serviceClient(AgentService).updateAgent(
        {
          ref: { namespace: input.namespace, name: input.name },
          resource: wrap("Agent", input.resource),
        },
        call("agents.update", options),
      ),
    );
    return toAgent(
      required(response.agent, name, `agent template ${input.name}`),
    );
  },

  "agents.delete": async (input, options) => {
    await rpc("AgentService/DeleteAgent", options.signal, () =>
      serviceClient(AgentService).deleteAgent(
        { ref: { namespace: input.namespace, name: input.name } },
        call("agents.delete", options),
      ),
    );
  },
};

const agentBuildingBlocks: Pick<
  ApiOperations,
  | "harnesses.list"
  | "agentTemplates.list"
  | "agentTemplates.get"
  | "harnesses.create"
  | "harnesses.update"
  | "harnesses.delete"
  | "agentTemplates.create"
  | "agentTemplates.update"
  | "agentTemplates.delete"
> = {
  "harnesses.list": async (input, options) => {
    const response = await rpc("HarnessService/ListHarnesses", options.signal, () =>
      serviceClient(HarnessService).listHarnesses(
        { namespace: input.namespace ?? "" },
        call("harnesses.list", options),
      ),
    );
    return list(response.harnesses).map(toHarness);
  },

  "harnesses.create": async (input, options) => {
    const name = "HarnessService/CreateHarness";
    const response = await rpc(name, options.signal, () =>
      serviceClient(HarnessService).createHarness(
        {
          ref: { namespace: input.namespace, name: input.name },
          resource: wrap("Harness", input.resource),
        },
        call("harnesses.create", options),
      ),
    );
    return toHarness(required(response.harness, name, "created harness"));
  },

  "harnesses.update": async (input, options) => {
    const name = "HarnessService/UpdateHarness";
    const response = await rpc(name, options.signal, () =>
      serviceClient(HarnessService).updateHarness(
        {
          ref: { namespace: input.namespace, name: input.name },
          resource: wrap("Harness", input.resource),
        },
        call("harnesses.update", options),
      ),
    );
    return toHarness(required(response.harness, name, "updated harness"));
  },

  "harnesses.delete": async (input, options) => {
    await rpc("HarnessService/DeleteHarness", options.signal, () =>
      serviceClient(HarnessService).deleteHarness(
        { ref: { namespace: input.namespace, name: input.name } },
        call("harnesses.delete", options),
      ),
    );
  },

  "agentTemplates.list": async (input, options) => {
    const response = await rpc(
      "AgentTemplateService/ListAgentTemplates",
      options.signal,
      () =>
        serviceClient(AgentTemplateService).listAgentTemplates(
          { namespace: input.namespace ?? "" },
          call("agentTemplates.list", options),
        ),
    );
    return list(response.agentTemplates).map(toAgentTemplate);
  },

  "agentTemplates.get": async (input, options) => {
    const name = "AgentTemplateService/GetAgentTemplate";
    const response = await rpc(name, options.signal, () =>
      serviceClient(AgentTemplateService).getAgentTemplate(
        { ref: { namespace: input.namespace, name: input.name } },
        call("agentTemplates.get", options),
      ),
    );
    return toAgentTemplate(
      required(response.agentTemplate, name, `agent template ${input.name}`),
    );
  },


  "agentTemplates.create": async (input, options) => {
    const name = "AgentTemplateService/CreateAgentTemplate";
    const response = await rpc(name, options.signal, () =>
      serviceClient(AgentTemplateService).createAgentTemplate(
        {
          ref: { namespace: input.namespace, name: input.name },
          resource: wrap("AgentTemplate", input.resource),
        },
        call("agentTemplates.create", options),
      ),
    );
    return toAgentTemplate(required(response.agentTemplate, name, "created agent template"));
  },

  "agentTemplates.update": async (input, options) => {
    const name = "AgentTemplateService/UpdateAgentTemplate";
    const response = await rpc(name, options.signal, () =>
      serviceClient(AgentTemplateService).updateAgentTemplate(
        {
          ref: { namespace: input.namespace, name: input.name },
          resource: wrap("AgentTemplate", input.resource),
        },
        call("agentTemplates.update", options),
      ),
    );
    return toAgentTemplate(
      required(response.agentTemplate, name, `agent template ${input.name}`),
    );
  },

  "agentTemplates.delete": async (input, options) => {
    await rpc("AgentTemplateService/DeleteAgentTemplate", options.signal, () =>
      serviceClient(AgentTemplateService).deleteAgentTemplate(
        { ref: { namespace: input.namespace, name: input.name } },
        call("agentTemplates.delete", options),
      ),
    );
  },
};

// endregion

// region Egress policies and sandbox templates

/** Go marshals nil slices as null, so lists are normalised here once. */
function toEgressPolicy(policy: PbEgressPolicy, rpcName: string): EgressPolicy {
  const resource = unwrap<EgressPolicyResource>(policy.resource, rpcName, `egress policy ${policy.ref?.name ?? ""}`);
  const withAudiences = (rule: EgressRule): EgressRule => {
    if (rule.actorJwt) return { ...rule, actorJwt: { ...rule.actorJwt, audiences: list(rule.actorJwt.audiences ?? undefined) } };
    const subject = rule.tokenExchange?.subjectActorJwt;
    if (!rule.tokenExchange || !subject) return rule;
    return {
      ...rule,
      tokenExchange: { ...rule.tokenExchange, subjectActorJwt: { ...subject, audiences: list(subject.audiences ?? undefined) } },
    };
  };
  const destinations = list(resource.spec?.destinations ?? undefined).map(({ authentication, rules, ...destination }) => ({
    ...destination,
    ...(authentication ? { authentication: withAudiences(authentication) } : {}),
    // A null list is the same as none; an empty one is kept so it reads as the invalid spec it is.
    ...(rules ? { rules: rules.map(withAudiences) } : {}),
  }));
  return {
    ref: refToString(policy.ref),
    namespace: policy.ref?.namespace ?? "",
    name: policy.ref?.name ?? "",
    resource: { ...resource, spec: { ...resource.spec, destinations } },
  };
}

function toSandboxTemplate(template: PbSandboxTemplate): SandboxTemplate {
  return {
    ref: refToString(template.ref),
    namespace: template.ref?.namespace ?? "",
    name: template.ref?.name ?? "",
    resource: unwrap<SandboxTemplateResource>(
      template.resource,
      "SandboxTemplateService/ListSandboxTemplates",
      `sandbox template ${template.ref?.name ?? ""}`,
    ),
  };
}

const egressPolicies: Pick<
  ApiOperations,
  | "egressPolicies.list"
  | "egressPolicies.get"
  | "egressPolicies.create"
  | "egressPolicies.update"
  | "egressPolicies.delete"
  | "sandboxTemplates.list"
> = {
  "egressPolicies.list": async (input, options) => {
    const name = "EgressPolicyService/ListEgressPolicies";
    const response = await rpc(name, options.signal, () =>
      serviceClient(EgressPolicyService).listEgressPolicies(
        { namespace: input.namespace ?? "" },
        call("egressPolicies.list", options),
      ),
    );
    return list(response.egressPolicies).map((policy) => toEgressPolicy(policy, name));
  },

  "egressPolicies.get": async (input, options) => {
    const name = "EgressPolicyService/GetEgressPolicy";
    const response = await rpc(name, options.signal, () =>
      serviceClient(EgressPolicyService).getEgressPolicy(
        { ref: { namespace: input.namespace, name: input.name } },
        call("egressPolicies.get", options),
      ),
    );
    return toEgressPolicy(required(response.egressPolicy, name, `egress policy ${input.name}`), name);
  },

  "egressPolicies.create": async (input, options) => {
    const name = "EgressPolicyService/CreateEgressPolicy";
    const response = await rpc(name, options.signal, () =>
      serviceClient(EgressPolicyService).createEgressPolicy(
        { ref: { namespace: input.namespace, name: input.name }, resource: wrap("EgressPolicy", input.resource) },
        call("egressPolicies.create", options),
      ),
    );
    return toEgressPolicy(required(response.egressPolicy, name, "created egress policy"), name);
  },

  "egressPolicies.update": async (input, options) => {
    const name = "EgressPolicyService/UpdateEgressPolicy";
    const response = await rpc(name, options.signal, () =>
      serviceClient(EgressPolicyService).updateEgressPolicy(
        { ref: { namespace: input.namespace, name: input.name }, resource: wrap("EgressPolicy", input.resource) },
        call("egressPolicies.update", options),
      ),
    );
    return toEgressPolicy(required(response.egressPolicy, name, `egress policy ${input.name}`), name);
  },

  "egressPolicies.delete": async (input, options) => {
    await rpc("EgressPolicyService/DeleteEgressPolicy", options.signal, () =>
      serviceClient(EgressPolicyService).deleteEgressPolicy(
        { ref: { namespace: input.namespace, name: input.name } },
        call("egressPolicies.delete", options),
      ),
    );
  },

  "sandboxTemplates.list": async (input, options) => {
    const response = await rpc("SandboxTemplateService/ListSandboxTemplates", options.signal, () =>
      serviceClient(SandboxTemplateService).listSandboxTemplates(
        { namespace: input.namespace ?? "" },
        call("sandboxTemplates.list", options),
      ),
    );
    return list(response.sandboxTemplates).map(toSandboxTemplate);
  },
};

// endregion

// region Cluster

/** Convert upstream inventory rows for the UI. */
function toWorkerPoolEntry(pool: PbSubstrateWorkerPool): SubstrateWorkerPoolEntry {
  const ref = required(pool.ref, "Substrate", "worker pool reference");
  const resource = unwrap<{ spec: { replicas: number; workerImage: string } }>(
    pool.resource, "Substrate", "worker pool resource",
  );
  const spec = required(resource.spec, "Substrate", "worker pool spec");
  return {
    namespace: ref.namespace,
    name: ref.name,
    replicas: spec.replicas,
    ateomImage: spec.workerImage,
  };
}

function toActorTemplateEntry(
  actorTemplate: PbActorTemplate,
): SubstrateActorTemplateEntry {
  const metadata = required(
    actorTemplate.metadata,
    "Substrate",
    "actor template metadata",
  );
  const golden = actorTemplate.status?.goldenSnapshotStatus;
  return {
    atespace: metadata.atespace,
    name: metadata.name,
    phase: golden?.errorMessage
      ? "Failed"
      : golden?.goldenTag ? "Ready" : "Pending",
    goldenTag: golden?.goldenTag ? `${golden.goldenTag.atespace}/${golden.goldenTag.name}` : undefined,
    workerSelector: orUndefined(
      Object.entries(actorTemplate.workerSelector?.matchLabels ?? {})
        .sort(([left], [right]) => (left < right ? -1 : left > right ? 1 : 0))
        .map(([key, value]) => `${key}=${value}`)
        .join(","),
    ),
  };
}

// Display names for upstream actor states.
const ACTOR_STATUS_LABELS: Record<ActorState, string> = {
  [ActorState.UNSPECIFIED]: "Unknown",
  [ActorState.RESUMING]: "Resuming",
  [ActorState.RUNNING]: "Running",
  [ActorState.SUSPENDING]: "Suspending",
  [ActorState.SUSPENDED]: "Suspended",
  [ActorState.CRASHED]: "ACTOR_STATE_CRASHED",
  [ActorState.DELETING]: "ACTOR_STATE_DELETING",
  [ActorState.REVERTING]: "Reverting",
};

function toActorEntry(actor: PbActor): SubstrateActorEntry {
  const metadata = required(actor.metadata, "Substrate", "actor metadata");
  const state = actor.status?.state ?? ActorState.UNSPECIFIED;
  const assignment = actor.status?.workerAssignment;
  const snapshots = [...(actor.status?.snapshots ?? [])].sort((a, b) => b.generation - a.generation);
  const latest = snapshots[0];
  const paused = state === ActorState.SUSPENDED && latest?.locality && !latest.durableSnapshot;
  const durable = snapshots.find((snapshot) => snapshot.durableSnapshot?.state === SnapshotStorageState.COMPLETED);
  const pending = snapshots.find((snapshot) => snapshot.durableSnapshot?.state === SnapshotStorageState.PENDING
    || (state === ActorState.SUSPENDING && !snapshot.locality && !snapshot.durableSnapshot));
  return {
    actorId: metadata.name,
    atespace: metadata.atespace,
    status: paused ? "Paused" : ACTOR_STATUS_LABELS[state] ?? String(state),
    actorTemplateAtespace: orUndefined(actor.actorTemplate?.atespace),
    actorTemplateName: orUndefined(actor.actorTemplate?.name),
    ateomPodNamespace: orUndefined(assignment?.workerNamespace),
    ateomPodName: orUndefined(assignment?.workerPod),
    ateomPodIp: orUndefined(assignment?.workerPodIps[0]),
    latestSnapshot: orUndefined(durable?.durableSnapshot?.object?.snapshotUri),
    workerPoolName: orUndefined(assignment?.workerPool),
    inProgressSnapshot: orUndefined(pending?.uuid),
    version: toNumber(metadata.version),
  };
}

function toWorkerEntry(worker: PbWorker): SubstrateWorkerEntry {
  return {
    workerNamespace: worker.workerNamespace,
    workerPool: worker.workerPool,
    workerPod: worker.workerPod,
    ip: orUndefined(worker.status?.ips[0]),
    version: toNumber(worker.metadata?.version),
  };
}

function substratePageRequest(input: SubstratePageInput) {
  return { page: { limit: input.limit ?? 0, pageToken: input.pageToken ?? "" } };
}

function substratePageResult(response: {
  ateApiError: string;
  page?: { nextPageToken: string };
  computedAt?: Timestamp;
}) {
  return {
    ateApiError: orUndefined(response.ateApiError),
    // Absent rather than empty: a caller testing presence must not be handed `""`,
    // which would send it back to page one for ever.
    nextPageToken: orUndefined(response.page?.nextPageToken ?? ""),
    computedAt: orUndefined(isoFrom(response.computedAt)),
  };
}

const cluster: Pick<
  ApiOperations,
  | "namespaces.list"
  | "substrate.summary"
  | "substrate.workerPools"
  | "substrate.actors"
  | "substrate.workers"
> = {
  "substrate.workerPools": async (input, options) => {
    const response = await rpc("SystemService/ListWorkerPools", options.signal, () =>
      serviceClient(SystemService).listWorkerPools(
        { namespace: input.namespace ?? "" },
        call("substrate.workerPools", options),
      ),
    );
    return list(response.workerPools).map(toWorkerPoolEntry);
  },

  "namespaces.list": async (_input, options) => {
    const response = await rpc("SystemService/ListNamespaces", options.signal, () =>
      serviceClient(SystemService).listNamespaces({}, call("namespaces.list", options)),
    );
    return list(response.namespaces).map((namespace) => ({
      name: namespace.name,
      status: namespace.status,
    }));
  },

  "substrate.summary": async (input, options) => {
    const response = await rpc("SystemService/GetSubstrateSummary", options.signal, () =>
      serviceClient(SystemService).getSubstrateSummary(
        input,
        call("substrate.summary", options),
      ),
    );
    return {
      ateApiError: orUndefined(response.ateApiError),
      workerPools: list(response.workerPools).map(toWorkerPoolEntry),
      actorTemplates: list(response.actorTemplates).map(toActorTemplateEntry),
      actorCount: toNumber(response.actorCount) ?? 0,
      workerCount: toNumber(response.workerCount) ?? 0,
      runningActorCount: toNumber(response.runningActorCount) ?? 0,
      busyWorkerCount: toNumber(response.busyWorkerCount) ?? 0,
      actorStatusCounts: list(response.actorStatusCounts).map((entry) => ({
        status: ACTOR_STATUS_LABELS[entry.state] ?? String(entry.state),
        count: toNumber(entry.count) ?? 0,
      })),
      computedAt: orUndefined(isoFrom(response.computedAt)),
    };
  },

  "substrate.actors": async (input, options) => {
    const response = await rpc("SystemService/ListSubstrateActors", options.signal, () =>
      serviceClient(SystemService).listSubstrateActors(
        { ...substratePageRequest(input), atespace: input.atespace },
        call("substrate.actors", options),
      ),
    );
    return {
      ...substratePageResult(response),
      actors: list(response.actors).map(toActorEntry),
    };
  },

  "substrate.workers": async (input, options) => {
    const response = await rpc(
      "SystemService/ListSubstrateWorkers",
      options.signal,
      () =>
        serviceClient(SystemService).listSubstrateWorkers(
          { ...substratePageRequest(input), namespace: input.namespace },
          call("substrate.workers", options),
        ),
    );
    return {
      ...substratePageResult(response),
      workers: list(response.workers).map(toWorkerEntry),
    };
  },
};

// endregion

// region Catalog

function toCatalogEntry(resource: MessageShape<typeof CatalogResourceSchema>): CatalogEntry {
  return {
    kind: resource.kind as CatalogKind,
    name: resource.name,
    spec: resource.spec ? toJson(ValueSchema, resource.spec) : undefined,
    source: orUndefined(resource.source),
    revision: orUndefined(resource.revision),
  };
}

const catalog: Pick<ApiOperations, "catalog.list" | "catalog.apply" | "catalog.delete"> = {
  "catalog.list": async (input, options) => {
    const name = "CatalogService/ListCatalogResources";
    try {
      const response = await rpc(name, options.signal, () =>
        serviceClient(CatalogService).listCatalogResources({ kind: input.kind }, call("catalog.list", options)),
      );
      return {
        configured: true,
        entries: list(response.resources).map(toCatalogEntry),
      };
    } catch (error) {
      // The controller has no catalog URL. That is an install without a catalog, not a failure.
      if (isApiError(error) && error.code === "FailedPrecondition") return { configured: false, entries: [] };
      throw error;
    }
  },

  "catalog.apply": async ({ kind, name, spec, expectedRevision }, options) => {
    const rpcName = "CatalogService/ApplyCatalogResource";
    const response = await rpc(rpcName, options.signal, () =>
      serviceClient(CatalogService).applyCatalogResource(
        { resource: { kind, name, spec: fromJson(ValueSchema, spec as JsonValue) }, expectedRevision },
        call("catalog.apply", options),
      ),
    );
    return toCatalogEntry(required(response.resource, rpcName, `catalog entry ${name}`));
  },

  "catalog.delete": async (input, options) => {
    await rpc("CatalogService/DeleteCatalogResource", options.signal, () =>
      serviceClient(CatalogService).deleteCatalogResource(input, call("catalog.delete", options)),
    );
  },
};

// endregion

/** A missing single resource is an error: the caller asked for a specific thing. */
function required<T>(value: T | undefined, rpcName: string, what: string): T {
  if (value === undefined) {
    throw new ApiError(`The API returned no ${what}.`, { kind: "parse", url: rpcName });
  }
  return value;
}

/**
 * The default implementation of every operation.
 *
 * `operationIds` is derived from this object's keys, so an operation cannot be
 * declared in `OperationMap` without appearing here — the compiler insists.
 */
export const defaultOperations: ApiOperations = {
 ...agents,
  ...agentBuildingBlocks,
  ...egressPolicies,
  ...catalog,
  ...models,
  ...toolServers,
  ...prompts,
  ...agentInstances,
  ...cluster,
  "scheduledRuns.list": async (input, options) => rpc("ListScheduledRuns", options.signal, async () => {
    const response = await serviceClient(ScheduledRunService).listScheduledRuns(input, call("scheduledRuns.list", options));
    return { ...response, scheduledRuns: list(response.scheduledRuns) };
  }),
  "scheduledRuns.get": async (input, options) => rpc("GetScheduledRun", options.signal, async () => {
    const response = await serviceClient(ScheduledRunService).getScheduledRun(input, call("scheduledRuns.get", options));
    return { ...response, scheduledRun: required(response.scheduledRun, "GetScheduledRun", "scheduledRun") };
  }),
  "scheduledRuns.create": async (input, options) => rpc("CreateScheduledRun", options.signal, async () => {
    const response = await serviceClient(ScheduledRunService).createScheduledRun(input, call("scheduledRuns.create", options));
    return { ...response, scheduledRun: required(response.scheduledRun, "CreateScheduledRun", "scheduledRun") };
  }),
  "scheduledRuns.update": async (input, options) => rpc("UpdateScheduledRun", options.signal, async () => {
    const response = await serviceClient(ScheduledRunService).updateScheduledRun(input, call("scheduledRuns.update", options));
    return { ...response, scheduledRun: required(response.scheduledRun, "UpdateScheduledRun", "scheduledRun") };
  }),
  "scheduledRuns.delete": async (input, options) => rpc("DeleteScheduledRun", options.signal, async () => {
    const response = await serviceClient(ScheduledRunService).deleteScheduledRun(input, call("scheduledRuns.delete", options));
    return { ...response, scheduledRun: required(response.scheduledRun, "DeleteScheduledRun", "scheduledRun") };
  }),
  "scheduledRuns.trigger": async (input, options) => rpc("TriggerScheduledRun", options.signal, async () => {
    const response = await serviceClient(ScheduledRunService).triggerScheduledRun(input, call("scheduledRuns.trigger", options));
    return { ...response, execution: required(response.execution, "TriggerScheduledRun", "execution") };
  }),
  "scheduledRuns.executions": async (input, options) => rpc("ListScheduledRunExecutions", options.signal, async () => {
    const response = await serviceClient(ScheduledRunService).listScheduledRunExecutions(input, call("scheduledRuns.executions", options));
    return { ...response, executions: list(response.executions) };
  }),
};
