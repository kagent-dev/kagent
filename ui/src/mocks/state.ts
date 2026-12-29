/**
 * What the mock backend has been *told*, as opposed to what it was seeded with.
 *
 * The fixtures in `fixtures.ts` are constants; this is the layer that makes the
 * backend behave like one. A create that reports success while the list it
 * belongs to stays empty is its own kind of lie, and it is the one a form is most
 * likely to ship with — so writes are recorded here and the reads in
 * `transport.ts` fold them in.
 *
 * Everything is in memory, so it starts empty for every browser context: one
 * spec's creates cannot leak into the next one's list.
 */

import type { ModelConfig, ModelConfigSpec } from "@/api/domain/models";
import type { ToolServerResponse } from "@/api/domain/mcpServers";
import type {
  PromptTemplateDetail,
  PromptTemplateSummary,
} from "@/api/domain/prompts";
import type {
  AgentInstance,
  AgentInstanceShare,
} from "@/api/domain/agentInstances";
import type { Harness } from "@/api/domain/harnesses";
import type { AgentTemplate } from "@/api/domain/agentTemplates";
import type { Agent } from "@/api/domain/agents";
import type { EgressPolicy } from "@/api/domain/egressPolicies";
import type { CatalogEntry } from "@/api/domain/catalog";
import {
  CHART_REFS,
  mockAgentInstances,
  mockAgentTemplates,
  mockAgents,
  mockCatalog,
  mockEgressPolicies,
  mockHarnesses,
  mockMcpServers,
  mockModels,
  mockPromptDetails,
  mockPrompts,
} from "./fixtures";

/** What has been written during this browsing session. */
const created = {
  agents: [] as Agent[],
  models: [] as ModelConfig[],
  mcpServers: [] as ToolServerResponse[],
  prompts: [] as PromptTemplateDetail[],
  agentInstances: [] as AgentInstance[],
  agentTemplates: [] as AgentTemplate[],
  harnesses: [] as Harness[],
  egressPolicies: [] as EgressPolicy[],
  catalog: [] as CatalogEntry[],
};

/** Refs deleted during this browsing session, so a delete is visible too. */
const deleted = new Set<string>();

const isLive = (ref: string) => !deleted.has(ref);

/** Records a delete. The resource stops appearing in the list it belonged to. */
export function markDeleted(ref: string): void {
  deleted.add(ref);
}

/** Keeps the last entry for each ref — later writes shadow earlier fixtures. */
function dedupeByRef<T>(rows: readonly T[], refOf: (row: T) => string): T[] {
  const byRef = new Map<string, T>();
  for (const row of rows) byRef.set(refOf(row), row);
  return [...byRef.values()];
}

/**
 * Which fixtures a read starts from: all of them, only what the chart installs, or none.
 * What this session wrote is listed under every seed.
 */
export type Seed = "all" | "chart" | "none";

function seeded<T>(rows: readonly T[], seed: Seed, refOf: (row: T) => string): readonly T[] {
  if (seed === "all") return rows;
  return seed === "chart" ? rows.filter((row) => CHART_REFS.has(refOf(row))) : [];
}

// ---------------------------------------------------------------------------
// Model configurations
// ---------------------------------------------------------------------------

export function allModels(seed: Seed = "all"): ModelConfig[] {
  return dedupeByRef([...seeded(mockModels, seed, (model) => model.ref), ...created.models], (model) => model.ref).filter(
    (row) => isLive(row.ref),
  );
}

export function saveModel(ref: string, spec: ModelConfigSpec): ModelConfig {
  // The API key is write-only: accepted, never echoed back — which is why it is
  // not a parameter here.
  const model: ModelConfig = { ref, spec };
  const at = created.models.findIndex((existing) => existing.ref === ref);
  if (at === -1) created.models.push(model);
  else created.models[at] = model;
  deleted.delete(ref);
  return model;
}

// ---------------------------------------------------------------------------
// Tool servers
// ---------------------------------------------------------------------------

export function allToolServers(seed: Seed = "all"): ToolServerResponse[] {
  return dedupeByRef(
    [...seeded(mockMcpServers, seed, (server) => server.ref), ...created.mcpServers],
    (server) => server.ref,
  ).filter((row) => isLive(row.ref));
}

/**
 * Records a created tool server and answers with the row a list would show.
 *
 * Takes the type and the resource's metadata rather than the whole create request,
 * because that is all the RPC carries that identifies the server.
 */
export function saveToolServer(
  metadata: { name?: string; namespace?: string } | undefined,
): ToolServerResponse {
  const server: ToolServerResponse = {
    ref: `${metadata?.namespace ?? "kagent"}/${metadata?.name ?? "unnamed"}`,
    groupKind: "RemoteMCPServer.api.kagent.dev",
    // Empty until the controller has handshaken with the server, which is the
    // honest state immediately after a create. Claiming otherwise would put tools
    // on screen that nothing has confirmed exist.
    discoveredTools: [],
  };

  const at = created.mcpServers.findIndex((existing) => existing.ref === server.ref);
  if (at === -1) created.mcpServers.push(server);
  else created.mcpServers[at] = server;
  deleted.delete(server.ref);
  return server;
}

// ---------------------------------------------------------------------------
// Prompt libraries
// ---------------------------------------------------------------------------

export const promptRef = (row: { namespace: string; name: string }) =>
  `${row.namespace}/${row.name}`;

/** Every library, with a written copy shadowing the seeded one it edited. */
export function allPromptDetails(): PromptTemplateDetail[] {
  return dedupeByRef(
    [...Object.values(mockPromptDetails), ...created.prompts],
    promptRef,
  ).filter((row) => isLive(promptRef(row)));
}

export function allPromptSummaries(): PromptTemplateSummary[] {
  return dedupeByRef(
    [...mockPrompts, ...created.prompts.map(promptSummary)],
    promptRef,
  ).filter((row) => isLive(promptRef(row)));
}

const promptSummary = (detail: PromptTemplateDetail): PromptTemplateSummary => ({
  namespace: detail.namespace,
  name: detail.name,
  keyCount: Object.keys(detail.data).length,
  // Sorted, because `summarize` in the prompt template service sorts before
  // answering. Left in insertion order, a library edited through the app came back
  // with its new key last while the same library re-read from a cluster came back
  // with it in place — a difference in the fixture, not in the app.
  keys: Object.keys(detail.data).sort((left, right) => left.localeCompare(right)),
});

export function savePrompt(detail: PromptTemplateDetail): PromptTemplateDetail {
  const ref = promptRef(detail);
  const at = created.prompts.findIndex((existing) => promptRef(existing) === ref);
  if (at === -1) created.prompts.push(detail);
  else created.prompts[at] = detail;
  deleted.delete(ref);
  return detail;
}

// ---------------------------------------------------------------------------
// Agent templates
// ---------------------------------------------------------------------------

export const agentTemplateRef = (row: AgentTemplate) => `${row.namespace}/${row.name}`;

/**
 * Every agent template, with anything written since the page loaded folded in.
 *
 * Deduped the way agents are, so an edit to a *fixture* template shadows it rather
 * than sitting beside it — without that, a saved template appears twice and a read
 * answers with the original, so the form reopens showing the values just replaced.
 */
/** How a harness is addressed. */
export const harnessRef = (row: Harness) => `${row.namespace}/${row.name}`;

/**
 * Every harness, with anything created or deleted folded in.
 *
 * Deduped and filtered the same way templates are: a written harness is recorded as a
 * new entry rather than by mutating the fixture, so a created one appears once and a
 * deleted one stops appearing, while `fixtures.ts` stays a file of constants.
 */
export function allHarnesses(seed: Seed = "all"): Harness[] {
  return dedupeByRef([...seeded(mockHarnesses, seed, harnessRef), ...created.harnesses], harnessRef).filter((row) =>
    isLive(harnessRef(row)),
  );
}

/** Records a written harness, so the next list read answers with it. */
export function saveHarness(row: Harness): Harness {
  const at = created.harnesses.findIndex((existing) => harnessRef(existing) === harnessRef(row));
  if (at === -1) created.harnesses.push(row);
  else created.harnesses[at] = row;
  deleted.delete(harnessRef(row));
  return row;
}

export function allAgentTemplates(seed: Seed = "all"): AgentTemplate[] {
  return dedupeByRef(
    [...seeded(mockAgentTemplates, seed, agentTemplateRef), ...created.agentTemplates],
    agentTemplateRef,
  ).filter((row) => isLive(agentTemplateRef(row)));
}

export function saveAgentTemplate(row: AgentTemplate): AgentTemplate {
  const at = created.agentTemplates.findIndex(existing => existing.ref === row.ref);
  if (at === -1) created.agentTemplates.push(row); else created.agentTemplates[at] = row;
  deleted.delete(agentTemplateRef(row));
  return row;
}

export function allAgents(seed: Seed = "all"): Agent[] {
  return dedupeByRef([...seeded(mockAgents, seed, row => row.ref), ...created.agents], row => row.ref).filter(row => isLive(`Agent:${row.ref}`));
}
export function saveAgent(row: Agent): Agent {
  const at = created.agents.findIndex(existing => existing.ref === row.ref);
  if (at === -1) created.agents.push(row); else created.agents[at] = row;
  deleted.delete(`Agent:${row.ref}`);
  return row;
}

// ---------------------------------------------------------------------------
// Agent instance shares
// ---------------------------------------------------------------------------

/**
 * A conversation's share as the fixture keeps it: the record, and the turn it
 * was shared at, which is what says whether the conversation has moved on.
 */
export interface MockInstanceShare extends Omit<AgentInstanceShare, "outOfDate"> {
  headTaskId: string;
}

/**
 * Where shares live between page loads.
 *
 * `sessionStorage` because a share is created on one page and *spent* on
 * another, which is a full page load — a module variable would mean the link
 * stopped existing at the moment it was used, and the one flow this exists to
 * support would be the one flow it could not serve.
 */
const INSTANCE_SHARES_KEY = "kagent.mock.instanceShares";

export const SEEDED_INSTANCE_SHARE_TOKEN = "mock-instance-token-seed";
export const SEEDED_FORK_SHARE_TOKEN = "mock-instance-token-fork-seed";

/**
 * A read-only share issued before this tab opened.
 *
 * Seeded so a link can be *spent* without first being created: opening one is a
 * full page load, and the flow this exists to support is the one where somebody
 * was sent a link last week.
 */
export const SEEDED_INSTANCE_SHARE: MockInstanceShare = {
  id: "mock-instance-share-seed",
  agentInstanceId: "b28e4f13-5c66-4d90-8f2b-77a1e9c34d05",
  token: SEEDED_INSTANCE_SHARE_TOKEN,
  allowFork: false,
  headTaskId: "",
  sharedAt: "2026-08-01T09:00:00Z",
  createdAt: "2026-08-01T09:00:00Z",
};

/**
 * A share issued before this tab opened that lets its reader continue.
 *
 * Seeded for the reason the read-only one is. It was shared at the seeded
 * transcript's latest turn, so it starts up to date.
 */
export const SEEDED_FORK_SHARE: MockInstanceShare = {
  id: "mock-instance-share-fork-seed",
  agentInstanceId: "6f1c9d20-1b7a-4a1e-9a3f-2c0d8e5b1a44",
  token: SEEDED_FORK_SHARE_TOKEN,
  allowFork: true,
  headTaskId: "seed-task-1",
  sharedAt: "2026-08-02T09:00:00Z",
  createdAt: "2026-08-02T09:00:00Z",
};

export function readInstanceShares(): MockInstanceShare[] {
  try {
    const stored = window.sessionStorage.getItem(INSTANCE_SHARES_KEY);
    // Absent, not empty: a tab that has stopped a seeded share stores what is
    // left, and re-seeding it there would make stopping impossible to observe.
    if (stored === null) return [SEEDED_INSTANCE_SHARE, SEEDED_FORK_SHARE];
    return JSON.parse(stored) as MockInstanceShare[];
  } catch {
    return [];
  }
}

function writeInstanceShares(rows: MockInstanceShare[]): void {
  try {
    window.sessionStorage.setItem(INSTANCE_SHARES_KEY, JSON.stringify(rows));
  } catch {
    // Storage can be refused; the list is then empty for this load, which is the
    // same answer as a tab that has shared nothing.
  }
}

/** Shares a conversation at `headTaskId`. A conversation has at most one share. */
export function createInstanceShare(
  agentInstanceId: string,
  headTaskId: string,
  allowFork: boolean,
): MockInstanceShare | undefined {
  const existing = readInstanceShares();
  if (existing.some((share) => share.agentInstanceId === agentInstanceId)) return undefined;
  const now = new Date().toISOString();
  const serial = existing.length + 1;
  const share: MockInstanceShare = {
    id: `mock-share-${serial}`,
    agentInstanceId,
    // Obviously fake, and unlike any other in the tab.
    token: `mock-instance-token-${serial}-${Date.now().toString(36)}`,
    allowFork,
    headTaskId,
    sharedAt: now,
    createdAt: now,
  };
  writeInstanceShares([...existing, share]);
  return share;
}

/** Applies `change` to a share, or returns `undefined` when there is none. */
export function updateInstanceShare(
  shareId: string,
  change: Partial<Pick<MockInstanceShare, "allowFork" | "headTaskId" | "sharedAt">>,
): MockInstanceShare | undefined {
  const existing = readInstanceShares();
  const current = existing.find((share) => share.id === shareId);
  if (!current) return undefined;
  const next = { ...current, ...change };
  writeInstanceShares(existing.map((share) => (share.id === shareId ? next : share)));
  return next;
}

/** The share a token names, or `undefined` — which is a refusal, not an empty read. */
export function instanceShareForToken(token: string): MockInstanceShare | undefined {
  return readInstanceShares().find((share) => share.token === token);
}

export function revokeInstanceShare(shareId: string): boolean {
  const existing = readInstanceShares();
  const remaining = existing.filter((share) => share.id !== shareId);
  if (remaining.length === existing.length) return false;
  writeInstanceShares(remaining);
  return true;
}

// ---------------------------------------------------------------------------
// Agent instances
// ---------------------------------------------------------------------------

/** The UUID used to address a conversation. */
export const agentInstanceRef = (row: AgentInstance) => row.id;

/**
 * Every instance, with anything suspend or resume has done to it folded in.
 *
 * Deduped the same way agents are, and for the same reason: a lifecycle operation
 * is recorded as a new entry rather than by mutating the fixture, so the list shows
 * the new state while `fixtures.ts` stays a file of constants. Without the dedupe a
 * suspended instance would appear twice — once running and once suspended — which
 * is the most confusing possible answer to "did that work?".
 */
export function allAgentInstances(): AgentInstance[] {
  return dedupeByRef(
    [...mockAgentInstances, ...created.agentInstances],
    agentInstanceRef,
  ).filter((row) => isLive(agentInstanceRef(row)));
}

/** Records what a lifecycle operation left behind, and answers with it. */
export function saveAgentInstance(row: AgentInstance): AgentInstance {
  const ref = agentInstanceRef(row);
  const at = created.agentInstances.findIndex(
    (existing) => agentInstanceRef(existing) === ref,
  );
  if (at === -1) created.agentInstances.push(row);
  else created.agentInstances[at] = row;
  return row;
}

// ---------------------------------------------------------------------------
// Checkpoints
// ---------------------------------------------------------------------------

/**
 * A saved turn boundary, kept the way the controller keeps one.
 *
 * `headTaskId` is the whole point of storing these rather than inventing a
 * checkpoint per fork: it is what ties a boundary back to a message in the
 * transcript, so a page that reloads still marks the messages that were saved.
 */
export interface MockCheckpoint {
  id: string;
  agentInstanceId: string;
  /** Never empty, as the controller's column is not. See `generatedCheckpointName`. */
  name: string;
  headTaskId: string;
  createdAt: string;
}

/**
 * What the controller calls a boundary nobody has named.
 *
 * Its shape matters, not just its uniqueness: it is what a fork of an unnamed boundary
 * is titled, so a fixture inventing something friendlier would show a conversation list
 * this backend never produces. Mirrors `defaultCheckpointName` in the controller.
 */
export function generatedCheckpointName(
  row: Pick<MockCheckpoint, "agentInstanceId" | "headTaskId">,
): string {
  return `${row.agentInstanceId}-${row.headTaskId}`;
}

/**
 * One boundary already saved against the seeded conversation.
 *
 * So the conversation has a checkpointed message to render, and a fork to start from, before
 * anybody presses anything — the same reason `SEEDED_INSTANCE_SHARE` exists.
 */
export const SEEDED_CHECKPOINT: MockCheckpoint = {
  id: "3f5b1c88-91d2-4a0e-b7c6-5d1f0a2e9b34",
  agentInstanceId: "6f1c9d20-1b7a-4a1e-9a3f-2c0d8e5b1a44",
  name: "6f1c9d20-1b7a-4a1e-9a3f-2c0d8e5b1a44-seed-task-1",
  headTaskId: "seed-task-1",
  createdAt: "2025-01-04T10:15:00Z",
};

/**
 * A second seeded boundary, there to be deleted.
 *
 * On another conversation, so deleting it races nothing that forks the seeded one —
 * the fixture suite runs every operation at once.
 */
export const DISPOSABLE_CHECKPOINT: MockCheckpoint = {
  id: "8c2d9f14-6b03-4e77-90a5-1c7e3b8d2f60",
  agentInstanceId: "2b6e0c45-8a71-4f39-9d02-3c85f1a7e6d0",
  name: "2b6e0c45-8a71-4f39-9d02-3c85f1a7e6d0-seed-task-2",
  headTaskId: "seed-task-2",
  createdAt: "2025-01-04T10:20:00Z",
};

/**
 * Kept in `sessionStorage`, beside the transcripts.
 *
 * A module array would have brought a deleted boundary back on reload while the
 * controller keeps it gone — the fixture contradicting what it stands in for. `null`
 * means "never written", so a tab that has deleted the seeded rows keeps them deleted.
 */
const CHECKPOINTS_KEY = "kagent.mock.checkpoints";

function readAll(): MockCheckpoint[] {
  try {
    const stored = window.sessionStorage.getItem(CHECKPOINTS_KEY);
    if (stored === null) return [SEEDED_CHECKPOINT, DISPOSABLE_CHECKPOINT];
    return JSON.parse(stored) as MockCheckpoint[];
  } catch {
    return [];
  }
}

function writeAll(rows: MockCheckpoint[]): void {
  try {
    window.sessionStorage.setItem(CHECKPOINTS_KEY, JSON.stringify(rows));
  } catch {
    // Storage can be refused; the list is then whatever this load seeded, which is
    // the same answer as a tab that has saved nothing.
  }
}

/** Every boundary saved against one conversation. */
export function readCheckpoints(agentInstanceId: string): MockCheckpoint[] {
  return readAll().filter((row) => row.agentInstanceId === agentInstanceId);
}

export function checkpointById(id: string): MockCheckpoint | undefined {
  return readAll().find((row) => row.id === id);
}

export function saveCheckpoint(row: MockCheckpoint): MockCheckpoint {
  writeAll([...readAll(), row]);
  return row;
}

/**
 * Retitles one. An empty name restores the generated default, as the controller does.
 *
 * Answers the stored row rather than nothing, because after an empty name that row is
 * the only place the new title exists.
 */
export function renameCheckpoint(id: string, name: string): MockCheckpoint | undefined {
  const rows = readAll();
  const row = rows.find((saved) => saved.id === id);
  if (!row) return undefined;
  const renamed = { ...row, name: name || generatedCheckpointName(row) };
  writeAll(rows.map((saved) => (saved.id === id ? renamed : saved)));
  return renamed;
}

/** Removes one, the way `DeleteCheckpoint` releases the snapshot it was holding. */
export function deleteCheckpoint(id: string): boolean {
  const rows = readAll();
  const kept = rows.filter((row) => row.id !== id);
  if (kept.length === rows.length) return false;
  writeAll(kept);
  return true;
}

// ---------------------------------------------------------------------------
// Egress policies
// ---------------------------------------------------------------------------

const egressKey = (row: { ref: string }) => `EgressPolicy:${row.ref}`;

export function allEgressPolicies(): EgressPolicy[] {
  return dedupeByRef([...mockEgressPolicies, ...created.egressPolicies], (row) => row.ref).filter((row) =>
    isLive(egressKey(row)),
  );
}

/** Records a write, bumping `resourceVersion` the way the API server does. */
export function saveEgressPolicy(row: EgressPolicy): EgressPolicy {
  deleted.delete(egressKey(row));
  const previous = Number(allEgressPolicies().find((existing) => existing.ref === row.ref)?.resource.metadata.resourceVersion ?? 0);
  const saved = {
    ...row,
    resource: { ...row.resource, metadata: { ...row.resource.metadata, resourceVersion: String(previous + 1) } },
  };
  const at = created.egressPolicies.findIndex((existing) => existing.ref === row.ref);
  if (at === -1) created.egressPolicies.push(saved);
  else created.egressPolicies[at] = saved;
  return saved;
}

export function deleteEgressPolicy(row: EgressPolicy): void {
  created.egressPolicies = created.egressPolicies.filter((existing) => existing.ref !== row.ref);
  markDeleted(egressKey(row));
}

/** Catalog entries have no namespace, and two kinds can share a name. */
const catalogKey = ({ kind, name }: Pick<CatalogEntry, "kind" | "name">) => `catalog/${kind}/${name}`;

export function allCatalogEntries(seed: Seed = "all"): CatalogEntry[] {
  return dedupeByRef([...seeded(mockCatalog, seed, catalogKey), ...created.catalog], catalogKey).filter((row) => isLive(catalogKey(row)));
}

/** Records a write and gives the entry its next revision, as the gateway does. */
export function saveCatalogEntry(entry: Pick<CatalogEntry, "kind" | "name" | "spec">): CatalogEntry {
  const key = catalogKey(entry);
  const previous = allCatalogEntries().find((row) => catalogKey(row) === key);
  // An MCPServer's revision is opaque, and each of its servers says where it is kept.
  const revision = entry.kind === "MCPServer" ? `${previous?.revision ?? "0"}+` : String(Number(previous?.revision ?? 0) + 1);
  const spec = entry.kind === "MCPServer"
    ? { ...(entry.spec as object), servers: (entry.spec as { servers: object[] }).servers.map((server) => ({ ...server, source: "database", revision: "1" })) }
    : entry.spec;
  const saved: CatalogEntry = { ...entry, spec, source: entry.kind === "MCPServer" ? undefined : "database", revision };
  deleted.delete(key);
  created.catalog = [...created.catalog.filter((row) => catalogKey(row) !== key), saved];
  return saved;
}

export function deleteCatalogEntry(entry: Pick<CatalogEntry, "kind" | "name">): void {
  created.catalog = created.catalog.filter((row) => catalogKey(row) !== catalogKey(entry));
  markDeleted(catalogKey(entry));
}
