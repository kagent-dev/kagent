/**
 * The data the mock backend serves.
 *
 * Shaped like a small but plausible cluster — several namespaces, a declarative
 * agent and a BYO one, a model that is not ready — so that layouts, truncation
 * and status rendering are exercised rather than flattered.
 */

import type { CatalogEntry } from "@/api/domain/catalog";
import type { AgentInstance } from "@/api/domain/agentInstances";
import { KAGENT_API_VERSION } from "@/api/grpc/wire";
import type { ToolServerResponse, ToolsResponse } from "@/api/domain/mcpServers";
import type {
  ModelConfig,
  Provider,
  ProviderModelsResponse,
} from "@/api/domain/models";
import type { PromptTemplateDetail, PromptTemplateSummary } from "@/api/domain/prompts";
import type { NamespaceResponse } from "@/api/domain/namespaces";
import type {
  SubstrateActorEntry,
  SubstrateActorTemplateEntry,
  SubstrateWorkerEntry,
  SubstrateWorkerPoolEntry,
} from "@/api/domain/substrate";
import type { Harness } from "@/api/domain/harnesses";
import type { Agent, AgentSpec, AgentStatus } from "@/api/domain/agents";
import type { AgentTemplate } from "@/api/domain/agentTemplates";
import type { EgressPolicy, EgressPolicySpec } from "@/api/domain/egressPolicies";
import type { SandboxTemplate } from "@/api/domain/sandboxTemplates";
import type { BuiltinSkillsCatalog } from "@/api/runtimeConfig";
import { DEFAULT_MODEL_CONFIG, SPECIALISTS, specialistTemplate } from "@/pages/agents/quickstartExamples";

/** What a default chart install has before anyone adds to it: `?mock=fresh` serves only these. No harnesses, since `harnesses.enabled` defaults to false. */
export const CHART_REFS: ReadonlySet<string> = new Set([
  "kagent/default-model-config",
  "kagent/kagent-tool-server",
]);

export const mockModels: ModelConfig[] = [
  {
    ref: "kagent/default-model-config",
    spec: {
      model: "gpt-4.1",
      provider: "OpenAI",
      apiKeySecret: "kagent-openai",
      apiKeySecretKey: "OPENAI_API_KEY",
      openAI: { temperature: "0.2", maxTokens: 8192 },
    },
  },
  {
    ref: "kagent/anthropic-model-config",
    spec: {
      model: "claude-sonnet-4",
      provider: "Anthropic",
      apiKeySecret: "kagent-anthropic",
      apiKeySecretKey: "ANTHROPIC_API_KEY",
      anthropic: { maxTokens: 16384, temperature: "0.1" },
    },
  },
  {
    ref: "platform/ollama-local",
    spec: {
      model: "llama3.2",
      provider: "Ollama",
      ollama: { host: "ollama.platform.svc.cluster.local:11434" },
    },
  },
  {
    ref: "analytics/bedrock-haiku",
    spec: {
      model: "anthropic.claude-3-5-haiku",
      provider: "AmazonBedrock",
      bedrock: { region: "us-east-1" },
    },
  },
];

export const mockProviderModels: ProviderModelsResponse = {
  OpenAI: [
    { name: "gpt-4.1", function_calling: true },
    { name: "gpt-4.1-mini", function_calling: true },
    { name: "o4-mini", function_calling: true },
  ],
  Anthropic: [
    { name: "claude-sonnet-4", function_calling: true },
    { name: "claude-haiku-4", function_calling: true },
  ],
  // Ollama models, mirroring the controller's static catalog: cloud models
  // reached at api.ollama.com with a key, and local models served by a daemon.
  // Every one reports tool support.
  Ollama: [
    { name: "kimi-k2.6", function_calling: true },
    { name: "glm-5.3-flash", function_calling: true },
    { name: "deepseek-v4.1-flash", function_calling: true },
    { name: "gpt-oss:120b", function_calling: true },
    { name: "qwen3.5", function_calling: true },
    { name: "deepseek-r1", function_calling: true },
  ],
  Foundry: [
    { name: "gpt-4.1", function_calling: true },
    { name: "gpt-4.1-mini", function_calling: true },
    { name: "claude-haiku-4-5", function_calling: true },
    { name: "claude-sonnet-4-6", function_calling: true },
    { name: "claude-opus-4-8", function_calling: true },
  ],
};

/**
 * Supported providers with the parameters each one's config block accepts.
 *
 * Mirrors `GET /providers/models`: `name` and `type` are both the provider enum,
 * `requiredParams` are the fields the controller marks required (Azure's
 * endpoint/version, Bedrock's region, SAP's base URL), and `optionalParams` are
 * the remaining JSON keys of that provider's config struct.
 */
export const mockProviders: Provider[] = [
  {
    name: "OpenAI",
    type: "OpenAI",
    requiredParams: [],
    optionalParams: [
      "baseUrl",
      "organization",
      "temperature",
      "maxTokens",
      "topP",
      "frequencyPenalty",
      "presencePenalty",
      "seed",
      "n",
      "timeout",
      "reasoningEffort",
      "apiFormat",
    ],
  },
  {
    name: "Anthropic",
    type: "Anthropic",
    requiredParams: [],
    optionalParams: ["baseUrl", "maxTokens", "temperature", "topP", "topK"],
  },
  {
    name: "AzureOpenAI",
    type: "AzureOpenAI",
    requiredParams: ["azureEndpoint"],
    optionalParams: ["apiVersion", "azureDeployment", "temperature", "maxTokens", "topP", "apiFormat"],
  },
  {
    name: "Ollama",
    type: "Ollama",
    requiredParams: [],
    optionalParams: ["host", "options"],
  },
  {
    name: "Gemini",
    type: "Gemini",
    requiredParams: [],
    optionalParams: ["baseUrl", "temperature", "maxTokens", "topP", "topK"],
  },
  {
    name: "Bedrock",
    type: "Bedrock",
    requiredParams: ["region"],
    optionalParams: [],
  },
  {
    name: "SAPAICore",
    type: "SAPAICore",
    requiredParams: ["baseUrl"],
    optionalParams: ["resourceGroup", "authUrl"],
  },
  {
    name: "Foundry",
    type: "Foundry",
    requiredParams: ["deployment", "endpoint"],
    optionalParams: ["apiVersion", "apiFormat"],
  },
  /*
   * One provider an operator added, rather than one the controller ships with.
   *
   * `models.providers` merges two RPCs — `ListSupportedModelProviders` and
   * `ListConfiguredProviders` — and a merge with nothing on one side of it is
   * wired and unexercised, which is the shape of thing that is wrong and green.
   *
   * Checked against the controller rather than against this app's types
   * (`Service.ListConfiguredProviders`, `go/core/internal/service/model/discovery.go`):
   * a configured provider is a `ModelProviderConfig` resource, so its `name` is the
   * *resource's* name and its `type` is the provider enum — the two differ, where
   * for every stock provider above they are the same string. It carries an endpoint
   * and no parameter lists, because the controller reports none for one. Only
   * configs whose Ready condition is true are listed at all, so this fixture stands
   * for a provider that came up rather than one merely created.
   */
  {
    name: "example-openai-proxy",
    type: "OpenAI",
    requiredParams: [],
    optionalParams: [],
    source: "configured",
    endpoint: "https://llm.example.test/v1",
  },
];

export const mockMcpServers: ToolServerResponse[] = [
  {
    ref: "kagent/kagent-tool-server",
    groupKind: "RemoteMCPServer.api.kagent.dev",
    discoveredTools: [
      { name: "k8s_get_pods", description: "List pods in a namespace." },
      { name: "k8s_describe_resource", description: "Describe any cluster resource." },
      { name: "k8s_get_events", description: "Read recent events for a resource." },
      // The approval conversation asks about these; one is long enough to need "See more".
      {
        name: "k8s_rollout_restart",
        description:
          "Restart a deployment, daemonset or statefulset by patching its pod template, so every pod is replaced one at a time. Pods are drained under the workload's rollout strategy and disruption budget, and the command returns once the rollout starts, not when it finishes.",
      },
      { name: "k8s_scale", description: "Set the replica count of a deployment or statefulset." },
    ],
  },
  {
    ref: "kagent/ticket-tracker",
    groupKind: "RemoteMCPServer.api.kagent.dev",
    discoveredTools: [
      { name: "ticket_create", description: "Open a ticket." },
      { name: "ticket_search", description: "Search tickets." },
    ],
  },
  {
    ref: "platform/grafana-mcp",
    groupKind: "RemoteMCPServer.api.kagent.dev",
    discoveredTools: [
      { name: "grafana_query", description: "Run a PromQL query." },
      { name: "grafana_list_dashboards", description: "List dashboards." },
    ],
  },
  {
    ref: "analytics/warehouse-mcp",
    groupKind: "RemoteMCPServer.api.kagent.dev",
    discoveredTools: [],
  },
];

/** The egress gateway's catalog, as `CatalogService` lists it: secrets already redacted. */
export const mockCatalog: CatalogEntry[] = [
  {
    kind: "Model",
    name: "gpt-5",
    spec: {
      provider: "openAI",
      params: { model: "gpt-5-2026-08-01", apiKey: "<redacted>" },
      authorization: { rules: ['source.spiffeId.startsWith("spiffe://substrate-actor.local/worker-for-actor/team-a/")'] },
      requestHeaders: { set: { "x-team": "<redacted>" } },
    },
    source: "database",
    revision: "3",
  },
  {
    kind: "Model",
    name: "claude-*",
    spec: { provider: "anthropic", params: { apiKey: "$ANTHROPIC_API_KEY" }, promptCaching: { cacheSystem: true } },
    // The gateway numbers the revisions of what it stores, not those of its file.
    source: "file",
  },
  {
    kind: "Model",
    name: "meta/Llama-4",
    spec: { provider: { reference: "shared-vllm" }, params: {} },
    source: "database",
    revision: "1",
  },
  {
    kind: "VirtualModel",
    name: "smart",
    spec: {
      routing: {
        failover: { targets: [{ model: "claude-sonnet-5-6", priority: 1 }, { model: "gpt-5", priority: 0 }] },
      },
    },
    source: "database",
    revision: "2",
  },
  {
    kind: "MCPServer",
    name: "github",
    spec: {
      servers: [
        {
          name: "issues",
          spec: { mcp: { host: "https://api.githubcopilot.com/mcp/" }, policies: { backendAuth: { key: "<redacted>" } } },
          source: "database",
          revision: "1",
        },
        { name: "search", spec: { stdio: { cmd: "github-search", args: ["--read-only"] } }, source: "file" },
      ],
      settings: { prefixMode: "always" },
      policies: { authorization: { rules: ["true"] } },
    },
    revision: "5dc78d1097748d08",
  },
  {
    kind: "MCPServer",
    name: "docs",
    spec: {
      servers: [{ name: "docs", spec: { mcp: { host: "https://docs.example.com/mcp" } }, source: "database", revision: "1" }],
    },
    revision: "7228aff34c05371f",
  },
];

export const mockTools: ToolsResponse[] = mockMcpServers.flatMap((server) =>
  server.discoveredTools.map((tool, index) => ({
    // The bare tool name, as the controller returns it. This fixture used to qualify it
    // with the server ref, so anything matching a tool to its description agreed with the
    // fixture and matched nothing on a cluster. Checked against a live controller:
    // {"id": "helm_uninstall", "server_name": "kagent/kagent-tool-server", ...}.
    id: tool.name,
    server_name: server.ref,
    description: tool.description,
    group_kind: server.groupKind,
    created_at: `2026-06-0${index + 1}T10:00:00Z`,
    updated_at: `2026-06-0${index + 1}T10:00:00Z`,
    deleted_at: "",
  })),
);

export const mockPrompts: PromptTemplateSummary[] = [
  {
    namespace: "kagent",
    name: "shared-fragments",
    keyCount: 3,
    keys: ["tone", "safety", "escalation"],
  },
  {
    namespace: "platform",
    name: "incident-playbooks",
    keyCount: 2,
    keys: ["triage", "postmortem"],
  },
];

export const mockPromptDetails: Record<string, PromptTemplateDetail> = {
  "kagent/shared-fragments": {
    namespace: "kagent",
    name: "shared-fragments",
    data: {
      tone: "Be concise. Prefer evidence from the cluster over speculation.",
      safety: "Never run a destructive command without explicit confirmation.",
      escalation: "If two attempts fail, summarise findings and hand off to a human.",
    },
  },
  "platform/incident-playbooks": {
    namespace: "platform",
    name: "incident-playbooks",
    data: {
      triage: "Establish blast radius, then the most recent change.",
      postmortem: "Timeline, contributing factors, action items with owners.",
    },
  },
};

/** The namespaces the fixtures' agents and models actually live in, plus a couple more. */
export const mockNamespaces: NamespaceResponse[] = [
  { name: "kagent", status: "Active" },
  { name: "platform", status: "Active" },
  { name: "analytics", status: "Active" },
  { name: "default", status: "Active" },
  // A terminating namespace: a picker should not offer it as a create target.
  { name: "retired-team", status: "Terminating" },
];

/**
 * Substrate inventory.
 *
 * `ateApiError` is set deliberately: a successful response whose runtime halves
 * are partial is the state most likely to be rendered as though everything were
 * fine, so the fixture makes it the default rather than a special case.
 */
export const mockSubstrateInventory: {
  ateApiError?: string;
  workerPools: SubstrateWorkerPoolEntry[];
  actorTemplates: SubstrateActorTemplateEntry[];
  actors: SubstrateActorEntry[];
  workers: SubstrateWorkerEntry[];
} = {
  ateApiError: "ate-api list actors timed out after 5s; actors may be incomplete",
  workerPools: [
    { namespace: "kagent", name: "kagent-default", replicas: 3, ateomImage: "ghcr.io/ate-dev/ateom:1.4.0" },
    { namespace: "platform", name: "gpu-pool", replicas: 1, ateomImage: "ghcr.io/ate-dev/ateom:1.4.0" },
  ],
  actorTemplates: [
    {
      atespace: "kagent",
      name: "coder-template",
      phase: "Ready",
      goldenTag: "ate-golden/snap-2026-07-28",
      workerSelector: "pool=kagent-default",
    },
    {
      atespace: "platform",
      name: "external-template",
      phase: "Pending",
    },
  ],
  actors: [
    {
      actorId: "actor-7f21",
      atespace: "team-a",
      status: "Running",
      actorTemplateAtespace: "kagent",
      actorTemplateName: "coder-template",
      ateomPodNamespace: "kagent",
      ateomPodName: "ateom-kagent-default-0",
      ateomPodIp: "10.42.1.19",
      latestSnapshot: "snap-2026-07-29",
      workerPoolName: "kagent-default",
      version: 4,
    },
    { actorId: "actor-9c03", atespace: "kagent", status: "Suspending", inProgressSnapshot: "snap-2026-07-30", version: 2 },
    // The raw wire constant, because that is what a real controller sends for a state
    // it has no name for — a fixture of tidy words would let `ACTOR_STATE_CRASHED`
    // reach the page unread and no test object.
    { actorId: "actor-0aa1", atespace: "kagent", status: "ACTOR_STATE_CRASHED", version: 1 },
    // Shares the first worker with actor-7f21, so one worker reports two actors.
    {
      actorId: "actor-3b55",
      atespace: "kagent",
      status: "Running",
      ateomPodNamespace: "kagent",
      ateomPodName: "ateom-kagent-default-0",
      version: 1,
    },
    // Parked rather than broken, and the only status here that reads as neither:
    // without it nothing on the page is drawn in the idle tone.
    { actorId: "actor-5d17", atespace: "kagent", status: "Paused", version: 1 },
    // The controller's other unnamed state. `ACTOR_STATE_CRASHED` alone would pass a
    // humaniser that special-cased that one word; two of them do not.
    { actorId: "actor-2e40", atespace: "kagent", status: "ACTOR_STATE_DELETING", version: 1 },
    // A transition, and a word the page recognises by its shape rather than from a
    // list — the same rule that has to carry `Suspending` and `Pausing`.
    { actorId: "actor-8b91", atespace: "kagent", status: "Resuming", version: 1 },
    { actorId: "actor-c3f5", atespace: "kagent", status: "Suspended", version: 3 },
  ],
  /*
   * No actor on any worker, because the controller cannot put one there: ate-api's
   * `Worker` carries capacity and allocation and no actor reference. This fixture used
   * to name an actor and a template on the first worker, which made the columns look
   * populated in mock mode and blank against every real cluster — a fixture agreeing
   * with a type and a test while all three disagreed with the controller.
   */
  workers: [
    {
      workerNamespace: "kagent",
      workerPool: "kagent-default",
      workerPod: "ateom-kagent-default-0",
      ip: "10.42.1.19",
      version: 4,
    },
    { workerNamespace: "kagent", workerPool: "kagent-default", workerPod: "ateom-kagent-default-1" },
  ],
};

/**
 * Who the fixture backend treats every caller as.
 *
 * The controller filters an instance list by the authenticated user unless
 * `all_creators` is asked for, and mock mode has nobody signed in — there is no
 * backend to have signed in to. Rather than pretend the filter does not exist, the
 * fake treats every call as this person, so the toggle is observably a filter and
 * not decoration: asked for the `kagent` namespace it lists four instances without
 * the toggle and seven with it.
 */
export const MOCK_INSTANCE_CREATOR = "alice@example.com";

/**
 * Agent instances, spread across the states the page has to render.
 *
 * Includes ready conversations and states that prevent interaction:
 *
 * - ready conversations, including an idle unnamed sibling;
 * - one mid-operation (`creating` with `create` claimed);
 * - one `failed` carrying a `Failure`, which is the only row that has one;
 * - one whose state the controller never reported, with no harness, no template
 *   and no timestamps — the row that catches a page rendering absent values as
 *   blank cells rather than saying so;
 * - three the caller did not create — two of somebody else's and the barely-written
 *   one, whose creator is nobody at all — so `all_creators` changes the answer from
 *   four rows in `kagent` to seven;
 * - one outside `kagent`, so a page that ignored the namespace it was asked for
 *   would show it in the wrong list.
 *
 * The ids are UUIDs because the controller insists: `validateIdentity` parses one
 * and rejects anything else with `InvalidArgument`, so a friendlier fixture id like
 * "instance-1" would work here and fail against a cluster.
 */
export const mockAgentInstances: AgentInstance[] = [
  {
    id: "6f1c9d20-1b7a-4a1e-9a3f-2c0d8e5b1a44",

    // Named by the reader, which is the point of the column: this is the row that
    // proves a list of conversations can read as a list of things somebody chose.
    name: "Tuesday cluster review",
    creator: MOCK_INSTANCE_CREATOR,
    agent: "kagent/k8s-agent-7f3a91c",
    preparedRevision: "rev-7f3a91c",
    a2aAuthority: "k8s-agent-6f1c9d20.kagent.svc.cluster.local:8080",
    state: "ready",
    operation: "unspecified",
    createdAt: "2026-08-18T09:12:00Z",
    updatedAt: "2026-08-20T14:03:00Z",
  },
  {
    id: "b28e4f13-5c66-4d90-8f2b-77a1e9c34d05",

    // Unnamed, and the same agent as the row above — so the two sit side by side
    // and a page that rendered a bare UUID as a name would be obvious.
    name: "",
    creator: MOCK_INSTANCE_CREATOR,
    agent: "kagent/k8s-agent-7f3a91c",
    preparedRevision: "rev-7f3a91c",
    a2aAuthority: "k8s-agent-b28e4f13.kagent.svc.cluster.local:8080",
    state: "ready",
    operation: "unspecified",
    /*
     * Older than the named sibling above it, which the rail renders *after* this one
     * when nothing sorts them.
     *
     * Deliberate, and load-bearing for `agent rail: the newest conversation is at the
     * top`: unsorted, this row comes first, so a rail that sorts newest-first has to
     * move it and one that does not cannot accidentally pass.
     */
    createdAt: "2026-08-11T16:40:00Z",
    updatedAt: "2026-08-19T08:22:00Z",
  },
  {
    id: "0a7d6c58-9e21-4b3c-a05d-4e8f1b6d2277",

    name: "",
    creator: MOCK_INSTANCE_CREATOR,
    agent: "kagent/support-triage-2b91d0e",
    preparedRevision: "rev-2b91d0e",
    // Not yet reachable: the controller fills the authority once the actor is
    // running, so an instance still being created has none. A page that printed an
    // empty string here would look like a broken endpoint rather than a pending one.
    a2aAuthority: undefined,
    state: "creating",
    operation: "create",
    createdAt: "2026-08-21T07:55:00Z",
    updatedAt: "2026-08-21T07:55:00Z",
  },
  {
    id: "d4b02f87-3a55-4c18-9e6b-1f70c9a8e332",

    name: "Escalation from the weekend",
    creator: MOCK_INSTANCE_CREATOR,
    agent: "kagent/support-triage-2b91d0e",
    preparedRevision: "rev-2b91d0e",
    a2aAuthority: undefined,
    state: "failed",
    operation: "unspecified",
    failure: {
      reason: "ActorUnavailable",
      message:
        "actor kagent/agent-d4b02f87 cannot be resumed from status ACTOR_STATE_TERMINATED",
    },
    createdAt: "2026-08-15T11:30:00Z",
    updatedAt: "2026-08-20T22:41:00Z",
  },
  {
    id: "3c9a1e64-8d47-4f22-b71a-05e2d8c96b18",

    name: "",
    creator: "bob@example.com",
    agent: "kagent/k8s-agent-7f3a91c",
    preparedRevision: "rev-7f3a91c",
    a2aAuthority: "k8s-agent-3c9a1e64.kagent.svc.cluster.local:8080",
    state: "deleting",
    operation: "delete",
    createdAt: "2026-08-09T13:05:00Z",
    updatedAt: "2026-08-21T06:10:00Z",
  },
  {
    id: "8e5f2b09-6c14-4a7d-83b0-9d1c7e40f5a6",

    // Somebody else's, and named — so a row that cannot be opened still reads as a
    // conversation rather than as a blank.
    name: "Search relevance spike",
    creator: "bob@example.com",
    agent: "kagent/k8s-agent-7f3a91c",
    preparedRevision: "rev-7f3a91c",
    a2aAuthority: "k8s-agent-8e5f2b09.kagent.svc.cluster.local:8080",
    state: "ready",
    operation: "unspecified",
    createdAt: "2026-08-20T10:00:00Z",
    updatedAt: "2026-08-20T10:00:00Z",
  },
  {
    /*
     * The record the controller has barely written.
     *
     * Every optional field absent and the state left at its proto zero, which is a
     * real thing a database row can be and the one shape a table of confident
     * strings gets wrong. It is here so the "not reported" wording is exercised by
     * a test rather than being prose nobody ever sees.
     */
    id: "f07b3d41-2e58-4c96-a8d3-6b9042e17c5f",

    name: "",
    creator: "",
    agent: undefined,
    preparedRevision: undefined,
    a2aAuthority: undefined,
    state: "unspecified",
    operation: "unspecified",
    createdAt: "",
    updatedAt: "",
  },
  {
    id: "5a3c8e17-4b92-4d05-9f61-8c2e7a03b4d9",

    name: "Weekly numbers",
    creator: MOCK_INSTANCE_CREATOR,
    agent: "analytics/reporting-agent-9d4e2f1",
    preparedRevision: "rev-9d4e2f1",
    a2aAuthority: "reporting-agent-5a3c8e17.analytics.svc.cluster.local:8080",
    state: "ready",
    operation: "unspecified",
    createdAt: "2026-08-17T18:20:00Z",
    updatedAt: "2026-08-21T05:15:00Z",
  },
  /*
   * One conversation each for `shared-brain` and `shared-brain-mirror`, which share a
   * template and Harness, and for `shared-brain-fast`. Grouping by template would merge them.
   */
  {
    id: "1d4f7a92-0c38-4e61-b25a-7f930e6c8b14",

    name: "Drafting the runbook",
    creator: MOCK_INSTANCE_CREATOR,
    agent: "kagent/shared-brain",
    preparedRevision: "rev-shared-k8s",
    a2aAuthority: "shared-brain-1d4f7a92.kagent.svc.cluster.local:8080",
    state: "ready",
    operation: "unspecified",
    createdAt: "2026-08-19T09:00:00Z",
    updatedAt: "2026-08-21T11:12:00Z",
  },
  {
    /*
     * The one a test may delete.
     *
     * It exists because every other instance here is load-bearing for some
     * assertion, and because deleting is now scoped to the creator exactly as
     * reading is — so a sweep cannot simply pick the least interesting row if that
     * row belongs to nobody. Created from an Agent rather than left orphaned, so its
     * presence changes a conversation count rather than the "not listed under any
     * agent" note, which is a quieter thing to disturb.
     */
    id: "9c3b7e18-40d6-4a52-8b71-e2f05c96a3d7",

    name: "Scratch conversation",
    creator: MOCK_INSTANCE_CREATOR,
    agent: "kagent/support-triage-2b91d0e",
    preparedRevision: "rev-2b91d0e",
    a2aAuthority: undefined,
    state: "ready",
    operation: "unspecified",
    createdAt: "2026-08-16T12:00:00Z",
    updatedAt: "2026-08-16T12:00:00Z",
  },
  {
    id: "6e1a9d34-52b7-4c80-9f13-a4d7c0e8b625",

    name: "Planning the migration",
    creator: MOCK_INSTANCE_CREATOR,
    agent: "kagent/shared-brain-mirror",
    preparedRevision: "rev-shared-k8s",
    a2aAuthority: "shared-brain-6e1a9d34.kagent.svc.cluster.local:8080",
    state: "ready",
    operation: "unspecified",
    createdAt: "2026-08-18T10:00:00Z",
    updatedAt: "2026-08-20T08:30:00Z",
  },
  {
    id: "2b6e0c45-8a71-4f39-9d02-3c85f1a7e6d0",

    name: "",
    creator: MOCK_INSTANCE_CREATOR,
    agent: "kagent/shared-brain-fast",
    preparedRevision: "rev-shared-fast",
    a2aAuthority: "shared-brain-2b6e0c45.kagent.svc.cluster.local:8080",
    state: "ready",
    operation: "unspecified",
    createdAt: "2026-08-20T15:30:00Z",
    updatedAt: "2026-08-20T15:44:00Z",
  },
];

/**
 * The harnesses an agent can be built on.
 *
 * A `Harness` is reusable execution configuration: which adapter, which worker pool,
 * which digest-pinned image. `k8s-agent` and `support-triage` are the two the
 * instances above are cut from, so the create form and the instance list agree with
 * each other.
 *
 * The image is digest-pinned because the CRD's CEL rejects a tag, and a fixture
 * carrying a tag would pass every mock test and fail against a cluster — which is
 * exactly the class of failure this file's fixtures have caused before.
 */
export const mockHarnesses: Harness[] = [
  // The three the chart installs: no workload, so each runs the release's image.
  ...(["kagent", "codex", "claude"] as const).map((runtime) => ({
    ref: `kagent/${runtime}-default`,
    namespace: "kagent",
    name: `${runtime}-default`,
    runtime,
    workloadImage: "",
    resource: {
      metadata: { name: `${runtime}-default`, namespace: "kagent" },
      spec: {
        [runtime]: {},
        substrate: {
          workerPoolRef: { name: "kagent-default" },
          snapshotPolicy: { location: "s3://ate-snapshots/kagent/" },
        },
      },
    },
  })),
  {
    ref: "kagent/k8s-agent",
    namespace: "kagent",
    name: "k8s-agent",
    runtime: "kagent",
    workloadImage:
      "ghcr.io/kagent-dev/kagent/golang-adk@sha256:3f1c9d2e5b7a48e0a1c6d9f2b4e8a7c30d5f6e9b2a4c8d1e7f0b3a6c9d2e5f8a",
    resource: {
      metadata: { name: "k8s-agent", namespace: "kagent" },
      spec: {
        kagent: {},
        workload: { image: "ghcr.io/kagent-dev/kagent/golang-adk@sha256:3f1c9d2e5b7a48e0a1c6d9f2b4e8a7c30d5f6e9b2a4c8d1e7f0b3a6c9d2e5f8a" },
        substrate: { workerPoolRef: { name: "kagent-default" }, snapshotPolicy: { location: "gs://snapshots/kagent/" } },
      },
    },
  },
  {
    ref: "kagent/support-triage",
    namespace: "kagent",
    name: "support-triage",
    runtime: "claude",
    workloadImage:
      "ghcr.io/kagent-dev/kagent/claude-adk@sha256:9b2a4c8d1e7f0b3a6c9d2e5f8a3f1c9d2e5b7a48e0a1c6d9f2b4e8a7c30d5f6e",
    resource: {
      metadata: { name: "support-triage", namespace: "kagent" },
      spec: {
        claude: {},
        workload: { image: "ghcr.io/kagent-dev/kagent/claude-adk@sha256:9b2a4c8d1e7f0b3a6c9d2e5f8a3f1c9d2e5b7a48e0a1c6d9f2b4e8a7c30d5f6e" },
        substrate: { workerPoolRef: { name: "kagent-default" }, snapshotPolicy: { location: "gs://snapshots/kagent/" } },
      },
    },
  },
  {

    ref: "kagent/fast-lane",
    namespace: "kagent",
    name: "fast-lane",
    runtime: "codex",
    workloadImage:
      "ghcr.io/kagent-dev/kagent/codex-adk@sha256:4e8a7c30d5f6e9b2a4c8d1e7f0b3a6c9d2e5f8a3f1c9d2e5b7a48e0a1c6d9f2b",
    resource: {
      metadata: { name: "fast-lane", namespace: "kagent" },
      spec: {
        codex: {},
        workload: { image: "ghcr.io/kagent-dev/kagent/codex-adk@sha256:4e8a7c30d5f6e9b2a4c8d1e7f0b3a6c9d2e5f8a3f1c9d2e5b7a48e0a1c6d9f2b" },
        substrate: { workerPoolRef: { name: "kagent-default" }, snapshotPolicy: { location: "gs://snapshots/kagent/" } },
      },
    },
  },
  {
    // Bring your own: the user's image serves A2A itself, so it sets a command and
    // runs templates with no model.
    ref: "kagent/byo-echo",
    namespace: "kagent",
    name: "byo-echo",
    runtime: "byo",
    workloadImage:
      "ghcr.io/example/echo-agent@sha256:a1c6d9f2b4e8a7c30d5f6e9b2a4c8d1e7f0b3a6c9d2e5f8a3f1c9d2e5b7a48e0",
    resource: {
      metadata: { name: "byo-echo", namespace: "kagent" },
      spec: {
        byo: {},
        workload: {
          image:
            "ghcr.io/example/echo-agent@sha256:a1c6d9f2b4e8a7c30d5f6e9b2a4c8d1e7f0b3a6c9d2e5f8a3f1c9d2e5b7a48e0",
          command: ["/app/echo-agent"],
          args: ["--port=8080"],
        },
        substrate: { workerPoolRef: { name: "kagent-default" }, snapshotPolicy: { location: "gs://snapshots/kagent/" } },
      },
    },
  },
  {

    ref: "analytics/reporting",
    namespace: "analytics",
    name: "reporting",
    runtime: "kagent",
    workloadImage:
      "ghcr.io/kagent-dev/kagent/golang-adk@sha256:6e9b2a4c8d1e7f0b3a6c9d2e5f8a3f1c9d2e5b7a48e0a1c6d9f2b4e8a7c30d5f",
    resource: {
      metadata: { name: "reporting", namespace: "analytics" },
      spec: {
        kagent: {},
        workload: { image: "ghcr.io/kagent-dev/kagent/golang-adk@sha256:6e9b2a4c8d1e7f0b3a6c9d2e5f8a3f1c9d2e5b7a48e0a1c6d9f2b4e8a7c30d5f" },
        substrate: { workerPoolRef: { name: "kagent-default" }, snapshotPolicy: { location: "gs://snapshots/kagent/" } },
      },
    },
  },
];


/** Served as `BUILTIN_SKILLS`, which a deployment gets from the chart. */
export const mockBuiltinSkills: BuiltinSkillsCatalog = {
  image: "ghcr.io/kagent-dev/kagent/tools@sha256:0f1e2d3c4b5a69788796a5b4c3d2e1f00f1e2d3c4b5a69788796a5b4c3d2e1f0",
  skills: [
    {
      name: "argo-rollouts-progressive-delivery",
      path: "opt/kagent-tools-skills/skills/argo-rollouts-progressive-delivery",
      description: "Operate Argo Rollouts canary and blue-green releases.",
    },
    {
      name: "helm-release-management",
      path: "opt/kagent-tools-skills/skills/helm-release-management",
      description: "Inspect, upgrade and uninstall Helm releases.",
    },
    {
      name: "istio-traffic-debugging",
      path: "opt/kagent-tools-skills/skills/istio-traffic-debugging",
      description: "Debug Istio service mesh traffic: 503s, mTLS failures, routing not applied.",
    },
    {
      name: "k8s-troubleshooting",
      path: "opt/kagent-tools-skills/skills/k8s-troubleshooting",
      description: "Diagnose unhealthy Kubernetes workloads: CrashLoopBackOff, Pending, ImagePullBackOff.",
    },
    {
      name: "kubescape-security-posture",
      path: "opt/kagent-tools-skills/skills/kubescape-security-posture",
      description: "Review cluster security posture with Kubescape scan results.",
    },
    {
      name: "prometheus-observability",
      path: "opt/kagent-tools-skills/skills/prometheus-observability",
      description: "Answer questions about cluster and application metrics with Prometheus queries.",
    },
  ],
};

/** The chart's own example template, so the Quickstart has one to find already there. */
const platformKubernetes = specialistTemplate(SPECIALISTS[0], mockBuiltinSkills, DEFAULT_MODEL_CONFIG)!;

export const mockAgentTemplates: AgentTemplate[] = [
  {
    ref: "kagent/platform-kubernetes",
    namespace: "kagent",
    name: "platform-kubernetes",
    modelConfigRef: "kagent/default-model-config",
    description: platformKubernetes.spec.description ?? "",
    resource: platformKubernetes,
  },
  {
    ref: "kagent/k8s-agent-7f3a91c",
    namespace: "kagent",
    name: "k8s-agent-7f3a91c",
    modelConfigRef: "kagent/default-model-config",
    description: "Answers questions about workloads in the cluster.",
    resource: {
      metadata: {
        name: "k8s-agent-7f3a91c",
        namespace: "kagent",
        labels: { "kagent.dev/runtime": "k8s-agent" },
      },
      spec: {
        modelConfig: { name: "default-model-config" },
        description: "Answers questions about workloads in the cluster.",
        systemPrompt:
          "You are a Kubernetes operations assistant. Answer questions about\nworkloads in the cluster, and check events before you guess.\n\nKeep answers short:\n- name the failing resource\n- say what to change",
        tools: [
          {
            mcp: {
              server: { kind: "RemoteMCPServer", name: "kagent-tool-server" },
              tools: ["k8s_get_pods", "k8s_get_events"],
            },
          },
        ],
        skills: [
          {
            name: "k8s-troubleshooting",
            source: { oci: mockBuiltinSkills.image, path: "opt/kagent-tools-skills/skills/k8s-troubleshooting" },
          },
          {
            name: "incident-review",
            source: {
              git: {
                url: "https://github.com/example/runbooks.git",
                commit: "3f1c9d2e5b7a48e0a1c6d9f2b4e8a7c30d5f6e9b",
              },
              path: "skills/incident-review",
            },
          },
          // Saved before an upgrade changed the kagent-tools image's digest.
          {
            name: "helm-release-management",
            source: {
              oci: "ghcr.io/kagent-dev/kagent/tools@sha256:1a2b3c4d5e6f708192a3b4c5d6e7f8091a2b3c4d5e6f708192a3b4c5d6e7f809",
              path: "opt/kagent-tools-skills/skills/helm-release-management",
            },
          },
        ],
        // Not authored by the form, and here on purpose: an edit that dropped it
        // would be invisible on screen.
        promptTemplate: { dataSources: [{ name: "kagent-builtin-prompts", alias: "builtin" }] },
      },
    },
  },
  {
    ref: "kagent/support-triage-2b91d0e",
    namespace: "kagent",
    name: "support-triage-2b91d0e",
    modelConfigRef: "kagent/default-model-config",
    description: "Triages inbound support conversations.",
    resource: {
      metadata: {
        name: "support-triage-2b91d0e",
        namespace: "kagent",
        labels: { "kagent.dev/runtime": "support-triage" },
      },
      spec: {
        modelConfig: { name: "default-model-config" },
        description: "Triages inbound support conversations.",
        // The other prompt source: read from a ConfigMap rather than inline. The two
        // are mutually exclusive on the CRD, so a form has to know which is in use.
        systemPromptFrom: { name: "support-prompts", key: "triage" },
        // Tools from two servers in other namespaces; the second has none on record.
        tools: [
          { mcp: { server: { kind: "RemoteMCPServer", name: "grafana-mcp", namespace: "platform" } } },
          { mcp: { server: { kind: "RemoteMCPServer", name: "warehouse-mcp", namespace: "analytics" } } },
          {
            subAgent: {
              name: "cluster-checker",
              description: "Checks the cluster when a ticket mentions a workload.",
              templateRef: { name: "k8s-agent-7f3a91c" },
            },
          },
        ],
      },
    },
  },
  {
    ref: "kagent/note-taker",
    namespace: "kagent",
    name: "note-taker",
    modelConfigRef: "kagent/default-model-config",
    description: "Summarises a conversation into notes.",
    resource: {
      metadata: { name: "note-taker", namespace: "kagent" },
      spec: {
        modelConfig: { name: "default-model-config" },
        description: "Summarises a conversation into notes.",
        systemPrompt: "You take notes.",
        tools: [
          {
            subAgent: {
              name: "triage",
              description: "Sorts a note into the right support queue.",
              templateRef: { name: "support-triage-2b91d0e" },
            },
          },
        ],
      },
    },
  },
  {
    // Two explicit Agents reference this reusable template with different Harnesses.
    ref: "kagent/shared-brain",
    namespace: "kagent",
    name: "shared-brain",
    modelConfigRef: "kagent/default-model-config",
    description: "One configuration, run on two different runtimes.",
    resource: {
      metadata: {
        name: "shared-brain",
        namespace: "kagent",
        labels: { "kagent.dev/runtime": "k8s-agent", "kagent.dev/tier": "shared" },
      },
      spec: {
        modelConfig: { name: "default-model-config" },
        description: "One configuration, run on two different runtimes.",
        systemPrompt: "You are a general assistant.",
        // Sub-agents chain three deep (note-taker -> support-triage -> k8s-agent), past
        // what the agent page expands in place. The controller rejects cycles.
        tools: [
          {
            mcp: {
              server: { kind: "RemoteMCPServer", name: "kagent-tool-server" },
              tools: ["k8s_get_pods", "k8s_get_events"],
            },
          },
          {
            mcp: {
              server: { kind: "RemoteMCPServer", name: "kagent-tool-server" },
              tools: ["k8s_describe_resource"],
              requireApproval: true,
            },
          },
          {
            // No tool list: every tool on the server, and each one asks first.
            mcp: {
              server: { kind: "RemoteMCPServer", name: "ticket-tracker" },
              requireApproval: true,
            },
          },
          {
            subAgent: {
              name: "note-taker",
              description: "Writes up what was decided.",
              templateRef: { name: "note-taker" },
            },
          },
        ],
      },
    },
  },
  {
    // Binds each server once: the Codex and Claude compilers reject a server bound twice.
    ref: "kagent/shared-brain-fast",
    namespace: "kagent",
    name: "shared-brain-fast",
    modelConfigRef: "kagent/default-model-config",
    description: "One configuration, run on two different runtimes.",
    resource: {
      metadata: {
        name: "shared-brain-fast",
        namespace: "kagent",
        labels: { "kagent.dev/runtime": "k8s-agent", "kagent.dev/tier": "shared" },
      },
      spec: {
        modelConfig: { name: "default-model-config" },
        description: "One configuration, run on two different runtimes.",
        systemPrompt: "You are a general assistant.",
        tools: [
          {
            mcp: {
              server: { kind: "RemoteMCPServer", name: "ticket-tracker" },
              tools: ["ticket_search"],
            },
          },
        ],
      },
    },
  },
  {
    /*
     * The template behind the `analytics` conversation.
     *
     * Present so the agents page and the instance fixtures agree about what exists:
     * without it that conversation would be cut from a template nothing lists, which
     * is a real state the page reports separately — and one that should be reached
     * deliberately rather than by a fixture forgetting a row.
     */
    ref: "analytics/reporting-agent-9d4e2f1",
    namespace: "analytics",
    name: "reporting-agent-9d4e2f1",
    modelConfigRef: "analytics/default-model-config",
    description: "Turns weekly numbers into a summary.",
    resource: {
      metadata: {
        name: "reporting-agent-9d4e2f1",
        namespace: "analytics",
        labels: { "kagent.dev/runtime": "reporting" },
      },
      spec: {
        modelConfig: { name: "default-model-config" },
        description: "Turns weekly numbers into a summary.",
        systemPrompt: "You summarise reporting data.",
      },
    },
  },
];

/** The conditions the controller writes once an Agent's golden snapshot is ready (`controller/status.go`). */
function readyStatus(revision: string): AgentStatus {
  return {
    observedGeneration: 1,
    desiredRevision: revision,
    latestSuccessfulRevision: revision,
    conditions: [
      { type: "Accepted", status: "True", reason: "Accepted", message: "Agent explicitly selects its template and harness" },
      { type: "ResolvedRefs", status: "True", reason: "Resolved", message: "All runtime references resolved" },
      { type: "Compatible", status: "True", reason: "Compatible", message: "Resolved configuration is compatible with the Harness" },
      { type: "Ready", status: "True", reason: "Ready", message: "ActorTemplate golden snapshot is ready" },
    ],
  };
}

function agent(namespace: string, name: string, spec: AgentSpec, status: AgentStatus = readyStatus(`rev-${name}`)): Agent {
  return { ref: `${namespace}/${name}`, namespace, name, resource: { metadata: { name, namespace, generation: status.observedGeneration }, spec, status } };
}

/** Referenced and inline templates paired with platform-managed Harnesses. */
export const mockAgents: Agent[] = [
  agent("kagent", "k8s-agent-7f3a91c", { template: { ref: { name: "k8s-agent-7f3a91c" } }, harnessRef: { name: "k8s-agent" } }),
  agent("kagent", "support-triage-2b91d0e", { template: { ref: { name: "support-triage-2b91d0e" } }, harnessRef: { name: "support-triage" } }, {
    observedGeneration: 1,
    desiredRevision: "rev-2b91d0e",
    conditions: [
      { type: "Accepted", status: "True", reason: "Accepted", message: "Agent explicitly selects its template and harness" },
      { type: "ResolvedRefs", status: "True", reason: "Resolved", message: "All runtime references resolved" },
      { type: "Compatible", status: "True", reason: "Compatible", message: "Resolved configuration is compatible with the Harness" },
      { type: "Ready", status: "False", reason: "ActorTemplatePending", message: "waiting for the ActorTemplate golden snapshot" },
    ],
  }),
  agent("kagent", "shared-brain-fast", { template: { ref: { name: "shared-brain-fast" } }, harnessRef: { name: "fast-lane" } }),
  agent("kagent", "shared-brain", { template: { ref: { name: "shared-brain" } }, harnessRef: { name: "k8s-agent" } }),
  // `shared-brain-mirror` and `shared-brain-twin` have the same refs as `shared-brain`; only the mirror has a conversation.
  agent("kagent", "shared-brain-mirror", { template: { ref: { name: "shared-brain" } }, harnessRef: { name: "k8s-agent" } }),
  agent("kagent", "shared-brain-twin", { template: { ref: { name: "shared-brain" } }, harnessRef: { name: "k8s-agent" } }),
  agent("kagent", "release-notes", {
    template: { inline: {
      modelConfig: { name: "default-model-config" },
      description: "Drafts release notes from merged pull requests.",
      systemPrompt: "You write short, accurate release notes.",
    } },
    harnessRef: { name: "k8s-agent" },
    egressPolicyRefs: [{ name: "github-api" }],
  }, withEgressApplied(readyStatus("rev-release-notes"))),
  // Ran once, then an edit pointed it at a Harness image nobody can pull. The message is
  // what `controller/golden_retry.go` writes while it waits to rebuild the golden snapshot.
  agent("kagent", "triage-on-claude", { template: { ref: { name: "support-triage-2b91d0e" } }, harnessRef: { name: "support-triage" } }, {
    observedGeneration: 2,
    desiredRevision: "rev-triage-on-claude-2",
    latestSuccessfulRevision: "rev-triage-on-claude",
    conditions: [
      { type: "Accepted", status: "True", reason: "Accepted", message: "Agent explicitly selects its template and harness" },
      { type: "ResolvedRefs", status: "True", reason: "Resolved", message: "All runtime references resolved" },
      { type: "Compatible", status: "True", reason: "Compatible", message: "Resolved configuration is compatible with the Harness" },
      {
        type: "Ready", status: "False", reason: "ActorTemplateRetrying",
        message: "golden build failed (GoldenActorCrashed): could not pull image ghcr.io/kagent-dev/kagent/claude-harnes:0.9.0, retry 2 at 2026-11-07T10:01:12Z",
      },
    ],
  }),
  agent("kagent", "scratchpad", {
    template: { inline: {
      modelConfig: { name: "default-model-config" },
      description: "A throwaway agent for trying prompts.",
      systemPrompt: "You are a helpful assistant.",
    } },
    harnessRef: { name: "k8s-agent" },
  }),
  agent("analytics", "reporting-agent-9d4e2f1", { template: { ref: { name: "reporting-agent-9d4e2f1" } }, harnessRef: { name: "reporting" } }),
];

/** The independent condition the controller adds once every referenced policy is admitted. */
function withEgressApplied(status: AgentStatus): AgentStatus {
  return {
    ...status,
    conditions: [
      ...(status.conditions ?? []),
      {
        type: "EgressPoliciesApplied",
        status: "True",
        reason: "Applied",
        message: "All egress grants are admitted",
        observedGeneration: status.observedGeneration,
      },
    ],
  };
}

function egressPolicy(namespace: string, name: string, spec: EgressPolicySpec): EgressPolicy {
  return {
    ref: `${namespace}/${name}`,
    namespace,
    name,
    resource: {
      apiVersion: KAGENT_API_VERSION,
      kind: "EgressPolicy",
      metadata: { name, namespace, resourceVersion: "1", generation: 1, creationTimestamp: "2026-10-01T09:00:00Z" },
      spec,
    },
  };
}

/** Shaped after `egresspolicy_types.go` and the cases its CEL tests accept. */
export const mockEgressPolicies: EgressPolicy[] = [
  egressPolicy("kagent", "github-api", {
    destinations: [
      {
        origin: "https://api.github.com",
        rules: [{ header: "Authorization", prefix: "Bearer ", secretKeyRef: { name: "github-token", key: "token" } }],
      },
      { origin: "https://*.githubusercontent.com" },
    ],
  }),
  egressPolicy("kagent", "internal-tools", {
    destinations: [
      {
        origin: "https://tools.internal.example.com",
        // Two rules, one header each: the caller's identity and the service's own key.
        rules: [
          {
            header: "Authorization",
            prefix: "Bearer ",
            actorJwt: { audiences: ["https://tools.internal.example.com"], expirationSeconds: 900 },
          },
          { header: "X-API-Key", secretKeyRef: { name: "tools-api-key", key: "key" } },
        ],
      },
    ],
  }),
  egressPolicy("platform", "package-mirrors", {
    destinations: [{ origin: "https://registry.npmjs.org" }, { origin: "https://pypi.org" }, { origin: "https://*.pythonhosted.org" }],
  }),
  egressPolicy("analytics", "warehouse", {
    destinations: [
      {
        origin: "https://warehouse.example.com:8443",
        // The deprecated single-credential field, which the CRD still accepts.
        authentication: { header: "X-API-Key", secretKeyRef: { name: "warehouse-credentials", key: "api-key" } },
      },
    ],
  }),
];

function sandboxTemplate(
  namespace: string,
  name: string,
  refs: string[],
  condition: { status: string; reason: string; message: string },
): SandboxTemplate {
  return {
    ref: `${namespace}/${name}`,
    namespace,
    name,
    resource: {
      metadata: { name, namespace, generation: 1 },
      spec: { egressPolicyRefs: refs.map((ref) => ({ name: ref })) },
      status: { conditions: [{ type: "EgressPoliciesApplied", ...condition, observedGeneration: 1 }] },
    },
  };
}

/** Only the fields the UI reads; a real SandboxTemplate also carries workload and substrate. */
export const mockSandboxTemplates: SandboxTemplate[] = [
  sandboxTemplate("kagent", "python-sandbox", ["github-api", "retired-mirror"], {
    status: "False",
    reason: "EgressPolicyNotFound",
    message: 'kagent/retired-mirror: egresspolicies.api.kagent.dev "retired-mirror" not found',
  }),
  sandboxTemplate("analytics", "report-sandbox", ["warehouse"], {
    status: "True",
    reason: "Applied",
    message: "All egress grants are admitted",
  }),
];
