import {
  apiClient,
  parseRef,
  templateRefName,
  useAgentsAcrossNamespaces,
  useAgentTemplates,
  useHarnesses,
  useInvalidateAgents,
  useInvalidateAgentTemplates,
  useInvalidateHarnesses,
  useInvalidateModels,
  useModels,
  useWorkerPools,
  type Agent,
  type CreateModelConfigRequest,
} from "@/api";
import { isPermissionDenied } from "@/api/ApiError";
import { runtimeConfig } from "@/api/runtimeConfig";
import { halfway } from "@/theme/theme";
import { draftFromSpec, draftFromTemplate, emptyDraft } from "@/components/agent-template-form/agentTemplateDraft";
import { preferredHarness } from "@/components/harness-form/harnessChoice";
import { CodeBlock } from "@/components/conversation/CodeBlock";
import { inlineLink } from "@/components/common/linkStyles";
import { ReadError } from "@/components/common/ReadError";
import { HarnessForm } from "@/components/harness-form/HarnessForm";
import { HarnessIntro } from "@/components/harness-form/HarnessFields";
import { ModelForm } from "@/components/model-form/ModelForm";
import { emptyModelDraft } from "@/components/model-form/modelDraft";
import { DOCS_URL } from "@/components/Structure/navItems";
import { PageFrame } from "@/components/Structure/PageFrame";
import { ResourceLink } from "@/components/common/ResourceLink";
import { resourceIcons } from "@/components/common/resourceIcons";
import { backLinkState } from "@/router/backLink";
import { buildPath, paths } from "@/router/routes";
import { useTheme, type Theme } from "@emotion/react";
import { Alert, Button, Modal, Segmented, Skeleton, Space, Steps, Tooltip, Typography } from "antd";
import {
  ArrowLeft,
  ArrowRight,
  BookOpen,
  Bot,
  Check,
  Cpu,
  ExternalLink,
  LayoutTemplate,
  ListChecks,
  MessageSquareText,
  Wrench,
  X,
  type LucideIcon,
} from "lucide-react";
import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState, type ReactNode } from "react";
import toast from "react-hot-toast";
import { useSWRConfig } from "swr";
import { Link, useLocation, useNavigate, useSearchParams } from "react-router-dom";
import { useBackLink } from "@/router/backLink";
import { AgentTemplateCreateForm } from "../AgentTemplateNewPage";
import { AgentForm } from "./AgentFormPage";
import { InstantButtons } from "./QuickstartEmptyState";
import { DetailsModal } from "./quickstart/DetailsModal";
import { DoneList } from "./quickstart/DoneList";
import {
  CreateIcon,
  FormBar,
  GroupedItemList,
  ItemList,
  Results,
  type Item,
  type ItemSelect,
  type StepKey,
} from "./quickstart/QuickstartItems";
import { SourceTabs, type Source } from "./quickstart/SourceTabs";
import { Panel, StepPanel } from "./quickstart/StepPanel";
import {
  agentName,
  agentNeedReason,
  createEach,
  DEFAULT_MODEL_CONFIG,
  enableExamplesCommand,
  harnessPoolMissing,
  harnessWorkerPool,
  isPending,
  isPresent,
  itemStatus,
  modelKey,
  modelReference,
  PLATFORM_AGENT,
  platformTemplate,
  QUICKSTART_HARNESS,
  quickstartAgent,
  quickstartHarness,
  quickstartNamespace,
  SPECIALISTS,
  specialistTemplate,
  specialistUnavailable,
  toolsHintEnabled,
  templateName,
  toolServer,
  unavailableReason,
  usesModel,
  type CreateOutcome,
} from "./quickstartExamples";

const { Text, Title } = Typography;
// Settings load synchronously before any module runs, so these are read once.
const NS = quickstartNamespace();
const ENABLE_EXAMPLES_COMMAND = enableExamplesCommand();
const TOOLS_HINT = toolsHintEnabled();

/** A plain line per built-in skill. A skill missing here shows the catalog's own text. */
const SKILL_SUMMARIES: Record<string, string> = {
  "k8s-troubleshooting": "Finds why pods, deployments or services are unhealthy.",
  "helm-release-management": "Lists, upgrades and uninstalls Helm releases.",
  "istio-traffic-debugging": "Debugs mesh traffic: 503s, mTLS and routing.",
  "argo-rollouts-progressive-delivery": "Checks, promotes and pauses canary and blue-green rollouts.",
  "kubescape-security-posture": "Reviews Kubescape scans and image vulnerabilities.",
  "prometheus-observability": "Writes and runs PromQL queries about metrics.",
};

/** The chart's harness, templates and agents, and any the reader makes, created step by step. */
export function QuickstartPage() {
  const theme = useTheme();
  const navigate = useNavigate();
  const catalog = useMemo(() => runtimeConfig().builtinSkills, []);

  const harnesses = useHarnesses(NS);
  const templates = useAgentTemplates(NS);
  const agents = useAgentsAcrossNamespaces([NS]);
  const models = useModels();
  const pools = useWorkerPools(NS);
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
  const step = Math.max(0, STEP_KEYS.indexOf(params.get("step") as WizardStep));
  const updateParams = (key: string, value: string | undefined, replace: boolean) =>
    setParams((previous) => {
      const next = new URLSearchParams(previous);
      if (value === undefined) next.delete(key);
      else next.set(key, value);
      return next;
    }, { replace, state: location.state });
  const stepParam = (index: number) => (index === 0 ? undefined : STEP_KEYS[index]);
  const setStep = (next: number) => updateParams("step", stepParam(next), false);
  const setPickedModel = (name: string) => updateParams("model", name, true);
  const back = useBackLink({ to: paths.agents, label: "Agents" });

  const headingRef = useRef<HTMLElement>(null);
  const shownStep = useRef(step);
  // Each step has one create form, in a modal. Closing it keeps the draft; a step change or a create clears it.
  const [formOpen, setFormOpen] = useState(false);
  const [formKey, setFormKey] = useState(0);
  const [formDirty, setFormDirty] = useState(false);
  // A move away from a step with a half-filled form waits here for the reader to discard it.
  const [pendingLeave, setPendingLeave] = useState<() => void>();
  const leaveStep = (action: () => void) => (formDirty ? setPendingLeave(() => action) : action());
  const onFormDirty = useCallback((dirty: boolean) => setFormDirty(dirty), []);

  // Banners the user closed on the Templates step; they come back on reload.
  const [dismissed, setDismissed] = useState<Record<string, boolean>>({});
  const dismiss = (key: string) => setDismissed((prev) => ({ ...prev, [key]: true }));
  const [outcomes, setOutcomes] = useState<Record<string, CreateOutcome>>({});
  const [busy, setBusy] = useState<string[]>([]);
  const [inFlight, setInFlight] = useState<Item[]>([]);
  // The ids of the last Create click, which the failure summary counts.
  const [lastRun, setLastRun] = useState<string[]>([]);
  // Each step opens on Existing when there is something to pick, and stays where the reader puts it.
  const [sources, setSources] = useState<Partial<Record<"harness" | "model", Source>>>({});
  // The Harness step's New tab opens on Preset while the chart's harness is offered.
  const [harnessKind, setHarnessKind] = useState<"preset" | "custom">();
  // What the step forms made this visit, listed above the chart's resources, newest first.
  const [customHarnesses, setCustomHarnesses] = useState<string[]>([]);
  const [customModels, setCustomModels] = useState<string[]>([]);
  const [customTemplates, setCustomTemplates] = useState<string[]>([]);
  const [customAgents, setCustomAgents] = useState<{ name: string; template: string }[]>([]);
  // Rows a form just made read "Creating" until their list is read again.
  const [refreshing, setRefreshing] = useState<string[]>([]);
  const [detailsId, setDetailsId] = useState<string>();
  // The step whose Create all row has shown on this visit.
  const [createRowStep, setCreateRowStep] = useState<WizardStep>();

  /** A form made `id`: the modal closes and clears, and the row shows until its list catches up. */
  function formCreated(id: string, refresh: () => Promise<unknown>) {
    setFormOpen(false);
    setFormDirty(false);
    setFormKey((previous) => previous + 1);
    setOutcomes((previous) => ({ ...previous, [id]: { state: "created" } }));
    setRefreshing((previous) => [...previous, id]);
    void refresh()
      .catch(() => {})
      .finally(() => setRefreshing((previous) => previous.filter((entry) => entry !== id)));
  }
  const prepend = (list: string[], name: string) => [name, ...list.filter((entry) => entry !== name)];

  const reads = [harnesses, templates, agents];
  // A failed refresh keeps the last list, so only a read with nothing to show replaces the step.
  const failed = reads.find((read) => read.error && read.data === undefined)?.error;
  const loaded = refreshed && reads.every((read) => read.data !== undefined)
    && [models, pools].every((read) => read.data !== undefined || read.error !== undefined);

  const harnessListed = Boolean(harnesses.data?.some((row) => row.name === QUICKSTART_HARNESS));
  const templateRow = (name: string) => templates.data?.find((row) => row.name === name);
  const templateListed = (name: string) => Boolean(templateRow(name));
  const agentRow = (name: string) => agents.data?.find((row) => row.namespace === NS && row.name === name);
  const agentListed = (name: string) => Boolean(agentRow(name));

  // A list the caller may not read falls back to the chart's model and leaves the check to the controller.
  const modelsDenied = isPermissionDenied(models.error);
  const modelsFailed = models.error && !modelsDenied ? models.error : undefined;
  // Each model by its `modelKey`, so a model of another kind is never taken for a same-name ModelConfig.
  const modelRows = (models.data ?? []).flatMap((row) => {
    const { namespace, name } = parseRef(row.ref);
    return namespace === NS ? [{ key: modelKey({ group: row.group, kind: row.kind, name }), spec: row.spec }] : [];
  });
  const modelKeys = modelRows.map((row) => row.key);
  const modelSpec = (key: string) => modelRows.find((row) => row.key === key)?.spec.model;
  const modelItems: Item[] = customModels.map((name) => ({
    id: `model:${name}`,
    step: "model",
    title: name,
    description: modelSpec(name) ?? CREATED_HERE,
    status: itemStatus(outcomes[`model:${name}`], modelKeys.includes(name)),
    create: async () => {},
  }));
  const existingModelItems: Item[] = modelKeys.map((key) => ({
    id: `model-existing:${key}`,
    step: "model",
    title: key,
    description: modelSpec(key) ?? "",
    status: { kind: "exists" },
    create: async () => {},
  }));
  // A model named in the URL counts once the list or this step's create confirms it, or if the list can't be read.
  const urlModel = params.get("model") ?? undefined;
  const pickedModel = urlModel
    && (modelsDenied || modelKeys.includes(urlModel) || modelItems.some((entry) => entry.title === urlModel && isPresent(entry.status)))
    ? urlModel
    : undefined;
  const model = pickedModel
    ?? (modelsDenied || modelKeys.includes(DEFAULT_MODEL_CONFIG) ? DEFAULT_MODEL_CONFIG : modelKeys[0]);
  const modelChosen = model !== undefined && !modelsFailed;
  // Templates the wizard would make that are already there on another model; it does not edit them.
  const otherModelTemplates = (templates.data ?? []).filter(
    (row) =>
      (row.name === PLATFORM_AGENT || SPECIALISTS.some((entry) => templateName(entry) === row.name))
      && !usesModel(row.resource.spec.modelConfig, model ?? "", NS),
  );

  async function createModel(payload: CreateModelConfigRequest) {
    await apiClient.models.create(payload);
    const name = parseRef(payload.ref).name;
    setCustomModels((previous) => prepend(previous, name));
    formCreated(`model:${name}`, invalidateModels);
    setPickedModel(name);
  }

  const harnessItem: Item = {
    id: `harness:${QUICKSTART_HARNESS}`,
    step: "harness",
    title: QUICKSTART_HARNESS,
    description: `Runs agents with kagent's own runtime on the ${harnessWorkerPool()} worker pool.`,
    status: itemStatus(outcomes[`harness:${QUICKSTART_HARNESS}`], harnessListed, harnessPoolMissing(pools.data?.map((pool) => pool.name))),
    create: () => apiClient.agentBuildingBlocks.createHarness({ namespace: NS, name: QUICKSTART_HARNESS, resource: quickstartHarness() }),
  };

  const harnessRows = harnesses.data ?? [];
  const otherHarnesses = harnessRows.map((row) => row.name).filter((name) => name !== QUICKSTART_HARNESS);
  const harnessItems: Item[] = customHarnesses.map((name) => {
    const row = harnessRows.find((entry) => entry.name === name);
    return {
      id: `harness:${name}`,
      step: "harness",
      title: name,
      description: row ? `Uses the ${row.runtime} runtime.` : CREATED_HERE,
      status: itemStatus(outcomes[`harness:${name}`], Boolean(row)),
      create: async () => {},
    };
  });
  // New offers the chart's harness as Preset until it exists, and Custom lists what the form made this visit.
  const presetOffered = harnessItem.status.kind !== "exists";
  const newHarnessItems = [...harnessItems, ...(presetOffered ? [harnessItem] : [])];
  const existingHarnessItems: Item[] = harnessRows.map((row) => ({
    id: `harness-existing:${row.name}`,
    step: "harness",
    title: row.name,
    description: `Uses the ${row.runtime} runtime.`,
    status: { kind: "exists" },
    create: async () => {},
  }));
  // A harness named in the URL counts once the list or this step's create confirms it. Without one,
  // kagent-default when it is there, else the likeliest of the others.
  const urlHarness = params.get("harness") ?? undefined;
  const listedHarness = urlHarness
    && (harnessRows.some((row) => row.name === urlHarness) || newHarnessItems.some((entry) => entry.title === urlHarness && isPresent(entry.status)))
    ? urlHarness
    : undefined;
  const harness = listedHarness
    ?? (isPresent(harnessItem.status) ? QUICKSTART_HARNESS : preferredHarness(otherHarnesses) ?? otherHarnesses[0] ?? QUICKSTART_HARNESS);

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
      skill: skill ? { name: skill.name, summary: SKILL_SUMMARIES[skill.name] ?? skill.description } : undefined,
      details: row
        ? () => ({ kind: "template", name, spec: row.resource.spec, draft: draftFromTemplate(row) })
        : preview
          ? () => ({ kind: "template", name, spec: preview.spec, draft: { ...draftFromSpec(preview.spec, NS), name } })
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
      description: row?.description || CREATED_HERE,
      status: itemStatus(outcomes[id], Boolean(row)),
      details: row ? () => ({ kind: "template", name, spec: row.resource.spec, draft: draftFromTemplate(row) }) : undefined,
      create: async () => {},
    };
  });
  const templateItems = [...specialistItems, ...customTemplateItems];

  const harnessPresent = harness === QUICKSTART_HARNESS ? isPresent(harnessItem.status) : true;
  const presentSpecialists = SPECIALISTS.filter((_, index) => isPresent(specialistItems[index].status));
  // Specialists whose template is there or could be made; one that is missing blocks its agent and says why.
  const offeredSpecialists = SPECIALISTS.filter((_, index) => specialistItems[index].status.kind !== "unavailable");
  const agentBlock = harnessPresent ? undefined : agentNeedReason({ harness: QUICKSTART_HARNESS });

  /** An agent's details: the one that exists, or the one Create would make. */
  const agentDetails = (name: string, template: string) => () => {
    const row = agentRow(name);
    const agent: Agent = row ?? { ref: `${NS}/${name}`, namespace: NS, name, resource: quickstartAgent(name, template, harness) };
    return { kind: "agent" as const, agent };
  };

  const agentItems: Item[] = [];
  for (const { name, template } of customAgents) {
    const id = `agent:${name}`;
    agentItems.push({
      id,
      step: "agents",
      title: name,
      description: `Uses ${template} on the ${agentRow(name)?.resource.spec.harnessRef.name ?? harness} harness.`,
      status: itemStatus(outcomes[id], agentListed(name)),
      details: agentDetails(name, template),
      create: async () => {},
    });
  }
  const custom = (name: string) => customAgents.some((entry) => entry.name === name);
  const platformReady = presentSpecialists.length > 0 || templateListed(PLATFORM_AGENT);
  if ((offeredSpecialists.length > 0 || templateListed(PLATFORM_AGENT)) && !custom(PLATFORM_AGENT)) {
    const id = `agent:${PLATFORM_AGENT}`;
    agentItems.push({
      id,
      step: "agents",
      title: PLATFORM_AGENT,
      description: "The main agent. It passes each question to the specialist that knows the area.",
      status: itemStatus(
        outcomes[id],
        agentListed(PLATFORM_AGENT),
        agentBlock ?? (platformReady ? undefined : agentNeedReason({ specialist: true })),
      ),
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
  for (const specialist of offeredSpecialists) {
    const name = agentName(specialist);
    if (custom(name)) continue;
    const id = `agent:${name}`;
    const template = templateName(specialist);
    agentItems.push({
      id,
      step: "agents",
      title: name,
      description: `Uses ${template} on the ${harness} harness.`,
      status: itemStatus(
        outcomes[id],
        agentListed(name),
        agentBlock ?? (presentSpecialists.includes(specialist) ? undefined : agentNeedReason({ template })),
      ),
      details: agentDetails(name, template),
      create: () =>
        apiClient.agentBuildingBlocks.createAgent({
          namespace: NS,
          name,
          resource: quickstartAgent(name, template, harness),
        }),
    });
  }

  const steps: { key: WizardStep; items: Item[] }[] = [
    { key: "harness", items: [harnessItem] },
    // The Model step creates through its own form, so it has nothing for the Create button.
    { key: "model", items: [] },
    { key: "templates", items: templateItems },
    { key: "agents", items: agentItems },
    { key: "summary", items: [] },
  ];
  const current = steps[step] as (typeof steps)[number] | undefined;
  const harnessSource = sources.harness ?? (harnessRows.length > 0 ? "existing" : "new");
  const modelSource = sources.model ?? (modelKeys.length > 0 ? "existing" : "new");
  const shownHarnessKind = presetOffered ? (harnessKind ?? "preset") : "custom";
  // Fixed once the lists load, so a create in New does not move the reader to Existing.
  if (loaded && (sources.harness === undefined || sources.model === undefined)) {
    setSources({ harness: harnessSource, model: modelSource });
  }
  const modelBlocksNext = current?.key === "model" && !modelChosen;
  // Without a catalog nothing can be created, so only templates that already exist are listed.
  const shownTemplateItems = [
    ...customTemplateItems,
    ...(catalog ? specialistItems : specialistItems.filter((item) => isPresent(item.status))),
  ];
  // Nothing left to create, so the button goes rather than staying disabled. Failures keep it, to retry.
  const hideCreate =
    (current?.key === "harness" && !isPending(harnessItem.status)) ||
    (current?.key === "templates" && (!catalog || specialistItems.every((item) => !isPending(item.status)))) ||
    (current?.key === "agents" && agentItems.every((item) => !isPending(item.status)));
  const working = busy.length > 0;
  // While a create runs, the button keeps the batch it started with, so its label does not count down.
  const toCreate = working ? inFlight : (current?.items.filter((item) => isPending(item.status)) ?? []);
  // A step whose kind has none yet waits for one; the later steps adapt to whatever exists.
  const harnessKindExists = harnessRows.length > 0 || isPresent(harnessItem.status);
  const templateKindExists = (templates.data?.length ?? 0) > 0 || templateItems.some((item) => isPresent(item.status));
  const noSkillTemplates = !catalog && !(templates.data?.length || templateItems.some((item) => isPresent(item.status)));
  const skillsBlock = current?.key === "templates" && noSkillTemplates;
  // The Harness and Templates steps wait for at least one, even when the chart's can't be made here.
  const createBlocksNext = working
    || (current?.key === "harness" && !harnessKindExists)
    || (current?.key === "templates" && !templateKindExists);

  // The stepper opens any step up to the furthest one reached, as long as each step before it is still met.
  const [furthest, setFurthest] = useState(step);
  if (step > furthest) setFurthest(step);
  const stepMet = [harnessKindExists, modelChosen, templateKindExists && !noSkillTemplates, true];
  const reachable = (index: number) =>
    index <= step || (loaded && index <= furthest && stepMet.slice(0, index).every(Boolean));

  // The summary lists every agent the wizard offers that is there now, so a reload still shows each one's readiness.
  const showDone = current?.key === "summary";
  const doneNames = agentItems.filter((item) => isPresent(item.status)).map((item) => item.title);
  // Browser Back and Forward skip the buttons' guards, so the URL returns to the shown step until they pass.
  // Layout effects, so a step turned back never paints.
  const guard = useRef<"working" | "dirty">(undefined);
  useLayoutEffect(() => {
    guard.current = working ? "working" : formDirty ? "dirty" : undefined;
  }, [working, formDirty]);
  useLayoutEffect(() => {
    if (shownStep.current === step) return;
    if (guard.current) {
      const target = step;
      updateParams("step", stepParam(shownStep.current), true);
      if (guard.current === "dirty") {
        setFormOpen(false);
        setPendingLeave(() => () => updateParams("step", stepParam(target), true));
      }
      return;
    }
    shownStep.current = step;
    setFormOpen(false);
    setPendingLeave(undefined);
    setCreateRowStep(undefined);
    toast.dismiss(CREATE_TOAST);
    if (STEP_KEYS[step] === "summary" && doneNames.length > 0) toast("Quickstart complete", { id: COMPLETE_TOAST });
    else toast.dismiss(COMPLETE_TOAST);
    headingRef.current?.focus();
    // Runs on a step change only; the rest is read as it stands then.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [step]);
  // No template anywhere for an agent to use, so the step can only send the reader back.
  const noTemplates = current?.key === "agents" && customAgents.length === 0
    && (templates.data?.length ?? 0) === 0 && !templateItems.some((item) => isPresent(item.status));
  // Create all sits on its own row above Back and Next. Once shown on a step, the row keeps its room
  // after the button goes, so Back and Next never move.
  const footerCreate = current?.key === "templates" || (current?.key === "agents" && !noTemplates);
  if (footerCreate && !hideCreate && createRowStep !== current.key) setCreateRowStep(current.key);
  const createRow = footerCreate && (!hideCreate || createRowStep === current.key);
  // The list's height, kept by the finished view so Back and the main button stay where they were.
  const [doneMinHeight, setDoneMinHeight] = useState<number>();
  const doneBounded = useRef(false);
  // Before the first paint, trims the held height to what the finished view needs plus a little slack.
  // A small swap keeps the buttons in place; after a long list they move once, with the content, rather than leave a gap.
  useLayoutEffect(() => {
    if (!showDone || doneMinHeight === undefined || doneBounded.current) return;
    doneBounded.current = true;
    const section = headingRef.current?.closest("section");
    const last = section?.lastElementChild;
    if (!section || !last) return;
    const style = getComputedStyle(section);
    const natural = last.getBoundingClientRect().bottom - section.getBoundingClientRect().top
      + parseFloat(style.paddingBottom) + parseFloat(style.borderBottomWidth);
    if (doneMinHeight > natural + DONE_SLACK) setDoneMinHeight(natural + DONE_SLACK);
  }, [showDone, doneMinHeight]);
  // The step is inert while creating, which drops focus from a row's button; it returns to the heading.
  const wasWorking = useRef(false);
  useEffect(() => {
    if (wasWorking.current && !working && document.activeElement === document.body) headingRef.current?.focus();
    wasWorking.current = working;
  }, [working]);
  const { mutate } = useSWRConfig();
  const allItems = [...templateItems, ...agentItems];
  const detailsItem = allItems.find((item) => item.id === detailsId);
  const details = detailsItem?.details?.();

  // The new-agent form starts on a template that is there and on the harness from the Harness step.
  const startTemplate = templateListed(PLATFORM_AGENT)
    ? PLATFORM_AGENT
    : [...presentSpecialists.map(templateName), ...customTemplates.filter(templateListed)][0];

  async function create(items: Item[]): Promise<boolean> {
    // An agent deleted and made again here would otherwise show its old status first in the summary.
    for (const item of items) {
      if (item.step === "agents") void mutate(["agents.get", NS, item.title], undefined, { revalidate: false });
    }
    setBusy(items.map((item) => item.id));
    setInFlight(items);
    setLastRun(items.map((item) => item.id));
    const running = createEach(items, (item) => item.create(), (id, outcome) => {
      setOutcomes((previous) => ({ ...previous, [id]: outcome }));
      setBusy((previous) => previous.filter((entry) => entry !== id));
    });
    const what = createdWhat(items);
    // One toast at a time, with a fixed id so a step change can close it. Each row still shows its own outcome.
    void toast.promise(
      running.then((outcomes) => {
        const failed = Object.values(outcomes).filter((outcome) => outcome.state === "failed").length;
        if (failed > 0) throw new Error(items.length === 1 ? `Could not create ${what}` : `Could not create ${failed} of ${what}`);
      }),
      { loading: `Creating ${what}…`, success: `Created ${what}`, error: (error: Error) => error.message },
      { id: CREATE_TOAST },
    ).catch(() => {});
    const results = await running;
    setBusy([]);
    // Refreshes these lists and any others on screen. Not awaited: the outcomes already say what exists,
    // and a caller acting on the result must do so in the same render as the last outcome.
    void Promise.all([invalidateHarnesses(), invalidateTemplates(), invalidateAgents()]).catch(() => {});
    return Object.values(results).every((outcome) => outcome.state !== "failed");
  }

  /** To the summary, holding the agents list's height so Back and Close stay where the buttons were. */
  function finish() {
    doneBounded.current = false;
    setDoneMinHeight(headingRef.current?.closest("section")?.getBoundingClientRect().height);
    setStep(STEP_KEYS.indexOf("summary"));
  }

  const stepOutcomes = (key: StepKey) =>
    steps
      .find((entry) => entry.key === key)!
      .items.flatMap((item) => (lastRun.includes(item.id) && outcomes[item.id] ? [outcomes[item.id]] : []));
  const createOne = (item: Item) => void create([item]);

  const position = `Step ${step + 1} of ${steps.length}`;
  const rowBusy = [...busy, ...refreshing];
  // One pick per step, shown on whichever tab lists it.
  const pickHarness = (label: string): ItemSelect => ({
    label,
    selected: harness,
    onSelect: (item) => updateParams("harness", item.title, true),
  });
  const pickModel = (label: string): ItemSelect => ({
    label,
    selected: model,
    onSelect: (item) => setPickedModel(item.title),
  });
  const presetList = (
    <ItemList
      items={[harnessItem]}
      select={pickHarness("Preset harness")}
      busy={rowBusy}
      action={hideCreate ? undefined : (
        <Button
          type="primary"
          icon={<CreateIcon items={toCreate} />}
          data-testid="quickstart-create"
          disabled={toCreate.length === 0}
          // The new harness becomes the pick, even over one chosen in Existing.
          onClick={() => void create(toCreate).then((ok) => ok && updateParams("harness", QUICKSTART_HARNESS, true))}
          css={{ width: 140 }}
        >
          {createLabel("harness", toCreate)}
        </Button>
      )}
    />
  );
  const openForm = () => setFormOpen(true);
  const closeForm = () => setFormOpen(false);
  const formNoun = current ? FORM_NOUN[current.key] : "";
  const stepForm = !current ? null : current.key === "harness" ? (
    <div data-testid="quickstart-new-harness">
      <HarnessIntro />
      <HarnessForm
        namespace={NS}
        onSaved={(saved) => {
          setCustomHarnesses((previous) => prepend(previous, saved.name));
          updateParams("harness", saved.name, true);
          formCreated(`harness:${saved.name}`, invalidateHarnesses);
        }}
        cancel={{ onClick: closeForm }}
        onDirtyChange={onFormDirty}
      />
    </div>
  ) : current.key === "model" ? (
    <div data-testid="quickstart-model-form" css={{ minWidth: 0 }}>
      <ModelForm
        initial={{ ...emptyModelDraft(), namespace: NS }}
        onSubmit={createModel}
        onSaved={() => {}}
        submitLabel="Create model"
        namespaceLocked
        onCancel={closeForm}
        onDirtyChange={onFormDirty}
      />
    </div>
  ) : current.key === "templates" ? (
    <div data-testid="quickstart-new-template" css={{ display: "grid", gap: theme.space(3), minWidth: 0 }}>
      <Text css={{ color: theme.color.textMuted }}>
        It starts on <code>{model ?? DEFAULT_MODEL_CONFIG}</code>, the model from the Model step.
      </Text>
      <AgentTemplateCreateForm
        initial={{ ...emptyDraft(NS), modelConfig: model ? modelReference(model) : undefined }}
        namespaceLocked
        onCreated={({ name }) => {
          setCustomTemplates((previous) => prepend(previous, name));
          formCreated(`template:${name}`, invalidateTemplates);
        }}
        cancel={{ onClick: closeForm }}
        onDirtyChange={onFormDirty}
      />
    </div>
  ) : current.key === "summary" ? null : (
    <div data-testid="quickstart-new-agent" css={{ display: "grid", gap: theme.space(3), minWidth: 0 }}>
      <Text css={{ color: theme.color.textMuted }}>
        It starts on the <code>{harness}</code> harness from the Harness step.
      </Text>
      <AgentForm
        start={{
          namespace: NS,
          spec: { template: { ref: { name: startTemplate ?? "" } }, harnessRef: { name: harness } },
        }}
        inPlace={{
          onSaved: (saved) => {
            const template = templateRefName(saved) ?? "an inline template";
            setCustomAgents((previous) => [{ name: saved.name, template }, ...previous.filter((entry) => entry.name !== saved.name)]);
            formCreated(`agent:${saved.name}`, invalidateAgents);
          },
          onCancel: closeForm,
          onDirtyChange: onFormDirty,
        }}
      />
    </div>
  );
  const summaryTemplates = [
    ...new Set([
      ...templateItems.filter((item) => isPresent(item.status)).map((item) => item.title),
      ...(templateListed(PLATFORM_AGENT) || doneNames.includes(PLATFORM_AGENT) ? [PLATFORM_AGENT] : []),
    ]),
  ];

  return (
    <PageFrame
      title="Quickstart"
      description="Pick what you want and kagent creates it."
      actions={
        <InstantButtons>
          <Button icon={<ArrowLeft size={14} aria-hidden />} data-testid="quickstart-back" onClick={() => void navigate(back.to)}>
            Back to {back.label.toLowerCase()}
          </Button>
        </InstantButtons>
      }
    >
      <InstantButtons>
        {/* Room under the action bar for the bottom-right toasts, so Next can always scroll clear of them. */}
        <div
          data-testid="quickstart"
          css={{ display: "grid", gridTemplateColumns: "minmax(0, 1fr)", gap: theme.space(5), minWidth: 0, paddingBottom: 96 }}
        >
          <Steps
            data-testid="quickstart-steps"
            current={step}
            status={showDone ? "finish" : undefined}
            size="small"
            responsive={false}
            onChange={(next) => {
              if (next === step || working || !reachable(next)) return;
              leaveStep(() => {
                if (STEP_KEYS[next] === "summary") return finish();
                setDoneMinHeight(undefined);
                setStep(next);
              });
            }}
            css={stepsStyles(theme)}
            items={STEP_TITLES.map((title, index) => {
              const state = index === step ? "current" : reachable(index) ? "done" : "wait";
              return {
                title,
                status: state === "current" ? (showDone ? "finish" : "process") : state === "done" ? "finish" : "wait",
                disabled: working || state === "wait",
                icon: <StepIcon icon={STEP_ICONS[index]} state={state} />,
              };
            })}
          />

          {failed ? (
            <ReadError
              resource={`what already exists in the ${NS} namespace`}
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
              icon={resourceIcons.harness}
              title={otherHarnesses.length > 0 || harnessItem.status.kind === "exists" ? "Choose a harness" : "Create a harness"}
              help="A harness decides how and where an agent runs."
              busy={working}
            >
              <SourceTabs
                testId="quickstart-harness-tabs"
                value={harnessSource}
                onChange={(source) => setSources((previous) => ({ ...previous, harness: source }))}
                hasExisting={harnessRows.length > 0}
                existing={
                  <>
                    <Text css={{ color: theme.color.textMuted }}>Choose a harness for the agents</Text>
                    <ItemList
                      items={existingHarnessItems}
                      select={pickHarness("Choose a harness for the agents")}
                      busy={[]}
                      statusless
                      testIdPrefix="quickstart-existing"
                    />
                  </>
                }
                created={
                  <>
                    {presetOffered ? (
                      <Segmented<"preset" | "custom">
                        data-testid="quickstart-harness-kind"
                        value={shownHarnessKind}
                        onChange={setHarnessKind}
                        options={[
                          { value: "preset", label: "Preset" },
                          { value: "custom", label: "Custom" },
                        ]}
                        css={{ justifySelf: "start", ".ant-segmented-thumb": { transition: "none !important" } }}
                      />
                    ) : null}
                    {shownHarnessKind === "preset" ? (
                      <div data-testid="quickstart-harness-preset" css={{ display: "grid", gap: theme.space(2) }}>
                        <Text data-testid="quickstart-preset-help" css={{ color: theme.color.textMuted }}>
                          Create the harness kagent ships with
                        </Text>
                        {presetList}
                      </div>
                    ) : (
                      <div data-testid="quickstart-harness-custom" css={{ display: "grid", gap: theme.space(4) }}>
                        <FormBar
                          label="New harness"
                          help="Create a new harness for the agents"
                          testId="quickstart-new-harness-open"
                          onOpen={openForm}
                        />
                        {harnessItems.length > 0 ? (
                          <ItemList items={harnessItems} select={pickHarness("New harness")} busy={rowBusy} />
                        ) : null}
                      </div>
                    )}
                    {working ? null : <Results outcomes={stepOutcomes("harness")} />}
                  </>
                }
              />
            </StepPanel>
          ) : current?.key === "model" ? (
            <StepPanel
              headingRef={headingRef}
              position={position}
              testId="quickstart-step-model"
              icon={resourceIcons.model}
              title="Choose a model"
              help="The templates in the next step use this model."
            >
              {modelsFailed ? (
                <ReadError resource={`the models in the ${NS} namespace`} error={modelsFailed} testId="quickstart-model-error" onRetry={models.refresh} />
              ) : (
                <SourceTabs
                  testId="quickstart-model-tabs"
                  value={modelSource}
                  onChange={(source) => setSources((previous) => ({ ...previous, model: source }))}
                  // Denied, Existing stays open to say why it has nothing to list.
                  hasExisting={modelKeys.length > 0 || modelsDenied}
                  existing={modelsDenied ? (
                    <Alert
                      type="info"
                      showIcon
                      data-testid="quickstart-model-denied"
                      title="Your account can't list models in this cluster."
                      description={<>Ask an admin for access. Templates use <code>{model ?? DEFAULT_MODEL_CONFIG}</code> unless you create one under New.</>}
                    />
                  ) : (
                    <>
                      <Text css={{ color: theme.color.textMuted }}>Choose a model for the agents</Text>
                      <ItemList
                        items={existingModelItems}
                        select={pickModel("Choose a model for the agents")}
                        busy={[]}
                        statusless
                        testIdPrefix="quickstart-existing"
                      />
                    </>
                  )}
                  created={
                    <>
                      <FormBar
                        label="New model"
                        help="Create a new model for the agents"
                        testId="quickstart-new-model-open"
                        onOpen={openForm}
                      />
                      {modelItems.length > 0 ? (
                        <ItemList items={modelItems} select={pickModel("New model")} busy={rowBusy} />
                      ) : modelKeys.length === 0 && !modelsDenied ? (
                        <Alert type="info" showIcon data-testid="quickstart-no-models" title="There are no models yet. Create one to continue." />
                      ) : null}
                    </>
                  }
                />
              )}
            </StepPanel>
          ) : current?.key === "templates" ? (
            <StepPanel
              headingRef={headingRef}
              position={position}
              testId="quickstart-step-templates"
              icon={resourceIcons.template}
              title="Create agent templates"
              help="A template sets what an agent can do: its model, prompt, tools and skills."
              busy={working}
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
                          These templates need the built-in skills to proceed with the Quickstart wizard.{" "}
                          {TOOLS_HINT ? (
                            <>
                              To enable them, set <code>examples.enabled</code> and <code>kagent-tools.enabled</code> with this
                              command, then reload.
                            </>
                          ) : (
                            <>Turn on <code>examples.enabled</code> with this command. The skills also need the tool server. Then reload.</>
                          )}{" "}
                          See the{" "}
                          <a href={DOCS_URL} target="_blank" rel="noreferrer" css={inlineLink(theme)}>
                            docs
                            <ExternalLink size={12} aria-hidden css={{ marginLeft: 3, verticalAlign: "-1px" }} />
                          </a>
                          .
                          <div css={{ marginTop: theme.space(2), minWidth: 0 }}>
                            <CodeBlock code={ENABLE_EXAMPLES_COMMAND} fence="bash" testId="quickstart-enable-command" />
                          </div>
                          {TOOLS_HINT ? null : (
                            <p data-testid="quickstart-tools-note" css={{ margin: `${theme.space(2)} 0 0` }}>
                              The example skills need the tool server. If it is off, add{" "}
                              <code>--set kagent-tools.enabled=true</code> to turn it on. By default, that gives its service
                              account cluster-admin. You can narrow it with <code>kagent-tools.rbac.readOnly</code>,{" "}
                              <code>kagent-tools.rbac.namespaces</code> or <code>global.watchNamespaces</code>.
                            </p>
                          )}
                        </>
                      }
                    />
                  )}
                  <FormBar label="New agent template" testId="quickstart-new-template-open" onOpen={openForm} />
                  {shownTemplateItems.length > 0 ? (
                    <GroupedItemList
                      items={shownTemplateItems}
                      busy={rowBusy}
                      createLabel="Create"
                      onCreate={createOne}
                      onDetails={(item) => setDetailsId(item.id)}
                    />
                  ) : null}
                  {working ? null : <Results outcomes={stepOutcomes("templates")} />}
            </StepPanel>
          ) : showDone ? (
            <StepPanel
              headingRef={headingRef}
              position={position}
              testId="quickstart-step-summary"
              icon={ListChecks}
              title="Summary of created resources"
              help="Click a name to open it. You can chat with an agent once it's ready."
              minHeight={doneMinHeight}
            >
              <Summary
                rows={[
                  ["Harness", resourceIcons.harness, harnessPresent ? [{ name: harness, to: buildPath(paths.harness, { namespace: NS, name: harness }) }] : []],
                  ...(model ? [["Model", resourceIcons.model, [{ name: model, to: buildPath(paths.modelDetail, { namespace: NS, name: modelReference(model).name }) }]] as SummaryRow] : []),
                  ["Templates", resourceIcons.template, summaryTemplates.map((name) => ({ name, to: buildPath(paths.agentTemplateDetail, { namespace: NS, name }) }))],
                ]}
              />
              <div css={{ display: "grid", gap: theme.space(2) }} data-testid="quickstart-summary-agents">
                <SummaryLabel>Agents</SummaryLabel>
                {doneNames.length > 0 ? (
                  <DoneList namespace={NS} names={doneNames} />
                ) : (
                  <Text css={{ color: theme.color.textMuted }}>No agents yet.</Text>
                )}
              </div>
            </StepPanel>
          ) : (
            <StepPanel
              headingRef={headingRef}
              position={position}
              testId="quickstart-step-agents"
              icon={resourceIcons.agent}
              title="Create agents"
              help="Create the platform agent to hand work to your new templates, or create one agent per template."
              busy={working}
            >
              {noTemplates ? (
                <NoTemplates onGo={() => leaveStep(() => setStep(STEP_KEYS.indexOf("templates")))} />
              ) : (
                <>
                  {agentItems.length > 0 && !harnessPresent ? (
                    <Alert type="warning" showIcon data-testid="quickstart-no-harness" title={agentBlock} />
                  ) : null}
                  <FormBar label="New agent" testId="quickstart-new-agent-open" onOpen={openForm} />
                  <GroupedItemList
                    first={PLATFORM_AGENT}
                    items={agentItems}
                    busy={rowBusy}
                    createLabel="Create"
                    onCreate={createOne}
                    onDetails={(item) => setDetailsId(item.id)}
                  />
                  {working ? null : <Results outcomes={stepOutcomes("agents")} />}
                </>
              )}
            </StepPanel>
          )}

          {loaded && !failed ? (
            <div css={{ display: "grid", gap: theme.space(3) }}>
            {createRow ? (
            <div data-testid="quickstart-create-row" css={{ display: "flex", justifyContent: "flex-end", minHeight: 32 }}>
              {hideCreate ? null : (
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
              )}
            </div>
            ) : null}
            <div css={{ display: "flex", flexWrap: "wrap", gap: theme.space(2), justifyContent: "space-between" }}>
              <Button
                icon={<ArrowLeft size={14} aria-hidden />}
                data-testid="quickstart-previous"
                disabled={step === 0}
                // Inert rather than disabled while creating, so a fast create shows no greyed-out frame.
                inert={working}
                onClick={() => {
                  setDoneMinHeight(undefined);
                  leaveStep(() => setStep(step - 1));
                }}
              >
                Back
              </Button>
              <Space size={8} wrap>
                {showDone ? (
                  <Button
                    icon={<Bot size={14} aria-hidden />}
                    data-testid="quickstart-close"
                    onClick={() => void navigate(`${paths.agents}?tab=agents`)}
                  >
                    Return to the Agents list
                  </Button>
                ) : null}
                {current && step < steps.length - 1 ? (
                  <Tooltip
                    title={skillsBlock
                      ? TOOLS_HINT
                        ? "Needs built-in skills. Set examples.enabled and kagent-tools.enabled in the Helm chart."
                        : "Needs built-in skills. Set examples.enabled and turn on the tool server (kagent-tools.enabled)."
                      : modelBlocksNext
                        ? "Pick or create a model first."
                        : createBlocksNext && !working && current.key === "templates"
                          ? "Create a template to continue."
                          : createBlocksNext ? `Create ${current.key} to proceed` : null}
                  >
                    <Button
                      icon={<ArrowRight size={14} aria-hidden />}
                      iconPlacement="end"
                      data-testid="quickstart-next"
                      disabled={createBlocksNext || modelBlocksNext || skillsBlock}
                      onClick={() => leaveStep(() => (current.key === "agents" ? finish() : setStep(step + 1)))}
                    >
                      Next
                    </Button>
                  </Tooltip>
                ) : null}
              </Space>
            </div>
            </div>
          ) : null}

        </div>
        <DetailsModal
          details={details}
          reason={detailsItem ? unavailableReason(detailsItem.status) : undefined}
          onClose={() => setDetailsId(undefined)}
        />
        {/* Kept mounted once opened, so closing it keeps the draft; the key clears it after a create. */}
        <Modal
          open={formOpen && stepForm !== null}
          title={`New ${formNoun}`}
          footer={null}
          width={860}
          centered
          onCancel={closeForm}
          transitionName=""
          maskTransitionName=""
          styles={{ body: { maxHeight: "min(75vh, 760px)", overflowY: "auto", marginInline: -24, paddingInline: 24 } }}
        >
          {/* The forms cap their own width for a page; in the modal they fill it. */}
          <div key={`${current?.key}:${formKey}`} css={{ "& > div, & > div > div": { maxWidth: "none" } }}>
            {stepForm}
          </div>
        </Modal>
        <Modal
          open={pendingLeave !== undefined}
          title={`Discard your new ${formNoun}?`}
          centered
          width={440}
          onCancel={() => {
            setPendingLeave(undefined);
            setFormOpen(true);
          }}
          transitionName=""
          maskTransitionName=""
          footer={[
            <Button
              key="keep"
              data-testid="quickstart-keep-editing"
              onClick={() => {
                setPendingLeave(undefined);
                setFormOpen(true);
              }}
            >
              Keep editing
            </Button>,
            <Button
              key="discard"
              type="primary"
              danger
              data-testid="quickstart-discard"
              onClick={() => {
                const leave = pendingLeave;
                setPendingLeave(undefined);
                setFormDirty(false);
                setFormKey((previous) => previous + 1);
                leave?.();
              }}
            >
              Discard
            </Button>,
          ]}
        >
          <Text>You haven't created it yet. Discard it to move on, or keep editing.</Text>
        </Modal>
      </InstantButtons>
    </PageFrame>
  );
}

type WizardStep = StepKey | "summary";
const STEP_KEYS: WizardStep[] = ["harness", "model", "templates", "agents", "summary"];
const STEP_TITLES = ["Harness", "Model", "Templates", "Agents", "Summary"];
const STEP_ICONS: LucideIcon[] = [resourceIcons.harness, resourceIcons.model, resourceIcons.template, resourceIcons.agent, ListChecks];
type StepState = "current" | "done" | "wait";

/** A reachable step's icon and title: hover at half the pressed tint, no motion. */
function stepsStyles(theme: Theme) {
  const { color } = theme;
  const press = color.accentBorder;
  const open = ".ant-steps-item[role='button']:not(.ant-steps-item-active)";
  return {
    ".ant-steps-item-title": { whiteSpace: "nowrap" },
    ".ant-steps-item-custom .ant-steps-item-icon": { background: "none", border: "none" },
    "& *": { transition: "none !important" },
    [open]: { userSelect: "none" as const },
    [`${open}:hover [data-step-icon]`]: { background: halfway(color.accentBg, press), borderColor: halfway(color.accentBorder, color.primaryText) },
    [`${open}:hover .ant-steps-item-title`]: { color: halfway(color.text, color.primaryText) },
    [`${open}:active [data-step-icon]`]: { background: press, borderColor: color.primaryText },
    [`${open}:active .ant-steps-item-title`]: { color: color.primaryText },
  };
}

/** A step's resource icon in a ring: filled for the current step, tinted with a check once reached, muted beyond. */
function StepIcon({ icon: Icon, state }: { icon: LucideIcon; state: StepState }) {
  const { color } = useTheme();
  const tone = {
    current: { bg: color.primary, border: color.primary, ink: color.textOnPrimary },
    done: { bg: color.accentBg, border: color.accentBorder, ink: color.accentText },
    wait: { bg: "transparent", border: color.border, ink: color.textMuted },
  }[state];
  return (
    <span
      data-step-icon={state}
      css={{
        position: "relative",
        display: "grid",
        placeItems: "center",
        width: 24,
        height: 24,
        boxSizing: "border-box",
        borderRadius: "50%",
        border: `1px solid ${tone.border}`,
        background: tone.bg,
        color: tone.ink,
      }}
    >
      <Icon size={13} aria-hidden />
      {state === "done" ? (
        <span
          aria-hidden
          css={{
            position: "absolute",
            right: -4,
            bottom: -4,
            display: "grid",
            placeItems: "center",
            width: 12,
            height: 12,
            borderRadius: "50%",
            background: color.primary,
            color: color.textOnPrimary,
            boxShadow: `0 0 0 2px ${color.bg}`,
          }}
        >
          <Check size={8} strokeWidth={3.5} />
        </span>
      ) : null}
    </span>
  );
}
const CREATE_TOAST = "quickstart-create";
const COMPLETE_TOAST = "quickstart-complete";
const FORM_NOUN: Record<WizardStep, string> = { harness: "harness", model: "model", templates: "agent template", agents: "agent", summary: "" };
const CREATED_HERE = "Created in this step.";
/** How much taller than its content the finished view may stay, so the buttons hold still on a small swap. */
const DONE_SLACK = 48;

/** "harness kagent-default", "4 templates": what one Create click makes. */
function createdWhat(items: Item[]): string {
  const noun = { harness: "harness", model: "model", templates: "template", agents: "agent" }[items[0]?.step ?? "templates"];
  return items.length === 1 ? `${noun} ${items[0].title}` : `${items.length} ${noun}s`;
}

function createLabel(step: WizardStep, items: Item[]): string {
  if (items.length > 0 && items.every((item) => item.status.kind === "done")) return "Retry failed";
  if (step === "harness") return "Create harness";
  return step === "agents" ? "Create all agents" : "Create all templates";
}

/** The Agents step with no template anywhere: one line of why, and one way back. */
function NoTemplates({ onGo }: { onGo: () => void }) {
  const theme = useTheme();
  return (
    <div
      data-testid="quickstart-no-templates"
      css={{
        display: "grid",
        justifyItems: "center",
        gap: theme.space(2),
        padding: `${theme.space(6)} ${theme.space(4)}`,
        textAlign: "center",
        borderRadius: theme.radius.sm,
        border: `1px dashed ${theme.color.borderStrong}`,
        background: theme.color.bg,
      }}
    >
      <div
        aria-hidden
        css={{
          display: "grid",
          placeItems: "center",
          width: 40,
          height: 40,
          borderRadius: "50%",
          border: `1px solid color-mix(in srgb, ${theme.color.accentBorder} 45%, transparent)`,
          background: theme.color.accentBg,
          color: theme.color.accentText,
        }}
      >
        <LayoutTemplate size={20} />
      </div>
      <Title level={5} css={{ margin: 0 }}>No templates yet</Title>
      <Text css={{ color: theme.color.textMuted, maxWidth: 440 }}>
        Each agent runs from a template. Create one in the Templates step, then come back here.
      </Text>
      <Button
        type="primary"
        icon={<ArrowLeft size={14} aria-hidden />}
        data-testid="quickstart-go-templates"
        onClick={onGo}
        css={{ marginTop: theme.space(2) }}
      >
        Go to Templates
      </Button>
    </div>
  );
}

type SummaryRow = [string, LucideIcon, { name: string; to: string }[]];

function SummaryLabel({ children }: { children: ReactNode }) {
  const theme = useTheme();
  return (
    <span css={{ color: theme.color.textMuted, fontSize: 12, fontWeight: 600, letterSpacing: "0.04em", textTransform: "uppercase" }}>
      {children}
    </span>
  );
}

/** What the Quickstart set up or used, one row per kind, each name a link to its page. */
function Summary({ rows }: { rows: SummaryRow[] }) {
  const theme = useTheme();
  const location = useLocation();
  return (
    <dl
      css={{
        display: "grid",
        gridTemplateColumns: "max-content minmax(0, 1fr)",
        columnGap: theme.space(6),
        rowGap: theme.space(3),
        margin: 0,
        "@media (max-width: 640px)": { gridTemplateColumns: "minmax(0, 1fr)", rowGap: theme.space(1) },
      }}
    >
      {rows.map(([label, icon, links]) => (
        <div key={label} css={{ display: "contents" }} data-testid={`quickstart-summary-${label.toLowerCase()}`}>
          <dt css={{ paddingTop: 1 }}>
            <SummaryLabel>{label}</SummaryLabel>
          </dt>
          <dd css={{ margin: 0, display: "flex", flexWrap: "wrap", columnGap: theme.space(4), rowGap: theme.space(1), minWidth: 0 }}>
            {links.length === 0 ? (
              <Text css={{ color: theme.color.textMuted }}>None</Text>
            ) : links.map(({ name, to }) => (
              <ResourceLink key={name} to={to} mono icon={icon} state={backLinkState(location, "Quickstart")} css={{ fontSize: 13 }}>
                {name}
              </ResourceLink>
            ))}
          </dd>
        </div>
      ))}
    </dl>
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
          Tools come from the kagent tool server (<code>{toolServer()}</code>), an MCP server installed with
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
