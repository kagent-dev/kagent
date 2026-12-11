import { useLayoutEffect, useRef, useState, type ReactNode } from "react";
import { useTheme, type Theme } from "@emotion/react";
import { Ban, Check, ChevronRight, CircleDashed, RotateCcw, Shield, ShieldAlert, ShieldCheck, ShieldX, X } from "lucide-react";
import { ConfigProvider, Popover, Tooltip } from "antd";
import { useLocation } from "react-router-dom";
import type { HitlTool, ToolApprovalDecision, ToolsResponse } from "@/api";
import { ResourceLink } from "@/components/common/ResourceLink";
import { resourceIcons } from "@/components/common/resourceIcons";
import { backLinkState } from "@/router/backLink";
import { mcpServerTo } from "@/router/routes";
import { visuallyHidden } from "@/theme/visuallyHidden";
import { ApprovalButton, ApprovalOutcome } from "./ApprovalButton";
import { Collapse, ExpandAllButton } from "./Collapse";
import { Payload } from "./ToolCallCard";
import { mix, useNestedTile } from "./markdownPalette";
import { stableJson } from "./stableJson";
import { useDiscoveredTools } from "./toolRuns";

export type ApprovalRow = { tool: HitlTool; decision?: ToolApprovalDecision };

/** The prompt's controls. Without them the card is the read-only record. */
export type ApprovalControls = {
  /** Chooses one row's outcome; rows show Allow and Deny when there are several. */
  decide: (toolId: string, approved: boolean) => void;
  isLocked: boolean;
  /** Clears one row's choice and reason. */
  clear: (toolId: string) => void;
  /** Clears every row's choice and reason. */
  reset: () => void;
  rowExtra?: (tool: HitlTool) => ReactNode;
  reasonField: (tool: HitlTool) => ReactNode;
  secondary: ReactNode;
  actions: ReactNode;
};

// region Styles

/** Every icon sits PAD from its edge and PAD from its text; nested lines start under the name. */
const PAD = 12;
const ICON = 14;
// Padding, chevron, icon and their gaps: where the tool name starts.
const NAME_INDENT = PAD + ICON + 6 + ICON + PAD;

const reasonBoxCss = (theme: Theme) =>
  ({
    // The same box as the reason field, so the record keeps the prompt's height.
    padding: "4px 11px",
    border: `1px solid ${theme.color.border}`,
    borderRadius: theme.radius.md,
    background: theme.color.surfaceRecessed,
    fontSize: 14,
    lineHeight: "22px",
    whiteSpace: "pre-wrap",
    overflowWrap: "anywhere",
  }) as const;

// region Helpers

// Shared by the prompt and its record, so open arguments stay open when one replaces the other.
const openArgs = new Set<string>();

// When each tool's prompt closed, and where its chosen button sat; a record that replaces it soon after slides its outcome in from there.
const promptClosed = new Map<string, { at: number; right?: number }>();
const REPLACED_WITHIN_MS = 1000;

const hasArgs = (tool: HitlTool) => Object.keys(tool.args ?? {}).length > 0;

function titleOf(count: number, askedBy: string | undefined, isDecided: boolean): string {
  const tools = count === 1 ? "a tool" : `${count} tools`;
  if (isDecided) return `${askedBy ?? "The agent"} asked to run ${tools}`;
  return `Allow ${askedBy ?? "the agent"} to run ${count === 1 ? "this tool" : tools}?`;
}

function summaryOf(rows: ApprovalRow[]): string {
  const approved = rows.filter((row) => row.decision?.approved).length;
  const rejected = rows.length - approved;
  if (approved > 0 && rejected > 0) return `You allowed ${approved} and denied ${rejected}`;
  const verb = approved > 0 ? "allowed" : "denied";
  if (rows.length === 1) return `You ${verb} it`;
  return rows.length === 2 ? `You ${verb} both` : `You ${verb} all ${rows.length}`;
}

// region Component

/** A tool approval: the prompt while `controls` are given, its record once they are not. */
export function ToolApprovalCard({
  rows,
  askedBy,
  controls,
  testId,
  dataKind,
}: {
  rows: ApprovalRow[];
  askedBy?: string;
  controls?: ApprovalControls;
  testId: string;
  dataKind?: string;
}) {
  const theme = useTheme();
  const discovered = useDiscoveredTools();
  // Rows with anything to open: arguments, or the tool's server and description.
  const withArgs = rows.filter((row) => hasArgs(row.tool) || discovered.has(row.tool.name)).map((row) => row.tool.id);
  const isDecided = !controls;
  const approved = rows.filter((row) => row.decision?.approved).length;
  const HeaderIcon = !isDecided ? ShieldAlert : approved === rows.length ? ShieldCheck : approved === 0 ? ShieldX : Shield;
  const headerColor = !isDecided
    ? theme.color.warningText
    : approved === rows.length
      ? theme.color.successText
      : approved === 0
        ? theme.color.dangerText
        : theme.color.warningText;
  const [openIds, setOpenIds] = useState(() => new Set(rows.map((row) => row.tool.id).filter((id) => openArgs.has(id))));

  const isAllOpen = withArgs.every((id) => openIds.has(id));
  const setArgsOpen = (ids: string[], open: boolean) => {
    for (const id of ids) {
      if (open) openArgs.add(id);
      else openArgs.delete(id);
    }
    setOpenIds((prev) => {
      const next = new Set(prev);
      for (const id of ids) {
        if (open) next.add(id);
        else next.delete(id);
      }
      return next;
    });
  };

  return (
    <div
      data-testid={testId}
      data-kind={dataKind}
      css={{
        display: "grid",
        gridTemplateColumns: "minmax(0, 1fr)",
        // A pending prompt: the warning border (3:1 on the page) over a faint warning tint; same box as the record.
        border: `1px solid ${isDecided ? theme.color.border : theme.color.warningBorder}`,
        borderRadius: theme.radius.md,
        background: isDecided ? theme.color.bgElevated : mix(theme.color.bgElevated, theme.color.warningBorder, 0.05),
        overflow: "hidden",
      }}
    >
      <div
        css={{
          display: "flex",
          alignItems: "center",
          gap: PAD,
          minHeight: 24,
          padding: `${PAD}px ${PAD}px 6px`,
          color: theme.color.text,
          fontSize: 13,
          fontWeight: 600,
        }}
      >
        <HeaderIcon size={ICON} aria-hidden css={{ flexShrink: 0, color: headerColor }} />
        {titleOf(rows.length, askedBy, isDecided)}
        <span css={{ marginInlineStart: "auto" }} />
        {/* Marks every row; Submit still sends, so a denial can carry a reason. */}
        {controls && rows.length > 1 ? (
          <div css={{ display: "flex", flexShrink: 0, marginBlock: -4 }}>
            {([true, false] as const).map((approved) => (
              <ApprovalButton
                key={String(approved)}
                kind="quiet"
                data-testid={approved ? "conversation-approval-allow-all" : "conversation-approval-deny-all"}
                icon={approved ? <Check size={ICON} aria-hidden /> : <X size={ICON} aria-hidden />}
                disabled={controls.isLocked}
                // A URL step is confirmed only by the person who opened its link.
                onClick={() => rows.forEach((row) => (approved && row.tool.urlElicitation ? null : controls.decide(row.tool.id, approved)))}
              >
                {approved ? "Allow all" : "Deny all"}
              </ApprovalButton>
            ))}
            <ApprovalButton
              kind="quiet"
              data-testid="conversation-approval-reset"
              icon={<RotateCcw size={ICON} aria-hidden />}
              disabled={controls.isLocked || rows.every((row) => row.decision === undefined)}
              onClick={(event) => {
                // Reset disables itself; focus stays in the header instead of dropping to the page.
                event.currentTarget.parentElement?.querySelector<HTMLElement>("[data-testid='conversation-approval-allow-all']")?.focus();
                controls.reset();
              }}
            >
              Reset
            </ApprovalButton>
          </div>
        ) : null}
        {withArgs.length > 1 ? (
          <ExpandAllButton
            testId="conversation-approval-expand-all"
            isAllOpen={isAllOpen}
            onClick={() => setArgsOpen(withArgs, !isAllOpen)}
            css={{ marginBlock: -4 }}
          />
        ) : null}
      </div>
      {/* Raised tiles, inset like the rows of an open tool group. */}
      <div css={{ display: "grid", gap: 6, padding: `6px ${theme.space(2)}`, minWidth: 0 }}>
        {rows.map((row, index) => (
          <Row
            key={row.tool.id}
            row={row}
            position={rows.filter((other) => other.tool.name === row.tool.name).length > 1 ? index + 1 : undefined}
            discovered={discovered.get(row.tool.name)}
            controls={controls}
            hasChoices={rows.length > 1}
            isOpen={openIds.has(row.tool.id)}
            onToggle={() => setArgsOpen([row.tool.id], !openIds.has(row.tool.id))}
          />
        ))}
      </div>
      <div
        data-testid="conversation-approval-footer"
        css={{
          display: "flex",
          alignItems: "center",
          flexWrap: "wrap",
          gap: theme.space(2),
          // 28px buttons, 16px padding and the border, in both states.
          minHeight: 45,
          boxSizing: "border-box",
          padding: `${theme.space(2)} ${PAD}px`,
          borderTop: `1px solid ${theme.color.border}`,
          fontSize: 13,
        }}
      >
        {controls ? (
          <>
            <div css={{ display: "flex", flexWrap: "wrap", justifyContent: "flex-end", gap: theme.space(2), marginInlineStart: "auto" }}>
              {controls.secondary}
              {controls.actions}
            </div>
          </>
        ) : (
          <span data-testid="conversation-approval-summary" css={{ color: theme.color.text }}>
            {summaryOf(rows)}
          </span>
        )}
      </div>
    </div>
  );
}

/** One tool, laid out like a tool-call row: icon and name, then its status or Allow/Deny at the right end. */
function Row({
  row,
  position,
  discovered,
  controls,
  hasChoices,
  isOpen,
  onToggle,
}: {
  row: ApprovalRow;
  /** Set when another row has the same tool name, to tell their labels apart. */
  position?: number;
  discovered?: ToolsResponse;
  controls?: ApprovalControls;
  hasChoices: boolean;
  isOpen: boolean;
  onToggle: () => void;
}) {
  const theme = useTheme();
  const tile = useNestedTile();
  const { tool, decision } = row;
  const state = decision === undefined ? "pending" : decision.approved ? "approved" : "rejected";
  // Layout effect: the prompt's unmount cleanup runs before the outcome tag's mount effect reads it.
  const choicesRef = useRef<HTMLDivElement>(null);
  // With row buttons, the reason opens in a popover from Deny, so nothing below shifts.
  const [isReasonOpen, setReasonOpen] = useState(false);
  const reasonRef = useRef<HTMLDivElement>(null);
  const hasControls = Boolean(controls);
  useLayoutEffect(() => {
    if (!hasControls) return;
    const choices = choicesRef.current;
    return () => {
      const now = Date.now();
      for (const [id, closed] of promptClosed) if (now - closed.at >= REPLACED_WITHIN_MS) promptClosed.delete(id);
      const chosen = choices?.querySelector("[aria-pressed='true']");
      promptClosed.set(tool.id, { at: now, right: chosen?.getBoundingClientRect().right });
    };
  }, [hasControls, tool.id]);
  const line = (
    <>
      <StatusIcon state={state} label={outcomeLabel(state, tool)} />
      <span
        data-testid={controls ? "conversation-approval-tool" : undefined}
        css={{ color: theme.color.text, fontFamily: theme.font.mono, fontSize: 12, overflowWrap: "anywhere" }}
      >
        {tool.name || "Tool"}
      </span>
    </>
  );
  const lineCss = {
    position: "relative",
    display: "flex",
    flex: 1,
    alignItems: "flex-start",
    gap: PAD,
    minWidth: 0,
    minHeight: 36,
    padding: `${theme.space(2)} ${PAD}px`,
    border: "none",
    borderRadius: 0,
    background: "transparent",
    font: "inherit",
    fontSize: 13,
    lineHeight: "20px",
    textAlign: "start",
  } as const;
  const chevronCss = { flexShrink: 0, marginTop: 3, marginInlineEnd: -6, color: theme.color.textMuted, transform: isOpen ? "rotate(90deg)" : undefined };

  return (
    <div
      data-testid="conversation-approval-row"
      data-tool-id={tool.id}
      data-decision={state}
      css={{ display: "grid", minWidth: 0 }}
    >
      {/* The tile and its open details share one frame; the details sit a step down. */}
      <div css={{ display: "grid", minWidth: 0, borderRadius: theme.radius.sm, boxShadow: `inset 0 0 0 1px ${theme.color.border}`, background: tile.detailsBg }}>
      {/* The tile of a nested tool row; it lights up when its toggle is hovered or pressed. */}
      <div
        css={{
          display: "flex",
          gap: theme.space(2),
          minWidth: 0,
          ...tile.rest,
          ...(isOpen ? { borderEndStartRadius: 0, borderEndEndRadius: 0 } : null),
          "&:has(> button[aria-expanded]:hover)": { background: tile.hoverBg },
          "&:has(> button[aria-expanded]:active)": { background: tile.pressBg },
        }}
      >
        {hasArgs(tool) || discovered ? (
          <button
            type="button"
            aria-expanded={isOpen}
            onClick={onToggle}
            css={{
              ...lineCss,
              cursor: "pointer",
              transition: "none",
              "&:focus-visible": { outline: `2px solid ${theme.color.borderHover}`, outlineOffset: -2 },
            }}
          >
            <ChevronRight size={ICON} aria-hidden css={chevronCss} />
            {line}
            <span css={visuallyHidden}>{isOpen ? "Hide details" : "Show details"}</span>
          </button>
        ) : (
          <div css={lineCss}>
            <span css={{ width: ICON, flexShrink: 0, marginInlineEnd: -6 }} />
            {line}
          </div>
        )}
        {!controls && state !== "pending" ? (
          // In the same slot as the buttons, so it lands where the chosen one was.
          <div css={{ display: "flex", alignSelf: "center", marginInlineEnd: theme.space(1), flexShrink: 0 }}>
            <ApprovalOutcomeTag tool={tool} approved={state === "approved"} />
          </div>
        ) : hasChoices ? (
          <div ref={choicesRef} css={{ display: "flex", alignSelf: "center", gap: theme.space(1), marginInlineEnd: theme.space(1), flexShrink: 0 }}>
            <ApprovalButton
              kind="allow"
              isOn={state === "approved"}
              isOff={state === "rejected"}
              icon={<Check size={ICON} aria-hidden />}
              disabled={controls?.isLocked}
              onClick={() => controls?.decide(tool.id, true)}
            >
              {tool.urlElicitation ? "Done" : "Allow"}
            </ApprovalButton>
            <ConfigProvider theme={{ token: { motion: false } }}>
              <Popover
                open={Boolean(controls) && state === "rejected" && isReasonOpen}
                onOpenChange={setReasonOpen}
                // Mounted in a portal after the click, so autoFocus misses it; focus once shown.
                afterOpenChange={(open) => open && reasonRef.current?.querySelector("textarea")?.focus()}
                trigger="click"
                placement="bottomRight"
                arrow={false}
                title="Reason (optional)"
                content={
                  controls ? (
                    <div
                      ref={reasonRef}
                      css={{ width: 300, maxWidth: "calc(100vw - 32px)" }}
                      // Enter or Escape closes it back to Deny; Shift+Enter is a new line.
                      onKeyDown={(event) => {
                        if (event.key !== "Escape" && (event.key !== "Enter" || event.shiftKey)) return;
                        event.preventDefault();
                        setReasonOpen(false);
                        choicesRef.current?.querySelectorAll("button")[1]?.focus();
                      }}
                    >
                      {controls.reasonField(tool)}
                    </div>
                  ) : null
                }
              >
                <ApprovalButton
                  kind="deny"
                  isOn={state === "rejected"}
                  isOff={state === "approved"}
                  icon={<X size={ICON} aria-hidden />}
                  disabled={controls?.isLocked}
                  onClick={() => controls?.decide(tool.id, false)}
                >
                  Deny
                </ApprovalButton>
              </Popover>
            </ConfigProvider>
            {/* Its space is kept while hidden, so choosing doesn't shift the row. */}
            <ConfigProvider theme={{ token: { motion: false } }}>
              <Tooltip title="Reset">
                <ApprovalButton
                  kind="quiet"
                  aria-label={`Reset ${tool.name || "tool"}${position ? ` (row ${position})` : ""}`}
                  data-testid={`conversation-approval-clear-${tool.id}`}
                  icon={<RotateCcw size={ICON} aria-hidden />}
                  disabled={controls?.isLocked || state === "pending"}
                  onClick={() => {
                    // This button hides once cleared, so focus moves to the row's Allow.
                    choicesRef.current?.querySelector("button")?.focus();
                    controls?.clear(tool.id);
                  }}
                  css={{ visibility: state === "pending" ? "hidden" : undefined }}
                />
              </Tooltip>
            </ConfigProvider>
          </div>
        ) : null}
      </div>
      <Collapse open={isOpen} lazy>
        <div css={{ display: "grid", gap: theme.space(2), padding: `${discovered ? 9 : 6}px ${PAD}px ${theme.space(3)} ${NAME_INDENT}px`, minWidth: 0 }}>
          {discovered ? <ToolInfo tool={discovered} /> : null}
          {hasArgs(tool) ? <Payload label="Arguments" testId="conversation-approval-args" body={stableJson(tool.args)} /> : null}
        </div>
      </Collapse>
      </div>
      {controls?.rowExtra ? controls.rowExtra(tool) : null}
      {controls ? (
        // A lone tool has no row buttons, so its reason slides open under the row.
        <Collapse open={!hasChoices && state === "rejected"} lazy>
          <div css={{ padding: `${theme.space(1)} ${PAD}px ${theme.space(2)} ${NAME_INDENT}px`, minWidth: 0 }}>
            {controls.reasonField(tool)}
          </div>
        </Collapse>
      ) : state === "rejected" ? (
        <div css={{ padding: `${theme.space(1)} ${PAD}px ${theme.space(2)} ${NAME_INDENT}px`, minWidth: 0 }}>
          {(
            <div
              data-testid="conversation-approval-reason"
              css={[reasonBoxCss(theme), { color: decision?.rejectionReason ? theme.color.text : theme.color.textMuted }]}
            >
              {decision?.rejectionReason || "No reason given"}
            </div>
          )}
        </div>
      ) : null}
    </div>
  );
}

/** A decided tool's Allowed or Denied tag; it slides in from the chosen button when it replaces a prompt. */
export function ApprovalOutcomeTag({ tool, approved }: { tool: HitlTool; approved: boolean }) {
  const tagRef = useRef<HTMLSpanElement>(null);
  useLayoutEffect(() => {
    const closed = promptClosed.get(tool.id);
    promptClosed.delete(tool.id);
    const tag = tagRef.current;
    if (!tag || !closed || Date.now() - closed.at >= REPLACED_WITHIN_MS) return;
    if (window.matchMedia("(prefers-reduced-motion: reduce)").matches) return;
    // From the chosen button's spot; a single tool had no buttons, so it fades in.
    const dx = closed.right === undefined ? 0 : closed.right - tag.getBoundingClientRect().right;
    const from = closed.right === undefined ? { opacity: 0 } : { transform: `translateX(${dx}px)` };
    tag.animate?.([from, { opacity: 1, transform: "none" }], { duration: 180, easing: "ease-out" });
  }, [tool.id]);
  const state = approved ? "approved" : "rejected";
  return (
    <ConfigProvider theme={{ token: { motion: false } }}>
      <Tooltip title={outcomeNote(state, tool)} placement="left">
        <ApprovalOutcome
          ref={tagRef}
          data-testid="conversation-approval-outcome"
          kind={approved ? "allow" : "deny"}
          icon={approved ? <Check size={ICON} aria-hidden /> : <X size={ICON} aria-hidden />}
        >
          {outcomeLabel(state, tool)}
        </ApprovalOutcome>
      </Tooltip>
    </ConfigProvider>
  );
}

/** Where a tool comes from, linked, and its description, two lines at most until the reader asks for the rest. */
export function ToolInfo({ tool }: { tool: ToolsResponse }) {
  const theme = useTheme();
  const location = useLocation();
  const [namespace, name] = tool.server_name.split("/", 2);
  const text = tool.description;
  const ref = useRef<HTMLDivElement>(null);
  const [isOpen, setOpen] = useState(false);
  const [isClipped, setClipped] = useState(false);
  useLayoutEffect(() => {
    const el = ref.current;
    // Measured only while clamped; once open it keeps its "See less".
    if (!el || isOpen || typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver(() => setClipped(el.scrollHeight > el.clientHeight + 1));
    observer.observe(el);
    return () => observer.disconnect();
  }, [isOpen]);
  return (
    <div css={{ display: "grid", justifyItems: "start", gap: 2, color: theme.color.textMuted, fontSize: 12, lineHeight: 1.5 }}>
      <div css={{ color: theme.color.text, fontWeight: 600 }}>MCP server</div>
      {/* Opens the server's page searched to this tool; a name without a namespace has no page to open. */}
      {name === undefined ? (
        <span css={{ fontFamily: theme.font.mono, color: theme.color.text }}>{tool.server_name}</span>
      ) : (
      <ResourceLink
        mono
        to={mcpServerTo({ namespace, name, groupKind: tool.group_kind }, tool.id)}
        state={backLinkState(location, "Conversation")}
        icon={resourceIcons.mcpServer}
        aria-label={`Open ${tool.id} on MCP server ${tool.server_name}`}
        data-testid="conversation-approval-server"
      >
        {tool.server_name}
      </ResourceLink>
      )}
      {text ? <div css={{ color: theme.color.text, fontWeight: 600, marginTop: 7 }}>Description</div> : null}
      <div
        ref={ref}
        data-testid="conversation-approval-description"
        css={isOpen ? undefined : { display: "-webkit-box", WebkitLineClamp: 2, WebkitBoxOrient: "vertical", overflow: "hidden" }}
      >
        {text}
      </div>
      {isClipped ? (
        <button
          type="button"
          aria-expanded={isOpen}
          onClick={() => setOpen(!isOpen)}
          css={{
            padding: 0,
            border: "none",
            background: "none",
            color: theme.color.primaryText,
            font: "inherit",
            cursor: "pointer",
            "&:hover": { textDecoration: "underline" },
            "&:active": { opacity: 0.7 },
            "&:focus-visible": { outline: `2px solid ${theme.color.borderHover}`, outlineOffset: 2 },
          }}
        >
          {isOpen ? "See less" : "See more"}
        </button>
      ) : null}
    </div>
  );
}

function outcomeLabel(state: "pending" | "approved" | "rejected", tool: HitlTool): string {
  if (state === "pending") return "Needs approval";
  if (state === "rejected") return "Denied";
  return tool.urlElicitation ? "Done" : "Allowed";
}

function outcomeNote(state: "approved" | "rejected", tool: HitlTool): string {
  // Decisions don't record who made them, so this can't name the person.
  if (state === "approved" && tool.urlElicitation) return "A user completed the requested step.";
  return `A user ${state === "approved" ? "allowed" : "denied"} the request to run this tool.`;
}

function StatusIcon({ state, label }: { state: "pending" | "approved" | "rejected"; label: string }) {
  const theme = useTheme();
  // Centred on the 20px first line.
  const props = { size: ICON, "aria-hidden": true } as const;
  const icon =
    state === "approved" ? <Check {...props} css={{ color: theme.color.successText }} />
    : state === "rejected" ? <Ban {...props} css={{ color: theme.color.dangerText }} />
    : <CircleDashed {...props} css={{ color: theme.color.warningText }} />;
  // The icon is the row's only status, so it names it on hover and to screen readers.
  return (
    <ConfigProvider theme={{ token: { motion: false } }}>
      <Tooltip title={label}>
        <span role="img" aria-label={label} data-testid="conversation-approval-status" css={{ display: "inline-flex", flexShrink: 0, marginTop: 3 }}>
          {icon}
        </span>
      </Tooltip>
    </ConfigProvider>
  );
}

/** The per-row padding for content under a tool's name, for callers adding their own lines. */
export const APPROVAL_NESTED_PADDING = `4px ${PAD}px 8px ${NAME_INDENT}px`;
