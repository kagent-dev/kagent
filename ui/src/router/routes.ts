import { writeToolSearch } from "@/components/mcp/toolSearch";
import { isCatalogReference } from "@/api/domain/catalog";
import type { ObjectReference } from "@/api/domain/agentTemplates";

/**
 * Every route path in one place, so links are never hand-written strings and a
 * rename is a single edit.
 */
export const paths = {
  dashboard: "/",
  login: "/login",

  // Named Agent definitions own configuration and group their conversations.
  agents: "/agents",
  /** A static segment, so it outranks `agentDetail`'s `/agents/:id`. */
  agentNew: "/agents/new",
  /** One Kubernetes Agent, listing its conversations. */
  agent: "/agents/:namespace/:name",
  agentEdit: "/agents/:namespace/:name/edit",
  /*
   * A conversation with this agent that does not exist yet.
   *
   * Addressed by the *agent* rather than by an instance, because there is no instance
   * — that is the whole point. Clicking "New conversation" used to call
   * `CreateAgentInstance` and navigate to the result, so every visit that changed its
   * mind left a permanent empty conversation behind. The live cluster carries nine of
   * them, all unnamed, all with no messages, and each holding a prepared revision that
   * is not collected when the last instance referencing it goes.
   *
   * So the instance is created by the first message instead, and this route is where a
   * reader waits in the meantime. It redirects to `agentConversation` as soon as the create
   * returns.
   */
  agentNewConversation: "/agents/:namespace/:name/new",
  /*
   * Conversations that belong to no agent.
   *
   * A single flat address rather than one beneath an agent, because there is no agent
   * to put it under — that is the whole condition. Two segments, so it cannot collide
   * with `/agents/:id`: `unmapped` is a literal and an instance id is a
   * UUID, and the router is given this one first.
   */
  agentsUnmapped: "/agents/unmapped",
  /** Redirects to the conversation with its details dialog open; it was a page of the record. */
  agentDetail: "/agents/:id",
  /*
   * The conversation with one agent.
   *
   * No session segment, because there is nothing to put in one: the instance *is*
   * the conversation. The A2A gateway files every task under the instance as its
   * `contextId`, so a second conversation with the same template and harness is a
   * second instance rather than a second session under this one.
   */
  agentConversation: "/agents/:id/conversation",
  /** First steps for an empty install. A static segment, so it outranks `agentDetail`'s `/agents/:id`. */
  quickstart: "/agents/quickstart",

  /*
   * Agent templates: the behaviour half an agent is cut from.
   *
   * Below the agents in the navigation because that is the order a reader meets
   * them — you come looking for an agent, and a template is what one is made of.
   */
  agentTemplates: "/agent-templates",
  agentTemplateNew: "/agent-templates/new",
  /** Not a route of its own: the prefix every harness page sits under, for the nav. */
  harnesses: "/harnesses",
  harnessNew: "/harnesses/new",
  /** After `new`, whose single static segment must win over this pattern. */
  harnessEdit: "/harnesses/:namespace/:name/edit",
  /** One harness, read-only. Two segments after `harnesses`, so `new` cannot match it. */
  harness: "/harnesses/:namespace/:name",
  /*
   * One template, read first.
   *
   * After `new`, whose single static segment must win over this pattern.
   *
   * This address used to be the edit form, so clicking a row to *look* at a
   * template dropped the reader into a page of inputs with Save waiting. It is a
   * details page now, with editing as a mode of it — there is no separate edit
   * address, because "am I reading or writing this" is a state of the page rather
   * than a place to be.
   */
  agentTemplateDetail: "/agent-templates/:namespace/:name",

  models: "/models",
  modelNew: "/models/new",
  modelDetail: "/models/:namespace/:name",
  modelEdit: "/models/:namespace/:name/edit",

  mcpServers: "/mcp-servers",
  mcpServerNew: "/mcp-servers/new",
  /** One MCP server and the tools it reports. */
  mcpServer: "/mcp-servers/:namespace/:name",

  // Catalog entries have no namespace, and a model's name can hold "/" and "*".
  catalogModel: "/catalog/models/:name",
  catalogModelEdit: "/catalog/models/:name/edit",
  catalogMcpServer: "/catalog/mcp-servers/:name",
  catalogMcpServerEdit: "/catalog/mcp-servers/:name/edit",
  // Apart from the entries, so none can have a name that is this page's address.
  catalogModelNew: "/catalog/new/model",
  catalogVirtualModelNew: "/catalog/new/virtual-model",
  catalogMcpServerNew: "/catalog/new/mcp-server",

  // One page for every policy kind, with a tab per kind.
  policies: "/policies",
  egressPolicyNew: "/policies/egress/new",
  egressPolicyDetail: "/policies/egress/:namespace/:name",
  egressPolicyEdit: "/policies/egress/:namespace/:name/edit",

  prompts: "/prompts",
  promptNew: "/prompts/new",
  promptDetail: "/prompts/:namespace/:name",
  promptEdit: "/prompts/:namespace/:name/edit",

  scheduledRuns: "/schedules",
  scheduledRunNew: "/schedules/new",
  scheduledRun: "/schedules/:id",
  scheduledRunEdit: "/schedules/:id/edit",

  substrate: "/substrate",

  settings: "/settings",

  appDetail: "/apps/:appName",

  /*
   * A conversation opened through a share link.
   *
   * Addressed by the instance, because the instance *is* the conversation. The
   * token is in the path because it is the whole credential, and one a reader
   * forwards by copying the address bar.
   */
  sharedAgent: "/shared/agent/:id/:token",
} as const;

/**
 * Where the templates list actually is.
 *
 * `paths.agentTemplates` is a redirect, kept so an address somebody already has still
 * resolves. Navigating through it from inside the app costs a render on a URL that is
 * replaced immediately — and anything watching the address, a test most of all, can
 * lose the race against that replacement and wait for a URL that no longer exists.
 * This is the address the reader ends up at, so it is the one to navigate to.
 */
export const agentTemplatesTab = `${paths.agents}?tab=templates`;

/** The harnesses tab of the agents page. */
export const harnessesTab = `${paths.agents}?tab=harnesses`;

/** The About tab of the settings page. */
export const aboutTab = `${paths.settings}?tab=about`;

/** The egress tab of the policies page. */
export const egressPoliciesTab = `${paths.policies}?tab=egress`;

/**
 * On a conversation, opens its Conversation details dialog.
 *
 * In the address rather than in component or history state, so a reload, Back, a
 * back link and the old `/agents/:id` redirect all agree with what is on screen.
 */
export const CONVERSATION_DETAILS_PARAM = "details";

/**
 * Query parameters that follow a reader from page to page: the mock backend's scenario
 * (`MOCK_SCENARIO_PARAM`, which this module does not import so that routing never pulls
 * in the mock layer).
 */
export const STICKY_QUERY_PARAMS: readonly string[] = ["mock"];

/** An address split into the parts `<Navigate>` and `navigate` take; it may carry a query. */
function splitHref(href: string): { pathname: string; search: string; hash: string } {
  const url = new URL(href, "http://app.invalid");
  return { pathname: url.pathname, search: url.search, hash: url.hash };
}

/**
 * Where to send a reader to see one conversation's details.
 *
 * `own` is the app's conversation address, whose page opens the dialog from `?details`.
 * A distribution that serves the conversation elsewhere (`served`) gets its address back
 * unchanged: nothing there reads that parameter, and its query is its own. Otherwise
 * `search` is merged into `own`'s query — only the `keep` parameters, when given — and
 * `details` is set.
 */
export function conversationDetailsTo(
  own: string,
  search = "",
  { served, keep }: { served?: string; keep?: readonly string[] } = {},
) {
  if (served && served !== own) return splitHref(served);
  const to = splitHref(own);
  const params = new URLSearchParams(to.search);
  new URLSearchParams(search).forEach((value, key) => {
    if (!keep || keep.includes(key)) params.set(key, value);
  });
  params.set(CONVERSATION_DETAILS_PARAM, "");
  return { ...to, search: `?${params}` };
}

/** The `groupKind` of a catalog MCP server. */
const CATALOG_MCP_SERVER = "MCPServer.api.kagent.dev";

/** The query parameter naming an MCP server's kind on its details page. */
export const MCP_SERVER_KIND_PARAM = "kind";

/**
 * An MCP server's details page. The kind is in the query, since two kinds can share a
 * namespace and name. `tool` opens it searched to exactly that tool.
 */
export function mcpServerTo(server: { namespace: string; name: string; groupKind: string }, tool?: string) {
  // Agents do not report a catalog server's tools, so its page has none to search.
  if (server.groupKind === CATALOG_MCP_SERVER) return { pathname: buildPath(paths.catalogMcpServer, server), search: "" };
  const search = new URLSearchParams({ [MCP_SERVER_KIND_PARAM]: server.groupKind });
  return {
    pathname: buildPath(paths.mcpServer, server),
    search: `?${tool ? writeToolSearch(search, { terms: [tool], exact: true }) : search}`,
  };
}

/** The page of the model a reference names: a catalog entry's, or a ModelConfig's. */
export function modelTo(ref: ObjectReference, ownerNamespace: string): string {
  return isCatalogReference(ref)
    ? buildPath(paths.catalogModel, { name: ref.name })
    : buildPath(paths.modelDetail, { namespace: ref.namespace || ownerNamespace, name: ref.name });
}

/** A tool server's details page, open on its Referenced by tab and searched to `template` when given. */
export function mcpServerReferencesTo(server: { namespace: string; name: string; groupKind: string }, template?: string) {
  const to = mcpServerTo(server, template);
  return { ...to, search: `${to.search}&tab=referenced-by` };
}

export function buildPath(
  path: string,
  params: Record<string, string | undefined>,
): string {
  return path.replace(/:([A-Za-z0-9_]+)/g, (_match, key: string) => {
    const value = params[key];
    if (value === undefined) {
      throw new Error(`buildPath: missing value for ":${key}" in "${path}"`);
    }
    return encodeURIComponent(value);
  });
}
