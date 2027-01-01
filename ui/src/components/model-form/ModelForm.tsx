import { useEffect, useMemo, useState } from "react";
import {
  Alert,
  AutoComplete,
  Button,
  Checkbox,
  Col,
  Collapse,
  Form,
  Input,
  Radio,
  Row,
  Select,
  Space,
  Tooltip,
  Typography,
} from "antd";
import { keyframes, useTheme } from "@emotion/react";
import { AlertTriangle, ExternalLink, RefreshCw } from "lucide-react";
import { SubmitError } from "@/components/common/SubmitError";
import { DurationInput } from "@/components/form/DurationInput";
import { secondsFromText, secondsText } from "@/components/form/duration";
import { FormActions } from "@/components/form/FormActions";
import { FormColumn } from "@/components/form/FormColumn";
import { FormField } from "@/components/form/FormField";
import { FieldRow } from "@/components/form/FieldRow";
import { NameInput } from "@/components/form/NameInput";
import { KeyValueList } from "@/components/form/KeyValueList";
import { ListInput } from "@/components/form/ListInput";
import { OptionPanel } from "@/components/form/OptionPanel";
import { NamespaceSelect } from "@/components/form/NamespaceSelect";
import { UnsavedChangesModal } from "@/components/form/UnsavedChangesModal";
import { useSubmitValidation } from "@/components/form/useSubmitValidation";
import { useUnsavedChangesGuard } from "@/components/form/useUnsavedChangesGuard";
import {
  RESOURCE_NAME_HINT,
  isValidResourceName,
  slugifyResourceName,
} from "@/components/common/resourceName";
import { paths } from "@/router/routes";
import {
  useDiscoveredModels,
  useProviderModels,
  useProviders,
  type CreateModelConfigRequest,
} from "@/api";
import type { OpenAIAPIFormat, OpenAIReasoningEffort } from "@/api/domain/models";
import {
  authTypeForProvider,
  supportsActorJWT,
  buildModelPayload,
  emptyModelDraft,
  modelDraftIssues,
  newHeaderRow,
  paramLabel,
  type ModelAuthType,
  type ModelDraft,
  type ModelTls,
} from "./modelDraft";
import {
  OLLAMA_DEFAULT_TAG,
  OLLAMA_PROVIDER,
  PROVIDER_INFO,
  providerDisplayName,
  supportsPassthrough,
} from "./providerInfo";
import { ProviderIconWithLabel } from "./ProviderIcon";

const { Text } = Typography;

/** The provider param (`baseUrl` in the OpenAI config) a discovery source's endpoint fills. */
const BASE_URL_PARAM = "baseUrl";

/**
 * Provider params whose values are a fixed CRD enum (`OpenAIAPIFormat`,
 * `OpenAIReasoningEffort`), rendered as a select with help rather than free text.
 * `ListSupportedModelProviders` reports param names only, not their allowed values,
 * so the values are kept here, typed against `@/api/domain/models`.
 */
const ENUM_PARAMS: Record<string, { values: string[]; help: string }> = {
  apiFormat: {
    values: ["chatCompletions", "responses"] satisfies OpenAIAPIFormat[],
    help: "chatCompletions (default) posts to /v1/chat/completions; responses posts to /v1/responses. Codex requires responses.",
  },
  reasoningEffort: {
    values: ["none", "minimal", "low", "medium", "high", "xhigh", "max"] satisfies OpenAIReasoningEffort[],
    help: "How many reasoning tokens the model spends before answering; none disables reasoning. Supported values vary by model.",
  },
};

interface ModelFormProps {
  onSubmit: (payload: CreateModelConfigRequest) => Promise<void>;
  /** Called after a successful save, once the guard has stood down; usually navigates. */
  onSaved: () => void;
  initial?: ModelDraft;
  outcome?: "created" | "saved";
  submitLabel?: string;
  identityLocked?: boolean;
  additionalProviderOptions?: Array<{ value: string; label: string }>;
  onProviderChange?: (provider: string) => void;
  allowProviderSelectionWhenIdentityLocked?: boolean;
  /** Keeps the draft in its starting namespace, for callers that need the model there. */
  namespaceLocked?: boolean;
  /** Cancel's action; without it, Cancel links to the models list. */
  onCancel?: () => void;
  /** Told whenever the draft starts or stops differing from the one it opened with. */
  onDirtyChange?: (dirty: boolean) => void;
}

/** The draft by value, minus the header rows' bookkeeping ids, for dirty checks. */
function draftContents(draft: ModelDraft): string {
  return JSON.stringify({
    ...draft,
    defaultHeaders: draft.defaultHeaders.map((row) => [row.key, row.value]),
  });
}

const spin = keyframes({ from: { transform: "rotate(0deg)" }, to: { transform: "rotate(360deg)" } });

/** A small "open the provider's docs" link, when there is one to open. */
function DocsLink({ href, title }: { href?: string; title: string }) {
  const theme = useTheme();
  if (!href) return null;
  return (
    <a
      href={href}
      target="_blank"
      rel="noopener noreferrer"
      title={title}
      css={{
        display: "inline-flex",
        alignItems: "center",
        gap: 4,
        color: theme.color.textMuted,
        fontSize: 12,
      }}
    >
      <ExternalLink size={12} aria-hidden />
    </a>
  );
}

/**
 * The fields of a model configuration, for creating one or changing one.
 *
 * Shared by the create and edit pages: the form owns the fields and whether they
 * are allowed through; the page owns the request and what happens afterwards.
 *
 * Beyond the identity and the provider/model pair, three things a configuration
 * actually needs are here: its credential (typed inline and materialised into a
 * Secret, or opted out of), and the provider's own parameters — required ones like
 * an Azure endpoint or a Bedrock region, and the optional tuning knobs each
 * provider exposes.
 */
export function ModelForm({
  onSubmit,
  onSaved,
  initial,
  outcome = "created",
  submitLabel = "Create",
  identityLocked = false,
  additionalProviderOptions = [],
  onProviderChange,
  allowProviderSelectionWhenIdentityLocked = false,
  namespaceLocked = false,
  onCancel,
  onDirtyChange,
}: ModelFormProps) {
  const theme = useTheme();
  // A copy also starts from `initial`, so only a save of an existing model is an edit.
  const isEdit = outcome === "saved";

  const providers = useProviders();
  const providerModels = useProviderModels();

  const [draft, setDraft] = useState<ModelDraft>(initial ?? emptyModelDraft());
  const [baseline] = useState(() => draftContents(draft));
  const [optionalOpen, setOptionalOpen] = useState(false);
  const [saving, setSaving] = useState(false);
  const [refreshSpins, setRefreshSpins] = useState(0);
  const [failure, setFailure] = useState<unknown>();
  // The discovery source chosen for the model picker. UI-only: never in the payload.
  const [sourceName, setSourceName] = useState<string>();
  // The base URL this form filled in from a source, so it can be told from one typed.
  const [autoFilledUrl, setAutoFilledUrl] = useState<string>();

  const set = <K extends keyof ModelDraft>(key: K, value: ModelDraft[K]) => {
    setDraft((current) => ({ ...current, [key]: value }));
    setFailure(undefined);
  };

  const setParam = (key: string, value: string) => {
    setDraft((current) => ({
      ...current,
      params: { ...current.params, [key]: value },
    }));
    setFailure(undefined);
  };

  const setTls = <K extends keyof ModelTls>(key: K, value: ModelTls[K]) => {
    setDraft((current) => ({
      ...current,
      tls: { ...current.tls, [key]: value },
    }));
    setFailure(undefined);
  };

  const addHeader = () =>
    setDraft((current) => ({
      ...current,
      defaultHeaders: [...current.defaultHeaders, newHeaderRow()],
    }));
  const setHeader = (id: string, field: "key" | "value", value: string) =>
    setDraft((current) => ({
      ...current,
      defaultHeaders: current.defaultHeaders.map((row) =>
        row.id === id ? { ...row, [field]: value } : row,
      ),
    }));
  const removeHeader = (id: string) =>
    setDraft((current) => ({
      ...current,
      defaultHeaders: current.defaultHeaders.filter((row) => row.id !== id),
    }));

  // Stock providers only: a configured one is a discovery source, with no parameter
  // lists, and sharing a `type` with a stock one it would shadow it in the lookup below.
  const providerList = useMemo(
    () =>
      (providers.data ?? [])
        .filter((item) => item.source !== "configured")
        .sort((a, b) =>
          providerDisplayName(a.type).localeCompare(providerDisplayName(b.type)),
        ),
    [providers.data],
  );
  const providerSelectOptions = useMemo(() => {
    // One option per provider *type*, because that is what the draft stores.
    const seen = new Set<string>();
    const keepFirst = (item: { value: string }) => {
      if (seen.has(item.value)) return false;
      seen.add(item.value);
      return true;
    };

    const base = providerList
      .map((item) => ({
        value: item.type,
        label: providerDisplayName(item.type),
      }))
      .filter(keepFirst);

    return [...base, ...additionalProviderOptions.filter(keepFirst)];
  }, [providerList, additionalProviderOptions]);
  const selectedProvider = useMemo(
    () => providerList.find((item) => item.type === draft.provider),
    [providerList, draft.provider],
  );
  const requiredKeys = useMemo(
    () => selectedProvider?.requiredParams ?? [],
    [selectedProvider],
  );
  const optionalKeys = useMemo(
    () => selectedProvider?.optionalParams ?? [],
    [selectedProvider],
  );

  const sources = useMemo(
    () =>
      (providers.data ?? []).filter(
        (item) => item.source === "configured" && item.type === draft.provider,
      ),
    [providers.data, draft.provider],
  );
  // Looked up rather than trusted: a source that stops being Ready leaves the list,
  // and the form then falls back to the built-in models instead of a dead choice.
  const source = sources.find((item) => item.name === sourceName);
  const discovery = useDiscoveredModels(source?.name);

  const modelsForProvider = useMemo(
    () => (draft.provider ? (providerModels.data?.[draft.provider] ?? []) : []),
    [draft.provider, providerModels.data],
  );
  // Discovered ids carry no function-calling metadata, so with a source chosen
  // there is no `selectedModel` and the warning below stays quiet: unknown is not
  // "unsupported".
  const modelOptions = source
    ? (discovery.data ?? [])
    : modelsForProvider.map((item) => item.name);
  const discovering = !!source && (discovery.isLoading || discovery.isValidating);
  const selectedModel = source
    ? undefined
    : modelsForProvider.find((m) => m.name === draft.model);
  const refreshing = providers.isLoading || providerModels.isLoading || discovering;
  const isOllama = draft.provider === OLLAMA_PROVIDER;
  const info = draft.provider ? PROVIDER_INFO[draft.provider] : undefined;

  // Passthrough only where the CRD allows it; `changeProvider` resets the mode
  // when switching to a provider that forbids it, so this never strands an
  // invalid selection. Ollama gets "Existing secret" alone: it needs no
  // credential locally, but one is what authenticates an Ollama Cloud model, and
  // the chart's OLLAMA_API_KEY already lives in a Secret.
  //
  // "No credential" has to be offered alongside it: a new draft starts on
  // "apiKey" (see newDraft), so with only "Existing secret" here an Ollama draft
  // opened with nothing selected and no way back once that button was clicked.
  const authOptions: { label: string; value: ModelAuthType }[] = isOllama
    ? [
        { label: "Existing secret", value: "secret" },
        { label: "No credential", value: "none" },
      ]
    : [
        { label: "API key", value: "apiKey" },
        { label: "Existing secret", value: "secret" },
        ...(supportsPassthrough(draft.provider)
          ? [{ label: "Passthrough", value: "passthrough" as const }]
          : []),
        { label: "No credential", value: "none" },
      ];

  if (supportsActorJWT(draft.provider)) authOptions.push({ label: "Actor JWT", value: "actorJwt" });
  // Offered only to keep an exchange the model already has; the form does not build one.
  if (draft.tokenExchange && supportsActorJWT(draft.provider)) authOptions.push({ label: "Token exchange", value: "tokenExchange" });

  // An empty name falls back to the model's own, which is almost always what a new configuration is called.
  const modelName = slugifyResourceName(draft.model ?? "");
  const effectiveName = draft.name.trim() || modelName;
  const effective = useMemo<ModelDraft>(
    () => ({ ...draft, name: effectiveName }),
    [draft, effectiveName],
  );

  // The name is optional: with no model to fall back to, the model's own issue says what is missing.
  const issues = useMemo(
    () =>
      modelDraftIssues(effective, {
        isValidName: isValidResourceName,
        nameHint: RESOURCE_NAME_HINT,
        requiredParamKeys: requiredKeys,
        isEdit,
      }).filter((issue) => issue.field !== "name" || effectiveName !== ""),
    [effective, effectiveName, requiredKeys, isEdit],
  );
  const validation = useSubmitValidation(issues);
  const fieldFor = validation.field;

  const isDirty = draftContents(effective) !== baseline;
  const { blocker, release } = useUnsavedChangesGuard(isDirty);
  useEffect(() => onDirtyChange?.(isDirty), [isDirty, onDirtyChange]);

  // The Secret name/key fields, shared by every provider that offers "Existing secret".
  const settingsLabel = `${authOptions.find((option) => option.value === draft.authType)?.label ?? ""} settings`;
  const secretFields = (
    <OptionPanel label={settingsLabel} data-testid="model-auth-panel">
      <FormField
        label="Existing secret"
        required
        {...fieldFor("apiKeySecret")}
        help="The Secret to read the API key from."
      >
        <Input
          data-testid="model-api-key-secret"
          placeholder={isOllama ? "kagent-ollama-cloud" : "kagent-openai"}
          value={draft.apiKeySecret}
          onChange={(event) => set("apiKeySecret", event.target.value)}
        />
      </FormField>
      <FormField
        label="Key in secret"
        required={false}
        help={
          isOllama
            ? "Defaults to OLLAMA_API_KEY."
            : "Defaults to the provider's usual key."
        }
      >
        <Input
          data-testid="model-api-key-secret-key"
          placeholder={isOllama ? "OLLAMA_API_KEY" : "OPENAI_API_KEY"}
          value={draft.apiKeySecretKey}
          onChange={(event) => set("apiKeySecretKey", event.target.value)}
        />
      </FormField>
    </OptionPanel>
  );

  const hasBaseUrlParam =
    requiredKeys.includes(BASE_URL_PARAM) || optionalKeys.includes(BASE_URL_PARAM);

  // Fills the base URL from the source's endpoint, but only over an empty field or
  // one this form filled itself; a URL the user typed is theirs.
  const chooseSource = (next?: string) => {
    const endpoint = sources.find((item) => item.name === next)?.endpoint ?? "";
    setSourceName(next);
    const current = draft.params[BASE_URL_PARAM] ?? "";
    if (hasBaseUrlParam && (current === "" || current === autoFilledUrl)) {
      setParam(BASE_URL_PARAM, endpoint);
      setAutoFilledUrl(endpoint || undefined);
    }
  };

  const refreshModels = () => {
    void providers.refresh();
    void providerModels.refresh();
    // Failure shows in the discovery notice, so it is not re-thrown here.
    if (source) discovery.refresh().catch(() => {});
  };

  const changeProvider = (type: string) => {
    setSourceName(undefined);
    setAutoFilledUrl(undefined);
    // The previous model, tag and parameters belong to the old provider, so they
    // are cleared rather than carried onto one that does not offer them.
    // The auth mode is reset whenever the new provider does not offer it: a
    // passthrough selection for a provider that forbids it, and "apiKey" for
    // Ollama, which takes an existing Secret only. Leaving it would render a
    // radio group with nothing selected.
    setDraft((current) => ({
      ...current,
      provider: type,
      model: undefined,
      modelTag: "",
      params: {},
      authType: authTypeForProvider(type, current.authType),
    }));
    setFailure(undefined);
    onProviderChange?.(type);
  };

  const optionalError = optionalKeys.some((key) => fieldFor(`param:${key}`).error !== undefined);

  const submit = async () => {
    setFailure(undefined);
    if (!validation.attempt()) return;

    setSaving(true);
    try {
      await onSubmit(buildModelPayload(effective));
      release();
      onSaved();
    } catch (error) {
      setFailure(error);
    } finally {
      setSaving(false);
    }
  };

  const paramField = (key: string, required: boolean) => {
    const value = draft.params[key] ?? "";
    const label = paramLabel(key);
    return (
      <FormField
        key={key}
        label={label}
        required={required}
        {...fieldFor(`param:${key}`)}
        help={ENUM_PARAMS[key]?.help}
      >
        {ENUM_PARAMS[key] ? (
          <Select
            data-testid={`model-param-${key}`}
            placeholder={`Choose ${label.toLowerCase()}`}
            allowClear={!required}
            value={value || undefined}
            options={ENUM_PARAMS[key].values.map((option) => ({ label: option, value: option }))}
            onChange={(next?: string) => setParam(key, next ?? "")}
          />
        ) : /timeout$/i.test(key) ? (
          <DurationInput
            data-testid={`model-param-${key}`}
            min={1}
            value={secondsFromText(value)}
            onChange={(seconds) => setParam(key, secondsText(seconds === null ? null : Math.round(seconds)))}
          />
        ) : (
          <Input
            data-testid={`model-param-${key}`}
            placeholder={`Enter ${label.toLowerCase()}`}
            value={value}
            onChange={(event) => setParam(key, event.target.value)}
          />
        )}
      </FormField>
    );
  };

  return (
    <FormColumn>
      {providers.error || providerModels.error ? (
        <Alert
          type="warning"
          showIcon
          data-testid="model-providers-error"
          title="Could not load the provider list"
          description="Providers and models cannot be chosen until it loads."
          action={
            <Button
              size="small"
              onClick={refreshModels}
            >
              Try again
            </Button>
          }
        />
      ) : null}

      <Form layout="vertical" component="div">
        <Row gutter={16}>
          <Col xs={24} md={12}>
            <FormField
              label={
                <Space size={6}>
                  Provider
                  <DocsLink
                    href={info?.modelDocsLink}
                    title={`${providerDisplayName(draft.provider ?? "")} model docs`}
                  />
                </Space>
              }
              required
              {...fieldFor("provider")}
              help="Choose where the model runs."
            >
              <div css={{ display: "flex", gap: theme.space(2) }}>
                <Select
                  data-testid="model-provider"
                  placeholder="Select a provider"
                  value={draft.provider}
                  loading={providers.isLoading}
                  disabled={identityLocked && !allowProviderSelectionWhenIdentityLocked}
                  css={{ flex: 1, minWidth: 0 }}
                  options={providerSelectOptions}
                  autoComplete="off"
                  showSearch={{ optionFilterProp: "label" }}
                  onChange={changeProvider}
                  optionRender={(o) => (
                    <ProviderIconWithLabel type={String(o.value ?? "")} label={o.label} />
                  )}
                  labelRender={(l) => (
                    <ProviderIconWithLabel type={String(l.value ?? "")} label={l.label} />
                  )}
                />
                {/* A refresh, so a provider configured after this page loaded, or its newly pulled models, is reachable without a reload. */}
                <Tooltip title="Refresh models">
                  <Button
                    data-testid="model-fetch"
                    aria-label="Refresh models"
                    aria-busy={refreshing}
                    css={{ flexShrink: 0 }}
                    icon={
                      // Keyed by click count, so each click replays the turn; it keeps turning while loading.
                      <RefreshCw
                        key={refreshSpins}
                        size={16}
                        aria-hidden
                        css={{
                          animation: refreshing
                            ? `${spin} 800ms linear infinite`
                            : refreshSpins > 0 ? `${spin} 500ms ease-out` : undefined,
                          "@media (prefers-reduced-motion: reduce)": { animation: "none" },
                        }}
                      />
                    }
                    onClick={() => {
                      setRefreshSpins((count) => count + 1);
                      refreshModels();
                    }}
                  />
                </Tooltip>
              </div>
            </FormField>
          </Col>

          <Col xs={24} md={12}>
            <FormField
              label="Provider model"
              required
              {...fieldFor("model")}
              help="Pick from the list, or type a model name."
            >
              <AutoComplete
                autoComplete="off"
                data-testid="model-model"
                placeholder={draft.provider ? "Select or type a model" : "Pick a provider first"}
                value={draft.model}
                disabled={
                  !draft.provider || (identityLocked && !allowProviderSelectionWhenIdentityLocked)
                }
                notFoundContent={discovering ? "Loading models…" : undefined}
                options={modelOptions.map((name) => ({ value: name }))}
                filterOption={(input, option) =>
                  (option?.value ?? "").toLowerCase().includes(input.toLowerCase())
                }
                onChange={(next) => set("model", next)}
              />
              {selectedModel && selectedModel.function_calling === false ? (
                <Text
                  data-testid="model-fc-warning"
                  css={{
                    display: "inline-flex",
                    alignItems: "center",
                    gap: 6,
                    marginTop: 6,
                    color: theme.color.warning,
                    fontSize: 12,
                  }}
                >
                  <AlertTriangle size={14} aria-hidden />
                  This model does not support function calling, so agents cannot call tools with it.
                </Text>
              ) : null}
            </FormField>
          </Col>
        </Row>

        {sources.length > 0 ? (
          <FormField
            label="Discover models from"
            required={false}
            help={
              source?.endpoint
                ? `Models are listed live from ${source.endpoint}.`
                : "Lists the models a configured endpoint offers right now."
            }
          >
            <Select
              data-testid="model-discovery-source"
              aria-label="Discover models from"
              placeholder="None — use the built-in list"
              allowClear
              loading={discovering}
              value={source?.name}
              disabled={identityLocked && !allowProviderSelectionWhenIdentityLocked}
              options={sources.map((item) => ({
                value: item.name,
                label: item.name,
                endpoint: item.endpoint,
              }))}
              optionRender={(o) => (
                <div>
                  <div>{o.label}</div>
                  {o.data.endpoint ? (
                    <Text css={{ fontSize: 12, color: theme.color.textMuted }}>
                      {o.data.endpoint}
                    </Text>
                  ) : null}
                </div>
              )}
              onChange={chooseSource}
            />
            {discovery.error ? (
              <Alert
                type="warning"
                showIcon
                css={{ marginTop: 8 }}
                data-testid="model-discovery-error"
                title="Could not list models from this source"
                description="You can still type a model id above."
                action={
                  <Button
                    size="small"
                    onClick={() => discovery.refresh().catch(() => {})}
                  >
                    Try again
                  </Button>
                }
              />
            ) : null}
          </FormField>
        ) : null}

        {isOllama ? (
          <FormField
            label="Ollama tag"
            required={false}
            help={`Which version of the model to pull. Defaults to “${OLLAMA_DEFAULT_TAG}”.`}
          >
            <Input
              data-testid="model-ollama-tag"
              placeholder={OLLAMA_DEFAULT_TAG}
              value={draft.modelTag}
              onChange={(event) => set("modelTag", event.target.value)}
            />
          </FormField>
        ) : null}

        <FieldRow>
          <FormField
            label="Display name"
            required={false}
            {...fieldFor("name")}
            help={identityLocked ? "You can't change the name." : "Leave empty to use the model's name."}
          >
            <NameInput
              dots={false}
              data-testid="model-name"
              placeholder={modelName || "gpt-4-1"}
              value={draft.name}
              disabled={identityLocked}
              onChange={(value) => set("name", value)}
              css={{ fontFamily: theme.font.mono }}
            />
          </FormField>

          <FormField
            label="Namespace"
            required
            {...fieldFor("namespace")}
            help={identityLocked ? "Fixed once the model exists." : "Pick the namespace to create the model in."}
          >
            <NamespaceSelect
              data-testid="model-namespace"
              value={draft.namespace}
              disabled={identityLocked || namespaceLocked}
              onChange={(namespace) => set("namespace", namespace)}
            />
          </FormField>
        </FieldRow>

        {/* Ollama needs no key for a local model, but an Ollama Cloud model authenticates
            with a key, hence the Secret option. Other providers pick a mode: a key typed
            here, an existing Secret, the caller's own credential, or none. */}
        {isOllama ? (
          <>
            <FormField
              label="Authentication"
              required
              help="A local Ollama model needs no API key. To run a cloud model against api.ollama.com, name a Secret holding OLLAMA_API_KEY — an explicit host is used instead when one is set."
            >
              <Radio.Group
                data-testid="model-auth-type"
                value={draft.authType}
                onChange={(event) => set("authType", event.target.value as ModelAuthType)}
                options={authOptions}
                optionType="button"
              />
            </FormField>
            {draft.authType === "secret" ? secretFields : null}
          </>
        ) : (
          <>
            <FormField label="Authentication" required {...fieldFor("authType")}>
              <Radio.Group
                data-testid="model-auth-type"
                value={draft.authType}
                onChange={(event) => set("authType", event.target.value as ModelAuthType)}
                options={authOptions}
                optionType="button"
              />
            </FormField>

            {draft.authType === "apiKey" ? (
              <OptionPanel label={settingsLabel} data-testid="model-auth-panel">
                <FormField
                  css={{ gridColumn: "1 / -1" }}
                  label={
                    <Space size={6}>
                      {isEdit ? "API key (leave blank to keep existing)" : "API key"}
                      <DocsLink
                        href={info?.apiKeyLink ?? undefined}
                        title={`Get your ${providerDisplayName(draft.provider ?? "")} API key`}
                      />
                    </Space>
                  }
                  // Required to create and not to edit: a blank edit keeps the stored key.
                  required={!isEdit}
                  {...fieldFor("apiKey")}
                  help="Typed once and stored in a Kubernetes Secret the controller creates and owns."
                >
                  <Input.Password
                    data-testid="model-api-key"
                    placeholder={isEdit ? "Enter a new key to replace it" : "Enter API key…"}
                    value={draft.apiKey}
                    autoComplete="new-password"
                    onChange={(event) => set("apiKey", event.target.value)}
                  />
                </FormField>
              </OptionPanel>
            ) : null}

            {draft.authType === "secret" ? secretFields : null}

            {draft.authType === "passthrough" ? (
              <Alert
                type="info"
                showIcon
                data-testid="model-passthrough-note"
                css={{ marginBottom: theme.space(5) }}
                title="The credential on each incoming request is forwarded to the provider; nothing is stored in the cluster."
              />
            ) : null}
          </>
        )}

        {draft.authType === "tokenExchange" && draft.tokenExchange ? (
          <Alert
            type="info"
            showIcon
            data-testid="model-token-exchange-note"
            css={{ marginBottom: theme.space(5) }}
            title={`The gateway exchanges the Actor's JWT at ${draft.tokenExchange.tokenUrl}. Saving keeps this exchange; edit it in the resource YAML.`}
          />
        ) : null}

        {draft.authType === "actorJwt" ? (
          <OptionPanel label={settingsLabel} data-testid="model-auth-panel">
            <FormField
              css={{ gridColumn: "1 / -1" }}
              label="Audiences"
              required
              {...fieldFor("actorAudiences")}
              help="Services that accept this Actor token. Commas or spaces split them."
              htmlFor="model-actor-audiences"
            >
              <ListInput
                id="model-actor-audiences"
                data-testid="model-actor-audiences"
                split="commasAndSpaces"
                unique
                value={draft.actorAudiences}
                onChange={(value) => set("actorAudiences", value)}
              />
            </FormField>
            <FormField
              label="Token lifetime"
              required
              help="5 to 60 minutes."
              {...fieldFor("actorExpirationSeconds")}
            >
              <DurationInput
                value={draft.actorExpirationSeconds}
                onChange={(value) => set("actorExpirationSeconds", value === null ? 900 : Math.round(value))}
              />
            </FormField>
          </OptionPanel>
        ) : null}

        {/* Required provider parameters (an Azure endpoint, a Bedrock region) gate
            submission; the optional ones stay collapsed so the common case is short. */}
        {draft.provider && requiredKeys.length > 0 ? (
          <div data-testid="model-required-params">
            <Text css={{ fontSize: 13, fontWeight: 500 }}>Required parameters</Text>
            <div css={{ marginTop: theme.space(2) }}>
              {requiredKeys.map((key) => paramField(key, true))}
            </div>
          </div>
        ) : null}

        {draft.provider && optionalKeys.length > 0 ? (
          <Collapse
            ghost
            data-testid="model-optional-params"
            // Stays open while a parameter inside shows an error, so the error stays in sight.
            activeKey={optionalOpen || optionalError ? ["optional"] : []}
            onChange={(keys) => setOptionalOpen(keys.length > 0 || optionalError)}
            items={[
              {
                key: "optional",
                label: `Optional parameters (${optionalKeys.length})`,
                children: optionalKeys.map((key) => paramField(key, false)),
              },
            ]}
          />
        ) : null}

        {/* Headers and TLS apply to any provider, so they sit apart from the
            provider-specific parameters and stay collapsed until wanted. */}
        {draft.provider ? (
          <Collapse
            ghost
            data-testid="model-advanced"
            items={[
              {
                key: "advanced",
                label: "Advanced (headers, TLS)",
                children: (
                  <>
                    <FormField
                      label="Default headers"
                      required={false}
                      help="Sent on every request to the provider — for API versioning, tracing, or provider-specific needs."
                    >
                      <KeyValueList
                        data-testid="model-headers"
                        rows={draft.defaultHeaders}
                        rowKey={(index) => draft.defaultHeaders[index].id}
                        keyTitle="Header name"
                        valueTitle="Value"
                        keyPlaceholder="Header name"
                        valuePlaceholder="Value"
                        addLabel="Add header"
                        onAdd={addHeader}
                        onChange={(index, patch) => {
                          const id = draft.defaultHeaders[index].id;
                          if (patch.key !== undefined) setHeader(id, "key", patch.key);
                          if (patch.value !== undefined) setHeader(id, "value", patch.value);
                        }}
                        onRemove={(index) => removeHeader(draft.defaultHeaders[index].id)}
                        removeLabel={(index) => `Remove header ${draft.defaultHeaders[index].key.trim() || index + 1}`}
                      />
                    </FormField>

                    <Form.Item>
                      <Checkbox
                        data-testid="model-tls-disable-verify"
                        checked={draft.tls.disableVerify}
                        onChange={(event) => setTls("disableVerify", event.target.checked)}
                      >
                        Skip TLS verification
                      </Checkbox>
                    </Form.Item>
                    {draft.tls.disableVerify ? (
                      <Alert
                        type="warning"
                        showIcon
                        data-testid="model-tls-insecure-warning"
                        title="TLS verification is disabled — use only in non-production environments."
                      />
                    ) : null}
                  </>
                ),
              },
            ]}
          />
        ) : null}
      </Form>

      <FormActions
        submitLabel={submitLabel}
        onSubmit={() => void submit()}
        submitting={saving}
        cancel={onCancel ? { onClick: onCancel } : { to: paths.models }}
        testIdPrefix="model"
        validation={validation}
        error={
          failure !== undefined ? (
            <SubmitError
              error={failure}
              what="model configuration"
              outcome={outcome}
              onRetry={() => void submit()}
              data-testid="model-submit-error"
            />
          ) : null
        }
      />

      <UnsavedChangesModal blocker={blocker} testIdPrefix="model" />
    </FormColumn>
  );
}
