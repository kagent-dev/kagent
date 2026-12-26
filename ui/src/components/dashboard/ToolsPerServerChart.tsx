import { useMemo } from "react";
import { Bar } from "react-chartjs-2";
import { Empty, Typography } from "antd";
import { useTheme } from "@emotion/react";
import { Link } from "react-router-dom";
import type { ToolServerResponse } from "@/api";
import { rowStateStyles } from "@/components/agent/controlStyles";
import { paths } from "@/router/routes";
import {
  SERIES_COLOR,
  barValueLabels,
  horizontalBarOptions,
} from "./chartTheme";

const { Text } = Typography;

/** Bars drawn before the rest collapse into a "N more servers" link. */
const MAX_ROWS = 10;
/** One bar's slot, and the x axis below the bars. */
const ROW_HEIGHT = 36;
const AXIS_HEIGHT = 40;

interface ToolsPerServerChartProps {
  servers: ToolServerResponse[];
  /** True when the servers could not be read at all. */
  hasError: boolean;
  isLoading: boolean;
}

/**
 * How many tools each MCP server has reported.
 *
 * Comparing magnitude across a few named things, so: bars, one hue, and no
 * legend — there is a single series and the heading already names it. Horizontal
 * because the categories are `namespace/name` refs that will not fit under a
 * vertical column.
 *
 * A server reporting nothing is drawn as the zero it is, not dropped. A server
 * with no tools is the interesting row on this chart — it usually means the
 * controller has not completed a handshake — and hiding it would make the
 * cluster look healthier than it is. Past the top ten, the link below the chart
 * counts the servers left off and how many of them have no tools.
 */
export function ToolsPerServerChart({
  servers,
  hasError,
  isLoading,
}: ToolsPerServerChartProps) {
  const theme = useTheme();

  const { chart, hidden, hiddenEmpty, maxValue } = useMemo(() => {
    const sorted = [...servers].sort(
      (a, b) => b.discoveredTools.length - a.discoveredTools.length,
    );
    const rows = sorted.slice(0, MAX_ROWS);
    const rest = sorted.slice(MAX_ROWS);

    return {
      hidden: rest.length,
      hiddenEmpty: rest.filter((server) => server.discoveredTools.length === 0).length,
      maxValue: rows[0]?.discoveredTools.length ?? 0,
      chart: {
        labels: rows.map((server) => server.ref),
        datasets: [
          {
            label: "Tools",
            data: rows.map((server) => server.discoveredTools.length),
            backgroundColor: SERIES_COLOR,
            // Thin marks: the bar never fills its band, so the leftover is air.
            maxBarThickness: 24,
            // Rounded at the value end, square where it meets the baseline.
            borderRadius: 4,
            borderSkipped: "start" as const,
            // No ring. A 2px border in the surface colour was meant to separate
            // neighbouring bars, but `maxBarThickness` already leaves air between them,
            // so all it did was eat 2px off every bar — visible as a seam on the short
            // ones and a mismatch between a bar's length and its value.
          },
        ],
      },
    };
  }, [servers]);

  const options = useMemo(
    () => horizontalBarOptions({ one: "tool reported", many: "tools reported" }, theme, maxValue),
    [theme, maxValue],
  );

  // A failed read must not be drawn as a chart of zeroes: an empty plot with
  // real axes looks like a measurement, and this is the absence of one.
  if (hasError) {
    return (
      <Text data-testid="tools-chart-unavailable" css={{ color: theme.color.textMuted }}>
        Tool counts are unavailable while the server list cannot be read.
      </Text>
    );
  }

  if (!isLoading && servers.length === 0) {
    return (
      <Empty
        image={Empty.PRESENTED_IMAGE_SIMPLE}
        data-testid="tools-chart-empty"
        description="No MCP servers are registered yet."
      />
    );
  }

  const rowCount = Math.max(chart.labels.length, 1);

  return (
    <div>
      <div
        data-testid="tools-per-server-chart"
        // A fixed slot per bar, so bars keep their spacing however tall the card is.
        // The canvas is out of flow so it never holds the card open as the window shrinks.
        css={{
          position: "relative",
          height: rowCount * ROW_HEIGHT + AXIS_HEIGHT,
          "& canvas": { position: "absolute", inset: 0 },
        }}
      >
        <Bar
          data={chart}
          options={options}
          plugins={[barValueLabels]}
          aria-label="Discovered tools per MCP server"
        />
      </div>
      {hidden > 0 ? (
        <Link
          to={paths.mcpServers}
          data-testid="tools-chart-more"
          css={{
            ...rowStateStyles(theme),
            display: "inline-block",
            marginTop: theme.space(2),
            padding: `2px ${theme.space(2)}`,
            borderRadius: theme.radius.sm,
            fontSize: 12,
            color: theme.color.textMuted,
            "&:hover, &:active": { color: theme.color.text },
          }}
        >
          {hidden.toLocaleString()} more {hidden === 1 ? "server" : "servers"}
          {hiddenEmpty > 0 ? `, ${hiddenEmpty.toLocaleString()} with no tools` : ""}
        </Link>
      ) : null}
    </div>
  );
}
