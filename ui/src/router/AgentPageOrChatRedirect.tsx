import { Navigate, useLocation, useParams } from "react-router-dom";
import { AgentPage } from "@/pages/AgentPage";
import { agentUrl } from "@/components/agent/agentUrl";
import { useExtensionAgentLinks } from "@/appExtensions/hooks";
import { conversationDetailsTo } from "./routes";

const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;

/**
 * The `agent` route, which also catches `/agents/:id/chat` links from v1.0.x:
 * those send a UUID where the namespace goes. An Agent named `chat` opens unless
 * its namespace is also named like a UUID.
 */
export function AgentPageOrChatRedirect() {
  const { namespace = "", name } = useParams();
  const { search, hash } = useLocation();
  if (name === "chat" && UUID.test(namespace)) {
    return <Navigate to={{ pathname: "../conversation", search, hash }} relative="path" replace />;
  }
  return <AgentPage />;
}

/**
 * `/agents/:id`, which was a page of one conversation's record and is now the
 * Conversation details dialog over the conversation itself.
 *
 * To the conversation's address as a distribution serves it, when one is declared.
 *
 * TODO(remove-legacy): drop this redirect, `paths.agentDetail` and its route, the
 * `agentDetail` Playwright helper, the record test in `panels.spec.ts` that opens it,
 * and step 6 of the someone-else's-conversation test in `agent-page.spec.ts`;
 * removable in release v1.2.x.
 */
export function ConversationDetailsRedirect() {
  const { id } = useParams();
  const { search, hash } = useLocation();
  const links = useExtensionAgentLinks();
  const pathname = (id ? links?.conversation?.({ id }) : undefined) ?? agentUrl.conversation({ id });
  return <Navigate to={{ ...conversationDetailsTo(pathname, search), hash }} replace />;
}
