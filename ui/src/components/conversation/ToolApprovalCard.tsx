import { useId, useState, type ReactElement, type ReactNode } from "react";
import { useTheme, type Theme } from "@emotion/react";
import { Ban, Check, ChevronRight, CircleDashed, Shield, ShieldAlert, ShieldCheck, ShieldX, X } from "lucide-react";
import { ConfigProvider, Tooltip } from "antd";
import type { HitlTool, ToolApprovalDecision } from "@/api";
import { visuallyHidden } from "@/theme/visuallyHidden";
import { ApprovalButton } from "./ApprovalButton";
import { Collapse, ExpandAllButton } from "./Collapse";
import { Payload } from "./ToolCallCard";
import { mix, useNestedTile } from "./markdownPalette";
import { stableJson } from "./stableJson";

export type ApprovalRow = { tool: HitlTool; decision?: ToolApprovalDecision };

/** The prompt's controls. Without them the card is the read-only record. */
export type ApprovalControls = {
  /** Chooses one row's outcome; rows show Allow and Deny when there are several. */
  decide: (toolId: string, approved: boolean) => void;
  isLocked: boolean;
  rowExtra?: (tool: HitlTool) => ReactNode;
  reasonField: (tool: HitlTool) => ReactNode;
  secondary: ReactNode;
  actions: ReactNode;
};

// region Styles

/** Every icon sits PAD from its edge and PAD from its text; nested lines start under the name. */
const PAD = 12;
const ICON = 14;
const NAME_INDENT = PAD + ICON + PAD;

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

const LOCKED_NOTE = "You already decided this. It can't be changed.";

const hasArgs = (tool: HitlTool) => Object.keys(tool.args ?? {}).length > 0;

function titleOf(count: number, askedBy: string | undefined, isDecided: boolean): string {
  const tools = count === 1 ? "a tool" : `${count} tools`;
  if (isDecided) return `${askedBy ?? "The agent"} asked to run ${tools}`;
  return `Allow ${askedBy ?? "the agent"} to run ${count === 1 ? "this tool" : tools}?`;
}

function summaryOf(rows: ApprovalRow[]): string {
  const approved = rows.filter((row) => row.decision?.approved).length;
  const rejected = rows.length - approved;
  if (approved > 0 && rejected > 0) return `You approved ${approved} and rejected ${rejected}`;
  const verb = approved > 0 ? "approved" : "rejected";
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
  const isDecided = !controls;
  const approved = rows.filter((row) => row.decision?.approved).length;
  const HeaderIcon = !isDecided ? ShieldAlert : approved === rows.length ? ShieldCheck : approved === 0 ? ShieldX : Shield;
  const headerColor = !isDecided
    ? theme.color.warningText
    : approved === rows.length
      ? theme.color.successText
      : approved === 0
        ? theme.color.dangerText
        : theme.color.textMuted;
  const lockedId = useId();
  const [openIds, setOpenIds] = useState(() => new Set(rows.map((row) => row.tool.id).filter((id) => openArgs.has(id))));
  const withArgs = rows.filter((row) => hasArgs(row.tool)).map((row) => row.tool.id);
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
          padding: `${PAD}px ${PAD}px ${theme.space(1)}`,
          color: theme.color.text,
          fontSize: 13,
          fontWeight: 600,
        }}
      >
        <HeaderIcon size={ICON} aria-hidden css={{ flexShrink: 0, color: headerColor }} />
        {titleOf(rows.length, askedBy, isDecided)}
        {withArgs.length > 1 ? (
          <ExpandAllButton
            testId="conversation-approval-expand-all"
            isAllOpen={isAllOpen}
            onClick={() => setArgsOpen(withArgs, !isAllOpen)}
            css={{ marginInlineStart: "auto", fontWeight: 400 }}
          />
        ) : null}
      </div>
      {/* A decided choice is described once, for every locked Allow and Deny. */}
      {isDecided ? (
        <span id={lockedId} css={visuallyHidden}>
          {LOCKED_NOTE}
        </span>
      ) : null}
      {/* Raised tiles, inset like the rows of an open tool group. */}
      <div css={{ display: "grid", gap: theme.space(1), padding: `${theme.space(1)} ${theme.space(2)}`, minWidth: 0 }}>
        {rows.map((row) => (
          <Row
            key={row.tool.id}
            row={row}
            controls={controls}
            hasChoices={rows.length > 1}
            isOpen={openIds.has(row.tool.id)}
            onToggle={() => setArgsOpen([row.tool.id], !openIds.has(row.tool.id))}
            lockedId={isDecided ? lockedId : undefined}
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
            {controls.secondary}
            <div css={{ display: "flex", gap: theme.space(2), marginInlineStart: "auto" }}>{controls.actions}</div>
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
  controls,
  hasChoices,
  isOpen,
  onToggle,
  lockedId,
}: {
  row: ApprovalRow;
  controls?: ApprovalControls;
  hasChoices: boolean;
  isOpen: boolean;
  onToggle: () => void;
  /** Set on the record: Allow and Deny are locked, described by this element and a tooltip. */
  lockedId?: string;
}) {
  const theme = useTheme();
  const tile = useNestedTile();
  const { tool, decision } = row;
  const state = decision === undefined ? "pending" : decision.approved ? "approved" : "rejected";
  const choice = (button: ReactElement) =>
    lockedId ? (
      // Motion off: tooltips appear without an open animation.
      <ConfigProvider theme={{ token: { motion: false } }}>
        <Tooltip title={LOCKED_NOTE} trigger={["hover", "focus"]}>
          {button}
        </Tooltip>
      </ConfigProvider>
    ) : (
      button
    );
  const lock = lockedId ? { "aria-disabled": true, "aria-describedby": lockedId } : { disabled: controls?.isLocked };

  const line = (
    <>
      <StatusIcon state={state} />
      <span
        data-testid={controls ? "conversation-approval-tool" : undefined}
        css={{ color: theme.color.text, fontFamily: theme.font.mono, fontSize: 12, overflowWrap: "anywhere" }}
      >
        {tool.name || "Tool"}
      </span>
      {/* Allow and Deny say the status themselves where they show. */}
      <span
        css={{
          marginInlineStart: "auto",
          color: state === "rejected" ? theme.color.dangerText : state === "approved" ? theme.color.successText : theme.color.textMuted,
          fontSize: 12,
          whiteSpace: "nowrap",
        }}
      >
        {hasChoices ? null : state === "pending" ? "needs approval" : state}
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
  const chevronCss = { flexShrink: 0, marginTop: 3, color: theme.color.textMuted, transform: isOpen ? "rotate(90deg)" : undefined };

  return (
    <div
      data-testid="conversation-approval-row"
      data-tool-id={tool.id}
      data-decision={state}
      css={{ display: "grid", minWidth: 0 }}
    >
      {/* The tile of a nested tool row; it lights up when its toggle is hovered or pressed. */}
      <div
        css={{
          display: "flex",
          gap: theme.space(2),
          minWidth: 0,
          ...tile.rest,
          "&:has(> button[aria-expanded]:hover)": { background: tile.hoverBg },
          "&:has(> button[aria-expanded]:active)": { background: tile.pressBg },
        }}
      >
        {hasArgs(tool) ? (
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
            {line}
            <span css={visuallyHidden}>{isOpen ? "Hide arguments" : "Show arguments"}</span>
            <ChevronRight size={ICON} aria-hidden css={chevronCss} />
          </button>
        ) : (
          <div css={lineCss}>
            {line}
            <span css={{ width: ICON, flexShrink: 0 }} />
          </div>
        )}
        {hasChoices ? (
          <div css={{ display: "flex", alignSelf: "center", gap: theme.space(1), marginInlineEnd: theme.space(2), flexShrink: 0 }}>
            {choice(
              <ApprovalButton
                kind="allow"
                isOn={state === "approved"}
                isOff={state === "rejected"}
                icon={<Check size={ICON} aria-hidden />}
                {...lock}
                onClick={() => controls?.decide(tool.id, true)}
              >
                {tool.urlElicitation ? "Done" : "Allow"}
              </ApprovalButton>,
            )}
            {choice(
              <ApprovalButton
                kind="deny"
                isOn={state === "rejected"}
                isOff={state === "approved"}
                icon={<X size={ICON} aria-hidden />}
                {...lock}
                onClick={() => controls?.decide(tool.id, false)}
              >
                Deny
              </ApprovalButton>,
            )}
          </div>
        ) : null}
      </div>
      <Collapse open={isOpen} lazy>
        <div css={{ padding: `${theme.space(1)} ${PAD}px ${theme.space(2)} ${NAME_INDENT}px`, minWidth: 0 }}>
          <Payload label="Arguments" testId="conversation-approval-args" body={stableJson(tool.args)} />
        </div>
      </Collapse>
      {controls?.rowExtra ? controls.rowExtra(tool) : null}
      {state === "rejected" ? (
        <div css={{ padding: `${theme.space(1)} ${PAD}px ${theme.space(2)} ${NAME_INDENT}px`, minWidth: 0 }}>
          {controls ? (
            controls.reasonField(tool)
          ) : (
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

function StatusIcon({ state }: { state: "pending" | "approved" | "rejected" }) {
  const theme = useTheme();
  // Centred on the 20px first line.
  const props = { size: ICON, "aria-hidden": true } as const;
  const at = { flexShrink: 0, marginTop: 3 };
  if (state === "approved") return <Check {...props} css={{ ...at, color: theme.color.successText }} />;
  if (state === "rejected") return <Ban {...props} css={{ ...at, color: theme.color.dangerText }} />;
  return <CircleDashed {...props} css={{ ...at, color: theme.color.textMuted }} />;
}

/** The per-row padding for content under a tool's name, for callers adding their own lines. */
export const APPROVAL_NESTED_PADDING = `4px ${PAD}px 8px ${NAME_INDENT}px`;
