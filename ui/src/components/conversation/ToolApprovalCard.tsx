import { useState, type ReactNode } from "react";
import { useTheme, type Theme } from "@emotion/react";
import { Ban, Check, ChevronRight, CircleDashed, Shield, ShieldAlert, ShieldCheck, ShieldX, X } from "lucide-react";
import type { HitlTool, ToolApprovalDecision } from "@/api";
import { visuallyHidden } from "@/theme/visuallyHidden";
import { ApprovalButton } from "./ApprovalButton";
import { Payload } from "./ToolCallCard";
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

  return (
    <div
      data-testid={testId}
      data-kind={dataKind}
      css={{
        display: "grid",
        gridTemplateColumns: "minmax(0, 1fr)",
        border: `1px solid ${theme.color.border}`,
        borderRadius: theme.radius.md,
        background: theme.color.bgElevated,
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
      </div>
      <div css={{ display: "grid", paddingBlock: theme.space(1), minWidth: 0 }}>
        {rows.map((row) => (
          <Row key={row.tool.id} row={row} controls={controls} hasChoices={rows.length > 1} />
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
function Row({ row, controls, hasChoices }: { row: ApprovalRow; controls?: ApprovalControls; hasChoices: boolean }) {
  const theme = useTheme();
  const { tool, decision } = row;
  const [isOpen, setOpen] = useState(() => openArgs.has(tool.id));
  const hasArgs = Object.keys(tool.args ?? {}).length > 0;
  const state = decision === undefined ? "pending" : decision.approved ? "approved" : "rejected";
  const toggle = () => {
    if (isOpen) openArgs.delete(tool.id);
    else openArgs.add(tool.id);
    setOpen(!isOpen);
  };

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
    minHeight: 28,
    paddingBlock: theme.space(1),
    paddingInline: PAD - 4,
    border: "none",
    borderRadius: theme.radius.sm,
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
      css={{ display: "grid", gap: theme.space(1), minWidth: 0 }}
    >
      <div css={{ display: "flex", alignItems: "center", gap: theme.space(2), minHeight: 36, paddingInline: 4, minWidth: 0 }}>
        {hasArgs ? (
          <button
            type="button"
            aria-expanded={isOpen}
            onClick={toggle}
            css={{
              ...lineCss,
              cursor: "pointer",
              transition: "none",
              "&:hover": { background: theme.color.rowHoverBg },
              "&:active": { background: theme.color.rowPressBg },
              "&:focus-visible": { outline: `2px solid ${theme.color.borderHover}`, outlineOffset: 1 },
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
          <div css={{ display: "flex", gap: theme.space(1), marginInlineEnd: PAD - 4, flexShrink: 0 }}>
            <ApprovalButton
              kind="allow"
              isOn={state === "approved"}
              isOff={state === "rejected"}
              icon={<Check size={ICON} aria-hidden />}
              disabled={!controls || controls.isLocked}
              onClick={() => controls?.decide(tool.id, true)}
            >
              {tool.urlElicitation ? "Done" : "Allow"}
            </ApprovalButton>
            <ApprovalButton
              kind="deny"
              isOn={state === "rejected"}
              isOff={state === "approved"}
              icon={<X size={ICON} aria-hidden />}
              disabled={!controls || controls.isLocked}
              onClick={() => controls?.decide(tool.id, false)}
            >
              Deny
            </ApprovalButton>
          </div>
        ) : null}
      </div>
      {isOpen ? (
        <div css={{ padding: `0 ${PAD}px ${theme.space(2)} ${NAME_INDENT}px`, minWidth: 0 }}>
          <Payload label="Arguments" testId="conversation-approval-args" body={stableJson(tool.args)} />
        </div>
      ) : null}
      {controls?.rowExtra ? controls.rowExtra(tool) : null}
      {state === "rejected" ? (
        <div css={{ padding: `0 ${PAD}px ${theme.space(2)} ${NAME_INDENT}px`, minWidth: 0 }}>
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
export const APPROVAL_NESTED_PADDING = `0 ${PAD}px ${8}px ${NAME_INDENT}px`;
