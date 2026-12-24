import { describe, expect, it } from "vitest";
import { dayLabel, fullTimeLabel, parseMessageTime, planMessageTimes, timeLabel } from "./messageTimes";

const NOW = new Date(2026, 10, 20, 15, 0);
const at = (day: number, hour: number, minute: number, month = 10, year = 2026) =>
  new Date(year, month, day, hour, minute).toISOString();
// ICU separates "PM" with a narrow no-break space; compare on plain spaces.
const plain = (text: string) => text.replace(/\s/g, " ");

describe("parseMessageTime", () => {
  it.each([
    ["missing", undefined],
    ["empty", ""],
    ["unreadable", "not a date"],
  ])("returns undefined for a %s time", (_, value) => {
    expect(parseMessageTime(value)).toBeUndefined();
  });

  it("reads an RFC 3339 time", () => {
    expect(parseMessageTime("2026-11-20T14:41:00.000Z")?.toISOString()).toBe("2026-11-20T14:41:00.000Z");
  });
});

describe("dayLabel", () => {
  it.each([
    ["today", at(20, 9, 0), "Today"],
    ["yesterday, across midnight", at(19, 23, 59), "Yesterday"],
    ["earlier this year", at(17, 10, 0), "Tue, Nov 17"],
    ["an earlier year", at(3, 10, 0, 10, 2025), "Nov 3, 2025"],
  ])("labels %s", (_, iso, expected) => {
    expect(dayLabel(new Date(iso), NOW, "en-US")).toBe(expected);
  });

  it("finds yesterday across a month boundary", () => {
    expect(dayLabel(new Date(2026, 10, 30, 22), new Date(2026, 11, 1, 8), "en-US")).toBe("Yesterday");
  });
});

describe("timeLabel", () => {
  it("formats the time of day in the given locale", () => {
    expect(plain(timeLabel(new Date(2026, 10, 20, 14, 41), "en-US"))).toBe("2:41 PM");
  });
});

describe("fullTimeLabel", () => {
  it("names the day, the date and the time", () => {
    expect(plain(fullTimeLabel(new Date(2026, 10, 20, 14, 41), "en-US"))).toBe(
      "Friday, November 20, 2026 at 2:41 PM",
    );
  });
});

describe("planMessageTimes", () => {
  it("opens each local day with a label above its first message", () => {
    const plan = planMessageTimes(
      [
        { id: "a", createdAt: at(19, 10, 0) },
        { id: "b", createdAt: at(19, 23, 59) },
        { id: "c", createdAt: at(20, 0, 1) },
        { id: "d", createdAt: at(20, 9, 0) },
      ],
      NOW,
      "en-US",
    );

    expect([...plan.values()].map((time) => time.dayLabel)).toEqual(["Yesterday", undefined, "Today", undefined]);
    expect(plan.get("c")?.at?.toISOString()).toBe(at(20, 0, 1));
  });

  it("gives a message without a time nothing, and lets the day around it carry on", () => {
    const plan = planMessageTimes(
      [
        { id: "a", createdAt: at(20, 9, 0) },
        { id: "b", createdAt: undefined },
        { id: "c", createdAt: "not a date" },
        { id: "d", createdAt: at(20, 9, 2) },
      ],
      NOW,
      "en-US",
    );

    expect(plan.get("b")).toEqual({});
    expect(plan.get("c")).toEqual({});
    expect(plan.get("d")).toMatchObject({ dayLabel: undefined });
    expect(plan.get("d")?.at).toBeDefined();
  });

  it("opens the day on the first dated message when earlier ones have no time", () => {
    const plan = planMessageTimes(
      [
        { id: "a", createdAt: undefined },
        { id: "b", createdAt: at(20, 9, 0) },
      ],
      NOW,
      "en-US",
    );

    expect(plan.get("a")).toEqual({});
    expect(plan.get("b")?.dayLabel).toBe("Today");
  });
});
