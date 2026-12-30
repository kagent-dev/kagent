import { useState } from "react";
import { Alert, Button, Descriptions, Modal, Skeleton, Space, Typography } from "antd";
import type { DescriptionsProps } from "antd";
import { useTheme } from "@emotion/react";
import { Link, useLocation } from "react-router-dom";
import { instanceFields } from "@/components/agent-instances/instanceFields";
import { OperationTag, StateTag, ValueOrNotReported } from "@/components/agent-instances/InstanceTags";
import { stateAppearance } from "@/components/agent-instances/instanceLabels";
import { RenameConversationDialog } from "@/components/agent-instances/RenameConversationDialog";
import { agentPageUrl, agentUrl, useConversationUrl } from "@/components/agent/agentUrl";
import { ResourceLink } from "@/components/common/ResourceLink";
import { resourceIcons } from "@/components/common/resourceIcons";
import { ExtensionSlot } from "@/appExtensions";
import { egressCopy } from "@/components/egress-policy-form/egressPolicyCopy";
import { bareName, isEgressPolicyRef, isNotFound, useAgent, type AgentInstance, type ApiError, type EgressPolicyRef } from "@/api";
import { backLinkState, type BackLinkState } from "@/router/backLink";
import { buildPath, conversationDetailsTo, paths, STICKY_QUERY_PARAMS } from "@/router/routes";

const { Paragraph, Text } = Typography;

/** Unique per reference: two kinds may share a name. */
function egressRefKey(ref: EgressPolicyRef): string {
  return `${ref.group ?? ""}/${ref.kind ?? ""}/${ref.name}`;
}

/**
 * A reference this app has no page for, named in full: its group whenever that is not
 * this app's, and its kind, defaulted as `isEgressPolicyRef` defaults it.
 */
function egressRefLabel(ref: EgressPolicyRef): string {
  const group = ref.group && ref.group !== "api.kagent.dev" ? ref.group : undefined;
  return [group, ref.kind ?? "EgressPolicy", ref.name].filter(Boolean).join("/");
}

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
 * It is the only place the record is shown: the `/agents/:id` page it replaced now
 * redirects to the conversation with this open, so there is one copy to keep in step.
 *
 * ## The failure gets a banner, not a row
 *
 * `Failure` is set only when the controller could not do what it intended, and it is
 * the reason someone opened this. Putting it in the field list alongside the A2A
 * authority would bury the one thing that is wrong among nine things that are fine.
 */
export function ConversationDetailsModal({
  instance,
  autoTitle,
  open,
  onClose,
  back: backOverride,
}: {
  /** The title derived from its first message, as the rail shows it. */
  autoTitle?: string;
  /**
   * The record, whatever went wrong reading it, and a way to read it again.
   *
   * Not the whole `ApiResource`, which is more than this reads: a caller holding the
   * row already — the rail lists them — would otherwise have to fake a resource around
   * it. An `ApiResource` still satisfies this; without `refresh` an error offers no retry.
   */
  instance: { data?: AgentInstance; error?: ApiError; refresh?: () => Promise<void> };
  open: boolean;
  onClose: () => void;
  /**
   * Where Back from a linked template, harness or egress policy returns. Defaults to this
   * conversation with the dialog open, which only a page that opens the dialog from
   * `?details` can honour; any other caller passes its own.
   */
  back?: BackLinkState;
}) {
  const theme = useTheme();
  const data = instance.data;
  const [isRenaming, setRenaming] = useState(false);
  /*
   * Back from a linked resource returns to this record, open — on the conversation it
   * belongs to. Where a distribution serves the conversation, back goes to its address
   * as given. Only the sticky parameters of the current query come along: the rest
   * belongs to whichever page opened this.
   */
  const served = useConversationUrl()({ id: data?.id });
  const own = agentUrl.conversation({ id: data?.id });
  const { search } = useLocation();
  const back =
    backOverride ??
    backLinkState(
      conversationDetailsTo(own, search, { served, keep: STICKY_QUERY_PARAMS }),
      served === own ? "Conversation details" : "Conversation",
    );

  const agentNamespace = data?.agent?.split("/")[0];
  const agentName = data?.agent ? bareName(data.agent) : undefined;
  const agentHref = agentPageUrl({ namespace: agentNamespace, name: agentName });
  /*
   * Read while the dialog is on screen, including its closing fade: a key that went null
   * on close emptied these rows mid-fade, and one held while closed polls an Agent that
   * is settling for nothing. Shown on open; hidden once antd reports the fade is over.
   */
  const [isOnScreen, setOnScreen] = useState(open);
  if (open && !isOnScreen) setOnScreen(true);
  const agent = useAgent(isOnScreen ? agentNamespace : undefined, isOnScreen ? agentName : undefined);
  const agentSpec = agent.data?.resource.spec;
  const egressRefs = agentSpec?.egressPolicyRefs ?? [];

  /*
   * What the Agent contributes, after the Agent row.
   *
   * Template and harness hold a muted "…" while the Agent is read, so the rows below do
   * not jump, and are left out if it cannot be read; egress shows whenever the record
   * names an Agent, because "none" and "could not read" are both answers worth showing.
   */
  const pending = <Text css={{ color: theme.color.textMuted }}>…</Text>;
  const agentRows: DescriptionsProps["items"] = [
    ...(agentSpec && agentNamespace
      ? [
          {
            key: "template",
            label: "Agent template",
            span: 2,
            children: agentSpec.template.ref ? (
              <ResourceLink
                mono
                to={buildPath(paths.agentTemplateDetail, { namespace: agentNamespace, name: agentSpec.template.ref.name })}
                state={back}
                icon={resourceIcons.template}
                data-testid="instance-template-link"
              >
                {agentSpec.template.ref.name}
              </ResourceLink>
            ) : (
              <Text>Inline</Text>
            ),
          },
          {
            key: "harness",
            label: "Harness",
            span: 2,
            children: (
              <ResourceLink
                mono
                to={buildPath(paths.harness, { namespace: agentNamespace, name: agentSpec.harnessRef.name })}
                state={back}
                icon={resourceIcons.harness}
                data-testid="instance-harness-link"
              >
                {agentSpec.harnessRef.name}
              </ResourceLink>
            ),
          },
        ]
      : agentNamespace && !agent.error
        ? [
            { key: "template", label: "Agent template", span: 2, children: pending },
            { key: "harness", label: "Harness", span: 2, children: pending },
          ]
        : []),
    ...(agentNamespace
      ? [
          {
            key: "egressPolicies",
            label: egressCopy.agent.detailsLabel,
            span: 2,
            children: agent.error ? (
              <ValueOrNotReported value={undefined} />
            ) : !agent.data ? (
              pending
            ) : egressRefs.length === 0 ? (
              <Text css={{ color: theme.color.textMuted }}>{egressCopy.agent.none}</Text>
            ) : (
              <Space size={[12, 4]} wrap data-testid="instance-egress-policies">
                {egressRefs.map((ref) =>
                  // Only an EgressPolicy has a page here; another kind is named, not linked.
                  isEgressPolicyRef(ref) ? (
                    <ResourceLink
                      key={egressRefKey(ref)}
                      mono
                      to={buildPath(paths.egressPolicyDetail, { namespace: agentNamespace, name: ref.name })}
                      state={back}
                      icon={resourceIcons.egressPolicy}
                    >
                      {ref.name}
                    </ResourceLink>
                  ) : (
                    <Text key={egressRefKey(ref)} css={{ fontFamily: theme.font.mono }}>
                      {egressRefLabel(ref)}
                    </Text>
                  ),
                )}
              </Space>
            ),
          },
        ]
      : []),
  ];

  const fields = (data
    ? instanceFields(data, theme, agentHref, () => setRenaming(true), autoTitle, onClose)
    : undefined) ?? [];
  const agentIndex = fields.findIndex((field) => field.key === "agent");
  fields.splice(agentIndex + 1, 0, ...agentRows);

  return (
    <Modal
      open={open}
      onCancel={onClose}
      afterClose={() => {
        setOnScreen(false);
        // Or a rename left open would come back by itself on the next opening.
        setRenaming(false);
      }}
      // So a section an extension contributes reads again on each opening.
      destroyOnHidden
      footer={null}
      width={720}
      title="Conversation details"
      data-testid="conversation-details-modal"
    >
      {instance.error && !data && isNotFound(instance.error) ? (
        // Not retried: the controller said this instance does not exist — or is not
        // ours, which the API reports in the same words.
        <Alert
          type="warning"
          showIcon
          data-testid="instance-not-found"
          title="This conversation cannot be opened"
          description="It may have been deleted, or started by someone else."
          action={
            <Link to={paths.agents}>
              <Button size="small">All agents</Button>
            </Link>
          }
        />
      ) : !data && !instance.error ? (
        <Skeleton active paragraph={{ rows: 6 }} data-testid="instance-loading" />
      ) : (
        <Space orientation="vertical" size="middle" css={{ display: "flex" }}>
          {/* Above the record rather than instead of it: a failed re-read leaves the
              last good copy in hand, and that is still worth reading. */}
          {instance.error ? (
            <Alert
              type="error"
              showIcon
              data-testid="conversation-details-error"
              title="Could not read this conversation"
              description={instance.error.message}
              action={
                instance.refresh ? (
                  <Button size="small" onClick={() => void instance.refresh?.()}>
                    Try again
                  </Button>
                ) : undefined
              }
            />
          ) : null}

          {data ? (
            <>
              <Space orientation="vertical" size={4} data-testid="instance-status">
                <Space size={12} wrap>
                  <StateTag state={data.state} testId="instance-state" />
                  <OperationTag operation={data.operation} testId="instance-operation" />
                </Space>
                <Paragraph css={{ margin: 0, color: theme.color.textMuted }} data-testid="instance-state-meaning">
                  {stateAppearance(data.state).meaning}
                </Paragraph>
              </Space>

              {data.failure ? (
                <Alert
                  type="error"
                  showIcon
                  title={
                    data.failure.reason
                      ? `The controller reported a failure: ${data.failure.reason}`
                      : "The controller reported a failure"
                  }
                  /*
                   * A `Failure` can arrive with both halves empty — proto3 cannot tell an
                   * unset string from an empty one. Saying so is better than an alert with
                   * nothing in it, which reads as a rendering bug.
                   */
                  description={
                    data.failure.message ??
                    "The record carries a failure with no reason or message in it. That is the whole of what the controller stored."
                  }
                  data-testid="instance-failure"
                />
              ) : null}

              <Descriptions
                bordered
                size="small"
                column={2}
                items={fields}
                data-testid="conversation-details-fields"
              />

              <ExtensionSlot
                id="app_agents_agentConversation_conversationDetails_sections"
                context={{ instanceId: data.id, agent: data.agent, preparedRevision: data.preparedRevision }}
              />

              {/*
                A dialog over a modal, which is worth a word because it is usually a smell.
                The alternative was editing the name in place in this table, and that means a
                second copy of the field's validation and of the write behind it. antd stacks
                these correctly and returns focus here on close.
              */}
              {isRenaming ? (
                <RenameConversationDialog instance={data} onClose={() => setRenaming(false)} />
              ) : null}
            </>
          ) : null}
        </Space>
      )}
    </Modal>
  );
}
