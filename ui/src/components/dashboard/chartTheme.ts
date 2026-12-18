/**
 * Chart.js registration and the shared look every chart on this page wears.
 *
 * Chart.js 4 is tree-shaken: nothing renders unless the pieces it needs are
 * registered first, and registration is global, so it happens once here rather
 * than in each chart component.
 *
 * The palette is not a taste call. `dataviz`'s validator was run against the
 * surface these charts actually sit on — the elevated card, not the page plane —
 * and a single-hue series is what passed: adding a second hue alongside this
 * violet failed both the colour-vision separation check (violet against the
 * reference blue measures ΔE 1.9 under protanopia) and the normal-vision floor.
 * A second series therefore needs re-validating, not just picking.
 */

import {
  BarElement,
  CategoryScale,
  Chart,
  LinearScale,
  Tooltip,
  type ChartOptions,
  type ChartType,
  type Plugin,
} from "chart.js";
import type { AppTheme } from "@/theme/theme";

Chart.register(CategoryScale, LinearScale, BarElement, Tooltip);

interface BarValueLabelOptions {
  color: string;
  font: string;
}

declare module "chart.js" {
  // eslint-disable-next-line @typescript-eslint/no-unused-vars
  interface PluginOptionsByType<TType extends ChartType> {
    barValueLabels?: BarValueLabelOptions;
  }
}

/** The one series hue, validated against the card surface in dark mode. */
export const SERIES_COLOR = "#9085e9";

/** Ink and rules for a chart, from the active theme so light mode is not drawn with dark tokens. */
export type ChartTheme = Pick<AppTheme, "color" | "font">;

/** Shortens `text` to `max` characters by cutting its middle, keeping a `namespace/` prefix when it fits. */
export function truncateMiddle(text: string, max: number): string {
  if (text.length <= max) return text;
  const keep = max - 1;
  const slash = text.indexOf("/");
  const half = Math.ceil(keep / 2);
  const head = slash > 0 && slash + 1 <= keep - 8 ? Math.max(slash + 1, half) : half;
  return `${text.slice(0, head)}…${text.slice(text.length - (keep - head))}`;
}

/**
 * Horizontal bars for comparing magnitude across a handful of long-named things.
 *
 * Horizontal because the category labels are `namespace/name` refs, which do not
 * fit under a vertical column without being turned on their side.
 *
 * `valueLabel` is both forms of the unit rather than one string, because the tooltip
 * reads out a count and a single string made it say "1 tools reported". Given
 * explicitly instead of suffixed with an "s": the caller knows its own noun, and a
 * helper that guessed would be wrong the first time something irregular is counted.
 */
export function horizontalBarOptions(
  valueLabel: { one: string; many: string },
  theme: ChartTheme,
  maxValue = 0,
): ChartOptions<"bar"> {
  const { color } = theme;
  // About 7px per 12px digit, plus the 6px gap before the label.
  const valueLabelWidth = maxValue.toLocaleString().length * 7 + 10;
  return {
    indexAxis: "y",
    responsive: true,
    maintainAspectRatio: false,
    // Drawn at its final value, not grown into it. The library animates bars from zero
    // on every render, and a dashboard re-renders whenever any of its reads settle — so
    // a figure already on screen would replay its own animation because a different card
    // finished loading. It also means a screenshot or a recording catches the chart
    // mid-grow and shows numbers that were never the measurement.
    animation: false,
    // Room at the right for the value sitting past the end of the longest bar.
    layout: { padding: { right: Math.max(28, valueLabelWidth) } },
    plugins: {
      // One series, so there is nothing for a legend to disambiguate — the
      // card's own heading already says what is plotted.
      legend: { display: false },
      // In options rather than the plugin, because react-chartjs-2 only re-reads options on a theme change.
      barValueLabels: { color: color.textMuted, font: `12px ${theme.font.body}` },
      tooltip: {
        backgroundColor: color.bgElevated,
        borderColor: color.borderStrong,
        borderWidth: 1,
        titleColor: color.text,
        bodyColor: color.textMuted,
        padding: 10,
        displayColors: false,
        callbacks: {
          // Zero takes the plural, which is what English does: "0 tools reported".
          label: (item) =>
            `${(item.parsed.x ?? 0).toLocaleString()} ${
              item.parsed.x === 1 ? valueLabel.one : valueLabel.many
            }`,
        },
      },
    },
    scales: {
      x: {
        beginAtZero: true,
        // Headroom past the longest bar for its value label.
        grace: "10%",
        border: { color: color.border },
        // Whole things are being counted, so a "2.5" tick would be a lie.
        ticks: { color: color.textMuted, precision: 0, font: { size: 12 } },
        grid: { color: color.border, lineWidth: 1, tickLength: 0 },
      },
      y: {
        border: { color: color.border },
        // Category names are what the reader scans for: page text at 80%, strong but not glaring on dark.
        // Long refs give up their middle, up to ~40% of the chart; the tooltip keeps the full ref.
        ticks: {
          color: `${color.text}cc`,
          font: { size: 12 },
          callback(value) {
            const maxChars = Math.max(12, Math.floor((this.chart.width * 0.4) / 7));
            return truncateMiddle(this.getLabelForValue(Number(value)), maxChars);
          },
        },
        // A gridline per category would draw a line through every bar.
        grid: { display: false },
      },
    },
  };
}

/**
 * Writes each bar's value just past its end.
 *
 * `dataviz` wants the value on the mark rather than left to the axis, and with
 * three bars there is no risk of the flood that makes direct labels unreadable.
 * Drawn here instead of with a plugin dependency: it is a dozen lines of canvas
 * and the alternative is another package in a shared tree.
 */
export const barValueLabels: Plugin<"bar", BarValueLabelOptions> = {
  id: "barValueLabels",
  afterDatasetsDraw(chart, _args, options) {
    const { ctx } = chart;
    const meta = chart.getDatasetMeta(0);
    if (!meta) return;

    ctx.save();
    ctx.fillStyle = options.color;
    ctx.font = options.font;
    ctx.textAlign = "left";
    ctx.textBaseline = "middle";

    meta.data.forEach((element, index) => {
      const value = chart.data.datasets[0]?.data[index];
      if (typeof value !== "number") return;
      // 6px clear of the rounded end, so the glyph never touches the mark.
      ctx.fillText(value.toLocaleString(), element.x + 6, element.y);
    });

    ctx.restore();
  },
};
