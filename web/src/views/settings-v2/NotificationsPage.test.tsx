// @vitest-environment jsdom
// Settings v2 NotificationsPage consolidation, 1:1 SSOT right-rail TOC, lazy Message Sources,
// real read/write controls, and legacy settings_v2=off non-regression (#23352 PR 3).
import { act, Suspense } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";

const mediaState = vi.hoisted(() => ({ phone: false, reduced: false }));
vi.hoisted(() => {
  window.matchMedia = ((query: string) => ({
    get matches() {
      if (query === "(prefers-reduced-motion: reduce)") return mediaState.reduced;
      if (query.includes("max-width")) return mediaState.phone;
      return false;
    },
    media: query,
    onchange: null,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});

import { initI18n } from "../../i18n";
import { loadPages } from "../../lib/lazy-page";
import { resetSourceConversationsForTest } from "../../lib/messaging-sources";
import { writeSettingsScrollMode } from "../../lib/settings/scroll-mode";
import { NotificationSettings } from "../settings/NotificationSettings";
import { SettingsV2Shell } from "./SettingsV2Shell";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let appShell: HTMLDivElement;
let root: Root;

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });

const flush = async (times = 10) => {
  for (let i = 0; i < times; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

function installMockObservers(scrollerWidth = 1052) {
  class FakeResizeObserver {
    private cb: ResizeObserverCallback;
    constructor(cb: ResizeObserverCallback) {
      this.cb = cb;
    }
    observe(target: Element) {
      Object.defineProperty(target, "clientWidth", { configurable: true, value: scrollerWidth });
      this.cb(
        [{ contentRect: { width: scrollerWidth } } as ResizeObserverEntry],
        {} as ResizeObserver,
      );
    }
    unobserve() {}
    disconnect() {}
  }

  class FakeIntersectionObserver {
    observe() {}
    unobserve() {}
    disconnect() {}
  }

  vi.stubGlobal("ResizeObserver", FakeResizeObserver);
  vi.stubGlobal("IntersectionObserver", FakeIntersectionObserver);
}

beforeAll(async () => {
  await loadPages();
});

beforeEach(async () => {
  mediaState.phone = false;
  mediaState.reduced = false;
  localStorage.clear();
  resetSourceConversationsForTest();
  writeSettingsScrollMode(false);
  await initI18n("en");
  installMockObservers(1052);
  vi.stubGlobal("Notification", {
    permission: "granted",
    requestPermission: vi.fn(async () => "granted"),
  });

  appShell = document.createElement("div");
  appShell.setAttribute("data-app-shell", "");
  host = document.createElement("div");
  appShell.append(host);
  document.body.append(appShell);
  root = createRoot(host);
});

afterEach(async () => {
  act(() => root.unmount());
  appShell.remove();
  localStorage.clear();
  resetSourceConversationsForTest();
  writeSettingsScrollMode(false);
  history.replaceState(null, "", "/settings");
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  await initI18n("zh-Hans");
});

describe("Settings v2 NotificationsPage", () => {
  it("consolidates notifications and lazy message sources into 4 titled cards with 1:1 right-rail TOC and zero outer footers", async () => {
    const requests: { url: string; method: string; body?: unknown }[] = [];
    let prefsBody = {
      input: true,
      done: "long",
      long_turn_seconds: 30,
      quiet: { enabled: false, start: "23:00", end: "07:00" },
    };
    let lnEnabled = true;
    let urgentRing = true;

    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = typeof input === "string" ? input : input.toString();
        const method = init?.method ?? "GET";
        const body = typeof init?.body === "string" ? JSON.parse(init.body) : undefined;
        requests.push({ url, method, body });

        if (url.includes("/devices/") && url.includes("/prefs")) {
          if (method === "PUT" && body && typeof body === "object") {
            prefsBody = { ...prefsBody, ...(body as typeof prefsBody) };
          }
          return json(prefsBody);
        }
        if (url.includes("/push/ln-mode")) {
          if (method === "PUT" && body && typeof body === "object" && "enabled" in body) {
            lnEnabled = Boolean((body as { enabled: boolean }).enabled);
          }
          return json({ enabled: lnEnabled });
        }
        if (url.includes("/assistant/urgent-call")) {
          if (method === "PUT" && body && typeof body === "object" && "ring_computers" in body) {
            urgentRing = Boolean((body as { ring_computers: boolean }).ring_computers);
          }
          return json({ can_write: true, settings: { ring_computers: urgentRing } });
        }
        if (url.includes("/api/v1/messaging")) {
          return json({
            sources: [
              { id: "feishu", name: "Feishu", capabilities: ["read", "send"] },
              { id: "mail", name: "Mail", capabilities: ["read_only"] },
            ],
          });
        }
        return json({});
      }),
    );

    history.replaceState(null, "", "/settings?tab=notifications");
    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await act(async () => vi.dynamicImportSettled());
    await flush();

    // Exactly 4 titled cards, zero untitled cards, zero outer footers.
    const groups = [...host.querySelectorAll<HTMLElement>("[data-group]")];
    expect(groups).toHaveLength(4);
    const titles = groups.map((g) => g.querySelector("[data-group-title]")?.textContent?.trim());
    expect(titles).toEqual([
      "Browser & Offline",
      "Sound & Quiet Hours",
      "Agent Alerts",
      "Message Sources",
    ]);
    expect(host.querySelectorAll("[data-group-footer]")).toHaveLength(0);

    // SSOT right-rail TOC aligns 1:1 with the 4 cards.
    const rail = host.querySelector('[data-settings-toc="rail"]');
    expect(rail).not.toBeNull();
    const tocItems = [...rail!.querySelectorAll("button")].map((b) => b.textContent?.trim());
    expect(tocItems).toEqual(titles);

    // Card 1: Browser notifications switch enables Always show switch.
    const sysSwitch = host.querySelector<HTMLButtonElement>(
      '[data-settings-row="notify-system"] [role="switch"]',
    )!;
    const alwaysSwitch = host.querySelector<HTMLButtonElement>(
      '[data-settings-row="notify-system-always"] [role="switch"]',
    )!;
    expect(alwaysSwitch.disabled).toBe(true);
    await act(async () => sysSwitch.click());
    await flush();
    expect(sysSwitch.getAttribute("aria-checked")).toBe("true");
    expect(alwaysSwitch.disabled).toBe(false);

    // Card 2: Alert sound, Urgent calls ring computers, and Quiet hours work inside one card.
    const soundSwitch = host.querySelector<HTMLButtonElement>(
      '[data-settings-row="notify-sound"] [role="switch"]',
    )!;
    await act(async () => soundSwitch.click());
    expect(localStorage.getItem("persona.attentionSound")).toBe("1");

    const urgentSwitch = host.querySelector<HTMLButtonElement>(
      '[data-settings-row="notify-urgent-computers"] [role="switch"]',
    )!;
    expect(urgentSwitch.getAttribute("aria-checked")).toBe("true");
    await act(async () => urgentSwitch.click());
    await flush();
    expect(requests.some((r) => r.url.includes("/assistant/urgent-call") && r.method === "PUT")).toBe(
      true,
    );

    const quietSwitch = host.querySelector<HTMLButtonElement>(
      '[data-settings-row="notify-quiet"] [role="switch"]',
    )!;
    expect(host.querySelector('input[type="time"]')).toBeNull();
    await act(async () => quietSwitch.click());
    await flush();
    expect(host.querySelectorAll('input[type="time"]')).toHaveLength(2);
    const quietPut = requests.find(
      (r) =>
        r.url.includes("/prefs") &&
        r.method === "PUT" &&
        typeof r.body === "object" &&
        r.body !== null &&
        "quiet" in r.body,
    );
    expect(quietPut).toBeDefined();

    // Card 3: When something needs you, When an agent finishes segmented radios, and Low-distraction mode.
    const inputSwitch = host.querySelector<HTMLButtonElement>(
      '[data-settings-row="notify-input"] [role="switch"]',
    )!;
    await act(async () => inputSwitch.click());
    await flush();
    expect(prefsBody.input).toBe(false);

    const radios = [...host.querySelectorAll<HTMLButtonElement>('[role="radio"]')];
    expect(radios).toHaveLength(3);
    expect(radios[1].getAttribute("aria-checked")).toBe("true");
    await act(async () => radios[2].click());
    await flush();
    expect(prefsBody.done).toBe("always");

    const lowDistractionSwitch = host.querySelector<HTMLButtonElement>(
      '[data-settings-row="low-distraction"] [role="switch"]',
    )!;
    expect(lowDistractionSwitch.getAttribute("aria-checked")).toBe("true");
    expect(host.querySelector('[data-settings-row="held-pushes"]')).not.toBeNull();
    await act(async () => lowDistractionSwitch.click());
    await flush();
    expect(lnEnabled).toBe(false);
    expect(host.querySelector('[data-settings-row="held-pushes"]')).toBeNull();

    // Card 4: Lazy-loaded Message Sources (sidebar entry, discovered sources, AI assistants, coding Agents).
    expect(host.querySelector('[data-settings-row="messages-entry"]')).not.toBeNull();
    expect(host.querySelector('[data-messaging-source="feishu"]')).not.toBeNull();
    expect(host.querySelector('[data-messaging-source="mail"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-row="messages-agents"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-row="messages-mix-coding"]')).not.toBeNull();

    const feishuSwitch = host.querySelector<HTMLButtonElement>(
      '[data-messaging-source="feishu"] [role="switch"]',
    )!;
    expect(feishuSwitch.getAttribute("aria-checked")).toBe("true");
    await act(async () => feishuSwitch.click());
    expect(feishuSwitch.getAttribute("aria-checked")).toBe("false");
  });

  it("handles hub prefs load failure with retry and unsupported low-distraction cleanly while keeping Alert sound usable", async () => {
    let prefsCalls = 0;
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL) => {
        const url = typeof input === "string" ? input : input.toString();
        if (url.includes("/devices/") && url.includes("/prefs")) {
          prefsCalls++;
          if (prefsCalls === 1) return json({ error: "hub unreachable" }, 500);
          return json({ input: true, done: "off", quiet: { enabled: false, start: "23:00", end: "07:00" } });
        }
        if (url.includes("/push/ln-mode")) {
          return json({ error: "not found" }, 404);
        }
        if (url.includes("/api/v1/messaging")) {
          return json({ sources: [] });
        }
        return json({});
      }),
    );

    history.replaceState(null, "", "/settings?tab=notifications");
    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await act(async () => vi.dynamicImportSettled());
    await flush();

    // Alert sound works even when hub prefs failed.
    const soundSwitch = host.querySelector<HTMLButtonElement>(
      '[data-settings-row="notify-sound"] [role="switch"]',
    )!;
    await act(async () => soundSwitch.click());
    expect(localStorage.getItem("persona.attentionSound")).toBe("1");

    // Low-distraction explains unsupported hub cleanly.
    expect(host.textContent).toContain("Update your Persona server");

    // Retry reloads hub prefs and unlocks Agent Alerts controls.
    const retryBtn = [...host.querySelectorAll<HTMLButtonElement>("button")].find(
      (b) => b.textContent?.trim() === "Retry",
    )!;
    expect(retryBtn).toBeDefined();
    await act(async () => retryBtn.click());
    await flush();
    expect(host.querySelector('[role="radiogroup"]')).not.toBeNull();
  });

  it("leaves legacy NotificationSettings (settings_v2=off) completely untouched", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL) => {
        const url = typeof input === "string" ? input : input.toString();
        if (url.includes("/devices/") && url.includes("/prefs")) {
          return json({ input: true, done: "long", quiet: { enabled: false, start: "23:00", end: "07:00" } });
        }
        if (url.includes("/push/ln-mode")) return json({ enabled: true });
        return json({});
      }),
    );

    await act(async () => {
      root.render(<NotificationSettings />);
    });
    await flush();

    // Legacy view still preserves its original outer footers and device note.
    expect(host.querySelectorAll("[data-group-footer]").length).toBeGreaterThanOrEqual(4);
    expect(host.textContent).toContain("Browser notification settings apply to this browser.");
  });
});
