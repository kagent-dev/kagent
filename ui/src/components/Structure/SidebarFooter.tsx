import { useEffect, useRef, useState } from "react";
import { Tooltip } from "antd";
import { useTheme } from "@emotion/react";
import { usePageShortcuts, useShortcutBindings, withKeys } from "@/components/conversation/shortcuts";
import { ShortcutsDialog } from "@/components/conversation/ShortcutsDialog";
import {
  BookOpen,
  ExternalLink,
  Keyboard,
  Moon,
  PanelLeftClose,
  PanelLeftOpen,
  Settings,
  Sun,
} from "lucide-react";
import { Link, NavLink, useMatch } from "react-router-dom";
import { env } from "@/env";
import { aboutTab, paths } from "@/router/routes";
import { useThemeMode } from "@/theme/useThemeMode";
import { DOCS_URL, NAV_INSET } from "./navItems";
import { productVersion } from "./productVersion";

// Module level, so remounts and StrictMode's double effects log the version once per page load.
let versionLogged = false;

/**
 * The running build's version: a `Version` label and a chip linking to Settings → About.
 * The tooltip opens only on a local build or when the chip text is cut off.
 */
function VersionRow({ collapsed }: { collapsed: boolean }) {
  const theme = useTheme();
  const version = productVersion(env("VERSION"), env("COMMIT"));
  const textRef = useRef<HTMLSpanElement>(null);
  const [tooltipOpen, setTooltipOpen] = useState(false);

  const logLine = version?.logLine;
  useEffect(() => {
    if (!logLine || versionLogged) return;
    versionLogged = true;
    console.info(logLine);
  }, [logLine]);

  if (!version) return null;

  const showTooltip = () => {
    const text = textRef.current;
    setTooltipOpen(version.localBuild || (!!text && text.scrollWidth > text.clientWidth));
  };
  const hideTooltip = () => setTooltipOpen(false);

  const tooltip = (
    <div data-testid="sidebar-version-tooltip" css={{ whiteSpace: "nowrap" }}>
      {version.localBuild ? `Commit: ${version.commit} (local)` : `Version: ${version.tag}`}
    </div>
  );

  // Hover is the pressed overlay at half strength, laid over the chip's own fill.
  const chipFill = (overlay: string) =>
    `linear-gradient(${overlay}, ${overlay}), ${theme.color.surfaceSubtle}`;

  return (
    // Anchored on the row, which spans the footer edge to edge, so the tooltip sits just
    // outside the sidebar; only the chip opens it.
    <Tooltip
      title={tooltip}
      placement="right"
      trigger={[]}
      open={tooltipOpen}
      styles={{ root: { maxWidth: "none" } }}
    >
      <div
        data-testid="sidebar-version"
        css={{
          display: "flex",
          alignItems: "center",
          gap: 8,
          height: 28,
          // Out to the footer's edges; collapsed, the chip gets nearly the whole rail.
          marginInline: `-${theme.space(2)}`,
          paddingInline: collapsed
            ? theme.space(1)
            : `calc(${theme.space(2)} + ${NAV_INSET}px) ${theme.space(2)}`,
          justifyContent: collapsed ? "center" : "flex-start",
          fontSize: 12,
          lineHeight: "20px",
        }}
      >
        {collapsed ? null : (
          <span aria-hidden css={{ color: theme.color.navMuted, whiteSpace: "nowrap" }}>
            Version
          </span>
        )}
        <Link
          to={aboutTab}
          aria-label={version.label}
          data-testid="sidebar-version-chip"
          onMouseEnter={showTooltip}
          onMouseLeave={hideTooltip}
          onFocus={showTooltip}
          onBlur={hideTooltip}
          css={{
            display: "block",
            minWidth: 0,
            maxWidth: "100%",
            height: 20,
            // Collapsed, a smaller size and tighter padding keep a 7-character hash whole.
            paddingInline: collapsed ? 4 : 6,
            fontSize: collapsed ? 11 : 12,
            borderRadius: 6,
            background: theme.color.surfaceSubtle,
            // A full ring keeps the chip visible on the light sidebar, with no layout shift.
            boxShadow: `inset 0 0 0 1px ${theme.color.border}`,
            color: theme.color.navMuted,
            textDecoration: "none",
            transition: "none",
            "&:hover": { background: chipFill(theme.color.navHoverBg), color: theme.color.navHoverText },
            "&:active": { background: chipFill(theme.color.navPressBg), color: theme.color.navHoverText },
            "&:focus-visible": { outline: `2px solid ${theme.color.navFocus}`, outlineOffset: 1 },
          }}
        >
          <span
            ref={textRef}
            data-testid="sidebar-version-text"
            css={{
              display: "block",
              overflow: "hidden",
              textOverflow: "ellipsis",
              whiteSpace: "nowrap",
            }}
          >
            {version.value}
          </span>
        </Link>
      </div>
    </Tooltip>
  );
}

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
  // Every shortcut is a chat one, so the row and ? only exist on the chat pages.
  const inConversation = useMatch(paths.agentConversation);
  const inNewConversation = useMatch(paths.agentNewConversation);
  const onChat = Boolean(inConversation ?? inNewConversation);
  // Leaving the chat closes the list, so it doesn't reopen on the next chat page.
  if (!onChat && shortcutsOpen) setShortcutsOpen(false);
  const openShortcuts = onChat ? () => setShortcutsOpen(true) : undefined;
  usePageShortcuts({ help: openShortcuts, helpWhileTyping: openShortcuts });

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
      <Tooltip title={collapsed ? "Settings" : undefined} placement="right">
        <NavLink
          to={paths.settings}
          data-testid="sidebar-settings"
          aria-label={collapsed ? "Settings" : undefined}
          css={{
            ...row,
            "&[aria-current='page']": {
              background: theme.color.navActiveBg,
              color: theme.color.navActiveText,
              "& svg": { color: theme.color.navActiveIcon },
            },
            "&[aria-current='page']:hover": { background: theme.color.navActiveHoverBg },
            "&[aria-current='page']:active": { background: theme.color.navActivePressBg },
          }}
        >
          <Settings size={16} aria-hidden />
          {label("Settings")}
        </NavLink>
      </Tooltip>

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

      {onChat ? (
        // The key shows in the tooltip, not as a chip on the row.
        <Tooltip title={collapsed || bindings.help ? withKeys("Keyboard shortcuts", bindings.help) : undefined} placement="right">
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
          </button>
        </Tooltip>
      ) : null}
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

      <VersionRow collapsed={collapsed} />
    </div>
  );
}
