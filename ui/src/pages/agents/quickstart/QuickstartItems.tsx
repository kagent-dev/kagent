import type { Agent } from "@/api";
import type { AgentTemplateSpec } from "@/api/domain/agentTemplates";
import type { AgentTemplateDraft } from "@/components/agent-template-form/agentTemplateDraft";
import { halfway } from "@/theme/theme";
import { useTheme } from "@emotion/react";
import { Alert, Button, Radio, Tag, Tooltip, Typography } from "antd";
import { Ban, CircleCheck, CircleX, Eye, LoaderCircle, Plus, RotateCw, type LucideIcon } from "lucide-react";
import { useId, type KeyboardEvent, type ReactNode } from "react";
import { isPending, isPresent, unavailableReason, type CreateOutcome, type ItemStatus } from "../quickstartExamples";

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
  /** The built-in skill a template brings. */
  skill?: { name: string; summary: string };
  create: () => Promise<unknown>;
  details?: () => ItemDetails | undefined;
}

export const SKILL_TOOLTIP = "Built into kagent. The kagent-tools image ships this skill, so there's nothing to install.";

/** One width for a row's create button and the status that replaces it, so the row never reflows. */
const SLOT_WIDTH = 140;
const SELECTED_WIDTH = 80;

/** A retry icon when every item has already been tried. */
export function CreateIcon({ items }: { items: Item[] }) {
  const retry = items.length > 0 && items.every((item) => item.status.kind === "done");
  return retry ? <RotateCw size={14} aria-hidden /> : <Plus size={14} aria-hidden />;
}

/** The list's toolbar: a button that opens the step's create form, with an optional line above it. */
export function FormBar({ label, testId, onOpen, help }: { label: string; testId: string; onOpen: () => void; help?: string }) {
  const theme = useTheme();
  return (
    <div data-testid="quickstart-toolbar" css={{ display: "grid", justifyItems: "start", gap: theme.space(2) }}>
      {help ? <Text data-testid="quickstart-toolbar-help" css={{ color: theme.color.textMuted }}>{help}</Text> : null}
      <Button type="primary" icon={<Plus size={14} aria-hidden />} data-testid={testId} onClick={onOpen}>
        {label}
      </Button>
    </div>
  );
}

/** One pick among a step's rows, shared by its Existing and New tabs. */
export interface ItemSelect {
  /** The radio group's accessible name. */
  label: string;
  selected: string | undefined;
  onSelect: (item: Item) => void;
}

type ListProps = Parameters<typeof ItemList>[0];

/** Splits items into those that can be used and those that cannot, each A to Z; `first` leads the available group. */
function groupItems(items: Item[], first?: string) {
  const byName = (a: Item, b: Item) =>
    Number(b.title === first) - Number(a.title === first) || a.title.localeCompare(b.title);
  return {
    available: items.filter((item) => item.status.kind !== "unavailable").sort(byName),
    unavailable: items.filter((item) => item.status.kind === "unavailable").sort(byName),
  };
}

/** An item list in two labelled groups, Available then Not available. An empty group is left out. */
export function GroupedItemList({ first, ...props }: ListProps & { first?: string }) {
  const theme = useTheme();
  const { available, unavailable } = groupItems(props.items, first);
  const groups = [
    { key: "available", label: "Available", items: available },
    { key: "unavailable", label: "Not available", items: unavailable },
  ].filter((group) => group.items.length > 0);
  return (
    <div css={{ display: "grid", gap: theme.space(4) }}>
      {groups.map((group) => (
        <section key={group.key} data-testid={`quickstart-group-${group.key}`} css={{ display: "grid", gap: theme.space(2) }}>
          <Text strong css={{ color: theme.color.textMuted, fontSize: 12 }}>
            {group.label}
          </Text>
          <ItemList {...props} items={group.items} />
        </section>
      ))}
    </div>
  );
}

export function ItemList({
  items,
  busy,
  createLabel,
  onCreate,
  onDetails,
  action,
  select,
  statusless,
  testIdPrefix = "quickstart-item",
}: {
  items: Item[];
  busy: string[];
  /** Each row that can still be created gets its own button with this label. */
  createLabel?: string;
  onCreate?: (item: Item) => void;
  /** Opens the details of an item that has them. */
  onDetails?: (item: Item) => void;
  /** A control in place of the row's own create button, such as the step's main Create. */
  action?: ReactNode;
  /** Rows that exist get a radio, and the selected one says so. */
  select?: ItemSelect;
  /** Leaves out the status pill, for rows that all exist. */
  statusless?: boolean;
  testIdPrefix?: string;
}) {
  return (
    <div role={select ? "radiogroup" : undefined} aria-label={select?.label} css={{ display: "grid", gap: 8 }}>
      {items.map((item) => (
        <ItemRow
          key={item.id}
          item={item}
          testId={`${testIdPrefix}-${item.title}`}
          creating={busy.includes(item.id)}
          createLabel={createLabel}
          onCreate={onCreate ? () => onCreate(item) : undefined}
          onDetails={onDetails && item.details ? () => onDetails(item) : undefined}
          action={action}
          select={select}
          statusless={statusless}
        />
      ))}
    </div>
  );
}

function ItemRow({
  item,
  testId,
  creating,
  createLabel,
  onCreate,
  onDetails,
  action,
  select,
  statusless,
}: {
  item: Item;
  testId: string;
  creating: boolean;
  createLabel?: string;
  onCreate?: () => void;
  onDetails?: () => void;
  action?: ReactNode;
  select?: ItemSelect;
  statusless?: boolean;
}) {
  const theme = useTheme();
  const { color } = theme;
  const id = useId();
  const failure = item.status.kind === "done" && item.status.outcome.state === "failed" ? item.status.outcome.message : undefined;
  const reason = unavailableReason(item.status);
  const pending = isPending(item.status);
  // A pending row shows its create button, which stays in place as "Creating…" until the outcome replaces it.
  const slot = pending && action ? (creating ? <StatusBadge status={item.status} creating testId={`${testId}-status`} /> : action) : pending && onCreate ? (
    <Button
      type="primary"
      icon={item.status.kind === "done" ? <RotateCw size={14} aria-hidden /> : <Plus size={14} aria-hidden />}
      loading={creating}
      aria-label={creating ? `Creating ${item.title}` : `Create ${item.title}`}
      aria-describedby={`${id}-description`}
      data-testid={`${testId}-create`}
      onClick={onCreate}
      css={{ width: SLOT_WIDTH, justifyContent: "center" }}
    >
      {creating ? "Creating…" : item.status.kind === "done" ? "Retry" : createLabel}
    </Button>
  ) : statusless ? null : (
    <StatusBadge status={item.status} creating={creating} testId={`${testId}-status`} />
  );
  // A row that exists is itself the radio; the others keep the indicator's room, hidden. The indicator is only
  // drawn, since a native radio falls out of step when the pick lands in the URL inside a router transition.
  const selectable = select !== undefined && isPresent(item.status);
  const selected = selectable && select.selected === item.title;
  const rest = selected ? color.accentBg : pending ? color.bgElevated : color.bg;
  const press = `color-mix(in srgb, ${color.accentBg} 55%, ${color.accentBorder})`;
  return (
    <div
      data-testid={testId}
      data-state={item.status.kind === "done" ? item.status.outcome.state : item.status.kind}
      {...(selectable
        ? {
            role: "radio",
            "aria-checked": selected,
            "aria-labelledby": `${id}-title`,
            "aria-describedby": `${id}-description`,
            tabIndex: 0,
            onClick: () => select.onSelect(item),
            onKeyDown: (event: KeyboardEvent) => {
              if (event.key !== " " && event.key !== "Enter") return;
              event.preventDefault();
              select.onSelect(item);
            },
          }
        : {})}
      css={{
        display: "grid",
        gridTemplateColumns: select ? "auto minmax(0, 1fr) auto" : "minmax(0, 1fr) auto",
        columnGap: theme.space(3),
        rowGap: theme.space(2),
        alignItems: "center",
        padding: `${theme.space(3)} ${theme.space(4)}`,
        borderRadius: theme.radius.sm,
        border: `1px solid ${selected ? color.primaryText : color.border}`,
        background: rest,
        ...(selectable
          ? {
              cursor: "pointer",
              userSelect: "none" as const,
              "&:hover": { background: halfway(rest, press) },
              "&:active": { background: press },
              "&:focus-visible": { outline: `2px solid ${color.primaryText}`, outlineOffset: 2 },
            }
          : {}),
        "@media (max-width: 640px)": { gridTemplateColumns: select ? "auto minmax(0, 1fr)" : "minmax(0, 1fr)" },
      }}
    >
      {select ? (
        <span
          aria-hidden
          css={{
            display: "flex",
            pointerEvents: "none",
            visibility: selectable ? undefined : "hidden",
            "& *, & *::after": { transition: "none !important" },
          }}
        >
          <Radio checked={selected} tabIndex={-1} css={{ marginInlineEnd: 0 }} />
        </span>
      ) : null}
      <div css={{ minWidth: 0, display: "grid", gap: 2 }}>
        <Text id={`${id}-title`} strong css={{ fontFamily: theme.font.mono, fontSize: 13, color: color.text }}>
          {item.title}
        </Text>
        <Text id={`${id}-description`} css={{ color: color.textMuted }}>{item.description}</Text>
        {item.skill ? (
          <div css={{ display: "flex", flexWrap: "wrap", alignItems: "center", gap: 6, marginTop: 2 }}>
            {/* Focusable, so its tooltip opens from the keyboard too. */}
            <Tooltip title={SKILL_TOOLTIP} trigger={["hover", "focus"]}>
              <Tag
                tabIndex={0}
                data-testid={`${testId}-skill`}
                css={{
                  marginInlineEnd: 0,
                  cursor: "help",
                  background: color.infoBg,
                  borderColor: color.infoBorder,
                  color: color.infoText,
                  "&:hover": { background: halfway(color.infoBg, `color-mix(in srgb, ${color.infoBg} 70%, ${color.infoBorder})`) },
                  "&:active": { background: `color-mix(in srgb, ${color.infoBg} 70%, ${color.infoBorder})` },
                  "&:focus-visible": { outline: `2px solid ${color.primaryText}`, outlineOffset: 2 },
                }}
              >
                kagent skill
              </Tag>
            </Tooltip>
            <Text css={{ fontFamily: theme.font.mono, fontSize: 12 }}>{item.skill.name}</Text>
            <Text css={{ color: color.textMuted, fontSize: 12 }}>{item.skill.summary}</Text>
          </div>
        ) : null}
        {failure !== undefined ? (
          <Text css={{ color: color.dangerText, fontSize: 12, wordBreak: "break-word" }} data-testid={`${testId}-error`}>
            {failure}
          </Text>
        ) : null}
        {reason !== undefined ? (
          <Text css={{ color: color.warningText, fontSize: 12 }} data-testid={`${testId}-reason`}>
            {reason}
          </Text>
        ) : null}
      </div>
      <div
        css={{
          display: "flex",
          alignItems: "center",
          gap: theme.space(3),
          "@media (max-width: 640px)": { flexWrap: "wrap", gridColumn: select ? "2" : undefined },
        }}
      >
        {slot}
        {select ? (
          <span
            data-testid={`${testId}-selected`}
            aria-hidden={!selected}
            css={{
              display: "inline-flex",
              alignItems: "center",
              justifyContent: "center",
              width: SELECTED_WIDTH,
              height: 24,
              borderRadius: theme.radius.sm - 2,
              border: `1px solid ${color.primaryText}`,
              color: color.primaryText,
              fontSize: 12,
              fontWeight: 600,
              visibility: selected ? undefined : "hidden",
            }}
          >
            Selected
          </span>
        ) : null}
        {onDetails ? (
          <Button
            icon={<Eye size={14} aria-hidden />}
            aria-label={`Details of ${item.title}`}
            data-testid={`${testId}-details`}
            onClick={onDetails}
          >
            Details
          </Button>
        ) : null}
      </div>
    </div>
  );
}

/** State as icon and text together, never colour alone, in a pill as wide as the create button. */
function StatusBadge({ status, creating, testId }: { status: ItemStatus; creating: boolean; testId: string }) {
  const theme = useTheme();
  const { color } = theme;
  const pill = (Icon: LucideIcon, text: string, tone: { ink: string; bg: string; border: string }, tip?: string) => {
    const body = (
      <span
        data-testid={testId}
        tabIndex={tip ? 0 : undefined}
        aria-label={tip ? `${text}. ${tip}` : undefined}
        css={{
          display: "inline-flex",
          alignItems: "center",
          justifyContent: "center",
          gap: 6,
          width: SLOT_WIDTH,
          height: 32,
          boxSizing: "border-box",
          borderRadius: theme.radius.sm - 2,
          border: `1px solid ${tone.border}`,
          background: tone.bg,
          color: tone.ink,
          fontSize: 13,
          whiteSpace: "nowrap",
          ...(tip
            ? {
                cursor: "help",
                "&:hover": { background: halfway(tone.bg, `color-mix(in srgb, ${tone.bg} 70%, ${tone.border})`) },
                "&:active": { background: `color-mix(in srgb, ${tone.bg} 70%, ${tone.border})` },
                "&:focus-visible": { outline: `2px solid ${color.primaryText}`, outlineOffset: 2 },
              }
            : {}),
        }}
      >
        <Icon size={14} aria-hidden />
        {text}
      </span>
    );
    return tip ? <Tooltip title={tip} trigger={["hover", "focus"]}>{body}</Tooltip> : body;
  };
  const muted = { ink: color.textMuted, bg: "transparent", border: color.border };
  const success = { ink: color.successText, bg: color.successBg, border: color.successBorder };
  const warning = { ink: color.warningText, bg: color.warningBg, border: color.warningBorder };
  const danger = { ink: color.dangerText, bg: color.dangerBg, border: color.dangerBorder };
  if (creating) return pill(LoaderCircle, "Creating…", muted);
  // Created and Already exists share one look: either way it is ready to use.
  if (status.kind === "exists") return pill(CircleCheck, "Already exists", success);
  if (status.kind === "unavailable") return pill(Ban, "Not available", warning, unavailableReason(status));
  if (status.kind === "done") {
    if (status.outcome.state === "created") return pill(CircleCheck, "Created", success);
    if (status.outcome.state === "exists") return pill(CircleCheck, "Already exists", success);
    return pill(CircleX, "Could not create", danger);
  }
  return <span data-testid={testId} css={{ width: SLOT_WIDTH }} />;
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
