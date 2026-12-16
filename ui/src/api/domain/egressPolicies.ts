/** `EgressPolicy`, field for field with `go/api/v1alpha3/egresspolicy_types.go`. */
import type { ActorJWT, ResourceMetadata, SecretKeySelector } from "./common";
import type { Agent, AgentCondition, EgressPolicyRef } from "./agents";
import type { SandboxTemplate } from "./sandboxTemplates";

/** One credential of an external credential provider. The policy's namespace always precedes `path`. */
export interface EgressCredentialProvider {
  name: string;
  path: string;
}

/** Exactly one of `secretKeyRef`, `actorJwt` or `credentialProvider`. */
export interface EgressRule {
  header: string;
  prefix?: string;
  secretKeyRef?: SecretKeySelector;
  actorJwt?: ActorJWT;
  credentialProvider?: EgressCredentialProvider;
}

export interface EgressDestination {
  origin: string;
  /** Deprecated in favour of `rules`; mutually exclusive with it. Read, never written. */
  authentication?: EgressRule;
  /** One credential per header, headers unique ignoring case. */
  rules?: EgressRule[];
}

/** TLS the gateway forwards without decrypting, to every hostname on every port. Wildcards as in an origin. */
export interface EgressTLSPassthrough {
  hostnames: string[];
  ports: { numbers: number[] };
}

export interface EgressPolicySpec {
  /** Optional in the CRD; read as an empty list. */
  destinations: EgressDestination[];
  tlsPassthrough?: EgressTLSPassthrough[];
}

export interface EgressPolicyResource {
  apiVersion?: string;
  kind?: string;
  metadata: ResourceMetadata;
  spec: EgressPolicySpec;
}

export interface EgressPolicy {
  /** `namespace/name`. */
  ref: string;
  namespace: string;
  name: string;
  resource: EgressPolicyResource;
}

// region CRD rules

/** The CRD's limits, so the form and the server agree. */
export const EGRESS_LIMITS = {
  destinations: 64,
  rules: 16,
  originLength: 270,
  headerLength: 256,
  prefixLength: 256,
  audiences: 16,
  audienceLength: 512,
  minExpirationSeconds: 300,
  maxExpirationSeconds: 3600,
  providerNameLength: 253,
  providerPathLength: 512,
} as const;

const LABEL = "[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?";
const PORT = "(:([1-9][0-9]{0,3}|[1-5][0-9]{4}|6[0-4][0-9]{3}|65[0-4][0-9]{2}|655[0-2][0-9]|6553[0-5]))?";
/** The `origin` pattern from the CRD, verbatim. */
export const EGRESS_ORIGIN = new RegExp(
  `^https?://(\\*\\.(${LABEL}\\.)+|(${LABEL}\\.)*)[a-z]([-a-z0-9]{0,61}[a-z0-9])?${PORT}$`,
);
/** The `credentialProvider.name` and `credentialProvider.path` patterns from the CRD, verbatim. */
const PROVIDER_NAME = new RegExp(`^${LABEL}(\\.${LABEL})*$`);
const PROVIDER_PATH = /^[A-Za-z0-9][A-Za-z0-9._-]*(\/[A-Za-z0-9][A-Za-z0-9._-]*)*$/;
/** Provider names the CRD keeps for Kubernetes Secrets and for kagent. */
export const isReservedCredentialProvider = (name: string) =>
  name === "k8s.io" || name === "kagent.dev" || name.endsWith(".kagent.dev");
const HEADER_TOKEN = /^[!#$%&'*+.^_|~0-9A-Za-z-]+$/;
// Tab is allowed; every other control character is not.
// eslint-disable-next-line no-control-regex
const PREFIX_TEXT = /^[^\x00-\x08\x0a-\x1f\x7f]*$/;

/** Headers the CRD refuses to carry a credential in, compared case-insensitively. */
export const BLOCKED_EGRESS_HEADERS = [
  "host",
  "connection",
  "content-length",
  "transfer-encoding",
  "te",
  "trailer",
  "upgrade",
  "keep-alive",
  "proxy-authorization",
  "proxy-authenticate",
  "cookie",
] as const;

/** The runtime control-plane audience, reserved by the CRD. */
export const RESERVED_AUDIENCE = "kagent-runtime";

export const isWildcardOrigin = (origin: string) => origin.includes("*");

/** The credentials a destination sets: its rules, or the deprecated single authentication. */
export function destinationRules(destination: EgressDestination): EgressRule[] {
  return destination.rules ?? (destination.authentication ? [destination.authentication] : []);
}

/** Why one destination would be rejected, in the order a reader fixes them. */
export function destinationProblems(destination: EgressDestination): string[] {
  const rules = destinationRules(destination);
  return [
    ...originProblems(destination.origin),
    ...ruleListProblems(destination),
    ...rules.flatMap((_, index) => ruleProblemsAt(rules, index)),
  ];
}

export function originProblems(origin: string): string[] {
  if (!origin) return ["Enter an origin."];
  if (origin.length > EGRESS_LIMITS.originLength || !EGRESS_ORIGIN.test(origin)) {
    return ["Use a scheme and host, like https://api.example.com. No path, IP or user."];
  }
  return [];
}

/** Problems with a destination's rules as a whole, rather than with any one rule. */
export function ruleListProblems(destination: EgressDestination): string[] {
  const problems: string[] = [];
  const { origin, authentication, rules } = destination;
  if (authentication && rules) problems.push("Use rules or authentication, not both.");
  if (rules?.length === 0) problems.push("Add at least one rule.");
  if (rules && rules.length > EGRESS_LIMITS.rules) problems.push(`Use at most ${EGRESS_LIMITS.rules} rules.`);
  if (destinationRules(destination).length > 0 && isWildcardOrigin(origin)) {
    problems.push("A wildcard origin can't have rules.");
  }
  return problems;
}

/** Why the rule at `index` would be rejected, including a header an earlier rule already sets. */
export function ruleProblemsAt(rules: readonly EgressRule[], index: number): string[] {
  const problems = ruleProblems(rules[index]);
  const header = rules[index].header.toLowerCase();
  if (header && rules.slice(0, index).some((rule) => rule.header.toLowerCase() === header)) {
    problems.push(`Another rule already sets the ${rules[index].header} header.`);
  }
  return problems;
}

/** Why one rule would be rejected on its own. */
export function ruleProblems(rule: EgressRule): string[] {
  const problems: string[] = [];
  const { header, prefix, secretKeyRef, actorJwt, credentialProvider } = rule;
  if (!header) problems.push("Enter a header name.");
  else if (header.length > EGRESS_LIMITS.headerLength || !HEADER_TOKEN.test(header)) {
    problems.push("The header name has characters that aren't allowed.");
  } else if ((BLOCKED_EGRESS_HEADERS as readonly string[]).includes(header.toLowerCase())) {
    problems.push(`The ${header} header can't carry a credential.`);
  }
  if (prefix !== undefined && (prefix.length > EGRESS_LIMITS.prefixLength || !PREFIX_TEXT.test(prefix))) {
    problems.push("The prefix is too long or has control characters.");
  }
  if (Number(Boolean(secretKeyRef)) + Number(Boolean(actorJwt)) + Number(Boolean(credentialProvider)) !== 1) {
    problems.push("Choose a Secret key, an Actor JWT or a credential provider.");
  }
  if (secretKeyRef && (!secretKeyRef.name || !secretKeyRef.key)) {
    problems.push("Enter the Secret name and key.");
  }
  if (secretKeyRef?.optional) problems.push("The Secret key can't be optional.");
  if (actorJwt) problems.push(...actorJwtProblems(actorJwt));
  if (credentialProvider) problems.push(...credentialProviderProblems(credentialProvider));
  return problems;
}

function credentialProviderProblems({ name, path }: EgressCredentialProvider): string[] {
  const problems: string[] = [];
  if (!name) problems.push("Enter the provider name.");
  else if (name.length > EGRESS_LIMITS.providerNameLength || !PROVIDER_NAME.test(name)) {
    problems.push("The provider name must be a lowercase DNS name, like vault.example.com.");
  } else if (isReservedCredentialProvider(name)) {
    problems.push("This provider name is reserved.");
  }
  if (!path) problems.push("Enter the provider path.");
  else if (path.length > EGRESS_LIMITS.providerPathLength || !PROVIDER_PATH.test(path)) {
    problems.push("The provider path uses letters, numbers, dots, hyphens and underscores, in parts split by a slash.");
  }
  return problems;
}

function actorJwtProblems({ audiences, expirationSeconds }: ActorJWT): string[] {
  const problems: string[] = [];
  if (audiences.length === 0) problems.push("Add at least one audience.");
  if (audiences.length > EGRESS_LIMITS.audiences) problems.push(`Use at most ${EGRESS_LIMITS.audiences} audiences.`);
  if (audiences.some((entry) => !entry || entry.length > EGRESS_LIMITS.audienceLength)) {
    problems.push(`Each audience needs 1 to ${EGRESS_LIMITS.audienceLength} characters.`);
  }
  if (new Set(audiences).size !== audiences.length) problems.push("Each audience must be different.");
  if (audiences.includes(RESERVED_AUDIENCE)) problems.push(`The ${RESERVED_AUDIENCE} audience is reserved.`);
  if (
    expirationSeconds !== undefined &&
    (!Number.isInteger(expirationSeconds) ||
      expirationSeconds < EGRESS_LIMITS.minExpirationSeconds ||
      expirationSeconds > EGRESS_LIMITS.maxExpirationSeconds)
  ) {
    problems.push(
      `Token lifetime must be ${EGRESS_LIMITS.minExpirationSeconds} to ${EGRESS_LIMITS.maxExpirationSeconds} seconds.`,
    );
  }
  return problems;
}

/** The hostname and port pairs a spec passes through, each of which counts as a destination. */
export function passthroughGrants(spec: Pick<EgressPolicySpec, "tlsPassthrough">): number {
  return (spec.tlsPassthrough ?? []).reduce((sum, entry) => sum + entry.hostnames.length * entry.ports.numbers.length, 0);
}

/** Spec-level problems: the destination count and duplicate origins. */
export function specProblems(spec: EgressPolicySpec): string[] {
  const problems: string[] = [];
  const grants = spec.destinations.length + passthroughGrants(spec);
  if (grants === 0) problems.push("Add at least one destination.");
  if (grants > EGRESS_LIMITS.destinations) {
    problems.push(`Use at most ${EGRESS_LIMITS.destinations} destinations.`);
  }
  const origins = spec.destinations.map((entry) => entry.origin).filter(Boolean);
  const repeated = origins.find((origin, index) => origins.indexOf(origin) !== index);
  if (repeated) problems.push(`${repeated} is listed twice.`);
  return problems;
}

// region Reading a policy

export type CredentialSource = "secret" | "actorJwt" | "credentialProvider";

export function credentialSource(rule: EgressRule): CredentialSource | undefined {
  if (rule.secretKeyRef) return "secret";
  if (rule.actorJwt) return "actorJwt";
  if (rule.credentialProvider) return "credentialProvider";
  return undefined;
}

/** The credential sources a policy uses, in a fixed order. */
export function credentialSources(policy: EgressPolicy): CredentialSource[] {
  const used = new Set(policy.resource.spec.destinations.flatMap(destinationRules).map(credentialSource));
  return (["secret", "actorJwt", "credentialProvider"] as const).filter((source) => used.has(source));
}

// region Used by

export type EgressUserKind = "Agent" | "SandboxTemplate";
export type EgressAppliedState = "applied" | "notApplied" | "notReported";

export interface EgressPolicyUser {
  kind: EgressUserKind;
  namespace: string;
  name: string;
  applied: EgressAppliedState;
  /** The condition's reason and message, when it is not applied. */
  detail?: string;
}

export const EGRESS_POLICIES_APPLIED = "EgressPoliciesApplied";
const EGRESS_GRANT_CONFLICT = "EgressGrantConflict";

// The controller prefixes each issue with `<namespace>/<name>: ` and joins issues with "; ".
const POLICY_ISSUE = /(?:^|; )[a-z0-9.-]+\/[a-z0-9.-]+: /;

/**
 * Reads one policy's share of the `EgressPoliciesApplied` condition, which covers all of an owner's policies.
 * A conflict holds back every grant, and an issue naming no policy cannot be attributed, so both count against this one.
 * A condition recorded for an older `generation` has not evaluated the current refs, so it is not reported yet.
 */
export function appliedState(
  conditions: readonly AgentCondition[] | undefined,
  policy: { namespace: string; name: string },
  generation?: number,
): { applied: EgressAppliedState; detail?: string } {
  const condition = conditions?.find((entry) => entry.type === EGRESS_POLICIES_APPLIED);
  if (!condition) return { applied: "notReported" };
  const stale = generation !== undefined && condition.observedGeneration !== undefined && condition.observedGeneration < generation;
  if (stale) return { applied: "notReported" };
  if (condition.status === "True") return { applied: "applied" };
  const message = condition.message ?? "";
  const tag = `${policy.namespace}/${policy.name}: `;
  const namesThis = message.startsWith(tag) || message.includes(`; ${tag}`);
  if (condition.reason !== EGRESS_GRANT_CONFLICT && !namesThis && POLICY_ISSUE.test(message)) {
    return { applied: "applied" };
  }
  return {
    applied: "notApplied",
    detail: [condition.reason, condition.message].filter(Boolean).join(": ") || undefined,
  };
}

/** Whether a reference selects an EgressPolicy rather than another kind. */
export function isEgressPolicyRef({ group, kind }: EgressPolicyRef): boolean {
  return (group ?? "api.kagent.dev") === "api.kagent.dev" && (kind ?? "EgressPolicy") === "EgressPolicy";
}

/** Whether `refs` names the policy. Refs resolve in the owner's own namespace. */
function references(
  owner: { namespace: string; refs?: readonly EgressPolicyRef[] },
  policy: { namespace: string; name: string },
): boolean {
  return owner.namespace === policy.namespace && (owner.refs ?? []).some((ref) => ref.name === policy.name && isEgressPolicyRef(ref));
}

/** Every Agent and SandboxTemplate that references the policy, sorted by kind then name. */
export function policyUsers(
  policy: { namespace: string; name: string },
  agents: readonly Agent[],
  sandboxTemplates: readonly SandboxTemplate[],
): EgressPolicyUser[] {
  const users: EgressPolicyUser[] = [
    ...agents
      .filter((agent) => references({ namespace: agent.namespace, refs: agent.resource.spec.egressPolicyRefs }, policy))
      .map((agent) => ({
        kind: "Agent" as const,
        namespace: agent.namespace,
        name: agent.name,
        ...appliedState(agent.resource.status?.conditions, policy, agent.resource.metadata.generation),
      })),
    ...sandboxTemplates
      .filter((template) => references({ namespace: template.namespace, refs: template.resource.spec?.egressPolicyRefs }, policy))
      .map((template) => ({
        kind: "SandboxTemplate" as const,
        namespace: template.namespace,
        name: template.name,
        ...appliedState(template.resource.status?.conditions, policy, template.resource.metadata.generation),
      })),
  ];
  return users.sort((a, b) => a.kind.localeCompare(b.kind) || a.name.localeCompare(b.name));
}
