import { useCallback } from "react";
import { useExtensionAgentLinks } from "@/appExtensions/hooks";
import { conversationDetailsTo, paths } from "@/router/routes";

/** A conversation identified by UUID. */
export interface AgentInstanceRef { id: string; }

/**
 * Links to an instance's surfaces, from a ref that may not be complete yet.
 *
 * `buildPath` is the application's builder and throws on a missing value, which is
 * right for a caller that knows what it has. These are called from the rail, whose
 * route params are typed as possibly-undefined — so every link would need its own
 * guard first, and a missed one is a page that throws while rendering rather than a
 * link that goes nowhere. Falling back to the agents list is a link that goes
 * somewhere sensible.
 */
function fill(template: string, ref: Partial<AgentInstanceRef>): string {
  if (!ref.id) return paths.agents;
  return template.replace(":id", encodeURIComponent(ref.id));
}

/** A conversation's surface; its record is a dialog there. Its Agent's spec is at `paths.agentEdit`. */
export const agentUrl = {
  conversation: (ref: Partial<AgentInstanceRef>) => fill(paths.agentConversation, ref),
};

export interface AgentRef { namespace: string; name: string; }
export function agentPageUrl(ref: Partial<AgentRef>): string | undefined {
 if (!ref.namespace || !ref.name) return undefined;
 return paths.agent.replace(":namespace", encodeURIComponent(ref.namespace)).replace(":name", encodeURIComponent(ref.name));
}
export function agentNewConversationUrl(ref: Partial<AgentRef>): string | undefined {
 const base = agentPageUrl(ref);
 return base ? `${base}/new` : undefined;
}

/**
 * A conversation's address: the distribution's, when it declares `agentLinks.conversation`,
 * otherwise the app's own. Every surface that links to a conversation resolves it here.
 */
export function useConversationUrl(): (ref: Partial<AgentInstanceRef>) => string {
  const links = useExtensionAgentLinks();
  return useCallback(
    (ref) => (ref.id ? links.conversation?.({ id: ref.id }) : undefined) ?? agentUrl.conversation(ref),
    [links],
  );
}

/**
 * Where a rail row's "Conversation details" goes when its conversation is the page the
 * reader is on: that page's own dialog, through the address, so a reload keeps it.
 * Undefined for any other row, which opens a dialog of its own.
 */
export function openConversationDetailsTo(
  row: { id: string; href: string; isActive: boolean },
  search: string,
) {
  const own = agentUrl.conversation({ id: row.id });
  return row.isActive && row.href === own ? conversationDetailsTo(own, search) : undefined;
}
