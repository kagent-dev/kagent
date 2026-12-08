/** The units a duration field offers, largest first, in seconds. */
export const DURATION_UNITS = [
  { value: 3600, label: "hours" },
  { value: 60, label: "minutes" },
  { value: 1, label: "seconds" },
];

// Rounded to the nanosecond, so 0.1 minutes is 6 seconds rather than 6.000000000000001.
export const roundSeconds = (value: number) => Math.round(value * 1e9) / 1e9;

/** The largest unit that shows `seconds` as a whole number. */
export function unitFor(seconds: number | null): number {
  if (seconds === null || seconds <= 0) return 1;
  return DURATION_UNITS.find((unit) => Number.isInteger(seconds / unit.value))?.value ?? 1;
}

/** Seconds from a Go duration such as "5s", "1m30s" or "1.5h"; null when empty or unparsable. */
export function secondsFromDuration(text: string): number | null {
  const value = text.trim();
  if (!value) return null;
  const scale: Record<string, number> = { h: 3600, m: 60, s: 1, ms: 1e-3, us: 1e-6, "µs": 1e-6, ns: 1e-9 };
  const parts = [...value.matchAll(/(\d+(?:\.\d+)?)(h|ms|m|s|us|µs|ns)/g)];
  if (parts.length === 0 || parts.map((part) => part[0]).join("") !== value) return null;
  return parts.reduce((total, [, amount, unit]) => total + Number(amount) * scale[unit], 0);
}

/** Seconds as a Go duration, or "" for none. */
export const durationFromSeconds = (seconds: number | null) => (seconds === null ? "" : `${seconds}s`);

/** Seconds as the string a numeric field holds, or "" for none. */
export const secondsText = (seconds: number | null) => (seconds === null ? "" : String(seconds));

/** A numeric field's string as seconds, or null when empty or not a number. */
export function secondsFromText(text: string): number | null {
  const value = text.trim();
  return value && Number.isFinite(Number(value)) ? Number(value) : null;
}

