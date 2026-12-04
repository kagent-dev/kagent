import {
  apiClient,
  parseRef,
  templateRefName,
  toRef,
  useAgentsAcrossNamespaces,
  useAgentTemplates,
  useHarnesses,
  useInvalidateAgents,
  useInvalidateAgentTemplates,
  useInvalidateHarnesses,
  useInvalidateModels,
  useModels,
  type Agent,
  type CreateModelConfigRequest,
} from "@/api";
import { isPermissionDenied } from "@/api/ApiError";
import { runtimeConfig } from "@/api/runtimeConfig";
import { draftFromSpec, draftFromTemplate, emptyDraft } from "@/components/agent-template-form/agentTemplateDraft";
import { preferredHarness } from "@/components/harness-form/harnessChoice";
import { CodeBlock } from "@/components/conversation/CodeBlock";
import { inlineLink } from "@/components/common/linkStyles";
import { ReadError } from "@/components/common/ReadError";
import { ModelForm } from "@/components/model-form/ModelForm";
import { DOCS_URL } from "@/components/Structure/navItems";
import { PageFrame } from "@/components/Structure/PageFrame";
import { paths } from "@/router/routes";
import { useTheme, type Theme } from "@emotion/react";
import { Alert, Button, Form, Select, Skeleton, Space, Steps, Tooltip, Typography } from "antd";
import {
  ArrowLeft,
  ArrowRight,
  BookOpen,
  Bot,
  CircleCheck,
  Container,
  Cpu,
  ExternalLink,
  LayoutTemplate,
  List,
  MessageSquareText,
  Plus,
  Wrench,
  X,
  type LucideIcon,
} from "lucide-react";
import { useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import toast from "react-hot-toast";
import { Link, useLocation, useNavigate, useSearchParams } from "react-router-dom";
import { useBackLink } from "@/router/backLink";
import { AgentTemplateCreateForm } from "../AgentTemplateNewPage";
import { AgentForm } from "./AgentFormPage";
import { InstantButtons } from "./QuickstartEmptyState";
import { DetailsModal } from "./quickstart/DetailsModal";
import { DoneList } from "./quickstart/DoneList";
import { HarnessPicker, type HarnessMode } from "./quickstart/HarnessPicker";
import {
  CreateIcon,
  ItemList,
  Results,
  SelectionBar,
  type Item,
  type StepKey,
} from "./quickstart/QuickstartItems";
import { Panel, StepPanel } from "./quickstart/StepPanel";
import {
  agentName,
  createEach,
  DEFAULT_MODEL_CONFIG,
  isPending,
  isPresent,
  itemStatus,
  PLATFORM_AGENT,
  platformTemplate,
  QUICKSTART_HARNESS,
  QUICKSTART_NAMESPACE,
  quickstartAgent,
  quickstartHarness,
  SPECIALISTS,
  specialistTemplate,
  specialistUnavailable,
  templateName,
  TOOL_SERVER,
  type CreateOutcome,
} from "./quickstartExamples";

const { Text, Title } = Typography;
const NS = QUICKSTART_NAMESPACE;

/** A plain line per built-in skill. A skill missing here shows the catalog's own text. */
const SKILL_SUMMARIES: Record<string, string> = {
  "k8s-troubleshooting": "Finds why pods, deployments or services are unhealthy.",
  "helm-release-management": "Lists, upgrades and uninstalls Helm releases.",
  "istio-traffic-debugging": "Debugs mesh traffic: 503s, mTLS and routing.",
  "argo-rollouts-progressive-delivery": "Checks, promotes and pauses canary and blue-green rollouts.",
  "kubescape-security-posture": "Reviews Kubescape scans and image vulnerabilities.",
  "prometheus-observability": "Writes and runs PromQL queries about metrics.",
};

/** The model dropdown's last option, which opens the create form. */
const NEW_MODEL = "\u0000new-model";

/** The example harness, templates and agents, created step by step. */
export function QuickstartPage() {
  const theme = useTheme();
  const navigate = useNavigate();
  const catalog = useMemo(() => runtimeConfig().builtinSkills, []);

  const harnesses = useHarnesses(NS);
  const templates = useAgentTemplates(NS);
  const agents = useAgentsAcrossNamespaces([NS]);
  const models = useModels();
  const invalidateHarnesses = useInvalidateHarnesses();
  const invalidateTemplates = useInvalidateAgentTemplates();
  const invalidateAgents = useInvalidateAgents();
  const invalidateModels = useInvalidateModels();

  // What exists decides each step, so the steps wait for a fresh read rather than trust the cache.
  const [refreshed, setRefreshed] = useState(false);
  useEffect(() => {
    void Promise.all([invalidateHarnesses(), invalidateTemplates(), invalidateAgents(), invalidateModels()])
      .catch(() => {})
      .finally(() => setRefreshed(true));
  }, [invalidateHarnesses, invalidateTemplates, invalidateAgents, invalidateModels]);

  // The step, picked model and harness, and the finished list live in the URL, so reload keeps them
  // and browser Back steps back. Router state is carried along so the way back still leads to the opener.
  const location = useLocation();
  const [params, setParams] = useSearchParams();
  const step = Math.max(0, STEP_KEYS.indexOf(params.get("step") as StepKey));
  const updateParams = (key: string, value: string | undefined, replace: boolean) =>
    setParams((previous) => {
      const next = new URLSearchParams(previous);
      if (value === undefined) next.delete(key);
      else next.set(key, value);
      return next;
    }, { replace, state: location.state });
  const setStep = (next: number) => updateParams("step", next === 0 ? undefined : STEP_KEYS[next], false);
  const setPickedModel = (name: string) => updateParams("model", name, true);
  const back = useBackLink({ to: paths.agents, label: "Agents" });

  const headingRef = useRef<HTMLElement>(null);
  const shownStep = useRef(step);
  // An inline create form replaces a step's list; it is local, so a step change closes it.
  const [subView, setSubView] = useState<"newTemplate" | "newAgent">();
  useEffect(() => {
    if (shownStep.current === step) return;
    shownStep.current = step;
    setSubView(undefined);
    headingRef.current?.focus();
  }, [step]);

  const [modelFormOpen, setModelFormOpen] = useState(false);
  // Banners the user closed on the Templates step; they come back on reload.
  const [dismissed, setDismissed] = useState<Record<string, boolean>>({});
  const dismiss = (key: string) => setDismissed((prev) => ({ ...prev, [key]: true }));
  const [chosen, setChosen] = useState<Record<string, boolean>>({});
  const [outcomes, setOutcomes] = useState<Record<string, CreateOutcome>>({});
  const [busy, setBusy] = useState<string[]>([]);
  const [harnessUseExisting, setHarnessUseExisting] = useState<boolean>();
  // Templates and agents made with the inline forms this visit, listed beside the examples.
  const [customTemplates, setCustomTemplates] = useState<string[]>([]);
  const [customAgents, setCustomAgents] = useState<{ name: string; template: string }[]>([]);
  const [detailsId, setDetailsId] = useState<string>();

  const reads = [harnesses, templates, agents];
  // A failed refresh keeps the last list, so only a read with nothing to show replaces the step.
  const failed = reads.find((read) => read.error && read.data === undefined)?.error;
  const loaded = refreshed && reads.every((read) => read.data !== undefined) && (models.data !== undefined || models.error !== undefined);

  const harnessListed = Boolean(harnesses.data?.some((row) => row.name === QUICKSTART_HARNESS));
  const templateRow = (name: string) => templates.data?.find((row) => row.name === name);
  const templateListed = (name: string) => Boolean(templateRow(name));
  const agentRow = (name: string) => agents.data?.find((row) => row.namespace === NS && row.name === name);
  const agentListed = (name: string) => Boolean(agentRow(name));

  // A list the caller may not read falls back to the chart's model and leaves the check to the controller.
  const modelsDenied = isPermissionDenied(models.error);
  const modelsFailed = models.error && !modelsDenied ? models.error : undefined;
  const modelNames = (models.data ?? []).map((row) => parseRef(row.ref)).filter((ref) => ref.namespace === NS).map((ref) => ref.name);
  // A model named in the URL counts only once the list confirms it, unless the list can't be read.
  const urlModel = params.get("model") ?? undefined;
  const pickedModel = urlModel && (modelsDenied || modelNames.includes(urlModel)) ? urlModel : undefined;
  const showModelForm = modelFormOpen || (models.data !== undefined && modelNames.length === 0 && !pickedModel);
  const model = pickedModel
    ?? (modelsDenied || modelNames.includes(DEFAULT_MODEL_CONFIG) ? DEFAULT_MODEL_CONFIG : modelNames[0]);
  const modelChosen = model !== undefined && !showModelForm && !modelsFailed;
  // Templates the wizard would make that are already there on another model; it does not edit them.
  const otherModelTemplates = (templates.data ?? []).filter(
    (row) =>
      (row.name === PLATFORM_AGENT || SPECIALISTS.some((entry) => templateName(entry) === row.name))
      && row.modelConfigRef !== toRef(NS, model ?? ""),
  );

  async function createModel(payload: CreateModelConfigRequest) {
    await apiClient.models.create(payload);
    // Guarded, not load-bearing: the selection below does not wait on the list.
    await invalidateModels().catch(() => {});
    setPickedModel(parseRef(payload.ref).name);
  }

  const harnessItem: Item = {
    id: `harness:${QUICKSTART_HARNESS}`,
    step: "harness",
    title: QUICKSTART_HARNESS,
    description: "Runs agents with kagent's own runtime on the kagent-default worker pool.",
    status: itemStatus(outcomes[`harness:${QUICKSTART_HARNESS}`], harnessListed),
    preselected: true,
    create: () => apiClient.agentBuildingBlocks.createHarness({ namespace: NS, name: QUICKSTART_HARNESS, resource: quickstartHarness() }),
  };

  // Other harnesses offer a choice; with none, the step creates kagent-default as it always has.
  // A harness named in the URL counts only once the list confirms it.
  const harnessRows = harnesses.data ?? [];
  const otherHarnesses = harnessRows.filter((row) => row.name !== QUICKSTART_HARNESS);
  const showHarnessPicker = otherHarnesses.length > 0;
  const urlHarness = params.get("harness") ?? undefined;
  const listedHarness = urlHarness && harnessRows.some((row) => row.name === urlHarness) ? urlHarness : undefined;
  const harnessMode: HarnessMode = !showHarnessPicker
    ? "new"
    : harnessItem.status.kind === "exists"
      ? "existing"
      : (harnessUseExisting ?? (listedHarness !== undefined && listedHarness !== QUICKSTART_HARNESS)) ? "existing" : "new";
  const harness = harnessMode === "new"
    ? QUICKSTART_HARNESS
    : listedHarness ?? (harnessListed ? QUICKSTART_HARNESS : otherHarnesses[0]?.name ?? QUICKSTART_HARNESS);
  const chooseHarnessMode = (mode: HarnessMode) => {
    setHarnessUseExisting(mode === "existing");
    const others = otherHarnesses.map((row) => row.name);
    updateParams("harness", mode === "new" ? undefined : listedHarness ?? preferredHarness(others) ?? others[0], true);
  };

  const specialistItems: Item[] = SPECIALISTS.map((specialist) => {
    const name = templateName(specialist);
    const id = `template:${name}`;
    const unavailable = specialistUnavailable(specialist, catalog);
    const skill = catalog?.skills.find((entry) => entry.name === specialist.skill);
    const row = templateRow(name);
    const preview = model ? specialistTemplate(specialist, catalog, model) : undefined;
    return {
      id,
      step: "templates" as const,
      title: name,
      description: specialist.description,
      status: itemStatus(outcomes[id], Boolean(row), unavailable),
      preselected: specialist.preselected,
      skill: skill ? { name: skill.name, summary: SKILL_SUMMARIES[skill.name] ?? skill.description } : undefined,
      details: row
        ? () => ({ kind: "template", name, spec: row.resource.spec, draft: draftFromTemplate(row), exists: true })
        : preview
          ? () => ({ kind: "template", name, spec: preview.spec, draft: { ...draftFromSpec(preview.spec, NS), name }, exists: false })
          : undefined,
      create: () => {
        if (!model) throw new Error("Pick a model first.");
        const resource = specialistTemplate(specialist, catalog, model);
        if (!resource) throw new Error(`This install has no ${specialist.skill} skill.`);
        return apiClient.agentBuildingBlocks.createAgentTemplate({ namespace: NS, name, resource });
      },
    };
  });
  const customTemplateItems: Item[] = customTemplates.map((name) => {
    const id = `template:${name}`;
    const row = templateRow(name);
    return {
      id,
      step: "templates",
      title: name,
      description: row?.description || "Made with the form in this step.",
      status: itemStatus(outcomes[id], Boolean(row)),
      preselected: false,
      details: row ? () => ({ kind: "template", name, spec: row.resource.spec, draft: draftFromTemplate(row), exists: true }) : undefined,
      create: async () => {},
    };
  });
  const templateItems = [...specialistItems, ...customTemplateItems];

  const harnessPresent = harness === QUICKSTART_HARNESS ? isPresent(harnessItem.status) : true;
  const presentSpecialists = SPECIALISTS.filter((_, index) => isPresent(specialistItems[index].status));
  const agentBlock = harnessPresent ? undefined : "Agents need the kagent-default harness. Create it in the Harness step.";

  /** An agent's details: the one that exists, or the one Create would make. */
  const agentDetails = (name: string, template: string) => () => {
    const row = agentRow(name);
    const agent: Agent = row ?? { ref: `${NS}/${name}`, namespace: NS, name, resource: quickstartAgent(name, template, harness) };
    return { kind: "agent" as const, agent, exists: Boolean(row) };
  };

  const agentItems: Item[] = [];
  if (presentSpecialists.length > 0) {
    const id = `agent:${PLATFORM_AGENT}`;
    agentItems.push({
      id,
      step: "agents",
      title: PLATFORM_AGENT,
      description: "The main agent. It passes each question to the specialist that knows the area.",
      status: itemStatus(outcomes[id], agentListed(PLATFORM_AGENT), agentBlock),
      preselected: true,
      details: agentDetails(PLATFORM_AGENT, PLATFORM_AGENT),
      create: async () => {
        // Its own template first, as the chart ships it; one already there is used as is.
        if (!templateListed(PLATFORM_AGENT)) {
          if (!model) throw new Error("Pick a model first.");
          try {
            await apiClient.agentBuildingBlocks.createAgentTemplate({
              namespace: NS,
              name: PLATFORM_AGENT,
              resource: platformTemplate(presentSpecialists, model),
            });
          } catch (error) {
            if ((error as { code?: string }).code !== "AlreadyExists") throw error;
          }
        }
        return apiClient.agentBuildingBlocks.createAgent({
          namespace: NS,
          name: PLATFORM_AGENT,
          resource: quickstartAgent(PLATFORM_AGENT, PLATFORM_AGENT, harness),
        });
      },
    });
  }
  for (const specialist of presentSpecialists) {
    const name = agentName(specialist);
    const id = `agent:${name}`;
    agentItems.push({
      id,
      step: "agents",
      title: name,
      description: `Uses ${templateName(specialist)} on the ${harness} harness.`,
      status: itemStatus(outcomes[id], agentListed(name), agentBlock),
      preselected: false,
      details: agentDetails(name, templateName(specialist)),
      create: () =>
        apiClient.agentBuildingBlocks.createAgent({
          namespace: NS,
          name,
          resource: quickstartAgent(name, templateName(specialist), harness),
        }),
    });
  }
  for (const { name, template } of customAgents) {
    if (agentItems.some((entry) => entry.title === name)) continue;
    const id = `agent:${name}`;
    agentItems.push({
      id,
      step: "agents",
      title: name,
      description: `Uses ${template} on the ${agentRow(name)?.resource.spec.harnessRef.name ?? harness} harness.`,
      status: itemStatus(outcomes[id], agentListed(name)),
      preselected: false,
      details: agentDetails(name, template),
      create: async () => {},
    });
  }

  const steps: { key: StepKey; items: Item[] }[] = [
    { key: "harness", items: harnessMode === "new" ? [harnessItem] : [] },
    // The Model step creates through its own form, so it has nothing for the Create button.
    { key: "model", items: [] },
    { key: "templates", items: templateItems },
    { key: "agents", items: agentItems },
  ];
  const isChosen = (item: Item) => chosen[item.id] ?? item.preselected;
  const current = steps[step] as (typeof steps)[number] | undefined;
  const modelBlocksNext = current?.key === "model" && !modelChosen;
  // Without a catalog nothing can be created, so only templates that already exist are listed.
  const shownTemplateItems = (catalog ? templateItems : templateItems.filter((item) => isPresent(item.status)))
    .slice()
    .sort((a, b) => a.title.localeCompare(b.title));
  // Nothing to create, and nothing made here: "exists" is the list's word, "done" is this wizard's.
  const hideCreate =
    (current?.key === "harness" && harnessItem.status.kind === "exists") ||
    (current?.key === "templates" &&
      (!catalog || specialistItems.every((item) => item.status.kind === "exists" || item.status.kind === "unavailable")));
  const skillsBlock = current?.key === "templates" && !catalog && !templateItems.some((item) => isPresent(item.status));
  const toCreate = current?.items.filter((item) => isChosen(item) && isPending(item.status)) ?? [];
  const working = busy.length > 0;
  const toggle = (id: string, value: boolean) => setChosen((prev) => ({ ...prev, [id]: value }));
  const selectAll = (items: Item[], value: boolean) =>
    setChosen((prev) => ({ ...prev, ...Object.fromEntries(items.map((item) => [item.id, value])) }));

  // The finished view lists the agents by name, so a reload still shows each one's readiness.
  const doneNames = current?.key === "agents" ? (params.get("done") ?? "").split(",").filter(Boolean) : [];
  const showDone = doneNames.length > 0;
  const allItems = [...templateItems, ...agentItems];
  const details = allItems.find((item) => item.id === detailsId)?.details?.();

  // The new-agent form starts on a template that is there and on the harness from the Harness step.
  const startTemplate = templateListed(PLATFORM_AGENT)
    ? PLATFORM_AGENT
    : [...presentSpecialists.map(templateName), ...customTemplates.filter(templateListed)][0];

  async function create(items: Item[]): Promise<boolean> {
    setBusy(items.map((item) => item.id));
    const running = createEach(items, (item) => item.create(), (id, outcome) => {
      setOutcomes((previous) => ({ ...previous, [id]: outcome }));
      setBusy((previous) => previous.filter((entry) => entry !== id));
    });
    const what = createdWhat(items);
    // One toast per click; each row still shows its own outcome. Top centre, so it never covers Next.
    void toast.promise(
      running.then((outcomes) => {
        const failed = Object.values(outcomes).filter((outcome) => outcome.state === "failed").length;
        if (failed > 0) throw new Error(items.length === 1 ? `Could not create ${what}` : `Could not create ${failed} of ${what}`);
      }),
      { loading: `Creating ${what}…`, success: `Created ${what}`, error: (error: Error) => error.message },
      { position: "top-center" },
    ).catch(() => {});
    const results = await running;
    setBusy([]);
    // Refreshes these lists and any others on screen. Guarded, not load-bearing.
    await Promise.all([invalidateHarnesses(), invalidateTemplates(), invalidateAgents()]).catch(() => {});
    return Object.values(results).every((outcome) => outcome.state !== "failed");
  }

  async function createAndFinish() {
    const batch = toCreate;
    if (batch.length > 0 && !(await create(batch))) return;
    // A failure keeps the reader here to see it; a clean run shows every agent and its readiness.
    const finished = agentItems.filter((item) => batch.includes(item) || isPresent(item.status)).map((item) => item.title);
    updateParams("done", finished.join(","), false);
  }

  const stepOutcomes = (key: StepKey) =>
    steps.find((entry) => entry.key === key)!.items.flatMap((item) => (outcomes[item.id] ? [outcomes[item.id]] : []));

  const position = `Step ${step + 1} of ${steps.length}`;
  const harnessCreate = (
    <ItemList
      items={[harnessItem]}
      isChosen={isChosen}
      busy={busy}
      disabled={working}
      onToggle={toggle}
      action={hideCreate ? undefined : (
        <Button
          type="primary"
          icon={<CreateIcon items={toCreate} />}
          data-testid="quickstart-create"
          loading={working}
          disabled={toCreate.length === 0}
          onClick={() => void create(toCreate)}
        >
          {createLabel("harness", toCreate)}
        </Button>
      )}
    />
  );

  return (
    <PageFrame
      title="Quickstart"
      description="Four steps to a working agent. Pick what you want and kagent creates it."
      actions={
        <InstantButtons>
          <Button icon={<ArrowLeft size={14} aria-hidden />} data-testid="quickstart-back" onClick={() => void navigate(back.to)}>
            Back to {back.label.toLowerCase()}
          </Button>
        </InstantButtons>
      }
    >
      <InstantButtons>
        <div data-testid="quickstart" css={{ display: "grid", gridTemplateColumns: "minmax(0, 1fr)", gap: theme.space(5), minWidth: 0 }}>
          <Steps
            data-testid="quickstart-steps"
            current={step}
            status={showDone ? "finish" : undefined}
            size="small"
            responsive={false}
            css={{ ".ant-steps-item-title": { whiteSpace: "nowrap" }, "& *": { transition: "none !important" } }}
            items={[
              { title: "Harness" },
              { title: "Model" },
              { title: "Templates" },
              { title: "Agents" },
            ]}
          />

          {failed ? (
            <ReadError
              resource="what already exists in the kagent namespace"
              error={failed}
              testId="quickstart-error"
              onRetry={async () => {
                await Promise.all(reads.map((read) => read.refresh()));
              }}
            />
          ) : !loaded ? (
            <Panel testId="quickstart-loading">
              <Skeleton active paragraph={{ rows: 5 }} />
            </Panel>
          ) : current?.key === "harness" ? (
            <StepPanel
              headingRef={headingRef}
              position={position}
              testId="quickstart-step-harness"
              icon={Container}
              title={!showHarnessPicker
                ? "Create example kagent Harness"
                : harnessItem.status.kind === "exists" ? "Choose a harness" : "Choose or create a harness"}
              help="A harness decides how and where an agent runs."
            >
              {showHarnessPicker ? (
                <HarnessPicker
                  harnesses={harnessRows}
                  mode={harnessMode}
                  canCreate={harnessItem.status.kind !== "exists"}
                  value={harness}
                  disabled={working}
                  onMode={chooseHarnessMode}
                  onPick={(name) => updateParams("harness", name, true)}
                >
                  {harnessCreate}
                </HarnessPicker>
              ) : (
                harnessCreate
              )}
              {working ? null : <Results outcomes={stepOutcomes("harness")} />}
            </StepPanel>
          ) : current?.key === "model" ? (
            <StepPanel
              headingRef={headingRef}
              position={position}
              testId="quickstart-step-model"
              icon={Cpu}
              title="Choose a model"
              help="The templates in the next step use this model."
            >
              {modelsFailed ? (
                <ReadError resource="the models in the kagent namespace" error={modelsFailed} testId="quickstart-model-error" onRetry={models.refresh} />
              ) : modelsDenied ? (
                <Alert
                  type="info"
                  showIcon
                  data-testid="quickstart-model-denied"
                  title={<>You can't list models, so templates use <code>{DEFAULT_MODEL_CONFIG}</code>.</>}
                />
              ) : (
                <>
                  {modelNames.length > 0 ? (
                    <Form layout="vertical" css={{ maxWidth: 480, ".ant-form-item": { marginBottom: 0 } }}>
                      <Form.Item label="Use model" htmlFor="quickstart-model-select">
                        <Select
                          id="quickstart-model-select"
                          data-testid="quickstart-model-select"
                          placeholder="Select a model"
                          value={modelFormOpen ? NEW_MODEL : model}
                          transitionName=""
                          options={[
                            ...modelNames.map((name) => ({ value: name, label: name })),
                            { value: NEW_MODEL, label: "+ New model" },
                          ]}
                          onChange={(next: string) => {
                            if (next === NEW_MODEL) {
                              setModelFormOpen(true);
                              return;
                            }
                            setPickedModel(next);
                            setModelFormOpen(false);
                          }}
                          css={{ fontFamily: theme.font.mono }}
                        />
                      </Form.Item>
                    </Form>
                  ) : null}
                  {showModelForm ? (
                    <div data-testid="quickstart-model-form" css={{ minWidth: 0 }}>
                      <ModelForm
                        onSubmit={createModel}
                        onSaved={() => setModelFormOpen(false)}
                        submitLabel="Create model"
                        namespaceLocked
                        onCancel={modelNames.length > 0 ? () => setModelFormOpen(false) : () => setStep(0)}
                      />
                    </div>
                  ) : null}
                </>
              )}
            </StepPanel>
          ) : current?.key === "templates" ? (
            <StepPanel
              headingRef={headingRef}
              position={position}
              testId="quickstart-step-templates"
              icon={LayoutTemplate}
              title="Create example Agent Templates"
              help="A template sets what an agent can do: its model, prompt, tools and skills."
            >
              {subView === "newTemplate" ? (
                <InlineForm
                  testId="quickstart-new-template"
                  title="New agent template"
                  help={<>It starts on <code>{model ?? DEFAULT_MODEL_CONFIG}</code>, the model from the Model step.</>}
                >
                  <AgentTemplateCreateForm
                    initial={{ ...emptyDraft(NS), modelConfig: model ? { name: model } : undefined }}
                    namespaceLocked
                    onCreated={({ name }) => {
                      setCustomTemplates((previous) => (previous.includes(name) ? previous : [...previous, name]));
                      setOutcomes((previous) => ({ ...previous, [`template:${name}`]: { state: "created" } }));
                      setSubView(undefined);
                    }}
                    cancel={{ onClick: () => setSubView(undefined) }}
                  />
                </InlineForm>
              ) : (
                <>
                  {dismissed.info ? null : <TemplateInfo theme={theme} model={model ?? DEFAULT_MODEL_CONFIG} onClose={() => dismiss("info")} />}
                  {otherModelTemplates.length > 0 ? (
                    <Alert
                      type="info"
                      showIcon
                      data-testid="quickstart-model-mismatch"
                      title="Existing templates keep their model. Quickstart won't edit them."
                    />
                  ) : null}
                  {catalog ? null : (
                    <Alert
                      type="warning"
                      showIcon
                      data-testid="quickstart-no-skills"
                      title="Built-in skills are disabled"
                      description={
                        <>
                          The example templates need the built-in skills to proceed with the Quickstart wizard. To enable
                          them, set <code>examples.enabled</code> with this command, then reload. See the{" "}
                          <a href={DOCS_URL} target="_blank" rel="noreferrer" css={inlineLink(theme)}>
                            docs
                            <ExternalLink size={12} aria-hidden css={{ marginLeft: 3, verticalAlign: "-1px" }} />
                          </a>
                          .
                          <div css={{ marginTop: theme.space(2), minWidth: 0 }}>
                            <CodeBlock code={ENABLE_EXAMPLES_COMMAND} fence="bash" copyable testId="quickstart-enable-command" />
                          </div>
                        </>
                      }
                    />
                  )}
                  <SelectionBar
                    items={shownTemplateItems}
                    isChosen={isChosen}
                    disabled={working}
                    onSelect={selectAll}
                    extra={
                      <Button
                        size="small"
                        icon={<Plus size={14} aria-hidden />}
                        data-testid="quickstart-new-template-open"
                        disabled={working}
                        onClick={() => setSubView("newTemplate")}
                      >
                        New agent template
                      </Button>
                    }
                  />
                  {shownTemplateItems.length > 0 ? (
                    <ItemList items={shownTemplateItems} isChosen={isChosen} busy={busy} disabled={working} onToggle={toggle} onDetails={(item) => setDetailsId(item.id)} />
                  ) : null}
                  {working ? null : <Results outcomes={stepOutcomes("templates")} />}
                </>
              )}
            </StepPanel>
          ) : showDone ? (
            <StepPanel
              headingRef={headingRef}
              position={position}
              testId="quickstart-step-done"
              icon={CircleCheck}
              title="Your agents"
              help="Each agent takes a moment to start. You can chat once it's ready."
            >
              <DoneList namespace={NS} names={doneNames} />
            </StepPanel>
          ) : (
            <StepPanel
              headingRef={headingRef}
              position={position}
              testId="quickstart-step-agents"
              icon={Bot}
              title="Create example Agents"
              help="Create just the platform agent. It hands questions to the specialist templates as tools."
            >
              {subView === "newAgent" ? (
                <InlineForm
                  testId="quickstart-new-agent"
                  title="New agent"
                  help={<>It starts on the <code>{harness}</code> harness from the Harness step.</>}
                >
                  <AgentForm
                    start={{
                      namespace: NS,
                      spec: { template: { ref: { name: startTemplate ?? "" } }, harnessRef: { name: harness } },
                    }}
                    inPlace={{
                      onSaved: (saved) => {
                        setCustomAgents((previous) => [...previous, { name: saved.name, template: templateRefName(saved) ?? "an inline template" }]);
                        setOutcomes((previous) => ({ ...previous, [`agent:${saved.name}`]: { state: "created" } }));
                        setSubView(undefined);
                      },
                      onCancel: () => setSubView(undefined),
                    }}
                  />
                </InlineForm>
              ) : (
                <>
                  {agentItems.length === 0 ? (
                    <Alert type="info" showIcon data-testid="quickstart-no-templates" title="Each agent needs a template. Create one in the Templates step." />
                  ) : !harnessPresent ? (
                    <Alert type="warning" showIcon data-testid="quickstart-no-harness" title={agentBlock} />
                  ) : null}
                  <SelectionBar
                    items={agentItems}
                    isChosen={isChosen}
                    disabled={working}
                    onSelect={selectAll}
                    extra={
                      <Button
                        size="small"
                        icon={<Plus size={14} aria-hidden />}
                        data-testid="quickstart-new-agent-open"
                        disabled={working}
                        onClick={() => setSubView("newAgent")}
                      >
                        New agent
                      </Button>
                    }
                  />
                  <ItemList items={agentItems} isChosen={isChosen} busy={busy} disabled={working} onToggle={toggle} onDetails={(item) => setDetailsId(item.id)} />
                  {working ? null : <Results outcomes={stepOutcomes("agents")} />}
                </>
              )}
            </StepPanel>
          )}

          {loaded && !failed && !subView ? (
            <div css={{ display: "flex", flexWrap: "wrap", gap: theme.space(2), justifyContent: "space-between" }}>
              <Button
                icon={<ArrowLeft size={14} aria-hidden />}
                data-testid="quickstart-previous"
                disabled={step === 0 || working}
                onClick={() => (showDone ? updateParams("done", undefined, false) : setStep(step - 1))}
              >
                Back
              </Button>
              <Space size={8} wrap>
                {showDone ? (
                  <Button
                    type="primary"
                    icon={<List size={14} aria-hidden />}
                    data-testid="quickstart-view-agents"
                    onClick={() => void navigate(`${paths.agents}?tab=agents`)}
                  >
                    View agents
                  </Button>
                ) : current?.key === "agents" ? (
                  <Button
                    type="primary"
                    icon={toCreate.length > 0 ? <Plus size={14} aria-hidden /> : <ArrowRight size={14} aria-hidden />}
                    iconPlacement={toCreate.length > 0 ? "start" : "end"}
                    data-testid="quickstart-create"
                    loading={working}
                    disabled={toCreate.length === 0 && !agentItems.some((item) => isPresent(item.status))}
                    onClick={() => void createAndFinish()}
                  >
                    {toCreate.length > 1 ? `Create ${toCreate.length} agents` : toCreate.length > 0 ? "Create agent" : "Finish"}
                  </Button>
                ) : current?.key === "templates" && !hideCreate ? (
                  <Button
                    type="primary"
                    icon={<CreateIcon items={toCreate} />}
                    data-testid="quickstart-create"
                    loading={working}
                    disabled={toCreate.length === 0}
                    onClick={() => void create(toCreate)}
                  >
                    {createLabel(current.key, toCreate)}
                  </Button>
                ) : null}
                {current && step < steps.length - 1 ? (
                  <Tooltip
                    title={skillsBlock
                      ? "Needs built-in skills. Set examples.enabled in the Helm chart."
                      : modelBlocksNext
                        ? "Pick or create a model first."
                        : (working || toCreate.length > 0) ? `Create ${current.key} to proceed` : null}
                  >
                    <Button
                      icon={<ArrowRight size={14} aria-hidden />}
                      iconPlacement="end"
                      data-testid="quickstart-next"
                      disabled={working || toCreate.length > 0 || modelBlocksNext || skillsBlock}
                      onClick={() => setStep(step + 1)}
                    >
                      Next
                    </Button>
                  </Tooltip>
                ) : null}
              </Space>
            </div>
          ) : null}
        </div>
        <DetailsModal details={details} onClose={() => setDetailsId(undefined)} />
      </InstantButtons>
    </PageFrame>
  );
}

// The chart's example agent needs harnesses, which are off by default, so the command turns it off.
const ENABLE_EXAMPLES_COMMAND =
  "helm upgrade kagent oci://ghcr.io/kagent-dev/kagent/helm/kagent -n kagent --reuse-values --set examples.enabled=true --set examples.platformAgent.enabled=false";

const STEP_KEYS: StepKey[] = ["harness", "model", "templates", "agents"];

/** "harness kagent-default", "4 templates": what one Create click makes. */
function createdWhat(items: Item[]): string {
  const noun = { harness: "harness", model: "model", templates: "template", agents: "agent" }[items[0]?.step ?? "templates"];
  return items.length === 1 ? `${noun} ${items[0].title}` : `${items.length} ${noun}s`;
}

function createLabel(step: StepKey, items: Item[]): string {
  if (items.length > 0 && items.every((item) => item.status.kind === "done")) return "Retry failed";
  if (step === "harness") return "Create harness";
  if (items.length === 0) return "Create templates";
  return items.length === 1 ? "Create 1 template" : `Create ${items.length} templates`;
}

/** A create form shown in place of a step's list, under its own heading. */
function InlineForm({ testId, title, help, children }: { testId: string; title: string; help: ReactNode; children: ReactNode }) {
  const theme = useTheme();
  return (
    <div data-testid={testId} css={{ display: "grid", gap: theme.space(3), minWidth: 0 }}>
      <div>
        <Title level={5} css={{ margin: 0 }}>{title}</Title>
        <Text css={{ color: theme.color.textMuted }}>{help}</Text>
      </div>
      {children}
    </div>
  );
}

/** Where skills and tools come from, in two lines and two links. */
function TemplateInfo({ theme, model, onClose }: { theme: Theme; model: string; onClose: () => void }) {
  const row = (Icon: LucideIcon, label: string, body: ReactNode) => (
    <div css={{ display: "grid", gridTemplateColumns: "20px minmax(0, 1fr)", gap: theme.space(2), alignItems: "start" }}>
      <Icon size={16} aria-hidden css={{ marginTop: 3, color: theme.color.accentText }} />
      <Text>
        <Text strong>{label}</Text> {body}
      </Text>
    </div>
  );
  return (
    <div
      data-testid="quickstart-template-info"
      css={{
        position: "relative",
        display: "grid",
        gap: theme.space(2),
        padding: theme.space(3),
        paddingRight: theme.space(10),
        borderRadius: theme.radius.sm,
        border: `1px solid ${theme.color.border}`,
        background: theme.color.bg,
      }}
    >
      <Button
        type="text"
        size="small"
        aria-label="Dismiss"
        data-testid="quickstart-info-dismiss"
        icon={<X size={14} aria-hidden />}
        onClick={onClose}
        css={{ position: "absolute", top: theme.space(2), right: theme.space(2) }}
      />
      {row(Cpu, "Model.", <>Each new template uses <code data-testid="quickstart-template-model">{model}</code>, from the Model step.</>)}
      {row(MessageSquareText, "Prompt.", "The system prompt tells the agent its role and how to work.")}
      {row(
        Wrench,
        "Tools.",
        <>
          Tools come from the kagent tool server (<code>{TOOL_SERVER}</code>), an MCP server installed with
          kagent-tools. Tools that change the cluster ask you first. See{" "}
          <Link to={paths.mcpServers} css={inlineLink(theme)} data-testid="quickstart-mcp-link">MCP Servers</Link> or the{" "}
          <a href={DOCS_URL} target="_blank" rel="noreferrer" css={inlineLink(theme)} data-testid="quickstart-docs">
            docs
            <ExternalLink size={12} aria-hidden css={{ marginLeft: 3, verticalAlign: "-1px" }} />
          </a>
          .
        </>,
      )}
      {row(BookOpen, "Skills.", "Skills are instructions an agent loads when a task matches. kagent ships these in the kagent-tools image.")}
    </div>
  );
}
