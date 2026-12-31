import type { ConversationMessage } from "@/api";

/** Where a message sits in time, as the transcript draws it. */
export interface MessageTime {
  /** When it was sent, or undefined when the time is missing or unreadable. */
  at?: Date;
  /** A day label to draw above it, when it opens a new day. */
  dayLabel?: string;
}

/** The time as a date, or undefined rather than an invalid date. */
export function parseMessageTime(value: string | undefined): Date | undefined {
  if (!value) return undefined;
  const at = new Date(value);
  return Number.isNaN(at.getTime()) ? undefined : at;
}

/** The local calendar day, for comparing two dates by day. */
export function dayKey(at: Date): string {
  return `${at.getFullYear()}-${at.getMonth()}-${at.getDate()}`;
}

/** "Today", "Yesterday", "Mon, Nov 17", or "Nov 3, 2025" outside this year. */
export function dayLabel(at: Date, now: Date, locale?: string): string {
  if (dayKey(at) === dayKey(now)) return "Today";
  const yesterday = new Date(now.getFullYear(), now.getMonth(), now.getDate() - 1);
  if (dayKey(at) === dayKey(yesterday)) return "Yesterday";
  const options: Intl.DateTimeFormatOptions =
    at.getFullYear() === now.getFullYear()
      ? { weekday: "short", month: "short", day: "numeric" }
      : { month: "short", day: "numeric", year: "numeric" };
  return new Intl.DateTimeFormat(locale, options).format(at);
}

/** The time of day, such as "2:41 PM". */
export function timeLabel(at: Date, locale?: string): string {
  return new Intl.DateTimeFormat(locale, { hour: "numeric", minute: "2-digit" }).format(at);
}

/** The full date and time, for the tooltip. */
export function fullTimeLabel(at: Date, locale?: string): string {
  return new Intl.DateTimeFormat(locale, { dateStyle: "full", timeStyle: "short" }).format(at);
}

/**
 * Each message's time, and the day breaks, for a transcript in order.
 *
 * A message opens a new day when its local day differs from the last message that had
 * a time; one without a time neither opens a day nor ends the one it sits in.
 */
export function planMessageTimes(
  messages: readonly Pick<ConversationMessage, "id" | "createdAt">[],
  now: Date,
  locale?: string,
): Map<string, MessageTime> {
  const plan = new Map<string, MessageTime>();
  let lastDay: string | undefined;
  for (const message of messages) {
    const at = parseMessageTime(message.createdAt);
    if (!at) {
      plan.set(message.id, {});
      continue;
    }
    const day = dayKey(at);
    plan.set(message.id, { at, dayLabel: day === lastDay ? undefined : dayLabel(at, now, locale) });
    lastDay = day;
  }
  return plan;
}
