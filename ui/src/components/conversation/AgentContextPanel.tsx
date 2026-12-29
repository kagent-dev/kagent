import { useMemo, useState } from "react";
import { referenceLabel } from "@/api/domain/agentTemplates";
import { Alert, Button, Skeleton, Tooltip, Typography } from "antd";
import { useTheme, type Theme } from "@emotion/react";
import { ChevronsDownUp, ChevronsUpDown, ExternalLink, FileText, Info, Share2 } from "lucide-react";
import { useLocation, type To } from "react-router-dom";
import {
  bindingGroupKind,
  groupToolsByServer,
  indexToolServers,
  type ServerToolGroup,
} from "@/api/domain/templateToolCount";
import { conversationHeading } from "@/components/agent-instances/instanceLabels";
import { agentPageUrl } from "@/components/agent/agentUrl";
import { useAgent, useAgentTemplate, useMcpServers, bareName, type AgentInstance, type ObjectReference } from "@/api";
import type { SubAgentToolBinding } from "@/api/domain/agentTemplates";
import { ResourceLink } from "@/components/common/ResourceLink";
import { ClampedText, ToolList } from "@/components/mcp/ToolList";
import { ServerToolGroup as ServerToolGroupCard } from "@/components/mcp/ServerToolGroup";
import { iconControlStyles } from "@/components/agent/controlStyles";
import { softWrap } from "./softWrap";
import { resourceIcons } from "@/components/common/resourceIcons";
import { buildPath, mcpServerTo, modelTo, paths } from "@/router/routes";
import { backLinkState, type BackLinkState } from "@/router/backLink";

const { Text, Paragraph } = Typography;

// region Styles

// Model, three rows of tools and a clamped prompt: the tallest of the live agents measured.
const DETAILS_MIN_HEIGHT = 328;
// The conversation card's content once loaded (name, ID, revision, two buttons), so it loads in place.
const CONVERSATION_MIN_HEIGHT = 137;

const HARNESS_DOCS_URL = "https://kagent.dev/docs/kagent/latest/agents/agent-harness";

/** A small docs link at the end of a card's label row. `&&` outranks antd's link styles. */
const docsLink = (theme: Theme) =>
  ({
    "&&": {
      display: "inline-flex",
      alignItems: "center",
      gap: 4,
      marginInlineStart: "auto",
      fontSize: 11,
      color: theme.color.textMuted,
      textDecoration: "underline",
      textDecorationColor: "transparent",
      textUnderlineOffset: 3,
      transition: "none",
    },
    "&&:hover": { color: theme.color.text, textDecorationColor: `${theme.color.text}80` },
    "&&:active": { color: theme.color.text, textDecorationColor: "currentColor" },
    "&&:focus-visible": { outline: `2px solid ${theme.color.textMuted}`, outlineOffset: 2, borderRadius: 2 },
  }) as const;

/** The list under a server or of sub-agents: unstyled, one row per entry. */
const toolList = (theme: Theme) =>
  ({ listStyle: "none", margin: 0, padding: 0, display: "grid", gap: theme.space(2) }) as const;

const hintIcon = (theme: Theme) =>
  ({
    color: theme.color.textMuted,
    cursor: "help",
    flexShrink: 0,
    borderRadius: 999,
    transition: "color 120ms ease",
    "&:hover, &:active": { color: theme.color.text },
    "&:focus-visible": { outline: `2px solid ${theme.color.textMuted}`, outlineOffset: 2 },
  }) as const;

// region Component

/** What this agent is, beside the conversation: one card per section. */
export function AgentContextPanel({
  instance,
  autoTitle,
  agentRef,
  onShowDetails,
  onShare,
  conversationPending,
}: {
  /** A conversation, when there is one open. */
  instance?: AgentInstance;
  /** The title derived from its first message, as the rail shows it. */
  autoTitle?: string;
  /** The agent itself, for surfaces with no conversation open. */
  agentRef?: { namespace: string; name?: string };
  /** Opens the conversation details modal. */
  onShowDetails?: () => void;
  /** Opens the share conversation modal. */
  onShare?: () => void;
  /** A conversation is open but still loading: its card holds a skeleton. */
  conversationPending?: boolean;
}) {
  const theme = useTheme();
  const location = useLocation();

  const namespace = instance?.agent?.split("/")[0] ?? agentRef?.namespace ?? "";
  const name = instance?.agent ? bareName(instance.agent) : agentRef?.name;
  const definition = useAgent(namespace, name);
  const templateName = definition.data?.resource.spec.template.ref?.name;
  const template = useAgentTemplate(namespace, templateName);
  const templateNamespace = namespace;
  const harnessRef = definition.data?.resource.spec.harnessRef.name;
  const spec = definition.data?.resource.spec.template.inline ?? template.data?.resource.spec;
  const error = definition.error ?? template.error;
  const loading = definition.isLoading || template.isLoading;
  const tools = spec?.tools ?? [];
  const subAgents = tools.flatMap((binding) => (binding.subAgent ? [binding.subAgent] : []));
  const mcpServers = useMcpServers();
  const serversByRef = useMemo(() => indexToolServers(mcpServers.data ?? []), [mcpServers.data]);
  const serverGroups = groupToolsByServer(tools, serversByRef, templateNamespace);
  // Every server starts collapsed; the card's "Expand all" opens them together.
  const [openServers, setOpenServers] = useState<ReadonlySet<string>>(() => new Set());
  const allServersOpen = serverGroups.length > 0 && serverGroups.every((group) => openServers.has(serverGroupKey(group)));
  const inConversation = Boolean(instance) || Boolean(conversationPending);
  const back = backLinkState(location, inConversation ? "Conversation" : "Agent");
  const linkCss = { justifySelf: "start", fontSize: 12 } as const;
  const agentTo = agentPageUrl({ namespace, name });
  const refPath = (path: string, ref: ObjectReference) =>
    buildPath(path, { namespace: ref.namespace || templateNamespace, name: ref.name });
  const serverTo = (ref: ObjectReference) =>
    mcpServerTo({ namespace: ref.namespace || templateNamespace, name: ref.name, groupKind: bindingGroupKind(ref) });

  return (
    <div
      data-testid="conversation-agent-context"
      css={{
        display: "grid",
        gap: theme.space(2.5),
        alignContent: "start",
        paddingInlineEnd: theme.space(2.5),
        paddingBlockEnd: theme.space(2.5),
      }}
    >
      <Field
        label="Agent"
        hint={
          inConversation
            ? "The Agent this conversation is with: its AgentTemplate says what it does, its Harness how it runs."
            : "This Agent: its AgentTemplate says what it does, its Harness how it runs."
        }
      >
        {agentTo ? (
          <ResourceLink
            mono
            css={linkCss}
            to={agentTo}
            state={back}
            icon={resourceIcons.agent}
            tooltip="Open this agent"
            data-testid="conversation-agent-context-agent"
          >
            {`${namespace}/${name}`}
          </ResourceLink>
        ) : (
          <Text css={{ color: theme.color.textMuted, fontSize: 12 }}>Not reported</Text>
        )}
      </Field>

      <Field
        label="Harness"
        hint="How this agent runs: the engine behind it (the built-in kagent engine, Codex or Claude) and the platform's runtime settings."
        hintLink={{ label: "Read about harnesses", href: HARNESS_DOCS_URL }}
      >
        {harnessRef && namespace ? (
          <ResourceLink
            mono
            css={linkCss}
            to={buildPath(paths.harness, { namespace, name: harnessRef })}
            state={back}
            icon={resourceIcons.harness}
            tooltip="Open the Harness this agent runs on"
            data-testid="conversation-agent-context-harness"
          >
            {`${namespace}/${harnessRef}`}
          </ResourceLink>
        ) : (
          <Text data-testid="conversation-agent-context-harness" css={{ color: theme.color.textMuted, fontSize: 12 }}>
            Not reported
          </Text>
        )}
      </Field>

      <Field
        label="Template"
        hint={
          definition.data?.resource.spec.template.inline
            ? "This agent has no AgentTemplate: the model, tools and instructions below are written into the agent itself."
            : "The AgentTemplate that sets the model, tools and instructions below."
        }
      >
        {templateName && templateNamespace ? (
          <ResourceLink
            mono
            css={linkCss}
            to={buildPath(paths.agentTemplateDetail, { namespace: templateNamespace, name: templateName })}
            state={back}
            icon={resourceIcons.template}
            tooltip="Open the AgentTemplate this agent is built from"
            data-testid="conversation-agent-context-template"
          >
            {`${templateNamespace}/${templateName}`}
          </ResourceLink>
        ) : (
          <Text css={{ color: theme.color.textMuted, fontSize: 12 }}>
            {definition.data?.resource.spec.template.inline
              ? "None. The agent defines its own model, tools and instructions."
              : "Not reported"}
          </Text>
        )}
      </Field>

      {/* The skeleton holds a typical template's height; the loaded cards take only what they need. */}
      {loading ? (
        <Skeleton
          active
          paragraph={{ rows: 7 }}
          data-testid="conversation-agent-context-loading"
          css={{ minHeight: DETAILS_MIN_HEIGHT }}
        />
      ) : error ? (
        <Alert
          type="warning"
          showIcon
          data-testid="conversation-agent-context-error"
          title="Could not read this agent's template"
          description={error.message}
        />
      ) : spec ? (
        <div
          data-testid="conversation-agent-context-spec"
          css={{ display: "grid", gap: theme.space(2.5) }}
        >
          <Field label="Model" hint="The ModelConfig or catalog entry that determines which LLM provider and model to use.">
            {spec.modelConfig?.name ? (
              <ResourceLink
                mono
                css={linkCss}
                to={modelTo(spec.modelConfig, templateNamespace)}
                state={back}
                icon={resourceIcons.model}
                data-testid="conversation-agent-context-model"
              >
                {referenceLabel(spec.modelConfig, templateNamespace)}
              </ResourceLink>
            ) : (
              <Text css={{ fontFamily: theme.font.mono, fontSize: 12 }}>—</Text>
            )}
          </Field>

          <Field
            label="Tools"
            hint="Tools from MCP servers and referenced agent-templates that this agent can call."
            action={
              serverGroups.length > 1 ? (
                <Button
                  type="text"
                  size="small"
                  icon={allServersOpen ? <ChevronsDownUp size={14} aria-hidden /> : <ChevronsUpDown size={14} aria-hidden />}
                  onClick={() => setOpenServers(allServersOpen ? new Set() : new Set(serverGroups.map(serverGroupKey)))}
                  data-testid="conversation-agent-context-servers-toggle-all"
                  css={{ ...iconControlStyles(theme), fontSize: 12, height: 20, paddingInline: theme.space(1), marginBlock: -2 }}
                >
                  {allServersOpen ? "Collapse all" : "Expand all"}
                </Button>
              ) : null
            }
          >
            {tools.length === 0 ? (
              <Text css={{ color: theme.color.textMuted, fontSize: 12 }}>None — this agent answers from the model alone.</Text>
            ) : (
              <div css={{ display: "grid", gap: theme.space(2) }}>
                {serverGroups.map((group) => (
                  <ServerTools
                    key={serverGroupKey(group)}
                    group={group}
                    open={openServers.has(serverGroupKey(group))}
                    onToggle={() => setOpenServers((current) => toggled(current, serverGroupKey(group)))}
                    to={serverTo(group.server)}
                    back={back}
                  />
                ))}
                {subAgents.length ? (
                  <ul
                    data-testid="conversation-agent-context-subagents"
                    css={{
                      ...toolList(theme),
                      gap: theme.space(3),
                      ...(serverGroups.length ? { borderTop: `1px solid ${theme.color.border}`, paddingTop: theme.space(2) } : {}),
                    }}
                  >
                    {subAgents.map((subAgent, index) => (
                      <SubAgentRow
                        key={`${index}-${subAgent.name}`}
                        subAgent={subAgent}
                        templateTo={refPath(paths.agentTemplateDetail, subAgent.templateRef)}
                        templateNamespace={templateNamespace}
                        back={back}
                      />
                    ))}
                  </ul>
                ) : null}
              </div>
            )}
          </Field>

          {spec.systemPrompt ? (
            <Field label="Instructions" hint="The system prompt the agent starts every conversation with.">
              <Paragraph
                data-testid="conversation-agent-context-prompt"
                css={{ "&&": { margin: 0 }, fontSize: 12, color: theme.color.textMuted, whiteSpace: "pre-wrap" }}
                ellipsis={{ rows: 8, expandable: true, symbol: "more" }}
              >
                {softWrap(spec.systemPrompt)}
              </Paragraph>
            </Field>
          ) : spec.systemPromptFrom ? (
            <Field label="Instructions" hint="The system prompt the agent starts every conversation with.">
              <Text css={{ fontSize: 12, color: theme.color.textMuted }}>
                Read at runtime from the {spec.systemPromptFrom.name} ConfigMap, key {spec.systemPromptFrom.key}.
              </Text>
            </Field>
          ) : null}
        </div>
      ) : null}
      {!instance && conversationPending ? (
        <Field label="Conversation" hint="This conversation's name, ID and prepared revision.">
          <div data-testid="conversation-agent-context-session-loading" css={{ minHeight: CONVERSATION_MIN_HEIGHT }}>
            <Skeleton active title={false} paragraph={{ rows: 3 }} />
          </div>
        </Field>
      ) : null}
      {instance ? (
        <Field label="Conversation" hint="This conversation's name, ID and prepared revision.">
          <Text
            data-testid="conversation-agent-context-session-name"
            ellipsis={{ tooltip: conversationHeading(instance, autoTitle) }}
            css={{ fontSize: 12, fontWeight: 600, color: theme.color.text, minWidth: 0 }}
          >
            {conversationHeading(instance, autoTitle)}
          </Text>
          <span css={{ display: "flex", alignItems: "baseline", gap: theme.space(2), minWidth: 0 }}>
            <Text css={{ fontSize: 11, color: theme.color.textMuted, flexShrink: 0 }}>ID</Text>
            <Text
              data-testid="conversation-agent-context-session"
              copyable={{ text: instance.id, tooltips: ["Copy conversation ID", "Copied"] }}
              ellipsis={{ tooltip: instance.id }}
              css={{ fontFamily: theme.font.mono, fontSize: 11, color: theme.color.textMuted, minWidth: 0 }}
            >
              {instance.id}
            </Text>
          </span>
          {instance.preparedRevision ? (
            <span css={{ display: "flex", alignItems: "baseline", gap: theme.space(2), minWidth: 0 }}>
              <Text css={{ fontSize: 11, color: theme.color.textMuted, flexShrink: 0 }}>Revision</Text>
              <Text
                data-testid="conversation-agent-context-revision"
                copyable={{ text: instance.preparedRevision, tooltips: ["Copy full revision", "Copied"] }}
                css={{ fontFamily: theme.font.mono, fontSize: 11, color: theme.color.textMuted }}
              >
                {instance.preparedRevision.slice(0, 12)}
              </Text>
            </span>
          ) : null}
          {onShare || onShowDetails ? (
            // Side by side, each taking half; they wrap rather than overflow a narrow rail.
            <div css={{ display: "flex", flexWrap: "wrap", gap: theme.space(1.5), marginTop: theme.space(1) }}>
              {onShare ? (
                <Button
                  size="small"
                  icon={<Share2 size={14} aria-hidden />}
                  onClick={onShare}
                  aria-label="Share conversation"
                  data-testid="conversation-agent-context-share"
                  css={{ flex: "1 1 0", minWidth: 0, fontSize: 12 }}
                >
                  Share
                </Button>
              ) : null}
              {onShowDetails ? (
                <Button
                  size="small"
                  icon={<FileText size={14} aria-hidden />}
                  onClick={onShowDetails}
                  aria-label="Conversation details"
                  data-testid="conversation-agent-context-details"
                  css={{ flex: "1 1 0", minWidth: 0, fontSize: 12 }}
                >
                  Details
                </Button>
              ) : null}
            </div>
          ) : null}
        </Field>
      ) : null}
    </div>
  );
}

const serverGroupKey = (group: ServerToolGroup) => `${group.groupKind}|${group.ref}`;

/** `set` with `key` added, or removed when it was there. */
function toggled(set: ReadonlySet<string>, key: string): ReadonlySet<string> {
  const next = new Set(set);
  if (!next.delete(key)) next.add(key);
  return next;
}

/** What `count` says for one server: how many of its tools the agent takes. */
function toolCountLabel({ allTools, selected, discovered }: ServerToolGroup): string {
  const total = discovered?.length;
  const tools = (n: number) => (n === 1 ? "tool" : "tools");
  if (allTools) return total ? `All ${total} ${tools(total)}` : "All tools";
  return total ? `${selected.length} of ${total} ${tools(total)}` : `${selected.length} ${tools(selected.length)}`;
}

/** One MCP server's tools, as a collapsible group; the server name in the header is a link. */
function ServerTools({
  group,
  to,
  back,
  open,
  onToggle,
}: {
  group: ServerToolGroup;
  to: To;
  back: BackLinkState;
  open: boolean;
  onToggle: () => void;
}) {
  const theme = useTheme();
  const descriptions = new Map(group.discovered?.map((tool) => [tool.name, tool.description]));
  const names = group.allTools ? (group.discovered ?? []).map((tool) => tool.name) : group.selected;

  return (
    <ServerToolGroupCard
      name={group.ref}
      open={open}
      onToggle={onToggle}
      testId="conversation-agent-context-server"
      heading={
        // The count sits under the name so the name has the panel's width, and the name breaks only after its namespace.
        <span css={{ display: "grid", minWidth: 0 }}>
          <ResourceLink
            mono
            to={to}
            state={back}
            icon={resourceIcons.mcpServer}
            aria-label={`Open MCP server ${group.ref}`}
            data-testid="conversation-agent-context-server"
            css={{ justifySelf: "start", overflowWrap: "anywhere" }}
          >
            {group.ref.split(/(?<=\/)/).map((part) => (
              <span key={part} css={{ whiteSpace: "nowrap" }}>
                {part}
              </span>
            ))}
          </ResourceLink>
          <span
            data-testid="conversation-agent-context-server-count"
            css={{ paddingInlineStart: 20, fontSize: 11, lineHeight: "16px", fontVariantNumeric: "tabular-nums" }}
          >
            {toolCountLabel(group)}
          </span>
        </span>
      }
    >
      {names.length ? (
        <ToolList
          dense
          tools={names.map((name) => ({ name, description: descriptions.get(name) }))}
          itemTestId="conversation-agent-context-tool"
          data-testid="conversation-agent-context-tool-list"
        />
      ) : (
        <div css={{ color: theme.color.textMuted, fontSize: 12 }}>Every tool this server reports.</div>
      )}
    </ServerToolGroupCard>
  );
}

/**
 * An AgentTemplate bound as a tool: a link to the template, what the template is, and
 * the binding's own description, which is what the agent reads to decide when to call it.
 */
function SubAgentRow({
  subAgent,
  templateTo,
  templateNamespace,
  back,
}: {
  subAgent: SubAgentToolBinding;
  templateTo: To;
  templateNamespace: string;
  back: BackLinkState;
}) {
  const theme = useTheme();
  const template = useAgentTemplate(templateNamespace, subAgent.templateRef.name);
  const when = subAgent.description || "No description given.";
  // Often the same words as the binding's: said once.
  const about = template.data?.resource.spec.description;
  const term = { fontSize: 11, lineHeight: "16px", fontWeight: 500, color: theme.color.textMuted } as const;

  return (
    <li data-testid="conversation-agent-context-subagent" css={{ display: "grid", gap: theme.space(1), minWidth: 0, fontSize: 12 }}>
      <ResourceLink
        mono
        to={templateTo}
        state={back}
        icon={resourceIcons.template}
        tooltip="An AgentTemplate this agent can call as a tool"
        data-testid="conversation-agent-context-subagent-link"
        css={{ justifySelf: "start", lineHeight: "18px" }}
      >
        {subAgent.name}
      </ResourceLink>
      {/* Indented past the template icon, so the details sit under the name. */}
      <dl css={{ margin: 0, paddingInlineStart: 18, display: "grid", gap: theme.space(1.5), minWidth: 0 }}>
        {about && about.trim() !== when.trim() ? (
          <div data-testid="conversation-agent-context-subagent-about">
            <dt css={term}>Description</dt>
            <dd css={{ margin: 0 }}><ClampedText>{about}</ClampedText></dd>
          </div>
        ) : null}
        <div data-testid="conversation-agent-context-subagent-when">
          <dt css={term}>When it&apos;s called</dt>
          <dd css={{ margin: 0 }}><ClampedText>{when}</ClampedText></dd>
        </div>
      </dl>
    </li>
  );
}

/** A label, with an info icon explaining what it names when there is a `hint`. */
function Field({
  label,
  hint,
  hintLink,
  action,
  children,
}: {
  label: string;
  hint?: string;
  /** A docs page, linked at the label row's far end. */
  hintLink?: { label: string; href: string };
  /** A control for the whole card, at the label row's far end. */
  action?: React.ReactNode;
  children: React.ReactNode;
}) {
  const theme = useTheme();
  return (
    <section
      css={{
        display: "grid",
        gap: theme.space(2),
        padding: `${theme.space(2.5)} ${theme.space(3)}`,
        background: theme.color.surfaceCard,
        border: `1px solid ${theme.color.border}`,
        borderRadius: theme.radius.md,
        boxShadow: "0 1px 2px rgba(0, 0, 0, 0.06)",
        minWidth: 0,
      }}
    >
      <span css={{ display: "flex", alignItems: "center", gap: theme.space(1), minHeight: 20 }}>
        <Text css={{ color: theme.color.textMuted, fontSize: 11, textTransform: "uppercase", letterSpacing: 0.6 }}>
          {label}
        </Text>
        {hint ? (
          <Tooltip
            title={hint}
            trigger={["hover", "focus"]}
          >
            <Info
              size={12}
              role="img"
              aria-label={hint}
              tabIndex={0}
              data-testid={`conversation-agent-context-hint-${label.toLowerCase().replace(/\s+/g, "-")}`}
              css={hintIcon(theme)}
            />
          </Tooltip>
        ) : null}
        {hintLink ? (
          <a
            href={hintLink.href}
            target="_blank"
            rel="noopener noreferrer"
            aria-label={`${hintLink.label} (opens in a new tab)`}
            data-testid={`conversation-agent-context-docs-${label.toLowerCase().replace(/\s+/g, "-")}`}
            css={docsLink(theme)}
          >
            {hintLink.label}
            <ExternalLink size={11} aria-hidden />
          </a>
        ) : null}
        {action ? <span css={{ marginInlineStart: "auto" }}>{action}</span> : null}
      </span>
      {children}
    </section>
  );
}
