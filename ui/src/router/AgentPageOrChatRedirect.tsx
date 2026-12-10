import { Navigate, useLocation, useParams } from "react-router-dom";
import { AgentPage } from "@/pages/AgentPage";
import { agentUrl, useConversationUrl } from "@/components/agent/agentUrl";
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
 * A distribution that serves conversations itself gets its own address, unchanged.
 *
 * TODO(remove-legacy): drop this redirect, `paths.agentDetail` and its route, the
 * `agentDetail` Playwright helper, the record test in `panels.spec.ts` that opens it,
 * and step 6 of the someone-else's-conversation test in `agent-page.spec.ts`;
 * removable in release v1.2.x.
 */
export function ConversationDetailsRedirect() {
  const { id } = useParams();
  const { search, hash } = useLocation();
  const own = agentUrl.conversation({ id });
  const served = useConversationUrl()({ id });
  const to = conversationDetailsTo(own, search, { served });
  return <Navigate to={served !== own ? to : { ...to, hash: to.hash || hash }} replace />;
}
