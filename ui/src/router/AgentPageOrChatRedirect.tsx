import { Navigate, useLocation, useParams } from "react-router-dom";
import { AgentPage } from "@/pages/AgentPage";
import { agentUrl } from "@/components/agent/agentUrl";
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
 * TODO(remove-legacy): drop this redirect and `paths.agentDetail`; removable in release v1.2.x.
 */
export function ConversationDetailsRedirect() {
  const { id } = useParams();
  const { search, hash } = useLocation();
  return (
    <Navigate to={{ ...conversationDetailsTo(agentUrl.conversation({ id }), search), hash }} replace />
  );
}
