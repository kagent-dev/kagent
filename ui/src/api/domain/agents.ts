import type { ResourceMetadata } from "./common";
import type { AgentTemplate, AgentTemplateSpec } from "./agentTemplates";

/** Exactly one template source; refs resolve in the Agent's namespace. */
export type AgentTemplateSource =
  | { inline: AgentTemplateSpec; ref?: never }
  | { ref: { name: string }; inline?: never };
/** Omitted `group` and `kind` mean an `api.kagent.dev` EgressPolicy. */
export interface EgressPolicyRef {
  group?: string;
  kind?: string;
  name: string;
}
export interface AgentSpec {
  template: AgentTemplateSource;
  harnessRef: { name: string };
  egressPolicyRefs?: EgressPolicyRef[];
}
/** One condition the controller recorded for an Agent. */
export interface AgentCondition {
  type: string;
  status: string;
  reason?: string;
  message?: string;
  /** The `metadata.generation` the controller evaluated when it set this condition. */
  observedGeneration?: number;
}

export interface AgentStatus {
  observedGeneration?: number;
  desiredRevision?: string;
  latestSuccessfulRevision?: string;
  warnings?: string[];
  conditions?: AgentCondition[];
}

export interface AgentResource {
  metadata: ResourceMetadata;
  spec: AgentSpec;
  status?: AgentStatus;
}

export interface Agent {
  ref: string;
  namespace: string;
  name: string;
  resource: AgentResource;
}

/**
 * Whether the agent can run (`latestSuccessfulRevision`) and whether its current spec is healthy.
 * The controller keeps the last good revision when a later edit fails, so those differ.
 */
export type AgentRevisionState =
  | "ready"
  | "updating"
  | "updateFailed"
  | "preparing"
  | "failed"
  | "notReported";

/** Egress grant admission is reported independently and never blocks the runtime. */
const blocksRuntime = (condition: AgentCondition) => condition.type !== "EgressPoliciesApplied";

export function agentRevisionState({ resource: { metadata, status } }: Agent): AgentRevisionState {
  // Ready=False only while the golden snapshot is pending; any other False condition is a failure.
  const failed = status?.conditions?.some((condition) => condition.status === "False" && blocksRuntime(condition)
    && !(condition.type === "Ready" && condition.reason === "ActorTemplatePending"));
  const behind = (metadata.generation !== undefined && (status?.observedGeneration ?? 0) < metadata.generation)
    || (Boolean(status?.desiredRevision) && status?.desiredRevision !== status?.latestSuccessfulRevision);
  if (status?.latestSuccessfulRevision) {
    if (failed) return "updateFailed";
    return behind ? "updating" : "ready";
  }
  if (failed) return "failed";
  return status?.desiredRevision || behind ? "preparing" : "notReported";
}

/** How long a new Agent may go unreported before polling stops; an unwatched controller never will. */
const NOT_REPORTED_GRACE_MS = 2 * 60 * 1000;

/** Whether the controller is still working toward a revision, so the status will change on its own. */
export function isAgentSettling(agent: Agent): boolean {
  const state = agentRevisionState(agent);
  if (state === "notReported") {
    const created = Date.parse(agent.resource.metadata.creationTimestamp ?? "");
    return !Number.isNaN(created) && Date.now() - created < NOT_REPORTED_GRACE_MS;
  }
  return state === "preparing" || state === "updating";
}

/** A conversation starts from the last successful revision, even while a newer one is failing. */
export function isAgentRunnable(agent: Agent): boolean {
  return Boolean(agent.resource.status?.latestSuccessfulRevision);
}

export function agentNotReadyReason({ resource: { status } }: Agent): string | undefined {
  const failing = status?.conditions?.find((condition) => condition.status === "False" && blocksRuntime(condition));
  return failing?.message ?? failing?.reason;
}

/**
 * Why the latest change to a runnable agent failed, in the controller's words. Nothing is
 * blocked, since conversations keep the last good revision, so this is the only place the
 * failure shows up.
 */
export function agentUpdateFailedReason(agent: Agent): string | undefined {
  if (agentRevisionState(agent) !== "updateFailed") return undefined;
  return agentNotReadyReason(agent) ?? "The latest change failed.";
}

export function newConversationBlockedReason(agent: Agent): string | undefined {
  if (isAgentRunnable(agent)) return undefined;
  const state = agentRevisionState(agent);
  return agentNotReadyReason(agent) ?? (state === "preparing"
    ? "The controller is still preparing a revision for this agent. Conversations can start once one has succeeded."
    : "The controller has not reported a revision for this agent yet, so there is nothing to start a conversation from.");
}

/** `namespace/name` → `name`. */
export function bareName(ref: string): string {
  return ref.slice(ref.lastIndexOf("/") + 1);
}

/** The shared template's name, or undefined when the template is inline. */
export function templateRefName(agent: Agent): string | undefined {
  return agent.resource.spec.template.ref?.name;
}

/** The platform-managed Harness selected by this Agent. */
export function harnessRefName(agent: Agent): string {
  return agent.resource.spec.harnessRef.name;
}

/** The inline template's description, or the referenced one's from the Agent's namespace. */
export function agentDescription(agent: Agent, templates: readonly AgentTemplate[] = []): string | undefined {
  const { spec } = agent.resource;
  if (spec.template.inline) return spec.template.inline.description || undefined;
  const refName = spec.template.ref?.name;
  if (!refName) return undefined;
  return templates.find((entry) => entry.namespace === agent.namespace && entry.name === refName)
    ?.description || undefined;
}
