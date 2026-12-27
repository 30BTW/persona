// Pure helpers for Agent session snooze state, preset deadlines, and wake-time formatting (#44352).
import type { Session } from "./types";
import { timeMs } from "./times";

/** Reports whether session s has an active future snooze deadline at nowMs. */
export function isSessionSnoozed(s: Pick<Session, "snoozed_until"> | undefined, nowMs = Date.now()): boolean {
  if (!s?.snoozed_until) return false;
  const until = timeMs(s.snoozed_until);
  return Number.isFinite(until) && until > nowMs;
}

/** Computes quick snooze preset deadlines in local time, returned as ISO-8601 UTC strings. */
export function snoozePresetUntil(preset: "2h" | "tonight" | "tomorrow_morning", now = new Date()): string {
  const base = new Date(now.getTime());
  if (preset === "2h") {
    return new Date(base.getTime() + 2 * 60 * 60 * 1000).toISOString();
  }
  if (preset === "tonight") {
    const target = new Date(base.getFullYear(), base.getMonth(), base.getDate(), 20, 0, 0, 0);
    // If it is already past 19:00 local time, fall forward by 2 hours so "Tonight" is always meaningfully in the future.
    if (target.getTime() <= base.getTime() + 60 * 60 * 1000) {
      return new Date(base.getTime() + 2 * 60 * 60 * 1000).toISOString();
    }
    return target.toISOString();
  }
  // Tomorrow at 09:00 local time.
  const target = new Date(base.getFullYear(), base.getMonth(), base.getDate() + 1, 9, 0, 0, 0);
  return target.toISOString();
}

/** Formats a snooze wake time compactly for sidebar row hints (HH:MM today, or Mon/Date HH:MM on another day). */
export function formatSnoozeWakeTime(iso: string | undefined, now = new Date(), locale?: string): string {
  if (!iso) return "";
  const ms = timeMs(iso);
  if (!Number.isFinite(ms)) return "";
  const d = new Date(ms);
  const sameDay = d.getFullYear() === now.getFullYear()
    && d.getMonth() === now.getMonth()
    && d.getDate() === now.getDate();
  try {
    if (sameDay) {
      return new Intl.DateTimeFormat(locale, { hour: "2-digit", minute: "2-digit" }).format(d);
    }
    return new Intl.DateTimeFormat(locale, { month: "short", day: "numeric", hour: "2-digit", minute: "2-digit" }).format(d);
  } catch {
    return new Intl.DateTimeFormat(undefined, { hour: "2-digit", minute: "2-digit" }).format(d);
  }
}

/** Formats a Date as a local datetime-local input default value (YYYY-MM-DDTHH:MM). */
export function toDateTimeLocalValue(date: Date): string {
  const pad = (n: number) => String(n).padStart(2, "0");
  return `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())}T${pad(date.getHours())}:${pad(date.getMinutes())}`;
}

/** Partition visible/offline Agent sessions into active rows and sorted snoozed rows (#44352). */
export function collectSnoozedSessions(
  shown: readonly Session[],
  offline: readonly Session[],
  filter: string,
  keyOf: (s: Session) => string,
  nowMs = Date.now(),
): { snoozed: Session[]; snoozedKeys: Set<string> } {
  if (filter !== "all") return { snoozed: [], snoozedKeys: new Set() };
  const snoozed: Session[] = [];
  const snoozedKeys = new Set<string>();
  for (const s of shown) {
    if (!isSessionSnoozed(s, nowMs)) continue;
    const k = keyOf(s);
    if (snoozedKeys.has(k)) continue;
    snoozedKeys.add(k);
    snoozed.push(s);
  }
  for (const s of offline) {
    if (!isSessionSnoozed(s, nowMs)) continue;
    const k = keyOf(s);
    if (snoozedKeys.has(k)) continue;
    snoozedKeys.add(k);
    snoozed.push(s);
  }
  snoozed.sort((a, b) => (a.snoozed_until ?? "").localeCompare(b.snoozed_until ?? ""));
  return { snoozed, snoozedKeys };
}
