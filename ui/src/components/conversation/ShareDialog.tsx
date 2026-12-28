import { useCallback, useEffect, useState } from "react";
import { Alert, Button, Checkbox, Modal, Skeleton, Space, Tooltip, Typography } from "antd";
import { useTheme } from "@emotion/react";
import { ArrowLeft, Link, Settings } from "lucide-react";
import { apiClient, type AgentInstanceShare } from "@/api";
import { useAgentHarness } from "@/api/hooks/useAgentBuildingBlocks";
import { withBasePath } from "@/env";
import { buildPath, paths } from "@/router/routes";
import { copyText } from "@/components/common/copyText";

const { Text } = Typography;

/** Build the absolute link a share is opened with. */
function shareLink(token: string): string {
  const path = buildPath(paths.sharedAgent, { token });
  return `${window.location.origin}${withBasePath(path)}`;
}

export const SHARE_UP_TO_DATE = "Only messages up until now will be shared.";
export const SHARE_OUT_OF_DATE = "The shared chat is out of date.";
export const ALLOW_FORK_LABEL = "Allow continuing conversation as a fork";
const UPDATE_TO_ALLOW_FORK = "Update the shared chat to allow continuing it.";
/** Shown while the agent pauses so its state can be saved, which takes a moment after a reply. */
export const SAVING_STATE = "Saving the conversation state. This can take a few seconds.";

export const FORK_CONSENT =
  "Anyone with this link can continue in a copy of their own. The copy includes the agent's files and full history, not only what is visible here. That can include logins and keys that tools saved in the agent's home directory or workspace. Copies already made are not removed when you stop sharing.";

export const CUSTOM_IMAGE_WARNING =
  "This agent runs a custom image. If it uses the kagent Python runtime older than v1.0.2, earlier callers' credentials may be stored in the conversation and would be copied into forks. Rebuild the image with v1.0.2 or later before sharing.";

/**
 * Warns when the agent may run a Python runtime that stored callers' credentials.
 *
 * Its own component so the Harness is read only once somebody allows a fork.
 * An unreadable Harness warns too: not knowing is not the same as safe.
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

/**
 * Shares a conversation as it stands.
 *
 * A conversation has one share. Its link shows the conversation up to the moment
 * it was shared or last updated, never what was said since, and the controller
 * keeps the link so it can be copied again. With forking allowed, whoever opens
 * the link can continue from that same point in a conversation of their own.
 */
export function ShareDialog({
  conversation,
  open,
  onClose,
}: {
  /** The conversation being shared, which is an `AgentInstance`. */
  conversation: { id: string; agent?: string };
  open: boolean;
  onClose: () => void;
}) {
  const theme = useTheme();

  /** `undefined` until read once; `null` when the conversation is not shared. */
  const [share, setShare] = useState<AgentInstanceShare | null>();
  const [error, setError] = useState<string>();
  /** What the dialog is waiting on, which is also what its controls say. */
  const [working, setWorking] = useState<"link" | "update" | "fork" | "stop">();
  /** The choice made before there is a share to hold it. */
  const [allowFork, setAllowFork] = useState(false);
  const [copied, setCopied] = useState<boolean>();
  const [showingSettings, setShowingSettings] = useState(false);

  useEffect(() => {
    if (!open) return;
    let active = true;
    apiClient.agentInstances.shares
      .list(conversation.id)
      .then((shares) => {
        if (!active) return;
        setShare(shares[0] ?? null);
        setError(undefined);
      })
      .catch((cause: unknown) => {
        if (!active) return;
        setShare(null);
        setError(cause instanceof Error ? cause.message : String(cause));
      });
    return () => {
      active = false;
    };
  }, [open, conversation.id]);

  const close = useCallback(() => {
    // The next open reads the share again and starts from what it says.
    setShare(undefined);
    setAllowFork(false);
    setCopied(undefined);
    setError(undefined);
    setShowingSettings(false);
    onClose();
  }, [onClose]);

  /** Runs one change to the share, showing its failure in the dialog. */
  async function change(kind: NonNullable<typeof working>, run: () => Promise<void>) {
    setWorking(kind);
    setError(undefined);
    setCopied(undefined);
    try {
      await run();
    } catch (cause: unknown) {
      setError(cause instanceof Error ? cause.message : String(cause));
    } finally {
      setWorking(undefined);
    }
  }

  const copyLink = () =>
    change("link", async () => {
      const current =
        share ?? (await apiClient.agentInstances.shares.create(conversation.id, { allowFork }));
      setShare(current);
      setCopied(await copyText(shareLink(current.token)).catch(() => false));
    });

  const update = () =>
    change("update", async () => {
      if (share) setShare(await apiClient.agentInstances.shares.update(share.id, { refresh: true }));
    });

  const toggleFork = (next: boolean) => {
    if (!share) {
      setAllowFork(next);
      return;
    }
    void change("fork", async () => {
      setShare(await apiClient.agentInstances.shares.update(share.id, { allowFork: next }));
    });
  };

  const stop = () =>
    change("stop", async () => {
      if (!share) return;
      await apiClient.agentInstances.shares.revoke(share.id);
      setShare(null);
      setAllowFork(false);
      setShowingSettings(false);
    });

  const forking = share ? share.allowFork : allowFork;
  // Allowing it saves the agent's state where the share stands, so a share that
  // is behind the conversation is updated first.
  const forkBlocked = Boolean(share && !share.allowFork && share.outOfDate);
  // The share is replaced only once the change lands, so while one is under way
  // it still says what the change started from.
  const savingState =
    (working === "link" && !share && allowFork) ||
    (working === "update" && Boolean(share?.allowFork)) ||
    (working === "fork" && Boolean(share && !share.allowFork));

  return (
    <Modal
      open={open}
      // Closing while a share is being made would hide whether it was.
      closable={!working}
      mask={{ closable: !working }}
      keyboard={!working}
      onCancel={close}
      footer={null}
      title={showingSettings ? "Share settings" : "Share session"}
    >
      {/* The handle is on the body, not on `Modal`. antd forwards unknown props to
          `ant-modal-root` -- a portal wrapper with no box of its own -- so a testid
          there reports hidden for a dialog plainly on screen. */}
      <Space orientation="vertical" size="middle" css={{ display: "flex" }} data-testid="share-dialog">
        {share === undefined ? (
          <Skeleton active paragraph={{ rows: 2 }} title={false} data-testid="share-loading" />
        ) : showingSettings ? (
          <>
            <Text css={{ color: theme.color.textMuted }}>
              Stopping removes the link. Whoever has it can no longer open this conversation.
              Copies people already continued from it stay theirs.
            </Text>
            <Space>
              <Button
                icon={<ArrowLeft size={14} aria-hidden />}
                disabled={Boolean(working)}
                onClick={() => setShowingSettings(false)}
                data-testid="share-settings-back"
              >
                Back
              </Button>
              <Button
                danger
                loading={working === "stop"}
                disabled={Boolean(working) && working !== "stop"}
                onClick={() => void stop()}
                data-testid="share-stop"
              >
                Stop sharing
              </Button>
            </Space>
          </>
        ) : (
          <>
            <Text data-testid="share-status">
              {share?.outOfDate ? (
                <>
                  {SHARE_OUT_OF_DATE}{" "}
                  <Button
                    type="link"
                    loading={working === "update"}
                    disabled={Boolean(working)}
                    onClick={() => void update()}
                    data-testid="share-update"
                    css={{ padding: 0, height: "auto" }}
                  >
                    Update
                  </Button>
                </>
              ) : (
                SHARE_UP_TO_DATE
              )}
            </Text>

            <Tooltip title={forkBlocked ? UPDATE_TO_ALLOW_FORK : undefined}>
              <Checkbox
                checked={forking}
                disabled={Boolean(working) || forkBlocked}
                onChange={(event) => toggleFork(event.target.checked)}
                data-testid="share-allow-fork"
              >
                {ALLOW_FORK_LABEL}
              </Checkbox>
            </Tooltip>

            {forking ? (
              <>
                <Alert type="warning" showIcon data-testid="share-fork-consent" description={FORK_CONSENT} />
                <CustomImageWarning agent={conversation.agent} />
              </>
            ) : null}

            <Space>
              {share ? (
                <Tooltip title="Share settings">
                  <Button
                    icon={<Settings size={14} aria-hidden />}
                    disabled={Boolean(working)}
                    onClick={() => setShowingSettings(true)}
                    aria-label="Share settings"
                    data-testid="share-settings"
                  />
                </Tooltip>
              ) : null}
              <Button
                type="primary"
                icon={<Link size={14} aria-hidden />}
                loading={working === "link"}
                disabled={Boolean(working) && working !== "link"}
                onClick={() => void copyLink()}
                data-testid="share-copy-link"
              >
                {copied ? "Copied" : "Copy link"}
              </Button>
            </Space>

            {savingState ? (
              <Text css={{ color: theme.color.textMuted }} data-testid="share-saving">
                {SAVING_STATE}
              </Text>
            ) : null}

            {copied === false ? (
              <Text type="danger" data-testid="share-copy-failed">
                The link is ready but could not be copied. Choose Copy link again.
              </Text>
            ) : null}
          </>
        )}

        {error ? (
          <Alert
            type="error"
            showIcon
            data-testid="share-error"
            title="Could not do that"
            description={error}
          />
        ) : null}
      </Space>
    </Modal>
  );
}
