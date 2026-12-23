import type { ReactNode } from "react";
import { Alert, Button, Descriptions, Skeleton, Space, Tag, Typography } from "antd";
import type { DescriptionsProps } from "antd";
import { useTheme } from "@emotion/react";
import { Copy, Pencil } from "lucide-react";
import { Link, useLocation, useNavigate, useParams } from "react-router-dom";
import { PageFrame } from "@/components/Structure/PageFrame";
import { ReturnBackLink } from "@/components/form/BackLink";
import { RefreshButton } from "@/components/table/RefreshButton";
import { DeleteResourceButton } from "@/components/table/DeleteResourceButton";
import { copyPath } from "@/components/table/copyFrom";
import { resourceIcons } from "@/components/common/resourceIcons";
import { ProviderIconWithLabel } from "@/components/model-form/ProviderIcon";
import { providerDisplayName } from "@/components/model-form/providerInfo";
import { modelDraftFrom } from "@/components/model-form/modelDraft";
import { backLinkState, useGoBack } from "@/router/backLink";
import { buildPath, paths } from "@/router/routes";
import { apiClient, isNotFound, useInvalidateModels, useModel, type ModelConfigSpec } from "@/api";

const { Text } = Typography;

function allowedNamespacesText(allowed: ModelConfigSpec["allowedNamespaces"]): string | undefined {
  if (!allowed?.from) return undefined;
  if (allowed.from === "All") return "All namespaces";
  if (allowed.from === "Same") return "This namespace only";
  const labels = Object.entries(allowed.selector?.matchLabels ?? {}).map(([key, value]) => `${key}=${value}`);
  const expressions = (allowed.selector?.matchExpressions ?? []).map(
    (expression) => `${expression.key} ${expression.operator}${expression.values?.length ? ` (${expression.values.join(", ")})` : ""}`,
  );
  const terms = [...labels, ...expressions];
  return terms.length ? `Namespaces matching ${terms.join(", ")}` : "Namespaces matching a selector";
}

/** One model configuration, read-only. Editing is `ModelEditPage`, reached from Edit. */
export function ModelDetailsPage() {
  const theme = useTheme();
  const location = useLocation();
  const navigate = useNavigate();
  const { namespace, name } = useParams<{ namespace: string; name: string }>();
  const back = useGoBack({ to: paths.models, label: "Models" });
  const model = useModel(namespace, name);
  const invalidateModels = useInvalidateModels();
  const missing = model.error !== undefined && isNotFound(model.error);
  const spec = model.data?.spec;
  const mono = { fontFamily: theme.font.mono, fontSize: 12 };
  const muted = { color: theme.color.textMuted };

  const credential = (spec: ModelConfigSpec): ReactNode => {
    if (spec.actorJwt) {
      return (
        <Space size={4} wrap>
          <Tag>Actor JWT</Tag>
          <Text css={mono}>{spec.actorJwt.audiences.join(", ")}</Text>
        </Space>
      );
    }
    if (spec.tokenExchange) {
      return (
        <Space size={4} wrap>
          <Tag>Token exchange</Tag>
          <Text css={mono} data-testid="model-detail-token-url">
            {spec.tokenExchange.tokenUrl}
          </Text>
        </Space>
      );
    }
    if (spec.tokenPassthrough) return <Tag>Passthrough</Tag>;
    if (spec.apiKeySecret) {
      return (
        <Space size={4} wrap>
          <Tag>Secret</Tag>
          <Text css={mono} data-testid="model-detail-secret">
            {spec.apiKeySecretKey ? `${spec.apiKeySecret}/${spec.apiKeySecretKey}` : spec.apiKeySecret}
          </Text>
        </Space>
      );
    }
    return <Text css={muted}>No credential</Text>;
  };

  const params = model.data
    ? Object.entries(modelDraftFrom(model.data).params).sort(([left], [right]) => left.localeCompare(right))
    : [];
  // Header values can carry tokens, so only the names are shown.
  const headers = Object.keys(spec?.defaultHeaders ?? {}).sort();
  const allowed = allowedNamespacesText(spec?.allowedNamespaces);
  const fields: DescriptionsProps["items"] = spec
    ? [
        { key: "namespace", label: "Namespace", children: namespace },
        {
          key: "provider",
          label: "Provider",
          children: <ProviderIconWithLabel type={spec.provider} label={providerDisplayName(spec.provider)} />,
        },
        { key: "model", label: "Model", children: <Text css={mono}>{spec.model}</Text> },
        { key: "credential", label: "Credential", children: credential(spec) },
        ...(allowed ? [{ key: "allowed", label: "Allowed namespaces", children: allowed }] : []),
        ...(params.length
          ? [{
              key: "params",
              label: "Parameters",
              children: (
                <div css={{ display: "grid", gridTemplateColumns: "max-content 1fr", alignItems: "baseline", columnGap: theme.space(4), rowGap: theme.space(1) }}>
                  {params.map(([param, value]) => (
                    <div key={param} css={{ display: "contents" }}>
                      <Text css={muted}>{param}</Text>
                      <Text css={{ ...mono, wordBreak: "break-all" }}>{value}</Text>
                    </div>
                  ))}
                </div>
              ),
            }]
          : []),
        ...(headers.length
          ? [{
              key: "headers",
              label: "Default headers",
              children: (
                <Space size={4} wrap>
                  {headers.map((header) => <Tag key={header} css={{ fontFamily: theme.font.mono }}>{header}</Tag>)}
                </Space>
              ),
            }]
          : []),
        ...(spec.tls?.disableVerify
          ? [{ key: "tls", label: "TLS", children: <Tag color="warning">Certificate checks off</Tag> }]
          : []),
      ]
    : [];

  return (
    <>
      <ReturnBackLink back={back} />
      <PageFrame
        title={name || "Model"}
        kind={name ? "Model" : undefined}
        icon={resourceIcons.model}
        actions={
          <Space size={8} wrap>
            {model.data && namespace && name ? (
              <>
                <DeleteResourceButton
                  kind="model"
                  name={name}
                  outlined
                  label="Delete"
                  onDelete={() => apiClient.models.remove(namespace, name)}
                  onDeleted={async () => {
                    await invalidateModels().catch(() => {});
                    await navigate(paths.models);
                  }}
                />
                <Link to={copyPath(paths.modelNew, { namespace, name })}>
                  <Button icon={<Copy size={14} />} data-testid="model-copy">
                    New model from this
                  </Button>
                </Link>
                <Link to={buildPath(paths.modelEdit, { namespace, name })} state={backLinkState(location, "Model")}>
                  <Button type="primary" icon={<Pencil size={14} />} data-testid="model-edit">
                    Edit
                  </Button>
                </Link>
              </>
            ) : null}
            <RefreshButton onRefresh={model.refresh} what="Model" loading={model.isLoading} disabled={missing} iconOnly />
          </Space>
        }
      >
        <Space orientation="vertical" size="middle" css={{ display: "flex" }}>
          {missing ? (
            <Alert
              type="warning"
              showIcon
              title="This model does not exist"
              description={`No model named ${namespace}/${name} was found. It may have been deleted.`}
              data-testid="model-detail-not-found"
              action={
                <Link to={paths.models}>
                  <Button size="small">Back to models</Button>
                </Link>
              }
            />
          ) : model.error ? (
            <Alert
              type="error"
              showIcon
              title="Could not load this model"
              description={model.error.message}
              data-testid="model-detail-error"
              action={<Button size="small" onClick={() => void model.refresh()}>Try again</Button>}
            />
          ) : null}

          {model.data ? (
            <Descriptions
              bordered
              column={1}
              size="small"
              items={fields}
              styles={{ label: { width: 180 } }}
              data-testid="model-details"
            />
          ) : !model.error ? (
            <Skeleton active paragraph={{ rows: 4 }} data-testid="model-detail-loading" />
          ) : null}
        </Space>
      </PageFrame>
    </>
  );
}
