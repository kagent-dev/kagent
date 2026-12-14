import { useCallback, useEffect, useState } from "react";
import { Alert, Button, Modal, Space, Switch, Table, Tooltip, Typography } from "antd";
import { useTheme } from "@emotion/react";
import { Copy, Trash2 } from "lucide-react";
import { apiClient, type AgentInstanceShare, type Checkpoint } from "@/api";
import { useAgentHarness } from "@/api/hooks/useAgentBuildingBlocks";
import { withBasePath } from "@/env";
import { buildPath, paths } from "@/router/routes";
import { copyText } from "@/components/common/copyText";
import { actionsColumnTitle } from "@/components/table/actionsColumnTitle";
import { snapshotLabel } from "./snapshotLabel";

const { Text } = Typography;

/** Build an absolute link to a shared conversation. */
function shareLink(id: string, token: string): string {
  const path = buildPath(paths.sharedAgent, { id, token });
  return `${window.location.origin}${withBasePath(path)}`;
}

/**
 * Links with the one just made at the top.
 *
 * The controller lists them oldest first. The link a reader came here to make, or
 * to revoke, is nearly always a recent one, and it should not sit under every link
 * made before it. A link with no timestamp keeps the controller's order, last.
 */
function newestFirst(shares: readonly AgentInstanceShare[]): AgentInstanceShare[] {
  const madeAt = (share: AgentInstanceShare) => Date.parse(share.createdAt) || 0;
  return shares
    .map((share, index) => ({ share, index }))
    .sort((a, b) => madeAt(b.share) - madeAt(a.share) || a.index - b.index)
    .map(({ share }) => share);
}

/** What a link lets its reader do, naming the snapshot when this page knows it. */
function accessLabel(
  share: AgentInstanceShare,
  checkpoints: readonly Checkpoint[] | undefined,
): string {
  if (!share.forkCheckpointId) return "Read-only";
  const checkpoint = checkpoints?.find((row) => row.id === share.forkCheckpointId);
  return checkpoint ? `Fork from “${snapshotLabel(checkpoint)}”` : "Fork from a snapshot";
}

/**
 * Where a link that allows forking would fork from.
 *
 * Only the conversation's own page can supply one: it is what knows the turns, the
 * snapshots and whether the agent is mid-reply.
 */
/** The snapshot of the latest finished turn. */
export interface LatestSnapshot {
  checkpoint: Checkpoint;
  /**
   * Removes the snapshot again. Present only when it was saved for this link, so
   * a link that could not be made does not leave it behind; a snapshot that was
   * already there is the owner's and is never removed here.
   */
  discard?: () => Promise<void>;
}

export interface ShareForkSource {
  /** The snapshot to fork from, when the dialog was opened from that snapshot. */
  checkpoint?: Checkpoint;
  /**
   * The snapshot of the latest finished turn, saved now if that turn has none.
   * Used when `checkpoint` is absent.
   */
  snapshotLatest?: () => Promise<LatestSnapshot>;
  /** Why a fork cannot be offered right now, in words for the reader. */
  unavailable?: string;
  /** The conversation's snapshots, so the list can name the one each link forks from. */
  checkpoints?: readonly Checkpoint[];
}

export const FORK_CONSENT =
  "Anyone with this link can fork a copy to continue on their own. The copy includes the agent's files and full history, not only what is visible here. That can include logins and keys that tools saved in the agent's home directory or workspace. Copies already made are not removed when you revoke the link or delete the snapshot.";

export const CUSTOM_IMAGE_WARNING =
  "This agent runs a custom image. If it uses the kagent Python runtime older than v1.0.2, earlier callers' credentials may be stored in the conversation and would be copied into forks. Rebuild the image with v1.0.2 or later before sharing.";

/** Shown where the dialog has no conversation state to fork from. */
const OPEN_TO_FORK = "Open the conversation to let people fork a copy.";

/**
 * Warns when the agent may run a Python runtime that stored callers' credentials.
 *
 * Its own component so the Harness is read only once somebody asks for a fork
 * link. An unreadable Harness warns too: not knowing is not the same as safe.
 */
function CustomImageWarning({ agent }: { agent?: string }) {
  const harness = useAgentHarness(agent);
  if (harness === undefined && agent) return null;
  const custom =
    !harness ||
    harness.runtime === "byo" ||
    (harness.runtime === "kagent" && Boolean(harness.workloadImage));
  if (!custom) return null;
  return (
    <Alert
      type="warning"
      showIcon
      data-testid="share-custom-image-warning"
      description={CUSTOM_IMAGE_WARNING}
    />
  );
}

export function ShareDialog({
  conversation,
  fork,
  open,
  onClose,
}: {
  /** The conversation being shared, which is an `AgentInstance`. */
  conversation: { id: string; agent?: string };
  /** Absent where links can only be read-only, such as the conversation list. */
  fork?: ShareForkSource;
  open: boolean;
  onClose: () => void;
}) {
  const theme = useTheme();
  const [allowFork, setAllowFork] = useState(Boolean(fork?.checkpoint));
  const forkUnavailable = !fork
    ? OPEN_TO_FORK
    : fork.checkpoint || fork.snapshotLatest
      ? undefined
      : (fork.unavailable ?? "There is no finished turn to fork from yet.");
  const forking = allowFork && !forkUnavailable;

  /**
   * `undefined` until the list has been read once.
   *
   * Derived rather than paired with an `isLoading` flag, because the flag would have
   * to be set from inside the effect that starts the read — a synchronous `setState`
   * in an effect, which cascades a render for something a value already answers.
   * "Not read yet" and "read, and empty" are different states and this is the
   * difference.
   */
  const [shares, setShares] = useState<AgentInstanceShare[]>();
  const [error, setError] = useState<string>();
  const [isCreating, setCreating] = useState(false);
  const [reloadToken, setReloadToken] = useState(0);

  /**
   * The link just created, held only until the dialog closes.
   *
   * The one moment the token exists to be shown: the controller keeps a digest, so
   * nothing can produce it again. Deliberately not persisted anywhere — a token in
   * storage is a credential outliving the page that was trusted with it.
   */
  const [freshLink, setFreshLink] = useState<string>();

  /** Which link was copied, and whether it worked. Kept against the link so a
      newly created one resets it. */
  const [copied, setCopied] = useState<{ link: string; ok: boolean }>();

  const reload = useCallback(() => setReloadToken((count) => count + 1), []);

  useEffect(() => {
    if (!open) return;
    let active = true;

    apiClient.agentInstances.shares
      .list(conversation.id)
      .then((next) => {
        if (!active) return;
        setShares(newestFirst(next));
        setError(undefined);
      })
      .catch((cause: unknown) => {
        if (!active) return;
        // A `NotFound` here means "not yours" as much as "not there": the controller
        // checks the instance belongs to the caller before listing. Said plainly
        // rather than shown as an empty list, which would read as "no links" to
        // somebody who has some.
        setShares([]);
        setError(cause instanceof Error ? cause.message : String(cause));
      });

    return () => {
      active = false;
    };
  }, [open, conversation.id, reloadToken]);

  async function create() {
    setCreating(true);
    setError(undefined);
    let latest: LatestSnapshot | undefined;
    try {
      // Before the link exists: a link naming a snapshot that failed to save would
      // be a link that forks nothing.
      if (forking && !fork?.checkpoint) latest = await fork?.snapshotLatest?.();
      const snapshot = forking ? (fork?.checkpoint ?? latest?.checkpoint) : undefined;
      const created = await apiClient.agentInstances.shares.create(
        conversation.id,
        snapshot ? { forkCheckpointId: snapshot.id } : undefined,
      );
      setFreshLink(shareLink(conversation.id, created.token));
      reload();
    } catch (cause: unknown) {
      // The snapshot was saved for a link that does not exist. Left behind, it
      // would be one the owner never asked for. Failing to remove it changes
      // nothing about why the link was not made, so that error is the one shown.
      await latest?.discard?.().catch((discardError: unknown) => {
        console.error("Could not remove the snapshot saved for the link:", discardError);
      });
      setError(cause instanceof Error ? cause.message : String(cause));
    } finally {
      setCreating(false);
    }
  }

  async function revoke(shareId: string) {
    setError(undefined);
    try {
      await apiClient.agentInstances.shares.revoke(shareId);
      // The link on screen may be the one just revoked, and a copy button for a dead
      // link is worse than none.
      setFreshLink(undefined);
      reload();
    } catch (cause: unknown) {
      setError(cause instanceof Error ? cause.message : String(cause));
    }
  }

  return (
    <Modal
      open={open}
      // Not while a link is being made: its token is shown once, here, and a
      // dialog closed under it would make a link nobody ever sees.
      closable={!isCreating}
      keyboard={!isCreating}
      mask={{ closable: !isCreating }}
      onCancel={() => {
        if (isCreating) return;
        // The token is gone when the dialog closes, because it is gone everywhere:
        // keeping it on screen across an open would imply it could be recovered.
        setFreshLink(undefined);
        // Forking is asked for each time. Left on, the next link made here would
        // hand out a copy when its owner meant only to let somebody read.
        setAllowFork(Boolean(fork?.checkpoint));
        onClose();
      }}
      footer={null}
      title="Share this conversation"
    >
      {/* The handle is on the body, not on `Modal`. antd forwards unknown props to
          `ant-modal-root` -- a portal wrapper with no box of its own -- so a testid
          there reports hidden for a dialog plainly on screen. */}
      <Space
        orientation="vertical"
        size="middle"
        css={{ display: "flex" }}
        data-testid="share-dialog"
      >
        <Text css={{ color: theme.color.textMuted, fontSize: 12 }}>
          Whoever opens the link can read this conversation after signing in.
          They cannot reply in it.
        </Text>

        <Space orientation="vertical" size={4} css={{ display: "flex" }}>
          <Space size="small" align="center">
            <Switch
              size="small"
              checked={forking}
              disabled={Boolean(forkUnavailable)}
              onChange={setAllowFork}
              data-testid="share-allow-fork"
              aria-label="Let people fork a copy"
            />
            <Text>Let people fork a copy</Text>
          </Space>
          {forkUnavailable ? (
            <Text
              data-testid="share-fork-unavailable"
              css={{ color: theme.color.textMuted, fontSize: 12 }}
            >
              {forkUnavailable}
            </Text>
          ) : null}
          {fork?.checkpoint && forking ? (
            <Text
              data-testid="share-fork-source"
              css={{ color: theme.color.textMuted, fontSize: 12 }}
            >
              Forks start from snapshot &ldquo;{snapshotLabel(fork.checkpoint)}&rdquo;.
            </Text>
          ) : null}
          {!fork?.checkpoint && forking ? (
            <Text
              data-testid="share-fork-source"
              css={{ color: theme.color.textMuted, fontSize: 12 }}
            >
              Forks start from a snapshot of the latest finished turn.
            </Text>
          ) : null}
        </Space>

        {forking ? (
          <>
            <Alert type="warning" showIcon data-testid="share-fork-consent" description={FORK_CONSENT} />
            <CustomImageWarning agent={conversation.agent} />
          </>
        ) : null}

        <Button
          type="primary"
          loading={isCreating}
          onClick={() => void create()}
          data-testid="share-create"
        >
          Create a link
        </Button>

        {/* The one moment the token exists. Said, not implied. */}
        {freshLink ? (
          <Alert
            type="success"
            showIcon
            data-testid="share-fresh-link"
            title="Copy this link now — it cannot be shown again"
            description={
              <Space orientation="vertical" size={4} css={{ display: "flex" }}>
                <Text
                  css={{
                    fontFamily: theme.font.mono,
                    fontSize: 12,
                    wordBreak: "break-all",
                  }}
                >
                  {freshLink}
                </Text>
                <Button
                  size="small"
                  icon={<Copy size={13} />}
                  data-testid="share-copy-fresh-link"
                  onClick={() => {
                    void copyText(freshLink)
                      .catch(() => false)
                      .then((ok) => setCopied({ link: freshLink, ok }));
                  }}
                >
                  {copied?.link === freshLink && copied.ok ? "Copied" : "Copy link"}
                </Button>
                {copied?.link === freshLink && !copied.ok ? (
                  <Text type="danger" data-testid="share-copy-failed">
                    Could not copy. Select the link above and copy it yourself.
                  </Text>
                ) : null}
              </Space>
            }
          />
        ) : null}

        {error ? (
          <Alert
            type="error"
            showIcon
            data-testid="share-error"
            title="Could not do that"
            description={error}
          />
        ) : null}

        <Table<AgentInstanceShare>
          size="small"
          rowKey="id"
          loading={shares === undefined}
          dataSource={shares ?? []}
          pagination={false}
          data-testid="share-list"
          locale={{ emptyText: "No share links yet." }}
          columns={[
            {
              title: "Link",
              key: "id",
              // The token is not here and cannot be: only its digest is stored. What
              // a row identifies is the *share*, which is what revoking takes.
              render: (_, share) => (
                <Text
                  css={{
                    fontFamily: theme.font.mono,
                    fontSize: 12,
                    wordBreak: "break-all",
                  }}
                >
                  {share.id}
                </Text>
              ),
            },
            {
              title: "Access",
              key: "access",
              render: (_, share) => (
                <Text data-testid={`share-access-${share.id}`} css={{ fontSize: 12 }}>
                  {accessLabel(share, fork?.checkpoints)}
                </Text>
              ),
            },
            {
              title: actionsColumnTitle,
              key: "actions",
              width: 48,
              render: (_, share) => (
                <Tooltip title="Revoke this link">
                  <Button
                    type="text"
                    size="small"
                    danger
                    icon={<Trash2 size={13} />}
                    data-testid={`revoke-share-${share.id}`}
                    aria-label={`Revoke share ${share.id}`}
                    onClick={() => void revoke(share.id)}
                  />
                </Tooltip>
              ),
            },
          ]}
        />
      </Space>
    </Modal>
  );
}
