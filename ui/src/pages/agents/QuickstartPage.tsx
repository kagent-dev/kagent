import {
  apiClient,
  parseRef,
  toRef,
  useAgentsAcrossNamespaces,
  useAgentTemplates,
  useHarnesses,
  useInvalidateAgents,
  useInvalidateAgentTemplates,
  useInvalidateHarnesses,
  useInvalidateModels,
  useModels,
  type CreateModelConfigRequest,
} from "@/api";
import { isPermissionDenied } from "@/api/ApiError";
import { runtimeConfig } from "@/api/runtimeConfig";
import { CodeBlock } from "@/components/conversation/CodeBlock";
import { inlineLink } from "@/components/common/linkStyles";
import { ReadError } from "@/components/common/ReadError";
import { ModelForm } from "@/components/model-form/ModelForm";
import { DOCS_URL } from "@/components/Structure/navItems";
import { PageFrame } from "@/components/Structure/PageFrame";
import { buildPath, paths } from "@/router/routes";
import { halfway } from "@/theme/theme";
import { useTheme, type Theme } from "@emotion/react";
import { Alert, Button, Checkbox, Form, Select, Skeleton, Space, Steps, Tag, Tooltip, Typography } from "antd";
import {
  ArrowLeft,
  ArrowRight,
  Ban,
  BookOpen,
  Bot,
  CircleCheck,
  CircleX,
  Container,
  Cpu,
  ExternalLink,
  LayoutTemplate,
  LoaderCircle,
  MessageSquareText,
  Plus,
  RotateCw,
  Wrench,
  X,
  type LucideIcon,
} from "lucide-react";
import { useEffect, useId, useMemo, useRef, useState, type ReactNode, type RefObject } from "react";
import toast from "react-hot-toast";
import { Link, useLocation, useNavigate, useSearchParams } from "react-router-dom";
import { useBackLink } from "@/router/backLink";
import { InstantButtons } from "./QuickstartEmptyState";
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
  type ItemStatus,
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

type StepKey = "harness" | "model" | "templates" | "agents";

/** The model dropdown's last option, which opens the create form. */
const NEW_MODEL = "\u0000new-model";

interface Item {
  id: string;
  step: StepKey;
  title: string;
  description: string;
  status: ItemStatus;
  preselected: boolean;
  /** The built-in skill a template brings. */
  skill?: { name: string; summary: string };
  create: () => Promise<unknown>;
}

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

  // The step and picked model live in the URL, so reload keeps them and browser Back steps back.
  // Router state is carried along so the way back still leads to the page that opened the wizard.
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
  useEffect(() => {
    if (shownStep.current === step) return;
    shownStep.current = step;
    headingRef.current?.focus();
  }, [step]);

  const [modelFormOpen, setModelFormOpen] = useState(false);
  // Banners the user closed on the Templates step; they come back on reload.
  const [dismissed, setDismissed] = useState<Record<string, boolean>>({});
  const dismiss = (key: string) => setDismissed((prev) => ({ ...prev, [key]: true }));
  const [chosen, setChosen] = useState<Record<string, boolean>>({});
  const [outcomes, setOutcomes] = useState<Record<string, CreateOutcome>>({});
  const [busy, setBusy] = useState<string[]>([]);

  const reads = [harnesses, templates, agents];
  // A failed refresh keeps the last list, so only a read with nothing to show replaces the step.
  const failed = reads.find((read) => read.error && read.data === undefined)?.error;
  const loaded = refreshed && reads.every((read) => read.data !== undefined) && (models.data !== undefined || models.error !== undefined);

  const harnessListed = Boolean(harnesses.data?.some((row) => row.name === QUICKSTART_HARNESS));
  const templateListed = (name: string) => Boolean(templates.data?.some((row) => row.name === name));
  const agentListed = (name: string) => Boolean(agents.data?.some((row) => row.namespace === NS && row.name === name));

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

  const templateItems: Item[] = SPECIALISTS.map((specialist) => {
    const name = templateName(specialist);
    const id = `template:${name}`;
    const unavailable = specialistUnavailable(specialist, catalog);
    const skill = catalog?.skills.find((entry) => entry.name === specialist.skill);
    return {
      id,
      step: "templates" as const,
      title: name,
      description: specialist.description,
      status: itemStatus(outcomes[id], templateListed(name), unavailable),
      preselected: specialist.preselected,
      skill: skill ? { name: skill.name, summary: SKILL_SUMMARIES[skill.name] ?? skill.description } : undefined,
      create: () => {
        if (!model) throw new Error("Pick a model first.");
        const resource = specialistTemplate(specialist, catalog, model);
        if (!resource) throw new Error(`This install has no ${specialist.skill} skill.`);
        return apiClient.agentBuildingBlocks.createAgentTemplate({ namespace: NS, name, resource });
      },
    };
  });

  const harnessPresent = isPresent(harnessItem.status);
  const presentSpecialists = SPECIALISTS.filter((_, index) => isPresent(templateItems[index].status));
  const agentBlock = harnessPresent ? undefined : "Agents need the kagent-default harness. Create it in the Harness step.";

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
          resource: quickstartAgent(PLATFORM_AGENT, PLATFORM_AGENT),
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
      description: `Uses ${templateName(specialist)} on the kagent-default harness.`,
      status: itemStatus(outcomes[id], agentListed(name), agentBlock),
      preselected: false,
      create: () =>
        apiClient.agentBuildingBlocks.createAgent({
          namespace: NS,
          name,
          resource: quickstartAgent(name, templateName(specialist)),
        }),
    });
  }

  const steps: { key: StepKey; items: Item[] }[] = [
    { key: "harness", items: [harnessItem] },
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
      (!catalog || templateItems.every((item) => item.status.kind === "exists" || item.status.kind === "unavailable")));
  const skillsBlock = current?.key === "templates" && !catalog && !templateItems.some((item) => isPresent(item.status));
  const toCreate = current?.items.filter((item) => isChosen(item) && isPending(item.status)) ?? [];
  const working = busy.length > 0;
  const toggle = (id: string, value: boolean) => setChosen((prev) => ({ ...prev, [id]: value }));
  const selectAll = (items: Item[], value: boolean) =>
    setChosen((prev) => ({ ...prev, ...Object.fromEntries(items.map((item) => [item.id, value])) }));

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

  async function createAndOpen() {
    const ok = await create(toCreate);
    // A failure keeps the reader here to see it; only a clean run moves on.
    if (!ok) return;
    const target = toCreate.find((item) => item.step === "agents") ?? agentItems.find((item) => isPresent(item.status));
    if (target) void navigate(buildPath(paths.agent, { namespace: NS, name: target.title }));
  }

  const stepOutcomes = (key: StepKey) =>
    steps.find((entry) => entry.key === key)!.items.flatMap((item) => (outcomes[item.id] ? [outcomes[item.id]] : []));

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
            <Panel theme={theme} testId="quickstart-loading">
              <Skeleton active paragraph={{ rows: 5 }} />
            </Panel>
          ) : current?.key === "harness" ? (
            <StepPanel
              theme={theme}
              headingRef={headingRef}
              position={`Step ${step + 1} of ${steps.length}`}
              testId="quickstart-step-harness"
              icon={Container}
              title="Create example kagent Harness"
              help="A harness decides how and where an agent runs."
            >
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
              {working ? null : <Results outcomes={stepOutcomes("harness")} />}
            </StepPanel>
          ) : current?.key === "model" ? (
            <StepPanel
              theme={theme}
              headingRef={headingRef}
              position={`Step ${step + 1} of ${steps.length}`}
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
              theme={theme}
              headingRef={headingRef}
              position={`Step ${step + 1} of ${steps.length}`}
              testId="quickstart-step-templates"
              icon={LayoutTemplate}
              title="Create example Agent Templates"
              help="A template sets what an agent can do: its model, prompt, tools and skills."
            >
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
              {shownTemplateItems.length > 0 ? (
                <>
                  <SelectionBar items={shownTemplateItems} isChosen={isChosen} disabled={working} onSelect={selectAll} />
                  <ItemList items={shownTemplateItems} isChosen={isChosen} busy={busy} disabled={working} onToggle={toggle} />
                </>
              ) : null}
              {working ? null : <Results outcomes={stepOutcomes("templates")} />}
            </StepPanel>
          ) : (
            <StepPanel
              theme={theme}
              headingRef={headingRef}
              position={`Step ${step + 1} of ${steps.length}`}
              testId="quickstart-step-agents"
              icon={Bot}
              title="Create example Agents"
              help="Create just the platform agent. It hands questions to the specialist templates as tools."
            >
              {agentItems.length === 0 ? (
                <Alert type="info" showIcon data-testid="quickstart-no-templates" title="Each agent needs a template. Create one in the Templates step." />
              ) : !harnessPresent ? (
                <Alert type="warning" showIcon data-testid="quickstart-no-harness" title={agentBlock} />
              ) : null}
              <SelectionBar items={agentItems} isChosen={isChosen} disabled={working} onSelect={selectAll} />
              <ItemList items={agentItems} isChosen={isChosen} busy={busy} disabled={working} onToggle={toggle} />
              {working ? null : <Results outcomes={stepOutcomes("agents")} />}
            </StepPanel>
          )}

          {loaded && !failed ? (
            <div css={{ display: "flex", flexWrap: "wrap", gap: theme.space(2), justifyContent: "space-between" }}>
              <Button
                icon={<ArrowLeft size={14} aria-hidden />}
                data-testid="quickstart-previous"
                disabled={step === 0 || working}
                onClick={() => setStep(step - 1)}
              >
                Back
              </Button>
              <Space size={8} wrap>
                {current?.key === "agents" ? (
                  <Button
                    type="primary"
                    icon={toCreate.length > 0 ? <Plus size={14} aria-hidden /> : <ArrowRight size={14} aria-hidden />}
                    iconPlacement={toCreate.length > 0 ? "start" : "end"}
                    data-testid="quickstart-create"
                    loading={working}
                    disabled={toCreate.length === 0 && !agentItems.some((item) => isPresent(item.status))}
                    onClick={() => void createAndOpen()}
                  >
                    {toCreate.length > 1 ? `Create ${toCreate.length} agents` : toCreate.length > 0 ? "Create agent" : "Go to agent"}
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
      </InstantButtons>
    </PageFrame>
  );
}

// The chart's example agent needs harnesses, which are off by default, so the command turns it off.
const ENABLE_EXAMPLES_COMMAND =
  "helm upgrade kagent oci://ghcr.io/kagent-dev/kagent/helm/kagent -n kagent --reuse-values --set examples.enabled=true --set examples.platformAgent.enabled=false";

const STEP_KEYS: StepKey[] = ["harness", "model", "templates", "agents"];

const visuallyHidden = {
  position: "absolute",
  width: 1,
  height: 1,
  overflow: "hidden",
  clip: "rect(0 0 0 0)",
  whiteSpace: "nowrap",
} as const;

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

/** Matches `createLabel`: a retry icon when every item has already been tried. */
function CreateIcon({ items }: { items: Item[] }) {
  const retry = items.length > 0 && items.every((item) => item.status.kind === "done");
  return retry ? <RotateCw size={14} aria-hidden /> : <Plus size={14} aria-hidden />;
}

/** How many of the items still to create are picked, with Select all and Select none. */
function SelectionBar({
  items,
  isChosen,
  disabled,
  onSelect,
}: {
  items: Item[];
  isChosen: (item: Item) => boolean;
  disabled: boolean;
  onSelect: (items: Item[], value: boolean) => void;
}) {
  const theme = useTheme();
  const pending = items.filter((item) => isPending(item.status));
  if (pending.length === 0) return null;
  const selected = pending.filter(isChosen).length;
  return (
    <div css={{ display: "flex", flexWrap: "wrap", alignItems: "center", gap: theme.space(2) }}>
      <Text data-testid="quickstart-selected-count" css={{ color: theme.color.textMuted, marginRight: "auto" }}>
        {selected} of {pending.length} selected
      </Text>
      <Button size="small" data-testid="quickstart-select-all" disabled={disabled || selected === pending.length} onClick={() => onSelect(pending, true)}>
        Select all
      </Button>
      <Button size="small" data-testid="quickstart-select-none" disabled={disabled || selected === 0} onClick={() => onSelect(pending, false)}>
        Select none
      </Button>
    </div>
  );
}

function Panel({ theme, testId, children }: { theme: Theme; testId: string; children: ReactNode }) {
  return (
    <section
      data-testid={testId}
      css={{
        display: "grid",
        // A fixed-width child (the code block's editor) must not widen the column.
        gridTemplateColumns: "minmax(0, 1fr)",
        gap: theme.space(4),
        padding: theme.space(5),
        borderRadius: theme.radius.md,
        border: `1px solid ${theme.color.border}`,
        background: theme.color.bgElevated,
        minWidth: 0,
      }}
    >
      {children}
    </section>
  );
}

function StepPanel({
  theme,
  headingRef,
  position,
  testId,
  icon: Icon,
  title,
  help,
  children,
}: {
  theme: Theme;
  /** Focused on each step change, so keyboard focus never drops to the page. */
  headingRef: RefObject<HTMLElement | null>;
  /** "Step 2 of 4", read by screen readers only. */
  position: string;
  testId: string;
  icon: LucideIcon;
  title: string;
  help: string;
  children: ReactNode;
}) {
  return (
    <Panel theme={theme} testId={testId}>
      <div css={{ display: "flex", gap: theme.space(3), alignItems: "center" }}>
        <div
          aria-hidden
          css={{
            display: "grid",
            placeItems: "center",
            flex: "none",
            width: 40,
            height: 40,
            borderRadius: "50%",
            border: `1px solid ${theme.color.accentBorder}`,
            background: theme.color.accentBg,
            color: theme.color.accentText,
          }}
        >
          <Icon size={20} />
        </div>
        <div css={{ minWidth: 0 }}>
          <Title ref={headingRef} tabIndex={-1} level={4} css={{ margin: 0, "&:focus": { outline: "none" } }} data-testid="quickstart-step-title">
            <span css={visuallyHidden}>{position}: </span>
            {title}
          </Title>
          <Text css={{ color: theme.color.textMuted }}>{help}</Text>
        </div>
      </div>
      {children}
    </Panel>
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

function ItemList({
  items,
  isChosen,
  busy,
  disabled,
  onToggle,
  action,
}: {
  items: Item[];
  isChosen: (item: Item) => boolean;
  busy: string[];
  disabled: boolean;
  onToggle: (id: string, value: boolean) => void;
  /** A control shown at the end of every row, such as the button that creates it. */
  action?: ReactNode;
}) {
  return (
    <div css={{ display: "grid", gap: 8 }}>
      {items.map((item) => (
        <ItemRow
          key={item.id}
          item={item}
          checked={isPending(item.status) && isChosen(item)}
          creating={busy.includes(item.id)}
          disabled={disabled || !isPending(item.status)}
          onToggle={(value) => onToggle(item.id, value)}
          action={action}
        />
      ))}
    </div>
  );
}

function ItemRow({
  item,
  checked,
  creating,
  disabled,
  onToggle,
  action,
}: {
  item: Item;
  checked: boolean;
  creating: boolean;
  disabled: boolean;
  onToggle: (value: boolean) => void;
  action?: ReactNode;
}) {
  const theme = useTheme();
  const { color } = theme;
  const testId = `quickstart-item-${item.title}`;
  const interactive = !disabled;
  const id = useId();
  const failure = item.status.kind === "done" && item.status.outcome.state === "failed" ? item.status.outcome.message : undefined;
  const reason = item.status.kind === "unavailable" ? item.status.reason : undefined;
  const describedBy = [`${id}-description`, `${id}-status`, failure || reason ? `${id}-note` : undefined].filter(Boolean).join(" ");
  // A div, not a label: antd's Checkbox renders its own label. Its clicks stop at the span so they don't toggle twice.
  return (
    <div
      onClick={interactive ? () => onToggle(!checked) : undefined}
      data-testid={testId}
      data-state={item.status.kind === "done" ? item.status.outcome.state : item.status.kind}
      css={{
        display: "grid",
        gridTemplateColumns: "auto minmax(0, 1fr) auto",
        columnGap: theme.space(3),
        rowGap: 2,
        alignItems: "start",
        padding: `${theme.space(3)} ${theme.space(4)}`,
        borderRadius: theme.radius.sm,
        border: `1px solid ${color.border}`,
        background: isPending(item.status) ? color.bgElevated : color.bg,
        cursor: interactive ? "pointer" : "default",
        "@media (max-width: 640px)": { gridTemplateColumns: "auto minmax(0, 1fr)" },
        ...(interactive
          ? {
              "&:hover": { background: color.rowHoverBg, borderColor: halfway(color.border, color.borderStrong) },
              "&:active": { background: color.rowPressBg, borderColor: color.borderStrong },
            }
          : {}),
      }}
    >
      <span onClick={(event) => event.stopPropagation()} css={{ marginTop: 2 }}>
        <Checkbox
          checked={checked}
          disabled={disabled}
          onChange={(event) => onToggle(event.target.checked)}
          aria-label={item.title}
          aria-describedby={describedBy}
        />
      </span>
      <div css={{ minWidth: 0, display: "grid", gap: 2 }}>
        <Text strong css={{ fontFamily: theme.font.mono, fontSize: 13, color: color.text }}>
          {item.title}
        </Text>
        <Text id={`${id}-description`} css={{ color: color.textMuted }}>{item.description}</Text>
        {item.skill ? (
          <div css={{ display: "flex", flexWrap: "wrap", alignItems: "center", gap: 6, marginTop: 2 }}>
            <Tag css={{ marginInlineEnd: 0 }}>kagent skill</Tag>
            <Text css={{ fontFamily: theme.font.mono, fontSize: 12 }}>{item.skill.name}</Text>
            <Text css={{ color: color.textMuted, fontSize: 12 }}>{item.skill.summary}</Text>
          </div>
        ) : null}
        {failure !== undefined ? (
          <Text id={`${id}-note`} css={{ color: color.dangerText, fontSize: 12, wordBreak: "break-word" }} data-testid={`${testId}-error`}>
            {failure}
          </Text>
        ) : null}
        {reason !== undefined ? (
          <Text id={`${id}-note`} css={{ color: color.textMuted, fontSize: 12 }} data-testid={`${testId}-reason`}>
            {reason}
          </Text>
        ) : null}
      </div>
      {action ? (
        <div
          onClick={(event) => event.stopPropagation()}
          css={{
            display: "flex",
            alignItems: "center",
            gap: theme.space(3),
            alignSelf: "center",
            cursor: "default",
            "@media (max-width: 640px)": { gridColumn: "2" },
          }}
        >
          <StatusBadge id={`${id}-status`} status={item.status} creating={creating} testId={`${testId}-status`} />
          {action}
        </div>
      ) : (
        <StatusBadge id={`${id}-status`} status={item.status} creating={creating} testId={`${testId}-status`} />
      )}
    </div>
  );
}

/** State as icon and text together, never colour alone. */
function StatusBadge({ id, status, creating, testId }: { id: string; status: ItemStatus; creating: boolean; testId: string }) {
  const { color } = useTheme();
  const badge = (Icon: LucideIcon, text: string, ink: string) => (
    <span
      id={id}
      data-testid={testId}
      css={{
        display: "inline-flex",
        alignItems: "center",
        gap: 6,
        whiteSpace: "nowrap",
        fontSize: 13,
        color: ink,
        gridColumn: "auto",
        "@media (max-width: 640px)": { gridColumn: "2" },
      }}
    >
      <Icon size={15} aria-hidden />
      {text}
    </span>
  );
  if (creating) return badge(LoaderCircle, "Creating", color.textMuted);
  if (status.kind === "exists") return badge(CircleCheck, "Already exists", color.textMuted);
  if (status.kind === "unavailable") return badge(Ban, "Not available", color.textMuted);
  if (status.kind === "done") {
    if (status.outcome.state === "created") return badge(CircleCheck, "Created", color.successText);
    if (status.outcome.state === "exists") return badge(CircleCheck, "Already exists", color.textMuted);
    return badge(CircleX, "Could not create", color.dangerText);
  }
  return <span id={id} data-testid={testId} />;
}

/** The step's last run: how many failed, and why when it was a refusal. */
function Results({ outcomes }: { outcomes: CreateOutcome[] }) {
  const failures = outcomes.filter((outcome) => outcome.state === "failed");
  if (failures.length === 0) return null;
  const denied = failures.some((outcome) => outcome.state === "failed" && outcome.denied);
  const summary = failures.length === outcomes.length
    ? failures.length === 1 ? "It could not be created." : `None of the ${outcomes.length} could be created.`
    : `${failures.length} of ${outcomes.length} failed. The rest were created.`;
  return (
    <Alert
      type={denied ? "warning" : "error"}
      showIcon
      data-testid={denied ? "quickstart-denied" : "quickstart-failures"}
      title={denied ? "Your account can read these resources but not create them. Ask an admin for write access." : summary}
      description={denied ? summary : "The error is on each item. Retry to send only the failed ones again."}
    />
  );
}

