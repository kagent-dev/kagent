import type { Agent, AgentResource } from "./domain/agents";
/**
 * The typed API surface the rest of the app calls.
 *
 * Methods take domain arguments and return domain models — the proto messages,
 * the `StructuredObject` envelope, the RPC names and the mock/live decision all
 * stop here. Hooks depend on the `KagentApiClient` interface rather than the
 * concrete object, so a test can substitute a hand-written implementation without
 * a transport at all.
 *
 * Every method is one call to `invoke`, which is where an operation override gets
 * its chance. That indirection is the point: this file describes *what* the app
 * can ask for, and `grpc/operations.ts` decides *how*.
 */

import { type ResourceRefInput, invoke } from "./operations";
import { randomId } from "./randomId";
import { sortedByFields, sortedByRef } from "./order";
import type {
  CreateModelConfigRequest,
  ModelConfig,
  Provider,
  ProviderModelsResponse,
} from "./domain/models";
import type {
  ToolServerCreateRequest,
  ToolServerResponse,
  ToolsResponse,
} from "./domain/mcpServers";
import type {
  CreatePromptTemplateRequest,
  PromptTemplateDetail,
  PromptTemplateSummary,
  UpdatePromptTemplateRequest,
} from "./domain/prompts";
import type { NamespaceResponse } from "./domain/namespaces";
import type {
  SubstrateActorPage,
  SubstrateSummary,
  SubstrateWorkerPage,
  SubstrateWorkerPoolEntry,
} from "./domain/substrate";
import type { Harness, HarnessResource } from "./domain/harnesses";
import type {
  AgentTemplate,
  AgentTemplateResource,
} from "./domain/agentTemplates";
import type { EgressPolicy, EgressPolicyResource } from "./domain/egressPolicies";
import type { Catalog, CatalogEntry, CatalogKind, CatalogWrite } from "./domain/catalog";
import type { SandboxTemplate } from "./domain/sandboxTemplates";
import type {
  SubstrateActorPageInput,
  SubstrateWorkerPageInput,
  SubstrateScopeInput,
} from "./operations";
import type {
  AgentInstance,
  AgentInstanceShare,
} from "./domain/agentInstances";
import type { Checkpoint } from "./domain/checkpoints";

/** Options every read method accepts, so callers can cancel in-flight work. */
export interface ReadOptions {
  signal?: AbortSignal;
}

export interface ModelsApi {
  list(options?: ReadOptions): Promise<ModelConfig[]>;
  get(namespace: string, name: string, options?: ReadOptions): Promise<ModelConfig>;
  /** Models on offer, grouped by provider name. */
  providerModels(options?: ReadOptions): Promise<ProviderModelsResponse>;
  /** Every provider the controller knows: the stock ones and the configured ones. */
  providers(options?: ReadOptions): Promise<Provider[]>;
  create(payload: CreateModelConfigRequest): Promise<ModelConfig>;
  /** Replaces a model configuration. */
  update(
    namespace: string,
    name: string,
    payload: CreateModelConfigRequest,
  ): Promise<ModelConfig>;
  remove(namespace: string, name: string): Promise<void>;
}

export interface McpServersApi {
  list(options?: ReadOptions): Promise<ToolServerResponse[]>;
  /** Every discovered tool, flattened across servers. */
  tools(options?: ReadOptions): Promise<ToolsResponse[]>;
  create(payload: ToolServerCreateRequest): Promise<ToolServerResponse>;
  remove(namespace: string, name: string): Promise<void>;
}

export interface PromptsApi {
  list(namespace?: string, options?: ReadOptions): Promise<PromptTemplateSummary[]>;
  get(
    namespace: string,
    name: string,
    options?: ReadOptions,
  ): Promise<PromptTemplateDetail>;
  create(payload: CreatePromptTemplateRequest): Promise<PromptTemplateDetail>;
  update(
    namespace: string,
    name: string,
    payload: UpdatePromptTemplateRequest,
  ): Promise<PromptTemplateDetail>;
  remove(namespace: string, name: string): Promise<void>;
}

export interface NamespacesApi {
  list(options?: ReadOptions): Promise<NamespaceResponse[]>;
}

export interface SubstrateApi {
  /** Counts and the two small lists. The only honest source of a total. */
  summary(scope?: SubstrateScopeInput, options?: ReadOptions): Promise<SubstrateSummary>;
  /**
   * The worker pools a harness may name, in one namespace or every watched one.
   * Reads Kubernetes only, so it works for a caller who may not see the inventory.
   */
  workerPools(namespace?: string, options?: ReadOptions): Promise<SubstrateWorkerPoolEntry[]>;
  /** One page of actors, ordered and narrowed server-side across the whole inventory. */
  actors(
    input: SubstrateActorPageInput,
    options?: ReadOptions,
  ): Promise<SubstrateActorPage>;
  /** One page of workers. The mirror of `actors`. */
  workers(
    input: SubstrateWorkerPageInput,
    options?: ReadOptions,
  ): Promise<SubstrateWorkerPage>;
}

/** The two halves an AgentInstance is created from. */
export interface AgentBuildingBlocksApi {
 agents(namespace?: string, options?: ReadOptions): Promise<Agent[]>;
 agent(namespace: string, name: string, options?: ReadOptions): Promise<Agent>;
 createAgent(input: {namespace: string; name: string; resource: AgentResource}): Promise<Agent>;
 updateAgent(input: {namespace: string; name: string; resource: AgentResource}): Promise<Agent>;
 removeAgent(namespace: string, name: string): Promise<void>;

  /**
   * Every `Harness` — the runtime half — in one namespace, or in all of them.
   *
   * Served by `HarnessService`; a Harness is the reusable runtime half of an agent.
   */
  harnesses(namespace?: string, options?: ReadOptions): Promise<Harness[]>;
  /** Creates a harness. `HarnessService` serves list, create, update and delete. */
  createHarness(input: {
    namespace: string;
    name: string;
    resource: HarnessResource;
  }): Promise<Harness>;
  /** Replaces a harness's spec and labels; its name and namespace are fixed. */
  updateHarness(input: {
    namespace: string;
    name: string;
    resource: HarnessResource;
  }): Promise<Harness>;

  removeHarness(namespace: string, name: string): Promise<void>;
  /** Every `AgentTemplate` — the behaviour half — in one namespace, or in all of them. */
  agentTemplates(namespace?: string, options?: ReadOptions): Promise<AgentTemplate[]>;
  /** One agent template, whole, as an edit form needs it. */
  agentTemplate(
    namespace: string,
    name: string,
    options?: ReadOptions,
  ): Promise<AgentTemplate>;
  /**
   * Creates an agent template from a whole custom resource.
   *
   * `metadata.labels` ride with it and decide whether any harness will run it —
   * see `domain/agentTemplates`.
   */
  createAgentTemplate(input: {
    namespace: string;
    name: string;
    resource: AgentTemplateResource;
  }): Promise<AgentTemplate>;
  /**
   * Replaces an agent template.
   *
   * Whole-resource, so a caller sending a spec built only from what it displays
   * deletes every field it does not model. `specFromDraft` merges for that reason.
   */
  updateAgentTemplate(input: {
    namespace: string;
    name: string;
    resource: AgentTemplateResource;
  }): Promise<AgentTemplate>;
  removeAgentTemplate(namespace: string, name: string): Promise<void>;
}

/** The egress gateway's catalog of models and MCP servers. */
export interface CatalogApi {
  list(kind: CatalogKind, options?: ReadOptions): Promise<Catalog>;
  apply(entry: CatalogWrite): Promise<CatalogEntry>;
  remove(entry: Pick<CatalogEntry, "kind" | "name" | "revision">): Promise<void>;
}

/** EgressPolicy CRUD, plus the SandboxTemplates read to find a policy's users. */
export interface EgressPoliciesApi {
  /** Every namespace the caller may read when `namespace` is omitted. */
  list(namespace?: string, options?: ReadOptions): Promise<EgressPolicy[]>;
  get(namespace: string, name: string, options?: ReadOptions): Promise<EgressPolicy>;
  create(input: { namespace: string; name: string; resource: EgressPolicyResource }): Promise<EgressPolicy>;
  /** Send the loaded `metadata.resourceVersion`; a stale one is rejected as `Aborted`. */
  update(input: { namespace: string; name: string; resource: EgressPolicyResource }): Promise<EgressPolicy>;
  remove(namespace: string, name: string): Promise<void>;
  sandboxTemplates(namespace?: string, options?: ReadOptions): Promise<SandboxTemplate[]>;
}

export interface AgentInstancesApi {
  list(
    options?: ReadOptions & {
      allCreators?: boolean;
      agent?: ResourceRefInput;
    },
  ): Promise<AgentInstance[]>;
  get(id: string, options?: ReadOptions): Promise<AgentInstance>;

  /** Restores a crashed runtime to its last retained snapshot. */
  revert(id: string): Promise<AgentInstance>;

  create(input: {
    agent: ResourceRefInput;
    /**
     * The controller's idempotency key. Required — blank is `InvalidArgument`.
     *
     * A caller retrying a failed create sends the same value, so the retry cannot
     * produce a second instance.
     */
    requestId: string;
    /** The reader's title for the conversation. Omit it to leave it unnamed. */
    name?: string;
  }): Promise<AgentInstance>;

  /**
   * Retitles a conversation, answering with the record as it now stands.
   *
   * The only write here that is not a lifecycle operation, and it authorises as one
   * — so a read-only share link cannot retitle a conversation for everyone holding
   * it. An empty name clears the title. `conversationNameProblem` in
   * `domain/agentInstances` is the controller's validation, copied, so a caller can
   * refuse before the round trip.
   */
  rename(id: string, name: string): Promise<AgentInstance>;

  /**
   * Forks a conversation into a new one that starts from its current state.
   *
   * The source must be idle between turns. Pass `name` to title the fork; the
   * controller otherwise leaves it unnamed.
   */
  fork(id: string, name?: string): Promise<AgentInstance>;

  /**
   * The turn boundaries a fork can start from.
   *
   * `create` saves the conversation where it stands — there is no cutoff to pass, so
   * a boundary further back is one that was saved while it was the latest. `fork`
   * then starts a conversation holding the history up to whichever one is named.
   */
  checkpoints: {
    list(id: string, options?: ReadOptions): Promise<Checkpoint[]>;
    create(id: string, expectedHeadTaskId: string): Promise<Checkpoint>;
    fork(checkpointId: string, name?: string): Promise<AgentInstance>;
    /**
     * Names a boundary, which is what a fork of it is called too.
     *
     * An empty name clears the reader's title and restores the generated one, so the
     * record that comes back is what it is now called rather than what was sent.
     */
    rename(checkpointId: string, name: string): Promise<Checkpoint>;
    /** Releases the snapshot a boundary was holding. Forks already made keep theirs. */
    remove(checkpointId: string): Promise<void>;
  };

  /**
   * Deletes an instance, and with it the conversation held against it.
   *
   * The instance *is* the conversation, so this is not a tidy-up — it removes what
   * was said. Every caller confirms first.
   */
  remove(id: string, options?: { force?: boolean }): Promise<void>;

  shares: {
    list(id: string, options?: ReadOptions): Promise<AgentInstanceShare[]>;
    /** Shares the conversation as it stands. With `allowFork` the reader may continue it. */
    create(id: string, options?: { allowFork?: boolean }): Promise<AgentInstanceShare>;
    /** Changes a share and keeps its link. */
    update(
      shareId: string,
      change: { refresh?: boolean; allowFork?: boolean },
    ): Promise<AgentInstanceShare>;
    /** Stops sharing. */
    revoke(shareId: string): Promise<void>;
    /** The conversation a share link opens. */
    resolve(token: string, options?: ReadOptions): Promise<AgentInstance>;
    /** Continues a shared conversation in a fork the caller owns. */
    fork(token: string, requestId: string): Promise<AgentInstance>;
  };
}

export interface KagentApiClient {
  models: ModelsApi;
  mcpServers: McpServersApi;
  prompts: PromptsApi;
  namespaces: NamespacesApi;
  substrate: SubstrateApi;
  agentInstances: AgentInstancesApi;
  agentBuildingBlocks: AgentBuildingBlocksApi;
  egressPolicies: EgressPoliciesApi;
  catalog: CatalogApi;
}

export function createApiClient(): KagentApiClient {
  return {
    models: {
      list: (options) => invoke("models.list", {}, options).then(sortedByRef),
      get: (namespace, name, options) =>
        invoke("models.get", { namespace, name }, options),
      providerModels: (options) => invoke("models.providerModels", {}, options),
      providers: (options) => invoke("models.providers", {}, options),
      create: (payload) => invoke("models.create", { payload }),
      update: (namespace, name, payload) =>
        invoke("models.update", { namespace, name, payload }),
      remove: (namespace, name) => invoke("models.delete", { namespace, name }),
    },

    mcpServers: {
      list: (options) => invoke("mcpServers.list", {}, options).then(sortedByRef),
      tools: (options) => invoke("tools.list", {}, options),
      create: (payload) => invoke("mcpServers.create", { payload }),
      remove: (namespace, name) => invoke("mcpServers.delete", { namespace, name }),
    },

    prompts: {
      list: (namespace, options) =>
        // Sorted per namespace here, and again after the fan-out that "all
        // namespaces" performs — one call cannot order rows it never saw.
        invoke("prompts.list", { namespace }, options).then(sortedByFields),
      get: (namespace, name, options) =>
        invoke("prompts.get", { namespace, name }, options),
      create: (payload) => invoke("prompts.create", { payload }),
      update: (namespace, name, payload) =>
        invoke("prompts.update", { namespace, name, payload }),
      remove: (namespace, name) => invoke("prompts.delete", { namespace, name }),
    },

    namespaces: {
      list: (options) => invoke("namespaces.list", {}, options),
    },

    substrate: {
      summary: (scope = {}, options) =>
        invoke("substrate.summary", scope, options),
      workerPools: (namespace, options) =>
        invoke("substrate.workerPools", { namespace }, options),
      // Not sorted here, unlike every other list: the server orders these pages across
      // the whole inventory, and re-sorting a page would order it within itself while
      // leaving it in the wrong place in the whole.
      actors: (input, options) => invoke("substrate.actors", input, options),
      workers: (input, options) => invoke("substrate.workers", input, options),
    },

    agentBuildingBlocks: {
      agents: (namespace, options) => invoke("agents.list", {namespace}, options).then(sortedByRef),
      agent: (namespace, name, options) => invoke("agents.get", {namespace, name}, options),
      createAgent: input => invoke("agents.create", input),
      updateAgent: input => invoke("agents.update", input),
      removeAgent: (namespace, name) => invoke("agents.delete", {namespace, name}),
      harnesses: (namespace, options) =>
        invoke("harnesses.list", { namespace }, options).then(sortedByRef),
      createHarness: (input) => invoke("harnesses.create", input),
      updateHarness: (input) => invoke("harnesses.update", input),
      removeHarness: (namespace, name) => invoke("harnesses.delete", { namespace, name }),
      agentTemplates: (namespace, options) =>
        invoke("agentTemplates.list", { namespace }, options).then(sortedByRef),
      agentTemplate: (namespace, name, options) =>
        invoke("agentTemplates.get", { namespace, name }, options),
      createAgentTemplate: (input) => invoke("agentTemplates.create", input),
      updateAgentTemplate: (input) => invoke("agentTemplates.update", input),
      removeAgentTemplate: (namespace, name) =>
        invoke("agentTemplates.delete", { namespace, name }),
    },

    catalog: {
      list: (kind, options) => invoke("catalog.list", { kind }, options),
      apply: (entry) => invoke("catalog.apply", entry),
      remove: ({ kind, name, revision }) => invoke("catalog.delete", { kind, name, expectedRevision: revision }),
    },
    egressPolicies: {
      list: (namespace, options) =>
        invoke("egressPolicies.list", { namespace }, options).then(sortedByRef),
      get: (namespace, name, options) => invoke("egressPolicies.get", { namespace, name }, options),
      create: (input) => invoke("egressPolicies.create", input),
      update: (input) => invoke("egressPolicies.update", input),
      remove: (namespace, name) => invoke("egressPolicies.delete", { namespace, name }),
      sandboxTemplates: (namespace, options) =>
        invoke("sandboxTemplates.list", { namespace }, options).then(sortedByRef),
    },

    agentInstances: {

      list: (options) =>
        invoke(
          "agentInstances.list",
          {
            allCreators: options?.allCreators,
            agent: options?.agent,
          },
          options,
        ).then((rows) => rows.sort((a, b) => a.id.localeCompare(b.id))),
      rename: (id, name) =>
        invoke("agentInstances.rename", { id, name }),
      get: (id, options) =>
        invoke("agentInstances.get", { id }, options),
      revert: (id) => invoke("agentInstances.revert", { id }),
      create: (input) => invoke("agentInstances.create", input),
      remove: (id, options) => invoke("agentInstances.delete", { id, ...options }),
      fork: (id, name) =>
        invoke("agentInstances.fork", { id, requestId: randomId(), name }),
      checkpoints: {
        list: (id, options) =>
          invoke("agentInstances.checkpoints.list", { id }, options),
        create: (id, expectedHeadTaskId) =>
          invoke("agentInstances.checkpoints.create", {
            id,
            requestId: randomId(),
            expectedHeadTaskId,
          }),
        fork: (checkpointId, name) =>
          invoke("agentInstances.checkpoints.fork", {
            checkpointId,
            requestId: randomId(),
            name,
          }),
        rename: (checkpointId, name) =>
          invoke("agentInstances.checkpoints.rename", { checkpointId, name }),
        remove: (checkpointId) =>
          invoke("agentInstances.checkpoints.delete", { checkpointId }),
      },
      shares: {
        list: (id, options) =>
          invoke("agentInstances.shares.list", { id }, options),
        create: (id, options) =>
          invoke("agentInstances.shares.create", { id, allowFork: options?.allowFork }),
        update: (shareId, change) =>
          invoke("agentInstances.shares.update", { shareId, ...change }),
        revoke: (shareId) =>
          invoke("agentInstances.shares.revoke", { shareId }),
        resolve: (token, options) =>
          invoke("agentInstances.shares.resolve", { token }, options),
        fork: (token, requestId) =>
          invoke("agentInstances.shares.fork", { token, requestId }),
      },
    },
  };
}

/** The client the app uses. Swapping backends never touches this object. */
export const apiClient: KagentApiClient = createApiClient();
