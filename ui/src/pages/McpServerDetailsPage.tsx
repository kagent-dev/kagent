import { useMemo, useRef, useState } from "react";
import { Alert, Button, Card, Checkbox, Descriptions, Empty, Input, Modal, Skeleton, Space, Switch, Table, Tabs, Tag, Tooltip, Typography, type InputRef } from "antd";
import { useTheme } from "@emotion/react";
import { Copy, Info, Plus, Search } from "lucide-react";
import { Link, useLocation, useNavigate, useParams, useSearchParams, type To } from "react-router-dom";
import { DeleteResourceButton } from "@/components/table/DeleteResourceButton";
import { copyPath } from "@/components/table/copyFrom";
import { PageFrame } from "@/components/Structure/PageFrame";
import { RefreshButton } from "@/components/table/RefreshButton";
import { BackButton } from "@/components/common/BackButton";
import { useGoBack } from "@/router/backLink";
import { ResourceLink } from "@/components/common/ResourceLink";
import { resourceIcons } from "@/components/common/resourceIcons";
import { DataPill } from "@/components/form/DataPill";
import { ToolList, type ToolListItem } from "@/components/mcp/ToolList";
import { ServerToolGroup as ServerToolGroupCard } from "@/components/mcp/ServerToolGroup";
import { readToolSearch, toolMatches, writeToolSearch, type ToolSearch } from "@/components/mcp/toolSearch";
import { groupToolsByServer, indexToolServers, type ServerToolGroup } from "@/api/domain/templateToolCount";
import {
  apiClient,
  findToolServer,
  parseRef,
  useAgentTemplatesAcrossNamespaces,
  useInvalidateMcpServers,
  useMcpServers,
  type AgentTemplate,
} from "@/api";
import { backLinkState, type BackLinkState } from "@/router/backLink";
import { buildPath, MCP_SERVER_KIND_PARAM, mcpServerTo, paths } from "@/router/routes";

const { Text } = Typography;

const TAB_PARAM = "tab";
const ALL_SERVERS_HINT = "Shows all the tools these agent templates reference, not just this MCP server's.";
const REFERENCED_BY = "referenced-by";

/** Tools a template takes from one source: an MCP server, or the agent templates it calls. */
interface ToolSource {
  key: string;
  /** The server, or undefined for agent templates. */
  group?: ServerToolGroup;
  /** True for this page's server. */
  own: boolean;
  tools: ToolListItem[];
  /** Where a tool's name leads. */
  toolTo: (tool: ToolListItem) => To | undefined;
}

/** A template that references this server, with the tools it shows in the Referenced by table. */
interface ReferenceRow {
  template: AgentTemplate;
  sources: ToolSource[];
}

/**
 * One MCP server, its tools and the templates that use them. There is no get for a tool
 * server, so it is found in the list. `?kind=` picks one when two kinds share a name.
 * `?q=` (repeatable) and `?exact=1` search the tools; `?tab=referenced-by` opens the Referenced by tab.
 */
export function McpServerDetailsPage() {
  const theme = useTheme();
  const location = useLocation();
  const { namespace, name } = useParams<{ namespace: string; name: string }>();
  const back = useGoBack({ to: paths.mcpServers, label: "MCP servers" });
  const [searchParams, setSearchParams] = useSearchParams();
  const servers = useMcpServers();
  const navigate = useNavigate();
  const invalidateServers = useInvalidateMcpServers();
  const kind = searchParams.get(MCP_SERVER_KIND_PARAM);
  const server = servers.data && findToolServer(servers.data, `${namespace}/${name}`, kind);
  const missing = Boolean(servers.data) && !server;
  const templates = useAgentTemplatesAcrossNamespaces(namespace ? [namespace] : undefined);
  const serversByRef = useMemo(() => indexToolServers(servers.data ?? []), [servers.data]);

  const search = readToolSearch(searchParams);
  const [draft, setDraft] = useState("");
  const input = useRef<InputRef>(null);
  // What is typed filters at once; Enter or + keeps it as a term in the address.
  // An exact search holds one term, so what is typed replaces it.
  const withDraft = (term: string): ToolSearch => ({ ...search, terms: search.exact ? [term] : [...search.terms, term] });
  const live: ToolSearch = draft.trim() ? withDraft(draft.trim()) : search;
  const highlight = live.exact ? [] : live.terms;
  // Replaced, keeping the state that says where Back leads.
  const navigation = { replace: true, state: location.state as unknown };
  const setSearch = (next: ToolSearch) => setSearchParams((current) => writeToolSearch(current, next), navigation);
  const addDraft = () => {
    if (!draft.trim()) return;
    setSearch(withDraft(draft.trim()));
    setDraft("");
  };
  const [confirmExact, setConfirmExact] = useState(false);
  const startExact = () => setSearch({ terms: [], exact: true });
  const onExactChange = (checked: boolean) => {
    if (!checked) setSearch({ ...search, exact: false });
    else if (search.terms.length) setConfirmExact(true);
    else startExact();
  };
  // A tool's name searches for exactly that tool, on whichever tab it was clicked.
  const toolTo = (tool: ToolListItem) => ({ search: `?${writeToolSearch(searchParams, { terms: [tool.name], exact: true })}` });
  const linkState = location.state as BackLinkState | undefined;
  const onSelectTool = () => {
    setDraft("");
    input.current?.focus();
  };

  const tab = searchParams.get(TAB_PARAM) === REFERENCED_BY ? REFERENCED_BY : "tools";
  const [allServers, setAllServers] = useState(false);
  const discovered = useMemo(() => server?.discoveredTools ?? [], [server]);
  const matchingTools = discovered.filter((tool) => toolMatches(tool, live));

  const references: ReferenceRow[] = (templates.data ?? []).flatMap((template) => {
    const bindings = template.resource.spec.tools ?? [];
    const groups = groupToolsByServer(bindings, serversByRef, template.namespace);
    const own = groups.find((group) => group.ref === server?.ref && group.groupKind === server?.groupKind);
    if (!own) return [];
    const ownTools = own.allTools ? discovered : named(own.selected, discovered);
    if (live.terms.length && !ownTools.some((tool) => toolMatches(tool, live))) return [];
    const subAgents = bindings.flatMap(({ subAgent }) => (subAgent ? [subAgent] : []));
    // A sub-agent tool opens the template it calls, which lives in this template's namespace.
    const subAgentTo = (tool: ToolListItem) => {
      const templateName = subAgents.find((subAgent) => subAgent.name === tool.name)?.templateRef.name;
      return templateName ? buildPath(paths.agentTemplateDetail, { namespace: template.namespace, name: templateName }) : undefined;
    };
    const sources: ToolSource[] = [
      { key: serverKeyOf(own), group: own, own: true, tools: ownTools, toolTo },
      ...(!allServers
        ? []
        : [
            ...groups
              .filter((group) => group !== own)
              .map((group) => ({
                key: serverKeyOf(group),
                group,
                own: false,
                tools: group.allTools ? (group.discovered ?? []) : named(group.selected, group.discovered ?? []),
                // Another server's tool opens that server, searched to the tool.
                toolTo: (tool: ToolListItem) => mcpServerTo({ ...parseRef(group.ref), groupKind: group.groupKind }, tool.name),
              })),
            ...(subAgents.length
              ? [
                  {
                    key: "agent-templates",
                    own: false,
                    tools: subAgents.map(({ name, description }) => ({ name, description })),
                    toolTo: subAgentTo,
                  },
                ]
              : []),
          ]),
    ];
    const matching = sources
      .map((source) => ({ ...source, tools: source.tools.filter((tool) => toolMatches(tool, live)) }))
      // A search hides the sources it finds nothing in.
      .filter((source) => source.own || !live.terms.length || source.tools.length);
    return [{ template, sources: matching }];
  });
  // Only this server's tools start open; a search opens every source it finds tools in.
  const [toggledSources, setToggledSources] = useState<ReadonlySet<string>>(() => new Set());
  const sourceOpen = (row: ReferenceRow, source: ToolSource) =>
    (source.own || live.terms.length > 0) !== toggledSources.has(`${row.template.ref}|${source.key}`);
  const toggleSource = (row: ReferenceRow, source: ToolSource) =>
    setToggledSources((current) => {
      const key = `${row.template.ref}|${source.key}`;
      const next = new Set(current);
      if (!next.delete(key)) next.add(key);
      return next;
    });

  const searchBar = (
    <div data-testid="mcp-server-search" css={{ display: "grid", gap: theme.space(2) }}>
      <div css={{ display: "flex", flexWrap: "wrap", alignItems: "center", gap: theme.space(3) }}>
        <Space.Compact css={{ width: "100%", maxWidth: 420 }}>
          <Input
            ref={input}
            allowClear
            value={draft}
            onChange={(event) => setDraft(event.target.value)}
            onPressEnter={addDraft}
            placeholder="Search tools"
            aria-label="Search this server's tools by name or description"
            data-testid="mcp-server-search-input"
            prefix={<Search size={14} color={theme.color.textMuted} aria-hidden />}
          />
          {search.exact ? null : (
            <Tooltip title="Add as a filter">
              <Button
                icon={<Plus size={14} aria-hidden />}
                aria-label="Add as a filter"
                disabled={!draft.trim()}
                onClick={addDraft}
                data-testid="mcp-server-search-add"
              />
            </Tooltip>
          )}
        </Space.Compact>
        <Checkbox
          checked={search.exact}
          onChange={(event) => onExactChange(event.target.checked)}
          data-testid="mcp-server-search-exact"
        >
          Exact tool name
        </Checkbox>
      </div>
      <Modal
        open={confirmExact}
        title={`Clear ${search.terms.length} ${search.terms.length === 1 ? "filter" : "filters"}?`}
        okText="Clear"
        onOk={() => {
          startExact();
          setConfirmExact(false);
        }}
        onCancel={() => setConfirmExact(false)}
        modalRender={(dialog) => <div data-testid="mcp-server-exact-confirm">{dialog}</div>}
      >
        <Typography.Paragraph css={{ margin: 0 }}>An exact tool name search looks for one tool at a time.</Typography.Paragraph>
      </Modal>
      {search.terms.length ? (
        <div css={{ display: "flex", flexWrap: "wrap", alignItems: "center", gap: theme.space(1) }}>
          {search.terms.map((term) => (
            <DataPill
              key={term}
              onRemove={() => setSearch({ ...search, terms: search.terms.filter((other) => other !== term) })}
              removeLabel={`Remove filter ${term}`}
              data-testid="mcp-server-search-term"
            >
              {term}
            </DataPill>
          ))}
          {search.terms.length > 1 ? (
            <Button type="link" size="small" onClick={() => setSearch({ ...search, terms: [] })} data-testid="mcp-server-search-clear">
              Clear all
            </Button>
          ) : null}
        </div>
      ) : null}
    </div>
  );

  const toolsTab = !discovered.length ? (
    <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} data-testid="tool-server-no-tools" description="This server has not reported any tools yet." />
  ) : !matchingTools.length ? (
    <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} data-testid="mcp-server-tools-no-match" description="No tools match this search." />
  ) : (
    <ToolList
      columns
      tools={matchingTools}
      highlight={highlight}
      toolTo={toolTo}
      linkState={linkState}
      onSelect={onSelectTool}
      // The list is this tab's content, so it sits on a table-like surface.
      css={{
        "--tool-list-inset": theme.space(4),
        background: theme.color.bgElevated,
        border: `1px solid ${theme.color.border}`,
        borderRadius: theme.radius.lg,
        overflow: "hidden",
      }}
    />
  );

  const referencedByTab = (
    <Card
      size="small"
      title="Agent templates that reference this MCP server"
      data-testid="mcp-server-users"
      extra={
        <span css={{ display: "inline-flex", alignItems: "center", gap: theme.space(1), fontSize: 13 }}>
          <label css={{ display: "inline-flex", alignItems: "center", gap: theme.space(2), cursor: "pointer" }}>
            <Switch size="small" checked={allServers} onChange={setAllServers} data-testid="mcp-server-users-all-servers" />
            Show all MCP servers
          </label>
          <Tooltip title={ALL_SERVERS_HINT} trigger={["hover", "focus"]}>
            <Info
              size={14}
              role="img"
              aria-label={ALL_SERVERS_HINT}
              tabIndex={0}
              data-testid="mcp-server-users-all-servers-hint"
              css={{
                color: theme.color.textMuted,
                cursor: "help",
                borderRadius: 999,
                transition: "color 120ms ease",
                "&:hover, &:active": { color: theme.color.text },
                "&:focus-visible": { outline: `2px solid ${theme.color.textMuted}`, outlineOffset: 2 },
              }}
            />
          </Tooltip>
        </span>
      }
    >
      {templates.error ? (
        <Text css={{ color: theme.color.textMuted }}>Could not read the templates in this namespace.</Text>
      ) : !templates.data ? (
        <Skeleton active paragraph={{ rows: 2 }} title={false} />
      ) : references.length === 0 ? (
        <Text css={{ color: theme.color.textMuted }}>
          {live.terms.length ? "No templates use a tool that matches this search." : "No templates in this namespace use it."}
        </Text>
      ) : (
        <Table<ReferenceRow>
          size="small"
          rowKey={(row) => row.template.ref}
          dataSource={references}
          pagination={references.length > 10 ? { pageSize: 10, hideOnSinglePage: true } : false}
          css={{ ".ant-table-tbody .ant-table-cell": { verticalAlign: "top" } }}
          columns={[
            {
              title: "Template",
              key: "template",
              // As narrow as the longest name; the tools take the rest.
              width: "1%",
              onCell: () => ({ style: { whiteSpace: "nowrap" } }),
              render: (_, { template }) => (
                <ResourceLink
                  mono
                  css={{ fontSize: 12 }}
                  to={buildPath(paths.agentTemplateDetail, { namespace: template.namespace, name: template.name })}
                  state={backLinkState(location, "MCP server")}
                  icon={resourceIcons.template}
                  data-testid={`mcp-server-user-${template.name}`}
                >
                  {template.name}
                </ResourceLink>
              ),
            },
            {
              title: "Tools",
              key: "tools",
              render: (_, row) => (
                <div css={{ display: "grid", gap: theme.space(2) }}>
                  {row.sources.map((source) => (
                    <ServerToolGroupCard
                      key={source.key}
                      name={source.group?.ref ?? "agent templates"}
                      open={sourceOpen(row, source)}
                      onToggle={() => toggleSource(row, source)}
                      count={`${source.tools.length} ${source.tools.length === 1 ? "tool" : "tools"}`}
                      testId="mcp-server-user-source"
                      heading={
                        source.group && !source.own ? (
                          <ResourceLink
                            mono
                            to={mcpServerTo({ ...parseRef(source.group.ref), groupKind: source.group.groupKind })}
                            state={backLinkState(location, "MCP server")}
                            icon={resourceIcons.mcpServer}
                            data-testid="mcp-server-user-source-link"
                          >
                            {source.group.ref}
                          </ResourceLink>
                        ) : (
                          <span
                            data-testid="mcp-server-user-source-name"
                            css={{ display: "inline-flex", alignItems: "center", gap: 4, minWidth: 0, color: theme.color.text }}
                          >
                            {source.group ? <resourceIcons.mcpServer size={14} aria-hidden /> : <resourceIcons.template size={14} aria-hidden />}
                            <span css={{ fontFamily: source.group ? theme.font.mono : undefined, wordBreak: "break-word" }}>
                              {source.group?.ref ?? "Agent templates"}
                            </span>
                            {source.own ? <Tag css={{ marginInline: 0, fontSize: 11, lineHeight: "18px" }}>This server</Tag> : null}
                          </span>
                        )
                      }
                    >
                      {source.tools.length ? (
                        <ToolList
                          dense
                          tools={source.tools}
                          highlight={highlight}
                          // This server's tools narrow the search here; the rest open their own page.
                          toolTo={source.toolTo}
                          linkState={source.own ? linkState : backLinkState(location, "MCP server")}
                          onSelect={source.own ? onSelectTool : undefined}
                          itemTestId="mcp-server-user-tool"
                        />
                      ) : (
                        <Text css={{ color: theme.color.textMuted, fontSize: 12 }}>Every tool this server reports.</Text>
                      )}
                    </ServerToolGroupCard>
                  ))}
                </div>
              ),
            },
          ]}
        />
      )}
    </Card>
  );

  return (
    <PageFrame
      title={name ? `MCP Server: ${name}` : "MCP Server"}
      icon={resourceIcons.mcpServer}
      actions={
        <Space size={8} wrap>
          <BackButton back={back} testId="mcp-server-back" />
          {server && namespace && name ? (
            <>
              <Link to={copyPath(paths.mcpServerNew, { namespace, name })}>
                <Button icon={<Copy size={14} />} data-testid="mcp-server-copy">
                  New MCP server from this
                </Button>
              </Link>
              <DeleteResourceButton
                kind="MCP server"
                name={name}
                outlined
                label="Delete"
                onDelete={() => apiClient.mcpServers.remove(namespace, name)}
                onDeleted={async () => {
                  await invalidateServers().catch(() => {});
                  await navigate(paths.mcpServers);
                }}
              />
            </>
          ) : null}
          <RefreshButton onRefresh={servers.refresh} what="MCP server" loading={servers.isLoading} disabled={missing} iconOnly />
        </Space>
      }
    >
      <Space orientation="vertical" size="middle" css={{ display: "flex" }}>
        {servers.error ? (
          <Alert
            type="error"
            showIcon
            title="Could not load this MCP server"
            description={servers.error.message}
            data-testid="mcp-server-detail-error"
            action={<Button size="small" onClick={() => void servers.refresh()}>Try again</Button>}
          />
        ) : missing ? (
          <Alert
            type="warning"
            showIcon
            title="This MCP server does not exist"
            description={`No MCP server named ${namespace}/${name} was found. It may have been deleted.`}
            data-testid="mcp-server-detail-not-found"
          />
        ) : null}

        {server ? (
          <>
            <Descriptions
              bordered
              column={1}
              size="small"
              css={{ maxWidth: 900 }}
              styles={{ label: { width: 180 } }}
              data-testid="mcp-server-details"
              items={[
                { key: "namespace", label: "Namespace", children: namespace },
                { key: "kind", label: "Kind", children: <Tag>{server.groupKind.split(".")[0] || server.groupKind}</Tag> },
              ]}
            />
            {searchBar}
            <Tabs
              activeKey={tab}
              data-testid="mcp-server-tabs"
              onChange={(key) =>
                setSearchParams((current) => {
                  const next = new URLSearchParams(current);
                  if (key === REFERENCED_BY) next.set(TAB_PARAM, key);
                  else next.delete(TAB_PARAM);
                  return next;
                }, navigation)
              }
              items={[
                {
                  key: "tools",
                  label: live.terms.length ? `Tools (${matchingTools.length} of ${discovered.length})` : `Tools (${discovered.length})`,
                  children: <div data-testid="mcp-server-tools">{toolsTab}</div>,
                },
                { key: REFERENCED_BY, label: "Referenced by", children: referencedByTab },
              ]}
            />
          </>
        ) : !servers.error && !missing ? (
          <Skeleton active paragraph={{ rows: 4 }} data-testid="mcp-server-detail-loading" />
        ) : null}
      </Space>
    </PageFrame>
  );
}

const serverKeyOf = (group: ServerToolGroup) => `${group.groupKind}|${group.ref}`;

/** `names` as tools, with the description `reported` gives each. */
function named(names: readonly string[], reported: readonly { name: string; description: string }[]): ToolListItem[] {
  return names.map((name) => ({ name, description: reported.find((tool) => tool.name === name)?.description }));
}
