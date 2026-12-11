import {
  destinationProblems,
  specProblems,
  type EgressDestination,
  type EgressPolicy,
  type EgressPolicyResource,
} from "@/api/domain/egressPolicies";
import { KAGENT_API_VERSION } from "@/api/grpc/wire";
import { DEFAULT_NAMESPACE, isValidResourceName } from "@/components/common/resourceName";
import type { FieldIssue } from "@/components/form/useSubmitValidation";
import { egressCopy } from "./egressPolicyCopy";

export type AuthChoice = "none" | "secret" | "actorJwt" | "credentialProvider";

/** One destination as the form edits it: every field a string, auth as a choice. */
export interface DestinationDraft {
  id: number;
  origin: string;
  auth: AuthChoice;
  header: string;
  prefix: string;
  secretName: string;
  secretKey: string;
  audiences: string[];
  expirationSeconds: string;
  providerName: string;
  providerPath: string;
}

export interface EgressPolicyDraft {
  name: string;
  namespace: string;
  destinations: DestinationDraft[];
}

let nextId = 1;

export function emptyDestination(): DestinationDraft {
  return {
    id: nextId++,
    origin: "",
    auth: "none",
    header: "",
    prefix: "",
    secretName: "",
    secretKey: "",
    audiences: [],
    expirationSeconds: "",
    providerName: "",
    providerPath: "",
  };
}

export function emptyPolicyDraft(namespace = DEFAULT_NAMESPACE): EgressPolicyDraft {
  return { name: "", namespace, destinations: [emptyDestination()] };
}

export function draftFromPolicy(policy: EgressPolicy): EgressPolicyDraft {
  return {
    name: policy.name,
    namespace: policy.namespace,
    destinations: policy.resource.spec.destinations.map(({ origin, authentication: auth }) => ({
      ...emptyDestination(),
      origin,
      auth: auth?.secretKeyRef
        ? "secret"
        : auth?.actorJwt
          ? "actorJwt"
          : auth?.credentialProvider
            ? "credentialProvider"
            : "none",
      header: auth?.header ?? "",
      prefix: auth?.prefix ?? "",
      secretName: auth?.secretKeyRef?.name ?? "",
      secretKey: auth?.secretKeyRef?.key ?? "",
      audiences: auth?.actorJwt?.audiences ?? [],
      expirationSeconds: auth?.actorJwt?.expirationSeconds?.toString() ?? "",
      providerName: auth?.credentialProvider?.name ?? "",
      providerPath: auth?.credentialProvider?.path ?? "",
    })),
  };
}

/** The CRD destination a draft row stands for. Origins and headers are trimmed. */
export function destinationFromDraft(row: DestinationDraft): EgressDestination {
  const origin = row.origin.trim();
  if (row.auth === "none") return { origin };
  const seconds = row.expirationSeconds.trim();
  return {
    origin,
    authentication: {
      header: row.header.trim(),
      // Omitted and empty mean the same thing to the CRD.
      ...(row.prefix ? { prefix: row.prefix } : {}),
      ...(row.auth === "secret"
        ? { secretKeyRef: { name: row.secretName.trim(), key: row.secretKey.trim() } }
        : row.auth === "credentialProvider"
          ? { credentialProvider: { name: row.providerName.trim(), path: row.providerPath.trim() } }
          : {
              actorJwt: {
                audiences: row.audiences.map((entry) => entry.trim()),
                ...(seconds ? { expirationSeconds: Number(seconds) } : {}),
              },
            }),
    },
  };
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
    spec: { destinations: draft.destinations.map(destinationFromDraft) },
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
  const spec = { destinations: draft.destinations.map(destinationFromDraft) };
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

export type DestinationField = "origin" | "auth" | "header" | "prefix" | "secretName" | "secretKey" | "audiences" | "lifetime" | "providerName" | "providerPath";

/** The key a destination field's issue is filed under. */
export const destinationFieldKey = (rowId: number, field: DestinationField) => `destination-${rowId}-${field}`;

/** Which field of a destination a problem message belongs to. */
function fieldOfProblem(problem: string, row: DestinationDraft): DestinationField {
  if (/wildcard|Actor JWT/.test(problem)) return "auth";
  if (/provider name/.test(problem)) return "providerName";
  if (/provider path/.test(problem)) return "providerPath";
  if (/header/i.test(problem)) return "header";
  if (/prefix/.test(problem)) return "prefix";
  if (/Secret name and key/.test(problem)) return row.secretName.trim() ? "secretKey" : "secretName";
  if (/audience/i.test(problem)) return "audiences";
  if (/lifetime/.test(problem)) return "lifetime";
  return "origin";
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
  const spec = { destinations: draft.destinations.map(destinationFromDraft) };
  for (const message of specProblems(spec)) issues.push({ field: "destinations", message });
  draft.destinations.forEach((row, index) => {
    for (const message of destinationProblems(spec.destinations[index])) {
      if (/Secret name and key/.test(message)) {
        if (!row.secretName.trim()) {
          issues.push({ field: destinationFieldKey(row.id, "secretName"), message: egressCopy.form.secretNameRequired });
        }
        if (!row.secretKey.trim()) {
          issues.push({ field: destinationFieldKey(row.id, "secretKey"), message: egressCopy.form.secretKeyRequired });
        }
        continue;
      }
      issues.push({ field: destinationFieldKey(row.id, fieldOfProblem(message, row)), message });
    }
  });
  return issues;
}
