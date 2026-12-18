import { useId, type ReactNode } from "react";
import { useTheme } from "@emotion/react";
import { ChevronRight } from "lucide-react";

/** One server's tools, as a collapsible group. The header toggles; a link in `heading` stays clickable. */
export function ServerToolGroup({
  name,
  heading,
  count,
  open,
  onToggle,
  testId,
  children,
}: {
  /** What the toggle's accessible name says the tools come from. */
  name: string;
  heading: ReactNode;
  count?: ReactNode;
  open: boolean;
  onToggle: () => void;
  /** Prefix for `-group`, `-toggle`, `-count` and `-tools`. */
  testId: string;
  children: ReactNode;
}) {
  const theme = useTheme();
  const listId = useId();

  return (
    <div
      data-testid={`${testId}-group`}
      css={{ border: `1px solid ${theme.color.border}`, borderRadius: theme.radius.md, overflow: "hidden" }}
    >
      {/* The button fills the header, so anywhere in it toggles; a link sits above it, so neither nests in the other. */}
      <div
        css={{
          position: "relative",
          display: "grid",
          gridTemplateColumns: "14px minmax(0, 1fr) auto",
          alignItems: "center",
          columnGap: theme.space(1),
          minHeight: 40,
          padding: `6px ${theme.space(2)}`,
          color: theme.color.textMuted,
          fontSize: 12,
          lineHeight: "20px",
          // Raised above the card; the tools below sit recessed, at the page's level.
          background: `${theme.color.text}0a`,
          "&:hover": { background: `${theme.color.text}14` },
          "&:active": { background: `${theme.color.text}1f` },
          "&:has(> button:focus-visible)": { outline: `2px solid ${theme.color.textMuted}`, outlineOffset: -2 },
          "& > :not(button)": { position: "relative", pointerEvents: "none" },
          "& a": { pointerEvents: "auto" },
        }}
      >
        <button
          type="button"
          aria-expanded={open}
          aria-controls={listId}
          aria-label={`${open ? "Hide" : "Show"} tools from ${name}`}
          data-testid={`${testId}-toggle`}
          onClick={onToggle}
          css={{ position: "absolute", inset: 0, border: 0, padding: 0, background: "transparent", cursor: "pointer", outline: "none" }}
        />
        <ChevronRight
          size={14}
          aria-hidden
          css={{ transition: "transform 150ms ease", transform: open ? "rotate(90deg)" : undefined }}
        />
        <span css={{ display: "flex", alignItems: "center", gap: theme.space(2), minWidth: 0 }}>{heading}</span>
        {count != null ? (
          <span
            data-testid={`${testId}-count`}
            css={{ paddingInlineStart: theme.space(2), fontVariantNumeric: "tabular-nums", whiteSpace: "nowrap" }}
          >
            {count}
          </span>
        ) : null}
      </div>
      {/* Grows from 0fr to 1fr, so it animates to its own height; inert and hidden once closed. */}
      <div
        id={listId}
        inert={!open}
        data-testid={`${testId}-tools`}
        css={{
          display: "grid",
          gridTemplateRows: open ? "1fr" : "0fr",
          visibility: open ? "visible" : "hidden",
          transition: `grid-template-rows 50ms ease-out, visibility 0s linear ${open ? "0s" : "50ms"}`,
          "@media (prefers-reduced-motion: reduce)": { transition: "none" },
        }}
      >
        <div css={{ minHeight: 0, overflow: "hidden" }}>
          {/* Indented past the chevron and the server icon, so each tool lines up with the server name. */}
          <div
            css={{
              background: theme.color.bg,
              borderTop: `1px solid ${theme.color.border}`,
              padding: `${theme.space(2)} ${theme.space(2)} ${theme.space(2)} calc(${theme.space(2)} + 36px)`,
            }}
          >
            {children}
          </div>
        </div>
      </div>
    </div>
  );
}
