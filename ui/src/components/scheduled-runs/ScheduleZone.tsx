import { useTheme } from "@emotion/react";
import { Tooltip } from "antd";
import { zoneAbbreviation } from "./scheduleTiming";

/** A schedule's time zone as a muted second line under its cadence, with the IANA name on hover or focus. */
export function ScheduleZone({ timeZone }: { timeZone?: string }) {
  const theme = useTheme();
  const zone = timeZone || "UTC";
  const short = zoneAbbreviation(zone);
  const label = (
    <span
      data-testid="schedule-zone"
      // Focusable only when it hides a longer name, so a keyboard can reach the tooltip.
      {...(short === zone ? {} : { tabIndex: 0, "aria-label": zone })}
      css={{ display: "block", width: "fit-content", fontSize: 12, color: theme.color.textMuted, whiteSpace: "nowrap" }}
    >
      {short}
    </span>
  );
  return short === zone ? label : <Tooltip title={zone}>{label}</Tooltip>;
}
