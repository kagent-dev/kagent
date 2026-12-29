import { createContext, useContext, useId, useState, type ReactNode } from "react";
import { Alert, Button, Typography } from "antd";
import { useTheme, type Theme } from "@emotion/react";
import { ChevronRight, ScrollText, Wrench, type LucideIcon } from "lucide-react";
import { Link, useLocation } from "react-router-dom";
import {
  isCatalogReference,
  referenceLabel,
  useAgentTemplate,
  useAgentsAcrossNamespaces,
  useHarnesses,
  type Agent,
  type AgentTemplateSpec,
  type McpToolBinding,
  type SubAgentToolBinding,
} from "@/api";
import { groupMcpTools } from "./groupMcpTools";
import { ToolServerGroup } from "./ToolServerGroup";
import { linkInk } from "@/components/common/linkStyles";
import { ResourceLink } from "@/components/common/ResourceLink";
import { resourceIcons } from "@/components/common/resourceIcons";
import { buildPath, modelTo, paths } from "@/router/routes";
import { backLinkState } from "@/router/backLink";

const { Text } = Typography;

const KIND_ICONS: Record<string, LucideIcon> = {
  Harness: resourceIcons.harness,
  "Agent template": resourceIcons.template,
  "Agent template tool": resourceIcons.template,
  "Agent templates as tools": resourceIcons.agent,
  Model: resourceIcons.model,
  Instructions: ScrollText,
  Tools: Wrench,
};

const SUBAGENTS_DESCRIPTION = "Templates this agent uses as tools, each run inside this agent.";

/** Prompts longer than this start clamped, with a "Show all" toggle. */
const PROMPT_CLAMP_LINES = 3;
const PROMPT_CLAMP_CHARS = 240;

/** How deeply a node is nested, so neighbouring levels alternate surfaces. */
const NestLevel = createContext(0);

const RUNTIME_LABEL: Record<string, string> = {
  kagent: "kagent runtime",
  codex: "Codex runtime",
  claude: "Claude runtime",
  byo: "Custom image runtime",
};

/**
 * What an agent is made of, as a tree: the Harness that runs it, the template that
 * defines it, and the template's model, instructions, tools and sub-agents.
 */
export function AgentStructure({ agent }: { agent: Agent }) {
  const theme = useTheme();
  const location = useLocation();
  const { namespace } = agent;
  const { spec } = agent.resource;
  const templateName = spec.template.ref?.name;
  const inline = spec.template.inline;

  const template = useAgentTemplate(namespace, templateName);
  const harnesses = useHarnesses(namespace);
  const sameNamespaceAgents = useAgentsAcrossNamespaces(templateName ? [namespace] : undefined);

  const runtime = harnesses.data?.find((harness) => harness.name === spec.harnessRef.name)?.runtime;
  const sharedBy = templateName
    ? (sameNamespaceAgents.data ?? []).filter(
        (other) => other.resource.spec.template.ref?.name === templateName,
      ).length
    : 0;
  const templateSpec = inline ?? template.data?.resource.spec;

  return (
    <section
      aria-label="Agent structure"
      data-testid="agent-structure"
      css={{ display: "grid", minWidth: 0 }}
    >
      <StructureNode
        testId="structure-harness"
        kind="Harness"
        name={
          <ResourceLink
            mono
            to={buildPath(paths.harness, { namespace, name: spec.harnessRef.name })}
            state={backLinkState(location, "Agent")}
            tooltip="Open the Harness this agent runs on"
            data-testid="agent-structure-harness-link"
            css={{ fontSize: 12.5 }}
          >
            {`${namespace}/${spec.harnessRef.name}`}
          </ResourceLink>
        }
        description="Runs the agent. It owns the loop, tool calls and sandbox."
        badges={runtime ? <Pill tone="info">{RUNTIME_LABEL[runtime] ?? runtime}</Pill> : null}
      />
      <div
        aria-hidden
        css={{
          width: 2,
          height: theme.space(4),
          marginInlineStart: theme.space(7),
          background: theme.color.border,
        }}
      />
      <StructureNode
        testId="structure-template"
        kind="Agent template"
        name={
          templateName ? (
            <Link
              to={buildPath(paths.agentTemplateDetail, { namespace, name: templateName })}
              state={backLinkState(location, "Agent")}
              data-testid="agent-template-link"
              css={[monoCss(theme), linkInk(theme), focusRing(theme)]}
            >
              {`${namespace}/${templateName}`}
            </Link>
          ) : (
            <Text>Written into this agent</Text>
          )
        }
        description={
          templateName
            ? "Defines what the agent does. Agents built from it share these settings."
            : "Defines what the agent does. Only this agent uses it."
        }
        badges={
          inline ? (
            <Pill tone="accent" testId="agent-template-inline">Inline</Pill>
          ) : sharedBy > 1 ? (
            <Pill tone="info" testId="agent-template-shared">{`Shared by ${sharedBy} agents`}</Pill>
          ) : null
        }
      >
        <ChildList indent>
          {template.error ? (
            <Alert
              type="warning"
              showIcon
              data-testid="structure-template-error"
              title="Could not read this agent's template"
              description={template.error.message}
            />
          ) : templateSpec ? (
            <TemplateParts spec={templateSpec} namespace={namespace} />
          ) : (
            <TemplatePartsSkeleton />
          )}
        </ChildList>
      </StructureNode>
    </section>
  );
}

/**
 * The model, instructions, tools and templates-as-tools of one template, as child nodes.
 * The backend allows one level of templates as tools, so a `nested` template lists none.
 */
function TemplateParts({
  spec,
  namespace,
  nested = false,
}: {
  spec: AgentTemplateSpec;
  namespace: string;
  nested?: boolean;
}) {
  const theme = useTheme();
  const bindings = spec.tools ?? [];
  const servers = bindings.flatMap((binding) => (binding.mcp ? [binding.mcp] : []));
  const subAgents = bindings.flatMap((binding) => (binding.subAgent ? [binding.subAgent] : []));
  const model = referenceLabel(spec.modelConfig, namespace);
  const location = useLocation();

  return (
    <>
      <StructureNode
        child
        testId="structure-model"
        kind="Model"
        name={
          spec.modelConfig?.name ? (
            <ResourceLink
              mono
              to={isCatalogReference(spec.modelConfig)
                ? modelTo(spec.modelConfig, namespace)
                : buildPath(paths.modelEdit, {
                    namespace: spec.modelConfig.namespace || namespace,
                    name: spec.modelConfig.name,
                  })}
              state={backLinkState(location, "Agent")}
              tooltip={isCatalogReference(spec.modelConfig) ? "The catalog entry that serves this model." : "The ModelConfig that determines which LLM provider and model to use."}
              data-testid="agent-structure-model-link"
              css={{ fontSize: 12.5 }}
            >
              {model}
            </ResourceLink>
          ) : (
            <Muted>None</Muted>
          )
        }
        description="The language model that writes the answers."
      />

      {spec.systemPrompt ? (
        <StructureNode
          child
          testId="structure-instructions"
          kind="Instructions"
          name="System prompt"
          description="What the agent is told before every conversation."
        >
          <Prompt text={spec.systemPrompt} />
        </StructureNode>
      ) : (
        <StructureNode
          child
          testId="structure-instructions"
          kind="Instructions"
          name={
            spec.systemPromptFrom ? (
              <span>
                ConfigMap <Mono>{spec.systemPromptFrom.name}</Mono>, key{" "}
                <Mono>{spec.systemPromptFrom.key}</Mono>
              </span>
            ) : (
              <Muted>None</Muted>
            )
          }
          description={
            spec.systemPromptFrom
              ? "Read when the agent starts, so it is not shown here."
              : "What the agent is told before every conversation."
          }
        />
      )}

      {servers.length > 0 ? (
        <StructureNode
          child
          testId="structure-tools"
          kind="Tools"
          name={toolSummary(servers, namespace)}
          description="Actions the agent can take through MCP servers."
        >
          <div css={{ display: "grid", gap: theme.space(3) }}>
            {groupMcpTools(servers, namespace).map((group) => (
              <ToolServerGroup key={group.key} group={group} />
            ))}
          </div>
        </StructureNode>
      ) : (
        <StructureNode
          child
          testId="structure-tools"
          kind="Tools"
          name={<Muted>None</Muted>}
          description="This agent answers from the model alone."
        />
      )}

      {!nested && subAgents.length > 0 ? (
        <StructureNode
          child
          testId="structure-subagents"
          kind="Agent templates as tools"
          name={`${subAgents.length} ${subAgents.length === 1 ? "agent template" : "agent templates"}`}
          description={SUBAGENTS_DESCRIPTION}
          defaultOpen
        >
          <ChildList>
            {subAgents.map((subAgent) => (
              <SubAgentNode key={subAgent.name} subAgent={subAgent} namespace={namespace} />
            ))}
          </ChildList>
        </StructureNode>
      ) : null}
    </>
  );
}

function toolSummary(servers: readonly McpToolBinding[], namespace: string): string {
  const groups = groupMcpTools(servers, namespace);
  const serverText = `${groups.length} MCP ${groups.length === 1 ? "server" : "servers"}`;
  // A server with no tool list exposes everything it has, which is not countable here.
  if (groups.some((group) => group.rows.some((row) => row.kind !== "tool"))) return serverText;
  const tools = groups.reduce((total, group) => total + group.namedCount, 0);
  return `${serverText}, ${tools} ${tools === 1 ? "tool" : "tools"}`;
}

/** An agent template used as a tool, expanding in place and reading its template only once opened. */
function SubAgentNode({ subAgent, namespace }: { subAgent: SubAgentToolBinding; namespace: string }) {
  const theme = useTheme();
  const location = useLocation();
  const templateName = subAgent.templateRef.name;
  return (
    <StructureNode
      child
      testId={`structure-subagent-${subAgent.name}`}
      kind="Agent template tool"
      name={
        <span css={{ display: "inline-flex", flexWrap: "wrap", alignItems: "baseline", columnGap: theme.space(2) }}>
          <ResourceLink
            mono
            to={buildPath(paths.agentTemplateDetail, { namespace, name: templateName })}
            state={backLinkState(location, "Agent")}
            tooltip="Open this agent template"
            data-testid={`structure-subagent-${subAgent.name}-link`}
            css={{ fontSize: 12.5 }}
          >
            {subAgent.name}
          </ResourceLink>
          {templateName !== subAgent.name ? <Muted>{`template ${namespace}/${templateName}`}</Muted> : null}
        </span>
      }
      description={
        <span data-testid={`structure-subagent-${subAgent.name}-when`}>
          <span css={{ fontWeight: 600 }}>When to call it:</span> {subAgent.description}
        </span>
      }
    >
      <SubAgentBody subAgent={subAgent} namespace={namespace} />
    </StructureNode>
  );
}

function SubAgentBody({ subAgent, namespace }: { subAgent: SubAgentToolBinding; namespace: string }) {
  const template = useAgentTemplate(namespace, subAgent.templateRef.name);
  const spec = template.data?.resource.spec;

  return (
    <ChildList>
      {template.error ? (
        <Alert
          type="warning"
          showIcon
          data-testid="structure-subagent-error"
          title="Could not read this agent template"
          description={template.error.message}
        />
      ) : spec ? (
        <TemplateParts spec={spec} namespace={namespace} nested />
      ) : (
        <TemplatePartsSkeleton />
      )}
    </ChildList>
  );
}

/** A system prompt, clamped to a few lines when long. */
function Prompt({ text }: { text: string }) {
  const theme = useTheme();
  const [expanded, setExpanded] = useState(false);
  const long = text.split("\n").length > PROMPT_CLAMP_LINES || text.length > PROMPT_CLAMP_CHARS;
  const clamped = long && !expanded;

  return (
    <div css={{ display: "grid", gap: theme.space(2), minWidth: 0 }}>
      <p
        data-testid="structure-prompt"
        css={{
          margin: 0,
          whiteSpace: "pre-wrap",
          padding: `${theme.space(2.5)} ${theme.space(3)}`,
          border: `1px solid ${theme.color.border}`,
          borderRadius: theme.radius.md,
          background: theme.color.bgElevated,
          color: theme.color.text,
          fontFamily: theme.font.mono,
          fontSize: 12.5,
          overflowWrap: "anywhere",
          ...(clamped
            ? {
                display: "-webkit-box",
                WebkitLineClamp: PROMPT_CLAMP_LINES,
                WebkitBoxOrient: "vertical",
                overflow: "hidden",
              }
            : {}),
        }}
      >
        {text}
      </p>
      {long ? (
        <Button
          size="small"
          css={{ justifySelf: "start" }}
          aria-expanded={expanded}
          data-testid="structure-prompt-toggle"
          onClick={() => setExpanded((open) => !open)}
        >
          {expanded ? "Show less" : "Show all"}
        </Button>
      ) : null}
    </div>
  );
}

/** Placeholders the size of the three child nodes every template has, so the tree does not jump when the template lands. */
function TemplatePartsSkeleton() {
  const kinds: [string, string][] = [
    ["Model", "The language model that writes the answers."],
    ["Instructions", "What the agent is told before every conversation."],
    ["Tools", "Actions the agent can take through MCP servers."],
  ];
  return (
    <div data-testid="structure-loading" css={{ display: "contents" }}>
      {kinds.map(([kind, description]) => (
        <StructureNode
          key={kind}
          child
          kind={kind}
          name={<NamePlaceholder />}
          description={description}
        />
      ))}
    </div>
  );
}

/** A bar one text line tall, standing in for a node's name. */
function NamePlaceholder() {
  const theme = useTheme();
  return (
    <span css={{ display: "flex", alignItems: "center", height: "1.5em" }}>
      <span
        css={{
          width: 180,
          maxWidth: "100%",
          height: 12,
          borderRadius: theme.radius.sm,
          background: theme.color.border,
        }}
      />
    </span>
  );
}

/** The skeleton for the whole tree, before the Agent itself is read. */
export function AgentStructureSkeleton() {
  const theme = useTheme();
  const placeholder = <NamePlaceholder />;
  return (
    <div data-testid="agent-structure-loading" css={{ display: "grid", minWidth: 0 }}>
      <StructureNode
        kind="Harness"
        name={placeholder}
        description="Runs the agent. It owns the loop, tool calls and sandbox."
      />
      <div
        aria-hidden
        css={{
          width: 2,
          height: theme.space(4),
          marginInlineStart: theme.space(7),
          background: theme.color.border,
        }}
      />
      <StructureNode
        kind="Agent template"
        name={placeholder}
        description="Defines what the agent does. Agents built from it share these settings."
      >
        <ChildList indent>
          <TemplatePartsSkeleton />
        </ChildList>
      </StructureNode>
    </div>
  );
}

/**
 * One box in the tree. A `child` node with `children` has a button head that shows and
 * hides them, and draws connectors to its parent.
 */
function StructureNode({
  kind,
  name,
  description,
  badges,
  children,
  defaultOpen = false,
  child = false,
  testId,
}: {
  kind: string;
  name: ReactNode;
  description: ReactNode;
  badges?: ReactNode;
  children?: ReactNode;
  defaultOpen?: boolean;
  child?: boolean;
  testId?: string;
}) {
  const theme = useTheme();
  const level = useContext(NestLevel);
  const bodyId = useId();
  const nameId = useId();
  const kindId = useId();
  const [open, setOpen] = useState(defaultOpen);
  // A top-level node shows its children always (the template's parts); a child node toggles them.
  const expandable = child && children !== undefined;
  const padding = `${theme.space(3.5)} ${theme.space(4)}`;

  // The toggle button covers the whole head, so the name can hold a link without nesting it in the button.
  const KindIcon = KIND_ICONS[kind];
  const kindLabel = (
    <>
      {KindIcon ? <KindIcon size={13} aria-hidden css={{ flexShrink: 0 }} /> : null}
      {kind}
    </>
  );
  const kindCss = {
    display: "inline-flex",
    alignItems: "center",
    gap: theme.space(1.5),
    fontSize: 11,
    letterSpacing: 0.8,
    textTransform: "uppercase" as const,
    fontWeight: 600,
    color: theme.color.textMuted,
  };
  const layered = { position: "relative" as const, pointerEvents: "none" as const, "& a": { pointerEvents: "auto" as const } };
  const toggleCss = {
    justifySelf: "start",
    padding: 0,
    font: "inherit",
    ...kindCss,
    background: "none",
    border: 0,
    cursor: "pointer",
    "&::before": { content: '""', position: "absolute", inset: 0, borderRadius: theme.radius.md },
    "&:focus-visible": { outline: "none" },
  } as const;

  const head = (
    <>
      <span
        aria-hidden
        css={{
          width: 16,
          display: "inline-flex",
          paddingTop: 2,
          color: theme.color.textMuted,
          flexShrink: 0,
        }}
      >
        {expandable ? (
          <ChevronRight
            size={16}
            css={{
              transition: "transform 120ms",
              transform: open ? "rotate(90deg)" : undefined,
              "@media (prefers-reduced-motion: reduce)": { transition: "none" },
            }}
          />
        ) : null}
      </span>
      <span css={{ flex: "1 1 200px", minWidth: 0, display: "grid", gap: 2 }}>
        {expandable ? (
          <button
            type="button"
            aria-expanded={open}
            aria-controls={bodyId}
            id={kindId}
            aria-labelledby={`${kindId} ${nameId}`}
            data-testid={testId ? `${testId}-toggle` : undefined}
            onClick={() => setOpen((value) => !value)}
            css={toggleCss}
          >
            {kindLabel}
          </button>
        ) : (
          <span css={kindCss}>{kindLabel}</span>
        )}
        <span id={nameId} css={[layered, { fontWeight: 600, wordBreak: "break-word", color: theme.color.text }]}>
          {name}
        </span>
        <span css={[layered, { color: theme.color.textMuted, fontSize: 13 }]}>{description}</span>
      </span>
      {badges ? (
        <span
          css={{
            ...layered,
            display: "flex",
            flexWrap: "wrap",
            gap: theme.space(1.5),
            alignItems: "flex-start",
            marginInlineStart: "auto",
          }}
        >
          {badges}
        </span>
      ) : null}
    </>
  );

  const headCss = {
    display: "flex",
    flexWrap: "wrap" as const,
    alignItems: "flex-start",
    columnGap: theme.space(3),
    rowGap: theme.space(2),
    width: "100%",
    padding,
    textAlign: "left" as const,
    font: "inherit",
    color: "inherit",
    background: "none",
    border: 0,
    borderRadius: theme.radius.md,
  };

  return (
    <div
      data-testid={testId}
      data-open={expandable ? open : undefined}
      css={{
        position: "relative",
        minWidth: 0,
        border: `1px solid ${theme.color.border}`,
        borderRadius: theme.radius.md,
        background: level % 2 === 0 ? theme.color.bgElevated : theme.color.bg,
        // Connectors: a tick into each child, and a rail down to the next one that stops at the last.
        ...(child
          ? {
              "&::before, &::after": {
                content: '""',
                position: "absolute",
                background: theme.color.border,
              },
              "&::before": {
                insetInlineStart: -TICK - 1,
                top: TICK_TOP,
                width: TICK,
                height: 2,
              },
              "&::after": {
                insetInlineStart: -TICK - 1,
                top: `-${theme.space(2)}`,
                bottom: -1,
                width: 2,
              },
              "&:last-child::after": { bottom: "auto", height: `calc(${theme.space(2)} + ${TICK_TOP + 2}px)` },
            }
          : {}),
      }}
    >
      {expandable ? (
        <div
          css={[
            headCss,
            {
              position: "relative",
              cursor: "pointer",
              "&:hover": { background: `${theme.color.text}14` },
              "&:active": { background: `${theme.color.primary}33` },
              "&:has(button:focus-visible)": { outline: `2px solid ${theme.color.primaryText}`, outlineOffset: -2 },
            },
          ]}
        >
          {head}
        </div>
      ) : (
        <div css={headCss}>{head}</div>
      )}
      {children !== undefined && (!expandable || open) ? (
        <div
          id={bodyId}
          data-testid={testId ? `${testId}-body` : undefined}
          css={
            expandable
              ? {
                  padding: `0 ${theme.space(4)} ${theme.space(3.5)} ${theme.space(11)}`,
                  "@media (max-width: 720px)": { paddingInlineStart: theme.space(4) },
                }
              : undefined
          }
        >
          <NestLevel.Provider value={level + 1}>{children}</NestLevel.Provider>
        </div>
      ) : null}
    </div>
  );
}

/** Room on the left for the connectors each child node draws. */
function ChildList({
  children,
  indent = false,
}: {
  children: ReactNode;
  indent?: boolean;
}) {
  const theme = useTheme();
  return (
    <div
      css={{
        display: "grid",
        gap: theme.space(2),
        minWidth: 0,
        margin: indent ? `0 ${theme.space(4)} ${theme.space(4)} ${theme.space(5)}` : 0,
        paddingInlineStart: TICK,
      }}
    >
      {children}
    </div>
  );
}

const TICK = 14;
const TICK_TOP = 24;

type Tone = "info" | "warning" | "accent";

function Pill({ tone, testId, children }: { tone: Tone; testId?: string; children: ReactNode }) {
  const theme = useTheme();
  const colors = {
    info: [theme.color.infoBg, theme.color.infoBorder, theme.color.infoText],
    warning: [theme.color.warningBg, theme.color.warningBorder, theme.color.warningText],
    accent: [theme.color.accentBg, theme.color.accentBorder, theme.color.accentText],
  }[tone];
  return (
    <span
      data-testid={testId}
      css={{
        display: "inline-block",
        borderRadius: 999,
        padding: `0 ${theme.space(2.5)}`,
        fontSize: 12,
        lineHeight: "20px",
        fontWeight: 600,
        whiteSpace: "nowrap",
        background: colors[0],
        border: `1px solid ${colors[1]}`,
        color: colors[2],
      }}
    >
      {children}
    </span>
  );
}

function Mono({ children }: { children: ReactNode }) {
  const theme = useTheme();
  return <span css={monoCss(theme)}>{children}</span>;
}

function Muted({ children }: { children: ReactNode }) {
  const theme = useTheme();
  return <span css={{ color: theme.color.textMuted, fontWeight: 400 }}>{children}</span>;
}

function monoCss(theme: Theme) {
  return { fontFamily: theme.font.mono, fontSize: 12.5 };
}

function focusRing(theme: Theme) {
  return {
    "&:focus-visible": {
      outline: `2px solid ${theme.color.primaryText}`,
      outlineOffset: -2,
    },
  };
}
