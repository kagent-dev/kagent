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

/**
 * For a chat row: sidebars from 16px under the header down to the window's foot, where they
 * scroll, with 16px left at each end of the scroll. Their height subtracts 24px plus the foot.
 */
export const agentSurfaceToFoot = (headerHeight: number) => ({
  "--agent-rail-sticky-top": `${headerHeight + 16}px`,
  "--agent-surface-foot": "-8px",
  "--agent-surface-scroll-end": "16px",
  "--agent-surface-scroll-start": "16px",
  marginBlockStart: -8,
  marginBlockEnd: -24,
}) as const;

/** For a chat row's middle column: from the header edge, past the row's 16px top gap, to the window's foot. */
export const agentSurfaceMain = (headerHeight: number) => ({
  height: `calc(100vh - ${headerHeight}px)`,
  marginBlockStart: -16,
}) as const;
