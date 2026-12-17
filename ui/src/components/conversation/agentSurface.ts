/**
 * The row's layout on every agent page: the gap between the rail, the gutter icons, the
 * content and the panel (10px from each icon with its button's 4px padding), and how far
 * the row reaches into the app's 24px content padding (to 8px).
 */
export const agentSurfaceRow = {
  gap: 6,
  marginInline: -16,
  // How far a collapsed rail or panel pulls its gutter icon outward: from 8px off the edge
  // to 10px, the same as on its inner side. Read by `AgentRail` as well as below.
  "--agent-gutter-collapsed-pull": "2px",
} as const;

// A chat row sits as far under the header as its gutter icons sit from the panels (the gap plus
// the button's 4px padding). The buttons rise by that padding so the icons line up with the tops.
const GUTTER_BUTTON_PADDING = 4;
const CHAT_TOP = agentSurfaceRow.gap + GUTTER_BUTTON_PADDING;

/**
 * For a chat row: sidebars from `CHAT_TOP` under the header down to the window's foot, where
 * they scroll with the same room at each end. Their height subtracts 24px plus the foot.
 */
export const agentSurfaceToFoot = (headerHeight: number) => ({
  "--agent-rail-sticky-top": `${headerHeight + CHAT_TOP}px`,
  "--agent-surface-foot": `${CHAT_TOP - 24}px`,
  "--agent-surface-scroll-end": `${CHAT_TOP}px`,
  "--agent-surface-scroll-start": `${CHAT_TOP}px`,
  "--agent-gutter-button-lift": `${GUTTER_BUTTON_PADDING}px`,
  // The open agent panel reaches the window's right edge, so its scrollbar sits there.
  "--agent-surface-edge": "8px",
  marginBlockStart: CHAT_TOP - 24,
  marginBlockEnd: -24,
}) as const;

/** For a chat row's middle column: from the header edge, past the row's top gap, to the window's foot. */
export const agentSurfaceMain = (headerHeight: number) => ({
  height: `calc(100vh - ${headerHeight}px)`,
  marginBlockStart: -CHAT_TOP,
}) as const;
