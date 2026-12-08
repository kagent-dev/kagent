import { useState } from "react";
import { Tooltip } from "antd";
import { useTheme } from "@emotion/react";
import { formatBinding, usePageShortcuts, useShortcutBindings, withKeys } from "@/components/conversation/shortcuts";
import { ShortcutsDialog } from "@/components/conversation/ShortcutsDialog";
import {
  BookOpen,
  ExternalLink,
  Keyboard,
  Moon,
  PanelLeftClose,
  PanelLeftOpen,
  Sun,
} from "lucide-react";
import { useThemeMode } from "@/theme/useThemeMode";
import { NAV_INSET } from "./navItems";

/** Where the docs link points. The project's own documentation, not a deployment's. */
const DOCS_URL = "https://kagent.dev/docs/kagent";

/**
 * The controls at the foot of the sidebar.
 *
 * Styled as navigation rather than as buttons, because that is what they are next
 * to: a row here should read as a sibling of "Agents", not as a toolbar that
 * happens to sit below one. So they share the nav row's shape — the same inset, the
 * same radius, the same hover — and differ only in what they do.
 *
 * Collapsed, each reduces to its icon with the label as a tooltip. A row whose text
 * is clipped mid-word is worse than one that is plainly an icon.
 */
export function SidebarFooter({
  collapsed,
  onToggleCollapsed,
}: {
  collapsed: boolean;
  onToggleCollapsed: () => void;
}) {
  const theme = useTheme();
  const { mode, toggle, canToggle } = useThemeMode();
  const bindings = useShortcutBindings();
  const [shortcutsOpen, setShortcutsOpen] = useState(false);
  // Here because the sidebar is on every page, so ? opens the list from anywhere.
  usePageShortcuts({ help: () => setShortcutsOpen(true), helpWhileTyping: () => setShortcutsOpen(true) });

  // Same height and icon column as the nav rows above, in the muted text role.
  const row = {
    display: "flex",
    alignItems: "center",
    gap: 10,
    height: 40,
    marginBlock: 2,
    paddingBlock: 0,
    paddingInline: `${NAV_INSET}px ${collapsed ? 0 : NAV_INSET}px`,
    width: "100%",
    boxSizing: "border-box" as const,
    border: "none",
    background: "transparent",
    borderRadius: theme.radius.md,
    color: theme.color.navMuted,
    font: "inherit",
    fontSize: 14,
    fontWeight: 400,
    lineHeight: "20px",
    textAlign: "left" as const,
    cursor: "pointer",
    userSelect: "none" as const,
    justifyContent: "flex-start",
    transition: "none",
    // While the rail widens the label arrives first; icons keep their size and the label clips.
    overflow: "hidden",
    "& svg": { flexShrink: 0 },
    "&:hover": { background: theme.color.navHoverBg, color: theme.color.navHoverText },
    "&:active": { background: theme.color.navPressBg, color: theme.color.navHoverText },
    "&:focus-visible": {
      outline: `2px solid ${theme.color.navFocus}`,
      outlineOffset: 0,
    },
  };

  const label = (text: string) =>
    collapsed ? null : <span css={{ whiteSpace: "nowrap" }}>{text}</span>;

  return (
    <div
      data-testid="sidebar-footer"
      css={{
        marginTop: "auto",
        paddingBottom: theme.space(2),
        // Separated from the navigation above it rather than floating: these are
        // about the application, not about where you are in it.
        borderTop: `1px solid ${theme.color.border}`,
        paddingTop: theme.space(2),
        // The same inset the nav rows take as a margin, so the two line up down the
        // left edge while the rows themselves stay full width.
        paddingInline: theme.space(2),
      }}
    >
      <Tooltip title={collapsed ? "Documentation" : undefined} placement="right">
        <a
          href={DOCS_URL}
          target="_blank"
          // `noreferrer` as well as `noopener`: this is an outbound link from a
          // console whose URL can name a cluster.
          rel="noopener noreferrer"
          data-testid="sidebar-docs"
          aria-label="Documentation (opens in a new tab)"
          css={row}
        >
          <BookOpen size={16} aria-hidden />
          {/* The label and its mark as one run of text, so the icon reads as part of the
              word rather than as a control at the other end of the row.
              
              It is here because this row leaves the product and the others do not:
              without it the row is indistinguishable from navigation, and it opens a new
              tab — a reader who did not expect that has to work out where their console
              went. `aria-hidden` because the anchor's own name already carries it. */}
          {collapsed ? null : (
            <span
              css={{
                display: "inline-flex",
                alignItems: "center",
                gap: 5,
                whiteSpace: "nowrap",
              }}
            >
              Documentation
              <ExternalLink size={12} aria-hidden />
            </span>
          )}
        </a>
      </Tooltip>

      <Tooltip title={collapsed ? withKeys("Keyboard shortcuts", bindings.help) : undefined} placement="right">
        <button
          type="button"
          onClick={() => setShortcutsOpen(true)}
          data-testid="sidebar-shortcuts"
          aria-label="Keyboard shortcuts"
          aria-haspopup="dialog"
          css={row}
        >
          <Keyboard size={16} aria-hidden />
          {label("Keyboard shortcuts")}
          {collapsed || !bindings.help ? null : (
            <kbd
              aria-hidden
              css={{
                marginInlineStart: "auto",
                minWidth: 20,
                height: 20,
                padding: "0 5px",
                display: "inline-flex",
                alignItems: "center",
                justifyContent: "center",
                borderRadius: 5,
                border: `1px solid ${theme.color.border}`,
                fontFamily: theme.font.body,
                fontSize: 11,
                fontWeight: 600,
                color: "inherit",
              }}
            >
              {formatBinding(bindings.help)}
            </kbd>
          )}
        </button>
      </Tooltip>
      <ShortcutsDialog open={shortcutsOpen} onClose={() => setShortcutsOpen(false)} />

      {/* Only where there is another palette to switch to. An extension whose
          components can only be read on a dark page says so, and a toggle that
          cannot change anything reads as broken. */}
      {canToggle ? (
      <Tooltip
        title={collapsed ? `Switch to ${mode === "dark" ? "light" : "dark"} theme` : undefined}
        placement="right"
      >
        <button
          type="button"
          onClick={toggle}
          data-testid="theme-toggle"
          // The label says what pressing it does, not what is currently true — a
          // toggle announced as its own state tells a screen reader the opposite of
          // what it is about to do.
          aria-label={`Switch to ${mode === "dark" ? "light" : "dark"} theme`}
          css={row}
        >
          {mode === "dark" ? <Sun size={16} aria-hidden /> : <Moon size={16} aria-hidden />}
          {label(mode === "dark" ? "Light theme" : "Dark theme")}
        </button>
      </Tooltip>
      ) : null}

      <Tooltip title={collapsed ? "Expand sidebar" : undefined} placement="right">
        <button
          type="button"
          onClick={onToggleCollapsed}
          data-testid="sidebar-collapse"
          aria-label={collapsed ? "Expand sidebar" : "Collapse sidebar"}
          aria-expanded={!collapsed}
          css={row}
        >
          {collapsed ? (
            <PanelLeftOpen size={16} aria-hidden />
          ) : (
            <PanelLeftClose size={16} aria-hidden />
          )}
          {label("Collapse")}
        </button>
      </Tooltip>
    </div>
  );
}
