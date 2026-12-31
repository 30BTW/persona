// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { InboxItem, InboxTriage } from "../../lib/inbox";
import type { InboxSourceIssue } from "./InboxSourceBanner";

vi.hoisted(() => {
  window.matchMedia ??= ((query: string) => ({
    matches: false,
    media: query,
    onchange: null,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
  Object.assign(globalThis, {
    ResizeObserver: globalThis.ResizeObserver ?? class { observe() {} unobserve() {} disconnect() {} },
  });
});

const fixture = vi.hoisted(() => ({
  items: [] as InboxItem[],
  triage: null as InboxTriage | null,
  sourceIssues: [] as InboxSourceIssue[],
}));

vi.mock("./source-health", () => ({
  useInboxSourceIssues: () => fixture.sourceIssues,
}));

vi.mock("../../lib/api", async (original) => ({
  ...(await original<typeof import("../../lib/api")>()),
  api: (path: string) => {
    if (path.startsWith("/inbox?")) {
      return Promise.resolve({
        items: fixture.items,
        ...(fixture.triage ? { triage: fixture.triage } : {}),
      });
    }
    if (path === "/inbox/scopes") return Promise.resolve({ scopes: [] });
    if (path === "/inbox/folders") return Promise.resolve({ enabled: false, rules: "" });
    if (path === "/mail/accounts") return Promise.resolve({ accounts: [] });
    return Promise.resolve({});
  },
}));

vi.mock("../../lib/store", async (original) => {
  const real = await original<typeof import("../../lib/store")>();
  return {
    ...real,
    useStore: <T,>(sel: (s: ReturnType<typeof real.getState>) => T) =>
      real.useStore((s) => sel({ ...s, loaded: true })),
  };
});

import { initI18n, t } from "../../i18n";
import { resetInboxForTests } from "../../lib/inbox";
import { resetInboxScopesForTests } from "../../lib/inbox-scopes";
import { Inbox } from "./Inbox";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const sampleItem = (id: string): InboxItem => ({
  id,
  source: "feishu",
  kind: "group",
  account: "feishu",
  account_name: "Lark",
  tier: "action",
  title: `Thread ${id}`,
  preview: "Short synthetic preview",
  count: 1,
  updated_at: "2026-12-10T10:00:00Z",
});

describe("Inbox 3-layer header, sync status dot, and single priority banner slot", () => {
  let host: HTMLDivElement;
  let root: Root;

  const flush = async () => {
    for (let i = 0; i < 6; i++) {
      await act(async () => {
        await Promise.resolve();
        await new Promise((r) => setTimeout(r, 0));
      });
    }
  };

  beforeEach(async () => {
    await initI18n("en");
    fixture.items = [sampleItem("it-1"), sampleItem("it-2"), sampleItem("it-3"), sampleItem("it-4")];
    fixture.triage = null;
    fixture.sourceIssues = [];
    localStorage.clear();
    resetInboxForTests();
    resetInboxScopesForTests();
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
  });

  afterEach(async () => {
    act(() => root.unmount());
    host.remove();
    document.body.innerHTML = "";
    resetInboxForTests();
    resetInboxScopesForTests();
    localStorage.clear();
    await initI18n("zh-Hans");
  });

  it("renders a healthy green sync status dot in the h-14 header and zero banners when healthy", async () => {
    await act(async () => root.render(<Inbox onToggleSidebar={() => {}} />));
    await flush();

    const header = host.querySelector("header")!;
    expect(header.className).toContain("h-14");
    const syncStatus = header.querySelector<HTMLElement>("[data-inbox-sync-status]")!;
    expect(syncStatus).not.toBeNull();
    expect(syncStatus.dataset.inboxSyncStatus).toBe("healthy");
    expect(syncStatus.getAttribute("aria-label")).toBe(t("inbox-inbox.sync_healthy"));
    expect(syncStatus.querySelector(".bg-green")).not.toBeNull();

    // Healthy state renders no banners and reveals all 4 list rows immediately.
    expect(host.querySelector("[data-inbox-source-banner]")).toBeNull();
    expect(host.querySelector("[data-triage]")).toBeNull();
    expect(host.querySelector("[data-inbox-scope-notice]")).toBeNull();
    expect(host.querySelector("[data-inbox-read-failed]")).toBeNull();
    expect(host.querySelectorAll("[data-item]")).toHaveLength(4);

    // Search + Filter popover button sit in one aligned toolbar strip with zero horizontal overflow.
    const toolbar = host.querySelector<HTMLElement>("[data-inbox-toolbar]")!;
    const search = toolbar.querySelector<HTMLElement>('[data-ui-placement="core/inbox.search"]')!;
    const trigger = toolbar.querySelector<HTMLButtonElement>("[data-filter-popover-trigger]")!;
    expect(search.className).toContain("min-h-8");
    expect(trigger.className).toContain("min-h-8");
  });

  it("shows only the highest-priority banner at a time and updates the header dot to attention", async () => {
    fixture.sourceIssues = [{ href: "/settings?tab=integrations", name: "Mail" }];
    fixture.triage = { state: "error", waiting: 2, reason: "Model timeout" };

    await act(async () => root.render(<Inbox onToggleSidebar={() => {}} />));
    await flush();

    const syncStatus = host.querySelector<HTMLElement>("[data-inbox-sync-status]")!;
    expect(syncStatus.dataset.inboxSyncStatus).toBe("attention");
    expect(syncStatus.getAttribute("aria-label")).toBe(t("inbox-inbox.sync_attention"));
    expect(syncStatus.querySelector(".bg-orange")).not.toBeNull();

    // Only the source outage banner renders; triage banner is suppressed until the higher-priority banner clears.
    const sourceBanner = host.querySelector<HTMLElement>("[data-inbox-source-banner]")!;
    expect(sourceBanner).not.toBeNull();
    expect(host.querySelector("[data-triage]")).toBeNull();

    // Dismissing the source banner reveals the next highest-priority banner (triage) while dot stays in attention state.
    const dismissBtn = sourceBanner.querySelector<HTMLButtonElement>(`button[aria-label="${t("inbox-inbox.dismiss_source_problem")}"]`)!;
    await act(async () => dismissBtn.click());
    await flush();
    expect(host.querySelector("[data-inbox-source-banner]")).toBeNull();
    expect(host.querySelector("[data-triage]")).not.toBeNull();
    expect(host.querySelector<HTMLElement>("[data-inbox-sync-status]")?.dataset.inboxSyncStatus).toBe("attention");
  });
});
