import { useCallback, useMemo, useRef, useState } from "react";
import { Alert, Skeleton, Typography } from "antd";
import { useTheme } from "@emotion/react";
import { useNavigate, useParams } from "react-router-dom";
import { PageFrame } from "@/components/Structure/PageFrame";
import { resourceIcons } from "@/components/common/resourceIcons";
import { ConversationTranscript } from "@/components/conversation/ConversationTranscript";
import { useAgentInstanceShareToken } from "@/api/shareToken";
import { apiClient, useAgentInstance, type Checkpoint } from "@/api";
import { isApiError } from "@/api/ApiError";
import { randomId } from "@/api/randomId";
import { agentUrl } from "@/components/agent/agentUrl";
import { useExtensionAgentLinks } from "@/appExtensions/hooks";
import { checkpointsByMessage } from "@/components/conversation/messageCheckpoints";
import { useConversation } from "@/api/hooks/useConversation";
import { useLiveTranscript } from "@/api/hooks/useLiveTranscript";
import {
  autoTitleFrom,
  conversationTitle,
  shortInstanceId,
} from "@/components/agent-instances/instanceLabels";
import { messageSummary } from "@/components/conversation/messageText";

const { Text } = Typography;

const NO_MARKS: ReadonlyMap<string, string> = new Map();

/**
 * Answers that end a fork request for good: its id names another fork, or one the
 * reader has since deleted.
 */
const SPENT_REQUEST_CODES: ReadonlySet<string> = new Set(["AlreadyExists", "FailedPrecondition"]);

/**
 * A conversation somebody shared, opened by the link they sent.
 *
 * ## What a share is
 *
 * A capability. The owner creates a token from their own conversation, and whoever
 * holds it can read that conversation — the controller resolves the token to the
 * owner and answers as though the owner had asked, while keeping the visitor's own
 * identity for the record. The visitor still signs in as themselves: a share widens
 * what one account may read, it does not replace authentication, and an
 * unauthenticated request carrying a token is refused.
 *
 * The gRPC interceptor validates the instance share token, and the A2A gateway reads
 * that instance as the share's owner. That is required because instances are scoped
 * to their creator; reading one as the visitor would find nothing.
 *
 * ## Forking
 *
 * A link may also let its reader fork from one snapshot the owner chose. The
 * controller says so on the conversation itself, because a reader cannot list the
 * owner's snapshots. The fork is the reader's own conversation: it needs the same
 * permission starting any conversation with this agent does, and nothing done in
 * it reaches the owner's.
 */
export function SharedAgentPage() {
  const theme = useTheme();
  const { id, token } = useParams<{
    id: string;
    token: string;
  }>();

  // Before the read below, and that ordering is load-bearing: the conversation client reads
  // the registered token when it builds a call, and registering after the first
  // request has gone means an unauthenticated read that looks like success.
  useAgentInstanceShareToken(id, token);

  const instance = useAgentInstance(id);
  const conversationRef = id && instance.data?.agent ? { id, agent: instance.data.agent } : undefined;

  const conversation = useConversation(conversationRef);
  const error = instance.error ?? conversation.historyError;

  /*
   * The one snapshot this link may fork from, drawn where the owner saved it.
   *
   * Built from what the conversation read returned, as the record the transcript
   * expects, so the boundary is marked exactly as it is on the owner's page.
   */
  const grant = instance.data?.share;
  const forkCheckpointId = grant?.forkCheckpointId;
  const forkHeadTaskId = grant?.forkHeadTaskId;
  const forkCheckpointName = grant?.forkCheckpointName;
  const forkCheckpoint = useMemo((): Checkpoint | undefined => {
    if (!id || !forkCheckpointId || !forkHeadTaskId) return undefined;
    return {
      id: forkCheckpointId,
      agentInstanceId: id,
      name: forkCheckpointName ?? "",
      headTaskId: forkHeadTaskId,
      state: "ready",
    };
  }, [id, forkCheckpointId, forkHeadTaskId, forkCheckpointName]);
  const checkpointsById = useMemo(
    () => new Map(forkCheckpoint ? [[forkCheckpoint.id, forkCheckpoint]] : []),
    [forkCheckpoint],
  );
  const checkpointByMessage = useMemo(
    () => checkpointsByMessage(conversation.messages, forkCheckpoint ? [forkCheckpoint] : [], NO_MARKS),
    [conversation.messages, forkCheckpoint],
  );

  const navigate = useNavigate();
  const links = useExtensionAgentLinks();
  const [isForking, setForking] = useState(false);
  const [forkError, setForkError] = useState<string>();
  /*
   * One request id for every attempt until a fork succeeds.
   *
   * The controller keys a fork on it, so pressing Fork again after a failure
   * continues the fork already begun rather than starting a second one.
   */
  const forkRequest = useRef<string>(undefined);

  const fork = useCallback(
    async (checkpointId: string) => {
      if (isForking) return;
      const requestId = (forkRequest.current ??= randomId());
      setForking(true);
      setForkError(undefined);
      try {
        const forked = await apiClient.agentInstances.checkpoints.fork(checkpointId, undefined, {
          requestId,
          shareToken: token,
        });
        forkRequest.current = undefined;
        navigate(links?.conversation?.({ id: forked.id }) ?? agentUrl.conversation({ id: forked.id }));
      } catch (cause: unknown) {
        // The controller will never accept this request again, so the next press
        // starts a new one. Any other failure keeps the id: the fork may have
        // begun, and the same request finishes it, even after the link is revoked.
        if (isApiError(cause) && SPENT_REQUEST_CODES.has(cause.code ?? "")) {
          forkRequest.current = undefined;
        }
        setForkError(cause instanceof Error ? cause.message : String(cause));
      } finally {
        setForking(false);
      }
    },
    [isForking, links, navigate, token],
  );

  // Keep up with messages the owner sends while this page is open.
  useLiveTranscript(conversation.refreshTranscript, {
    enabled: Boolean(conversationRef),
    isBusy: conversation.phase === "streaming",
  });

  /*
   * Called what its owner's page calls it: the name it was given, else a title
   * from its first message, else its short id. A reader shown only the id could
   * not tell which conversation they had been sent.
   */
  const firstFromOwner = conversation.messages.find((message) => message.role === "user");
  const autoTitle = autoTitleFrom(firstFromOwner && messageSummary(firstFromOwner));
  const title = instance.data
    ? conversationTitle(instance.data, autoTitle, conversation.messages.length === 0)
    : id
      ? `Conversation ${shortInstanceId(id)}`
      : "Shared conversation";

  return (
    <PageFrame
      title={title}
      icon={resourceIcons.agent}
      description={
        forkCheckpoint
          ? "A conversation with an agent, shared with you to read and fork."
          : "A conversation with an agent, shared with you to read."
      }
    >
      {/* Said on the page, not only in the URL. A reader who was sent a link has no
          other way to know that what they are looking at is somebody else's
          conversation, or why there is nowhere to reply. */}
      <Alert
        type="info"
        showIcon
        data-testid="shared-agent-notice"
        title={forkCheckpoint ? "Shared with you" : "Shared with you, read-only"}
        description={
          forkCheckpoint
            ? "You can fork it from the marked snapshot to continue in your own copy."
            : "You are reading this conversation through a share link. Shared links do not allow replies."
        }
        css={{ marginBottom: theme.space(4) }}
      />

      {forkError ? (
        <Alert
          type="error"
          showIcon
          closable
          onClose={() => setForkError(undefined)}
          data-testid="shared-agent-fork-error"
          title="Could not fork this conversation"
          description={forkError}
          css={{ marginBottom: theme.space(4) }}
        />
      ) : null}

      {error ? (
        <Alert
          type="error"
          showIcon
          data-testid="shared-agent-error"
          title="This share could not be opened"
          // The backend's own wording: a revoked token, an expired one and a
          // conversation that no longer exists are different problems for whoever
          // sent the link.
          description={error.message}
        />
      ) : instance.isLoading || conversation.isLoadingHistory ? (
        <Skeleton active paragraph={{ rows: 6 }} data-testid="shared-agent-loading" />
      ) : (
        // Bound the transcript height so long conversations scroll within it.
        <div
          data-testid="shared-agent-transcript"
          css={{
            display: "flex",
            flexDirection: "column",
            minHeight: 0,
            height: `calc(100vh - ${theme.layout.headerHeight}px - ${theme.space(48)})`,
          }}
        >
          <ConversationTranscript
            conversation={conversation}
            conversationId={id}
            readOnly
            checkpointsById={checkpointsById}
            checkpointByMessage={checkpointByMessage}
            // Fork and nothing else: the snapshot is the owner's to rename or delete.
            onFork={forkCheckpoint ? (checkpointId) => void fork(checkpointId) : undefined}
          />
        </div>
      )}

      <Text
        type="secondary"
        css={{ display: "block", marginTop: theme.space(4), fontSize: 12 }}
      >
        Shares can be revoked by whoever created them, and this link stops working
        when they are.
      </Text>
    </PageFrame>
  );
}
