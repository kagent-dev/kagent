/**
 * The example resources the Quickstart creates. They mirror the chart's
 * `helm/kagent/templates/example-agents.yaml` and `harnesses.yaml`, so keep the two in step.
 */
import type { AgentResource } from "@/api/domain/agents";
import type { AgentTemplateResource, ObjectReference, ToolBinding } from "@/api/domain/agentTemplates";
import type { HarnessResource } from "@/api/domain/harnesses";
import type { BuiltinSkillsCatalog } from "@/api/runtimeConfig";
import { emptyHarnessDraft, harnessSpecFromDraft } from "@/components/harness-form/harnessDraft";
import { env, envTrimmed } from "@/env";

/** The chart's install namespace and tool server, as the chart passes them to the UI. */
export const quickstartNamespace = () => env("INSTALL_NAMESPACE");
export const toolServer = () => env("TOOL_SERVER");
/** The chart's worker pool and snapshot location, which its kagent-default harness uses. */
export const harnessWorkerPool = () => env("HARNESS_WORKER_POOL");
export const harnessSnapshotLocation = () => env("HARNESS_SNAPSHOT_LOCATION");
/** The chart's default model (the Model step's preselection) and kagent harness. */
export const DEFAULT_MODEL_CONFIG = "default-model-config";
export const QUICKSTART_HARNESS = "kagent-default";

const MODEL_CONFIG_GROUP_KIND = "ModelConfig.api.kagent.dev";

/** `Kind.group` of a model reference, defaulted as the controller defaults it. */
function modelGroupKind({ group, kind }: ObjectReference): string {
  return `${kind || "ModelConfig"}.${group ?? "api.kagent.dev"}`;
}

/**
 * How the Model step names a model, in its list and in the `?model=` URL parameter: the
 * name for a ModelConfig, else `Kind.group/name` as kubectl writes it. A `models.list`
 * override can list models of another kind, and two kinds can share a name.
 */
export function modelKey(ref: ObjectReference): string {
  const groupKind = modelGroupKind(ref);
  return groupKind === MODEL_CONFIG_GROUP_KIND ? ref.name : `${groupKind}/${ref.name}`;
}

/** The reference a template saves for a `modelKey`. A ModelConfig is the bare name. */
export function modelReference(key: string): ObjectReference {
  const slash = key.lastIndexOf("/");
  if (slash < 0) return { name: key };
  const groupKind = key.slice(0, slash);
  const dot = groupKind.indexOf(".");
  const name = key.slice(slash + 1);
  return dot < 0 ? { kind: groupKind, name } : { group: groupKind.slice(dot + 1), kind: groupKind.slice(0, dot), name };
}

/** Whether a template's model reference points at the model `key` names in `namespace`. */
export function usesModel(ref: ObjectReference | undefined, key: string, namespace = quickstartNamespace()): boolean {
  if (!ref) return false;
  return (ref.namespace || namespace) === namespace && modelKey(ref) === key;
}

/**
 * Turns on the chart's examples for this release, at its installed chart version when known.
 * The example platform agent needs harnesses, which are off by default, so the command turns it off.
 */
export function enableExamplesCommand(): string {
  const version = env("CHART_VERSION");
  return [
    `helm upgrade ${env("RELEASE_NAME")} ${envTrimmed("CHART_REF")} -n ${env("RELEASE_NAMESPACE")}`,
    ...(version ? [`--version ${version}`] : []),
    `--reuse-values --set examples.enabled=true${toolsHintEnabled() ? " --set kagent-tools.enabled=true" : ""} --set examples.platformAgent.enabled=false`,
  ].join(" ");
}

/** Whether the command and the Quickstart's banner tell the reader to turn the tool server on. */
export const toolsHintEnabled = () => env("ENABLE_TOOLS_HINT").trim().toLowerCase() !== "false";
export const PLATFORM_AGENT = "platform-agent";

export interface Specialist {
  /** The chart's short name: the template is `platform-<key>`, the agent `<key>-agent`. */
  key: string;
  label: string;
  /** How the platform agent's description names this area. */
  topic: string;
  skill: string;
  description: string;
  systemPrompt: string;
  read: string[];
  write: string[];
}

const PROMPT_INCLUDES = [
  `{{include "builtin/skills-usage"}}`,
  `{{include "builtin/tool-usage-best-practices"}}`,
  `{{include "builtin/safety-guardrails"}}`,
];

function specialistPrompt(lead: string): string {
  return `${lead} Load your skill and follow it.\n\n${PROMPT_INCLUDES.join("\n\n")}\n`;
}

const KUBERNETES_PROMPT = [
  "You are a Kubernetes specialist. You help users run and troubleshoot\nworkloads in the cluster where kagent runs. When a question matches one of\nyour skills, load that skill and follow it.",
  PROMPT_INCLUDES[0],
  `{{include "builtin/kubernetes-context"}}`,
  PROMPT_INCLUDES[1],
  PROMPT_INCLUDES[2],
].join("\n\n") + "\n";

export const SPECIALISTS: readonly Specialist[] = [
  {
    key: "kubernetes",
    label: "Kubernetes",
    topic: "Kubernetes",
    skill: "k8s-troubleshooting",
    description: "Kubernetes specialist: diagnoses and fixes unhealthy pods, deployments and services.",
    systemPrompt: KUBERNETES_PROMPT,
    read: [
      "k8s_describe_resource", "k8s_generate_resource", "k8s_get_available_api_resources",
      "k8s_get_cluster_configuration", "k8s_get_events", "k8s_get_pod_logs", "k8s_get_resource_yaml",
      "k8s_get_resources", "k8s_wait",
    ],
    write: [
      "k8s_annotate_resource", "k8s_apply_manifest", "k8s_check_service_connectivity", "k8s_create_resource",
      "k8s_create_resource_from_url", "k8s_delete_resource", "k8s_execute_command", "k8s_label_resource",
      "k8s_patch_resource", "k8s_patch_status", "k8s_remove_annotation", "k8s_remove_label", "k8s_rollout",
      "k8s_scale",
    ],
  },
  {
    key: "helm",
    label: "Helm",
    topic: "Helm",
    skill: "helm-release-management",
    description: "Helm specialist: lists, inspects, upgrades and uninstalls Helm releases and manages chart repositories.",
    systemPrompt: specialistPrompt("You are a Helm specialist. You help users inspect, troubleshoot, upgrade and uninstall Helm releases."),
    read: ["helm_get_release", "helm_list_releases"],
    write: ["helm_repo_add", "helm_repo_update", "helm_uninstall", "helm_upgrade"],
  },
  {
    key: "istio",
    label: "Istio",
    topic: "Istio",
    skill: "istio-traffic-debugging",
    description: "Istio specialist: debugs service mesh traffic, mTLS, routing, sidecars, ztunnel and waypoints.",
    systemPrompt: specialistPrompt("You are an Istio specialist. You diagnose and fix service mesh traffic, security and waypoint problems."),
    read: [
      "istio_analyze_cluster_configuration", "istio_generate_waypoint", "istio_list_waypoints", "istio_proxy_config",
      "istio_proxy_status", "istio_version", "istio_waypoint_status", "istio_ztunnel_config",
    ],
    write: ["istio_apply_waypoint", "istio_delete_waypoint"],
  },
  {
    key: "argo-rollouts",
    label: "Argo Rollouts",
    topic: "Argo Rollouts",
    skill: "argo-rollouts-progressive-delivery",
    description: "Argo Rollouts specialist: checks, promotes, pauses and updates canary and blue-green Rollouts.",
    systemPrompt: specialistPrompt("You are an Argo Rollouts specialist. You help users run canary and blue-green releases with Argo Rollouts."),
    read: [
      "argo_check_plugin_logs", "argo_rollouts_list", "argo_verify_argo_rollouts_controller_install",
      "argo_verify_kubectl_plugin_install",
    ],
    write: ["argo_pause_rollout", "argo_promote_rollout", "argo_set_rollout_image", "argo_verify_gateway_plugin"],
  },
  {
    key: "kubescape",
    label: "Kubescape",
    topic: "security",
    skill: "kubescape-security-posture",
    description: "Security specialist: reviews Kubescape configuration scans, image vulnerabilities and workload behavior.",
    systemPrompt: specialistPrompt("You are a Kubernetes security specialist. You review Kubescape results and recommend hardening steps."),
    read: [
      "kubescape_check_health", "kubescape_get_application_profile", "kubescape_get_configuration_scan",
      "kubescape_get_network_neighborhood", "kubescape_get_vulnerability_details", "kubescape_list_application_profiles",
      "kubescape_list_configuration_scans", "kubescape_list_network_neighborhoods", "kubescape_list_vulnerabilities",
      "kubescape_list_vulnerability_manifests",
    ],
    write: [],
  },
  {
    key: "prometheus",
    label: "Prometheus",
    topic: "metrics",
    skill: "prometheus-observability",
    description: "Observability specialist: writes and runs PromQL queries about cluster and application metrics.",
    systemPrompt: specialistPrompt("You are an observability specialist. You turn questions about metrics into PromQL, run them and explain the results."),
    read: [
      "prometheus_label_names_tool", "prometheus_promql_tool", "prometheus_query_range_tool", "prometheus_query_tool",
      "prometheus_targets_tool",
    ],
    write: [],
  },
];

export const templateName = (specialist: Specialist) => `platform-${specialist.key}`;
export const agentName = (specialist: Specialist) => `${specialist.key}-agent`;

/** The Harness the chart ships when `harnesses.kagent.enabled`, built by the Harness form's own code. */
export function quickstartHarness(namespace = quickstartNamespace()): HarnessResource {
  return {
    metadata: { name: QUICKSTART_HARNESS, namespace },
    spec: harnessSpecFromDraft({ ...emptyHarnessDraft(), workerPool: harnessWorkerPool(), snapshotLocation: harnessSnapshotLocation() }),
  };
}

/** Why the chart's harness can't be made: its pool isn't listed. A list that can't be read leaves it to the controller. */
export function harnessPoolMissing(pools: string[] | undefined, namespace = quickstartNamespace()): string | undefined {
  const pool = harnessWorkerPool();
  return pools && !pools.includes(pool) ? `The ${pool} worker pool isn't in ${namespace}. Create it, or use Custom.` : undefined;
}

/** Read-only tools run freely; tools that change things wait for approval. */
function toolBindings(read: string[], write: string[]): ToolBinding[] {
  const server = { kind: "RemoteMCPServer", name: toolServer() };
  return [
    { mcp: { server, tools: read } },
    ...(write.length > 0 ? [{ mcp: { server, requireApproval: true, tools: write } }] : []),
  ];
}

/** A specialist's template on `model` (a `modelKey`), or undefined when there is no catalog or it lacks the skill. */
export function specialistTemplate(
  specialist: Specialist,
  catalog: BuiltinSkillsCatalog | undefined,
  model: string,
  namespace = quickstartNamespace(),
): AgentTemplateResource | undefined {
  const skill = catalog?.skills.find((entry) => entry.name === specialist.skill);
  if (!catalog || !skill) return undefined;
  return {
    metadata: { name: templateName(specialist), namespace },
    spec: {
      description: specialist.description,
      modelConfig: modelReference(model),
      promptTemplate: { dataSources: [{ name: "kagent-builtin-prompts", alias: "builtin" }] },
      systemPrompt: specialist.systemPrompt,
      tools: toolBindings(specialist.read, specialist.write),
      skills: [{ name: skill.name, source: { oci: catalog.image, path: skill.path } }],
    },
  };
}

/** "A", "A and B", "A, B and C". */
function listTopics(topics: string[]): string {
  if (topics.length <= 1) return topics.join("");
  return `${topics.slice(0, -1).join(", ")} and ${topics[topics.length - 1]}`;
}

/** The orchestrator template: one sub-agent per specialist template it can call. */
export function platformTemplate(
  specialists: readonly Specialist[],
  model: string,
  namespace = quickstartNamespace(),
): AgentTemplateResource {
  return {
    metadata: { name: PLATFORM_AGENT, namespace },
    spec: {
      description: `Platform assistant: sends ${listTopics(specialists.map((entry) => entry.topic))} questions to a specialist.`,
      modelConfig: modelReference(model),
      systemPrompt:
        "You help users run and troubleshoot the Kubernetes cluster where kagent\nruns. You do not call cluster tools yourself. Send each task to the\nspecialist that owns it, and pass along what the user asked. If a task\nspans several areas, call each specialist in turn and combine the answers.\n",
      tools: specialists.map((entry) => ({
        subAgent: { name: entry.key, description: entry.description, templateRef: { name: templateName(entry) } },
      })),
    },
  };
}

/** An Agent that references `template` and runs on `harness`, the Quickstart harness unless one was chosen. */
export function quickstartAgent(
  name: string,
  template: string,
  harness = QUICKSTART_HARNESS,
  namespace = quickstartNamespace(),
): AgentResource {
  return {
    metadata: { name, namespace },
    spec: { template: { ref: { name: template } }, harnessRef: { name: harness } },
  };
}

/** Why a specialist cannot be offered, or undefined when it can. Without a catalog none can. */
export function specialistUnavailable(
  specialist: Specialist,
  catalog: BuiltinSkillsCatalog | undefined,
): string | undefined {
  if (!catalog) return "Needs the built-in skills.";
  if (!catalog.skills.some((entry) => entry.name === specialist.skill)) {
    return specialist.key === "prometheus"
      ? "Needs a Prometheus URL in kagent-tools."
      : `This install has no ${specialist.skill} skill.`;
  }
  return undefined;
}

/** Why an agent can't be created yet: the one thing it is missing, and where to make it. */
export type AgentNeed = { harness: string } | { template: string } | { specialist: true };

export function agentNeedReason(need: AgentNeed): string {
  if ("harness" in need) return `Create the ${need.harness} harness first, in the Harness step.`;
  if ("template" in need) return `Create the ${need.template} template first, in the Templates step.`;
  return "Create at least one specialist template first, in the Templates step.";
}

/** The text every place shows for a Not available item: its row, its pill's tooltip and its Details. */
export function unavailableReason(status: ItemStatus): string | undefined {
  return status.kind === "unavailable" ? status.reason : undefined;
}

/** What one create did. "exists" covers a resource found in the list or refused as AlreadyExists. */
export type CreateOutcome =
  | { state: "created" }
  | { state: "exists" }
  | { state: "failed"; message: string; denied: boolean };

/** gRPC codes as `ApiError.code` carries them. */
export function outcomeOfError(error: unknown): CreateOutcome {
  const code = (error as { code?: unknown } | null)?.code;
  if (code === "AlreadyExists") return { state: "exists" };
  return {
    state: "failed",
    message: error instanceof Error ? error.message : String(error),
    denied: code === "PermissionDenied",
  };
}

/**
 * Creates each item in order and records what happened to it. One failure does not stop
 * the rest, so a retry can send only the failures.
 */
export async function createEach<T extends { id: string }>(
  items: readonly T[],
  create: (item: T) => Promise<unknown>,
  onOutcome: (id: string, outcome: CreateOutcome) => void,
): Promise<Record<string, CreateOutcome>> {
  const outcomes: Record<string, CreateOutcome> = {};
  for (const item of items) {
    let outcome: CreateOutcome;
    try {
      await create(item);
      outcome = { state: "created" };
    } catch (error) {
      outcome = outcomeOfError(error);
    }
    outcomes[item.id] = outcome;
    onOutcome(item.id, outcome);
  }
  return outcomes;
}

/** An item as one step shows it. */
export type ItemStatus =
  | { kind: "new" }
  | { kind: "exists" }
  | { kind: "unavailable"; reason: string }
  | { kind: "done"; outcome: CreateOutcome };

/**
 * A session result wins over the list, so something just created reads "Created" and not
 * "Already exists" once the list catches up. A failure stays on screen until retried.
 */
export function itemStatus(
  outcome: CreateOutcome | undefined,
  listed: boolean,
  unavailable?: string,
): ItemStatus {
  if (outcome) return { kind: "done", outcome };
  if (listed) return { kind: "exists" };
  if (unavailable) return { kind: "unavailable", reason: unavailable };
  return { kind: "new" };
}

/** Whether a create of this item is still to come: new, or failed last time. */
export function isPending(status: ItemStatus): boolean {
  return status.kind === "new" || (status.kind === "done" && status.outcome.state === "failed");
}

/** Whether the item is there now, whoever made it. */
export function isPresent(status: ItemStatus): boolean {
  return status.kind === "exists" || (status.kind === "done" && status.outcome.state !== "failed");
}
