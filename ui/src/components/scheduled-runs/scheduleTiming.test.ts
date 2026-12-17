import { describe, expect, it } from "vitest";
import { parseSchedule, scheduleCron, scheduleDescription, zoneAbbreviation } from "./scheduleTiming";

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
    ["0 9 31 * *", "monthly", "Monthly on the 31st at 09:00"],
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
    ["0 6 1 1 *", "Yearly on Jan 1 at 06:00"],
    ["0 8 1 1,4,7,10 *", "Quarterly on the 1st at 08:00"],
    ["0 6 15 1,3 *", "Jan, Mar on the 15th at 06:00"],
    ["0 9 1,15 * *", "Monthly on the 1st and 15th at 09:00"],
    ["0 9 2,3,11,22,23 * *", "Monthly on the 2nd, 3rd, 11th, 22nd and 23rd at 09:00"],
    ["0 9 1 * *", "Monthly on the 1st at 09:00"],
    ["0 9-17 * * 1-5", "Weekdays, hourly from 09:00 to 17:00"],
    ["0 9 * * MON-FRI", "Weekdays at 09:00"],
    ["30 7 * * 6,7", "Weekly on Sunday, Saturday at 07:30"],
    ["0 9 * 1 *", "Every day in Jan at 09:00"],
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

describe("zoneAbbreviation", () => {
  const winter = new Date("2027-01-15T12:00:00Z");
  const summer = new Date("2027-07-15T12:00:00Z");
  it.each([
    ["UTC", winter, "UTC"],
    ["America/Los_Angeles", winter, "PST"],
    ["America/Los_Angeles", summer, "PDT"],
    ["Europe/Berlin", winter, "CET"],
    ["Europe/Berlin", summer, "CEST"],
    ["Europe/London", winter, "GMT"],
    ["Europe/London", summer, "BST"],
    ["Asia/Tokyo", winter, "Asia/Tokyo"], // Only an offset, so the IANA name.
    ["Not/AZone", winter, "Not/AZone"],
  ])("names %s", (zone, now, name) => {
    expect(zoneAbbreviation(zone, now)).toBe(name);
  });
});
