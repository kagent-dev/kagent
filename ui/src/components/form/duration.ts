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

/** Seconds in words, in the unit a duration field would show: "15 minutes", "1 hour", "90 seconds". */
export function durationLabel(seconds: number): string {
  const unit = DURATION_UNITS.find((each) => each.value === unitFor(seconds)) ?? DURATION_UNITS[2];
  const amount = roundSeconds(seconds / unit.value);
  return `${amount} ${amount === 1 ? unit.label.slice(0, -1) : unit.label}`;
}

/** Seconds from a Go duration such as "5s", "1m30s", ".5s" or "0"; null when empty or unparsable. */
export function secondsFromDuration(text: string): number | null {
  const value = text.trim();
  if (!value) return null;
  if (value === "0") return 0;
  const scale: Record<string, number> = { h: 3600, m: 60, s: 1, ms: 1e-3, us: 1e-6, "µs": 1e-6, ns: 1e-9 };
  const parts = [...value.matchAll(/(\d+\.?\d*|\.\d+)(h|ms|m|s|us|µs|ns)/g)];
  if (parts.length === 0 || parts.map((part) => part[0]).join("") !== value) return null;
  return parts.reduce((total, [, amount, unit]) => total + Number(amount) * scale[unit], 0);
}

/** Seconds as a Go duration, or "" for none. Never in exponent notation, which Go rejects. */
export const durationFromSeconds = (seconds: number | null) =>
  seconds === null ? "" : `${seconds.toFixed(9).replace(/\.?0+$/, "")}s`;

/** Seconds as the string a numeric field holds, or "" for none. */
export const secondsText = (seconds: number | null) => (seconds === null ? "" : String(seconds));

/** A numeric field's string as seconds, or null when empty or not a number. */
export function secondsFromText(text: string): number | null {
  const value = text.trim();
  return value && Number.isFinite(Number(value)) ? Number(value) : null;
}
