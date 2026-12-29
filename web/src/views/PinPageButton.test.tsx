// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../i18n";
import type { PublicPlacements } from "../lib/ui-placements-client";
import { uIPlacementID, uIPlacementManagerID, uIPlacementRegionID, uIPlacementRevision, uIPlacementScope } from "../lib/ui-placements-wire";
import { NAVIGATION_PAGE_PIN_REGION, NAVIGATION_PIN_TO_SIDEBAR } from "./page-pin-placements";

interface DeferredWrite {
  kind: "enabled" | "omit";
  op: string;
  key: string;
  resolve: (value: "saved" | "unsupported") => void;
  reject: (err?: unknown) => void;
}

const harness = vi.hoisted(() => ({
  scope: "hub-a/mgr-1",
  owner: "owner-a",
  ownerListeners: new Set<() => void>(),
  readOnlySession: false,
  syncedVisibility: true,
  syncedVisibilityV2: true,
  negotiatedVisibilityV2: true,
  legacySidebar: false,
  protectedPages: new Set<string>(),
  prefs: { order: [] as string[], shown: [] as string[], hidden: [] as string[], assign: undefined as Record<string, string> | undefined },
  sharedEnabled: new Set<string>(),
  sharedOmitted: new Set<string>(),
  localEnabled: new Set<string>(),
  localHidden: new Set<string>(),
  placements: undefined as PublicPlacements | undefined,
  writes: [] as DeferredWrite[],
  toasts: [] as { text: string; tone?: string }[],
  localOps: [] as { op: string; args: unknown[] }[],
  prefListeners: new Set<() => void>(),
}));

const notify = () => {
  harness.prefListeners.forEach((l) => l());
};

function pinnedPlacements(scope = "web:regular"): PublicPlacements {
  return {
    layout: {
      owner: { kind: "hub_public", hub_scope: "default", manager_id: uIPlacementManagerID("assistant") },
      revision: uIPlacementRevision("r1"),
      baseline: [],
      overrides: [],
    },
    recommendation: { digest: "d1", baseline: [] },
    effective: [{
      scope: uIPlacementScope(scope),
      region_id: uIPlacementRegionID(NAVIGATION_PAGE_PIN_REGION),
      entries: [{
        id: uIPlacementID(NAVIGATION_PIN_TO_SIDEBAR),
        visibility: "pinned",
        binding: { hosts: ["web"] },
      }],
    }],
  };
}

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
});

vi.mock("../lib/api", async (orig) => ({
  ...(await orig<typeof import("../lib/api")>()),
  credentialOwner: () => harness.owner,
  subscribeCredentialOwner: (listener: () => void) => {
    harness.ownerListeners.add(listener);
    return () => harness.ownerListeners.delete(listener);
  },
}));

vi.mock("../lib/feed-cache", async (orig) => ({
  ...(await orig<typeof import("../lib/feed-cache")>()),
  feedCacheScope: () => harness.scope,
}));

vi.mock("../lib/store", async (orig) => ({
  ...(await orig<typeof import("../lib/store")>()),
  useStore: <T,>(selector: (s: { readOnlySession: boolean }) => T) =>
    selector({ readOnlySession: harness.readOnlySession }),
}));

vi.mock("../lib/ui-placements-client", async (orig) => ({
  ...(await orig<typeof import("../lib/ui-placements-client")>()),
  usePublicUIPlacements: () => harness.placements,
}));

vi.mock("../lib/sidebar-display", async (orig) => ({
  ...(await orig<typeof import("../lib/sidebar-display")>()),
  isProtectedNavPage: (k: string) => harness.protectedPages.has(k),
  useHiddenNavPages: () => harness.localHidden,
  useLocalEnabledNavPages: () => harness.localEnabled,
  useSyncedSidebarVisibility: () => harness.syncedVisibility,
  useSyncedSidebarVisibilityV2: () => harness.syncedVisibilityV2,
  useNegotiatedSidebarVisibilityV2: () => harness.negotiatedVisibilityV2,
  useLegacySidebarVisibility: () => harness.legacySidebar,
  setLocalEnabledNavPage: (k: string, on: boolean) => {
    harness.localOps.push({ op: "setLocalEnabled", args: [k, on] });
    const next = new Set(harness.localEnabled);
    if (on) next.add(k);
    else next.delete(k);
    harness.localEnabled = next;
    notify();
  },
  toggleNavPageHidden: (k: string, currentlyHidden?: boolean) => {
    harness.localOps.push({ op: "toggleHidden", args: [k, currentlyHidden] });
    const next = new Set(harness.localHidden);
    const isHidden = currentlyHidden ?? next.has(k);
    if (isHidden) next.delete(k);
    else next.add(k);
    harness.localHidden = next;
    notify();
  },
}));

vi.mock("../lib/sidebar-pages", async (orig) => {
  const actual = await orig<typeof import("../lib/sidebar-pages")>();
  return {
    ...actual,
    useSidebarPrefs: () => harness.prefs,
    useSidebarEnabled: () => harness.sharedEnabled,
    useSidebarOmitted: () => harness.sharedOmitted,
    setPageShown: (k: string, on: boolean) => {
      harness.localOps.push({ op: "setPageShown", args: [k, on] });
      harness.prefs = {
        ...harness.prefs,
        shown: on ? [...harness.prefs.shown.filter((x) => x !== k), k] : harness.prefs.shown.filter((x) => x !== k),
        hidden: on ? harness.prefs.hidden.filter((x) => x !== k) : [...harness.prefs.hidden.filter((x) => x !== k), k],
      };
      notify();
    },
  };
});

vi.mock("../lib/sidebar-visibility-write", () => ({
  patchSidebarEnabled: (op: string, key: string) =>
    new Promise<"saved" | "unsupported">((resolve, reject) => {
      harness.writes.push({ kind: "enabled", op, key, resolve, reject });
    }),
  patchSidebarVisibility: (op: string, key: string) =>
    new Promise<"saved" | "unsupported">((resolve, reject) => {
      harness.writes.push({ kind: "omit", op, key, resolve, reject });
    }),
}));

vi.mock("../ui/atoms", async (orig) => ({
  ...(await orig<typeof import("../ui/atoms")>()),
  toast: (text: string, tone?: string) => {
    harness.toasts.push({ text, tone });
  },
}));

const { PinPageButton } = await import("./PinPageButton");

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const flush = async () => {
  await act(async () => {
    await Promise.resolve();
    await Promise.resolve();
  });
};

const pinBtn = (key = "routines") =>
  host.querySelector<HTMLButtonElement>(`[data-testid="pin-page-btn-${key}"]`);

beforeEach(async () => {
  await initI18n("zh-Hans");
  harness.scope = "hub-a/mgr-1";
  harness.owner = "owner-a";
  harness.readOnlySession = false;
  harness.syncedVisibility = true;
  harness.syncedVisibilityV2 = true;
  harness.negotiatedVisibilityV2 = true;
  harness.legacySidebar = false;
  harness.protectedPages = new Set();
  harness.prefs = { order: [], shown: [], hidden: [], assign: undefined };
  harness.sharedEnabled = new Set();
  harness.sharedOmitted = new Set();
  harness.localEnabled = new Set();
  harness.localHidden = new Set();
  harness.placements = pinnedPlacements();
  harness.writes.length = 0;
  harness.toasts.length = 0;
  harness.localOps.length = 0;
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

describe("PinPageButton", () => {
  it("stays hidden when placement projection is hidden (Step 1 default)", () => {
    harness.placements = undefined;
    act(() => root.render(<PinPageButton pageKey="routines" />));
    expect(pinBtn("routines")).toBeNull();
  });

  it("hides in read-only sessions and for protected nav pages", () => {
    harness.readOnlySession = true;
    act(() => root.render(<PinPageButton pageKey="routines" />));
    expect(pinBtn("routines")).toBeNull();

    harness.readOnlySession = false;
    harness.protectedPages = new Set(["settings"]);
    act(() => root.render(<PinPageButton pageKey="settings" />));
    expect(pinBtn("settings")).toBeNull();
  });

  it("pins an unpinned page under v2 (enable_page + restore_page when omitted + setPageShown(true))", async () => {
    harness.sharedOmitted = new Set(["routines"]);
    act(() => root.render(<PinPageButton pageKey="routines" />));
    const btn = pinBtn("routines")!;
    expect(btn.getAttribute("aria-pressed")).toBe("false");
    expect(btn.getAttribute("aria-label")).toBe(t("sidebar-display.pin_to_sidebar"));

    act(() => btn.click());
    expect(harness.writes).toHaveLength(1);
    expect(harness.writes[0]).toMatchObject({ kind: "enabled", op: "enable_page", key: "routines" });
    expect(pinBtn("routines")!.disabled).toBe(true);

    harness.sharedEnabled = new Set(["routines"]);
    harness.writes.shift()!.resolve("saved");
    await flush();

    expect(harness.writes).toHaveLength(1);
    expect(harness.writes[0]).toMatchObject({ kind: "omit", op: "restore_page", key: "routines" });
    harness.sharedOmitted = new Set();
    harness.writes.shift()!.resolve("saved");
    await flush();

    expect(harness.localOps).toContainEqual({ op: "setPageShown", args: ["routines", true] });
    expect(harness.toasts).toContainEqual({ text: t("sidebar-display.pinned_to_sidebar"), tone: "info" });

    act(() => root.render(<PinPageButton pageKey="routines" />));
    expect(pinBtn("routines")!.getAttribute("aria-pressed")).toBe("true");
    expect(pinBtn("routines")!.getAttribute("aria-label")).toBe(t("sidebar-display.unpin_from_sidebar"));
  });

  it("promotes a page currently tucked under More straight into the sidebar main list", async () => {
    // Enabled in v2, not omitted, but explicitly in prefs.hidden (sitting under More).
    harness.sharedEnabled = new Set(["routines"]);
    harness.prefs = { order: [], shown: [], hidden: ["routines"], assign: undefined };
    act(() => root.render(<PinPageButton pageKey="routines" />));
    const btn = pinBtn("routines")!;
    expect(btn.getAttribute("aria-pressed")).toBe("false");

    act(() => btn.click());
    await flush();

    // Already enabled & not omitted: no redundant enable_page call, immediately sets shown=true.
    expect(harness.writes).toHaveLength(0);
    expect(harness.localOps).toContainEqual({ op: "setPageShown", args: ["routines", true] });
    expect(harness.prefs.shown).toContain("routines");
    expect(harness.prefs.hidden).not.toContain("routines");
  });

  it("unpins a pinned page under v2 (disable_page + setPageShown(false))", async () => {
    harness.sharedEnabled = new Set(["routines"]);
    harness.prefs = { order: [], shown: ["routines"], hidden: [], assign: undefined };
    act(() => root.render(<PinPageButton pageKey="routines" />));
    const btn = pinBtn("routines")!;
    expect(btn.getAttribute("aria-pressed")).toBe("true");

    act(() => btn.click());
    expect(harness.writes).toHaveLength(1);
    expect(harness.writes[0]).toMatchObject({ kind: "enabled", op: "disable_page", key: "routines" });
    harness.sharedEnabled = new Set();
    harness.writes.shift()!.resolve("saved");
    await flush();

    expect(harness.localOps).toContainEqual({ op: "setPageShown", args: ["routines", false] });
    expect(harness.toasts).toContainEqual({ text: t("sidebar-display.unpinned_from_sidebar"), tone: "info" });
  });

  it("works in legacy v1 hub mode (restores omission + local enabled) and offline local mode", async () => {
    // Legacy v1 synced hub (no v2) with built-in omitted
    harness.syncedVisibility = true;
    harness.syncedVisibilityV2 = false;
    harness.negotiatedVisibilityV2 = false;
    harness.legacySidebar = true;
    harness.sharedOmitted = new Set(["kb"]);
    act(() => root.render(<PinPageButton pageKey="kb" />));
    expect(pinBtn("kb")!.getAttribute("aria-pressed")).toBe("false");

    act(() => pinBtn("kb")!.click());
    expect(harness.writes).toHaveLength(1);
    expect(harness.writes[0]).toMatchObject({ kind: "omit", op: "restore_page", key: "kb" });
    harness.sharedOmitted = new Set();
    harness.writes.shift()!.resolve("saved");
    await flush();
    expect(harness.localOps).toContainEqual({ op: "setLocalEnabled", args: ["kb", true] });
    expect(harness.localOps).toContainEqual({ op: "setPageShown", args: ["kb", true] });

    // Pure offline / local-only mode: pin and unpin synchronously without Hub writes
    harness.syncedVisibility = false;
    harness.legacySidebar = false;
    harness.localHidden = new Set(["inbox"]);
    harness.localOps.length = 0;
    harness.writes.length = 0;
    act(() => root.render(<PinPageButton pageKey="inbox" />));
    expect(pinBtn("inbox")!.getAttribute("aria-pressed")).toBe("false");

    act(() => pinBtn("inbox")!.click());
    await flush();
    expect(harness.writes).toHaveLength(0);
    expect(harness.localOps).toContainEqual({ op: "toggleHidden", args: ["inbox", true] });
    expect(harness.localOps).toContainEqual({ op: "setLocalEnabled", args: ["inbox", true] });
    expect(harness.localOps).toContainEqual({ op: "setPageShown", args: ["inbox", true] });

    harness.localOps.length = 0;
    act(() => root.render(<PinPageButton pageKey="inbox" />));
    expect(pinBtn("inbox")!.getAttribute("aria-pressed")).toBe("true");
    act(() => pinBtn("inbox")!.click());
    await flush();
    expect(harness.localOps).toContainEqual({ op: "setLocalEnabled", args: ["inbox", false] });
    expect(harness.localOps).toContainEqual({ op: "setPageShown", args: ["inbox", false] });
  });

  it("blocks duplicate rapid clicks while a write is in flight (busyRef)", async () => {
    act(() => root.render(<PinPageButton pageKey="routines" />));
    const btn = pinBtn("routines")!;
    act(() => {
      btn.click();
      btn.click();
      btn.click();
    });
    expect(harness.writes).toHaveLength(1);
    harness.writes.shift()!.resolve("saved");
    await flush();
  });

  it("surfaces save_failed error toast and does not mutate placement on write failure", async () => {
    act(() => root.render(<PinPageButton pageKey="routines" />));
    act(() => pinBtn("routines")!.click());
    expect(harness.writes).toHaveLength(1);
    harness.writes.shift()!.reject(new Error("network down"));
    await flush();

    expect(harness.localOps).toHaveLength(0);
    expect(harness.toasts).toContainEqual({ text: t("sidebar-display.save_failed"), tone: "error" });
    expect(pinBtn("routines")!.disabled).toBe(false);
  });

  it("drops stale writes silently when scope or credential owner switches mid-flight", async () => {
    act(() => root.render(<PinPageButton pageKey="routines" />));
    act(() => pinBtn("routines")!.click());
    expect(harness.writes).toHaveLength(1);

    harness.scope = "hub-b/mgr-2";
    harness.writes.shift()!.resolve("saved");
    await flush();

    expect(harness.localOps).toHaveLength(0);
    expect(harness.toasts).toHaveLength(0);
  });
});
