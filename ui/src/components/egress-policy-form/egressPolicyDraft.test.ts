import { describe, expect, it } from "vitest";
import type { EgressPolicy } from "@/api";
import { KAGENT_API_VERSION } from "@/api/grpc/wire";
import {
  POLICY_NAME_MAX,
  draftFromPolicy,
  destinationFieldKey,
  draftFieldIssues,
  draftIssues,
  emptyDestination,
  emptyPolicyDraft,
  emptyRule,
  policyNameProblem,
  resourceFromDraft,
  ruleFieldKey,
  type DestinationDraft,
  type RuleDraft,
} from "./egressPolicyDraft";
import { egressCopy } from "./egressPolicyCopy";

const policy: EgressPolicy = {
  ref: "kagent/github",
  namespace: "kagent",
  name: "github",
  resource: {
    apiVersion: KAGENT_API_VERSION,
    kind: "EgressPolicy",
    metadata: { name: "github", namespace: "kagent", resourceVersion: "7", labels: { team: "infra" } },
    spec: {
      destinations: [
        { origin: "https://api.github.com", rules: [{ header: "Authorization", prefix: "Bearer ", secretKeyRef: { name: "gh", key: "token" } }] },
        {
          origin: "https://tools.example.com",
          rules: [
            { header: "Authorization", actorJwt: { audiences: ["tools"], expirationSeconds: 600 } },
            { header: "X-API-Key", secretKeyRef: { name: "tools", key: "key" } },
          ],
        },
        { origin: "https://*.example.org" },
        {
          origin: "https://cloud.example.com",
          rules: [
            {
              header: "Authorization",
              prefix: "Bearer ",
              tokenExchange: {
                tokenUrl: "https://sts.example.com/v1/token",
                subjectActorJwt: { audiences: ["sts"], expirationSeconds: 600 },
                audiences: ["cloud"],
                resources: ["https://cloud.example.com"],
                scopes: ["read", "write"],
                requestedTokenType: "urn:ietf:params:oauth:token-type:access_token",
                additionalParameters: [{ name: "options", value: "{}" }],
              },
            },
          ],
        },
        { origin: "https://git.example.com", rules: [{ header: "Authorization", prefix: "token ", credentialProvider: { name: "github-app.example.com", path: "my-org/token" } }] },
      ],
    },
  },
};

const rule = (patch: Partial<RuleDraft>): RuleDraft => ({ ...emptyRule(), ...patch });
const destination = (origin: string, ...rules: RuleDraft[]): DestinationDraft => ({
  ...emptyDestination(),
  origin,
  ...(rules.length ? { rules } : {}),
});

describe("egress policy draft", () => {
  it("round-trips a policy and keeps the metadata an update needs", () => {
    const resource = resourceFromDraft(draftFromPolicy(policy), policy.resource);
    expect(resource).toEqual(policy.resource);
    expect(resource.metadata.resourceVersion).toBe("7");
    expect(resource.metadata.labels).toEqual({ team: "infra" });
  });

  it("carries TLS passthrough through an edit unchanged", () => {
    const tlsPassthrough = [{ hostnames: ["cache.example.com", "*.example.net"], ports: { numbers: [443, 8443] } }];
    const mixed: EgressPolicy = { ...policy, resource: { ...policy.resource, spec: { ...policy.resource.spec, tlsPassthrough } } };
    const draft = draftFromPolicy(mixed);
    draft.destinations = draft.destinations.slice(0, 1);
    expect(resourceFromDraft(draft, mixed.resource).spec).toEqual({
      destinations: mixed.resource.spec.destinations.slice(0, 1),
      tlsPassthrough,
    });
  });

  it("opens a policy that only passes TLS through with no destination row and nothing to fix", () => {
    const tlsPassthrough = [{ hostnames: ["cache.example.com"], ports: { numbers: [443] } }];
    const only: EgressPolicy = { ...policy, resource: { ...policy.resource, spec: { destinations: [], tlsPassthrough } } };
    const draft = draftFromPolicy(only);
    expect(draft.destinations).toEqual([]);
    expect(draftIssues(draft).count).toBe(0);
    expect(draftFieldIssues(draft)).toEqual([]);
    expect(resourceFromDraft(draft, only.resource).spec).toEqual({ destinations: [], tlsPassthrough });
  });

  it("counts each passed-through hostname and port towards the destination limit", () => {
    const draft = draftFromPolicy(policy);
    draft.tlsPassthrough = [{ hostnames: Array.from({ length: 31 }, (_, n) => `h${n}.example.com`), ports: { numbers: [443, 8443] } }];
    expect(draftIssues(draft).policy).not.toEqual([]);
    expect(draftFieldIssues(draft).map((issue) => issue.field)).toEqual(["destinations"]);
  });

  it("drops an empty prefix and switches credential sources cleanly", () => {
    const draft = emptyPolicyDraft("kagent");
    draft.name = "new";
    draft.destinations = [
      destination(" https://api.example.com ", rule({ auth: "secret", header: "X-API-Key", secretName: "s", secretKey: "k", audiences: ["left-over"] })),
    ];
    expect(resourceFromDraft(draft).spec.destinations).toEqual([
      { origin: "https://api.example.com", rules: [{ header: "X-API-Key", secretKeyRef: { name: "s", key: "k" } }] },
    ]);
  });

  it("writes rules in card order and leaves out cards set to None", () => {
    const draft = draftFromPolicy(policy);
    draft.destinations[0].rules.push(rule({ auth: "none", header: "ignored" }));
    draft.destinations[2].rules = [rule({ auth: "none" })];
    const [github, tools, wildcard] = resourceFromDraft(draft, policy.resource).spec.destinations;
    expect(github.rules).toHaveLength(1);
    expect(tools.rules?.map((entry) => entry.header)).toEqual(["Authorization", "X-API-Key"]);
    expect(wildcard).toEqual({ origin: "https://*.example.org" });
  });

  it("loads the deprecated authentication as the first rule and saves it as rules", () => {
    const legacy: EgressPolicy = {
      ...policy,
      resource: {
        ...policy.resource,
        spec: { destinations: [{ origin: "https://api.github.com", authentication: { header: "Authorization", secretKeyRef: { name: "gh", key: "token" } } }] },
      },
    };
    const draft = draftFromPolicy(legacy);
    expect(draft.destinations[0].rules.map((entry) => entry.auth)).toEqual(["secret"]);
    expect(resourceFromDraft(draft, legacy.resource).spec.destinations).toEqual([
      { origin: "https://api.github.com", rules: [{ header: "Authorization", secretKeyRef: { name: "gh", key: "token" } }] },
    ]);
  });

  it("keeps a credential provider set through the deprecated authentication", () => {
    const authentication = { header: "Authorization", credentialProvider: { name: "github-app.example.com", path: "my-org/token" } };
    const legacy: EgressPolicy = {
      ...policy,
      resource: { ...policy.resource, spec: { destinations: [{ origin: "https://git.example.com", authentication }] } },
    };
    const draft = draftFromPolicy(legacy);
    expect(draft.destinations[0].rules.map((entry) => entry.auth)).toEqual(["credentialProvider"]);
    expect(resourceFromDraft(draft, legacy.resource).spec.destinations).toEqual([{ origin: "https://git.example.com", rules: [authentication] }]);
  });

  it("files credential provider problems under the rule's own fields", () => {
    const draft = emptyPolicyDraft("kagent");
    const bad = rule({ auth: "credentialProvider", header: "Authorization", providerName: "k8s.io", providerPath: "../other" });
    const row = destination("https://git.example.com", bad);
    draft.name = "new";
    draft.destinations = [row];
    expect(draftFieldIssues(draft).map((issue) => issue.field)).toEqual([
      ruleFieldKey(row.id, bad.id, "providerName"),
      ruleFieldKey(row.id, bad.id, "providerPath"),
    ]);
  });

  it("opens a destination without rules on one empty card", () => {
    const draft = draftFromPolicy(policy);
    expect(draft.destinations[2].rules.map((entry) => entry.auth)).toEqual(["none"]);
  });

  it("reports problems per destination and for the policy", () => {
    const draft = emptyPolicyDraft("kagent");
    draft.destinations = [destination("https://*.example.com", rule({ auth: "secret", header: "Cookie", secretName: "s", secretKey: "k" }))];
    const issues = draftIssues(draft);
    expect(issues.policy).toEqual(["Enter a name."]);
    expect(issues.destinations[draft.destinations[0].id]).toEqual([
      "A wildcard origin can't have rules.",
      "The Cookie header can't carry a credential.",
    ]);
  });

  it("accepts a dotted name on edit and sends it back unchanged", () => {
    const dotted: EgressPolicy = {
      ...policy,
      ref: "kagent/api.github.com",
      name: "api.github.com",
      resource: { ...policy.resource, metadata: { ...policy.resource.metadata, name: "api.github.com" } },
    };
    const draft = draftFromPolicy(dotted);
    expect(draftIssues(draft).count).toBe(0);
    expect(resourceFromDraft(draft, dotted.resource)).toEqual(dotted.resource);
  });

  it("refuses a namespace that is not a single DNS label", () => {
    const draft = emptyPolicyDraft("team.a");
    draft.name = "github";
    draft.destinations = [destination("https://api.github.com")];
    expect(draftIssues(draft).policy).toEqual([egressCopy.form.namespaceInvalid]);
  });
});

describe("policyNameProblem", () => {
  it.each([
    ["a single label", "github"],
    ["dotted labels", "api.github.com"],
    ["hyphens inside labels", "my-team.api-v2"],
    ["the length limit", "a".repeat(POLICY_NAME_MAX)],
  ])("accepts %s", (_case, name) => {
    expect(policyNameProblem(name)).toBeUndefined();
  });

  it.each([
    ["consecutive dots", "api..github"],
    ["a leading dot", ".github"],
    ["a trailing dot", "github."],
    ["a leading hyphen", "-github"],
    ["a trailing hyphen", "github-"],
    ["a hyphen at a dot", "api-.github"],
    ["uppercase", "GitHub"],
  ])("refuses %s", (_case, name) => {
    expect(policyNameProblem(name)).toBe(egressCopy.form.nameInvalid);
  });

  it("refuses a name past the length limit", () => {
    expect(policyNameProblem("a".repeat(POLICY_NAME_MAX + 1))).toBe(egressCopy.form.nameTooLong(POLICY_NAME_MAX));
  });

  it("asks for a name when it is blank", () => {
    expect(policyNameProblem("  ")).toBe(egressCopy.form.nameRequired);
  });

  it("files each problem under the field that shows it", () => {
    const draft = emptyPolicyDraft("kagent");
    draft.name = "x";
    const card = rule({ auth: "secret", prefix: "a\u0001" });
    const row = destination("https://a.example.com", card);
    draft.destinations = [row];
    const fields = draftFieldIssues(draft).map((issue) => issue.field);
    expect(fields).toEqual([
      ruleFieldKey(row.id, card.id, "header"),
      ruleFieldKey(row.id, card.id, "prefix"),
      ruleFieldKey(row.id, card.id, "secretName"),
      ruleFieldKey(row.id, card.id, "secretKey"),
    ]);
    expect(draftFieldIssues({ ...draft, name: "", namespace: "" }).map((issue) => issue.field).slice(0, 2)).toEqual([
      "name",
      "namespace",
    ]);
  });
});

describe("rule issues", () => {
  const draftWith = (row: DestinationDraft) => ({ ...emptyPolicyDraft("kagent"), name: "x", destinations: [row] });
  const secret = (header: string) => rule({ auth: "secret", header, secretName: "s", secretKey: "k" });

  it("files a repeated header, ignoring case, under the later rule only", () => {
    const first = secret("Authorization");
    const second = secret("authorization");
    const row = destination("https://a.example.com", first, second);
    expect(draftFieldIssues(draftWith(row))).toEqual([
      { field: ruleFieldKey(row.id, second.id, "header"), message: "Another rule already sets the authorization header." },
    ]);
  });

  it("files a wildcard origin's rules under the rule list, not a card", () => {
    const row = destination("https://*.example.com", secret("Authorization"));
    expect(draftFieldIssues(draftWith(row))).toEqual([
      { field: destinationFieldKey(row.id, "rules"), message: "A wildcard origin can't have rules." },
    ]);
  });

  it("files each card's own problems under that card", () => {
    const good = secret("Authorization");
    const bad = rule({ auth: "actorJwt", header: "X-Token", audiences: [] });
    const row = destination("https://a.example.com", good, bad);
    expect(draftFieldIssues(draftWith(row))).toEqual([
      { field: ruleFieldKey(row.id, bad.id, "audiences"), message: "Add at least one audience." },
    ]);
  });

  it("files a token exchange's problems under the field that fixes each", () => {
    const bad = rule({
      auth: "tokenExchange",
      header: "Authorization",
      tokenUrl: "http://sts.example.com/token?x=1",
      audiences: [],
      resources: ["not a uri"],
      scopes: ["a\"b"],
      additionalParameters: [{ name: "scope", value: "read" }],
    });
    const row = destination("https://a.example.com", bad);
    expect(draftFieldIssues(draftWith(row))).toEqual([
      { field: ruleFieldKey(row.id, bad.id, "tokenUrl"), message: "The token URL must start with https:// and have no query or fragment." },
      { field: ruleFieldKey(row.id, bad.id, "audiences"), message: "Add at least one audience." },
      { field: ruleFieldKey(row.id, bad.id, "resources"), message: "Each resource must be an absolute URI without a fragment." },
      { field: ruleFieldKey(row.id, bad.id, "scopes"), message: "A scope can't have spaces, quotes or backslashes." },
      { field: ruleFieldKey(row.id, bad.id, "auth"), message: "The scope parameter is set by its own field." },
    ]);
  });

  it("writes a token exchange with only the fields that are set", () => {
    const card = rule({ auth: "tokenExchange", header: "Authorization", tokenUrl: " https://sts.example.com/token ", audiences: ["sts"] });
    const draft = draftWith(destination("https://a.example.com", card));
    expect(draftFieldIssues(draft)).toEqual([]);
    expect(resourceFromDraft(draft).spec.destinations[0].rules).toEqual([
      { header: "Authorization", tokenExchange: { tokenUrl: "https://sts.example.com/token", subjectActorJwt: { audiences: ["sts"] } } },
    ]);
  });

  it("refuses more rules than the CRD allows", () => {
    const row = destination("https://a.example.com", ...Array.from({ length: 17 }, (_, n) => secret(`X-Key-${n}`)));
    expect(draftFieldIssues(draftWith(row))).toEqual([
      { field: destinationFieldKey(row.id, "rules"), message: "Use at most 16 rules." },
    ]);
  });
});
