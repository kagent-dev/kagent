import { useState, type ReactNode } from "react";
import { useTheme } from "@emotion/react";
import { ConfigProvider, Tooltip } from "antd";
import { ListChevronsDownUp, ListChevronsUpDown } from "lucide-react";

/** One shared object, so antd hashes its theme once instead of per instance. */
export const NO_MOTION = { token: { motion: false } };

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

/** An icon button for Expand all or Collapse all; the tooltip and label name it. */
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
  const label = isAllOpen ? "Collapse all" : "Expand all";
  const Icon = isAllOpen ? ListChevronsDownUp : ListChevronsUpDown;
  return (
    <ConfigProvider theme={NO_MOTION}>
      <Tooltip title={label}>
        <button
          type="button"
          data-testid={testId}
          aria-label={label}
          onClick={onClick}
          className={className}
          css={{
            position: "relative",
            display: "inline-grid",
            placeItems: "center",
            flexShrink: 0,
            width: EXPAND_ALL_WIDTH,
            height: EXPAND_ALL_WIDTH,
            padding: 0,
            border: "none",
            borderRadius: theme.radius.sm,
            background: "transparent",
            color: theme.color.textMuted,
            cursor: "pointer",
            transition: "none",
            // A bigger hit area than the visible button.
            "&::before": { content: '""', position: "absolute", inset: -4 },
            "&:hover": { background: theme.color.rowHoverBg, color: theme.color.text },
            "&:active": { background: theme.color.rowPressBg, color: theme.color.text },
            "&:focus-visible": { outline: `2px solid ${theme.color.borderHover}`, outlineOffset: 1 },
          }}
        >
          <Icon size={16} aria-hidden />
        </button>
      </Tooltip>
    </ConfigProvider>
  );
}

export const EXPAND_ALL_WIDTH = 28;
