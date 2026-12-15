import { useTheme } from "@emotion/react";
import { Tooltip } from "antd";
import { zoneAbbreviation } from "./scheduleTiming";

/** A schedule's time zone as a muted second line under its cadence, with the IANA name on hover or focus. */
export function ScheduleZone({ timeZone }: { timeZone?: string }) {
  const theme = useTheme();
  const zone = timeZone || "UTC";
  const short = zoneAbbreviation(zone);
  const css = { display: "block", width: "fit-content", fontSize: 12, color: theme.color.textMuted, whiteSpace: "nowrap", textDecoration: "none" } as const;
  if (short === zone) return <span data-testid="schedule-zone" css={css}>{short}</span>;
  // Focusable so a keyboard can open the tooltip with the full name.
  return (
    <Tooltip title={zone} trigger={["hover", "focus"]}>
      <abbr data-testid="schedule-zone" tabIndex={0} css={css}>
        {short}
      </abbr>
    </Tooltip>
  );
}
