import { describe, expect, it } from "vitest";
import { parseSchedule, scheduleCron, scheduleDescription } from "./scheduleTiming";

describe("schedule controls", () => {
  it.each([
    ["* * * * *", "minutes", "Every minute"],
    ["*/15 * * * *", "minutes", "Every 15 minutes"],
    ["5 * * * *", "hourly", "Every hour at :05"],
    ["0 0 * * *", "daily", "Every day at 00:00"],
    ["45 23 * * *", "daily", "Every day at 23:45"],
    ["0 9 * * 1-5", "weekly", "Weekdays at 09:00"],
    ["30 8 * * 1,3,5", "weekly", "Weekly on Monday, Wednesday, Friday at 08:30"],
    ["0 12 * * 0", "weekly", "Weekly on Sunday at 12:00"],
    ["0 9 31 * *", "monthly", "Monthly on day 31 at 09:00"],
  ])("round-trips %s through its controls", (cron, frequency, description) => {
    const timing = parseSchedule(cron);
    expect(timing.frequency).toBe(frequency);
    expect(scheduleCron(timing)).toBe(cron);
    expect(scheduleDescription(cron)).toBe(description);
  });

  it.each([
    "*/7 * * * *", // Not a constant interval across the hour boundary.
    "0 9 1 * 1", // Cron combines day-of-month and day-of-week with OR.
    "0 9 * 1 *",
    "0 9-17 * * 1-5",
    "0 9 * * MON-FRI",
    "0 9 * * 7",
    "0 24 * * *",
    "60 9 * * *",
    "0 9 32 * *",
    "0 9 * * * *",
  ])("preserves unsupported expressions in advanced mode: %s", (cron) => {
    expect(parseSchedule(cron).frequency).toBe("custom");
    expect(scheduleCron(parseSchedule(cron))).toBe(cron);
  });

  it.each([
    ["0 6 1 1 *", "On day 1 of January at 06:00"],
    ["0 8 1 1,4,7,10 *", "On day 1 of January, April, July and October at 08:00"],
    ["0 9 1,15 * *", "On day 1 and 15 of every month at 09:00"],
    ["0 9-17 * * 1-5", "Weekdays, hourly from 09:00 to 17:00"],
    ["0 9 * * MON-FRI", "Weekdays at 09:00"],
    ["30 7 * * 6,7", "Every Sunday and Saturday at 07:30"],
    ["0 9 * 1 *", "Every day in January at 09:00"],
    ["0 9,17 * * *", "Every day at 09:00 and 17:00"],
  ])("describes the custom expression %s in words", (cron, description) => {
    expect(scheduleDescription(cron)).toBe(description);
  });

  it.each(["*/7 * * * *", "0 9 1 * 1", "0 */2 * * *", "0 24 * * *", "0 9 * * * *"])(
    "keeps the raw expression where it has no plain wording: %s",
    (cron) => {
      expect(scheduleDescription(cron)).toBe(`Custom: ${cron}`);
    },
  );
});
