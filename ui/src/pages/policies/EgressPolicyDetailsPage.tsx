import { Alert, Button, Card, Skeleton, Space, Table, Tag, Typography } from "antd";
import type { ColumnsType } from "antd/es/table";
import { useTheme } from "@emotion/react";
import { CircleCheck, CircleDashed, Copy, TriangleAlert, Pencil } from "lucide-react";
import { Link, useNavigate, useParams } from "react-router-dom";
import { PageFrame } from "@/components/Structure/PageFrame";
import { resourceIcons } from "@/components/common/resourceIcons";
import { RefreshButton } from "@/components/table/RefreshButton";
import { DeleteResourceButton } from "@/components/table/DeleteResourceButton";
import { copyPath } from "@/components/table/copyFrom";
import { ResourceLink } from "@/components/common/ResourceLink";
import { BackButton } from "@/components/common/BackButton";
import { useGoBack } from "@/router/backLink";
import { agentPageUrl } from "@/components/agent/agentUrl";
import { egressCopy } from "@/components/egress-policy-form/egressPolicyCopy";
import { TLSPassthroughTable } from "@/components/egress-policy-form/TLSPassthroughTable";
import {
  apiClient,
  isNotFound,
  policyUsers,
  useAgentsAcrossNamespaces,
  useEgressPolicy,
  useInvalidateEgressPolicies,
  useSandboxTemplates,
  type EgressAppliedState,
  destinationRules,
  type EgressRule,
  type EgressDestination,
  type EgressPolicyUser,
} from "@/api";
import { buildPath, egressPoliciesTab, paths } from "@/router/routes";

const { Text } = Typography;

// region Helpers

/** One table row per rule, or one for a destination without rules. The first row of each destination spans the rest. */
interface RuleRow {
  key: string;
  origin: string;
  rule?: EgressRule;
  /** Rows the origin cell covers: the rule count on a destination's first row, 0 on the others. */
  span: number;
}

function ruleRows(destinations: readonly EgressDestination[]): RuleRow[] {
  return destinations.flatMap((destination) => {
    const { origin } = destination;
    const rules = destinationRules(destination);
    if (rules.length === 0) return [{ key: origin, origin, span: 1 }];
    return rules.map((rule, index) => ({ key: `${origin}#${index}`, origin, rule, span: index === 0 ? rules.length : 0 }));
  });
}

function AppliedStatus({ user }: { user: EgressPolicyUser }) {
  const theme = useTheme();
  const look: Record<EgressAppliedState, { icon: typeof CircleCheck; color: string }> = {
    applied: { icon: CircleCheck, color: theme.color.successText },
    notApplied: { icon: TriangleAlert, color: theme.color.warningText },
    notReported: { icon: CircleDashed, color: theme.color.textMuted },
  };
  const { icon: Icon, color } = look[user.applied];
  return (
    <div data-testid={`egress-user-applied-${user.name}`}>
      <span css={{ display: "inline-flex", alignItems: "center", gap: theme.space(1.5), color }}>
        <Icon size={14} aria-hidden />
        {egressCopy.applied[user.applied]}
      </span>
      {user.detail ? (
        <Text css={{ display: "block", fontSize: 12, color: theme.color.textMuted }}>{user.detail}</Text>
      ) : null}
    </div>
  );
}

// region Component

export function EgressPolicyDetailsPage() {
  const theme = useTheme();
  const navigate = useNavigate();
  const { namespace, name } = useParams<{ namespace: string; name: string }>();
  const policy = useEgressPolicy(namespace, name);
  const back = useGoBack({ to: egressPoliciesTab, label: egressCopy.details.back });
  const invalidate = useInvalidateEgressPolicies();
  const agents = useAgentsAcrossNamespaces(namespace ? [namespace] : undefined);
  const sandboxTemplates = useSandboxTemplates(namespace);
  const missing = policy.error !== undefined && isNotFound(policy.error);
  const users =
    namespace && name && agents.data && sandboxTemplates.data
      ? policyUsers({ namespace, name }, agents.data, sandboxTemplates.data)
      : undefined;
  const usersError = agents.error ?? sandboxTemplates.error;
  const mono = { fontFamily: theme.font.mono };

  const destinationColumns: ColumnsType<RuleRow> = [
    {
      title: egressCopy.destinationColumns.origin,
      key: "origin",
      // The origin spans its destination's rules.
      onCell: (row) => ({ rowSpan: row.span }),
      render: (_, row) => <Text css={mono}>{row.origin}</Text>,
    },
    {
      title: egressCopy.destinationColumns.header,
      key: "header",
      render: (_, row) => (row.rule ? <Text css={mono}>{row.rule.header}</Text> : "—"),
    },
    {
      title: egressCopy.destinationColumns.prefix,
      key: "prefix",
      // Quoted, so a trailing space stays visible.
      render: (_, row) => (row.rule?.prefix ? <Text css={mono}>"{row.rule.prefix}"</Text> : "—"),
    },
    {
      title: egressCopy.destinationColumns.credential,
      key: "credential",
      render: (_, row) => {
        const rule = row.rule;
        if (rule?.secretKeyRef) {
          return (
            <Space size={4} wrap>
              <Tag>{egressCopy.auth.secret}</Tag>
              <Text css={mono}>
                {rule.secretKeyRef.name}/{rule.secretKeyRef.key}
              </Text>
            </Space>
          );
        }
        if (rule?.actorJwt) {
          return (
            <Space size={4} wrap>
              <Tag>{egressCopy.auth.actorJwt}</Tag>
              <Text css={mono}>{rule.actorJwt.audiences.join(", ")}</Text>
            </Space>
          );
        }
        if (rule?.credentialProvider) {
          return (
            <Space size={4} wrap>
              <Tag>{egressCopy.auth.credentialProvider}</Tag>
              <Text css={mono}>
                {rule.credentialProvider.name}/{rule.credentialProvider.path}
              </Text>
            </Space>
          );
        }
        return <Text css={{ color: theme.color.textMuted }}>{egressCopy.details.noRules}</Text>;
      },
    },
  ];

  const userColumns: ColumnsType<EgressPolicyUser> = [
    {
      title: egressCopy.usersColumns.name,
      key: "name",
      render: (_, user) => {
        const href = user.kind === "Agent" ? agentPageUrl(user) : undefined;
        return href ? (
          <ResourceLink to={href} mono data-testid={`egress-user-link-${user.name}`}>
            {user.name}
          </ResourceLink>
        ) : (
          <Text css={mono}>{user.name}</Text>
        );
      },
    },
    { title: egressCopy.usersColumns.type, key: "kind", render: (_, user) => user.kind },
    { title: egressCopy.usersColumns.applied, key: "applied", render: (_, user) => <AppliedStatus user={user} /> },
  ];

  return (
    <PageFrame
      title={name ? `Egress Policy: ${name}` : egressCopy.list.title}
      icon={resourceIcons.egressPolicy}
      description={namespace && !missing ? egressCopy.details.description(namespace) : undefined}
      actions={
        <Space size={8} wrap>
          <BackButton back={back} testId="egress-policy-back" />
          {policy.data && namespace && name ? (
            <>
              <DeleteResourceButton
                kind={egressCopy.kind}
                name={name}
                outlined
                label="Delete"
                description={egressCopy.deleteWarning(users?.length)}
                onDelete={() => apiClient.egressPolicies.remove(namespace, name)}
                onDeleted={async () => {
                  await invalidate().catch(() => {});
                  await navigate(egressPoliciesTab);
                }}
              />
              <Link to={copyPath(paths.egressPolicyNew, { namespace, name })}>
                <Button icon={<Copy size={14} />} data-testid="egress-policy-copy">
                  New {egressCopy.kind} from this
                </Button>
              </Link>
              <Link to={buildPath(paths.egressPolicyEdit, { namespace, name })}>
                <Button type="primary" icon={<Pencil size={14} />} data-testid="egress-policy-edit">
                  {egressCopy.details.edit}
                </Button>
              </Link>
            </>
          ) : null}
          <RefreshButton onRefresh={policy.refresh} what="Egress policy" loading={policy.isLoading} disabled={missing} iconOnly />
        </Space>
      }
    >
      <Space orientation="vertical" size="middle" css={{ display: "flex" }}>
        {missing ? (
          <Alert
            type="warning"
            showIcon
            title={egressCopy.details.notFoundTitle}
            description={egressCopy.details.notFound(`${namespace}/${name}`)}
            data-testid="egress-policy-not-found"
            action={
              <Link to={egressPoliciesTab}>
                <Button size="small">{egressCopy.details.back}</Button>
              </Link>
            }
          />
        ) : policy.error ? (
          <Alert
            type="error"
            showIcon
            title={egressCopy.details.loadError}
            description={policy.error.message}
            data-testid="egress-policy-error"
            action={<Button size="small" onClick={() => void policy.refresh()}>Try again</Button>}
          />
        ) : null}

        {!missing && !policy.error ? (
          <Card title={egressCopy.details.destinations} data-testid="egress-policy-destinations">
            {policy.data ? (
              <Table<RuleRow>
                rowKey="key"
                size="small"
                columns={destinationColumns}
                dataSource={ruleRows(policy.data.resource.spec.destinations)}
                pagination={false}
                scroll={{ x: "max-content" }}
              />
            ) : (
              <Skeleton active paragraph={{ rows: 3 }} data-testid="egress-policy-loading" />
            )}
          </Card>
        ) : null}

        {policy.data?.resource.spec.tlsPassthrough?.length ? (
          <Card title={egressCopy.details.tlsPassthrough} data-testid="egress-policy-tls-passthrough">
            <Text css={{ display: "block", marginBottom: theme.space(3), color: theme.color.textMuted }}>
              {egressCopy.details.tlsPassthroughHelp}
            </Text>
            <TLSPassthroughTable entries={policy.data.resource.spec.tlsPassthrough} />
          </Card>
        ) : null}

        {!missing && !policy.error ? (
          <Card title={egressCopy.details.usedBy} data-testid="egress-policy-users">
            <Text css={{ display: "block", marginBottom: theme.space(3), color: theme.color.textMuted }}>
              {egressCopy.details.usedByHelp} {egressCopy.usedByScope}
            </Text>
            {usersError ? (
              <Alert type="error" showIcon title={egressCopy.details.usedByError} description={usersError.message} />
            ) : (
              <Table<EgressPolicyUser>
                rowKey={(user) => `${user.kind}/${user.name}`}
                size="small"
                columns={userColumns}
                dataSource={users ?? []}
                loading={users === undefined}
                pagination={false}
                scroll={{ x: "max-content" }}
                locale={{ emptyText: users ? egressCopy.details.usedByEmpty : " " }}
              />
            )}
          </Card>
        ) : null}
      </Space>
    </PageFrame>
  );
}
