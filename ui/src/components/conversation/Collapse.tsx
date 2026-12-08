import { useState, type ReactNode } from "react";
import { useTheme } from "@emotion/react";

const DURATION = "50ms";

/**
 * Grows from `0fr` to `1fr`, so it animates to its own height; inert at once on close, hidden once shrunk.
 * `lazy` children mount on first open; all stay mounted after, so their state survives a close.
 */
export function Collapse({ open, lazy = false, children }: { open: boolean; lazy?: boolean; children: ReactNode }) {
  const [hasOpened, setHasOpened] = useState(open || !lazy);
  if (open && !hasOpened) setHasOpened(true);
  const ease = open ? "ease-out" : "ease-in";
  const visibility = `visibility 0s linear ${open ? "0s" : DURATION}`;
  return (
    <div
      inert={!open}
      css={{
        display: "grid",
        gridTemplateRows: open ? "1fr" : "0fr",
        opacity: open ? 1 : 0,
        // Inherited when open, so an open child of a closed parent stays hidden.
        visibility: open ? undefined : "hidden",
        minWidth: 0,
        transition: `grid-template-rows ${DURATION} ${ease}, opacity ${DURATION} ${ease}, ${visibility}`,
        "@media (prefers-reduced-motion: reduce)": { transition: `opacity ${DURATION} ${ease}, ${visibility}` },
      }}
    >
      <div css={{ minHeight: 0, minWidth: 0, overflow: "hidden" }}>{hasOpened ? children : null}</div>
    </div>
  );
}

/** "Expand all" or "Collapse all", at a fixed width so the label swap moves nothing. */
export function ExpandAllButton({
  isAllOpen,
  onClick,
  testId,
  className,
}: {
  isAllOpen: boolean;
  onClick: () => void;
  testId: string;
  className?: string;
}) {
  const theme = useTheme();
  return (
    <button
      type="button"
      data-testid={testId}
      onClick={onClick}
      className={className}
      css={{
        width: EXPAND_ALL_WIDTH,
        height: 24,
        padding: 0,
        border: "none",
        borderRadius: theme.radius.sm,
        background: "transparent",
        color: theme.color.textMuted,
        font: "inherit",
        fontSize: 12,
        lineHeight: "20px",
        whiteSpace: "nowrap",
        cursor: "pointer",
        transition: "none",
        "&:hover": { background: theme.color.rowHoverBg, color: theme.color.text },
        "&:active": { background: theme.color.rowPressBg, color: theme.color.text },
        "&:focus-visible": { outline: `2px solid ${theme.color.borderHover}`, outlineOffset: 1 },
      }}
    >
      {isAllOpen ? "Collapse all" : "Expand all"}
    </button>
  );
}

export const EXPAND_ALL_WIDTH = 84;
