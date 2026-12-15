import { useTheme } from "@emotion/react";
import { Tooltip } from "antd";
import { zoneAbbreviation } from "./scheduleTiming";

/** A schedule's time zone as a muted second line under its cadence, with the IANA name on hover. */
export function ScheduleZone({ timeZone }: { timeZone?: string }) {
  const theme = useTheme();
  const zone = timeZone || "UTC";
  return <Tooltip title={zone}>
    <span data-testid="schedule-zone" css={{ display: "block", width: "fit-content", fontSize: 12, color: theme.color.textMuted, whiteSpace: "nowrap" }}>
      {zoneAbbreviation(zone)}
    </span>
  </Tooltip>;
}
