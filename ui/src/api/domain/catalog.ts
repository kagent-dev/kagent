/**
 * The catalog of models and MCP servers that the egress gateway serves.
 *
 * An entry's `spec` is the gateway's own configuration, which kagent passes through
 * unread, so everything here reads it defensively: a shape this build does not know
 * shows as absent rather than failing the page.
 */
import type { ObjectReference } from "./agentTemplates";

/** The kinds this UI reads. The API has more, such as `ModelPolicy`. */
export type CatalogKind = "Model" | "VirtualModel" | "MCPServer";

export interface CatalogEntry {
  kind: CatalogKind;
  name: string;
  /** Secrets in it read `<redacted>`. */
  spec: unknown;
  /** Where the gateway keeps it. Unset for an MCPServer, whose servers can differ. */
  source?: string;
  /** Changes whenever the entry does. An entry of the gateway's file has none. */
  revision?: string;
}

/** An entry to create or replace. */
export interface CatalogWrite extends Pick<CatalogEntry, "kind" | "name" | "spec"> {
  /**
   * The revision the edit started from; the write fails as `Aborted` when the entry has
   * another by now. `""` creates, and fails as `AlreadyExists` when the name is taken.
   */
  expectedRevision?: string;
}

/** One read of the catalog. `configured` is false when the controller has no catalog, which is not a failure. */
export interface Catalog {
  configured: boolean;
  entries: CatalogEntry[];
}

// region References

/** Whether a model or MCP reference names a catalog entry, which has no namespace. */
export function isCatalogReference({ group, kind }: ObjectReference): boolean {
  return (group ?? "api.kagent.dev") === "api.kagent.dev" && (kind === "Model" || kind === "MCPServer");
}

const WILDCARD = "*";

export const isWildcard = (name: string): boolean => name.includes(WILDCARD);

/** Whether a Model's name, which can have a `*` at one end, covers `model`. */
export function catalogNameMatches(name: string, model: string): boolean {
  if (name.endsWith(WILDCARD)) return model.startsWith(name.slice(0, -1));
  if (name.startsWith(WILDCARD)) return model.endsWith(name.slice(1));
  return name === model;
}

/** The entry an Agent's model name reaches: the one with that name, else the closest wildcard. */
export function findCatalogModel(entries: readonly CatalogEntry[], model: string): CatalogEntry | undefined {
  return (
    entries.find((entry) => entry.name === model) ??
    entries
      .filter((entry) => entry.kind === "Model" && isWildcard(entry.name) && catalogNameMatches(entry.name, model))
      .sort((a, b) => b.name.length - a.name.length)[0]
  );
}

// region Reading a spec

type Fields = Record<string, unknown>;

const fields = (value: unknown): Fields =>
  value !== null && typeof value === "object" && !Array.isArray(value) ? (value as Fields) : {};
const items = (value: unknown): unknown[] => (Array.isArray(value) ? value : []);
const text = (value: unknown): string | undefined => (typeof value === "string" && value !== "" ? value : undefined);
const isSet = (value: unknown): boolean =>
  value !== undefined && value !== null && (typeof value !== "object" || Object.keys(value).length > 0);

/** `requestHeaders` as "Request headers". */
function fieldLabel(name: string): string {
  const words = name.replace(/([a-z])([A-Z])/g, "$1 $2").toLowerCase();
  return words.charAt(0).toUpperCase() + words.slice(1);
}

/** The fields of a Model that say how its requests are handled, in the gateway's order. */
const MODEL_POLICIES = [
  "authorization", "guardrails", "defaults", "overrides", "transformation", "finalTransformation",
  "requestTransformation", "requestHeaders", "responseHeaders", "health", "promptCaching",
] as const;

export interface CatalogModelSummary {
  /** The gateway's provider name, such as `openAI`, or the ModelProvider it refers to. */
  provider?: string;
  /** Whether `provider` names a ModelProvider entry. */
  providerIsReference: boolean;
  /** What the provider is asked for, when that is not the name in the request. */
  upstreamModel?: string;
  baseUrl?: string;
  policies: string[];
}

export function catalogModelSummary({ spec }: CatalogEntry): CatalogModelSummary {
  const model = fields(spec);
  const params = fields(model.params);
  const reference = text(fields(model.provider).reference);
  return {
    provider: reference ?? text(model.provider) ?? Object.keys(fields(model.provider))[0],
    providerIsReference: reference !== undefined,
    upstreamModel: text(params.model),
    baseUrl: text(params.baseUrl),
    policies: MODEL_POLICIES.filter((name) => isSet(model[name])).map(fieldLabel),
  };
}

export interface VirtualModelTarget {
  model: string;
  /** When the target is used: a share, a priority or a condition. */
  rule: string;
}

export interface VirtualModelRouting {
  /** `weighted`, `failover`, `conditional` or `callout`. */
  strategy?: string;
  /** None for `callout`, where another service picks the model. */
  targets: VirtualModelTarget[];
}

export function virtualModelRouting({ spec }: CatalogEntry): VirtualModelRouting {
  const routing = fields(fields(spec).routing);
  const strategy = Object.keys(routing).find((name) => isSet(routing[name]));
  if (!strategy) return { targets: [] };
  const targets = items(fields(routing[strategy]).targets).map(fields);
  // The gateway's default weight is 1.
  const weight = (target: Fields) => (typeof target.weight === "number" ? target.weight : 1);
  const total = targets.reduce((sum, target) => sum + weight(target), 0);
  const rule = (target: Fields): string => {
    if (strategy === "weighted") return total > 0 ? `${Math.round((weight(target) / total) * 100)}% of requests` : "Never";
    if (strategy === "failover") return `Priority ${typeof target.priority === "number" ? target.priority : 0}`;
    return text(target.when) ?? "Otherwise";
  };
  const ordered = strategy === "failover"
    ? [...targets].sort((a, b) => Number(a.priority ?? 0) - Number(b.priority ?? 0))
    : targets;
  return { strategy, targets: ordered.map((target) => ({ model: text(target.model) ?? "", rule: rule(target) })) };
}

/** One of the MCP servers behind an MCPServer entry. */
export interface CatalogServer {
  name: string;
  /** `Streamable HTTP`, `SSE`, `stdio` or `OpenAPI`. */
  transport?: string;
  /** The URL the gateway calls, or the command it runs. */
  address?: string;
  source?: string;
}

const TRANSPORTS: Record<string, string> = { mcp: "Streamable HTTP", sse: "SSE", stdio: "stdio", openapi: "OpenAPI" };

export function catalogServers({ spec }: CatalogEntry): CatalogServer[] {
  return items(fields(spec).servers).map(fields).map((server) => {
    const target = fields(server.spec);
    const transport = Object.keys(TRANSPORTS).find((name) => target[name] !== undefined);
    const backend = fields(transport && target[transport]);
    return {
      name: text(server.name) ?? "",
      transport: transport && TRANSPORTS[transport],
      address: transport === "stdio"
        ? [text(backend.cmd), ...items(backend.args).filter((arg) => typeof arg === "string")].filter(Boolean).join(" ")
        : backendAddress(backend),
      source: text(server.source),
    };
  });
}

function backendAddress({ host, port, path, backend }: Fields): string | undefined {
  const at = text(host) ?? text(backend);
  if (!at) return undefined;
  return `${at}${typeof port === "number" ? `:${port}` : ""}${text(path) ?? ""}`;
}

/** The names of an MCPServer's own policies. */
export const catalogServerPolicies = ({ spec }: CatalogEntry): string[] =>
  Object.keys(fields(fields(spec).policies)).sort().map(fieldLabel);

/** Where an entry can be changed: the gateway's file is read-only through the API. */
export function catalogSourceLabel(source: string | undefined): string {
  if (source === "file") return "Config file";
  if (source === "database") return "Database";
  return source || "—";
}

/** Whether any part of the entry is in the gateway's file, which the API cannot change. */
export const isFileEntry = (entry: CatalogEntry): boolean =>
  entry.source === "file" || (entry.kind === "MCPServer" && catalogServers(entry).some(({ source }) => source === "file"));

/** Every place an entry's parts are kept. */
export function catalogSourceText(entry: CatalogEntry): string {
  const sources = entry.kind === "MCPServer" ? catalogServers(entry).map(({ source }) => source) : [entry.source];
  return [...new Set(sources.map(catalogSourceLabel))].sort().join(", ");
}
