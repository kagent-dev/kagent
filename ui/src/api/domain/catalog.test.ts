import { describe, expect, it } from "vitest";
import {
  catalogModelSummary,
  catalogServers,
  catalogSourceText,
  findCatalogModel,
  isCatalogReference,
  virtualModelRouting,
  type CatalogEntry,
} from "./catalog";
import { referenceLabel } from "./agentTemplates";

const model = (name: string, spec: unknown = {}): CatalogEntry => ({ kind: "Model", name, spec, source: "database" });

describe("references to the catalog", () => {
  it.each([
    [{ kind: "Model", name: "gpt-5" }, true, "gpt-5"],
    [{ kind: "MCPServer", group: "api.kagent.dev", name: "github" }, true, "github"],
    // kmcp's MCPServer is a Kubernetes resource, in a namespace.
    [{ kind: "MCPServer", group: "kagent.dev", name: "github" }, false, "ns/github"],
    [{ kind: "ModelConfig", name: "gpt-5" }, false, "ns/gpt-5"],
    [{ name: "gpt-5", namespace: "shared" }, false, "shared/gpt-5"],
  ])("reads %o", (ref, fromCatalog, label) => {
    expect(isCatalogReference(ref)).toBe(fromCatalog);
    expect(referenceLabel(ref, "ns")).toBe(label);
  });

  it("finds the entry that serves a name: its own, else the closest wildcard", () => {
    const entries = [model("*"), model("gpt-*"), model("gpt-5"), model("*-mini")];
    expect(findCatalogModel(entries, "gpt-5")?.name).toBe("gpt-5");
    expect(findCatalogModel(entries, "gpt-4")?.name).toBe("gpt-*");
    expect(findCatalogModel(entries, "o4-mini")?.name).toBe("*-mini");
    expect(findCatalogModel([model("gpt-*")], "claude")).toBeUndefined();
  });
});

describe("a catalog model's spec", () => {
  it("names the provider, its model and the policies that are set", () => {
    expect(
      catalogModelSummary(model("gpt-5", {
        provider: "openAI",
        params: { model: "gpt-5-pro", baseUrl: "http://llm", apiKey: "<redacted>" },
        requestHeaders: { set: { a: "b" } },
        authorization: { rules: ["true"] },
        defaults: {},
      })),
    ).toEqual({
      provider: "openAI", providerIsReference: false, upstreamModel: "gpt-5-pro", baseUrl: "http://llm",
      policies: ["Authorization", "Request headers"],
    });
    expect(catalogModelSummary(model("m", { provider: { reference: "shared" } }))).toMatchObject({ provider: "shared", providerIsReference: true });
    expect(catalogModelSummary(model("m", { provider: { custom: {} } })).provider).toBe("custom");
  });

  it.each([undefined, null, "text", [], { provider: 3, params: "x" }])("survives the unknown shape %o", (spec) => {
    expect(catalogModelSummary(model("m", spec))).toMatchObject({ provider: undefined, policies: [] });
    expect(virtualModelRouting({ kind: "VirtualModel", name: "v", spec })).toEqual({ targets: [] });
    expect(catalogServers({ kind: "MCPServer", name: "s", spec })).toEqual([]);
  });
});

describe("a virtual model's routing", () => {
  const routing = (spec: unknown) => virtualModelRouting({ kind: "VirtualModel", name: "v", spec: { routing: spec } });

  it("gives weights as shares, with the gateway's default weight of 1", () => {
    expect(routing({ weighted: { targets: [{ model: "a", weight: 3 }, { model: "b" }] } })).toEqual({
      strategy: "weighted", targets: [{ model: "a", rule: "75% of requests" }, { model: "b", rule: "25% of requests" }],
    });
  });

  it("orders failover targets by priority and reads conditions in order", () => {
    expect(routing({ failover: { targets: [{ model: "b", priority: 1 }, { model: "a", priority: 0 }] } }).targets.map(({ model }) => model)).toEqual(["a", "b"]);
    expect(routing({ conditional: { targets: [{ model: "a", when: "x > 1" }, { model: "b" }] } }).targets).toEqual([
      { model: "a", rule: "x > 1" }, { model: "b", rule: "Otherwise" },
    ]);
    expect(routing({ callout: { target: {} } })).toEqual({ strategy: "callout", targets: [] });
  });
});

it("lists the servers behind an MCPServer, with each way the gateway reaches one", () => {
  const entry: CatalogEntry = {
    kind: "MCPServer",
    name: "tools",
    spec: {
      servers: [
        { name: "a", spec: { mcp: { host: "http://a/mcp" } }, source: "database" },
        { name: "b", spec: { sse: { host: "b.svc", port: 80, path: "/sse" } }, source: "file" },
        { name: "c", spec: { stdio: { cmd: "run", args: ["--fast"] } }, source: "file" },
      ],
    },
  };
  expect(catalogServers(entry).map(({ transport, address }) => [transport, address])).toEqual([
    ["Streamable HTTP", "http://a/mcp"], ["SSE", "b.svc:80/sse"], ["stdio", "run --fast"],
  ]);
  expect(catalogSourceText(entry)).toBe("Config file, Database");
});
