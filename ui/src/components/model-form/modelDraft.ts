/**
 * What the model form holds while it is being filled in, and how it maps to and
 * from a stored configuration.
 *
 * Kept apart from the form so the mapping — the fiddly part: which parameters go
 * in which provider block, how a credential is expressed, how an Ollama tag rides
 * on the model name — can be read, reversed, and tested without a DOM.
 */

import {
  toRef,
  type CreateModelConfigRequest,
  type ModelConfig,
  type ModelConfigSpec,
  type TLSConfig,
} from "@/api";
import { DEFAULT_NAMESPACE, isValidNamespace } from "@/components/common/resourceName";
import type { FieldIssue } from "@/components/form/useSubmitValidation";
import {
  OLLAMA_DEFAULT_TAG,
  OLLAMA_PROVIDER,
  supportsPassthrough,
} from "./providerInfo";

/**
 * How the model authenticates:
 *  - `apiKey`      — a key typed here, materialised into a Secret the backend owns
 *  - `secret`      — an existing Kubernetes Secret referenced by name and key
 *  - `passthrough` — the caller's own credential is forwarded; nothing is stored
 *  - `tokenExchange` — the gateway exchanges the Actor's JWT for the credential.
 *    The form keeps an existing exchange but does not create or edit one.
 *  - `none`        — no credential (a local or unauthenticated endpoint)
 */
export type ModelAuthType = "apiKey" | "secret" | "passthrough" | "actorJwt" | "tokenExchange" | "none";

/** One editable default-header row; `id` keeps rows stable across edits. */
export interface HeaderRow {
  id: string;
  key: string;
  value: string;
}

/** The TLS options the form edits, flattened from `TLSConfig`. */
export interface ModelTls {
  disableVerify: boolean;
}

export interface ModelDraft {
  allowedNamespaces?: ModelConfigSpec["allowedNamespaces"];
  namespace: string;
  name: string;
  /** The provider's `type` (its enum), e.g. `"OpenAI"`. */
  provider?: string;
  /** The base model name, without any Ollama `:tag`. */
  model?: string;
  /** Ollama only: the version tag appended to the model as `model:tag`. */
  modelTag: string;
  authType: ModelAuthType;
  /** An inline API key (auth `apiKey`); materialised into a Secret on create. */
  apiKey: string;
  /** An existing Secret's name and key (auth `secret`). */
  apiKeySecret: string;
  apiKeySecretKey: string;
  actorAudiences: string[];
  actorExpirationSeconds: number;
  /** The loaded token exchange (auth `tokenExchange`), written back unchanged. */
  tokenExchange?: ModelConfigSpec["tokenExchange"];
  /** Provider parameter values, keyed by the parameter name the provider reports. */
  params: Record<string, string>;
  /** Headers injected into every request to the provider (advanced). */
  defaultHeaders: HeaderRow[];
  /** TLS options for the connection to the provider (advanced). */
  tls: ModelTls;
}

let headerSeq = 0;
export function newHeaderRow(): HeaderRow {
  headerSeq += 1;
  return { id: `header-${headerSeq}`, key: "", value: "" };
}

function emptyTls(): ModelTls {
  return {
    disableVerify: false,
  };
}

export function emptyModelDraft(): ModelDraft {
  return {
    namespace: DEFAULT_NAMESPACE,
    name: "",
    provider: undefined,
    model: undefined,
    modelTag: "",
    authType: "apiKey",
    apiKey: "",
    apiKeySecret: "",
    apiKeySecretKey: "",
    actorAudiences: [],
    actorExpirationSeconds: 900,
    params: {},
    defaultHeaders: [],
    tls: emptyTls(),
  };
}

/** Provider `type` → the `spec` block its parameters live in. */
const PROVIDER_SPEC_KEY: Record<string, keyof ModelConfigSpec> = {
  OpenAI: "openAI",
  Anthropic: "anthropic",
  AzureOpenAI: "azureOpenAI",
  Ollama: "ollama",
  Gemini: "gemini",
  GeminiVertexAI: "geminiVertexAI",
  AnthropicVertexAI: "anthropicVertexAI",
  Bedrock: "bedrock",
  SAPAICore: "sapAICore",
  Foundry: "foundry",
};

/** Parameters the CRD types as numbers rather than strings. */
const NUMERIC_PARAM_KEYS = new Set([
  "maxTokens",
  "maxOutputTokens",
  "topK",
  "seed",
  "n",
  "timeout",
  "readTimeout",
  "connectTimeout",
  "candidateCount",
]);

/**
 * The provider block from the form's flat string values.
 *
 * Empty values are dropped rather than sent blank, and the few numeric fields are
 * parsed so the controller receives the type its CRD declares. A numeric field
 * that will not parse is left out — validation flags it before this runs.
 */
export function coerceParams(
  params: Record<string, string>,
): Record<string, string | number> {
  const out: Record<string, string | number> = {};
  for (const [key, raw] of Object.entries(params)) {
    const value = raw.trim();
    if (!value) continue;
    if (NUMERIC_PARAM_KEYS.has(key)) {
      const parsed = Number(value);
      if (!Number.isNaN(parsed)) out[key] = parsed;
    } else {
      out[key] = value;
    }
  }
  return out;
}

/** Whether a numeric-typed parameter value fails to parse (for validation). */
export function isBadNumber(key: string, raw: string): boolean {
  const value = raw.trim();
  return (
    value !== "" && NUMERIC_PARAM_KEYS.has(key) && Number.isNaN(Number(value))
  );
}

/**
 * The draft an existing configuration was built from.
 *
 * The credential itself never leaves the cluster, so `apiKey` starts empty; the
 * auth mode is inferred from what the spec carries. The provider block is
 * flattened back into the form's string params, and an Ollama `model:tag` is split
 * so the tag edits on its own.
 */
export function modelDraftFrom(config: ModelConfig): ModelDraft {
  const [namespace, name] = splitRef(config.ref);
  const provider = config.spec.provider;

  const rawModel = config.spec.model ?? "";
  let model = rawModel;
  let modelTag = "";
  if (provider === OLLAMA_PROVIDER && rawModel.includes(":")) {
    const at = rawModel.indexOf(":");
    model = rawModel.slice(0, at);
    modelTag = rawModel.slice(at + 1);
  }

  return {
    namespace: namespace || DEFAULT_NAMESPACE,
    allowedNamespaces: config.spec.allowedNamespaces,
    name,
    provider,
    model,
    modelTag,
    authType: authTypeFrom(config.spec),
    apiKey: "",
    apiKeySecret: config.spec.apiKeySecret ?? "",
    apiKeySecretKey: config.spec.apiKeySecretKey ?? "",
    actorAudiences: config.spec.actorJwt?.audiences ?? [],
    actorExpirationSeconds: config.spec.actorJwt?.expirationSeconds ?? 900,
    tokenExchange: config.spec.tokenExchange,
    params: paramsFromSpec(config.spec),
    defaultHeaders: Object.entries(config.spec.defaultHeaders ?? {}).map(
      ([key, value]) => ({ ...newHeaderRow(), key, value }),
    ),
    tls: {
      disableVerify: config.spec.tls?.disableVerify ?? false,
    },
  };
}

/**
 * Which auth mode an existing spec expresses. For Ollama a named Secret is a
 * real choice — it is what authenticates an Ollama Cloud model — so it is
 * surfaced rather than collapsed to "none"; a bare local model still reads as
 * "none".
 */
function authTypeFrom(spec: ModelConfigSpec): ModelAuthType {
  if (spec.actorJwt) return "actorJwt";
  if (spec.tokenExchange) return "tokenExchange";
  if (spec.provider === OLLAMA_PROVIDER) {
    return spec.apiKeySecret ? "secret" : "none";
  }
  if (spec.tokenPassthrough) return "passthrough";
  if (spec.apiKeySecret) return "secret";
  return "none";
}

/**
 * The auth mode to switch to when the provider changes.
 *
 * Keep the current mode when the new provider still offers it; otherwise land on
 * one it does. Passthrough is refused by providers the CRD does not allow it for,
 * and Ollama offers neither "apiKey" nor "passthrough", so a draft switching to
 * it from either has to move rather than leave the radio group with nothing
 * selected. The inverse of {@link authTypeFrom}.
 */
export function authTypeForProvider(
  provider: string | undefined,
  current: ModelAuthType,
): ModelAuthType {
  // Both gateway credentials are refused by the same providers.
  if (current === "actorJwt" || current === "tokenExchange") return supportsActorJWT(provider) ? current : "none";
  if (provider === OLLAMA_PROVIDER) {
    return current === "secret" || current === "none" ? current : "none";
  }
  if (current === "passthrough" && !supportsPassthrough(provider)) {
    return "apiKey";
  }
  return current;
}

/** The stored provider block, flattened to the form's string values. */
function paramsFromSpec(spec: ModelConfigSpec): Record<string, string> {
  const key = spec.provider ? PROVIDER_SPEC_KEY[spec.provider] : undefined;
  const block = key
    ? (spec[key] as Record<string, unknown> | undefined)
    : undefined;
  if (!block) return {};

  const out: Record<string, string> = {};
  for (const [param, value] of Object.entries(block)) {
    if (value === undefined || value === null) continue;
    // Maps and arrays (e.g. Ollama `options`, Vertex `stopSequences`) have no plain
    // text form, so they are left for the reader to set rather than stringified.
    if (typeof value === "object") continue;
    out[param] = String(value);
  }
  return out;
}

/** The request body for a draft. Empty optional fields are omitted, not sent blank. */
export function buildModelPayload(draft: ModelDraft): CreateModelConfigRequest {
  if (!draft.provider || !draft.model) {
    throw new Error("A provider and a model are required.");
  }

  const isOllama = draft.provider === OLLAMA_PROVIDER;

  // Ollama carries its version as `model:tag`; the default tag is left implicit.
  const tag = draft.modelTag.trim();
  const model =
    isOllama && tag && tag !== OLLAMA_DEFAULT_TAG
      ? `${draft.model}:${tag}`
      : draft.model;

  const spec: ModelConfigSpec = { model, provider: draft.provider };
  if (draft.allowedNamespaces) spec.allowedNamespaces = draft.allowedNamespaces;

  const blockKey = PROVIDER_SPEC_KEY[draft.provider];
  const block = coerceParams(draft.params);
  if (blockKey && Object.keys(block).length > 0) {
    // The block shape is provider-specific and built from dynamic keys, so it is
    // assigned through an index rather than named — the values are validated first.
    (spec as unknown as Record<string, unknown>)[blockKey] = block;
  }

  // Authentication. Ollama defaults to none — a local daemon needs no
  // credential — but a cloud model reaches api.ollama.com with one, so a Secret
  // named here is carried through. Every other provider lets the mode decide.
  let inlineKey = "";
  if (draft.authType === "actorJwt") {
    spec.actorJwt = { audiences: draft.actorAudiences, expirationSeconds: draft.actorExpirationSeconds };
  } else if (draft.authType === "tokenExchange") {
    if (draft.tokenExchange) spec.tokenExchange = draft.tokenExchange;
  } else if (!isOllama) {
    if (draft.authType === "apiKey") {
      inlineKey = draft.apiKey.trim();
    } else if (draft.authType === "secret") {
      if (draft.apiKeySecret.trim()) {
        spec.apiKeySecret = draft.apiKeySecret.trim();
        if (draft.apiKeySecretKey.trim()) {
          spec.apiKeySecretKey = draft.apiKeySecretKey.trim();
        }
      }
    } else if (draft.authType === "passthrough") {
      spec.tokenPassthrough = true;
    }
  } else if (draft.authType === "secret" && draft.apiKeySecret.trim()) {
    spec.apiKeySecret = draft.apiKeySecret.trim();
    spec.apiKeySecretKey =
      draft.apiKeySecretKey.trim() || "OLLAMA_API_KEY";
  }

  const headers = headersToRecord(draft.defaultHeaders);
  if (Object.keys(headers).length > 0) spec.defaultHeaders = headers;

  const tls = buildTls(draft.tls);
  if (tls) spec.tls = tls;

  return {
    ref: toRef(draft.namespace.trim(), draft.name.trim()),
    spec,
    // The backend materialises this into a Secret and fills in the spec's ref.
    ...(inlineKey ? { apiKey: inlineKey } : {}),
  };
}

/** Non-empty header rows, last write winning on a duplicate name. */
function headersToRecord(rows: HeaderRow[]): Record<string, string> {
  const out: Record<string, string> = {};
  for (const row of rows) {
    const key = row.key.trim();
    if (key) out[key] = row.value;
  }
  return out;
}

/** A `TLSConfig` with only the options the reader set, or `undefined` if none. */
function buildTls(tls: ModelTls): TLSConfig | undefined {
  const out: TLSConfig = {};
  if (tls.disableVerify) out.disableVerify = true;
  return Object.keys(out).length > 0 ? out : undefined;
}

/**
 * What the form will not let through, in the words a reader needs.
 *
 * Returned as a list rather than a boolean so the form can show every problem at
 * once. Being told about one missing field, fixing it, and being told about the
 * next is a worse experience than being told about all of them.
 */
const PARAM_LABEL_OVERRIDES: Record<string, string> = {
  baseUrl: "Base URL",
  authUrl: "Auth URL",
  apiVersion: "API version",
  apiFormat: "API format",
  topK: "Top K",
  topP: "Top P",
};

/** A provider parameter's key as a sentence-case label: `maxTokens` becomes "Max tokens". */
export function paramLabel(key: string): string {
  const override = PARAM_LABEL_OVERRIDES[key];
  if (override) return override;
  const words = key.replace(/([a-z0-9])([A-Z])/g, "$1 $2").toLowerCase();
  return words.charAt(0).toUpperCase() + words.slice(1);
}

/** The form control an issue belongs to; a provider parameter is `param:<key>`. */
export type ModelField =
  | "name"
  | "namespace"
  | "provider"
  | "model"
  | "apiKey"
  | "apiKeySecret"
  | "authType"
  | "actorAudiences"
  | "actorExpirationSeconds"
  | `param:${string}`;

export function modelDraftIssues(
  draft: ModelDraft,
  opts: {
    isValidName: (value: string) => boolean;
    nameHint: string;
    /** The selected provider's required parameter names. */
    requiredParamKeys: string[];
    /** Editing an existing configuration — an inline key is then optional. */
    isEdit: boolean;
  },
): FieldIssue<ModelField>[] {
  const issues: FieldIssue<ModelField>[] = [];
  const add = (field: ModelField, message: string) => issues.push({ field, message });
  const name = draft.name.trim();

  if (!name) add("name", "A name is required.");
  else if (!opts.isValidName(name)) add("name", opts.nameHint);
  if (!draft.namespace.trim()) add("namespace", "A namespace is required.");
  else if (!isValidNamespace(draft.namespace)) add("namespace", "The namespace must be a valid Kubernetes name.");
  if (!draft.provider) add("provider", "Choose a provider.");
  if (!draft.model) add("model", "Choose a model.");

  for (const key of opts.requiredParamKeys) {
    if (!(draft.params[key] ?? "").trim()) {
      add(`param:${key}`, `${paramLabel(key)} is required.`);
    }
  }

  for (const [key, value] of Object.entries(draft.params)) {
    if (isBadNumber(key, value)) add(`param:${key}`, `${paramLabel(key)} must be a number.`);
  }

  const isOllama = draft.provider === OLLAMA_PROVIDER;
  if (!isOllama && draft.provider) {
    // A new inline key is needed when creating; an edit keeps its existing one.
    if (draft.authType === "apiKey" && !opts.isEdit && !draft.apiKey.trim()) {
      add("apiKey", "An API key is required, or choose another authentication type.");
    }
    if (draft.authType === "secret") issues.push(...secretIssues(draft));
  } else if (isOllama && draft.authType === "secret") {
    // Ollama needs no credential locally, but a cloud model reaches
    // api.ollama.com with the key that a Secret supplies, so naming the Secret
    // is what makes that work. A Secret key is still optional: an operator
    // relying on the chart's OLLAMA_API_KEY names only the Secret.
    issues.push(...secretIssues(draft));
  }

  if (draft.authType === "actorJwt") {
    if (!supportsActorJWT(draft.provider)) add("authType", "This provider does not support Actor JWT authentication.");
    if (draft.actorAudiences.length < 1 || draft.actorAudiences.length > 16 || draft.actorAudiences.some(a => !a || a.length > 512 || a === "kagent-runtime") || new Set(draft.actorAudiences).size !== draft.actorAudiences.length) {
      add("actorAudiences", "Specify 1–16 unique audiences; kagent-runtime is reserved.");
    }
    if (!Number.isInteger(draft.actorExpirationSeconds) || draft.actorExpirationSeconds < 300 || draft.actorExpirationSeconds > 3600) add("actorExpirationSeconds", "Token lifetime must be 5 to 60 minutes.");
  }
  return issues;
}

/** An existing Secret must be named; a key given without one names nothing. */
function secretIssues(draft: ModelDraft): FieldIssue<ModelField>[] {
  if (draft.apiKeySecret.trim()) return [];
  const message = draft.apiKeySecretKey.trim()
    ? "A secret key needs the secret that holds it."
    : "Enter the name of the secret.";
  return [{ field: "apiKeySecret", message }];
}

function splitRef(ref: string): [string, string] {
  const at = ref.indexOf("/");
  return at === -1 ? ["", ref] : [ref.slice(0, at), ref.slice(at + 1)];
}

export function supportsActorJWT(provider?: string): boolean {
  return !!provider && !["Bedrock", "Gemini", "Ollama", "GeminiVertexAI", "AnthropicVertexAI", "SAPAICore"].includes(provider);
}
