// Installed PWA Dock/app icon badge via the Badging API (#49156):
// - Needs you > 0 always takes precedence: navigator.setAppBadge(needs) (unread results never inflate the actionable count).
// - Needs you == 0 with >= 1 eligible unread Agent result: navigator.setAppBadge() (flag / dot badge).
// - Needs you == 0 with 0 eligible unread Agent results: navigator.clearAppBadge().
// - Electron desktop hosts own their native badge via window.personaDesktop.setBadge, so Badging API calls are skipped there.
// Loaded only through the lazy attention-signals runtime (never imported statically by the first-screen shell or sw.ts).
import type { AgentMutes } from "./agent-groups";
import { quietUnread } from "./agent-filter";
import type { Viewing } from "./attention";
import { activityOf } from "./format";
import { isSessionHidden } from "./hidden-sessions";
import { managerMuted, type NotifyPrefs } from "./notify";
import { agentKey } from "./pins";
import { isMuted } from "./session-actions";
import { isSessionSnoozed } from "./session-snooze";
import type { Session } from "./types";

/** Authoritative desired PWA app badge derived from live hub state. */
export type PwaBadgeState =
  | { kind: "count"; count: number }
  | { kind: "dot" }
  | { kind: "clear" };

/** Subset of the W3C Badging API on Navigator. */
export interface BadgingNavigator {
  setAppBadge?: (contents?: number) => Promise<void> | void;
  clearAppBadge?: () => Promise<void> | void;
}

export interface PwaBadgeInput {
  /** Authoritative "Needs you" badge count (useCounts().badge). */
  needs: number;
  /** Listed Agent sessions from authoritative store state. */
  sessions: readonly Session[];
  /** Explicit session/space mute preferences (store.mutes). */
  mutes: AgentMutes;
  /** Device notification preferences (checked for muted_managers; interruptive push grading never suppresses passive unread dots). */
  prefs?: NotifyPrefs;
  /** Fallback manager id for sessions without an explicit manager field. */
  defaultManager?: string;
  /** Currently open conversation and whether this window is focused and visible. */
  viewing?: Viewing;
  /** Whether agent-introduced/background unread rows are folded from unread indicators. */
  hideQuietUnread?: boolean;
  /** Clock in ms for snooze deadline checks (injectable for tests). */
  nowMs?: number;
}

/** Whether `s` counts as an eligible unread Agent result for the passive PWA Dock dot. */
export function isEligibleUnreadForPwaBadge(
  s: Session,
  opts: Pick<PwaBadgeInput, "mutes" | "prefs" | "defaultManager" | "viewing" | "hideQuietUnread" | "nowMs">,
): boolean {
  if (isSessionHidden(s) || s.hidden_in_agents || s.quiet) return false;
  if (activityOf(s) !== "unread") return false;
  if (isSessionSnoozed(s, opts.nowMs)) return false;
  if (isMuted(s, opts.mutes)) return false;
  if (opts.prefs && managerMuted(opts.prefs, s.manager, opts.defaultManager ?? "")) return false;
  if (opts.hideQuietUnread && quietUnread(s)) return false;
  if (opts.viewing?.focused && opts.viewing.key === agentKey(s)) return false;
  return true;
}

/**
 * Pure, idempotent PWA Dock badge computation from authoritative state:
 * - Needs you > 0 => numeric badge (`needs`), regardless of unread count.
 * - Needs you == 0 and >= 1 eligible unread Agent result => dot badge (`setAppBadge()`).
 * - Otherwise => clear badge (`clearAppBadge()`).
 */
export function computePwaBadge(input: PwaBadgeInput): PwaBadgeState {
  const needs = Number.isFinite(input.needs) && input.needs > 0 ? Math.floor(input.needs) : 0;
  if (needs > 0) return { kind: "count", count: needs };
  return input.sessions.some((s) => isEligibleUnreadForPwaBadge(s, input))
    ? { kind: "dot" }
    : { kind: "clear" };
}

/** Value equality check for deduplicating redundant Badging API calls between snapshots. */
export function samePwaBadgeState(a: PwaBadgeState | undefined, b: PwaBadgeState): boolean {
  if (!a || a.kind !== b.kind) return false;
  return a.kind !== "count" || (b.kind === "count" && a.count === b.count);
}

/** True when running inside the Electron desktop shell, which owns its own native Dock badge. */
export function hasElectronDesktopBridge(
  win: { personaDesktop?: unknown } | undefined = typeof window === "undefined" ? undefined : window,
): boolean {
  return Boolean(win?.personaDesktop);
}

/**
 * Applies `state` via the W3C Badging API with safe fallback:
 * - No-op on Electron desktop hosts (`window.personaDesktop` present).
 * - No-op when `navigator.setAppBadge` / `clearAppBadge` is unsupported.
 * - Swallows synchronous throws and rejected Promises so unsupported/restricted environments never break attention signals.
 */
export function applyPwaBadge(
  state: PwaBadgeState,
  nav: BadgingNavigator | undefined = typeof navigator === "undefined" ? undefined : (navigator as unknown as BadgingNavigator),
  win: { personaDesktop?: unknown } | undefined = typeof window === "undefined" ? undefined : window,
): boolean {
  if (hasElectronDesktopBridge(win) || !nav) return false;
  try {
    if (state.kind === "clear") {
      if (typeof nav.clearAppBadge !== "function") return false;
      const result = nav.clearAppBadge();
      if (result && typeof result.catch === "function") void result.catch(() => {});
      return true;
    }
    if (typeof nav.setAppBadge !== "function") return false;
    const result = state.kind === "count" ? nav.setAppBadge(state.count) : nav.setAppBadge();
    if (result && typeof result.catch === "function") void result.catch(() => {});
    return true;
  } catch {
    return false;
  }
}

/** Clears the installed PWA app badge immediately (sign-out, credential revocation, or shell unmount). */
export function clearPwaBadge(
  nav: BadgingNavigator | undefined = typeof navigator === "undefined" ? undefined : (navigator as unknown as BadgingNavigator),
  win: { personaDesktop?: unknown } | undefined = typeof window === "undefined" ? undefined : window,
): boolean {
  return applyPwaBadge({ kind: "clear" }, nav, win);
}
