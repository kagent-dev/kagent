import type { ReactNode } from "react";
import { useTheme } from "@emotion/react";
import { ChevronRight, type LucideIcon } from "lucide-react";
import { Link } from "react-router-dom";
import { cardStateStyles } from "@/components/agent/controlStyles";

/** A count shown on the card. `value === undefined` is unknown, not zero, and shows a dash. */
export interface DashboardCardStat {
  value: number | undefined;
  isLoading: boolean;
  hint?: ReactNode;
}

/**
 * A dashboard link to one page: its icon, name and either a count or one line about it.
 * The trailing chevron and hover match the Create dialog's option rows.
 */
export function DashboardCard({
  to,
  icon: Icon,
  label,
  description,
  stat,
  testId,
}: {
  to: string;
  icon: LucideIcon;
  label: string;
  description?: ReactNode;
  stat?: DashboardCardStat;
  testId: string;
}) {
  const theme = useTheme();
  const { color } = theme;

  return (
    <Link
      to={to}
      data-testid={testId}
      css={{
        display: "grid",
        gridTemplateColumns: "auto minmax(0, 1fr) auto",
        alignItems: "center",
        gap: theme.space(3),
        height: "100%",
        padding: theme.space(4),
        borderRadius: theme.radius.md,
        border: `1px solid ${color.border}`,
        backgroundColor: color.bgElevated,
        color: color.text,
        ...cardStateStyles(theme),
        "&:hover, &:active": { color: color.text },
        "&:focus-visible": { outline: `2px solid ${color.primaryText}`, outlineOffset: 2 },
      }}
    >
      <span
        aria-hidden
        css={{
          display: "grid",
          placeItems: "center",
          alignSelf: stat ? "start" : "center",
          width: 40,
          height: 40,
          borderRadius: "50%",
          border: `1px solid color-mix(in srgb, ${color.accentBorder} 45%, transparent)`,
          background: color.accentBg,
          color: color.accentText,
        }}
      >
        <Icon size={20} />
      </span>
      <span css={{ display: "grid", gap: 2, minWidth: 0 }}>
        <span css={{ fontWeight: 600 }}>{label}</span>
        {stat ? (
          <>
            <span
              data-testid={`${testId}-value`}
              css={{
                fontSize: 26,
                fontWeight: 600,
                lineHeight: 1.2,
                color: stat.value === undefined ? color.textMuted : color.text,
                opacity: stat.isLoading ? 0.4 : 1,
                transition: "opacity 120ms ease-out",
              }}
            >
              {stat.value?.toLocaleString() ?? "—"}
            </span>
            {/* A blank line while loading keeps the card's height steady. */}
            <span css={{ color: color.textMuted, fontSize: 12, minHeight: 18 }}>{stat.hint}</span>
          </>
        ) : (
          <span css={{ color: color.textMuted, fontSize: 13 }}>{description}</span>
        )}
      </span>
      <ChevronRight aria-hidden size={16} css={{ color: color.textMuted }} />
    </Link>
  );
}
