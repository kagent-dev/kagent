import { describe, expect, it } from "vitest";
import type { TooltipItem } from "chart.js";
import { themeFor } from "@/theme/theme";
import { horizontalBarOptions, truncateMiddle } from "./chartTheme";

/**
 * The tooltip reads out a count, so it has to agree with it.
 *
 * One string for the unit made it say "1 tools reported" on every server that
 * reported exactly one — the commonest non-zero case there is.
 */
function tooltipFor(value: number): string {
  const options = horizontalBarOptions(
    { one: "tool reported", many: "tools reported" },
    themeFor("dark"),
  );
  const label = options.plugins?.tooltip?.callbacks?.label;
  if (typeof label !== "function") throw new Error("no label callback");

  // Only `parsed.x` is read; the rest of a real item is irrelevant here.
  const item = { parsed: { x: value } } as unknown as TooltipItem<"bar">;
  return String(label.call({} as never, item));
}

describe("horizontalBarOptions — the tooltip's unit", () => {
  it("uses the singular for exactly one", () => {
    expect(tooltipFor(1)).toBe("1 tool reported");
  });

  it("uses the plural for more than one", () => {
    expect(tooltipFor(3)).toBe("3 tools reported");
  });

  it("uses the plural for none, which is what English does", () => {
    expect(tooltipFor(0)).toBe("0 tools reported");
  });
});

describe("horizontalBarOptions — the active theme's ink", () => {
  it("draws light-mode labels and rules with the light tokens", () => {
    const light = themeFor("light");
    const options = horizontalBarOptions({ one: "x", many: "xs" }, light);

    expect(options.scales?.y?.ticks?.color).toBe(`${light.color.text}cc`);
    expect(options.scales?.x?.ticks?.color).toBe(light.color.textMuted);
    expect(options.scales?.x?.grid?.color).toBe(light.color.border);
    expect(options.plugins?.barValueLabels?.color).toBe(light.color.textMuted);
  });
});

describe("horizontalBarOptions — large counts", () => {
  it("reads out thousands with separators", () => {
    expect(tooltipFor(50000)).toBe(`${(50000).toLocaleString()} tools reported`);
  });

  it("leaves room on the right for the widest value label", () => {
    const options = horizontalBarOptions({ one: "x", many: "xs" }, themeFor("dark"), 1234567);
    const padding = options.layout?.padding as { right: number };
    expect(padding.right).toBeGreaterThan(28);
    expect((options.scales?.x as { grace?: string }).grace).toBe("10%");
  });
});

describe("truncateMiddle", () => {
  it("leaves short text alone", () => {
    expect(truncateMiddle("kagent/tools", 20)).toBe("kagent/tools");
  });

  it("keeps the namespace and the end of the name", () => {
    const out = truncateMiddle("kagent/mcp-server-for-cluster-diagnostics-7", 24);
    expect(out).toHaveLength(24);
    expect(out.startsWith("kagent/")).toBe(true);
    expect(out.endsWith("agnostics-7")).toBe(true);
  });

  it("cuts the middle of a namespace too long to keep whole", () => {
    const out = truncateMiddle("observability-and-incident-response/tools-1", 20);
    expect(out).toHaveLength(20);
    expect(out.endsWith("tools-1")).toBe(true);
  });
});
