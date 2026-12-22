import {
  credentialSource,
  destinationProblems,
  destinationRules,
  originProblems,
  ruleListProblems,
  ruleProblemsAt,
  specProblems,
  type EgressRule,
  type EgressDestination,
  type EgressPolicy,
  type EgressPolicyResource,
  type EgressPolicySpec,
  type EgressTLSPassthrough,
} from "@/api/domain/egressPolicies";
import type { TokenExchangeParameter } from "@/api/domain/common";
import { KAGENT_API_VERSION } from "@/api/grpc/wire";
import { DEFAULT_NAMESPACE, isValidResourceName } from "@/components/common/resourceName";
import type { FieldIssue } from "@/components/form/useSubmitValidation";
import { egressCopy } from "./egressPolicyCopy";

export type AuthChoice = "none" | "secret" | "actorJwt" | "credentialProvider" | "tokenExchange";

/** One rule as the form edits it: every field a string, the credential as a choice. */
export interface RuleDraft {
  id: number;
  auth: AuthChoice;
  header: string;
  prefix: string;
  secretName: string;
  secretKey: string;
  /** The Actor JWT's audiences: the rule's own, or a token exchange's subject token. */
  audiences: string[];
  expirationSeconds: string;
  providerName: string;
  providerPath: string;
  tokenUrl: string;
  targetAudiences: string[];
  resources: string[];
  scopes: string[];
  requestedTokenType: string;
  /** Not editable in the form; carried so an edit does not drop them. */
  additionalParameters: TokenExchangeParameter[];
}

/** One destination as the form edits it. It always has at least one rule card; a card left on "none" sets nothing. */
export interface DestinationDraft {
  id: number;
  origin: string;
  rules: RuleDraft[];
}

export interface EgressPolicyDraft {
  name: string;
  namespace: string;
  destinations: DestinationDraft[];
  /** Loaded and saved as it is: the form shows TLS passthrough but does not edit it. */
  tlsPassthrough: EgressTLSPassthrough[];
}

// Rows and rules share one sequence, so an id never names both.
let nextId = 1;

export function emptyRule(): RuleDraft {
  return {
    id: nextId++,
    auth: "none",
    header: "",
    prefix: "",
    secretName: "",
    secretKey: "",
    audiences: [],
    expirationSeconds: "",
    providerName: "",
    providerPath: "",
    tokenUrl: "",
    targetAudiences: [],
    resources: [],
    scopes: [],
    requestedTokenType: "",
    additionalParameters: [],
  };
}

export function emptyDestination(): DestinationDraft {
  return { id: nextId++, origin: "", rules: [emptyRule()] };
}

export function emptyPolicyDraft(namespace = DEFAULT_NAMESPACE): EgressPolicyDraft {
  return { name: "", namespace, destinations: [emptyDestination()], tlsPassthrough: [] };
}

function ruleDraft(rule: EgressRule): RuleDraft {
  const exchange = rule.tokenExchange;
  const actorJwt = rule.actorJwt ?? exchange?.subjectActorJwt;
  return {
    ...emptyRule(),
    auth: credentialSource(rule) ?? "none",
    header: rule.header,
    prefix: rule.prefix ?? "",
    secretName: rule.secretKeyRef?.name ?? "",
    secretKey: rule.secretKeyRef?.key ?? "",
    audiences: actorJwt?.audiences ?? [],
    expirationSeconds: actorJwt?.expirationSeconds?.toString() ?? "",
    providerName: rule.credentialProvider?.name ?? "",
    providerPath: rule.credentialProvider?.path ?? "",
    tokenUrl: exchange?.tokenUrl ?? "",
    targetAudiences: exchange?.audiences ?? [],
    resources: exchange?.resources ?? [],
    scopes: exchange?.scopes ?? [],
    requestedTokenType: exchange?.requestedTokenType ?? "",
    additionalParameters: exchange?.additionalParameters ?? [],
  };
}

/** A policy as the form edits it. The deprecated `authentication` loads as the first rule. */
export function draftFromPolicy(policy: EgressPolicy): EgressPolicyDraft {
  return {
    name: policy.name,
    namespace: policy.namespace,
    destinations: policy.resource.spec.destinations.map((destination) => {
      const rules = destinationRules(destination);
      return { ...emptyDestination(), origin: destination.origin, rules: rules.length ? rules.map(ruleDraft) : [emptyRule()] };
    }),
    tlsPassthrough: policy.resource.spec.tlsPassthrough ?? [],
  };
}

/** The rule cards that set a credential, in order. */
export const credentialRules = (row: DestinationDraft) => row.rules.filter((rule) => rule.auth !== "none");

/** The CRD rule a credential card stands for. Headers and names are trimmed. */
export function ruleFromDraft(rule: RuleDraft): EgressRule {
  const seconds = rule.expirationSeconds.trim();
  const actorJwt = {
    audiences: rule.audiences.map((entry) => entry.trim()),
    ...(seconds ? { expirationSeconds: Number(seconds) } : {}),
  };
  const tokenType = rule.requestedTokenType.trim();
  return {
    header: rule.header.trim(),
    // Omitted and empty mean the same thing to the CRD.
    ...(rule.prefix ? { prefix: rule.prefix } : {}),
    ...(rule.auth === "secret"
      ? { secretKeyRef: { name: rule.secretName.trim(), key: rule.secretKey.trim() } }
      : rule.auth === "credentialProvider"
        ? { credentialProvider: { name: rule.providerName.trim(), path: rule.providerPath.trim() } }
        : rule.auth === "tokenExchange"
          ? {
              tokenExchange: {
                tokenUrl: rule.tokenUrl.trim(),
                subjectActorJwt: actorJwt,
                // Empty lists and an empty type are omitted, as the CRD writes them.
                ...(rule.targetAudiences.length ? { audiences: rule.targetAudiences } : {}),
                ...(rule.resources.length ? { resources: rule.resources } : {}),
                ...(rule.scopes.length ? { scopes: rule.scopes } : {}),
                ...(tokenType ? { requestedTokenType: tokenType } : {}),
                ...(rule.additionalParameters.length ? { additionalParameters: rule.additionalParameters } : {}),
              },
            }
          : { actorJwt }),
  };
}

/** The CRD destination a draft row stands for. It always writes `rules`, never the deprecated `authentication`. */
export function destinationFromDraft(row: DestinationDraft): EgressDestination {
  const origin = row.origin.trim();
  const rules = credentialRules(row).map(ruleFromDraft);
  return rules.length ? { origin, rules } : { origin };
}

/** The spec a draft stands for. `tlsPassthrough` is left out when there is none, as the API returns it. */
export function specFromDraft(draft: EgressPolicyDraft): EgressPolicySpec {
  const destinations = draft.destinations.map(destinationFromDraft);
  return draft.tlsPassthrough.length ? { destinations, tlsPassthrough: draft.tlsPassthrough } : { destinations };
}

/**
 * The resource to send. An edit keeps the loaded metadata, so `resourceVersion`
 * guards against overwriting someone else's change and the labels survive.
 */
export function resourceFromDraft(
  draft: EgressPolicyDraft,
  existing?: EgressPolicyResource,
): EgressPolicyResource {
  const name = draft.name.trim();
  const namespace = draft.namespace.trim();
  return {
    apiVersion: KAGENT_API_VERSION,
    kind: "EgressPolicy",
    metadata: { ...existing?.metadata, name, namespace },
    spec: specFromDraft(draft),
  };
}

// The proto's ResourceReference rules: a DNS-1123 subdomain name and a DNS-1123 label namespace.
const DNS_1123_SUBDOMAIN = /^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$/;
export const POLICY_NAME_MAX = 253;
const NAMESPACE_MAX = 63;

/** Why a policy name is refused, or undefined when the API would accept it. */
export function policyNameProblem(value: string): string | undefined {
  const name = value.trim();
  if (!name) return egressCopy.form.nameRequired;
  if (name.length > POLICY_NAME_MAX) return egressCopy.form.nameTooLong(POLICY_NAME_MAX);
  if (!DNS_1123_SUBDOMAIN.test(name)) return egressCopy.form.nameInvalid;
  return undefined;
}

export interface DraftIssues {
  /** Name, namespace and spec-level problems. */
  policy: string[];
  /** Problems per destination row, by row id. */
  destinations: Record<number, string[]>;
  count: number;
}

export function draftIssues(draft: EgressPolicyDraft): DraftIssues {
  const policy: string[] = [];
  const nameProblem = policyNameProblem(draft.name);
  if (nameProblem) policy.push(nameProblem);
  const namespace = draft.namespace.trim();
  if (!namespace) policy.push(egressCopy.form.namespaceRequired);
  else if (namespace.length > NAMESPACE_MAX || !isValidResourceName(namespace)) {
    policy.push(egressCopy.form.namespaceInvalid);
  }
  const spec = specFromDraft(draft);
  policy.push(...specProblems(spec));

  const destinations: Record<number, string[]> = {};
  let count = policy.length;
  draft.destinations.forEach((row, index) => {
    const problems = destinationProblems(spec.destinations[index]);
    if (problems.length > 0) {
      destinations[row.id] = problems;
      count += problems.length;
    }
  });
  return { policy, destinations, count };
}

/** A destination's own fields: its origin, and its rules as a list. */
export type DestinationField = "origin" | "rules";
/** The fields of one rule card. */
export type RuleField =
  | "auth"
  | "header"
  | "prefix"
  | "secretName"
  | "secretKey"
  | "audiences"
  | "lifetime"
  | "providerName"
  | "providerPath"
  | "tokenUrl"
  | "targetAudiences"
  | "resources"
  | "scopes"
  | "requestedTokenType";

/** The key a destination field's issue is filed under. */
export const destinationFieldKey = (rowId: number, field: DestinationField) => `destination-${rowId}-${field}`;
/** The key a rule field's issue is filed under. */
export const ruleFieldKey = (rowId: number, ruleId: number, field: RuleField) => `destination-${rowId}-rule-${ruleId}-${field}`;

/** Which field of a rule card a problem message belongs to. */
function fieldOfRuleProblem(problem: string): RuleField {
  // An additional parameter has no field of its own, so its problem shows beside the credential choice.
  if (/Actor JWT|parameter/.test(problem)) return "auth";
  if (/token URL/.test(problem)) return "tokenUrl";
  if (/target audience/.test(problem)) return "targetAudiences";
  if (/resource/.test(problem)) return "resources";
  if (/scope/.test(problem)) return "scopes";
  if (/token type/.test(problem)) return "requestedTokenType";
  if (/provider name/.test(problem)) return "providerName";
  if (/provider path/.test(problem)) return "providerPath";
  if (/header/i.test(problem)) return "header";
  if (/prefix/.test(problem)) return "prefix";
  if (/audience/i.test(problem)) return "audiences";
  if (/lifetime/.test(problem)) return "lifetime";
  return "secretName";
}

function ruleFieldIssues(row: DestinationDraft): FieldIssue[] {
  const cards = credentialRules(row);
  const rules = cards.map(ruleFromDraft);
  return cards.flatMap((card, index) =>
    ruleProblemsAt(rules, index).flatMap((message): FieldIssue[] => {
      if (!/Secret name and key/.test(message)) {
        return [{ field: ruleFieldKey(row.id, card.id, fieldOfRuleProblem(message)), message }];
      }
      // One CRD problem, but two fields to fill.
      return [
        ...(card.secretName.trim() ? [] : [{ field: ruleFieldKey(row.id, card.id, "secretName"), message: egressCopy.form.secretNameRequired }]),
        ...(card.secretKey.trim() ? [] : [{ field: ruleFieldKey(row.id, card.id, "secretKey"), message: egressCopy.form.secretKeyRequired }]),
      ];
    }),
  );
}

/** Every problem with a draft, filed under the field that shows it. */
export function draftFieldIssues(draft: EgressPolicyDraft): FieldIssue[] {
  const issues: FieldIssue[] = [];
  const nameProblem = policyNameProblem(draft.name);
  if (nameProblem) issues.push({ field: "name", message: nameProblem });
  const namespace = draft.namespace.trim();
  if (!namespace) issues.push({ field: "namespace", message: egressCopy.form.namespaceRequired });
  else if (namespace.length > NAMESPACE_MAX || !isValidResourceName(namespace)) {
    issues.push({ field: "namespace", message: egressCopy.form.namespaceInvalid });
  }
  const spec = specFromDraft(draft);
  for (const message of specProblems(spec)) issues.push({ field: "destinations", message });
  draft.destinations.forEach((row, index) => {
    const destination = spec.destinations[index];
    for (const message of originProblems(destination.origin)) {
      issues.push({ field: destinationFieldKey(row.id, "origin"), message });
    }
    for (const message of ruleListProblems(destination)) {
      issues.push({ field: destinationFieldKey(row.id, "rules"), message });
    }
    issues.push(...ruleFieldIssues(row));
  });
  return issues;
}
