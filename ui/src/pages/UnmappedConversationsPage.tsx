import { useMemo } from "react";
import { Alert, Button, Space, Table, Typography } from "antd";
import type { ColumnsType } from "antd/es/table";
import { Link } from "react-router-dom";
import { useTheme } from "@emotion/react";
import { linkInk } from "@/components/common/linkStyles";
import { PageFrame } from "@/components/Structure/PageFrame";
import { resourceIcons } from "@/components/common/resourceIcons";
import { DeleteResourceButton } from "@/components/table/DeleteResourceButton";
import { StateTag } from "@/components/agent-instances/InstanceTags";
import {
  conversationTitle,
  relativeAge,
} from "@/components/agent-instances/instanceLabels";
import { agentUrl } from "@/components/agent/agentUrl";
import { isPermissionDenied } from "@/api/ApiError";
import { useMissingAgents } from "@/api/hooks/useAgents";
import { paths } from "@/router/routes";
import {
  apiClient,
  useAgentInstances,
  useAgentsAcrossNamespaces,
  useNamespaces,
  type AgentInstance,
} from "@/api";
import { actionsColumnTitle } from "@/components/table/actionsColumnTitle";

const { Text } = Typography;


export function UnmappedConversationsPage() {
  const theme = useTheme();
  const namespaces = useNamespaces();

  const namespaceNames = useMemo(
    () => namespaces.data?.map((entry) => entry.name),
    [namespaces.data],
  );

  const namespaceDenied = isPermissionDenied(namespaces.error);
  const agents = useAgentsAcrossNamespaces(namespaceDenied ? null : namespaceNames);
  const conversations = useAgentInstances(true);

  const candidates = useMemo(() => {
    if (!agents.data || !conversations.data) return [];
    const known = new Set(agents.data.map((agent) => agent.ref));
    return (conversations.data ?? []).filter((instance) => !instance.agent || !known.has(instance.agent));
  }, [agents.data, conversations.data]);

  // An Agent omitted by an authorization-filtered list may still exist.
  const refsToCheck = namespaceDenied && !agents.error && !conversations.error
    ? [...new Set(candidates.flatMap(({ agent }) => agent ? [agent] : []))].sort()
    : [];
  const checkedAgents = useMissingAgents(refsToCheck);
  const orphans = namespaceDenied
    ? candidates.filter(({ agent }) => !agent || checkedAgents.data?.missing.includes(agent))
    : candidates;

  const loadFailure = (namespaceDenied ? undefined : namespaces.error)
    ?? agents.error ?? conversations.error ?? checkedAgents.error;
  const isLoading = namespaces.isLoading || agents.isLoading || conversations.isLoading || checkedAgents.isLoading;

  /*
   * Every one of them, in parallel, because they are independent.
   *
   * No creator filter here, unlike the agent page: a delete of somebody else's is
   * refused by the controller rather than silently succeeding, and a refusal fails the
   * whole action and re-reads the list — so what could not be deleted stays visible
   * rather than appearing to have gone.
   */
  async function removeAll(force = false): Promise<void> {
    await Promise.all(
      orphans.map((row) => apiClient.agentInstances.remove(row.id, { force })),
    );
  }

  const columns: ColumnsType<AgentInstance> = [
    {
      title: "Conversation",
      key: "name",
      render: (_, row) => (
        <Link
          to={agentUrl.conversation({ id: row.id })}
          data-testid={`unmapped-link-${row.id}`}
          css={linkInk(theme)}
        >
          {conversationTitle(row)}
        </Link>
      ),
    },
    {
      // Keep the deleted Agent identity visible so conversations remain identifiable.
      title: "Was built from",
      key: "agent",
      render: (_, row) => (
        <Text css={{ fontFamily: theme.font.mono, fontSize: 12 }}>
          {row.agent ?? "not reported"}
        </Text>
      ),
    },
    { title: "State", key: "state", render: (_, row) => <StateTag state={row.state} /> },
    {
      title: "Last active",
      key: "updated",
      render: (_, row) => (
        <Text css={{ color: theme.color.textMuted, whiteSpace: "nowrap" }}>
          {row.updatedAt ? relativeAge(row.updatedAt) : "not reported"}
        </Text>
      ),
    },
    {
      title: actionsColumnTitle,
      key: "actions",
      width: 60,
      render: (_, row) => (
        <DeleteResourceButton
          kind="conversation"
          name={conversationTitle(row)}
          forceLabel="Stop active turns and delete"
          onDelete={(force) => apiClient.agentInstances.remove(row.id, { force })}
          onDeleted={conversations.refresh}
          description="This conversation cannot be reached from any agent, and deleting it releases the worker it holds."
        />
      ),
    },
  ];

  return (
    <PageFrame
      title="Unmapped conversations"
      icon={resourceIcons.agent}
      description="Conversations whose Agent definition no longer exists. They retain their prepared revisions."
      actions={
        <Space size={8}>
          {/*
            The whole point of this page, offered once rather than row by row.

            These conversations are reachable from nowhere else and each holds a worker
            nothing will reclaim, so clearing them is the ordinary thing to do here —
            and doing it one row at a time for twenty of them is a chore that leaves
            most of the workers held.
          */}
          {!loadFailure && !isLoading && orphans.length > 0 ? (
            <DeleteResourceButton
              kind="conversations"
              name={`all ${orphans.length} visible unmapped`}
              label="Delete all"
              outlined
              forceLabel="Stop active turns and delete"
              onDelete={removeAll}
              onDeleted={conversations.refresh}
              description={
                <span
                  css={{ display: "inline-block", maxWidth: 340 }}
                  data-testid="unmapped-delete-all-consequence"
                >
                  This will delete the {orphans.length} visible conversations whose Agent definition no longer exists. They cannot be
                  recovered, and the workers they hold are released.
                </span>
              }
            />
          ) : null}
          <Link to={paths.agents}>
            <Button data-testid="unmapped-back">All agents</Button>
          </Link>
        </Space>
      }
    >
      <Space orientation="vertical" size="middle" css={{ display: "flex" }}>
        {loadFailure ? (
          <Alert
            type="error"
            showIcon
            data-testid="unmapped-error"
            title="Could not work out which conversations are unmapped"
            // Both reads are needed to answer the question at all: without the
            // Agents there are no identities to compare against, so every conversation
            // would look orphaned.
            description={loadFailure.message}
          />
        ) : null}

        {checkedAgents.data?.denied && !loadFailure && (
          <Alert type="warning" showIcon title="Some conversations could not be checked"
            description="You do not have access to all of their Agent definitions." />
        )}

        {conversations.widerReadRefused !== undefined && !conversations.error ? (
          <Alert type="info" showIcon title="Showing your unmapped conversations only" data-testid="unmapped-owned-conversations" />
        ) : null}

        <Alert
          type="info"
          showIcon
          data-testid="unmapped-explainer"
          title="These are not broken, and deleting them is the point"
          description="An instance runs from the revision it was built against, which the collector keeps for it — so it outlives the template it names. Each one holds a worker that nothing will reclaim, and deleting it gives that worker back."
        />

        <Table<AgentInstance>
          data-testid="unmapped-table"
          rowKey={(row) => row.id}
          columns={columns}
          dataSource={loadFailure || isLoading ? [] : orphans}
          loading={isLoading}
          pagination={false}
          locale={{
            emptyText: loadFailure || checkedAgents.data?.denied
              ? " "
              : conversations.widerReadRefused !== undefined
                ? "None of your conversations are unmapped."
                : "No visible conversations are unmapped.",
          }}
        />
      </Space>
    </PageFrame>
  );
}
