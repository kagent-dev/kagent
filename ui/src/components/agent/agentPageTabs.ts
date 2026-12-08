/**
 * The agent page's own tabs, in order. Their `order`s are multiples of 100 so a
 * contributed tab (`agentPageTabs`) can sit between any two.
 */
export const CORE_AGENT_PAGE_TABS = [
  { key: "overview", order: 100 },
  { key: "conversations", order: 200 },
  { key: "schedules", order: 300 },
] as const;

export type CoreAgentPageTabKey = (typeof CORE_AGENT_PAGE_TABS)[number]["key"];

export const CORE_AGENT_PAGE_TAB_KEYS: readonly string[] = CORE_AGENT_PAGE_TABS.map((tab) => tab.key);

/** A tab and where it sits. */
export interface OrderedTab<T> {
  order: number;
  tab: T;
}

/**
 * Core and contributed tabs in the order they are drawn: by `order`, with a core tab
 * ahead of a contributed one on a tie, as the rail does (`mergeRailEntries`).
 */
export function mergeAgentPageTabs<T>(
  core: readonly OrderedTab<T>[],
  contributed: readonly OrderedTab<T>[],
): T[] {
  return [
    ...core.map((entry) => ({ ...entry, isCore: true })),
    ...contributed.map((entry) => ({ ...entry, isCore: false })),
  ]
    .sort((left, right) =>
      left.order !== right.order ? left.order - right.order : Number(right.isCore) - Number(left.isCore),
    )
    .map(({ tab }) => tab);
}
