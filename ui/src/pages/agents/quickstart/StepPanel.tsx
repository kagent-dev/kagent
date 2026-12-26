import { useTheme } from "@emotion/react";
import { Typography } from "antd";
import type { LucideIcon } from "lucide-react";
import type { ReactNode, RefObject } from "react";

const { Text, Title } = Typography;

const visuallyHidden = {
  position: "absolute",
  width: 1,
  height: 1,
  overflow: "hidden",
  clip: "rect(0 0 0 0)",
  whiteSpace: "nowrap",
} as const;

export function Panel({
  testId,
  busy,
  minHeight,
  children,
}: {
  testId: string;
  /** Inert while a create runs, without the disabled look, so a fast create shows no greyed-out frame. */
  busy?: boolean;
  minHeight?: number;
  children: ReactNode;
}) {
  const theme = useTheme();
  return (
    <section
      data-testid={testId}
      inert={busy}
      aria-busy={busy || undefined}
      css={{
        minHeight,
        alignContent: "start",
        display: "grid",
        // A fixed-width child (the code block's editor) must not widen the column.
        gridTemplateColumns: "minmax(0, 1fr)",
        gap: theme.space(4),
        padding: theme.space(5),
        borderRadius: theme.radius.md,
        border: `1px solid ${theme.color.border}`,
        background: theme.color.bgElevated,
        minWidth: 0,
      }}
    >
      {children}
    </section>
  );
}

export function StepPanel({
  headingRef,
  position,
  testId,
  icon: Icon,
  title,
  help,
  busy,
  minHeight,
  children,
}: {
  /** Focused on each step change, so keyboard focus never drops to the page. */
  headingRef: RefObject<HTMLElement | null>;
  /** "Step 2 of 4", read by screen readers only. */
  position: string;
  testId: string;
  icon: LucideIcon;
  title: string;
  help: string;
  busy?: boolean;
  /** Holds the previous view's height, so the buttons below stay put when the view swaps. */
  minHeight?: number;
  children: ReactNode;
}) {
  const theme = useTheme();
  return (
    <Panel testId={testId} busy={busy} minHeight={minHeight}>
      <div css={{ display: "flex", gap: theme.space(3), alignItems: "center" }}>
        <div
          aria-hidden
          css={{
            display: "grid",
            placeItems: "center",
            flex: "none",
            width: 40,
            height: 40,
            borderRadius: "50%",
            border: `1px solid color-mix(in srgb, ${theme.color.accentBorder} 45%, transparent)`,
            background: theme.color.accentBg,
            color: theme.color.accentText,
          }}
        >
          <Icon size={20} />
        </div>
        <div css={{ minWidth: 0 }}>
          <Title ref={headingRef} tabIndex={-1} level={4} css={{ margin: 0, "&:focus": { outline: "none" } }} data-testid="quickstart-step-title">
            <span css={visuallyHidden}>{position}: </span>
            {title}
          </Title>
          <Text css={{ color: theme.color.textMuted }}>{help}</Text>
        </div>
      </div>
      {children}
    </Panel>
  );
}
