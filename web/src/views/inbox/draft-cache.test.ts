// @vitest-environment jsdom
import { readFileSync } from "node:fs";
import { act, createElement } from "react";
import { createRoot } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import {
  clearTemporaryViewToken,
  credentialOwner,
  setPairedToken,
  setTemporaryViewToken,
  setToken,
} from "../../lib/api";
import { itemKey, resetInboxForTests, type InboxItem } from "../../lib/inbox";
import { DraftDialog } from "./InboxDialogs";
import { generatedReplies } from "./draft-cache";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

function makeItem(patch: Partial<InboxItem> = {}): InboxItem {
  return {
    id: "mail:example:thread:1",
    manager: "owner-a",
    source: "mail",
    kind: "mail",
    account: "example",
    account_name: "Example mail",
    title: "Example thread",
    preview: "Synthetic message",
    count: 1,
    ...patch,
  };
}

function jsonResponse(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

const rawMapSize = Object.getOwnPropertyDescriptor(Map.prototype, "size")!.get!;

function rawSize(map: Map<string, string> = generatedReplies): number {
  return rawMapSize.call(map) as number;
}

async function flushBinding(): Promise<void> {
  await new Promise((resolve) => setTimeout(resolve, 0));
}

beforeEach(async () => {
  localStorage.clear();
  sessionStorage.clear();
  setToken("");
  generatedReplies.clear();
  resetInboxForTests();
  // Prime lazy test-mode credential subscription after setupFiles.
  void generatedReplies.size;
  await flushBinding();
});

afterEach(() => {
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
  localStorage.clear();
  sessionStorage.clear();
  setToken("");
  generatedReplies.clear();
  resetInboxForTests();
});

describe("generatedReplies credential isolation", () => {
  it("clears cached automatic drafts immediately on account switch, sign-out, and temporary view transitions", () => {
    setToken("synthetic-token-a");
    generatedReplies.set("item-shared", "Account A private auto draft");
    expect(generatedReplies.get("item-shared")).toBe("Account A private auto draft");

    // Account switch A -> B clears backing storage eagerly via subscription before any read.
    setToken("synthetic-token-b");
    expect(rawSize()).toBe(0);
    expect(generatedReplies.size).toBe(0);
    expect(generatedReplies.has("item-shared")).toBe(false);
    expect(generatedReplies.get("item-shared")).toBeUndefined();

    // Account B can store and read its own draft normally.
    generatedReplies.set("item-shared", "Account B private auto draft");
    expect(generatedReplies.get("item-shared")).toBe("Account B private auto draft");

    // Sign-out clears eagerly and stays idempotent on repeated sign-out.
    setToken("");
    expect(rawSize()).toBe(0);
    expect(generatedReplies.size).toBe(0);
    setToken("");
    expect(rawSize()).toBe(0);

    // Temporary view link enter and exit both clear cached drafts eagerly.
    setTemporaryViewToken("jv_synthetic-view-1");
    generatedReplies.set("item-view", "View session draft");
    expect(generatedReplies.get("item-view")).toBe("View session draft");

    setTemporaryViewToken("jv_synthetic-view-2");
    expect(rawSize()).toBe(0);

    generatedReplies.set("item-view", "Second view session draft");
    clearTemporaryViewToken();
    expect(rawSize()).toBe(0);
  });

  it("clears cached automatic drafts on same-token re-pairing, including when persisting credentialEpoch fails", () => {
    setToken("synthetic-token-same");
    generatedReplies.set("item-1", "First pairing draft");
    expect(generatedReplies.get("item-1")).toBe("First pairing draft");

    // Normal same-token force re-pair (credentialEpoch persisted).
    const ownerBefore = credentialOwner();
    setPairedToken("synthetic-token-same");
    expect(credentialOwner()).not.toBe(ownerBefore);
    expect(rawSize()).toBe(0);
    expect(generatedReplies.get("item-1")).toBeUndefined();

    // Same-token force re-pair when writing persona.credentialEpoch throws (e.g. storage quota exceeded).
    generatedReplies.set("item-1", "Second pairing draft");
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
    expect(rawSize()).toBe(0);
    expect(generatedReplies.size).toBe(0);
    expect(generatedReplies.has("item-1")).toBe(false);
    expect(generatedReplies.get("item-1")).toBeUndefined();
  });

  it("clears on cross-tab storage credential changes and ignores unrelated storage keys", () => {
    setToken("synthetic-token-a");
    generatedReplies.set("item-tab", "Account A tab draft");

    // Unrelated localStorage key must not evict drafts.
    localStorage.setItem("persona.unrelatedKey", "synthetic-value");
    window.dispatchEvent(new StorageEvent("storage", { key: "persona.unrelatedKey", storageArea: localStorage }));
    expect(generatedReplies.get("item-tab")).toBe("Account A tab draft");

    // Another tab switches bearer token and dispatches storage event (must evict eagerly via storage listener).
    localStorage.setItem("persona.token", "synthetic-token-b");
    window.dispatchEvent(new StorageEvent("storage", { key: "persona.token", storageArea: localStorage }));
    expect(rawSize()).toBe(0);
    expect(generatedReplies.get("item-tab")).toBeUndefined();

    // Another tab re-pairs with the same token by advancing persona.credentialEpoch.
    generatedReplies.set("item-tab", "Account B tab draft");
    localStorage.setItem("persona.credentialEpoch", "synthetic-epoch-2");
    window.dispatchEvent(new StorageEvent("storage", { key: "persona.credentialEpoch", storageArea: localStorage }));
    expect(rawSize()).toBe(0);

    // Another tab signs out by removing persona.token.
    generatedReplies.set("item-tab", "Account B post-repair draft");
    localStorage.removeItem("persona.token");
    window.dispatchEvent(new StorageEvent("storage", { key: "persona.token", storageArea: localStorage }));
    expect(rawSize()).toBe(0);
  });

  it("evicts eagerly on cross-tab storage events in an isolated module graph without inbox.ts", async () => {
    vi.resetModules();
    localStorage.setItem("persona.token", "synthetic-isolated-a");
    const freshApi = await import("../../lib/api");
    const freshCache = await import("./draft-cache");

    freshCache.generatedReplies.set("item-isolated", "Isolated tab draft");
    await flushBinding();
    expect(freshApi.credentialOwner()).toBeTruthy();

    localStorage.setItem("persona.token", "synthetic-isolated-b");
    window.dispatchEvent(new StorageEvent("storage", { key: "persona.token", storageArea: localStorage }));
    expect(rawSize(freshCache.generatedReplies)).toBe(0);
  });

  it("fences synchronous reads and writes after a cross-tab storage update before the storage event arrives", () => {
    setToken("synthetic-token-a");
    generatedReplies.set("item-race", "Account A pre-event draft");

    // Simulate another tab updating localStorage before this tab receives the queued StorageEvent.
    localStorage.setItem("persona.token", "synthetic-token-b");
    expect([...generatedReplies.entries()]).toEqual([]);
    expect(generatedReplies.has("item-race")).toBe(false);
    expect(generatedReplies.get("item-race")).toBeUndefined();
    expect(generatedReplies.size).toBe(0);

    // Account B writes a fresh draft; the delayed StorageEvent must not evict Account B's draft.
    generatedReplies.set("item-race", "Account B fresh draft");
    window.dispatchEvent(new StorageEvent("storage", { key: "persona.token", storageArea: localStorage }));
    expect(generatedReplies.get("item-race")).toBe("Account B fresh draft");
  });

  it("preserves drafts across same-account cold start, initial credentialOwner read, and idempotent setToken", async () => {
    vi.resetModules();
    localStorage.setItem("persona.token", "synthetic-existing-a");

    const freshApi = await import("../../lib/api");
    const freshCache = await import("./draft-cache");

    freshCache.generatedReplies.set("item-cold", "Cold start draft");
    await flushBinding();
    expect(freshApi.credentialOwner()).toBeTruthy();
    expect(freshCache.generatedReplies.get("item-cold")).toBe("Cold start draft");

    // Idempotent setToken for the same account must not clear cached drafts.
    freshApi.setToken("synthetic-existing-a");
    expect(freshCache.generatedReplies.get("item-cold")).toBe("Cold start draft");

    // Subsequent real switch on the fresh module graph still clears eagerly.
    freshApi.setToken("synthetic-existing-b");
    expect(rawSize(freshCache.generatedReplies)).toBe(0);
  });

  it("falls back to onCredentialChange when subscribeCredentialOwner is omitted in partial mocks", async () => {
    vi.resetModules();
    let capturedListener: ((owner: string) => void) | undefined;
    vi.doMock("../../lib/api", () => ({
      onCredentialChange: (listener: (owner: string) => void) => {
        capturedListener = listener;
        return () => {};
      },
    }));

    try {
      const freshCache = await import("./draft-cache");
      freshCache.generatedReplies.set("item-fallback", "Fallback draft");
      await vi.waitFor(() => {
        expect(capturedListener).toBeTypeOf("function");
      });
      capturedListener?.("credential-next");
      expect(freshCache.generatedReplies.size).toBe(0);
    } finally {
      vi.doUnmock("../../lib/api");
    }
  });

  it("prevents DraftDialog from leaking Account A's cached auto draft or skipping regeneration for Account B", async () => {
    const shared = makeItem();
    const key = itemKey(shared);
    const draftCalls: (string | null)[] = [];

    window.matchMedia = ((media: string) => ({
      matches: false,
      media,
      onchange: null,
      addEventListener() {},
      removeEventListener() {},
      addListener() {},
      removeListener() {},
      dispatchEvent: () => false,
    })) as typeof window.matchMedia;

    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
        const url = String(input);
        const auth = new Headers(init?.headers).get("Authorization");
        if (url.endsWith("/draft")) {
          draftCalls.push(auth);
          if (auth === "Bearer synthetic-token-a") {
            return Promise.resolve(jsonResponse({ text: "Account A private auto draft" }));
          }
          if (auth === "Bearer synthetic-token-b") {
            return Promise.resolve(jsonResponse({ text: "Account B regenerated auto draft" }));
          }
        }
        return Promise.resolve(jsonResponse({}));
      }),
    );

    const host = document.createElement("div");
    document.body.append(host);
    const root = createRoot(host);

    try {
      // Account A opens DraftDialog: generates and caches an automatic reply.
      setToken("synthetic-token-a");
      await act(async () => {
        root.render(createElement(DraftDialog, { item: shared, onClose: () => {} }));
      });
      await act(async () => {
        await Promise.resolve();
      });

      const area = () => host.querySelector<HTMLTextAreaElement>("textarea") ?? document.querySelector<HTMLTextAreaElement>("[role=dialog] textarea");
      expect(area()?.value).toBe("Account A private auto draft");
      expect(generatedReplies.get(key)).toBe("Account A private auto draft");
      expect(draftCalls).toEqual(["Bearer synthetic-token-a"]);

      // Closing and reopening under Account A reuses the cached draft without re-fetching.
      await act(async () => {
        root.render(null);
      });
      await act(async () => {
        root.render(createElement(DraftDialog, { item: shared, onClose: () => {} }));
      });
      expect(area()?.value).toBe("Account A private auto draft");
      expect(draftCalls).toEqual(["Bearer synthetic-token-a"]);

      // Close, switch to Account B, and reopen for an item with the same key.
      await act(async () => {
        root.render(null);
      });
      setToken("synthetic-token-b");
      expect(generatedReplies.has(key)).toBe(false);

      await act(async () => {
        root.render(createElement(DraftDialog, { item: shared, onClose: () => {} }));
      });
      await act(async () => {
        await Promise.resolve();
      });

      expect(area()?.value).toBe("Account B regenerated auto draft");
      expect(area()?.value).not.toContain("Account A");
      expect(draftCalls).toEqual(["Bearer synthetic-token-a", "Bearer synthetic-token-b"]);
    } finally {
      await act(async () => {
        root.unmount();
      });
      host.remove();
    }
  });

  it("stays strictly inside the lazy Inbox chunk with no first-screen or i18n imports", () => {
    const read = (rel: string) => readFileSync(new URL(rel, import.meta.url), "utf8");
    const importsDraftCache = /^import\s[^;]*from\s+["'][^"']*draft-cache["']/m;
    for (const firstScreenFile of [
      "../../lib/api.ts",
      "../../lib/inbox.ts",
      "../../lib/store.ts",
      "../../lib/router.ts",
      "../../App.tsx",
      "../../main.tsx",
    ]) {
      expect(read(firstScreenFile), firstScreenFile).not.toMatch(importsDraftCache);
    }
    expect(read("./draft-cache.ts")).not.toMatch(/from\s+["'][^"']*i18n["']/);
  });
});
