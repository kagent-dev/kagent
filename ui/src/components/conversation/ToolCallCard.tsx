import { useMemo, useState, type ReactNode } from "react";
import { keyframes, useTheme, type Theme } from "@emotion/react";
import { ConfigProvider, Tooltip } from "antd";
import { Ban, Check, ChevronRight, CircleDashed, LoaderCircle, Wrench, X } from "lucide-react";
import type { ConversationDataPart, ToolsResponse } from "@/api";
import { useThemeMode } from "@/theme/useThemeMode";
import { visuallyHidden } from "@/theme/visuallyHidden";
import { markdownPalette, useNestedTile, type SyntaxColors } from "./markdownPalette";
import { Collapse, EXPAND_ALL_WIDTH, ExpandAllButton } from "./Collapse";
import { CodeFrame } from "./CodeFrame";
import { CODE_METRICS } from "./codeMetrics";
import { stableJson } from "./stableJson";
import { splitToolImages } from "./toolImages";
import { pairToolParts, useDiscoveredTools, type ToolApproval, type ToolApprovals, type ToolPairing, type ToolUse } from "./toolRuns";
import { ApprovalOutcomeTag, ToolInfo } from "./ToolApprovalCard";

type ToolStatus = "running" | "done" | "failed" | "not run" | "no result";

type ToolSummary = {
  name: string;
  callId?: string;
  status: ToolStatus;
  args?: string;
  result?: string;
  /** A short line shown without expanding: the error, or why the tool did not run. */
  note?: string;
  images: string[];
};

// region Styles

/** Row padding, chevron, icon and their gaps, so nested lines start under the tool name. */
const INDENT = 58;

// region Component

/** One tool part on its own, for the part-renderer map. */
export function ToolCallCard({ part }: { part: ConversationDataPart }) {
  return <ToolCallGroup parts={[part]} />;
}

/** A data part that is not a tool, such as a plain A2A JSON payload: its JSON, with no status. */
export function DataPartCard({ part }: { part: ConversationDataPart }) {
  return (
    <Panel>
      <Payload label="Data" testId="conversation-data-payload" body={stableJson(part.data)} />
    </Panel>
  );
}

/**
 * Back-to-back tool parts as one line per tool, or "Used N tools" for several.
 * `pairing` comes from the whole task; without it the parts are paired among themselves.
 */
export function ToolCallGroup({
  parts,
  pairing,
  approvals,
}: {
  parts: ConversationDataPart[];
  pairing?: ToolPairing;
  approvals?: ToolApprovals;
}) {
  const theme = useTheme();
  // Undefined until the reader toggles it; until then it opens when a row needs a look.
  const [openChoice, setOpen] = useState<boolean>();
  // Indexes of the rows whose details are open; rows are keyed by index too.
  const [openRows, setOpenRows] = useState<ReadonlySet<number>>(() => new Set());
  // Each tool's server and description, matched by name, for its details.
  const discovered = useDiscoveredTools();
  const uses = pairing ?? pairToolParts(parts, true);
  // A result missing from the pairing is drawn with its call, which may sit in an earlier message.
  const tools = parts.flatMap((part) => {
    const use = uses.get(part);
    return use ? [summarize(use)] : [];
  });
  if (tools.length === 0) return null;

  const isGroup = tools.length > 1;
  const failed = tools.filter((tool) => tool.status === "failed").length;
  const isRunning = tools.some((tool) => tool.status === "running");
  const approvalOf = (tool: ToolSummary) => (tool.callId ? approvals?.get(tool.callId) : undefined);
  const needsLook = (tool: ToolSummary) => tool.status === "failed" || tool.images.length > 0 || Boolean(approvalOf(tool));
  const opensItself = tools.some(needsLook);
  const isOpen = openChoice ?? opensItself;
  const allowed = tools.filter((tool) => approvalOf(tool)?.decision.approved === true).length;
  const denied = tools.filter((tool) => approvalOf(tool)?.decision.approved === false).length;
  const withDetails = tools.flatMap((tool, index) => (hasDetails(tool) ? [index] : []));
  const isAllOpen = isOpen && withDetails.every((index) => openRows.has(index));
  const toggleRow = (index: number) =>
    setOpenRows((prev) => {
      const next = new Set(prev);
      if (!next.delete(index)) next.add(index);
      return next;
    });
  const row = (tool: ToolSummary, index: number) => (
    <ToolRow
      tool={tool}
      discovered={discovered.get(tool.name)}
      approval={approvalOf(tool)}
      nested={isGroup}
      isOpen={openRows.has(index)}
      onToggle={() => toggleRow(index)}
    />
  );
  return (
    <div
      data-testid="conversation-tool-group"
      css={{
        display: "grid",
        minWidth: 0,
        border: `1px solid ${theme.color.border}`,
        borderRadius: theme.radius.md,
        background: theme.color.bgElevated,
        overflow: "hidden",
      }}
    >
      {isGroup ? (
        // Expand all sits over the header's spacer, beside the toggle rather than inside it.
        <div css={{ position: "relative" }}>
          <ToggleLine
            testId="conversation-tool-group-toggle"
            isOpen={isOpen}
            // From the latest state, so two quick clicks open and close it.
            onToggle={() => setOpen((prev) => !(prev ?? opensItself))}
            label={isOpen ? "Hide tools" : "Show tools"}
            aside={<span css={{ display: "inline-block", width: EXPAND_ALL_WIDTH - 6 }} />}
          >
            <StatusIcon status={isRunning ? "running" : failed > 0 ? "failed" : tools.every((tool) => tool.status === "done") ? "done" : "no result"} neutral />
            <span css={{ color: theme.color.text }}>{`${isRunning ? "Using" : "Used"} ${tools.length} tools`}</span>
            {/* What the rows say, for when the group is closed. */}
            {failed > 0 ? <span css={{ color: theme.color.dangerText }}>{`${failed} failed`}</span> : null}
            {allowed > 0 ? <span css={{ color: theme.color.successText }}>{`${allowed} allowed`}</span> : null}
            {denied > 0 ? <span css={{ color: theme.color.dangerText }}>{`${denied} denied`}</span> : null}
          </ToggleLine>
          <ExpandAllButton
            testId="conversation-tool-group-expand-all"
            isAllOpen={isAllOpen}
            // Collapse all closes the rows but leaves the group open.
            onClick={() => {
              setOpen(true);
              setOpenRows(new Set(isAllOpen ? [] : withDetails));
            }}
            // Centred on the 36px line, its icon at the line's 12px end padding.
            css={{ position: "absolute", top: 4, insetInlineEnd: 6 }}
          />
        </div>
      ) : null}
      {/* A group's rows are raised tiles on the card, under a divider. */}
      {isGroup ? (
        <Collapse open={isOpen}>
          <div
            css={{
              display: "grid",
              gap: 6,
              padding: `6px ${theme.space(2)}`,
              borderTop: `1px solid ${theme.color.border}`,
              minWidth: 0,
            }}
          >
            {tools.map((tool, index) => (
              <div key={index}>{row(tool, index)}</div>
            ))}
          </div>
        </Collapse>
      ) : (
        row(tools[0]!, 0)
      )}
    </div>
  );
}

function ToolRow({
  tool,
  discovered,
  approval,
  nested,
  isOpen,
  onToggle,
}: {
  tool: ToolSummary;
  discovered?: ToolsResponse;
  approval?: ToolApproval;
  nested: boolean;
  isOpen: boolean;
  onToggle: () => void;
}) {
  const theme = useTheme();
  const reason = approval?.decision.rejectionReason;
  const note = reason ? `“${reason}”` : tool.note;
  const tile = useNestedTile();
  const hasExtras = Boolean(note) || tool.images.length > 0;
  return (
    <div
      data-testid="conversation-tool-call"
      data-tile-toggle={nested && hasDetails(tool) ? "" : undefined}
      data-tool-name={tool.name}
      data-status={tool.status}
      onClick={
        nested && hasDetails(tool)
          ? (event) => {
              if (!(event.target as Element).closest("button, [data-row-details]")) onToggle();
            }
          : undefined
      }
      css={{
        display: "grid",
        minWidth: 0,
        paddingBottom: (hasExtras && !nested) || tool.images.length > 0 ? theme.space(3) : 0,
        // A nested row is one tile holding its line, note and details; the line's hover lights it all.
        ...(nested
          ? {
              ...tile.rest,
              // The whole tile opens the row, except its open details; the line's button stays the keyboard target.
              ...(hasDetails(tool)
                ? {
                    cursor: "pointer",
                    "&:hover:not(:has([data-row-details]:hover))": { background: tile.hoverBg },
                    "&:active:not(:has([data-row-details]:active))": { background: tile.pressBg },
                  }
                : null),
            }
          : null),
      }}
    >
      <ToggleLine
        testId="conversation-tool-toggle"
        isOpen={isOpen}
        onToggle={hasDetails(tool) ? onToggle : undefined}
        label={isOpen ? "Hide details" : "Show details"}
        nested={nested}
        aside={
          approval ? (
            // 4px from the tile's top, bottom and end; the row keeps its 36px height.
            <span css={{ display: "inline-flex", marginBlock: -4, marginInlineEnd: -8 }}>
              <ApprovalOutcomeTag tool={approval.tool} approved={approval.decision.approved} />
            </span>
          ) : undefined
        }
      >
        <StatusIcon status={tool.status} />
        <span css={{ color: theme.color.text, fontFamily: theme.font.mono, fontSize: 12, overflowWrap: "anywhere" }}>
          {tool.name}
        </span>
      </ToggleLine>
      {reason ? (
        <div css={{ display: "flex", alignItems: "center", gap: 5, color: theme.color.text, fontSize: 12, fontWeight: 600, lineHeight: 1.5, paddingInline: `${INDENT}px 12px` }}>
          {/* Hangs left of the label, so the text stays in line with the reason below. */}
          <Ban size={13} aria-hidden css={{ color: theme.color.dangerText, marginInlineStart: -(13 + 5) }} />
          Denied reason
        </div>
      ) : null}
      {note ? (
        <div css={nested ? { paddingBottom: theme.space(3) } : undefined}>
        <div
          data-testid="conversation-tool-error"
          css={{
            color: tool.status === "failed" ? theme.color.dangerText : theme.color.textMuted,
            fontSize: 12,
            lineHeight: 1.5,
            paddingInline: `${INDENT}px 12px`,
            // Two lines at most; the whole error is in the details.
            display: "-webkit-box",
            WebkitLineClamp: 2,
            WebkitBoxOrient: "vertical",
            overflow: "hidden",
            overflowWrap: "anywhere",
          }}
        >
          {note}
        </div>
        </div>
      ) : null}
      <Collapse open={isOpen} lazy>
        {/* The row's own bottom padding, when nothing below the details already gives it. */}
        <div
          data-row-details
          css={{
            // Less 1px in a tile, for the margin that keeps its border showing.
            padding: `${theme.space(2)} ${nested ? 11 : 12}px ${hasExtras && !nested ? 0 : theme.space(3)} ${nested ? INDENT - 1 : INDENT}px`,
            minWidth: 0,
            cursor: "auto",
            // In a tile, the details sit a step down under a divider, so the clickable head reads apart.
            ...(nested
              ? {
                  marginInline: 1,
                  marginBottom: tool.images.length > 0 ? 0 : 1,
                  background: tile.detailsBg,
                  borderTop: `1px solid ${theme.color.border}`,
                  borderEndStartRadius: tool.images.length > 0 ? 0 : theme.radius.sm - 1,
                  borderEndEndRadius: tool.images.length > 0 ? 0 : theme.radius.sm - 1,
                }
              : null),
          }}
        >
          {discovered ? (
            <div css={{ marginBottom: theme.space(2) }}>
              <ToolInfo tool={discovered} />
            </div>
          ) : null}
          <Panel>
            {tool.args !== undefined ? <Payload label="Arguments" testId="conversation-tool-args" body={tool.args} /> : null}
            {tool.result !== undefined ? <Payload label="Result" testId="conversation-tool-result" body={tool.result} /> : null}
          </Panel>
        </div>
      </Collapse>
      {/* Not through markdown: react-markdown strips `data:` URIs. */}
      {tool.images.map((src, index) => (
        <img
          key={index}
          data-testid="conversation-tool-image"
          src={src}
          alt={`${tool.name} result image ${index + 1}`}
          css={{
            display: "block",
            maxWidth: `calc(100% - ${INDENT + 12}px)`,
            maxHeight: 360,
            marginTop: theme.space(2),
            marginInlineStart: INDENT,
            borderRadius: theme.radius.sm,
            border: `1px solid ${theme.color.border}`,
          }}
        />
      ))}
    </div>
  );
}

/** The whole line is the button; the chevron says it opens. Plain text when there is nothing to open. */
function ToggleLine({
  testId,
  isOpen,
  onToggle,
  label,
  nested = false,
  aside,
  children,
}: {
  testId: string;
  isOpen: boolean;
  onToggle?: () => void;
  label: string;
  /** A row inside a group: a raised tile on the card, the code surface's colour under a subtle ring. */
  nested?: boolean;
  /** Right-aligned at the end of the line. */
  aside?: ReactNode;
  children: ReactNode;
}) {
  const theme = useTheme();
  const line = {
    position: "relative",
    display: "flex",
    alignItems: "center",
    // The same as the inline padding, so the icon has equal space either side.
    gap: theme.space(3),
    width: "100%",
    minHeight: 36,
    padding: `${theme.space(2)} ${theme.space(3)}`,
    border: "none",
    borderRadius: 0,
    background: "transparent",
    color: theme.color.textMuted,
    fontSize: 13,
    lineHeight: "20px",
    fontFamily: "inherit",
    textAlign: "start",
  } as const;
  // Flex, not inline: an inline box adds descender space under a tall aside.
  const end = aside ? <span css={{ display: "flex", marginInlineStart: "auto", whiteSpace: "nowrap" }}>{aside}</span> : null;
  if (!onToggle)
    return (
      <div css={line}>
        {/* Holds the chevron's place, so names line up with rows that open. */}
        <span css={{ width: 14, flexShrink: 0, marginInlineEnd: -6 }} />
        {children}
        {end}
      </div>
    );
  return (
    <button
      type="button"
      data-testid={testId}
      aria-expanded={isOpen}
      onClick={onToggle}
      css={{
        ...line,
        cursor: "pointer",
        transition: "none",
        // A nested row's tile takes the hover instead.
        "&:hover": nested ? undefined : { background: theme.color.rowHoverBg },
        "&:active": nested ? undefined : { background: theme.color.rowPressBg },
        "&:focus-visible": { outline: `2px solid ${theme.color.borderHover}`, outlineOffset: -2 },
      }}
    >
      {/* First, like a tree view; closer to the icon than the icon is to the name. */}
      <ChevronRight
        size={14}
        aria-hidden
        css={{ flexShrink: 0, marginInlineEnd: -6, color: theme.color.textMuted, transform: isOpen ? "rotate(90deg)" : undefined }}
      />
      {children}
      {end}
      <span css={visuallyHidden}>{label}</span>
    </button>
  );
}

const spin = keyframes({ from: { transform: "rotate(0deg)" }, to: { transform: "rotate(360deg)" } });

const STATUS_LABEL: Record<ToolStatus, string> = {
  running: "Running",
  done: "Done",
  failed: "Failed",
  "not run": "Not run",
  "no result": "No result",
};

function StatusIcon({ status, neutral = false }: { status: ToolStatus; neutral?: boolean }) {
  const theme = useTheme();
  const props = { size: 14, "aria-hidden": true, css: { flexShrink: 0, color: iconColor(theme, status) } };
  if (neutral && status !== "running") return <Wrench {...props} />;
  const spinner = status === "running" ? { animation: `${spin} 1s linear infinite` } : undefined;
  if (neutral) return <LoaderCircle {...props} css={{ ...props.css, ...spinner }} />;
  const Icon = status === "running" ? LoaderCircle : status === "failed" ? X : status === "not run" ? Ban : status === "no result" ? CircleDashed : Check;
  // The icon is the row's only status, so it names it on hover and to screen readers.
  return (
    <ConfigProvider theme={{ token: { motion: false } }}>
      <Tooltip title={STATUS_LABEL[status]}>
        <span role="img" aria-label={STATUS_LABEL[status]} data-testid="conversation-tool-status" css={{ display: "inline-flex" }}>
          <Icon {...props} css={{ ...props.css, ...spinner }} />
        </span>
      </Tooltip>
    </ConfigProvider>
  );
}

function iconColor(theme: Theme, status: ToolStatus): string {
  if (status === "failed") return theme.color.dangerText;
  if (status === "done") return theme.color.successText;
  if (status === "not run") return theme.color.dangerText;
  if (status === "running") return theme.color.primaryText;
  return theme.color.warningText;
}

/** One or more payload sections, stacked with a gap. */
function Panel({ children }: { children: ReactNode }) {
  const theme = useTheme();
  return <div css={{ display: "grid", gap: theme.space(3), minWidth: 0 }}>{children}</div>;
}

/** A titled JSON payload with syntax colour and a copy button. */
export function Payload({ label, testId, body }: { label: string; testId: string; body: string }) {
  const theme = useTheme();
  const { mode } = useThemeMode();
  const palette = useMemo(() => markdownPalette(theme, mode), [theme, mode]);
  const { syntax } = palette;
  const tokens = useMemo(() => jsonTokens(body), [body]);
  return (
    <CodeFrame aria-label={label} label={label} copyName={label} text={body}>
      <pre
        data-testid={testId}
        tabIndex={0}
        css={{
          margin: 0,
          padding: `${CODE_METRICS.padding}px ${CODE_METRICS.gutter}px`,
          fontFamily: theme.font.mono,
          fontSize: CODE_METRICS.fontSize,
          lineHeight: `${CODE_METRICS.lineHeight}px`,
          color: palette.body,
          // Not wrapped: wrapping JSON breaks indentation and splits tokens, so it scrolls instead.
          whiteSpace: "pre",
          overflow: "auto",
          maxHeight: 320,
          maxWidth: "100%",
          "&:focus-visible": { outline: `2px solid ${theme.color.borderHover}`, outlineOffset: -2 },
        }}
      >
        {tokens
          ? tokens.map(([text, kind], index) =>
              kind ? (
                <span key={index} style={{ color: syntax[kind] }}>
                  {text}
                </span>
              ) : (
                text
              ),
            )
          : body}
      </pre>
    </CodeFrame>
  );
}

// region Helpers

const NOT_RUN_NOTE = "Permission was denied, so this tool was not run.";

const hasDetails = (tool: ToolSummary) => tool.args !== undefined || tool.result !== undefined;

// Keyed by part object, so a re-render with a new parts array does not rebuild megabytes of image data URIs.
const argsCache = new WeakMap<ConversationDataPart, string>();
const resultCache = new WeakMap<ConversationDataPart, ResultSummary>();

type ResultSummary = Omit<ToolSummary, "name" | "args">;

/** Reduces a call and its answer to what the line and its details show. */
function summarize({ call, result, missing }: ToolUse): ToolSummary {
  const name = [call?.data.name, result?.data.name].find((value) => typeof value === "string") ?? "tool";
  const callId = [call?.data.id, result?.data.id].find((value) => typeof value === "string");
  let args: string | undefined;
  if (call) {
    args = argsCache.get(call) ?? stableJson(call.data.args ?? {});
    argsCache.set(call, args);
  }
  if (!result) {
    const status = missing ?? "running";
    return { name, callId, status, args, note: status === "not run" ? NOT_RUN_NOTE : undefined, images: [] };
  }
  let summary = resultCache.get(result);
  if (!summary) resultCache.set(result, (summary = summarizeResult(result)));
  return { name, callId, args, ...summary };
}

function summarizeResult(result: ConversationDataPart): ResultSummary {
  if (result.dataKind === "tool_not_run") return { status: "not run", note: NOT_RUN_NOTE, images: [] };

  const response = result.data.response;
  if (result.dataKind !== "tool_result" || !response || typeof response !== "object") {
    return { status: "done", result: stableJson(result.data), images: [] };
  }
  // `output` is what the controller sends and `result` the other spelling; anything else prints whole.
  const { images, rest } = splitToolImages(response as Record<string, unknown>);
  const { output, result: other, isError, error, content } = rest as Record<string, unknown>;
  const payload = output ?? other;
  const body = typeof payload === "string" ? payload : stableJson(payload ?? rest);
  const failed = isError === true || error !== undefined;
  const sources = images.map((image) => `data:${image.mimeType};base64,${image.data}`);
  // An image-only result has no text worth a details section.
  const resultText = sources.length > 0 && (body === "" || body === "{}") ? undefined : body;
  return {
    status: failed ? "failed" : "done",
    result: resultText,
    note: failed ? errorLine(error, payload, content) : undefined,
    images: sources,
  };
}

// A string with an optional trailing colon (a key), a number, a literal, or punctuation.
const JSON_TOKEN = /("(?:[^"\\]|\\.)*")(\s*:)?|-?\d[\d.eE+-]*|true|false|null|[{}[\],]/g;
// Past this, the spans cost more than the colour is worth.
const MAX_HIGHLIGHT = 200_000;

/** A JSON object or array as runs of text and their syntax colour; undefined for anything else. */
function jsonTokens(body: string): [string, (keyof SyntaxColors)?][] | undefined {
  if (body.length > MAX_HIGHLIGHT || !/^\s*[[{]/.test(body)) return undefined;
  try {
    JSON.parse(body);
  } catch {
    return undefined;
  }
  const tokens: [string, (keyof SyntaxColors)?][] = [];
  let last = 0;
  for (const match of body.matchAll(JSON_TOKEN)) {
    if (match.index > last) tokens.push([body.slice(last, match.index)]);
    const [text, string, colon] = match;
    if (string && colon) tokens.push([string, "key"], [colon, "punctuation"]);
    else if (string) tokens.push([text, "string"]);
    else if (/[\d-]/.test(text[0]!)) tokens.push([text, "number"]);
    else if (/[a-z]/.test(text[0]!)) tokens.push([text, "keyword"]);
    else tokens.push([text, "punctuation"]);
    last = match.index + text.length;
  }
  if (last < body.length) tokens.push([body.slice(last)]);
  return tokens;
}

/** The first line of an error's text, from a string or the first `{type: "text"}` block of a structured failure. */
function errorLine(...candidates: unknown[]): string {
  for (const value of candidates) {
    const text =
      typeof value === "string"
        ? value
        : Array.isArray(value)
          ? (value.find((block) => block?.type === "text" && typeof block.text === "string")?.text as string | undefined)
          : undefined;
    const line = text?.trim().split("\n", 1)[0];
    if (line) return line;
  }
  return "The tool returned an error.";
}
