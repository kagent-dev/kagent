import {
  apiClient,
  isEgressPolicyRef,
  useAgent,
  useAgentTemplates,
  useHarnesses,
  useInvalidateAgents,
  useModel,
  useNamespaceEgressPolicies,
  useNamespaces,
  type Agent,
  type AgentSpec,
} from "@/api";
import { PageFrame } from "@/components/Structure/PageFrame";
import { resourceIcons } from "@/components/common/resourceIcons";
import { AgentTemplateForm } from "@/components/agent-template-form/AgentTemplateForm";
import {
  draftFromSpec,
  emptyDraft,
  specFromDraft,
  templateDraftIssues,
  type TemplateField,
} from "@/components/agent-template-form/agentTemplateDraft";
import { hasUnshownSpecFields } from "@/components/agent-template-form/unshownFields";
import { ReadError } from "@/components/common/ReadError";
import { SubmitError } from "@/components/common/SubmitError";
import { isValidNamespace, isValidObjectName, OBJECT_NAME_HINT } from "@/components/common/resourceName";
import { egressCopy } from "@/components/egress-policy-form/egressPolicyCopy";
import { BackLink } from "@/components/form/BackLink";
import { FormActions } from "@/components/form/FormActions";
import { FormColumn } from "@/components/form/FormColumn";
import { FormField } from "@/components/form/FormField";
import { NameInput } from "@/components/form/NameInput";
import { NamespaceSelect } from "@/components/form/NamespaceSelect";
import { ResourceSelect } from "@/components/form/ResourceSelect";
import { SectionHeader } from "@/components/form/SectionHeader";
import { UnsavedChangesModal } from "@/components/form/UnsavedChangesModal";
import { toastSaved } from "@/components/form/saveToast";
import { useSubmitValidation, type FieldIssue, type FieldValidation } from "@/components/form/useSubmitValidation";
import { useUnsavedChangesGuard } from "@/components/form/useUnsavedChangesGuard";
import { HarnessIntro } from "@/components/harness-form/HarnessFields";
import { HarnessForm } from "@/components/harness-form/HarnessForm";
import { harnessModelConflict, preferredHarness } from "@/components/harness-form/harnessChoice";
import { CopyNotice } from "@/components/table/CopyNotice";
import { copyName, copySource, useMountedBlank } from "@/components/table/copyFrom";
import { paths } from "@/router/routes";
import { useTheme } from "@emotion/react";
import { Alert, Button, Form, Modal, Radio, Select, Skeleton } from "antd";
import { Plus } from "lucide-react";
import { useEffect, useMemo, useState, type ReactNode } from "react";
import { useNavigate, useParams, useSearchParams } from "react-router-dom";

type Source = "reference" | "inline";

const agentsTab = `${paths.agents}?tab=agents`;

/** Create or edit an Agent. Edit is the `agentEdit` route, whose name and namespace are fixed. */
export function AgentFormPage() {
  const { namespace, name } = useParams<{ namespace: string; name: string }>();
  const editing = Boolean(namespace && name);
  const existing = useAgent(namespace, name);
  // `?from=namespace/name` opens a create prefilled as a copy of that agent.
  const from = copySource(useSearchParams()[0]);
  const copying = !editing && Boolean(from);
  const source = useAgent(copying ? from?.namespace : undefined, copying ? from?.name : undefined);
  const namespaces = useNamespaces();
  // The form mounts once namespaces arrive and, for a copy, once its source has answered.
  const formReady = !editing && Boolean(namespaces.data) && (!copying || Boolean(source.data || source.error));
  const mountedBlank = useMountedBlank(from && `${from.namespace}/${from.name}`, formReady, Boolean(source.data));

  return (
    <>
      <BackLink to={agentsTab} resource="Agents" />
      <PageFrame
        title={editing ? `Edit agent ${name}` : "New agent"}
        icon={resourceIcons.agent}
        description="An agent pairs inline or shared behavior with a platform-managed harness."
      >
        {!editing && namespaces.error ? (
          <ReadError
            resource="namespaces"
            error={namespaces.error}
            testId="agent-form-load-error"
            onRetry={namespaces.refresh}
          />
        ) : formReady ? (
          // Mounted once namespaces arrive, so the ref lists never read an empty namespace.
          // A copy source that could not be had leaves a blank form, with the reason above it.
          <>
            {copying ? (
              <div css={(theme) => ({ maxWidth: theme.layout.formWidth })}>
                <CopyNotice kind="agent" from={from} error={source.error?.message} loaded={Boolean(source.data)} mountedBlank={mountedBlank} testId="agent-copy-error" />
              </div>
            ) : null}
            <AgentForm
              // Keyed on the requested source, so a late-arriving one never remounts an edited form.
              key={from ? `${from.namespace}/${from.name}` : "new"}
              copyOf={source.data}
            />
          </>
        ) : editing && existing.error ? (
          <ReadError
            resource="this agent"
            error={existing.error}
            testId="agent-form-load-error"
            onRetry={existing.refresh}
          />
        ) : editing && existing.data ? (
          <AgentForm agent={existing.data} />
        ) : (
          <div css={(theme) => ({ maxWidth: theme.layout.formWidth })}>
            <Skeleton active paragraph={{ rows: 8 }} />
          </div>
        )}
      </PageFrame>
    </>
  );
}

type AgentField = "name" | "namespace" | "harness" | "template" | `inline:${TemplateField}`;

/** The agent form, on its own page or in place, such as in the Quickstart. */
export function AgentForm({
  agent,
  copyOf,
  start,
  readOnly = false,
  inPlace,
}: {
  agent?: Agent;
  copyOf?: Agent;
  /** Prefills a new agent in a fixed namespace. */
  start?: { namespace: string; spec: AgentSpec };
  /** Shows `agent` with every control disabled and no actions. */
  readOnly?: boolean;
  /** Calls back after save or Cancel instead of going to the agents list, and on each change of dirtiness. */
  inPlace?: { onSaved: (saved: Agent) => void; onCancel: () => void; onDirtyChange?: (dirty: boolean) => void };
}) {
  const theme = useTheme();
  const navigate = useNavigate();
  const namespaces = useNamespaces();
  const invalidateAgents = useInvalidateAgents();
  const base = agent ?? copyOf;
  const spec = base?.resource.spec ?? start?.spec;

  const fallbackNamespace = useMemo(() => {
    const names = (namespaces.data ?? []).map((entry) => entry.name);
    return names.includes("kagent") ? "kagent" : (names[0] ?? "");
  }, [namespaces.data]);

  const [chosenNamespace, setNamespace] = useState(base?.namespace ?? start?.namespace);
  const namespace = chosenNamespace ?? fallbackNamespace;
  const [name, setName] = useState(agent?.name ?? (copyOf ? copyName(copyOf.name) : ""));

  const [templateSource, setTemplateSource] = useState<Source>(spec?.template.inline ? "inline" : "reference");
  const [templateRef, setTemplateRef] = useState(spec?.template.ref?.name);
  const [templateDraft, setTemplateDraft] = useState(() =>
    base && spec?.template.inline ? draftFromSpec(spec.template.inline, base.namespace) : emptyDraft(namespace),
  );

  const [chosenHarness, setHarnessRef] = useState(spec?.harnessRef.name);
  const [creatingHarness, setCreatingHarness] = useState(false);
  // The picker manages EgressPolicy refs only; refs to other kinds are saved unchanged.
  const [egressRefs, setEgressRefs] = useState<string[]>(
    () => (spec?.egressPolicyRefs ?? []).filter(isEgressPolicyRef).map((ref) => ref.name),
  );
  const [otherEgressRefs, setOtherEgressRefs] = useState(
    () => (spec?.egressPolicyRefs ?? []).filter((ref) => !isEgressPolicyRef(ref)),
  );

  const templates = useAgentTemplates(namespace || undefined);
  const harnesses = useHarnesses(namespace || undefined);
  const egressPolicies = useNamespaceEgressPolicies(namespace || undefined);
  const [saving, setSaving] = useState(false);
  const [failure, setFailure] = useState<unknown>();

  const inlineTemplate = { ...templateDraft, namespace };
  const harnessNames = (harnesses.data ?? []).map((row) => row.name);
  // A new agent starts on the obvious harness until one is chosen; an edit keeps its own.
  const harnessRef = chosenHarness ?? (agent ? undefined : preferredHarness(harnessNames));
  const adapter = harnesses.data?.find((row) => row.name === harnessRef)?.runtime;
  const referencedTemplate = templates.data?.find((row) => row.name === templateRef);
  const modelRef = templateSource === "reference"
    ? splitRef(referencedTemplate?.modelConfigRef)
    : inlineTemplate.modelConfig?.name.trim()
      ? { namespace: inlineTemplate.modelConfig.namespace || namespace, name: inlineTemplate.modelConfig.name.trim() }
      : undefined;
  const model = useModel(modelRef?.namespace, modelRef?.name);
  const conflict = harnessModelConflict(adapter, model.data?.spec);

  const issues: FieldIssue<AgentField>[] = [
    ...(!namespace
      ? [{ field: "namespace" as const, message: "A namespace is required." }]
      : !isValidNamespace(namespace)
        ? [{ field: "namespace" as const, message: "The namespace must be a valid Kubernetes name." }]
        : []),
    ...(!name.trim()
      ? [{ field: "name" as const, message: "A name is required." }]
      : !agent && !isValidObjectName(name)
        ? [{ field: "name" as const, message: OBJECT_NAME_HINT }]
        : []),
    ...(!harnessRef ? [{ field: "harness" as const, message: "Choose a harness." }] : []),
    // The compiler's rule, not the CRD's: only a bring-your-own harness runs without a model.
    ...(templateSource === "reference" && !templateRef
      ? [{ field: "template" as const, message: "Choose an agent template." }]
      : templateSource === "reference" && adapter && adapter !== "byo" && referencedTemplate && !referencedTemplate.modelConfigRef
        ? [{ field: "template" as const, message: "This template has no model. Built-in harnesses need one." }]
        : []),
    // The inline template's namespace is the agent's, so its namespace issue is the agent's own.
    ...(templateSource === "inline"
      ? templateDraftIssues(inlineTemplate, { isCreate: false, modelRequired: adapter !== "byo" })
          .filter((issue) => issue.field !== "namespace")
          .map((issue) => ({ field: `inline:${issue.field}` as const, message: issue.message }))
      : []),
  ];
  const validation = useSubmitValidation(issues);

  // Compared by value, so defaults filled in after mount and typed-then-deleted text are not edits.
  const contents = () =>
    JSON.stringify([chosenNamespace, name, templateSource, templateRef, { ...templateDraft, namespace: "" }, chosenHarness, egressRefs]);
  const [baseline] = useState(contents);
  const dirty = contents() !== baseline;
  const { blocker, release } = useUnsavedChangesGuard(dirty);
  const onDirtyChange = inPlace?.onDirtyChange;
  useEffect(() => onDirtyChange?.(dirty), [dirty, onDirtyChange]);

  async function save() {
    setFailure(undefined);
    if (!validation.attempt()) return;
    setSaving(true);
    const agentSpec = {
      ...(egressRefs.length + otherEgressRefs.length > 0
        ? {
            egressPolicyRefs: [
              // Keep an existing ref as written, so explicit group and kind survive the save.
              ...egressRefs.map((name) => spec?.egressPolicyRefs?.find((ref) => ref.name === name) ?? { name }),
              ...otherEgressRefs,
            ],
          }
        : {}),
      template: templateSource === "reference"
        ? { ref: { name: templateRef! } }
        : { inline: specFromDraft(inlineTemplate, spec?.template.inline) },
      harnessRef: { name: harnessRef! },
    } as AgentSpec;
    const input = {
      namespace,
      name: name.trim(),
      resource: {
        metadata: { ...agent?.resource.metadata, namespace, name: name.trim() },
        spec: agentSpec,
      },
    };
    try {
      const result = agent
        ? await apiClient.agentBuildingBlocks.updateAgent(input)
        : await apiClient.agentBuildingBlocks.createAgent(input);
      await invalidateAgents().catch(() => {});
      toastSaved(agent ? "saved" : "created", "agent", result.name);
      release();
      if (inPlace) inPlace.onSaved(result);
      else void navigate(agentsTab);
    } catch (cause: unknown) {
      setFailure(cause);
    } finally {
      setSaving(false);
    }
  }

  // Each section is a card, so the harness, template and egress groups read as separate parts.
  const island = {
    padding: theme.space(5),
    border: `1px solid ${theme.color.border}`,
    borderRadius: theme.radius.lg,
    background: theme.color.bgElevated,
  };

  return (
    <FormColumn
      css={{
        // A section's last field drops antd's item margin, so the card's padding alone frames it.
        "& > section .ant-form:last-child > .ant-form-item:last-child": { marginBottom: 0 },
      }}
    >
      <section data-testid="agent-form-identity">
        <Form
          layout="vertical"
          component="div"
          css={{
            display: "grid",
            gridTemplateColumns: "repeat(auto-fit, minmax(240px, 1fr))",
            gap: `${theme.space(6)} ${theme.space(4)}`,
            "& > .ant-form-item": { marginBottom: 0 },
          }}
        >
          <FormField
            label="Name"
            required
            htmlFor="agent-form-name"
            {...validation.field("name")}
            help={readOnly ? undefined : agent ? "You can't change the name." : "Pick a name to refer to this agent."}
          >
            <NameInput
              dots
              id="agent-form-name"
              data-testid="agent-form-name"
              value={name}
              disabled={Boolean(agent)}
              onChange={setName}
              placeholder="my-agent"
            />
          </FormField>
          <FormField
            label="Namespace"
            required
            htmlFor="agent-form-namespace"
            {...validation.field("namespace")}
            // Name always has a help line outside read-only, so Namespace keeps one too and the fields line up.
            help={readOnly ? undefined : start ? "You can't change it here." : agent ? "Fixed once the agent exists." : "Pick the namespace to create the agent in."}
          >
            <NamespaceSelect
              id="agent-form-namespace"
              data-testid="agent-form-namespace"
              value={namespace}
              disabled={Boolean(agent) || Boolean(start)}
              onChange={(value) => {
                // Refs resolve in the agent's namespace, so a new one clears them, MCP servers and sub-agents included.
                setNamespace(value);
                setTemplateRef(undefined);
                setHarnessRef(undefined);
                setEgressRefs([]);
                setOtherEgressRefs([]);
                setTemplateDraft({ ...templateDraft, modelConfig: undefined, mcpTools: [], subAgentTools: [] });
              }}
            />
          </FormField>
        </Form>
      </section>

      <section data-testid="agent-form-harness" aria-labelledby="agent-form-harness-title" css={island}>
        <SectionHeader
          id="agent-form-harness-title"
          title="Harness"
          hint="Where the agent runs: the runtime adapter, its image, and the Substrate worker pool."
          actions={
            // An agent can only reference a harness, so creating one is a side action rather than a source toggle.
            readOnly ? undefined : <Button
              data-testid="agent-form-harness-create"
              icon={<Plus size={14} aria-hidden />}
              disabled={!namespace}
              onClick={() => setCreatingHarness(true)}
            >
              New harness
            </Button>
          }
        />
        <RefSelect
          kind="harness"
          label="Existing harness"
          value={harnessRef}
          onChange={setHarnessRef}
          disabled={readOnly}
          loading={harnesses.isLoading}
          loadError={harnesses.error?.message}
          {...validation.field("harness")}
          names={harnessNames}
          empty={
            <span>
              No harnesses in this namespace.{" "}
              <Button
                type="link"
                size="small"
                css={{ padding: 0 }}
                data-testid="agent-form-harness-empty-create"
                onClick={() => setCreatingHarness(true)}
              >
                New harness
              </Button>
            </span>
          }
        />
        {conflict ? (
          <Alert
            type="warning"
            showIcon
            data-testid="agent-form-harness-conflict"
            title="This harness may not run the template's model"
            description={conflict}
          />
        ) : null}
      </section>

      {/*
        A controlled modal rather than `Modal.confirm`: antd 6's static methods cannot
        read context, and the warning they log is a failure in the browser suite.
      */}
      <Modal
        open={creatingHarness}
        title="New harness"
        footer={null}
        width={640}
        destroyOnHidden
        onCancel={() => setCreatingHarness(false)}
        data-testid="agent-form-harness-modal"
      >
        <HarnessIntro />
        <HarnessForm
          namespace={namespace}
          inDialog
          onSaved={(created) => {
            setHarnessRef(created.name);
            setCreatingHarness(false);
          }}
          cancel={{ onClick: () => setCreatingHarness(false) }}
        />
      </Modal>

      <section data-testid="agent-form-template" aria-labelledby="agent-form-template-title" css={island}>
        <SectionHeader
          id="agent-form-template-title"
          title="Agent template"
          hint="What the agent does: its model, prompt and tools. Pick a shared one or define it here."
          actions={
            <Radio.Group
              optionType="button"
              aria-label="Agent template source"
              data-testid="agent-form-template-source"
              disabled={readOnly}
              value={templateSource}
              onChange={(event) => setTemplateSource(event.target.value)}
              options={[
                { value: "reference", label: "Use existing" },
                { value: "inline", label: "Define here" },
              ]}
            />
          }
        />
        {templateSource === "reference" ? (
          <RefSelect
            kind="template"
            label="Existing template"
            value={templateRef}
            onChange={setTemplateRef}
            disabled={readOnly}
            loading={templates.isLoading}
            loadError={templates.error?.message}
            {...validation.field("template")}
            names={(templates.data ?? []).map((row) => row.name)}
          />
        ) : (
          <AgentTemplateForm
            embedded
            readOnly={readOnly}
            draft={inlineTemplate}
            onChange={setTemplateDraft}
            isCreate={false}
            namespace={namespace}
            hasUnshownFields={spec?.template.inline ? hasUnshownSpecFields(spec.template.inline) : false}
            modelRequired={adapter !== "byo"}
            fieldFor={(field) => validation.field(`inline:${field}`)}
          />
        )}
      </section>

      <section data-testid="agent-form-egress" aria-labelledby="agent-form-egress-title" css={island}>
        <SectionHeader id="agent-form-egress-title" title={egressCopy.agent.field} hint={egressCopy.agent.help} />
        <Form layout="vertical" component="div">
          <FormField
            label={egressCopy.agent.field}
            required={false}
            htmlFor="agent-form-egress-refs"
            error={egressPolicies.error?.message}
          >
            <Select
              id="agent-form-egress-refs"
              autoComplete="off"
              mode="multiple"
              allowClear
              disabled={readOnly}
              data-testid="agent-form-egress-refs"
              placeholder={egressCopy.agent.placeholder}
              value={egressRefs}
              onChange={setEgressRefs}
              loading={egressPolicies.isLoading}
              maxCount={16}
              // Names are unique across kinds, so a name held by another kind cannot be picked.
              options={(egressPolicies.data ?? []).map((policy) => ({
                value: policy.name,
                label: policy.name,
                disabled: otherEgressRefs.some((ref) => ref.name === policy.name),
              }))}
              notFoundContent={egressPolicies.isLoading ? undefined : egressCopy.agent.empty}
            />
          </FormField>
        </Form>
      </section>

      {readOnly ? null : <FormActions
        submitLabel={agent ? "Save" : "Create"}
        onSubmit={() => void save()}
        submitting={saving}
        cancel={inPlace ? { onClick: inPlace.onCancel } : { to: agentsTab }}
        testIdPrefix="agent-form"
        validation={validation}
        error={
          failure !== undefined ? (
            <SubmitError
              error={failure}
              what="agent"
              outcome={agent ? "saved" : "created"}
              onRetry={() => void save()}
              data-testid="agent-form-error"
            />
          ) : null
        }
      />}

      <UnsavedChangesModal blocker={blocker} testIdPrefix="agent-form" />
    </FormColumn>
  );
}

/** `namespace/name` as its parts; undefined for an empty ref. */
function splitRef(ref: string | undefined): { namespace: string; name: string } | undefined {
  const [namespace, name] = ref?.split("/") ?? [];
  return namespace && name ? { namespace, name } : undefined;
}

function RefSelect({
  kind,
  label,
  value,
  onChange,
  loading,
  loadError,
  error,
  onTouch,
  names,
  empty,
  disabled,
}: {
  kind: string;
  label: string;
  value?: string;
  onChange: (next: string) => void;
  disabled?: boolean;
  loading: boolean;
  /** A failed read of the list. */
  loadError?: string;
  /** A problem with the choice, from `validation.field`. */
  error?: string;
  onTouch?: FieldValidation["onTouch"];
  names: string[];
  empty?: ReactNode;
}) {
  return (
    <Form layout="vertical" component="div">
      <FormField
        label={label}
        required
        htmlFor={`agent-form-${kind}-ref`}
        error={error ?? loadError}
        onTouch={onTouch}
      >
        <ResourceSelect
          kind={kind}
          id={`agent-form-${kind}-ref`}
          data-testid={`agent-form-${kind}-ref`}
          value={value}
          onChange={onChange}
          disabled={disabled}
          loading={loading}
          error={loadError}
          names={names}
          empty={empty ?? `No ${kind}s in this namespace`}
        />
      </FormField>
    </Form>
  );
}
