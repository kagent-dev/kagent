import type { ReactNode } from "react";
import { useTheme } from "@emotion/react";
import { Typography } from "antd";
import { ChevronRight } from "lucide-react";
import { Link } from "react-router-dom";
import { cardStateStyles } from "@/components/agent/controlStyles";

/**
 * One row of the Agents page's Create modal. Exported through `@/appExtensions` so an
 * extension mounting at `app_agents_agentsList_createModal_options` looks like the
 * built-in rows instead of copying their styling.
 *
 * Must not import from `@/appExtensions`: that barrel re-exports this file, so doing so
 * would make an import cycle.
 */
export function CreateOptionRow({
  title,
  description,
  to,
  state,
  testId,
  icon,
}: {
  title: string;
  description: string;
  to: string;
  /** Router state for the target page, such as where its back link returns to. */
  state?: unknown;
  testId?: string;
  /** The kind's icon, shown before the title. */
  icon?: ReactNode;
}) {
  const theme = useTheme();
  return (
    <Link
      to={to}
      state={state}
      data-testid={testId}
      css={{
        display: "flex",
        alignItems: "center",
        justifyContent: "space-between",
        gap: theme.space(2),
        padding: theme.space(3),
        borderRadius: theme.radius.md,
        border: `1px solid ${theme.color.border}`,
        ...cardStateStyles(theme),
        "&:focus-visible": { outline: `2px solid ${theme.color.primaryText}` },
      }}
    >
      {icon && <span aria-hidden css={{ display: "flex", flexShrink: 0, marginInlineEnd: theme.space(1), color: theme.color.textMuted }}>{icon}</span>}
      <div css={{ flex: 1 }}>
        <div css={{ fontFamily: theme.font.mono, fontSize: 13, color: theme.color.text }}>{title}</div>
        <Typography.Text css={{ color: theme.color.textMuted, fontSize: 12 }}>{description}</Typography.Text>
      </div>
      {/* Says the row goes somewhere; decorative, since the row is already a link. */}
      <ChevronRight aria-hidden size={16} css={{ flexShrink: 0, color: theme.color.textMuted }} />
    </Link>
  );
}
