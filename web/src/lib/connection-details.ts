// Detailed connection explanations and relative retry/offline facts for ConnectionDetails (ConnectionPill.tsx).
// Kept out of lib/connection.ts so the first screen (which only reads connPhase / phaseTone / connStatus) does not
// carry these strings or helpers.
import { formatDate, t } from "../i18n";
import type { ConnLink, ConnPhase } from "./connection";

/** One sentence on why. */
export function phaseExplanation(p: ConnPhase): string {
  switch (p) {
    case "online":
      return t("lib-connection.online_detail");
    case "no_network":
      return t("lib-connection.no_network_detail");
    case "restarting":
      return t("lib-connection.restarting_detail");
    case "connecting":
    case "unreachable":
      return t("lib-connection.unreachable_detail");
  }
}

/** Short lines under it: when the next try is, and since when the page has been away. */
export function connFacts(p: ConnPhase, link: ConnLink, now: number): string[] {
  if (p === "online") return [];
  const out: string[] = [];
  if (p !== "no_network" && link.lastError) out.push(link.lastError);
  if (p !== "no_network" && link.nextTry) {
    const s = Math.ceil((link.nextTry - now) / 1000);
    out.push(s > 0 ? t("lib-connection.retry_in", { count: s }) : t("lib-connection.retrying"));
  }
  if (link.lastOnline) out.push(t("lib-connection.last_online", { ago: ago(link.lastOnline, now) }));
  return out;
}

/** "12 s ago", "3 min ago", then the time of day, with the date once it was another day (a laptop shut overnight). */
export function ago(at: number, now: number): string {
  const s = Math.max(0, Math.floor((now - at) / 1000));
  if (s < 60) return t("lib-connection.seconds_ago", { count: s });
  if (s < 3600) return t("lib-connection.minutes_ago", { count: Math.floor(s / 60) });
  const time = formatDate(at, { hour: "2-digit", minute: "2-digit" });
  if (new Date(at).toDateString() === new Date(now).toDateString()) return time;
  return t("lib-format.date_time", { date: formatDate(at, { month: "short", day: "numeric" }), time });
}
