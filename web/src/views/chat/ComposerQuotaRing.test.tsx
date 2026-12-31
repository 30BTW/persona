// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { initI18n } from "../../i18n";
import { COMPOSER_QUOTA_WINDOW_KEY, setComposerQuotaWindow } from "../../lib/composer-quota-window";
import { SIDEBAR_USAGE_ALERT_KEY, usageAlertAt } from "../../lib/sidebar-usage";
import { ComposerQuotaWindowRow } from "../settings/LookSettings";
import { HOVER_OPEN_MS } from "../../ui/useHoverPopover";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import * as manualQuota from "../../lib/manual-quota";
import * as models from "../../lib/session-models";
import * as usageRefresh from "../../lib/usage-refresh";
import * as usage from "../../lib/usage-windows";
import * as placementsClient from "../../lib/ui-placements-client";
import { installPlacementCounter } from "../../lib/ui-placement-activation";
import type { Session } from "../../lib/types";
import type { PublicPlacements } from "../../lib/ui-placements-client";
import { uIPlacementID, uIPlacementManagerID, uIPlacementRegionID, uIPlacementRevision, uIPlacementScope } from "../../lib/ui-placements-wire";
import { COMPOSER_QUOTA_RING_REGION } from "./composer-quota-ring-placements";
import { ComposerQuotaRing } from "./ComposerQuotaRing";
import { LazyComposerQuotaRing } from "./LazyComposerQuotaRing";

const compactMedia = vi.hoisted(() => ({ value: false }));

vi.mock("../../lib/viewport", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../lib/viewport")>()),
  useMedia: () => compactMedia.value,
}));

function placementSnapshot(visibility: "pinned" | "hidden", scope: "web:regular" | "web:compact" = "web:regular", hosts = ["web"]): PublicPlacements {
  return {
    layout: {
      owner: { kind: "hub_public", hub_scope: "example-hub", manager_id: uIPlacementManagerID("carrier") },
      revision: uIPlacementRevision("ring-test"),
      baseline: [],
      overrides: [],
    },
    recommendation: { digest: "ring-test", baseline: [] },
    effective: [
      {
        scope: uIPlacementScope(scope),
        region_id: uIPlacementRegionID(COMPOSER_QUOTA_RING_REGION),
        entries: [{ id: uIPlacementID("core/composer.quota-ring"), binding: { hosts }, visibility }],
      },
    ],
  };
}

function account(provider: string, name: string, short: number, weekly: number): usage.UsageAccount {
  const resets_at = new Date(Date.now() + 600_000).toISOString();
  return {
    id: name, provider, name, local: true, sampled_at: new Date().toISOString(),
    windows: [
      { label: "5h", window_minutes: 300, used_percent: 100 - short, resets_at },
      { label: "7d", window_minutes: 10080, used_percent: 100 - weekly, resets_at },
    ],
  };
}

let host: HTMLDivElement;
let root: Root;

function show(engine: string, provider = engine, model?: string) {
  act(() => root.render(<ComposerQuotaRing machineId="desktop" selection={{ engine, provider, model }} />));
}

function button() {
  const trigger = host.querySelector("button");
  expect(trigger).not.toBeNull();
  return trigger!;
}
const dialog = () => document.querySelector<HTMLElement>('[role="dialog"]');

beforeEach(() => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  compactMedia.value = false;
  vi.spyOn(placementsClient, "usePublicUIPlacements").mockReturnValue(undefined);
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  vi.spyOn(models, "readAgentLauncherNames").mockResolvedValue();
  vi.spyOn(models, "machineLauncherList").mockReturnValue([]);
  vi.spyOn(usage, "useUsageWindows").mockReturnValue([account("claude", "Claude Pro", 58, 90), account("codex", "Codex Plus", 83, 8)]);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  localStorage.removeItem(SIDEBAR_USAGE_ALERT_KEY);
  localStorage.removeItem(COMPOSER_QUOTA_WINDOW_KEY);
  vi.useRealTimers();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

it("shows the selected account after the lazy composer ring loads", async () => {
  act(() => root.render(<LazyComposerQuotaRing machineId="desktop" selection={{ engine: "codex", provider: "codex" }} />));
  expect(host.querySelector("button")).toBeNull();
  expect(host.querySelector('[aria-hidden="true"]')).not.toBeNull();
  await act(async () => { await vi.dynamicImportSettled(); });
  expect(button().textContent).toBe("8%");
});

it("switches between selected accounts including two launchers on one machine", () => {
  const plus = account("codex", "Plus", 23, 60);
  const pro = account("codex", "Pro", 45, 80);
  plus.machine_launchers = { desktop: ["personal"] };
  pro.machine_launchers = { desktop: ["work"] };
  vi.mocked(usage.useUsageWindows).mockReturnValue([plus, pro]);
  show("codex", "personal");
  expect(button().textContent).toBe("23%");
  show("codex", "work");
  expect(button().textContent).toBe("45%");
});

it("takes the tighter window in either order regardless of protection thresholds", () => {
  show("claude");
  expect(button().textContent).toBe("58%");
  show("codex");
  expect(button().textContent).toBe("8%");
  const plan = account("codex", "Plus", 43, 50);
  plan.windows[1].protect_percent = 90;
  vi.mocked(usage.useUsageWindows).mockReturnValue([plan]);
  show("codex");
  expect(button().textContent).toBe("43%");
});

it("follows the Resources tone when the alert level changes, including protected windows", () => {
  const plan = account("codex", "Plus", 35, 60);
  plan.windows[0].protect_percent = 90;
  vi.mocked(usage.useUsageWindows).mockReturnValue([plan]);
  show("codex");
  act(() => button().click());

  for (const level of [25, 26, 65]) {
    act(() => {
      localStorage.setItem(SIDEBAR_USAGE_ALERT_KEY, String(level));
      window.dispatchEvent(new StorageEvent("storage", { key: SIDEBAR_USAGE_ALERT_KEY }));
    });
    const expected = usage.remainingTone(35, 10, usageAlertAt());
    expect(button().classList.contains("text-" + expected)).toBe(true);
    expect(button().querySelector("span > span:last-child")?.classList.contains("text-ink-2")).toBe(expected === "green");
    const bars = dialog()!.querySelectorAll(".bg-current");
    expect(bars[0].classList.contains("text-" + expected)).toBe(true);
    expect(bars[1].classList.contains("text-" + usage.remainingTone(60))).toBe(true);
  }

  for (const left of [usage.REMAINING_WARN_HEADROOM, usage.REMAINING_WARN_HEADROOM - 1, 0]) {
    vi.mocked(usage.useUsageWindows).mockReturnValue([account("codex", "Plus", left, 100)]);
    show("codex");
    expect(button().classList.contains("text-" + usage.remainingTone(left))).toBe(true);
  }
});

it("opens all accounts on hover and click with resets and current account highlighted", () => {
  vi.useFakeTimers();
  const claude = account("claude", "Claude Pro", 58, 90);
  vi.mocked(usage.useUsageWindows).mockReturnValue([claude, account("codex", "Codex Plus", 83, 8)]);
  show("claude");
  act(() => {
    button().dispatchEvent(new PointerEvent("pointerover", { bubbles: true, pointerType: "mouse" }));
    vi.advanceTimersByTime(HOVER_OPEN_MS);
  });
  const panel = dialog();
  expect(panel).not.toBeNull();
  expect(panel!.querySelector('[aria-current="true"]')?.textContent).toContain("Claude Pro");
  expect(panel!.textContent).toContain("Codex Plus");
  const labels = Array.from(panel!.querySelectorAll("span"), (node) => node.textContent);
  expect(labels.filter((text) => text === "7d")).toHaveLength(2);
  expect(labels.filter((text) => text === "5h")).toHaveLength(2);
  expect(labels).toContain("8%");
  expect(labels.filter((text) => text === usage.resetLabel(claude.windows[0].resets_at))).toHaveLength(4);
  act(() => button().click());
  act(() => { window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape" })); });
  expect(dialog()).toBeNull();
  act(() => button().click());
  expect(dialog()?.textContent).toContain("Codex Plus");
});

it("hides for unmatched, ambiguous and empty data", () => {
  show("unknown");
  expect(host.querySelector("button")).toBeNull();
  const plan = account("codex", "Plus", 15, 30);
  for (const accounts of [[], [plan, { ...plan, id: "other" }], [{ ...plan, windows: [] }]]) {
    vi.mocked(usage.useUsageWindows).mockReturnValue(accounts);
    show("codex");
    expect(host.querySelector("button")).toBeNull();
  }
});

it("tracks rapid model switches within a shared Google subscription synchronously", () => {
  const google = account("antigravity", "Google AI Pro", 97, 0);
  google.windows[0].model = "Claude";
  google.windows[1].model = "Gemini";
  vi.mocked(usage.useUsageWindows).mockReturnValue([google]);
  show("agy", "agy", "Gemini");
  for (const model of ["Claude", "Gemini", "Claude", "Gemini", "Claude"]) {
    show("agy", "agy", model);
    expect(button().textContent).toBe(model === "Claude" ? "97%" : "0%");
  }
});

it("omits stale hide_stale_windows accounts from the disclosure while keeping unflagged stale rows", () => {
  const claude = account("claude", "Claude Pro", 58, 90);
  const staleFlagged: usage.UsageAccount = {
    ...account("antigravity", "Stale Agy", 63, 40),
    stale: true,
    hide_stale_windows: true,
  };
  const expiredAtFlagged: usage.UsageAccount = {
    ...account("antigravity", "Expired Agy", 72, 55),
    stale_at: new Date(Date.now() - 1000).toISOString(),
    hide_stale_windows: true,
  };
  const legacyStale: usage.UsageAccount = {
    ...account("codex", "Legacy Codex", 35, 70),
    stale: true,
  };
  vi.mocked(usage.useUsageWindows).mockReturnValue([claude, staleFlagged, expiredAtFlagged, legacyStale]);
  show("claude");
  act(() => button().click());
  const panel = dialog();
  expect(panel).not.toBeNull();
  expect(panel!.textContent).toContain("Claude Pro");
  expect(panel!.textContent).toContain("Legacy Codex");
  expect(panel!.textContent).not.toContain("Stale Agy");
  expect(panel!.textContent).not.toContain("Expired Agy");
  expect(panel!.textContent).not.toContain("63%");
  expect(panel!.textContent).not.toContain("72%");
});

it("stays visible without a hub placement snapshot and when the entry is pinned", () => {
  show("codex");
  expect(button().textContent).toBe("8%");

  vi.mocked(placementsClient.usePublicUIPlacements).mockReturnValue(placementSnapshot("pinned"));
  show("codex");
  expect(button().textContent).toBe("8%");
});

it("hides on web regular and compact scopes when the placement is hidden", () => {
  vi.mocked(placementsClient.usePublicUIPlacements).mockReturnValue(placementSnapshot("hidden", "web:regular"));
  show("codex");
  expect(host.querySelector("button")).toBeNull();

  compactMedia.value = true;
  vi.mocked(placementsClient.usePublicUIPlacements).mockReturnValue(placementSnapshot("hidden", "web:compact"));
  show("codex");
  expect(host.querySelector("button")).toBeNull();
});

it("does not apply a placement published for another host", () => {
  vi.mocked(placementsClient.usePublicUIPlacements).mockReturnValue(placementSnapshot("hidden", "web:regular", ["ios"]));
  show("codex");
  expect(button().textContent).toBe("8%");
});

it("counts a direct click with the active form factor", () => {
  const seen: Array<{ id: string; form: string | undefined; surface: string }> = [];
  installPlacementCounter((form, _region, id, surface) => seen.push({ id, form, surface }));
  compactMedia.value = true;
  show("codex");
  act(() => button().click());
  expect(seen).toEqual([{ id: "core/composer.quota-ring", form: "compact", surface: "direct" }]);
});

it("switches between tightest, 5h, and 7d windows and syncs with storage events and Settings", () => {
  // Claude Pro: 5h has 58% left (tighter), 7d has 90% left.
  act(() => root.render(<><ComposerQuotaRing machineId="desktop" selection={{ engine: "claude", provider: "claude" }} /><ComposerQuotaWindowRow /></>));
  const ringButton = () => host.querySelector<HTMLButtonElement>('[data-ui-placement="core/composer.quota-ring"]')!;
  const radios = () => [...host.querySelectorAll<HTMLButtonElement>('[data-settings-row="composer-quota-window"] [role="radio"]')];

  expect(ringButton().textContent).toBe("58%");
  expect(radios().map((b) => b.getAttribute("aria-checked"))).toEqual(["true", "false", "false"]);

  // Pick 7 days in Settings -> ring immediately shows 90% and highlights the 7d row in the popover.
  act(() => radios()[2].click());
  expect(ringButton().textContent).toBe("90%");
  expect(localStorage.getItem(COMPOSER_QUOTA_WINDOW_KEY)).toBe("7d");
  act(() => ringButton().click());
  expect(dialog()?.querySelector('[data-active-window="true"]')?.textContent).toContain("7d");

  // Cross-tab storage event switching to 5h updates both ring and Settings row.
  act(() => {
    localStorage.setItem(COMPOSER_QUOTA_WINDOW_KEY, "5h");
    window.dispatchEvent(new StorageEvent("storage", { key: COMPOSER_QUOTA_WINDOW_KEY, newValue: "5h" }));
  });
  expect(ringButton().textContent).toBe("58%");
  expect(radios().map((b) => b.getAttribute("aria-checked"))).toEqual(["false", "true", "false"]);
  expect(dialog()?.querySelector('[data-active-window="true"]')?.textContent).toContain("5h");

  // Codex Plus has 5h=83% left, 7d=8% left: 5h preference shows 83% (green), tightest shows 8% (orange/red).
  act(() => root.render(<ComposerQuotaRing machineId="desktop" selection={{ engine: "codex", provider: "codex" }} />));
  expect(button().textContent).toBe("83%");
  act(() => setComposerQuotaWindow("tightest"));
  expect(button().textContent).toBe("8%");
  expect(localStorage.getItem(COMPOSER_QUOTA_WINDOW_KEY)).toBeNull();
});

it("falls back to the tightest window when the selected cycle is absent or storage is corrupted", () => {
  const resets_at = new Date(Date.now() + 600_000).toISOString();
  const weeklyOnly: usage.UsageAccount = {
    id: "agy-weekly", provider: "antigravity", name: "Google AI Pro", local: true, sampled_at: new Date().toISOString(),
    windows: [{ label: "7d", window_minutes: 10080, used_percent: 35, resets_at, model: "Gemini" }],
  };
  vi.mocked(usage.useUsageWindows).mockReturnValue([weeklyOnly]);
  act(() => setComposerQuotaWindow("5h"));
  show("agy", "agy", "Gemini");
  expect(button().textContent).toBe("65%");

  vi.mocked(usage.useUsageWindows).mockReturnValue([account("codex", "Codex Plus", 83, 8)]);
  localStorage.setItem(COMPOSER_QUOTA_WINDOW_KEY, "invalid-mode");
  act(() => { window.dispatchEvent(new StorageEvent("storage", { key: COMPOSER_QUOTA_WINDOW_KEY })); });
  show("codex");
  expect(button().textContent).toBe("8%");
});

describe("behind an account-pool gateway", () => {
  const soon = () => new Date(Date.now() + 600_000).toISOString();
  /** A seat of the gateway "Relay": raw 7d quota left, the reserve the gateway holds back, and its word on the seat. */
  function seat(name: string, left: number, reserve = 0, place: Partial<usage.UsageSeat> = {}): usage.UsageAccount {
    return {
      id: name, provider: "claude", name, sources: ["Relay"], sampled_at: new Date().toISOString(),
      seats: [{ source: "src-1", state: "available", ...place }],
      windows: [{ label: "7d", window_minutes: 10080, used_percent: 100 - left, resets_at: soon(), ...(reserve ? { protect_percent: 100 - reserve } : {}) }],
    };
  }
  const relaySession = () => show("claude", "work", "Opus 5.5");
  const rows = () => [...dialog()!.querySelectorAll<HTMLElement>("[data-quota-seat]")];
  const route = (quota_route: object | undefined, base_url = "https://gateway.example.com") =>
    vi.mocked(models.machineLauncherList).mockReturnValue([{ name: "work", base_url, quota_route } as never]);

  beforeEach(() => { route({ source: "src-1", provider: "auto" }); });

  it("draws a single gateway account like a local one and says what its reserve holds back", () => {
    vi.mocked(usage.useUsageWindows).mockReturnValue([seat("Max", 45, 15), account("codex", "Codex Plus", 83, 8)]);
    relaySession();
    expect(button().textContent).toBe("45%");
    act(() => button().click());
    expect(dialog()!.querySelector('[aria-current="true"]')?.textContent).toContain("可调度 30%（原始剩余 45%）");
    expect(dialog()!.textContent).toContain("Codex Plus");
  });

  it("sums a pool up as available seats and their equal-weight average", () => {
    vi.mocked(usage.useUsageWindows).mockReturnValue([seat("Resting", 10, 10), seat("A", 60), seat("B", 80), seat("C", 90, 20), account("codex", "Codex Plus", 83, 8)]);
    relaySession();
    expect(button().textContent).toBe("3/4 · 70%");
    expect(button().getAttribute("aria-label")).toBe("Relay · 可用席位 3/4 · 平均可调度 70%");
    expect(button().className).toContain("text-green");
    act(() => button().click());
    expect(dialog()!.textContent).toContain("网关会为每个请求动态选择席位，无法预知下一个席位。百分比是各可用席位的等权平均值。");
    expect(dialog()!.textContent).not.toContain("Codex Plus");
    expect(rows().map((row) => row.dataset.quotaSeat)).toEqual(["available", "available", "available", "cooling"]);
    expect(rows()[1].textContent).toContain("可调度 70%（原始剩余 90%）");
    expect(rows()[2].textContent).not.toContain("原始剩余");
    expect(rows()[3].textContent).toContain("Resting");
    expect(rows()[3].textContent).toContain("冷却中 · 可调度 0%（原始剩余 10%）");
    expect(rows()[3].textContent).toContain(usage.resetLabel(seat("", 0).windows[0].resets_at));
  });

  it("says why each seat is out, and how many have no reading, without naming them", () => {
    vi.spyOn(usage, "usageUnreadSeats").mockReturnValue([{ source: "src-1", provider: "claude", state: "available" }, { source: "src-1", provider: "claude", state: "paused" }]);
    const until = new Date(Date.now() + 1_800_000).toISOString();
    vi.mocked(usage.useUsageWindows).mockReturnValue([
      seat("Open", 60), seat("Paused", 95, 0, { state: "paused" }), seat("Resting", 90, 0, { state: "cooling", recovers_at: until }),
      seat("Unsaid", 90, 0, { state: "cooling" }), seat("Off", 99, 0, { state: "disabled" }),
      { ...seat("Old", 80), stale: true, sampled_at: new Date(Date.now() - 9 * 3_600_000).toISOString() },
    ]);
    relaySession();
    expect(button().textContent).toBe("2/7 · 60%");
    act(() => button().click());
    const text = Object.fromEntries(rows().map((row) => [row.querySelector(".font-medium")?.textContent.trim() ?? row.dataset.quotaSeat, row.textContent]));
    expect(text.Paused).toContain("网关暂不调度");
    expect(text.Resting).toContain(`冷却中 · ${usage.resetLabel(until)}`);
    expect(text.Unsaid).toContain("冷却中 · 恢复时间未知");
    expect(text.Off).toContain("已移出账号池");
    expect(text.Old).toContain("已过期 · 9小时前");
    expect([text.available, text.paused]).toEqual(["没有额度读数 · 可用：1", "没有额度读数 · 网关暂不调度：1"]);
  });

  it("says so when the gateway gives quota readings only, and when a recovery is only a lower bound", () => {
    const half = seat("Half", 0, 0, { state: undefined });
    half.windows.push({ label: "5h", window_minutes: 300, used_percent: 100 });
    vi.mocked(usage.useUsageWindows).mockReturnValue([seat("A", 60, 0, { state: undefined }), half]);
    relaySession();
    expect(button().getAttribute("aria-label")).toBe("Relay · 有剩余额度的席位 1/2 · 平均剩余 60%");
    act(() => button().click());
    expect(dialog()!.textContent).toContain("网关没有说明哪些席位可以调度，这里只是额度读数。");
    expect(rows()[1].textContent).toContain(`冷却中 · 最早 ${usage.resetLabel(half.windows[0].resets_at)}`);
  });

  it("averages what is left, and says so in every language, where nothing tells what can be scheduled", async () => {
    vi.mocked(usage.useUsageWindows).mockReturnValue([seat("A", 60, 20, { state: undefined }), seat("B", 40, 0, { state: undefined })]);
    for (const [language, words] of [["en", "average left 50%"], ["ja", "平均残り 50%"], ["zh-Hans", "平均剩余 50%"]] as const) {
      await initI18n(language);
      relaySession();
      expect(button().getAttribute("aria-label")).toContain(words);
      expect(button().getAttribute("aria-label")).not.toMatch(/schedul|可调度|割り当て可能/);
    }
    act(() => button().click());
    expect(rows().map((row) => row.textContent)).toEqual([expect.stringContaining("60%"), expect.stringContaining("40%")]);
  });

  it("keeps an out-of-date seat's name and age, but not the windows the manager retired with it", () => {
    const old = { ...seat("Old", 35), stale: true, hide_stale_windows: true, sampled_at: new Date(Date.now() - 9 * 3_600_000).toISOString() };
    vi.mocked(usage.useUsageWindows).mockReturnValue([seat("Open", 60), old]);
    relaySession();
    expect(button().textContent).toBe("1/2 · 60%");
    act(() => button().click());
    expect(rows()[1].textContent).toBe("Old 已过期 · 9小时前");
  });

  it("dates an out-of-date seat that is cooling or paused too, next to the gateway's word on it", () => {
    const until = new Date(Date.now() + 1_800_000).toISOString();
    for (const [place, status] of [
      [{ state: "cooling", recovers_at: until }, `冷却中 · ${usage.resetLabel(until)}`],
      [{ state: "cooling" }, "冷却中 · 恢复时间未知"],
      [{ state: "paused" }, "网关暂不调度"],
    ] as const) {
      const old = { ...seat("Old", 0, 0, place), account_label: "Team", stale: true, hide_stale_windows: true, sampled_at: new Date(Date.now() - 9 * 3_600_000).toISOString() };
      vi.mocked(usage.useUsageWindows).mockReturnValue([seat("Open", 60), old]);
      relaySession();
      expect(button().textContent).toBe("1/2 · 60%");
      if (!dialog()) act(() => button().click());
      const row = rows()[1];
      expect(row.dataset.quotaSeat).toBe(place.state);
      // The whole of the row: no window, no percentage and no reset of the retired reading.
      expect(row.textContent).toBe(`Old Team${status} · 已过期 · 9小时前`);
      expect(row.querySelector(".bg-current")).toBeNull();
      expect(row.textContent).not.toContain(usage.resetLabel(old.windows[0].resets_at));
    }
  });

  it("turns red with no seat available", () => {
    vi.mocked(usage.useUsageWindows).mockReturnValue([seat("A", 0), seat("B", 5, 10), seat("C", 10, 10), seat("D", 0)]);
    relaySession();
    expect(button().textContent).toBe("0/4 · 0%");
    expect(button().className).toContain("text-red");
  });

  it("stays blank for a launcher that pays as it goes, or whose gateway its manager does not name", () => {
    vi.mocked(usage.useUsageWindows).mockReturnValue([seat("A", 60), seat("B", 80), account("claude", "Claude Pro", 58, 90)]);
    for (const [to, url] of [[{}, "https://api.example.com"], [{}, undefined], [undefined, undefined]] as const) {
      route(to, url);
      relaySession();
      expect(host.querySelector("button")).toBeNull();
    }
  });

  it("finds the route of a launcher that left the list, and of a Persona chat in its own manager's", () => {
    vi.mocked(usage.useUsageWindows).mockReturnValue([seat("A", 60)]);
    vi.mocked(models.machineLauncherList).mockReturnValue([]);
    relaySession();
    expect(host.querySelector("button")).toBeNull();
    const left = [{ name: "work", reason: "", quota_route: { source: "src-1" } }];
    vi.spyOn(models, "machineUnavailableLaunchers").mockReturnValue(left);
    relaySession();
    expect(button().textContent).toBe("60%");
    const chat = (info: models.AssistantLaunchers) =>
      act(() => root.render(<ComposerQuotaRing machineId="desktop" selection={{ engine: "claude", provider: "work" }} assistant={{ info, model: "opus" }} />));
    chat({ launchers: [{ name: "work", quota_route: {} }], unavailable: [] });
    expect(host.querySelector("button")).toBeNull();
    chat({ launchers: [{ name: "work", quota_route: { source: "src-1" } }], unavailable: [] });
    expect(button().textContent).toBe("60%");
  });

  it("counts the quota of the model the next message goes to, by every ID its list knows", () => {
    const both = seat("A", 60);
    both.windows.push({ ...both.windows[0], used_percent: 85, model: "Opus" });
    vi.mocked(usage.useUsageWindows).mockReturnValue([both]);
    vi.spyOn(models, "modelList").mockReturnValue({ list: { models: [{ id: "best", name: "Best", resolved: "claude-opus-5-6" }, { id: "sonnet", name: "Sonnet" }] } } as never);
    const session = (more: object) => act(() => root.render(
      <ComposerQuotaRing machineId="desktop" selection={{ engine: "claude", provider: "work" }} session={{ launcher: "work", agent: "claude", ...more } as Session} />));
    session({ requested_model: "sonnet" });
    expect(button().textContent).toBe("60%");
    session({ requested_model: "best" });
    expect(button().textContent).toBe("15%");
    session({ requested_model: "best", pending_model: { model: "sonnet" } });
    expect(button().textContent).toBe("60%");
    session({ requested_model: "sonnet", pending_model: { model: "best", error: "refused" } });
    expect(button().textContent).toBe("60%");
  });

  it("opens from the keyboard and hands the focus back on Escape", () => {
    vi.mocked(usage.useUsageWindows).mockReturnValue([seat("A", 60), seat("B", 80)]);
    relaySession();
    act(() => button().click()); // detail 0: Enter or Space
    expect(document.activeElement).toBe(dialog());
    act(() => { window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape" })); });
    expect(dialog()).toBeNull();
    expect(document.activeElement).toBe(button());
  });

  it("loads the hub's latest reading of the gateway instead of asking the computers, and says so", async () => {
    vi.spyOn(usage, "usageCanRefresh").mockReturnValue(false);
    const read = vi.spyOn(manualQuota, "readUsageWindows").mockResolvedValue({ accounts: [] });
    const native = vi.spyOn(manualQuota, "queryAGYQuota").mockResolvedValue();
    const computers = vi.spyOn(usageRefresh, "refreshUsageWindows").mockResolvedValue();
    // Another computer is signed in to the same account.
    const shared = { ...seat("Shared", 60), provider: "antigravity", local: true, machine_launchers: { laptop: ["agy"] }, stale: true, sampled_at: "" };
    vi.mocked(usage.useUsageWindows).mockReturnValue([shared]);
    show("agy", "work", "Gemini");
    expect(button().getAttribute("aria-label")).toBe("剩余额度 · 数据已过期");
    act(() => button().click());
    expect(dialog()!.textContent).toContain("刷新只会载入网关的最新读数，不会重新查询各账号。");
    await act(async () => retry()!.click());
    expect(dialog()!.querySelector('[role="status"]')?.textContent).toBe("网关还没有更新的读数。");
    expect([read, native, computers].map((spy) => spy.mock.calls.length)).toEqual([1, 0, 0]);
  });
});

const retry = () => [...dialog()!.querySelectorAll("button")].find((b) => b.textContent === "立即刷新");

describe("with only out-of-date readings", () => {
  const old = (provider: string): usage.UsageAccount => ({
    ...account(provider, "Old plan", 0, 0), stale: true, sampled_at: new Date(Date.now() - 2 * 3_600_000).toISOString(),
  });

  it("is neutral, dates the reading and reads again on request", async () => {
    vi.spyOn(usage, "usageCanRefresh").mockReturnValue(true);
    const refresh = vi.spyOn(usageRefresh, "refreshUsageWindows").mockResolvedValue();
    vi.mocked(usage.useUsageWindows).mockReturnValue([old("codex")]);
    show("codex");
    expect(button().textContent).toBe("已过期");
    expect(button().getAttribute("aria-label")).toBe("剩余额度 · 已过期 · 2小时前");
    expect(button().className).toContain("text-ink-3");
    expect(button().className).not.toMatch(/text-(?:green|orange|red)/);
    act(() => button().click());
    expect(dialog()!.textContent).toContain("Old plan");
    expect(dialog()!.textContent).not.toContain("0%");
    refresh.mockRejectedValueOnce(new Error("offline"));
    await act(async () => retry()!.click());
    expect(dialog()!.querySelector('[role="status"]')?.textContent).toBe("刷新失败");
    await act(async () => retry()!.click());
    expect(refresh).toHaveBeenCalledTimes(2);
    expect(dialog()!.querySelector('[role="status"]')?.textContent).toBe("部分额度未能更新");
    vi.mocked(usage.useUsageWindows).mockReturnValue([account("codex", "Old plan", 40, 90)]);
    show("codex");
    expect(button().textContent).toBe("40%");
    expect(dialog()!.querySelector('[aria-current="true"]')?.textContent).toContain("40%");
  });

  it("asks the computer's own Antigravity, and offers nothing when the hub cannot refresh", async () => {
    vi.spyOn(usage, "usageCanRefresh").mockReturnValue(false);
    const query = vi.spyOn(manualQuota, "queryAGYQuota").mockResolvedValue();
    vi.mocked(usage.useUsageWindows).mockReturnValue([{ ...old("antigravity"), hide_stale_windows: true, machine_launchers: { desktop: ["agy"] } }]);
    show("agy");
    act(() => button().click());
    await act(async () => retry()!.click());
    expect(query).toHaveBeenCalledWith("desktop", "agy");
    for (const [engine, mine] of [["codex", old("codex")], ["agy", old("antigravity")]] as const) {
      vi.mocked(usage.useUsageWindows).mockReturnValue([mine]);
      show(engine);
      expect(button().textContent).toBe("已过期");
      expect(retry()).toBeUndefined();
    }
  });

  it("keeps the focus in the panel when a newer reading takes the pressed Refresh away", async () => {
    vi.spyOn(usage, "usageCanRefresh").mockReturnValue(true);
    vi.spyOn(usageRefresh, "refreshUsageWindows").mockResolvedValue();
    vi.mocked(usage.useUsageWindows).mockReturnValue([old("codex")]);
    show("codex");
    act(() => button().click()); // detail 0: Enter or Space
    act(() => retry()!.focus());
    await act(async () => retry()!.click());
    vi.mocked(usage.useUsageWindows).mockReturnValue([account("codex", "Old plan", 40, 90)]);
    show("codex");
    expect(retry()).toBeUndefined();
    expect(document.activeElement).toBe(dialog());
    act(() => { window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape" })); });
    expect(document.activeElement).toBe(button());
    show("codex");
    expect(document.activeElement).toBe(button());
  });
});
