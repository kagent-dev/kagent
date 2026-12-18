export const weekdays = ["Sunday", "Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday"];
export const minuteIntervals = [1, 5, 10, 15, 20, 30];

// These are editor fields; arbitrary cron expressions stay in custom mode.
export interface ScheduleTiming {
  frequency: "minutes" | "hourly" | "daily" | "weekly" | "monthly" | "custom";
  interval: number;
  minute: number;
  time: string;
  days: number[];
  monthDay: number;
  cron: string;
}

export function parseSchedule(cron: string): ScheduleTiming {
  const timing: ScheduleTiming = {
    frequency: "custom", interval: 15, minute: 0, time: "09:00", days: [1], monthDay: 1, cron,
  };
  const fields = cron.trim().split(/\s+/);
  if (fields.length !== 5) return timing;
  const [minute, hour, day, month, weekday] = fields;
  if (month !== "*") return timing;
  if (hour === "*" && day === "*" && weekday === "*") {
    const interval = minute === "*" ? 1 : /^\*\/\d+$/.test(minute) ? Number(minute.slice(2)) : 0;
    if (minuteIntervals.includes(interval)) return { ...timing, frequency: "minutes", interval };
    if (/^\d+$/.test(minute) && Number(minute) < 60) {
      return { ...timing, frequency: "hourly", minute: Number(minute) };
    }
  }
  if (!/^\d+$/.test(minute) || Number(minute) > 59 || !/^\d+$/.test(hour) || Number(hour) > 23) return timing;
  timing.time = `${String(Number(hour)).padStart(2, "0")}:${String(Number(minute)).padStart(2, "0")}`;
  if (day === "*" && weekday === "*") return { ...timing, frequency: "daily" };
  if (day === "*" && (/^[0-6](,[0-6])*$/.test(weekday) || weekday === "1-5")) {
    return { ...timing, frequency: "weekly", days: weekday === "1-5" ? [1, 2, 3, 4, 5] : weekday.split(",").map(Number) };
  }
  if (/^\d+$/.test(day) && Number(day) >= 1 && Number(day) <= 31 && weekday === "*") {
    return { ...timing, frequency: "monthly", monthDay: Number(day) };
  }
  return timing;
}

export function scheduleCron(timing: ScheduleTiming): string {
  const [hour, minute] = timing.time.split(":").map(Number);
  switch (timing.frequency) {
    case "minutes": return `${timing.interval === 1 ? "*" : `*/${timing.interval}`} * * * *`;
    case "hourly": return `${timing.minute} * * * *`;
    case "daily": return `${minute} ${hour} * * *`;
    case "weekly": return `${minute} ${hour} * * ${timing.days.join(",") === "1,2,3,4,5" ? "1-5" : timing.days.join(",")}`;
    case "monthly": return `${minute} ${hour} ${timing.monthDay} * *`;
    case "custom": return timing.cron.trim();
  }
}

/** The browser's time zone as the locale abbreviates it today, such as "PST" or "GMT+1". */
export function localZoneName(now = new Date()): string {
  return new Intl.DateTimeFormat(undefined, { timeZoneName: "short" })
    .formatToParts(now)
    .find((part) => part.type === "timeZoneName")?.value ?? "local";
}

/** A zone's short name ("UTC", "PDT", "CET"), trying en-GB for European names en-US lacks; the IANA name when only an offset exists. */
export function zoneAbbreviation(timeZone: string, now = new Date()): string {
  for (const locale of ["en-US", "en-GB"]) {
    try {
      // Chromium writes London's winter zone as "GMT+0".
      const name = new Intl.DateTimeFormat(locale, { timeZone, timeZoneName: "short" })
        .formatToParts(now).find((part) => part.type === "timeZoneName")?.value?.replace(/^GMT[+\-−]0$/, "GMT");
      if (name && !/^(GMT|UTC)[+\-−]/.test(name)) return name;
    } catch {
      break;
    }
  }
  return timeZone;
}

export function scheduleDescription(cron: string): string {
  const timing = parseSchedule(cron);
  switch (timing.frequency) {
    case "minutes": return timing.interval === 1 ? "Every minute" : `Every ${timing.interval} minutes`;
    case "hourly": return `Every hour at :${String(timing.minute).padStart(2, "0")}`;
    case "daily": return `Every day at ${timing.time}`;
    case "weekly": return `${timing.days.join(",") === "1,2,3,4,5" ? "Weekdays" : `Weekly on ${timing.days.map((day) => weekdays[day]).join(", ")}`} at ${timing.time}`;
    case "monthly": return `Monthly on the ${ordinal(timing.monthDay)} at ${timing.time}`;
    case "custom": return describeCron(cron) ?? `Custom: ${cron}`;
  }
}

const months = ["Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"];
const monthNames = ["JAN", "FEB", "MAR", "APR", "MAY", "JUN", "JUL", "AUG", "SEP", "OCT", "NOV", "DEC"];
const dayNames = ["SUN", "MON", "TUE", "WED", "THU", "FRI", "SAT"];

/** Expands a cron list such as `1,4-6` or `MON-FRI`, or returns undefined for anything else. */
function cronValues(field: string, min: number, max: number, names: string[] = [], offset = 0): number[] | undefined {
  const value = (token: string) => {
    const named = names.indexOf(token.toUpperCase());
    const number = named >= 0 ? named + offset : /^\d+$/.test(token) ? Number(token) : NaN;
    return number >= min && number <= max ? number : undefined;
  };
  const values = new Set<number>();
  for (const part of field.split(",")) {
    const [from, to, extra] = part.split("-");
    const start = value(from);
    const end = to === undefined ? start : value(to);
    if (extra !== undefined || start === undefined || end === undefined || end < start) return undefined;
    for (let n = start; n <= end; n++) values.add(n);
  }
  return [...values].sort((a, b) => a - b);
}

function joinWords(words: string[]) {
  return words.length <= 1 ? words.join("") : `${words.slice(0, -1).join(", ")} and ${words[words.length - 1]}`;
}

const clock = (hour: number, minute: number) => `${String(hour).padStart(2, "0")}:${String(minute).padStart(2, "0")}`;

function ordinal(n: number) {
  const suffix = n % 100 >= 11 && n % 100 <= 13 ? "th" : ["th", "st", "nd", "rd"][n % 10] ?? "th";
  return `${n}${suffix}`;
}

/** Plain words for the common cron shapes the editor has no control for, else undefined. */
export function describeCron(cron: string): string | undefined {
  const fields = cron.trim().split(/\s+/);
  if (fields.length !== 5) return undefined;
  const [minuteField, hourField, dayField, monthField, weekdayField] = fields;
  const minute = cronValues(minuteField, 0, 59);
  const hours = cronValues(hourField, 0, 23);
  if (minute?.length !== 1 || !hours) return undefined;
  const contiguous = hours.length > 2 && hours[hours.length - 1] - hours[0] === hours.length - 1;
  const at = contiguous
    ? `, hourly from ${clock(hours[0], minute[0])} to ${clock(hours[hours.length - 1], minute[0])}`
    : ` at ${joinWords(hours.map((hour) => clock(hour, minute[0])))}`;

  const monthList = monthField === "*" ? undefined : cronValues(monthField, 1, 12, monthNames, 1);
  if (monthField !== "*" && !monthList) return undefined;
  const everyMonth = !monthList || monthList.length === 12;
  const inMonths = everyMonth ? undefined : monthList.map((month) => months[month - 1]).join(", ");

  if (dayField !== "*" && weekdayField !== "*") return undefined;
  if (dayField !== "*") {
    const days = cronValues(dayField, 1, 31);
    if (!days) return undefined;
    const onDays = `the ${joinWords(days.map(ordinal))}`;
    if (everyMonth) return `Monthly on ${onDays}${at}`;
    if (monthList.length === 1) return `Yearly on ${months[monthList[0] - 1]} ${joinWords(days.map(String))}${at}`;
    if (monthList.join(",") === "1,4,7,10") return `Quarterly on ${onDays}${at}`;
    return `${inMonths} on ${onDays}${at}`;
  }
  let when = "Every day";
  if (weekdayField !== "*") {
    const days = cronValues(weekdayField, 0, 7, dayNames)?.map((day) => day % 7);
    if (!days) return undefined;
    const unique = [...new Set(days)].sort((a, b) => a - b);
    when = unique.join(",") === "1,2,3,4,5" ? "Weekdays" : `Weekly on ${unique.map((day) => weekdays[day]).join(", ")}`;
  }
  return `${when}${inMonths ? ` in ${inMonths}` : ""}${at}`;
}
