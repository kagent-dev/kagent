import { Alert, Button, Card, Descriptions, Skeleton, Space, Table, Tag, Typography } from "antd";
import type { DescriptionsProps } from "antd";
import type { ColumnsType } from "antd/es/table";
import { useTheme } from "@emotion/react";
import { CircleCheck, CircleDashed, Copy, TriangleAlert, Pencil } from "lucide-react";
import { Link, useNavigate, useParams } from "react-router-dom";
import { PageFrame } from "@/components/Structure/PageFrame";
import { durationLabel } from "@/components/form/duration";
import { resourceIcons } from "@/components/common/resourceIcons";
import { RefreshButton } from "@/components/table/RefreshButton";
import { DeleteResourceButton } from "@/components/table/DeleteResourceButton";
import { copyPath } from "@/components/table/copyFrom";
import { ResourceLink } from "@/components/common/ResourceLink";
import { ReturnBackLink } from "@/components/form/BackLink";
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

/** The CRD's token lifetime when `expirationSeconds` is unset. */
const DEFAULT_LIFETIME_SECONDS = 900;

/** One rule's fields, labelled as the form labels them. Secrets show only their name and key. */
function RuleDetails({ rule, number, testId }: { rule: EgressRule; number: number; testId: string }) {
  const theme = useTheme();
  const mono = { fontFamily: theme.font.mono };
  const credential = rule.secretKeyRef
    ? egressCopy.auth.secret
    : rule.actorJwt
      ? egressCopy.auth.actorJwt
      : rule.credentialProvider
        ? egressCopy.auth.credentialProvider
        : rule.tokenExchange
          ? egressCopy.auth.tokenExchange
          : egressCopy.auth.none;
  const lifetime = rule.actorJwt?.expirationSeconds;
  const items: DescriptionsProps["items"] = [
    { key: "credential", label: egressCopy.destinationColumns.credential, children: <Tag>{credential}</Tag> },
    { key: "header", label: egressCopy.form.header, children: <Text css={mono}>{rule.header}</Text> },
    // Quoted, so a trailing space stays visible.
    { key: "prefix", label: egressCopy.form.prefix, children: rule.prefix ? <Text css={mono}>"{rule.prefix}"</Text> : "—" },
    ...(rule.secretKeyRef
      ? [
          { key: "secretName", label: egressCopy.form.secretName, children: <Text css={mono}>{rule.secretKeyRef.name}</Text> },
          { key: "secretKey", label: egressCopy.form.secretKey, children: <Text css={mono}>{rule.secretKeyRef.key}</Text> },
        ]
      : []),
    ...(rule.credentialProvider
      ? [
          { key: "providerName", label: egressCopy.form.providerName, children: <Text css={mono}>{rule.credentialProvider.name}</Text> },
          { key: "providerPath", label: egressCopy.form.providerPath, children: <Text css={mono}>{rule.credentialProvider.path}</Text> },
        ]
      : []),
    ...(rule.actorJwt
      ? [
          {
            key: "audiences",
            label: egressCopy.form.audiences,
            children: (
              <Space size={4} wrap>
                {rule.actorJwt.audiences.map((audience) => <Tag key={audience} css={mono}>{audience}</Tag>)}
              </Space>
            ),
          },
          {
            key: "lifetime",
            label: egressCopy.form.lifetime,
            children:
              lifetime === undefined
                ? egressCopy.details.defaultLifetime(durationLabel(DEFAULT_LIFETIME_SECONDS))
                : durationLabel(lifetime),
          },
        ]
      : []),
    ...(rule.tokenExchange
      ? [
          { key: "tokenUrl", label: egressCopy.form.tokenUrl, children: <Text css={mono}>{rule.tokenExchange.tokenUrl}</Text> },
          {
            key: "subjectAudiences",
            label: egressCopy.form.subjectAudiences,
            children: (
              <Space size={4} wrap>
                {rule.tokenExchange.subjectActorJwt.audiences.map((audience) => <Tag key={audience} css={mono}>{audience}</Tag>)}
              </Space>
            ),
          },
        ]
      : []),
  ];
  return (
    <Descriptions
      bordered
      size="small"
      column={1}
      title={egressCopy.form.ruleTitle(number)}
      items={items}
      styles={{ label: { width: 180 } }}
      data-testid={testId}
    />
  );
}

function DestinationDetails({ destination, number }: { destination: EgressDestination; number: number }) {
  const theme = useTheme();
  const rules = destinationRules(destination);
  const testId = `egress-policy-destination-${number - 1}`;
  return (
    <Card
      size="small"
      type="inner"
      title={
        <span css={{ display: "inline-flex", gap: theme.space(2), alignItems: "baseline", flexWrap: "wrap" }}>
          {egressCopy.form.destinationTitle(number)}
          <Text css={{ fontFamily: theme.font.mono, fontWeight: "normal" }}>{destination.origin}</Text>
        </span>
      }
      data-testid={testId}
    >
      {rules.length === 0 ? (
        <Text css={{ color: theme.color.textMuted }}>{egressCopy.details.noRules}</Text>
      ) : (
        <Space orientation="vertical" size="middle" css={{ display: "flex" }}>
          {rules.map((rule, index) => (
            <RuleDetails key={index} rule={rule} number={index + 1} testId={`${testId}-rule-${index}`} />
          ))}
        </Space>
      )}
    </Card>
  );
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
  const back = useGoBack({ to: egressPoliciesTab, label: egressCopy.page.title });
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

  const userColumns: ColumnsType<EgressPolicyUser> = [
    {
      title: egressCopy.usersColumns.name,
      key: "name",
      render: (_, user) => {
        const href = user.kind === "Agent" ? agentPageUrl(user) : undefined;
        return href ? (
          <ResourceLink to={href} mono icon={resourceIcons.agent} data-testid={`egress-user-link-${user.name}`}>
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
    <>
    <ReturnBackLink back={back} testId="egress-policy-back" />
    <PageFrame
      title={name || egressCopy.list.title}
      kind={name ? "Egress Policy" : undefined}
      icon={resourceIcons.egressPolicy}
      description={namespace && !missing ? egressCopy.details.description(namespace) : undefined}
      actions={
        <Space size={8} wrap>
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
              <Space orientation="vertical" size="middle" css={{ display: "flex" }}>
                {policy.data.resource.spec.destinations.map((destination, index) => (
                  <DestinationDetails key={index} destination={destination} number={index + 1} />
                ))}
              </Space>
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
    </>
  );
}
