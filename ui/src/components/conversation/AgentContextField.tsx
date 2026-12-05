import { Tooltip, Typography } from "antd";
import { useTheme, type Theme } from "@emotion/react";
import { ExternalLink, Info } from "lucide-react";

const { Text } = Typography;

// region Styles

const hintIcon = (theme: Theme) =>
  ({
    color: theme.color.textMuted,
    cursor: "help",
    flexShrink: 0,
    borderRadius: 999,
    transition: "color 120ms ease",
    "&:hover, &:active": { color: theme.color.text },
    "&:focus-visible": { outline: `2px solid ${theme.color.textMuted}`, outlineOffset: 2 },
  }) as const;

/** A small docs link at the end of a card's label row. `&&` outranks antd's link styles. */
const docsLink = (theme: Theme) =>
  ({
    "&&": {
      display: "inline-flex",
      alignItems: "center",
      gap: 4,
      marginInlineStart: "auto",
      fontSize: 11,
      color: theme.color.textMuted,
      textDecoration: "underline",
      textDecorationColor: "transparent",
      textUnderlineOffset: 3,
      transition: "none",
    },
    "&&:hover": { color: theme.color.text, textDecorationColor: `${theme.color.text}80` },
    "&&:active": { color: theme.color.text, textDecorationColor: "currentColor" },
    "&&:focus-visible": { outline: `2px solid ${theme.color.textMuted}`, outlineOffset: 2, borderRadius: 2 },
  }) as const;

// region Component

/** A label, with an info icon explaining what it names when there is a `hint`. */
export function Field({
  label,
  hint,
  hintLink,
  action,
  children,
}: {
  label: string;
  hint?: string;
  /** A docs page, linked at the label row's far end. */
  hintLink?: { label: string; href: string };
  /** A control for the whole card, at the label row's far end. */
  action?: React.ReactNode;
  children: React.ReactNode;
}) {
  const theme = useTheme();
  return (
    <section
      css={{
        display: "grid",
        gap: theme.space(2),
        padding: `${theme.space(2.5)} ${theme.space(3)}`,
        background: theme.color.surfaceCard,
        border: `1px solid ${theme.color.border}`,
        borderRadius: theme.radius.md,
        boxShadow: "0 1px 2px rgba(0, 0, 0, 0.06)",
        minWidth: 0,
      }}
    >
      <span css={{ display: "flex", alignItems: "center", gap: theme.space(1), minHeight: 20 }}>
        <Text css={{ color: theme.color.textMuted, fontSize: 11, textTransform: "uppercase", letterSpacing: 0.6 }}>
          {label}
        </Text>
        {hint ? (
          <Tooltip title={hint} trigger={["hover", "focus"]}>
            <Info
              size={12}
              role="img"
              aria-label={hint}
              tabIndex={0}
              data-testid={`conversation-agent-context-hint-${label.toLowerCase().replace(/\s+/g, "-")}`}
              css={hintIcon(theme)}
            />
          </Tooltip>
        ) : null}
        {hintLink ? (
          <a
            href={hintLink.href}
            target="_blank"
            rel="noopener noreferrer"
            aria-label={`${hintLink.label} (opens in a new tab)`}
            data-testid={`conversation-agent-context-docs-${label.toLowerCase().replace(/\s+/g, "-")}`}
            css={docsLink(theme)}
          >
            {hintLink.label}
            <ExternalLink size={11} aria-hidden />
          </a>
        ) : null}
        {action ? <span css={{ marginInlineStart: "auto" }}>{action}</span> : null}
      </span>
      {children}
    </section>
  );
}
