import type { Agent } from "@/api";
import type { AgentTemplateSpec } from "@/api/domain/agentTemplates";
import type { AgentTemplateDraft } from "@/components/agent-template-form/agentTemplateDraft";
import { halfway } from "@/theme/theme";
import { useTheme } from "@emotion/react";
import { Alert, Button, Checkbox, ConfigProvider, Tag, Typography } from "antd";
import { Ban, CircleCheck, CircleX, Eye, LoaderCircle, Plus, RotateCw, type LucideIcon } from "lucide-react";
import { useId, type MouseEvent, type ReactNode } from "react";
import { isPending, type CreateOutcome, type ItemStatus } from "../quickstartExamples";

const { Text } = Typography;

export type StepKey = "harness" | "model" | "templates" | "agents";

/** What a row's Details button shows: the existing resource, or the one Create would make. */
export type ItemDetails =
  | { kind: "template"; name: string; spec: AgentTemplateSpec; draft: AgentTemplateDraft }
  | { kind: "agent"; agent: Agent };

export interface Item {
  id: string;
  step: StepKey;
  title: string;
  description: string;
  status: ItemStatus;
  preselected: boolean;
  /** The built-in skill a template brings. */
  skill?: { name: string; summary: string };
  create: () => Promise<unknown>;
  details?: () => ItemDetails | undefined;
}

/** Matches `createLabel`: a retry icon when every item has already been tried. */
export function CreateIcon({ items }: { items: Item[] }) {
  const retry = items.length > 0 && items.every((item) => item.status.kind === "done");
  return retry ? <RotateCw size={14} aria-hidden /> : <Plus size={14} aria-hidden />;
}

/** The list's toolbar: the picked count with Select all and Select none, and a button that opens a create form. */
export function SelectionBar({
  items,
  isChosen,
  onSelect,
  createLabel,
  createTestId,
  onCreate,
}: {
  items: Item[];
  isChosen: (item: Item) => boolean;
  onSelect: (items: Item[], value: boolean) => void;
  createLabel: string;
  createTestId: string;
  onCreate: () => void;
}) {
  const theme = useTheme();
  const { color } = theme;
  const accentPress = `color-mix(in srgb, ${color.accentBg} 64%, ${color.accentBorder})`;
  const pending = items.filter((item) => isPending(item.status));
  const selected = pending.filter(isChosen).length;
  return (
    <div
      data-testid="quickstart-selection-bar"
      css={{ display: "flex", flexWrap: "wrap", alignItems: "center", justifyContent: "space-between", gap: theme.space(2) }}
    >
      {pending.length > 0 ? (
        <div css={{ display: "flex", flexWrap: "wrap", alignItems: "center", gap: theme.space(3) }}>
          <Text data-testid="quickstart-selected-count" css={{ color: theme.color.textMuted, fontVariantNumeric: "tabular-nums" }}>
            {selected} of {pending.length} selected
          </Text>
          <div css={{ display: "flex", gap: theme.space(2) }}>
            <Button size="small" data-testid="quickstart-select-all" disabled={selected === pending.length} onClick={() => onSelect(pending, true)}>
              Select all
            </Button>
            <Button size="small" data-testid="quickstart-select-none" disabled={selected === 0} onClick={() => onSelect(pending, false)}>
              Select none
            </Button>
          </div>
        </div>
      ) : null}
      <Button
        size="small"
        icon={<Plus size={14} aria-hidden />}
        data-testid={createTestId}
        onClick={onCreate}
        css={{
          marginLeft: "auto",
          // Accent-tinted, so it reads as the bar's action without competing with the primary Create below.
          "&&": { background: color.accentBg, borderColor: color.accentBorder, color: color.accentText },
          "&&:hover": { background: halfway(color.accentBg, accentPress), color: color.accentText },
          "&&:active": { background: accentPress, color: color.accentText },
        }}
      >
        {createLabel}
      </Button>
    </div>
  );
}

export function ItemList({
  items,
  isChosen,
  busy,
  onToggle,
  onDetails,
  action,
}: {
  items: Item[];
  isChosen: (item: Item) => boolean;
  busy: string[];
  onToggle: (id: string, value: boolean) => void;
  /** Opens the details of an item that has them. */
  onDetails?: (item: Item) => void;
  /** A control shown at the end of every row, such as the button that creates it. */
  action?: ReactNode;
}) {
  return (
    // The tick changes in one frame when a row locks, instead of fading out.
    <ConfigProvider theme={{ components: { Checkbox: { motionDurationFast: "0s", motionDurationMid: "0s", motionDurationSlow: "0s" } } }}>
      <div css={{ display: "grid", gap: 8 }}>
        {items.map((item) => (
          <ItemRow
            key={item.id}
            item={item}
            checked={isPending(item.status) && isChosen(item)}
            creating={busy.includes(item.id)}
            disabled={!isPending(item.status)}
            onToggle={(value) => onToggle(item.id, value)}
            onDetails={onDetails && item.details ? () => onDetails(item) : undefined}
            action={action}
          />
        ))}
      </div>
    </ConfigProvider>
  );
}

function ItemRow({
  item,
  checked,
  creating,
  disabled,
  onToggle,
  onDetails,
  action,
}: {
  item: Item;
  checked: boolean;
  creating: boolean;
  disabled: boolean;
  onToggle: (value: boolean) => void;
  onDetails?: () => void;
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
  const badge = <StatusBadge id={`${id}-status`} status={item.status} creating={creating} testId={`${testId}-status`} />;
  const stop = (event: MouseEvent) => event.stopPropagation();
  // The status takes the action's place while creating, so the row shows one state at a time.
  const shownAction = creating ? undefined : action;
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
      <span onClick={stop} css={{ marginTop: 2 }}>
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
      {shownAction || onDetails ? (
        <div
          onClick={stop}
          css={{
            display: "flex",
            alignItems: "center",
            gap: theme.space(3),
            alignSelf: "center",
            cursor: "default",
            "@media (max-width: 640px)": { gridColumn: "2" },
          }}
        >
          {/* Beside a create button the empty slot would only squeeze the text; the status takes the button's place. */}
          {shownAction && item.status.kind === "new" ? null : badge}
          {onDetails ? (
            <Button
              size="small"
              icon={<Eye size={14} aria-hidden />}
              aria-label={`Details of ${item.title}`}
              data-testid={`${testId}-details`}
              onClick={onDetails}
            >
              Details
            </Button>
          ) : null}
          {shownAction}
        </div>
      ) : (
        badge
      )}
    </div>
  );
}

/** State as icon and text together, never colour alone. */
function StatusBadge({ id, status, creating, testId }: { id: string; status: ItemStatus; creating: boolean; testId: string }) {
  const { color } = useTheme();
  const slot = {
    display: "inline-flex",
    alignItems: "center",
    justifyContent: "flex-end",
    alignSelf: "center",
    gap: 6,
    // As wide as the longest state, "Could not create", so a state change never rewraps the row's text.
    minWidth: "9.5em",
    whiteSpace: "nowrap",
    fontSize: 13,
    gridColumn: "auto",
    "@media (max-width: 640px)": { gridColumn: "2", justifyContent: "flex-start", alignSelf: "start" },
  } as const;
  const badge = (Icon: LucideIcon, text: string, ink: string) => (
    <span id={id} data-testid={testId} css={{ ...slot, color: ink }}>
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
  return <span id={id} data-testid={testId} css={slot} />;
}

/** The step's last run: how many failed, and why when it was a refusal. */
export function Results({ outcomes }: { outcomes: CreateOutcome[] }) {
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
