import { isAgentRunnable, newConversationBlockedReason, useAgent } from "@/api";
import { AgentStatusTag } from "@/components/agent/AgentStatusTag";
import { buildPath, paths } from "@/router/routes";
import { useTheme } from "@emotion/react";
import { Button, Skeleton, Tooltip, Typography } from "antd";
import { Eye, MessageSquarePlus } from "lucide-react";
import { useLocation, useNavigate } from "react-router-dom";
import { ResourceLink } from "@/components/common/ResourceLink";
import { resourceIcons } from "@/components/common/resourceIcons";
import { backLinkState } from "@/router/backLink";

const { Text } = Typography;

/** Every agent the wizard finished with, each with its readiness, a chat link and an open link. */
export function DoneList({ namespace, names }: { namespace: string; names: string[] }) {
  return (
    <div data-testid="quickstart-done" css={{ display: "grid", gap: 8 }}>
      {names.map((name) => (
        <DoneRow key={name} namespace={namespace} name={name} />
      ))}
    </div>
  );
}

function DoneRow({ namespace, name }: { namespace: string; name: string }) {
  const theme = useTheme();
  const navigate = useNavigate();
  const location = useLocation();
  // The pages it opens lead back to this summary.
  const back = backLinkState(location, "Quickstart");
  const agentPath = buildPath(paths.agent, { namespace, name });
  // Re-reads while the controller prepares a revision, so the status turns ready on its own.
  const agent = useAgent(namespace, name);
  const testId = `quickstart-done-${name}`;
  const blocked = agent.data ? newConversationBlockedReason(agent.data) : "Waiting for the agent's status.";
  return (
    <div
      data-testid={testId}
      css={{
        display: "grid",
        gridTemplateColumns: "minmax(0, 1fr) auto",
        alignItems: "center",
        gap: theme.space(3),
        padding: `${theme.space(3)} ${theme.space(4)}`,
        borderRadius: theme.radius.sm,
        border: `1px solid ${theme.color.border}`,
        background: theme.color.bg,
        "@media (max-width: 640px)": { gridTemplateColumns: "minmax(0, 1fr)" },
      }}
    >
      <div css={{ display: "flex", flexWrap: "wrap", alignItems: "center", gap: theme.space(3), minWidth: 0 }}>
        <ResourceLink to={agentPath} state={back} mono icon={resourceIcons.agent} data-testid={`${testId}-link`} css={{ fontSize: 13, fontWeight: 600 }}>
          {name}
        </ResourceLink>
        {/* A fixed-size placeholder, so the row keeps its height while the first read runs. */}
        {agent.data ? (
          <AgentStatusTag agent={agent.data} testId={`${testId}-status`} />
        ) : agent.error ? (
          <Text data-testid={`${testId}-status`} css={{ color: theme.color.dangerText, fontSize: 12 }}>
            Could not read its status
          </Text>
        ) : (
          <Skeleton.Button active size="small" css={{ "&&": { width: 72, minWidth: 72, height: 22 } }} />
        )}
      </div>
      {/* New conversation is the likely next step, so it is the primary and sits last. */}
      <div css={{ display: "flex", flexWrap: "wrap", gap: theme.space(2) }}>
        <Button
          icon={<Eye size={14} aria-hidden />}
          data-testid={`${testId}-open`}
          onClick={() => void navigate(agentPath, { state: back })}
        >
          Details
        </Button>
        <Tooltip title={blocked}>
          <Button
            type="primary"
            icon={<MessageSquarePlus size={14} aria-hidden />}
            data-testid={`${testId}-chat`}
            disabled={!agent.data || !isAgentRunnable(agent.data)}
            onClick={() => void navigate(buildPath(paths.agentNewConversation, { namespace, name }), { state: back })}
          >
            New conversation
          </Button>
        </Tooltip>
      </div>
    </div>
  );
}
