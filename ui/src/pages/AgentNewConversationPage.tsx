import { useMemo, useState } from "react";
import { Alert, Button, Space, Typography } from "antd";

const { Text } = Typography;
import { useTheme } from "@emotion/react";
import { useNavigate, useParams } from "react-router-dom";
import { PageFrame } from "@/components/Structure/PageFrame";
import { AgentRail } from "@/components/agent/AgentRail";
import { agentPageUrl } from "@/components/agent/agentUrl";
import { ConversationComposer } from "@/components/conversation/ConversationComposer";
import { AgentContextAside, agentSurfaceRow } from "@/components/conversation/AgentContextAside";
import { AgentContextPanel } from "@/components/conversation/AgentContextPanel";
import { buildPath, paths } from "@/router/routes";
import { apiClient, useAgentTakesFiles, useOwnAgentConversations } from "@/api";
import { randomId } from "@/api/randomId";
import { handOffFirstMessage } from "@/api/conversation/attachments";

/**
 * A conversation with an agent that has not been created yet.
 *
 * ## Why this page exists at all
 *
 * "New conversation" used to call `CreateAgentInstance` and navigate to the result, so the
 * instance existed the moment somebody clicked — and every visit that changed its mind
 * left an empty conversation behind for good. That is not hypothetical: the live
 * cluster carries nine of them, all unnamed, none with a single message, and the pool
 * ran out of workers twice during one afternoon's recording because of it. An instance
 * is not free — it holds a prepared revision, and deleting the last instance that
 * references a revision does not collect it.
 *
 * So the instance is created by the **first message**. Until then this is a page with a
 * composer and nothing behind it, which is exactly what the reader has.
 *
 * ## The two things this has to get right
 *
 * **The request id is minted once per draft, not once per send.** `CreateAgentInstance`
 * takes one for idempotency; minting a fresh one on a retry would turn a failed send
 * that actually succeeded into two conversations. It is reset only after a create
 * lands, when the next message belongs to a conversation that exists.
 *
 * **The message is handed to the conversation page rather than sent here.** Sending would mean
 * a second copy of the turn machinery living on a page that has no transcript to put
 * the result in. The text is handed over in memory and `AgentConversationPage` sends it once on
 * arrival — which also means the reader sees their own words in the transcript they
 * will keep reading, rather than watching them disappear from one page and reappear on
 * another.
 */
export function AgentNewConversationPage() {
  const theme = useTheme();
  const navigate = useNavigate();
  const { namespace, name } = useParams();

  const conversations = useOwnAgentConversations(namespace, name);
  const canAttach = useAgentTakesFiles(namespace && name && `${namespace}/${name}`);
  const rows = useMemo(() => conversations.data ?? [], [conversations.data]);

  const [isCreating, setCreating] = useState(false);
  const [error, setError] = useState<Error>();
  /*
   * The message the failed attempt was carrying.
   *
   * Kept so a retry does not ask the reader to type it again. The commonest failure
   * here is `ResourceExhausted: no free workers available`, which is about the cluster
   * rather than about anything they wrote — and losing their message to it would be
   * the page punishing them for the pool being full.
   */
  const [lastAttempt, setLastAttempt] = useState<{ text: string; files: File[] }>();

  /*
   * One id for this draft, however many times sending is attempted.
   *
   * Held in state rather than minted at send time so a retry after a failure that
   * actually reached the controller is recognised as the same request instead of
   * making a second conversation.
   */
  const [requestId] = useState(() => randomId());

  async function startWith(text: string, files: File[] = []): Promise<void> {
    if (!namespace || !name) return;
    setCreating(true);
    setError(undefined);
    setLastAttempt({ text, files });
    try {
      const created = await apiClient.agentInstances.create({
        agent: { namespace, name },
        requestId,
      });
      // Refreshed before leaving, so the rail on the page being navigated to already
      // lists this conversation rather than filling it in a moment later.
      await conversations.refresh();
      // Sent by the conversation page on arrival; see this file's note on why it is not sent here.
      handOffFirstMessage(created.id, { text, files });
      navigate(buildPath(paths.agentConversation, { id: created.id }), { replace: true, viewTransition: true });
    } catch (cause: unknown) {
      setError(cause instanceof Error ? cause : new Error(String(cause)));
      setCreating(false);
    }
  }

  return (
    // No heading. The rail names the agent immediately to the left, and the empty
    // state below says what sending will do — a title repeating both pushed the
    // composer down for nothing.
    <PageFrame>
      <div
        data-testid="agent-surface"
        css={{
          display: "flex",
          ...agentSurfaceRow,
          /*
           * `flex-start`, not `stretch`.
           *
           * Stretched, each sidebar is as tall as the whole conversation — and a sticky
           * element as tall as its scroll container has nowhere to stick, so on a long
           * conversation both rails scrolled away with the page. At `flex-start` they keep
           * their own height and stay put, which is the entire reason they are sticky.
           */
          alignItems: "flex-start",
        }}
      >
        {namespace ? (
          <AgentRail
            instanceRef={{}}
            agentTitle={{
              primary: name ?? namespace,
              secondary: namespace,
            }}
            agentHref={agentPageUrl({ namespace, name })}
            // From the URL, since there is no conversation here to read it from.
            agentRef={{ namespace: namespace ?? "", name }}
            instances={{ ...conversations, data: rows }}
          />
        ) : null}

        {/* Centred in the space it has rather than sitting at the top of it: this page
            is two lines and a box, and pinned to the top they read as the beginning of
            a page whose content failed to load. */}
        <Space
          orientation="vertical"
          size="middle"
          css={{
            display: "flex",
            flex: 1,
            minWidth: 0,
            justifyContent: "center",
            /*
             * Exactly the room there is, so nothing scrolls.
             *
             * It was `min-height: 70vh`, which with the header above it and this page's
             * own padding came to more than the window — so a page whose entire content
             * is one centred box had a scrollbar with nothing to scroll to. The same
             * measurement the conversation itself uses, for the same reason.
             */
            height: `calc(100vh - ${theme.layout.headerHeight}px - ${theme.space(12)})`,
          }}
        >
          {error ? (
            <Alert
              type="error"
              showIcon
              data-testid="new-conversation-error"
              title="Could not start this conversation"
              // The controller's own words. `ResourceExhausted: no free workers
              // available` is the one a reader can act on — it is the pool, not their
              // message, and it is the failure this page's whole reason for existing
              // makes rarer.
              description={
                <span css={{ display: "grid", gap: theme.space(2) }}>
                  <span>{error.message}</span>
                  {/* A worker frees the moment another conversation finishes, so the
                      same request often succeeds seconds later. The retry carries the
                      message that failed and reuses the same request id, so a failure
                      that actually reached the controller cannot become a second
                      conversation. */}
                  {lastAttempt ? (
                    <span>
                      <Button
                        size="small"
                        loading={isCreating}
                        onClick={() => void startWith(lastAttempt.text, lastAttempt.files)}
                        data-testid="new-conversation-retry"
                      >
                        Try again
                      </Button>
                    </span>
                  ) : null}
                </span>
              }
            />
          ) : null}

          <div
            data-testid="new-conversation-empty"
            css={{
              display: "grid",
              placeItems: "center",
              alignContent: "center",
              gap: theme.space(2),
              /* Enough to sit clear of the page's top, not enough to push the composer
                 toward the fold. It was 240, which left a gulf under two lines of
                 text and made the box the reader types into feel like an afterthought
                 at the bottom of an empty page. */
              minHeight: 120,
              paddingBlockEnd: theme.space(2),
              textAlign: "center",
            }}
          >
            {/* Which agent, said here as well as in the rail: this is the page's own
                subject, and a reader who has collapsed the rail would otherwise have
                nothing on screen naming what they are about to talk to. */}
            {name ? (
              <Text
                data-testid="new-conversation-agent"
                css={{ fontSize: 16, color: theme.color.text }}
              >
                {name}{" "}

              </Text>
            ) : null}
            <Text css={{ color: theme.color.textMuted, fontSize: 14 }}>
              Send a message to start a new conversation.
            </Text>
          </div>

          {/* Bounded: a field as wide as the window puts Send far from the words. */}
          <div
            data-testid="new-conversation-composer"
            css={{ width: "100%", maxWidth: 640, marginInline: "auto" }}
          >
            <ConversationComposer
              send={startWith}
              variant="inviting"
              canAttach={canAttach}
              // Disabled while creating, with the text left in place until the conversation page takes it.
              disabled={!namespace || !name || isCreating}
              keepDraftOnSend
              // This page is two lines of text and this box. Arriving with the caret
              // already in it is the difference between a page that is ready and one
              // that wants a click first for no reason it can explain.
              autoFocus
            />
          </div>
        </Space>

        {/* The same panel as the conversation page, without the conversation card: there is none yet. */}
        {namespace && name ? (
          <AgentContextAside>
            <AgentContextPanel agentRef={{ namespace, name }} />
          </AgentContextAside>
        ) : null}
      </div>
    </PageFrame>
  );
}
