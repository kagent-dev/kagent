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
import { HarnessForm } from "@/components/harness-form/HarnessForm";
import { HarnessIntro } from "@/components/harness-form/HarnessFields";
import { ModelForm } from "@/components/model-form/ModelForm";
import { DOCS_URL } from "@/components/Structure/navItems";
import { PageFrame } from "@/components/Structure/PageFrame";
import { paths } from "@/router/routes";
import { useTheme, type Theme } from "@emotion/react";
import { Alert, Button, Form, Modal, Select, Skeleton, Space, Steps, Tooltip, Typography } from "antd";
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
  MessageSquareText,
  Plus,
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
import { HarnessPicker, type HarnessMode } from "./quickstart/HarnessPicker";
import {
  CreateIcon,
  GroupedItemList,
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

/** The chart's harness, templates and agents, and any the reader makes, created step by step. */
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
  // Each step has one create form, in a modal. Closing it keeps the draft; a step change or a create clears it.
  const [formOpen, setFormOpen] = useState(false);
  const [formKey, setFormKey] = useState(0);
  const [formDirty, setFormDirty] = useState(false);
  // A move away from a step with a half-filled form waits here for the reader to discard it.
  const [pendingLeave, setPendingLeave] = useState<() => void>();
  useEffect(() => {
    if (shownStep.current === step) return;
    shownStep.current = step;
    setFormOpen(false);
    setFormDirty(false);
    setPendingLeave(undefined);
    toast.dismiss(CREATE_TOAST);
    headingRef.current?.focus();
  }, [step]);
  const leaveStep = (action: () => void) => (formDirty ? setPendingLeave(() => action) : action());
  const onFormDirty = useCallback((dirty: boolean) => setFormDirty(dirty), []);

  // Banners the user closed on the Templates step; they come back on reload.
  const [dismissed, setDismissed] = useState<Record<string, boolean>>({});
  const dismiss = (key: string) => setDismissed((prev) => ({ ...prev, [key]: true }));
  const [chosen, setChosen] = useState<Record<string, boolean>>({});
  const [outcomes, setOutcomes] = useState<Record<string, CreateOutcome>>({});
  const [busy, setBusy] = useState<string[]>([]);
  const [inFlight, setInFlight] = useState<Item[]>([]);
  const [harnessUseExisting, setHarnessUseExisting] = useState<boolean>();
  // What the step forms made this visit, listed above the chart's resources, newest first.
  const [customHarnesses, setCustomHarnesses] = useState<string[]>([]);
  const [customModels, setCustomModels] = useState<string[]>([]);
  const [customTemplates, setCustomTemplates] = useState<string[]>([]);
  const [customAgents, setCustomAgents] = useState<{ name: string; template: string }[]>([]);
  // Rows a form just made read "Creating" until their list is read again.
  const [refreshing, setRefreshing] = useState<string[]>([]);
  const [detailsId, setDetailsId] = useState<string>();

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
  const model = pickedModel
    ?? (modelsDenied || modelNames.includes(DEFAULT_MODEL_CONFIG) ? DEFAULT_MODEL_CONFIG : modelNames[0]);
  const modelChosen = model !== undefined && !modelsFailed;
  // Templates the wizard would make that are already there on another model; it does not edit them.
  const otherModelTemplates = (templates.data ?? []).filter(
    (row) =>
      (row.name === PLATFORM_AGENT || SPECIALISTS.some((entry) => templateName(entry) === row.name))
      && row.modelConfigRef !== toRef(NS, model ?? ""),
  );

  async function createModel(payload: CreateModelConfigRequest) {
    await apiClient.models.create(payload);
    const name = parseRef(payload.ref).name;
    setCustomModels((previous) => prepend(previous, name));
    formCreated(`model:${name}`, invalidateModels);
    setPickedModel(name);
  }
  const modelItems: Item[] = customModels.map((name) => ({
    id: `model:${name}`,
    step: "model",
    title: name,
    description: (models.data ?? []).find((row) => parseRef(row.ref).name === name)?.spec.model ?? CREATED_HERE,
    status: itemStatus(outcomes[`model:${name}`], modelNames.includes(name)),
    preselected: false,
    create: async () => {},
  }));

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
  // A reader who skips creating kagent-default while others exist gets one of those.
  const harness = harnessMode === "new" && (isPresent(harnessItem.status) || otherHarnesses.length === 0)
    ? QUICKSTART_HARNESS
    : listedHarness ?? (harnessListed ? QUICKSTART_HARNESS : otherHarnesses[0]?.name ?? QUICKSTART_HARNESS);
  const harnessItems: Item[] = customHarnesses.map((name) => {
    const row = harnessRows.find((entry) => entry.name === name);
    return {
      id: `harness:${name}`,
      step: "harness",
      title: name,
      description: row ? `Uses the ${row.runtime} runtime.` : CREATED_HERE,
      status: itemStatus(outcomes[`harness:${name}`], Boolean(row)),
      preselected: false,
      create: async () => {},
    };
  });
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
      preselected: false,
      details: row ? () => ({ kind: "template", name, spec: row.resource.spec, draft: draftFromTemplate(row) }) : undefined,
      create: async () => {},
    };
  });
  const templateItems = [...specialistItems, ...customTemplateItems];

  const harnessPresent = harness === QUICKSTART_HARNESS ? isPresent(harnessItem.status) : true;
  const presentSpecialists = SPECIALISTS.filter((_, index) => isPresent(specialistItems[index].status));
  // Specialists whose template is there or could be made; one that is missing blocks its agent and says why.
  const offeredSpecialists = SPECIALISTS.filter((_, index) => specialistItems[index].status.kind !== "unavailable");
  const agentBlock = harnessPresent ? undefined : "Agents need the kagent-default harness. Create it in the Harness step.";
  const templateMissing = (template: string) =>
    `Needs the ${template} template. Create it in the Templates step.`;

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
      preselected: false,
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
        agentBlock ?? (platformReady ? undefined : "Needs at least one specialist template. Create one in the Templates step."),
      ),
      preselected: platformReady,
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
        agentBlock ?? (presentSpecialists.includes(specialist) ? undefined : templateMissing(template)),
      ),
      preselected: false,
      details: agentDetails(name, template),
      create: () =>
        apiClient.agentBuildingBlocks.createAgent({
          namespace: NS,
          name,
          resource: quickstartAgent(name, template, harness),
        }),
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
  const shownTemplateItems = [
    ...customTemplateItems,
    ...(catalog ? specialistItems : specialistItems.filter((item) => isPresent(item.status))),
  ];
  // Nothing left to create, so the button goes rather than staying disabled. Failures keep it, to retry.
  const hideCreate =
    (current?.key === "harness" && !isPending(harnessItem.status)) ||
    (current?.key === "templates" && (!catalog || specialistItems.every((item) => !isPending(item.status))));
  const skillsBlock = current?.key === "templates" && !catalog && !templateItems.some((item) => isPresent(item.status));
  const working = busy.length > 0;
  // While a create runs, the button keeps the batch it started with, so its label does not count down.
  const toCreate = working ? inFlight : (current?.items.filter((item) => isChosen(item) && isPending(item.status)) ?? []);
  // A step whose kind already has one can be skipped with picks left uncreated; the later steps adapt.
  const kindExists =
    (current?.key === "harness" && (harnessRows.length > 0 || isPresent(harnessItem.status))) ||
    (current?.key === "templates" && ((templates.data?.length ?? 0) > 0 || templateItems.some((item) => isPresent(item.status))));
  const createBlocksNext = working || (toCreate.length > 0 && !kindExists);
  const toggle = (id: string, value: boolean) => setChosen((prev) => ({ ...prev, [id]: value }));
  const selectAll = (items: Item[], value: boolean) =>
    setChosen((prev) => ({ ...prev, ...Object.fromEntries(items.map((item) => [item.id, value])) }));

  // The finished view lists the agents by name, so a reload still shows each one's readiness.
  // The router applies URL changes as a transition, after the rows' outcomes render. Local state shows the
  // finished view in the same render as the outcomes, and the URL takes over once it lands.
  const [finished, setFinished] = useState<string[]>();
  const urlDone = (params.get("done") ?? "").split(",").filter(Boolean);
  if (finished && urlDone.length > 0) setFinished(undefined);
  const doneNames = current?.key === "agents" ? (urlDone.length > 0 ? urlDone : finished ?? []) : [];
  const showDone = doneNames.length > 0;
  // No template anywhere for an agent to use, so the step can only send the reader back.
  const noTemplates = current?.key === "agents" && customAgents.length === 0
    && (templates.data?.length ?? 0) === 0 && !templateItems.some((item) => isPresent(item.status));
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
  // The Create button that was focused is gone once the finished view shows, so focus moves to its heading.
  const shownDone = useRef(showDone);
  useEffect(() => {
    if (shownDone.current === showDone) return;
    shownDone.current = showDone;
    if (showDone) headingRef.current?.focus();
  }, [showDone]);
  const { mutate } = useSWRConfig();
  const allItems = [...templateItems, ...agentItems];
  const details = allItems.find((item) => item.id === detailsId)?.details?.();

  // The new-agent form starts on a template that is there and on the harness from the Harness step.
  const startTemplate = templateListed(PLATFORM_AGENT)
    ? PLATFORM_AGENT
    : [...presentSpecialists.map(templateName), ...customTemplates.filter(templateListed)][0];

  async function create(items: Item[]): Promise<boolean> {
    setBusy(items.map((item) => item.id));
    setInFlight(items);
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

  async function createAndFinish() {
    const batch = toCreate;
    // An agent deleted and made again here would otherwise show its old status first in the finished view.
    for (const item of batch) void mutate(["agents.get", NS, item.title], undefined, { revalidate: false });
    if (batch.length > 0 && !(await create(batch))) return;
    // A failure keeps the reader here to see it; a clean run shows every agent and its readiness.
    const names = agentItems.filter((item) => batch.includes(item) || isPresent(item.status)).map((item) => item.title);
    doneBounded.current = false;
    setDoneMinHeight(headingRef.current?.closest("section")?.getBoundingClientRect().height);
    setFinished(names);
    updateParams("done", names.join(","), false);
  }

  const stepOutcomes = (key: StepKey) =>
    steps.find((entry) => entry.key === key)!.items.flatMap((item) => (outcomes[item.id] ? [outcomes[item.id]] : []));

  const position = `Step ${step + 1} of ${steps.length}`;
  const harnessCreate = (
    <ItemList
      items={[harnessItem]}
      isChosen={isChosen}
      busy={busy}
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

  const rowBusy = [...busy, ...refreshing];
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
          setHarnessUseExisting(true);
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
        initial={{ ...emptyDraft(NS), modelConfig: model ? { name: model } : undefined }}
        namespaceLocked
        onCreated={({ name }) => {
          setCustomTemplates((previous) => prepend(previous, name));
          formCreated(`template:${name}`, invalidateTemplates);
        }}
        cancel={{ onClick: closeForm }}
        onDirtyChange={onFormDirty}
      />
    </div>
  ) : (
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
                ? "Create a harness"
                : harnessItem.status.kind === "exists" ? "Choose a harness" : "Choose or create a harness"}
              help="A harness decides how and where an agent runs."
              busy={working}
            >
              <SelectionBar
                items={[]}
                isChosen={isChosen}
                onSelect={selectAll}
                createLabel="New harness"
                createTestId="quickstart-new-harness-open"
                onCreate={openForm}
              />
              {harnessItems.length > 0 ? (
                <ItemList items={harnessItems} isChosen={isChosen} busy={rowBusy} onToggle={toggle} />
              ) : null}
              {showHarnessPicker ? (
                <HarnessPicker
                  harnesses={harnessRows}
                  mode={harnessMode}
                  canCreate={harnessItem.status.kind !== "exists"}
                  value={harness}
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
                  <SelectionBar
                    items={[]}
                    isChosen={isChosen}
                    onSelect={selectAll}
                    createLabel="New model"
                    createTestId="quickstart-new-model-open"
                    onCreate={openForm}
                  />
                  {modelItems.length > 0 ? (
                    <ItemList items={modelItems} isChosen={isChosen} busy={rowBusy} onToggle={toggle} />
                  ) : null}
                  {modelNames.length > 0 ? (
                    <Form layout="vertical" css={{ maxWidth: 480, ".ant-form-item": { marginBottom: 0 } }}>
                      <Form.Item label="Use model" htmlFor="quickstart-model-select">
                        <Select
                          id="quickstart-model-select"
                          data-testid="quickstart-model-select"
                          placeholder="Select a model"
                          value={model}
                          transitionName=""
                          options={modelNames.map((name) => ({ value: name, label: name }))}
                          onChange={(next: string) => setPickedModel(next)}
                          css={{ fontFamily: theme.font.mono }}
                        />
                      </Form.Item>
                    </Form>
                  ) : (
                    <Alert type="info" showIcon data-testid="quickstart-no-models" title="There are no models yet. Create one to continue." />
                  )}
                </>
              )}
            </StepPanel>
          ) : current?.key === "templates" ? (
            <StepPanel
              headingRef={headingRef}
              position={position}
              testId="quickstart-step-templates"
              icon={LayoutTemplate}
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
                          These templates need the built-in skills to proceed with the Quickstart wizard. To enable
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
                    onSelect={selectAll}
                    createLabel="New agent template"
                    createTestId="quickstart-new-template-open"
                    onCreate={openForm}
                  />
                  {shownTemplateItems.length > 0 ? (
                    <GroupedItemList items={shownTemplateItems} isChosen={isChosen} busy={rowBusy} onToggle={toggle} onDetails={(item) => setDetailsId(item.id)} />
                  ) : null}
                  {working ? null : <Results outcomes={stepOutcomes("templates")} />}
            </StepPanel>
          ) : showDone ? (
            <StepPanel
              headingRef={headingRef}
              position={position}
              testId="quickstart-step-done"
              icon={CircleCheck}
              title="Your agents"
              help="Each agent takes a moment to start. You can chat once it's ready."
              minHeight={doneMinHeight}
            >
              <DoneList namespace={NS} names={doneNames} />
            </StepPanel>
          ) : (
            <StepPanel
              headingRef={headingRef}
              position={position}
              testId="quickstart-step-agents"
              icon={Bot}
              title="Create agents"
              help="Create just the platform agent. It hands questions to the specialist templates as tools."
              busy={working}
            >
              {noTemplates ? (
                <NoTemplates onGo={() => leaveStep(() => setStep(STEP_KEYS.indexOf("templates")))} />
              ) : (
                <>
                  {agentItems.length > 0 && !harnessPresent ? (
                    <Alert type="warning" showIcon data-testid="quickstart-no-harness" title={agentBlock} />
                  ) : null}
                  <SelectionBar
                    items={agentItems}
                    isChosen={isChosen}
                    onSelect={selectAll}
                    createLabel="New agent"
                    createTestId="quickstart-new-agent-open"
                    onCreate={openForm}
                  />
                  <GroupedItemList first={PLATFORM_AGENT} items={agentItems} isChosen={isChosen} busy={rowBusy} onToggle={toggle} onDetails={(item) => setDetailsId(item.id)} />
                  {working ? null : <Results outcomes={stepOutcomes("agents")} />}
                </>
              )}
            </StepPanel>
          )}

          {loaded && !failed ? (
            <div css={{ display: "flex", flexWrap: "wrap", gap: theme.space(2), justifyContent: "space-between" }}>
              <Button
                icon={<ArrowLeft size={14} aria-hidden />}
                data-testid="quickstart-previous"
                disabled={step === 0}
                // Inert rather than disabled while creating, so a fast create shows no greyed-out frame.
                inert={working}
                onClick={() => {
                  if (!showDone) return leaveStep(() => setStep(step - 1));
                  setDoneMinHeight(undefined);
                  updateParams("done", undefined, false);
                }}
              >
                Back
              </Button>
              <Space size={8} wrap>
                {showDone ? (
                  <Button
                    type="primary"
                    icon={<Bot size={14} aria-hidden />}
                    data-testid="quickstart-close"
                    onClick={() => {
                      toast.dismiss(CREATE_TOAST);
                      toast("Completed kagent quickstart!", { icon: "🎉", id: "quickstart-complete" });
                      void navigate(`${paths.agents}?tab=agents`);
                    }}
                  >
                    Close Quickstart
                  </Button>
                ) : current?.key === "agents" && !noTemplates ? (
                  <Button
                    type="primary"
                    icon={toCreate.length > 0 ? <Plus size={14} aria-hidden /> : <ArrowRight size={14} aria-hidden />}
                    iconPlacement={toCreate.length > 0 ? "start" : "end"}
                    data-testid="quickstart-create"
                    loading={working}
                    disabled={toCreate.length === 0 && !agentItems.some((item) => isPresent(item.status))}
                    onClick={() => leaveStep(() => void createAndFinish())}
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
                        : createBlocksNext ? `Create ${current.key} to proceed` : null}
                  >
                    <Button
                      icon={<ArrowRight size={14} aria-hidden />}
                      iconPlacement="end"
                      data-testid="quickstart-next"
                      disabled={createBlocksNext || modelBlocksNext || skillsBlock}
                      onClick={() => leaveStep(() => setStep(step + 1))}
                    >
                      Next
                    </Button>
                  </Tooltip>
                ) : null}
              </Space>
            </div>
          ) : null}

          {showDone ? (
            <Summary
              rows={[
                ["Harness", [harness]],
                ["Model", [model ?? DEFAULT_MODEL_CONFIG]],
                ["Templates", summaryTemplates],
                ["Agents", doneNames],
              ]}
            />
          ) : null}
        </div>
        <DetailsModal details={details} onClose={() => setDetailsId(undefined)} />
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

// The chart's example agent needs harnesses, which are off by default, so the command turns it off.
const ENABLE_EXAMPLES_COMMAND =
  "helm upgrade kagent oci://ghcr.io/kagent-dev/kagent/helm/kagent -n kagent --reuse-values --set examples.enabled=true --set examples.platformAgent.enabled=false";

const STEP_KEYS: StepKey[] = ["harness", "model", "templates", "agents"];
const CREATE_TOAST = "quickstart-create";
const FORM_NOUN: Record<StepKey, string> = { harness: "harness", model: "model", templates: "agent template", agents: "agent" };
const CREATED_HERE = "Created in this step.";
/** How much taller than its content the finished view may stay, so the buttons hold still on a small swap. */
const DONE_SLACK = 48;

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
          border: `1px solid ${theme.color.accentBorder}`,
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

/** What the finished Quickstart set up, one row per kind, each name in mono. */
function Summary({ rows }: { rows: [string, string[]][] }) {
  const theme = useTheme();
  return (
    <Panel testId="quickstart-summary">
      <Title level={5} css={{ margin: 0 }}>Your setup</Title>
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
        {rows.map(([label, names]) => (
          <div key={label} css={{ display: "contents" }} data-testid={`quickstart-summary-${label.toLowerCase()}`}>
            <dt css={{ color: theme.color.textMuted, fontSize: 12, fontWeight: 600, letterSpacing: "0.04em", textTransform: "uppercase", paddingTop: 3 }}>
              {label}
            </dt>
            <dd css={{ margin: 0, display: "flex", flexWrap: "wrap", gap: theme.space(2), minWidth: 0 }}>
              {names.map((name) => (
                <code
                  key={name}
                  css={{
                    fontFamily: theme.font.mono,
                    fontSize: 13,
                    padding: "2px 8px",
                    borderRadius: theme.radius.sm,
                    border: `1px solid ${theme.color.border}`,
                    background: theme.color.bg,
                    overflowWrap: "anywhere",
                  }}
                >
                  {name}
                </code>
              ))}
            </dd>
          </div>
        ))}
      </dl>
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
