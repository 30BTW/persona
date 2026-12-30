// @vitest-environment jsdom
import { readFileSync } from "node:fs";
import { act, createElement } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import {
  clearTemporaryViewToken,
  credentialOwner,
  setPairedToken,
  setTemporaryViewToken,
  setToken,
} from "./api";
import {
  resetInboxViewMemoryForTests,
  useInboxViewMemory,
  type InboxViewMemory,
} from "./inbox-view-memory";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

function createHarness(
  hook: typeof useInboxViewMemory = useInboxViewMemory,
): {
  mount: (id?: string, manager?: string) => Promise<InboxViewMemory>;
  leave: (to?: string) => Promise<void>;
  backTo: (id?: string, manager?: string) => Promise<InboxViewMemory>;
  unmount: () => Promise<void>;
  latest: () => InboxViewMemory;
} {
  let current: InboxViewMemory | null = null;
  function Probe({ id, manager }: { id?: string; manager?: string }) {
    current = hook(id, manager);
    return null;
  }

  const mount = async (id?: string, manager?: string): Promise<InboxViewMemory> => {
    await act(async () => {
      root.render(createElement(Probe, { id, manager }));
    });
    return current!;
  };

  const leave = async (to = "/persona/c1"): Promise<void> => {
    await act(async () => {
      history.pushState(null, "", to);
      root.render(createElement("div", null, "outside"));
    });
  };

  const backTo = async (id?: string, manager?: string): Promise<InboxViewMemory> => {
    await act(async () => {
      await new Promise<void>((resolve, reject) => {
        const timer = setTimeout(() => reject(new Error("popstate did not fire")), 1_000);
        addEventListener(
          "popstate",
          () => {
            clearTimeout(timer);
            resolve();
          },
          { once: true },
        );
        history.back();
      });
    });
    return mount(id, manager);
  };

  const unmount = async (): Promise<void> => {
    await act(async () => {
      root.unmount();
    });
  };

  return {
    mount,
    leave,
    backTo,
    unmount,
    latest: () => current!,
  };
}

function populateView(view: InboxViewMemory, tag: string, itemKey = "item-alpha"): void {
  view.setListQuery(`private query ${tag}`);
  view.setListBar({ chosen: "fyi", saved: "action", landedFrom: "done" });
  view.setListToggled(new Set(["fyi", "noise"]));
  view.setListScroll(260);
  view.setChainOpen(itemKey, true);
  view.setOriginalOpen(itemKey, true);
}

function expectCleanView(view: InboxViewMemory, itemKey = "item-alpha"): void {
  expect(view.restored).toBe(false);
  expect(view.listQuery()).toBe("");
  expect(view.listBar()).toEqual({ chosen: "action", saved: null, landedFrom: null });
  expect([...view.listToggled()]).toEqual([]);
  expect(view.listScroll()).toBe(0);
  expect(view.chainOpen(itemKey)).toBe(false);
  expect(view.originalOpen(itemKey)).toBe(false);
}

beforeEach(() => {
  localStorage.clear();
  sessionStorage.clear();
  setToken("");
  resetInboxViewMemoryForTests();
  history.replaceState(null, "", "/inbox/item-alpha");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.restoreAllMocks();
  localStorage.clear();
  sessionStorage.clear();
  setToken("");
  resetInboxViewMemoryForTests();
  history.replaceState(null, "", "/");
});

describe("inbox-view-memory credential isolation", () => {
  it("preserves same-account back restoration, idempotent setToken, and unrelated storage updates", async () => {
    setToken("synthetic-token-a");
    const h = createHarness();
    const first = await h.mount("item-alpha");
    populateView(first, "account-a");

    await h.leave();
    // Idempotent setToken for the same account must not wipe saved snapshots.
    setToken("synthetic-token-a");
    // Unrelated storage key must not wipe saved snapshots.
    localStorage.setItem("persona.unrelatedKey", "synthetic-value");
    window.dispatchEvent(new StorageEvent("storage", { key: "persona.unrelatedKey", storageArea: localStorage }));

    const returned = await h.backTo("item-alpha");
    expect(returned.restored).toBe(true);
    expect(returned.listQuery()).toBe("private query account-a");
    expect(returned.listBar()).toEqual({ chosen: "fyi", saved: "action", landedFrom: "done" });
    expect([...returned.listToggled()].sort()).toEqual(["fyi", "noise"]);
    expect(returned.listScroll()).toBe(260);
    expect(returned.chainOpen("item-alpha")).toBe(true);
    expect(returned.originalOpen("item-alpha")).toBe(true);
  });

  it("clears saved snapshots on same-page sign-out and account switch before back navigation", async () => {
    setToken("synthetic-token-a");
    const h = createHarness();
    const viewA = await h.mount("item-alpha");
    populateView(viewA, "account-a");
    await h.leave();

    // 401 sign-out followed by Account B login in the same page without reload.
    setToken("");
    setToken("synthetic-token-b");

    const viewB = await h.backTo("item-alpha");
    expectCleanView(viewB);

    // Account B can still save and restore its own view snapshot cleanly.
    populateView(viewB, "account-b", "item-beta");
    await h.leave("/persona/c2");
    const returnedB = await h.backTo("item-beta");
    expect(returnedB.restored).toBe(true);
    expect(returnedB.listQuery()).toBe("private query account-b");
    expect(returnedB.chainOpen("item-beta")).toBe(true);
  });

  it("evicts snapshots eagerly on A -> B -> A round-trips (same-tab and cross-tab) and rotates entry prefixes", async () => {
    setToken("synthetic-token-a");
    const h = createHarness();
    const viewA = await h.mount("item-alpha");
    const entryA = viewA.entryId;
    expect(entryA).toBeTruthy();
    populateView(viewA, "roundtrip-a");
    await h.leave();

    // Same-tab A -> B -> A must not resurrect A's snapshot because entries cleared eagerly on A -> B.
    setToken("synthetic-token-b");
    setToken("synthetic-token-a");
    const afterSameTabRoundTrip = await h.backTo("item-alpha");
    expectCleanView(afterSameTabRoundTrip);

    // Cross-tab A -> B -> A via StorageEvent must also evict eagerly on the first StorageEvent.
    populateView(afterSameTabRoundTrip, "cross-tab-roundtrip-a");
    await h.leave("/persona/c2");
    localStorage.setItem("persona.token", "synthetic-token-b");
    window.dispatchEvent(new StorageEvent("storage", { key: "persona.token", storageArea: localStorage }));
    localStorage.setItem("persona.token", "synthetic-token-a");
    window.dispatchEvent(new StorageEvent("storage", { key: "persona.token", storageArea: localStorage }));
    const afterCrossTabRoundTrip = await h.backTo("item-alpha");
    expectCleanView(afterCrossTabRoundTrip);

    // A fresh history entry after credential reset gets a rotated prefix, never colliding with Account A's entryId.
    await h.leave("/persona/c3");
    setToken("synthetic-token-c");
    await act(async () => {
      history.pushState(null, "", "/inbox/item-gamma");
    });
    const freshC = await h.mount("item-gamma");
    expect(freshC.entryId).toBeTruthy();
    expect(freshC.entryId).not.toBe(entryA);
  });

  it("fences unmount detach when sign-out or account switch occurs while Inbox is still mounted", async () => {
    setToken("synthetic-token-a");
    const h = createHarness();
    const viewA = await h.mount("item-alpha");
    populateView(viewA, "mounted-a");

    // 401 clears credentials synchronously and unmounts Inbox in the same update batch (as App.tsx does).
    await act(async () => {
      setToken("");
      history.pushState(null, "", "/sign-in");
      root.render(createElement("div", null, "sign-in"));
    });

    // Returning to Account A's history entry without another credential change must not resurrect Account A's snapshot.
    const afterSignOut = await h.backTo("item-alpha");
    expectCleanView(afterSignOut);
  });

  it("clears saved snapshots on temporary view link enter, switch, exit, and full sign-in", async () => {
    const h = createHarness();

    setTemporaryViewToken("jv_synthetic-view-1");
    const view1 = await h.mount("item-alpha");
    populateView(view1, "preview-1");
    await h.leave();

    // Switching to another temporary view token clears previous preview snapshot.
    setTemporaryViewToken("jv_synthetic-view-2");
    const view2 = await h.backTo("item-alpha");
    expectCleanView(view2);

    // Saving under preview-2 and exiting read-only view in the same batch fences detach and clears snapshot.
    populateView(view2, "preview-2");
    await act(async () => {
      clearTemporaryViewToken();
      history.pushState(null, "", "/sign-in");
      root.render(createElement("div", null, "sign-in"));
    });

    const afterExit = await h.backTo("item-alpha");
    expectCleanView(afterExit);

    // Re-entering preview-2, saving, then signing into a full account clears preview snapshot.
    setTemporaryViewToken("jv_synthetic-view-2");
    const view3 = await h.mount("item-alpha");
    populateView(view3, "preview-before-login");
    await h.leave("/persona/c3");

    setPairedToken("synthetic-token-full");
    const fullView = await h.backTo("item-alpha");
    expectCleanView(fullView);
  });

  it("clears saved snapshots on cross-tab storage token, epoch, removal, and clear events", async () => {
    setToken("synthetic-token-a");
    const h = createHarness();
    const viewA = await h.mount("item-alpha");
    populateView(viewA, "tab-a");
    await h.leave();

    // Another tab switches persona.token.
    localStorage.setItem("persona.token", "synthetic-token-b");
    window.dispatchEvent(new StorageEvent("storage", { key: "persona.token", storageArea: localStorage }));
    const viewB = await h.backTo("item-alpha");
    expectCleanView(viewB);

    // Another tab advances persona.credentialEpoch for same-token re-pair.
    populateView(viewB, "tab-b");
    await h.leave("/persona/c2");
    localStorage.setItem("persona.credentialEpoch", "synthetic-epoch-2");
    window.dispatchEvent(new StorageEvent("storage", { key: "persona.credentialEpoch", storageArea: localStorage }));
    const viewB2 = await h.backTo("item-alpha");
    expectCleanView(viewB2);

    // Another tab signs out by removing persona.token.
    populateView(viewB2, "tab-b2");
    await h.leave("/persona/c3");
    localStorage.removeItem("persona.token");
    window.dispatchEvent(new StorageEvent("storage", { key: "persona.token", storageArea: localStorage }));
    const signedOutView = await h.backTo("item-alpha");
    expectCleanView(signedOutView);

    // Another tab clears all localStorage (StorageEvent with key === null).
    setToken("synthetic-token-c");
    const viewC = await h.mount("item-alpha");
    populateView(viewC, "tab-c");
    await h.leave("/persona/c4");
    localStorage.clear();
    window.dispatchEvent(new StorageEvent("storage", { key: null, storageArea: localStorage }));
    const clearedView = await h.backTo("item-alpha");
    expectCleanView(clearedView);
  });

  it("fences synchronous Back restoration after cross-tab storage mutation before the storage event arrives", async () => {
    setToken("synthetic-token-a");
    const h = createHarness();
    const viewA = await h.mount("item-alpha");
    populateView(viewA, "race-a");
    await h.leave();

    // Another tab updates localStorage before this tab receives the queued StorageEvent.
    localStorage.setItem("persona.token", "synthetic-token-b");
    const viewB = await h.backTo("item-alpha");
    expectCleanView(viewB);

    // Account B saves its own state; the delayed StorageEvent must not evict Account B's snapshot.
    populateView(viewB, "race-b");
    await h.leave("/persona/c2");
    window.dispatchEvent(new StorageEvent("storage", { key: "persona.token", storageArea: localStorage }));

    const returnedB = await h.backTo("item-alpha");
    expect(returnedB.restored).toBe(true);
    expect(returnedB.listQuery()).toBe("private query race-b");
  });

  it("clears saved snapshots on same-token forced re-pair, including when credentialEpoch persistence throws", async () => {
    setToken("synthetic-token-same");
    const h = createHarness();
    const view1 = await h.mount("item-alpha");
    populateView(view1, "pair-1");
    await h.leave();

    const ownerBefore = credentialOwner();
    setPairedToken("synthetic-token-same");
    expect(credentialOwner()).not.toBe(ownerBefore);

    const view2 = await h.backTo("item-alpha");
    expectCleanView(view2);

    // Repeat with persona.credentialEpoch write throwing (e.g. quota exceeded).
    populateView(view2, "pair-2");
    await h.leave("/persona/c2");

    const realSetItem = Storage.prototype.setItem;
    const setItemSpy = vi.spyOn(Storage.prototype, "setItem").mockImplementation(function (this: Storage, k: string, v: string) {
      if (k === "persona.credentialEpoch") throw new Error("quota exceeded");
      return realSetItem.call(this, k, v);
    });
    const ownerBeforeBlocked = credentialOwner();
    setPairedToken("synthetic-token-same");
    const ownerAfterBlocked = credentialOwner();
    setItemSpy.mockRestore();

    expect(ownerAfterBlocked).not.toBe(ownerBeforeBlocked);
    const view3 = await h.backTo("item-alpha");
    expectCleanView(view3);
  });

  it("resets a still-mounted view memory and bumps revision when credentials change in place", async () => {
    setToken("synthetic-token-a");
    const h = createHarness();
    const viewA = await h.mount("item-alpha");
    populateView(viewA, "in-place-a");
    const revBefore = viewA.revision;

    await act(async () => {
      setToken("synthetic-token-b");
    });

    const viewB = h.latest();
    expect(viewB).not.toBe(viewA);
    expect(viewB.revision).toBeGreaterThan(revBefore);
    expectCleanView(viewB);

    // Stale attach / detach calls on the old instance must not re-pollute module entries.
    viewA.attach();
    viewA.detach();
    await h.leave("/persona/c2");
    const returnedB = await h.backTo("item-alpha");
    expect(returnedB.listQuery()).toBe("");
    expect(returnedB.chainOpen("item-alpha")).toBe(false);
  });

  it("preserves cold-start same-account snapshots and clears cross-tab in an isolated module graph", async () => {
    vi.resetModules();
    localStorage.setItem("persona.token", "synthetic-cold-a");
    const freshApi = await import("./api");
    const freshMemory = await import("./inbox-view-memory");

    history.replaceState(null, "", "/inbox/item-alpha");
    const h = createHarness(freshMemory.useInboxViewMemory);
    const viewA = await h.mount("item-alpha");
    populateView(viewA, "cold-a");
    await h.leave();

    // Cold-start credentialOwner() read and idempotent setToken must keep Account A's snapshot.
    expect(freshApi.credentialOwner()).toBeTruthy();
    freshApi.setToken("synthetic-cold-a");
    const returnedA = await h.backTo("item-alpha");
    expect(returnedA.restored).toBe(true);
    expect(returnedA.listQuery()).toBe("private query cold-a");

    // Cross-tab storage event on the isolated module graph (without inbox.ts) clears eagerly.
    await h.leave("/persona/c2");
    localStorage.setItem("persona.token", "synthetic-cold-b");
    window.dispatchEvent(new StorageEvent("storage", { key: "persona.token", storageArea: localStorage }));

    const viewB = await h.backTo("item-alpha");
    expectCleanView(viewB);
  });

  it("falls back to onCredentialChange and storage snapshots under partial api mocks", async () => {
    vi.resetModules();
    let capturedListener: ((owner: string) => void) | undefined;
    vi.doMock("./api", () => ({
      credentialOwner: undefined,
      subscribeCredentialOwner: undefined,
      onCredentialChange: (listener: (owner: string) => void) => {
        capturedListener = listener;
        return () => {};
      },
    }));

    try {
      const freshMemory = await import("./inbox-view-memory");
      history.replaceState(null, "", "/inbox/item-alpha");
      const h = createHarness(freshMemory.useInboxViewMemory);
      const view1 = await h.mount("item-alpha");
      populateView(view1, "partial-1");
      await h.leave();

      expect(capturedListener).toBeTypeOf("function");
      capturedListener?.("credential-next");

      const view2 = await h.backTo("item-alpha");
      expectCleanView(view2);

      // Even without firing onCredentialChange, a storage token change clears via storage snapshot fallback.
      populateView(view2, "partial-2");
      await h.leave("/persona/c2");
      localStorage.setItem("persona.token", "synthetic-fallback-b");
      window.dispatchEvent(new StorageEvent("storage", { key: "persona.token", storageArea: localStorage }));

      const view3 = await h.backTo("item-alpha");
      expectCleanView(view3);
    } finally {
      vi.doUnmock("./api");
    }
  });

  it("stays strictly inside the lazy Inbox closure with no first-screen or i18n imports", () => {
    const read = (rel: string) => readFileSync(new URL(rel, import.meta.url), "utf8");
    const importsViewMemory = /^import\s[^;]*from\s+["'][^"']*inbox-view-memory["']/m;
    for (const firstScreenFile of [
      "./api.ts",
      "./inbox.ts",
      "./store.ts",
      "./router.ts",
      "../App.tsx",
      "../main.tsx",
    ]) {
      expect(read(firstScreenFile), firstScreenFile).not.toMatch(importsViewMemory);
    }
    expect(read("./inbox-view-memory.ts")).not.toMatch(/from\s+["'][^"']*i18n["']/);
  });
});
