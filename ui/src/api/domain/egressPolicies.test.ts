import { describe, expect, it } from "vitest";
import type { Agent } from "./agents";
import type { SandboxTemplate } from "./sandboxTemplates";
import {
  appliedState,
  credentialSources,
  destinationProblems,
  destinationRules,
  policyUsers,
  specProblems,
  type EgressRule,
  type EgressDestination,
  type EgressPolicy,
} from "./egressPolicies";

const secret = { name: "auth", key: "token" };
const bearer: EgressRule = { header: "Authorization", prefix: "Bearer ", secretKeyRef: secret };

// The same cases as `go/api/v1alpha3/egresspolicy_cel_test.go`, so the form and the CRD agree.
describe("destinationProblems", () => {
  it.each<[string, EgressDestination, boolean]>([
    ["HTTPS", { origin: "https://api.example.com" }, false],
    ["HTTP", { origin: "http://registry.example.com:8080" }, false],
    ["wildcard", { origin: "https://*.example.com" }, false],
    ["bearer", { origin: "https://api.example.com:8443", authentication: bearer }, false],
    ["API key", { origin: "https://api.example.com", authentication: { header: "X-API-Key", secretKeyRef: secret } }, false],
    ["empty prefix", { origin: "https://api.example.com", authentication: { header: "X-API-Key", prefix: "", secretKeyRef: secret } }, false],
    ["HTTP auth", { origin: "http://api.example.com", authentication: bearer }, false],
    ["actor JWT", { origin: "https://api.example.com", authentication: { header: "Authorization", actorJwt: { audiences: ["api"] } } }, false],
    ["HTTP wildcard auth", { origin: "http://*.example.com", authentication: bearer }, true],
    ["wildcard auth", { origin: "https://*.example.com", authentication: bearer }, true],
    ["empty auth", { origin: "https://api.example.com", authentication: { header: "" } }, true],
    ["missing header", { origin: "https://api.example.com", authentication: { header: "", secretKeyRef: secret } }, true],
    ["both credentials", { origin: "https://api.example.com", authentication: { ...bearer, actorJwt: { audiences: ["api"] } } }, true],
    ["credential provider", { origin: "https://api.example.com", authentication: { header: "Authorization", credentialProvider: { name: "github-app.example.com", path: "my-org/token" } } }, false],
    ["credential provider and Secret", { origin: "https://api.example.com", authentication: { header: "Authorization", secretKeyRef: secret, credentialProvider: { name: "github-app.example.com", path: "my-org/token" } } }, true],
    ["credential provider and actor JWT", { origin: "https://api.example.com", authentication: { header: "Authorization", actorJwt: { audiences: ["api"] }, credentialProvider: { name: "github-app.example.com", path: "my-org/token" } } }, true],
    ["Kubernetes Secret provider", { origin: "https://api.example.com", authentication: { header: "Authorization", credentialProvider: { name: "k8s.io", path: "default/other/secret/key" } } }, true],
    ["kagent provider", { origin: "https://api.example.com", authentication: { header: "Authorization", credentialProvider: { name: "caller-token.kagent.dev", path: "token" } } }, true],
    ["provider with a port", { origin: "https://api.example.com", authentication: { header: "Authorization", credentialProvider: { name: "github-app.example.com:8443", path: "token" } } }, true],
    ["provider without a path", { origin: "https://api.example.com", authentication: { header: "Authorization", credentialProvider: { name: "github-app.example.com", path: "" } } }, true],
    ["provider path leaving the namespace", { origin: "https://api.example.com", authentication: { header: "Authorization", credentialProvider: { name: "github-app.example.com", path: "../other/token" } } }, true],
    ["absolute provider path", { origin: "https://api.example.com", authentication: { header: "Authorization", credentialProvider: { name: "github-app.example.com", path: "/token" } } }, true],
    ["wildcard credential provider", { origin: "https://*.example.com", authentication: { header: "Authorization", credentialProvider: { name: "github-app.example.com", path: "my-org/token" } } }, true],
    ["path", { origin: "https://api.example.com/v1" }, true],
    ["userinfo", { origin: "https://user@api.example.com" }, true],
    ["query", { origin: "https://api.example.com?" }, true],
    ["IP", { origin: "https://192.0.2.1" }, true],
    ["all hosts", { origin: "https://*" }, true],
    ["top level wildcard", { origin: "https://*.com" }, true],
    ["interior wildcard", { origin: "https://api.*.com" }, true],
    ["port zero", { origin: "https://api.example.com:0" }, true],
    ["port overflow", { origin: "https://api.example.com:65536" }, true],
  ])("%s", (_name, destination, reject) => {
    expect(destinationProblems(destination).length > 0).toBe(reject);
  });

  it.each(["Host", "cOnNeCtIoN", "Content-Length", "Transfer-Encoding", "Cookie", "Proxy-Authorization", "X-Key\r\nInjected"])(
    "refuses the %j header",
    (header) => {
      expect(destinationProblems({ origin: "https://api.example.com", authentication: { header, secretKeyRef: secret } })).not.toEqual([]);
    },
  );

  it.each(["Bearer\r", "Bearer\n", "\x00", "\x08", "\x0b", "\x1f", "\x7f", "x".repeat(257)])("refuses the prefix %j", (prefix) => {
    expect(destinationProblems({ origin: "https://api.example.com", authentication: { ...bearer, prefix } })).not.toEqual([]);
  });

  it("allows a tab in the prefix", () => {
    expect(destinationProblems({ origin: "https://api.example.com", authentication: { ...bearer, prefix: "Bearer\t" } })).toEqual([]);
  });

  it.each([{ name: "", key: "token" }, { name: "auth", key: "" }, { name: "auth", key: "token", optional: true }])(
    "refuses the Secret key %j",
    (secretKeyRef) => {
      expect(destinationProblems({ origin: "https://api.example.com", authentication: { header: "Authorization", secretKeyRef } })).not.toEqual([]);
    },
  );

  it.each([
    ["no audiences", { audiences: [] }],
    ["the reserved audience", { audiences: ["kagent-runtime"] }],
    ["a repeated audience", { audiences: ["api", "api"] }],
    ["a short lifetime", { audiences: ["api"], expirationSeconds: 299 }],
    ["a long lifetime", { audiences: ["api"], expirationSeconds: 3601 }],
  ])("refuses an Actor JWT with %s", (_name, actorJwt) => {
    expect(destinationProblems({ origin: "https://api.example.com", authentication: { header: "Authorization", actorJwt } })).not.toEqual([]);
  });
});

// The rules cases from `TestEgressPolicyCEL` in `go/api/v1alpha3/egresspolicy_cel_test.go`.
describe("destinationProblems with rules", () => {
  const apiKey: EgressRule = { header: "X-API-Key", secretKeyRef: secret };
  const origin = "https://api.example.com";
  const tooMany = Array.from({ length: 17 }, (_, n) => ({ header: `X-Key-${n}`, secretKeyRef: secret }));

  it.each<[string, EgressDestination, boolean]>([
    ["multiple headers", { origin, rules: [bearer, apiKey] }, false],
    ["single-entry list", { origin, rules: [apiKey] }, false],
    ["sixteen rules", { origin, rules: tooMany.slice(0, 16) }, false],
    ["duplicate header ignoring case", { origin, rules: [bearer, { header: "authorization", secretKeyRef: secret }] }, true],
    ["wildcard rules", { origin: "https://*.example.com", rules: [apiKey] }, true],
    ["both auth fields", { origin, authentication: bearer, rules: [apiKey] }, true],
    ["too many rules", { origin, rules: tooMany }, true],
    ["protected header in list", { origin, rules: [apiKey, { header: "Host", secretKeyRef: secret }] }, true],
    ["two credentials in one entry", { origin, rules: [{ ...apiKey, actorJwt: { audiences: ["service"] } }] }, true],
    ["a token exchange", { origin, rules: [{ header: "Authorization", tokenExchange: { tokenUrl: "https://sts.example.com/token", subjectActorJwt: { audiences: ["sts"] } } }] }, false],
    ["a token exchange beside an Actor JWT", { origin, rules: [{ header: "Authorization", actorJwt: { audiences: ["api"] }, tokenExchange: { tokenUrl: "https://sts.example.com/token", subjectActorJwt: { audiences: ["sts"] } } }] }, true],
    ["a token exchange over plain HTTP", { origin, rules: [{ header: "Authorization", tokenExchange: { tokenUrl: "http://sts.example.com/token", subjectActorJwt: { audiences: ["sts"] } } }] }, true],
    ["a token exchange whose subject uses the reserved audience", { origin, rules: [{ header: "Authorization", tokenExchange: { tokenUrl: "https://sts.example.com/token", subjectActorJwt: { audiences: ["kagent-runtime"] } } }] }, true],
    ["empty list", { origin, rules: [] }, true],
  ])("%s", (_name, destination, reject) => {
    expect(destinationProblems(destination).length > 0).toBe(reject);
  });

  it("names the repeated header once, on the rule that repeats it", () => {
    expect(destinationProblems({ origin, rules: [bearer, apiKey, { header: "x-api-key", actorJwt: { audiences: ["api"] } }] })).toEqual([
      "Another rule already sets the x-api-key header.",
    ]);
  });
});

describe("destinationRules", () => {
  it("reads rules, then the deprecated authentication, then nothing", () => {
    expect(destinationRules({ origin: "https://a.example.com", rules: [bearer] })).toEqual([bearer]);
    expect(destinationRules({ origin: "https://a.example.com", authentication: bearer })).toEqual([bearer]);
    expect(destinationRules({ origin: "https://a.example.com" })).toEqual([]);
  });
});

describe("credentialSources", () => {
  it("counts every rule of every destination, legacy authentication included", () => {
    const policy = (destinations: EgressDestination[]): EgressPolicy => ({
      ref: "kagent/p",
      namespace: "kagent",
      name: "p",
      resource: { metadata: { name: "p", namespace: "kagent" }, spec: { destinations } },
    });
    expect(credentialSources(policy([{ origin: "https://a.example.com", rules: [{ header: "A", actorJwt: { audiences: ["a"] } }, bearer] }]))).toEqual([
      "secret",
      "actorJwt",
    ]);
    expect(credentialSources(policy([{ origin: "https://a.example.com", authentication: bearer }]))).toEqual(["secret"]);
    expect(credentialSources(policy([{ origin: "https://a.example.com" }]))).toEqual([]);
  });
});

describe("specProblems", () => {
  it("needs between 1 and 64 destinations with distinct origins", () => {
    const origin = (n: number) => ({ origin: `https://h${n}.example.com` });
    expect(specProblems({ destinations: [] })).not.toEqual([]);
    expect(specProblems({ destinations: Array.from({ length: 64 }, (_, n) => origin(n)) })).toEqual([]);
    expect(specProblems({ destinations: Array.from({ length: 65 }, (_, n) => origin(n)) })).not.toEqual([]);
    expect(specProblems({ destinations: [origin(1), origin(1)] })).toEqual(["https://h1.example.com is listed twice."]);
  });

  it("counts each passed-through hostname and port as a destination", () => {
    const origin = (n: number) => ({ origin: `https://h${n}.example.com` });
    const entry = (hosts: number, ports: number) => ({
      hostnames: Array.from({ length: hosts }, (_, n) => `t${n}.example.com`),
      ports: { numbers: Array.from({ length: ports }, (_, n) => 8000 + n) },
    });
    expect(specProblems({ destinations: [], tlsPassthrough: [entry(1, 1)] })).toEqual([]);
    expect(specProblems({ destinations: [], tlsPassthrough: [] })).not.toEqual([]);
    const sixty = Array.from({ length: 60 }, (_, n) => origin(n));
    expect(specProblems({ destinations: sixty, tlsPassthrough: [entry(2, 2)] })).toEqual([]);
    expect(specProblems({ destinations: sixty, tlsPassthrough: [entry(2, 2), entry(1, 1)] })).not.toEqual([]);
  });
});

describe("policyUsers", () => {
  const agent = (namespace: string, name: string, refs: string[], conditions?: Agent["resource"]["status"]): Agent => ({
    ref: `${namespace}/${name}`,
    namespace,
    name,
    resource: {
      metadata: { name, namespace },
      spec: { template: { ref: { name: "t" } }, harnessRef: { name: "h" }, egressPolicyRefs: refs.map((ref) => ({ name: ref })) },
      status: conditions,
    },
  });
  const sandbox = (namespace: string, name: string, refs: string[] | undefined): SandboxTemplate => ({
    ref: `${namespace}/${name}`,
    namespace,
    name,
    resource: { metadata: { name, namespace }, spec: refs ? { egressPolicyRefs: refs.map((ref) => ({ name: ref })) } : undefined },
  });

  it("matches on namespace and name, since refs resolve in the owner's namespace", () => {
    const users = policyUsers(
      { namespace: "kagent", name: "github" },
      [
        agent("kagent", "zeta", ["github"], {
          conditions: [{ type: "EgressPoliciesApplied", status: "True", reason: "Applied" }],
        }),
        agent("kagent", "alpha", ["github", "other"], {
          conditions: [{ type: "EgressPoliciesApplied", status: "False", reason: "EgressPolicyNotFound", message: "kagent/github: not found" }],
        }),
        agent("other-team", "same-name", ["github"]),
        agent("kagent", "unrelated", ["gitlab"]),
      ],
      [sandbox("kagent", "box", ["github"]), sandbox("kagent", "bare", undefined), sandbox("platform", "box", ["github"])],
    );

    expect(users).toEqual([
      { kind: "Agent", namespace: "kagent", name: "alpha", applied: "notApplied", detail: "EgressPolicyNotFound: kagent/github: not found" },
      { kind: "Agent", namespace: "kagent", name: "zeta", applied: "applied" },
      { kind: "SandboxTemplate", namespace: "kagent", name: "box", applied: "notReported" },
    ]);
  });

  it("ignores a reference to another kind with the policy's name", () => {
    const owner = agent("kagent", "custom", []);
    owner.resource.spec.egressPolicyRefs = [{ group: "example.com", kind: "Grant", name: "github" }];
    expect(policyUsers({ namespace: "kagent", name: "github" }, [owner], [])).toEqual([]);
  });

  it("reports a missing condition as not reported rather than applied", () => {
    expect(appliedState(undefined, github)).toEqual({ applied: "notReported" });
    expect(appliedState([{ type: "Ready", status: "True" }], github)).toEqual({ applied: "notReported" });
  });

  it("shows a policy as applied when the agent's only issue is another policy", () => {
    const users = policyUsers(
      github,
      [
        agent("kagent", "a", ["github", "retired"], {
          conditions: [falseCondition("EgressPolicyNotFound", 'kagent/retired: egresspolicies.api.kagent.dev "retired" not found')],
        }),
      ],
      [],
    );

    expect(users).toEqual([{ kind: "Agent", namespace: "kagent", name: "a", applied: "applied" }]);
  });
});

const github = { namespace: "kagent", name: "github" };
const falseCondition = (reason: string, message: string) => ({ type: "EgressPoliciesApplied", status: "False", reason, message });

describe("appliedState", () => {
  it("marks every policy not applied while a conflict holds back new grants", () => {
    const message = "new grants are held until the conflict is resolved; first conflict: duplicate origin";
    const state = appliedState([falseCondition("EgressGrantConflict", message)], github);

    expect(state).toEqual({ applied: "notApplied", detail: `EgressGrantConflict: ${message}` });
  });

  it("marks the policy not applied when the message names it, first or later", () => {
    const first = appliedState([falseCondition("InvalidEgressPolicy", "kagent/github: bad origin")], github);
    const later = appliedState([falseCondition("EgressPolicyNotFound", "kagent/a: not found; kagent/github: bad origin")], github);

    expect(first).toEqual({ applied: "notApplied", detail: "InvalidEgressPolicy: kagent/github: bad origin" });
    expect(later.applied).toBe("notApplied");
  });

  it("matches the namespace and name exactly", () => {
    const message = "other-kagent/github: not found; kagent/github-old: not found";
    const state = appliedState([falseCondition("EgressPolicyNotFound", message)], github);

    expect(state).toEqual({ applied: "applied" });
  });

  it("marks the policy not applied when no issue names a policy", () => {
    const state = appliedState([falseCondition("InvalidEgressPolicy", "at most 16 egressPolicyRefs are supported")], github);

    expect(state.applied).toBe("notApplied");
  });

  const applied = { type: "EgressPoliciesApplied", status: "True", reason: "Applied" };
  const failed = falseCondition("InvalidEgressPolicy", "kagent/github: bad origin");
  it.each([
    ["True, behind", applied, 3, 4, "notReported"],
    ["True, current", applied, 4, 4, "applied"],
    ["True, no observed generation", applied, undefined, 4, "applied"],
    ["True, no owner generation", applied, 3, undefined, "applied"],
    ["False, behind", failed, 3, 4, "notReported"],
    ["False, current", failed, 4, 4, "notApplied"],
    ["False, no observed generation", failed, undefined, 4, "notApplied"],
    ["False, no owner generation", failed, 3, undefined, "notApplied"],
  ] as const)("reads %s", (_name, condition, observedGeneration, generation, expected) => {
    const state = appliedState([{ ...condition, observedGeneration }], github, generation);

    expect(state.applied).toBe(expected);
  });
});
