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

export function Panel({ testId, children }: { testId: string; children: ReactNode }) {
  const theme = useTheme();
  return (
    <section
      data-testid={testId}
      css={{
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
  children: ReactNode;
}) {
  const theme = useTheme();
  return (
    <Panel testId={testId}>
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
            border: `1px solid ${theme.color.accentBorder}`,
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
