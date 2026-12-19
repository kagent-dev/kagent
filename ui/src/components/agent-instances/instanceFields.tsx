import { Button, Space, Tooltip, Typography } from "antd";
import type { DescriptionsProps } from "antd";
import type { Theme } from "@emotion/react";
import { Pencil } from "lucide-react";
import { ResourceLink } from "@/components/common/ResourceLink";
import { resourceIcons } from "@/components/common/resourceIcons";
import { ValueOrNotReported } from "@/components/agent-instances/InstanceTags";
import {
  conversationHeading,
  relativeAge,
} from "@/components/agent-instances/instanceLabels";
import { NotReported } from "@/components/agent-instances/InstanceTags";
import type { AgentInstance } from "@/api";

const { Text } = Typography;

/**
 * One conversation's record, as rows.
 *
 * Rendered by `ConversationDetailsModal`, which adds what the Agent contributes.
 */
export function instanceFields(
  data: AgentInstance,
  theme: Theme,
  /** Where the agent's own page is, when this record names an Agent. */
  agentHref?: string,
  /**
   * Offered where the reader can act on it, and omitted where they cannot.
   *
   * The name is the one field on this record a reader owns, so it is the one field worth
   * an edit control — and it is first, because it is what they came to check. Absent, the
   * row still shows the name; it is the pencil that is conditional, not the fact.
   */
  onRename?: () => void,
  /** The title derived from its first message, as the rail shows it. */
  autoTitle?: string,
  /** Runs when a link here is followed, so a dialog showing these fields can close. */
  onNavigate?: () => void,
): DescriptionsProps["items"] {
  return [
  {
    key: "name",
    label: "Name",
    span: 2,
    children: (
      <Space size={4}>
        {data.name ? (
          <Text>{data.name}</Text>
        ) : (
          // Not a gap: an unnamed conversation is the ordinary case. The full id is
          // the next row, so the title stands alone.
          <Text css={{ color: theme.color.textMuted }}>
            {conversationHeading(data, autoTitle)}
          </Text>
        )}
        {onRename ? (
          <Tooltip title="Rename this conversation">
            <Button
              type="text"
              size="small"
              icon={<Pencil size={13} />}
              onClick={onRename}
              data-testid="conversation-details-rename"
              aria-label="Rename this conversation"
            />
          </Tooltip>
        ) : null}
      </Space>
    ),
  },
  {
    key: "id",
    label: "Instance ID",
    span: 2,
    children: (
      <Text copyable css={{ fontFamily: theme.font.mono, fontSize: 12 }}>
        {data.id}
      </Text>
    ),
  },
  {
    key: "creator",
    label: "Creator ID",
    span: 2,
    children: <ValueOrNotReported value={data.creator} />,
  },
  {
    key: "agent",
    label: "Agent",
    // Full width, and not only because it is the most important field here:
    // antd warns when the spans in a line do not sum to `column`, and that
    // warning fails the browser suite. An odd number of single-span fields is
    // therefore a test failure rather than a cosmetic one.
    span: 2,
    children: agentHref ? (
      <ResourceLink mono to={agentHref} icon={resourceIcons.agent} onClick={onNavigate} data-testid="instance-agent-link">
        {data.agent}
      </ResourceLink>
    ) : (
      // Not a link and not a blank cell: an instance with no prepared revision
      // belongs to no Agent, which is a fact about the record rather than a
      // link this page forgot to render.
      <ValueOrNotReported value={undefined} />
    ),
  },
  {
    key: "preparedRevision",
    label: "Prepared revision",
    children: <ValueOrNotReported value={data.preparedRevision} mono />,
  },
  {
    key: "a2aAuthority",
    label: "A2A authority",
    children: <ValueOrNotReported value={data.a2aAuthority} mono />,
  },
  {
    key: "createdAt",
    label: "Created",
    children: data.createdAt ? (
      <Text>
        {data.createdAt}{" "}
        <Text css={{ color: theme.color.textMuted }}>
          ({relativeAge(data.createdAt)})
        </Text>
      </Text>
    ) : (
      <NotReported />
    ),
  },
  {
    key: "updatedAt",
    label: "Last updated",
    children: data.updatedAt ? (
      <Text>
        {data.updatedAt}{" "}
        <Text css={{ color: theme.color.textMuted }}>
          ({relativeAge(data.updatedAt)})
        </Text>
      </Text>
    ) : (
      <NotReported />
    ),
  },
];
}
