/**
 * Writes src/components/catalog/catalogSchema.json: the schema of each catalog kind's `spec`,
 * which the catalog editor completes and checks against. It comes from agentgateway's own
 * configuration schema, cut down to what the editor's kinds use.
 *
 * Run `yarn generate:catalog-schema`, or pass a local copy of agentgateway's
 * schema/config.json. Update AGENTGATEWAY_COMMIT with the gateway image Substrate's chart
 * pins. A mismatch is safe: the editor only warns, and the gateway checks each write itself.
 */
import { readFile, writeFile } from "node:fs/promises";

const AGENTGATEWAY_COMMIT = "ffb1aa0924bfec338eaf13823c42d65602115f9e";
const SOURCE = `https://raw.githubusercontent.com/agentgateway/agentgateway/${AGENTGATEWAY_COMMIT}/schema/config.json`;
const OUTPUT = new URL("../src/components/catalog/catalogSchema.json", import.meta.url);

const file = process.argv[2];
const source = JSON.parse(file ? await readFile(file, "utf8") : await download(SOURCE));
const { $defs } = source;

async function download(url) {
  const response = await fetch(url);
  if (!response.ok) throw new Error(`${url}: ${response.status}`);
  return response.text();
}

/** The object behind a gateway kind, without the fields that kagent sets itself. */
function spec(kind, ...omitted) {
  let schema = $defs[kind];
  while (schema.$ref) schema = $defs[schema.$ref.replace("#/$defs/", "")];
  const { required = [], properties, ...rest } = schema;
  return {
    ...rest,
    properties: Object.fromEntries(Object.entries(properties).filter(([name]) => !omitted.includes(name))),
    required: required.filter((name) => !omitted.includes(name)),
  };
}

const mcpServer = {
  type: "object",
  required: ["servers"],
  additionalProperties: false,
  properties: {
    servers: {
      description: "The MCP servers served together at this entry's address.",
      type: "array",
      minItems: 1,
      items: {
        type: "object",
        required: ["name", "spec"],
        additionalProperties: false,
        properties: {
          name: { description: "Prefixes the names of the server's tools.", type: "string" },
          spec: spec("mcp.target", "name", "endpoint"),
        },
      },
    },
    // Where the entry is served is kagent's to decide.
    settings: { description: "How the servers are served together.", ...spec("mcp.settings", "endpoint", "gateways", "port") },
    policies: {
      description: "Policies for every server of this entry.",
      type: "object",
      additionalProperties: false,
      properties: Object.fromEntries($defs["mcp.policy"].anyOf.map(({ title, ...schema }) => [title, schema])),
    },
  },
};

const kinds = {
  Model: spec("llm.model", "name"),
  VirtualModel: spec("llm.virtualModel", "name"),
  MCPServer: mcpServer,
};

/** The definitions reachable from the kinds. A reference to one property of a definition keeps only that. */
const definitions = {};
const REF = /^#\/\$defs\/([^/]+)(?:\/properties\/([^/]+))?$/;
function keep(value) {
  if (Array.isArray(value)) return value.forEach(keep);
  if (value === null || typeof value !== "object") return;
  if (typeof value.$ref === "string") {
    const [, name, property] = REF.exec(value.$ref) ?? [];
    if (!name) throw new Error(`unexpected reference ${value.$ref}`);
    if (property === undefined) {
      if (definitions[name] !== $defs[name]) {
        definitions[name] = $defs[name];
        keep($defs[name]);
      }
    } else if (!definitions[name]?.properties?.[property]) {
      const schema = $defs[name].properties[property];
      definitions[name] = { properties: { ...definitions[name]?.properties, [property]: schema } };
      keep(schema);
    }
  }
  Object.values(value).forEach(keep);
}
Object.values(kinds).forEach(keep);

/**
 * The editor's language service reads draft-07, warns about a format it does not know, and
 * fails to complete an object with a field whose default is null.
 */
function draft07(value) {
  if (Array.isArray(value)) return value.map(draft07);
  if (value === null || typeof value !== "object") return value;
  return Object.fromEntries(
    Object.entries(value)
      .filter(([key, child]) => !(key === "format" && typeof child === "string") && !(key === "default" && child === null))
      .map(([key, child]) =>
        key === "$ref" && typeof child === "string" ? [key, child.replace("#/$defs/", "#/definitions/")] : [key, draft07(child)],
      ),
  );
}

/**
 * Replaces `unevaluatedProperties: false`, which draft-07 lacks, on a type whose
 * alternatives each add fields: it lists all of their fields and allows no other.
 */
function closed(value) {
  if (Array.isArray(value)) return value.map(closed);
  if (value === null || typeof value !== "object") return value;
  const copy = Object.fromEntries(Object.entries(value).map(([key, child]) => [key, closed(child)]));
  const branches = [...(copy.oneOf ?? []), ...(copy.anyOf ?? [])];
  if (copy.unevaluatedProperties !== false || branches.some((branch) => branch.$ref || branch.oneOf || branch.anyOf || branch.allOf)) return copy;
  const { unevaluatedProperties: _, ...rest } = copy;
  const fields = branches.flatMap((branch) => Object.keys(branch.properties ?? {}));
  return { ...rest, properties: { ...Object.fromEntries(fields.map((name) => [name, true])), ...copy.properties }, additionalProperties: false };
}

const sorted = Object.fromEntries(Object.entries(definitions).sort(([a], [b]) => a.localeCompare(b, "en")));
await writeFile(OUTPUT, `${JSON.stringify(draft07(closed({ kinds, definitions: sorted })), null, 1)}\n`);
