// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import {
  COMPOSER_QUOTA_WINDOW_KEY,
  composerQuotaWindow,
  DEFAULT_COMPOSER_QUOTA_WINDOW,
  matchesComposerQuotaWindow,
  parseComposerQuotaWindow,
  pickComposerQuotaWindow,
  setComposerQuotaWindow,
} from "./composer-quota-window";
import type { UsageWindow } from "./usage-windows";

const win = (overrides: Partial<UsageWindow> & Pick<UsageWindow, "label" | "window_minutes" | "used_percent">): UsageWindow => ({
  ...overrides,
});

afterEach(() => {
  localStorage.clear();
  vi.restoreAllMocks();
});

describe("composerQuotaWindow preference", () => {
  it("defaults to tightest and falls back safely on corrupted localStorage values", () => {
    expect(composerQuotaWindow()).toBe(DEFAULT_COMPOSER_QUOTA_WINDOW);
    for (const raw of [null, "", "auto", "30d", "tightest", "5H", "{}", "null"]) {
      expect(parseComposerQuotaWindow(raw)).toBe("tightest");
    }
    localStorage.setItem(COMPOSER_QUOTA_WINDOW_KEY, "corrupted-value");
    expect(composerQuotaWindow()).toBe("tightest");
  });

  it("writes 5h and 7d, clears storage on tightest, and dispatches storage events", () => {
    const events: Array<{ key: string | null; oldValue: string | null; newValue: string | null }> = [];
    const onStorage = (e: StorageEvent) => {
      events.push({ key: e.key, oldValue: e.oldValue, newValue: e.newValue });
    };
    window.addEventListener("storage", onStorage);
    try {
      setComposerQuotaWindow("7d");
      expect(localStorage.getItem(COMPOSER_QUOTA_WINDOW_KEY)).toBe("7d");
      expect(composerQuotaWindow()).toBe("7d");

      setComposerQuotaWindow("5h");
      expect(localStorage.getItem(COMPOSER_QUOTA_WINDOW_KEY)).toBe("5h");
      expect(composerQuotaWindow()).toBe("5h");

      setComposerQuotaWindow("tightest");
      expect(localStorage.getItem(COMPOSER_QUOTA_WINDOW_KEY)).toBeNull();
      expect(composerQuotaWindow()).toBe("tightest");

      expect(events).toEqual([
        { key: COMPOSER_QUOTA_WINDOW_KEY, oldValue: null, newValue: "7d" },
        { key: COMPOSER_QUOTA_WINDOW_KEY, oldValue: "7d", newValue: "5h" },
        { key: COMPOSER_QUOTA_WINDOW_KEY, oldValue: "5h", newValue: null },
      ]);
    } finally {
      window.removeEventListener("storage", onStorage);
    }
  });

  it("tolerates unavailable localStorage on read and write", () => {
    vi.spyOn(Storage.prototype, "getItem").mockImplementation(() => { throw new Error("denied"); });
    vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => { throw new Error("denied"); });
    expect(composerQuotaWindow()).toBe("tightest");
    expect(() => setComposerQuotaWindow("7d")).not.toThrow();
  });
});

describe("matchesComposerQuotaWindow & pickComposerQuotaWindow", () => {
  it("matches standard 5h/7d windows by minutes and canonical labels", () => {
    const fiveHour = win({ label: "5h", window_minutes: 300, used_percent: 40 });
    const sevenDay = win({ label: "7d", window_minutes: 10080, used_percent: 15 });
    const oneWeek = win({ label: "1w", window_minutes: 0, used_percent: 25 });
    const daily = win({ label: "24h", window_minutes: 1440, used_percent: 80 });

    expect(matchesComposerQuotaWindow(fiveHour, "5h")).toBe(true);
    expect(matchesComposerQuotaWindow(fiveHour, "7d")).toBe(false);
    expect(matchesComposerQuotaWindow(sevenDay, "7d")).toBe(true);
    expect(matchesComposerQuotaWindow(sevenDay, "5h")).toBe(false);
    expect(matchesComposerQuotaWindow(oneWeek, "7d")).toBe(true);
    expect(matchesComposerQuotaWindow(daily, "5h")).toBe(false);
    expect(matchesComposerQuotaWindow(daily, "7d")).toBe(false);
  });

  it("supports localized or descriptive label/title fallbacks when window_minutes is absent", () => {
    expect(matchesComposerQuotaWindow({ label: "five_hour", window_minutes: 0 }, "5h")).toBe(true);
    expect(matchesComposerQuotaWindow({ label: "5-hour", window_minutes: 0 }, "5h")).toBe(true);
    expect(matchesComposerQuotaWindow({ label: "", title: "5 小时额度", window_minutes: 0 }, "5h")).toBe(true);
    expect(matchesComposerQuotaWindow({ label: "", title: "5時間枠", window_minutes: 0 }, "5h")).toBe(true);
    expect(matchesComposerQuotaWindow({ label: "weekly", window_minutes: 0 }, "7d")).toBe(true);
    expect(matchesComposerQuotaWindow({ label: "", title: "周额度", window_minutes: 0 }, "7d")).toBe(true);
    expect(matchesComposerQuotaWindow({ label: "", title: "7日間", window_minutes: 0 }, "7d")).toBe(true);
    // Avoid false positives on multi-digit numbers or generic cycle words.
    expect(matchesComposerQuotaWindow({ label: "15h", window_minutes: 0 }, "5h")).toBe(false);
    expect(matchesComposerQuotaWindow({ label: "", title: "25 小时", window_minutes: 0 }, "5h")).toBe(false);
    expect(matchesComposerQuotaWindow({ label: "", title: "月周期", window_minutes: 0 }, "7d")).toBe(false);
    expect(matchesComposerQuotaWindow({ label: "", title: "27 天", window_minutes: 0 }, "7d")).toBe(false);
    // Numeric window_minutes takes precedence over descriptive text.
    expect(matchesComposerQuotaWindow({ label: "Weekly", window_minutes: 300 }, "5h")).toBe(true);
    expect(matchesComposerQuotaWindow({ label: "Weekly", window_minutes: 300 }, "7d")).toBe(false);
  });

  it("selects tightest, 5h, or 7d and falls back safely to tightest when the target window is missing", () => {
    const w5h = win({ label: "5h", window_minutes: 300, used_percent: 42 });
    const w7d = win({ label: "7d", window_minutes: 10080, used_percent: 10 });

    expect(pickComposerQuotaWindow([], "tightest")).toBeUndefined();
    expect(pickComposerQuotaWindow([w5h, w7d], "tightest")).toBe(w5h);
    expect(pickComposerQuotaWindow([w5h, w7d], "5h")).toBe(w5h);
    expect(pickComposerQuotaWindow([w5h, w7d], "7d")).toBe(w7d);

    // Account with only a single 7d model pool falls back to 7d when 5h is chosen.
    const pool7d = win({ label: "7d", window_minutes: 10080, used_percent: 30, model: "Gemini" });
    expect(pickComposerQuotaWindow([pool7d], "5h")).toBe(pool7d);

    // Account with only custom windows falls back to the tightest available window.
    const w1h = win({ label: "1h", window_minutes: 60, used_percent: 20 });
    const w30d = win({ label: "30d", window_minutes: 43200, used_percent: 65 });
    expect(pickComposerQuotaWindow([w1h, w30d], "7d")).toBe(w30d);
    expect(pickComposerQuotaWindow([w1h, w30d], "5h")).toBe(w30d);

    // Multiple matching windows pick the tightest among the matching candidates.
    const w7dLoose = win({ label: "7d", window_minutes: 10080, used_percent: 25, title: "Pool A" });
    const w7dTight = win({ label: "7d", window_minutes: 10080, used_percent: 78, title: "Pool B" });
    expect(pickComposerQuotaWindow([w5h, w7dLoose, w7dTight], "7d")).toBe(w7dTight);
  });
});
