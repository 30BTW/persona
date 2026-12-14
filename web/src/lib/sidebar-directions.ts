// Browser-local visibility preferences and folding helpers for the Web sidebar's Directions section (#31791).
// Stored in localStorage in this browser only, synchronized across tabs via the `storage` event, and removed when at
// default (0 = no automatic folding, matching lib/sidebar-display.ts and lib/sidebar-recent.ts).
import { useSyncExternalStore } from "react";
import type { SidebarDirectionEntry } from "./direction-conversations";
import type { LeaderCounts } from "./direction-names";
import type { FoldedCounts } from "./folded-counts";
import { activityOf, backgroundWaiting } from "./format";
import type { Session } from "./types";

export const DIRECTIONS_FOLD_KEY = "directions";
export const DIRECTIONS_MAX_VISIBLE_KEY = "persona.sidebar-directions-max-visible";
export const DIRECTIONS_MAX_VISIBLE_DEFAULT = 0;
export const DIRECTIONS_MAX_VISIBLE_PRESETS = [0, 3, 5, 8, 10] as const;

export function parseDirectionsMaxVisible(raw: string | null): number {
  if (!raw) return DIRECTIONS_MAX_VISIBLE_DEFAULT;
  const trimmed = raw.trim();
  if (!/^\d+$/.test(trimmed)) return DIRECTIONS_MAX_VISIBLE_DEFAULT;
  const parsed = Number(trimmed);
  return Number.isSafeInteger(parsed) && parsed > 0 ? parsed : DIRECTIONS_MAX_VISIBLE_DEFAULT;
}

function normalizeDirectionsMaxVisible(value: number): number {
  return Number.isSafeInteger(value) && value > 0 ? value : DIRECTIONS_MAX_VISIBLE_DEFAULT;
}

const listeners = new Set<() => void>();
let cached: { raw: string | null; value: number } = { raw: null, value: DIRECTIONS_MAX_VISIBLE_DEFAULT };
let volatileValue: number | null = null;

const notify = () => listeners.forEach((l) => l());
const subscribe = (l: () => void) => {
  listeners.add(l);
  return () => void listeners.delete(l);
};

/** Configured maximum number of visible Directions before overflow folding (`0` = no limit). */
export function getDirectionsMaxVisible(): number {
  if (volatileValue !== null) return volatileValue;
  let raw: string | null = null;
  try {
    raw = localStorage.getItem(DIRECTIONS_MAX_VISIBLE_KEY);
  } catch {
    // storage blocked: default
  }
  if (raw !== cached.raw) cached = { raw, value: parseDirectionsMaxVisible(raw) };
  return cached.value;
}

export function setDirectionsMaxVisible(value: number): void {
  const normalized = normalizeDirectionsMaxVisible(value);
  const raw = normalized === DIRECTIONS_MAX_VISIBLE_DEFAULT ? null : String(normalized);
  try {
    if (raw !== null) localStorage.setItem(DIRECTIONS_MAX_VISIBLE_KEY, raw);
    else localStorage.removeItem(DIRECTIONS_MAX_VISIBLE_KEY);
    volatileValue = null;
  } catch {
    volatileValue = normalized;
  }
  cached = { raw, value: normalized };
  notify();
}

export function resetDirectionsMaxVisible(): number {
  const before = getDirectionsMaxVisible();
  setDirectionsMaxVisible(DIRECTIONS_MAX_VISIBLE_DEFAULT);
  return before;
}

export function useDirectionsMaxVisible(): number {
  return useSyncExternalStore(subscribe, getDirectionsMaxVisible, () => DIRECTIONS_MAX_VISIBLE_DEFAULT);
}

/** Row key used by the sidebar highlight/selection state for a direction entry. */
export function directionRowKey(entry: SidebarDirectionEntry): string {
  if (entry.conversation) return `j:${entry.conversation.session_id}`;
  const mid = entry.external?.machine_id;
  const sid = entry.external?.session_id;
  return mid && sid ? `s:${mid}/${sid}` : `j:${entry.id}`;
}

/** Returns the direction ID matching the currently active/located sidebar key, if any. */
export function activeDirectionId(
  directions: readonly SidebarDirectionEntry[],
  activeKey: string | undefined,
): string | undefined {
  if (!activeKey) return undefined;
  return directions.find((entry) => directionRowKey(entry) === activeKey)?.id;
}

export type VisibleDirectionsPlan<T extends { id: string }> = {
  visible: T[];
  hidden: T[];
  hasOverflow: boolean;
};

/** Splits directions into visible and overflow-folded subsets while keeping an active overflow direction reachable. */
export function partitionVisibleDirections<T extends { id: string }>(
  directions: readonly T[],
  maxVisible: number,
  expanded: boolean,
  activeId?: string,
): VisibleDirectionsPlan<T> {
  if (maxVisible <= 0 || directions.length <= maxVisible) {
    return { visible: [...directions], hidden: [], hasOverflow: false };
  }
  if (expanded) {
    return { visible: [...directions], hidden: [], hasOverflow: true };
  }
  const head = directions.slice(0, maxVisible);
  const tail = directions.slice(maxVisible);
  const activeOverflow = activeId ? tail.find((entry) => entry.id === activeId) : undefined;
  if (activeOverflow) {
    const hidden = tail.filter((entry) => entry.id !== activeOverflow.id);
    return { visible: [...head, activeOverflow], hidden, hasOverflow: hidden.length > 0 };
  }
  return { visible: head, hidden: tail, hasOverflow: tail.length > 0 };
}

/** Compact folded state tally across a set of directions, matching the sidebar's priority order. */
export function directionFoldedCounts(
  entries: readonly SidebarDirectionEntry[],
  counts: ReadonlyMap<string, Pick<LeaderCounts, "needs_you" | "running">>,
  isUnread: (s: Session) => boolean,
): FoldedCounts {
  const result: FoldedCounts = { needs_you: 0, working: 0, bg_waiting: 0, unread: 0 };
  for (const entry of entries) {
    const dc = counts.get(entry.id);
    const conv = entry.conversation;
    const st = conv ? activityOf(conv) : undefined;
    if (st === "needs_you" || (dc?.needs_you ?? 0) > 0) result.needs_you++;
    else if (conv && backgroundWaiting(conv)) result.bg_waiting++;
    else if (st === "working" || dc?.running) result.working++;
    else if (conv && isUnread(conv)) result.unread++;
  }
  return result;
}

// Sync across browser tabs (including storage.clear(), where e.key === null).
if (typeof window !== "undefined") {
  window.addEventListener("storage", (e) => {
    if (e.key === null || e.key === DIRECTIONS_MAX_VISIBLE_KEY) {
      volatileValue = null;
      cached = { raw: null, value: DIRECTIONS_MAX_VISIBLE_DEFAULT };
      notify();
    }
  });
}
