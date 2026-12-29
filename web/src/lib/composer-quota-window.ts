// Message box quota ring window choice (ComposerQuotaRing + Settings › Appearance › Icons & Navigation).
// Kept in its own module so only the lazy quota ring and Settings load it (zero FIRST_SCREEN_BUDGET / IDLE_TIER_BUDGET impact).
import { useSyncExternalStore } from "react";
import { windowMinutes } from "./usage-live";
import type { UsageWindow } from "./usage-windows";

/** Which subscription window the composer quota ring tracks:
 *  tightest (default): whichever applicable window has the highest used percentage;
 *  5h / 7d: the 5-hour or 7-day window, falling back to tightest when the account lacks that window. */
export type ComposerQuotaWindow = "tightest" | "5h" | "7d";

export const COMPOSER_QUOTA_WINDOW_KEY = "persona.composer-quota-window";
export const DEFAULT_COMPOSER_QUOTA_WINDOW: ComposerQuotaWindow = "tightest";
export const COMPOSER_QUOTA_WINDOWS: readonly ComposerQuotaWindow[] = ["tightest", "5h", "7d"];

const FIVE_HOUR_MINUTES = 300;
const SEVEN_DAY_MINUTES = 10080;
const FIVE_HOUR_TEXT = /\b(?:5[\s-]*(?:h|hr|hrs|hour|hours)|five[\s_-]*hours?)\b|(?<![\d.])5\s*(?:小时|時間)/i; // i18n-ignore
const SEVEN_DAY_TEXT = /\b(?:7[\s-]*(?:d|day|days)|1[\s-]*w|weekly|week|seven[\s_-]*days?)\b|(?<![\d.])7\s*(?:天|日)|周(?!期)|週/i; // i18n-ignore

/** Normalize a stored window choice, falling back to the default on missing or corrupted values. */
export function parseComposerQuotaWindow(raw: string | null): ComposerQuotaWindow {
  return raw === "5h" || raw === "7d" ? raw : DEFAULT_COMPOSER_QUOTA_WINDOW;
}

function readRaw(): string | null {
  try {
    return typeof localStorage === "undefined" ? null : localStorage.getItem(COMPOSER_QUOTA_WINDOW_KEY);
  } catch {
    return null;
  }
}

export function composerQuotaWindow(): ComposerQuotaWindow {
  return parseComposerQuotaWindow(readRaw());
}

/** Persist the chosen composer quota ring window in this browser; the default stores nothing. */
export function setComposerQuotaWindow(mode: ComposerQuotaWindow): void {
  const normalized = parseComposerQuotaWindow(mode);
  const next = normalized === DEFAULT_COMPOSER_QUOTA_WINDOW ? null : normalized;
  let oldValue: string | null = null;
  try {
    if (typeof localStorage !== "undefined") {
      oldValue = localStorage.getItem(COMPOSER_QUOTA_WINDOW_KEY);
      if (next === null) localStorage.removeItem(COMPOSER_QUOTA_WINDOW_KEY);
      else localStorage.setItem(COMPOSER_QUOTA_WINDOW_KEY, next);
    }
  } catch {
    // storage unavailable: nothing is kept, the default stays
  }
  if (typeof window !== "undefined") {
    try {
      window.dispatchEvent(new StorageEvent("storage", { key: COMPOSER_QUOTA_WINDOW_KEY, oldValue, newValue: next }));
    } catch {
      window.dispatchEvent(new Event("storage"));
    }
  }
}

function subscribe(listener: () => void): () => void {
  if (typeof window === "undefined") return () => {};
  const onStorage = (event: Event) => {
    const key = (event as StorageEvent).key;
    if (key == null || key === COMPOSER_QUOTA_WINDOW_KEY) listener();
  };
  window.addEventListener("storage", onStorage);
  return () => window.removeEventListener("storage", onStorage);
}

export function useComposerQuotaWindow(): ComposerQuotaWindow {
  return useSyncExternalStore(subscribe, composerQuotaWindow, () => DEFAULT_COMPOSER_QUOTA_WINDOW);
}

/** Whether a usage window represents the requested 5-hour or 7-day cycle. */
export function matchesComposerQuotaWindow(
  w: Pick<UsageWindow, "label" | "window_minutes" | "title">,
  target: Exclude<ComposerQuotaWindow, "tightest">,
): boolean {
  const minutes = windowMinutes(w);
  const expected = target === "5h" ? FIVE_HOUR_MINUTES : SEVEN_DAY_MINUTES;
  if (minutes > 0) return minutes === expected;
  const text = `${w.label} ${w.title ?? ""}`.trim();
  if (!text) return false;
  return (target === "5h" ? FIVE_HOUR_TEXT : SEVEN_DAY_TEXT).test(text);
}

function tightestWindow(windows: readonly UsageWindow[]): UsageWindow {
  return windows.reduce((best, w) => (w.used_percent > best.used_percent ? w : best));
}

/** Pick the window to draw on the composer quota ring, falling back to the tightest window when the chosen cycle is absent. */
export function pickComposerQuotaWindow(
  windows: readonly UsageWindow[],
  preference: ComposerQuotaWindow,
): UsageWindow | undefined {
  if (!windows.length) return undefined;
  if (preference !== "tightest") {
    const matches = windows.filter((w) => matchesComposerQuotaWindow(w, preference));
    if (matches.length) return tightestWindow(matches);
  }
  return tightestWindow(windows);
}
