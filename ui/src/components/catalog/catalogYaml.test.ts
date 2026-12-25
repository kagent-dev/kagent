import { describe, expect, it } from "vitest";
import type { CatalogEntry, CatalogKind } from "@/api";
import { CATALOG_STARTERS, catalogNameProblem, catalogYaml, holdsRedacted, isUnreachableByAgents, parseCatalogYaml } from "./catalogYaml";
import catalogSchema from "./catalogSchema.json";

const KINDS: CatalogKind[] = ["Model", "VirtualModel", "MCPServer"];

describe("catalogYaml", () => {
  it("shows an entry as YAML that reads back as the same spec", () => {
    const spec = {
      provider: "openAI",
      params: { model: "null", apiKey: "<redacted>" },
      authorization: { rules: [`a == "b" && ${"long ".repeat(40)}`, "line\nline: 2"] },
    };
    expect(parseCatalogYaml(catalogYaml({ kind: "Model", name: "gpt-5", spec }))).toEqual({ spec });
  });

  it("leaves out where an MCP server's parts are kept, which is not configuration", () => {
    const entry: CatalogEntry = {
      kind: "MCPServer",
      name: "docs",
      spec: { servers: [{ name: "docs", spec: { mcp: { host: "h" } }, source: "database", revision: "4" }], settings: {} },
    };
    expect(parseCatalogYaml(catalogYaml(entry)).spec).toEqual({ servers: [{ name: "docs", spec: { mcp: { host: "h" } } }], settings: {} });
  });
});

describe("parseCatalogYaml", () => {
  it.each([
    ["", "The configuration is empty."],
    ["# only a comment", "The configuration is empty."],
    ["- a", "The configuration must be a set of fields."],
    ["weight: .nan", "A number in the configuration is not finite."],
  ])("refuses %j", (text, problem) => {
    expect(parseCatalogYaml(text)).toEqual({ problem });
  });

  it("says on which line the YAML breaks", () => {
    expect(parseCatalogYaml("provider: openAI\nprovider: gemini").problem).toMatch(/^Line 2: .*unique.*\.$/);
  });
});

it("finds a redacted secret at any depth, and not one that merely mentions it", () => {
  expect(holdsRedacted({ a: [{ b: "<redacted>" }] })).toBe(true);
  expect(holdsRedacted({ a: "not <redacted>" })).toBe(false);
});

it.each(KINDS)("starts a new %s from YAML that uses only fields the schema has", (kind) => {
  const { spec } = parseCatalogYaml(CATALOG_STARTERS[kind]);
  expect(Object.keys(spec ?? {})).not.toHaveLength(0);
  for (const field of Object.keys(spec ?? {})) expect(catalogSchema.kinds[kind].properties).toHaveProperty(field);
});

it.each<[CatalogKind, string, string | undefined]>([
  ["Model", "", "Enter a name."],
  ["Model", "gpt-5 ", "Remove the space around the name."],
  ["Model", "meta/Llama-4", undefined],
  ["Model", "claude-*", undefined],
  ["Model", "cl*de", "A * can only be the first or the last character."],
  ["MCPServer", "my_server", undefined],
  ["MCPServer", "a/b", "Use letters, digits, '-', '_' and '.', starting and ending with a letter or digit."],
])("checks the name of a new %s, %j", (kind, name, problem) => {
  expect(catalogNameProblem(kind, name)).toBe(problem);
});

it("knows the names no agent can refer to", () => {
  expect(isUnreachableByAgents("Model", "meta/Llama-4")).toBe(true);
  expect(isUnreachableByAgents("Model", "claude-*")).toBe(false);
  expect(isUnreachableByAgents("MCPServer", "My_Server")).toBe(false);
});
