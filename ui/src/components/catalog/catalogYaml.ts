import { parseDocument, stringify } from "yaml";
import type { CatalogEntry, CatalogKind } from "@/api";

/** What the catalog shows in place of a secret. Sent back unchanged, it keeps the stored one. */
export const REDACTED = "<redacted>";

/** What each kind is called in a sentence. */
export const CATALOG_KIND_LABELS: Record<CatalogKind, string> = {
  Model: "catalog model",
  VirtualModel: "virtual model",
  MCPServer: "catalog MCP server",
};

/** What a new entry of each kind starts from. */
export const CATALOG_STARTERS: Record<CatalogKind, string> = {
  Model: `# Such as openAI, anthropic, gemini, bedrock or mistral.
provider: openAI
params:
  # What the provider calls the model. Without it, the name above is sent.
  model: gpt-5
  # A key, or $NAME to read it from the gateway's environment.
  apiKey: $OPENAI_API_KEY
`,
  VirtualModel: `routing:
  # Or failover, conditional or callout.
  weighted:
    targets:
      # Names of models in the catalog.
      - model: gpt-5
        weight: 90
      - model: claude-sonnet-5-6
        weight: 10
`,
  MCPServer: `# Agents see the tools of every server here as one MCP server.
servers:
  - name: docs
    spec:
      mcp:
        host: https://mcp.example.com/mcp
`,
};

type Fields = Record<string, unknown>;

const isFields = (value: unknown): value is Fields => value !== null && typeof value === "object" && !Array.isArray(value);

/** The spec without what the gateway reports about each of an MCPServer's servers, which is not part of it. */
function editableSpec({ kind, spec }: CatalogEntry): unknown {
  if (kind !== "MCPServer" || !isFields(spec) || !Array.isArray(spec.servers)) return spec;
  const servers = spec.servers.map((server: unknown) => {
    if (!isFields(server)) return server;
    return Object.fromEntries(Object.entries(server).filter(([field]) => field !== "source" && field !== "revision"));
  });
  return { ...spec, servers };
}

export const catalogYaml = (entry: CatalogEntry): string =>
  // Fields are sorted, as in the CLI, because the API sends them in a different order each
  // time. Long CEL expressions stay on one line; folding would only move their spaces.
  stringify(editableSpec(entry), { lineWidth: 0, sortMapEntries: true });

/** Reads the editor's text as a spec. `problem` says what is wrong with it. */
export function parseCatalogYaml(text: string): { spec: Fields; problem?: undefined } | { spec?: undefined; problem: string } {
  const document = parseDocument(text);
  const [error] = document.errors;
  if (error) {
    const line = error.linePos?.[0].line;
    const message = error.message.split(/ at line \d+/)[0];
    return { problem: `${line ? `Line ${line}: ` : ""}${message}.` };
  }
  const spec: unknown = document.toJS();
  if (spec === null || spec === undefined) return { problem: "The configuration is empty." };
  if (!isFields(spec)) return { problem: "The configuration must be a set of fields." };
  if (holds(spec, (value) => typeof value === "number" && !Number.isFinite(value))) {
    return { problem: "A number in the configuration is not finite." };
  }
  return { spec };
}

export const holdsRedacted = (spec: unknown): boolean => holds(spec, (value) => value === REDACTED);

function holds(value: unknown, test: (value: unknown) => boolean): boolean {
  return value !== null && typeof value === "object" ? Object.values(value).some((child) => holds(child, test)) : test(value);
}

// A reference's name must be a Kubernetes one.
const REFERABLE = /^[a-z0-9]([-a-z0-9.]*[a-z0-9])?$/;
const MCP_SERVER_NAME = /^[A-Za-z0-9]([-A-Za-z0-9_.]*[A-Za-z0-9])?$/;

/** Why the gateway or kagent would refuse a new entry's name. */
export function catalogNameProblem(kind: CatalogKind, name: string): string | undefined {
  if (name.trim() === "") return "Enter a name.";
  if (name !== name.trim()) return "Remove the space around the name.";
  if (name.length > 253) return "Use at most 253 characters.";
  if (kind === "MCPServer" && !MCP_SERVER_NAME.test(name)) {
    return "Use letters, digits, '-', '_' and '.', starting and ending with a letter or digit.";
  }
  if (kind === "Model" && name.slice(1, -1).includes("*")) return "A * can only be the first or the last character.";
  return undefined;
}

/** Whether no Agent could name the entry, which other clients of the gateway still can. */
export const isUnreachableByAgents = (kind: CatalogKind, name: string): boolean =>
  // Agents name an MCP server by any name, and a wildcard by one that it covers.
  kind !== "MCPServer" && !name.includes("*") && !REFERABLE.test(name);
