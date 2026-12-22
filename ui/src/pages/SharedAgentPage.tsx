import { useCallback, useRef, useState } from "react";
import { Alert, Button, Result, Skeleton, Typography } from "antd";
import { useTheme } from "@emotion/react";
import { GitFork } from "lucide-react";
import { useNavigate, useParams } from "react-router-dom";
import { PageFrame } from "@/components/Structure/PageFrame";
import { resourceIcons } from "@/components/common/resourceIcons";
import { ConversationTranscript } from "@/components/conversation/ConversationTranscript";
import { useAgentInstanceShareToken } from "@/api/shareToken";
import { apiClient, useApiResource } from "@/api";
import { isApiError } from "@/api/ApiError";
import { randomId } from "@/api/randomId";
import { agentUrl } from "@/components/agent/agentUrl";
import { useExtensionAgentLinks } from "@/appExtensions/hooks";
import { useConversation } from "@/api/hooks/useConversation";
import { autoTitleFrom, conversationTitle } from "@/components/agent-instances/instanceLabels";
import { messageSummary } from "@/components/conversation/messageText";

const { Text } = Typography;

export const CONTINUE_AS_FORK = "Continue conversation as a forked session";
export const NOT_FOUND_TITLE = "Conversation not found";
export const NOT_FOUND_DETAIL =
  "The requested conversation either doesn't exist or you don't have permission to access it.";

/**
 * Answers that end a fork request for good: its id names another fork, or one the
 * reader has since deleted.
 */
const SPENT_REQUEST_CODES: ReadonlySet<string> = new Set(["AlreadyExists", "FailedPrecondition"]);

const SHARED_NOTICE = "Shared with you. This is the conversation as it was when it was shared.";

/**
 * A conversation somebody shared, opened by the link they sent.
 *
 * ## What a share is
 *
 * A capability over the conversation as it was when its owner shared it. The
 * controller keeps a copy of the conversation up to that moment, and the link
 * reads the copy: nothing the owner says afterwards shows here until they update
 * the share. So this page has no live turn to follow, and nothing to reply to.
 *
 * The visitor still signs in as themselves: a share widens what one account may
 * read, it does not replace authentication.
 *
 * ## Continuing
 *
 * A link may also let its reader continue from the point it was shared at. That
 * makes a conversation of the reader's own: it needs the same permission starting
 * any conversation with this agent does, and nothing done in it reaches the
 * owner's.
 *
 * ## A link that opens nothing
 *
 * One that was never issued, was stopped, or has expired is answered the same way,
 * and so is one the reader may not use. The page says the same for all of them:
 * telling them apart would say whether a link ever existed.
 */
export function SharedAgentPage() {
  const theme = useTheme();
  const { token } = useParams<{ token: string }>();

  // The link carries no conversation id; the controller says which one it opens.
  const resolved = useApiResource(token ? ["agentInstances.shares.resolve", token] : null, () =>
    apiClient.agentInstances.shares.resolve(token ?? ""),
  );
  const id = resolved.data?.id;

  useAgentInstanceShareToken(id, token);

  // Keyed apart from the owner's own read of the same conversation, which
  // carries no grant.
  const instance = useApiResource(id ? ["agentInstances.get", id, "shared", token] : null, () =>
    apiClient.agentInstances.get(id ?? ""),
  );
  const agent = instance.data?.agent;
  const conversationRef = id && agent ? { id, agent } : undefined;

  const conversation = useConversation(conversationRef);
  const error = resolved.error ?? instance.error ?? conversation.historyError;
  const canFork = Boolean(instance.data?.share?.allowFork);

  const navigate = useNavigate();
  const links = useExtensionAgentLinks();
  const [isForking, setForking] = useState(false);
  const [forkError, setForkError] = useState<string>();
  /** Kept across attempts, so a retry continues the fork it began. */
  const forkRequest = useRef<string>(undefined);

  const fork = useCallback(async () => {
    if (isForking || !token) return;
    const requestId = (forkRequest.current ??= randomId());
    setForking(true);
    setForkError(undefined);
    try {
      const forked = await apiClient.agentInstances.shares.fork(token, requestId);
      forkRequest.current = undefined;
      navigate(links?.conversation?.({ id: forked.id }) ?? agentUrl.conversation({ id: forked.id }));
    } catch (cause: unknown) {
      if (isApiError(cause) && SPENT_REQUEST_CODES.has(cause.code ?? "")) {
        forkRequest.current = undefined;
      }
      setForkError(cause instanceof Error ? cause.message : String(cause));
    } finally {
      setForking(false);
    }
  }, [isForking, links, navigate, token]);

  if (error) {
    return (
      <PageFrame title={NOT_FOUND_TITLE} icon={resourceIcons.agent}>
        <Result
          status="404"
          title={NOT_FOUND_TITLE}
          subTitle={NOT_FOUND_DETAIL}
          data-testid="shared-agent-error"
        />
      </PageFrame>
    );
  }

  const firstFromOwner = conversation.messages.find((message) => message.role === "user");
  const autoTitle = autoTitleFrom(firstFromOwner && messageSummary(firstFromOwner));
  const title = instance.data
    ? conversationTitle(instance.data, autoTitle, conversation.messages.length === 0)
    : "Shared conversation";
  const isLoading = !instance.data || conversation.isLoadingHistory;

  return (
    <PageFrame
      title={title}
      icon={resourceIcons.agent}
      // Said on the page, not only in the URL: a reader who was sent a link has
      // no other way to know this is somebody else's conversation.
      description={<span data-testid="shared-agent-notice">{SHARED_NOTICE}</span>}
    >
      {forkError ? (
        <Alert
          type="error"
          showIcon
          closable
          onClose={() => setForkError(undefined)}
          data-testid="shared-agent-fork-error"
          title="Could not continue this conversation"
          description={forkError}
          css={{ marginBottom: theme.space(4) }}
        />
      ) : null}

      {isLoading ? (
        <Skeleton active paragraph={{ rows: 6 }} data-testid="shared-agent-loading" />
      ) : (
        <>
          <div
            data-testid="shared-agent-transcript"
            css={{
              display: "flex",
              flexDirection: "column",
              minHeight: 0,
              height: `calc(100vh - ${theme.layout.headerHeight}px - ${theme.space(60)})`,
            }}
          >
            <ConversationTranscript conversation={conversation} conversationId={id} readOnly />
          </div>
          {/* Where the reply box would be, because it is what stands in for one. */}
          <div css={{ display: "flex", justifyContent: "center", marginTop: theme.space(4) }}>
            {canFork ? (
              <Button
                type="primary"
                icon={<GitFork size={14} aria-hidden />}
                loading={isForking}
                onClick={() => void fork()}
                data-testid="shared-agent-continue"
              >
                {CONTINUE_AS_FORK}
              </Button>
            ) : (
              <Text type="secondary" data-testid="shared-agent-read-only">
                This shared conversation is read-only.
              </Text>
            )}
          </div>
        </>
      )}
    </PageFrame>
  );
}
