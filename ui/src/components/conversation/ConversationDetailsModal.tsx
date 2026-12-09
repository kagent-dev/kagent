import { useState } from "react";
import { useHref, useLocation, useNavigate } from "react-router-dom";
import { Alert, Button, Descriptions, Modal, Skeleton } from "antd";
import { ArrowUpRight } from "lucide-react";
import { useTheme } from "@emotion/react";
import { useExtensionAgentLinks } from "@/appExtensions";
import { instanceFields } from "@/components/agent-instances/instanceFields";
import { RenameConversationDialog } from "@/components/agent-instances/RenameConversationDialog";
import { agentPageUrl, agentUrl } from "@/components/agent/agentUrl";
import { bareName, type AgentInstance, type ApiError } from "@/api";

/**
 * One conversation's record, over the conversation.
 *
 * ## Why a modal rather than a page
 *
 * This was an entry in the agent rail, which meant leaving the conversation to read
 * four facts about it and then finding the way back. The record is reference — an id to
 * copy into a CLI, the revision it runs, when it was last touched — and reference that
 * costs a navigation is reference nobody consults.
 *
 * The fields are the ones the details page renders, from the same function. Two copies
 * of a record drift, and the one nobody opens is the one that stops showing a field the
 * controller started sending.
 */
export function ConversationDetailsModal({
  instance,
  autoTitle,
  open,
  onClose,
}: {
  /** The title derived from its first message, as the rail shows it. */
  autoTitle?: string;
  /**
   * The record, and whatever went wrong reading it.
   *
   * Not the whole `ApiResource`, which is what this took and more than it reads: a
   * caller holding the row already — the rail lists them — would otherwise have to
   * fake a resource around it, or read the same record a second time to open a modal
   * over it. An `ApiResource` still satisfies this.
   */
  instance: { data?: AgentInstance; error?: ApiError };
  open: boolean;
  onClose: () => void;
}) {
  const theme = useTheme();
  const data = instance.data;
  const [isRenaming, setRenaming] = useState(false);
  const navigate = useNavigate();
  const location = useLocation();
  const links = useExtensionAgentLinks();
  // Through `agentLinks.details` like the rail, so a product serving this page itself gets it.
  const detailsHref = data ? links?.details?.({ id: data.id }) ?? agentUrl.details({ id: data.id }) : undefined;
  // With the router's basename, for a new-tab or copied link; `navigate` adds it itself.
  const detailsLinkHref = useHref(detailsHref ?? "");

  const agentHref = data?.agent
    ? agentPageUrl({
      namespace: data.agent.split("/")[0],

        name: bareName(data.agent),
      })
    : undefined;

  return (
    <Modal
      open={open}
      onCancel={onClose}
      footer={
        // Not on the page it leads to: there it would only reopen what is showing.
        detailsHref && detailsHref !== location.pathname + location.search ? (
          // A real `href`, so it reads as a link and opens in a new tab on a modified
          // click; a plain click stays in the app.
          <Button
            href={detailsLinkHref}
            icon={<ArrowUpRight size={14} aria-hidden />}
            data-testid="conversation-details-open-page"
            onClick={(event) => {
              if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
              event.preventDefault();
              onClose();
              void navigate(detailsHref);
            }}
          >
            Open details page
          </Button>
        ) : null
      }
      width={720}
      title="Conversation details"
      data-testid="conversation-details-modal"
    >
      {instance.error ? (
        <Alert
          type="error"
          showIcon
          data-testid="conversation-details-error"
          title="Could not read this conversation"
          description={instance.error.message}
        />
      ) : !data ? (
        <Skeleton active paragraph={{ rows: 6 }} />
      ) : (
        <>

        <Descriptions
          bordered
          size="small"
          column={2}
          items={instanceFields(data, theme, agentHref, () => setRenaming(true), autoTitle)}
          data-testid="conversation-details-fields"
        />

        {/*
          A dialog over a modal, which is worth a word because it is usually a smell.
          The alternative was editing the name in place in this table, and that means a
          second copy of the field's validation and of the write behind it — and this
          record exists in the first place because two copies of it drifted. antd stacks
          these correctly and returns focus here on close, and what the reader gets is
          the same box the table and the rail open.
        */}
        {isRenaming ? (
          <RenameConversationDialog instance={data} onClose={() => setRenaming(false)} />
        ) : null}
        </>
      )}
    </Modal>
  );
}
