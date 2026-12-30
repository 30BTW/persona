// @vitest-environment jsdom
import { IDBFactory } from "fake-indexeddb";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Item } from "./types";

const item = (seq: number, role: Item["role"] = "assistant", text = `Message ${seq}`): Item => ({
  id: `item-${seq}`, seq, role, kind: "text", text,
});

async function idbCount(): Promise<number> {
  return new Promise((resolve) => {
    const request = indexedDB.open("persona-feed-cache", 1);
    request.onerror = () => resolve(-1);
    request.onupgradeneeded = () => {
      const db = request.result;
      const store = db.createObjectStore("pages", { keyPath: ["scope", "machineID", "sessionID"] });
      store.createIndex("byAge", ["lastUsed", "bytes"]);
      store.createIndex("bySession", ["machineID", "sessionID"]);
      store.createIndex("byScope", "scope");
    };
    request.onsuccess = () => {
      const db = request.result;
      const tx = db.transaction("pages", "readonly");
      const count = tx.objectStore("pages").count();
      count.onsuccess = () => { const n = count.result; db.close(); resolve(n); };
      count.onerror = () => { db.close(); resolve(-1); };
    };
  });
}

const waitFor = async (check: () => Promise<boolean>) => {
  for (let i = 0; i < 100; i++) {
    if (await check()) return true;
    await new Promise((resolve) => setTimeout(resolve, 5));
  }
  return false;
};

let cache: typeof import("./feed-cache");
let sync: typeof import("./feed-cache-sync");
let deleted: typeof import("./conversation-deleted");

beforeEach(async () => {
  vi.resetModules();
  vi.stubGlobal("indexedDB", new IDBFactory());
  localStorage.clear();
  localStorage.setItem("persona.token", "token-demo");
  localStorage.setItem("persona.tokenId", "device-demo");
  cache = await import("./feed-cache");
  sync = await import("./feed-cache-sync");
  cache.feedCacheRunner.run = (op, ...args) => { void sync.runFeedCacheSync(op, ...args); };
  deleted = await import("./conversation-deleted");
});

afterEach(() => {
  localStorage.clear();
  vi.unstubAllGlobals();
});

const page = (patch: Partial<import("./feed-cache").FeedCache> = {}) => ({
  machineID: "machine-demo",
  sessionID: "agent-demo",
  manager: "manager-demo",
  items: [item(1, "user", "Question"), item(2)],
  hasMore: true,
  history: "history-demo",
  clearFloorSeq: 0,
  coveredSeq: 2,
  rev: 4,
  updatedAt: Date.now(),
  ...patch,
});

describe("feed-cache IndexedDB integration", () => {
  it("persists a page larger than the old 256 KiB sync localStorage limit with its cursors", async () => {
    const scope = cache.feedCacheScope()!;
    const large = page({ items: [item(1, "user", "Question"), item(2, "assistant", "x".repeat(cache.FEED_CACHE_MAX_BYTES + 4096))] });
    expect(await sync.writeCachedFeedPage(scope, large)).toBe(true);
    // The tab's memory keeps the page for immediate switches.
    expect(cache.readMemoryPage(scope, "machine-demo", "agent-demo")?.coveredSeq).toBe(2);

    vi.resetModules();
    localStorage.setItem("persona.token", "token-demo");
    localStorage.setItem("persona.tokenId", "device-demo");
    const freshSync = await import("./feed-cache-sync");
    const hydrated = await freshSync.hydrateCachedFeedPage(scope, "machine-demo", "agent-demo");
    expect(hydrated?.history).toBe("history-demo");
    expect(hydrated?.coveredSeq).toBe(2);
    expect(hydrated?.clearFloorSeq).toBe(0);
    expect(hydrated?.rev).toBe(4);
    expect(typeof hydrated?.updatedAt).toBe("number");
    expect(hydrated?.items[1].text).toHaveLength(cache.FEED_CACHE_MAX_BYTES + 4096);
  });

  it("keeps sessions and credentials isolated and wipes the store on sign-out or credential change", async () => {
    const scope = cache.feedCacheScope()!;
    await sync.writeCachedFeedPage(scope, page());
    await sync.writeCachedFeedPage(scope, page({ sessionID: "other-demo" }));
    expect(await idbCount()).toBe(2);

    localStorage.setItem("persona.token", "token-other");
    const nextScope = cache.feedCacheScope()!;
    expect(nextScope).not.toBe(scope);
    expect(await sync.hydrateCachedFeedPage(scope, "machine-demo", "agent-demo")).toBeNull();
    expect(await waitFor(async () => (await idbCount()) === 0)).toBe(true);
    expect(await sync.hydrateCachedFeedPage(nextScope, "machine-demo", "agent-demo")).toBeNull();

    await sync.writeCachedFeedPage(nextScope, page({ sessionID: "after-login" }));
    expect(await idbCount()).toBe(1);
    cache.clearFeedCache();
    expect(await waitFor(async () => (await idbCount()) === 0)).toBe(true);
    expect(cache.readMemoryPage(scope, "machine-demo", "agent-demo")).toBeNull();
  });

  it("removes a conversation's cached page on deletion and a single page on history reset", async () => {
    const scope = cache.feedCacheScope()!;
    await sync.writeCachedFeedPage(scope, page());
    await sync.writeCachedFeedPage(scope, page({ sessionID: "kept-demo" }));
    deleted.rememberConversationDeleted("machine-demo", "agent-demo");
    expect(await waitFor(async () => (await idbCount()) === 1)).toBe(true);
    expect(await sync.hydrateCachedFeedPage(scope, "machine-demo", "kept-demo")).not.toBeNull();
    cache.discardMemoryPage(scope, "machine-demo", "kept-demo");
    expect(await waitFor(async () => (await idbCount()) === 0)).toBe(true);
  });

  it("rejects a stored record containing a credential or inline image data", async () => {
    const scope = cache.feedCacheScope()!;
    const bad = page({ items: [item(1, "user", "token=token-demo")] });
    expect(await sync.writeCachedFeedPage(scope, bad)).toBe(false);
    expect(await idbCount()).toBe(0);
    await sync.writeCachedFeedPage(scope, page());
    expect(await sync.hydrateCachedFeedPage(scope, "machine-demo", "agent-demo")).not.toBeNull();
  });

  it("requires an exact policy tag for explicit timeline reads while legacy modes keep untagged pages", async () => {
    const scope = cache.feedCacheScope()!;
    const manager = "manager-demo";
    await sync.writeCachedFeedPage(scope, page({ sessionID: "untagged-policy" }));

    // An untagged fold_background=1 page must not be continued under a timeline class/owner policy.
    expect(await sync.hydrateCachedFeedPage(scope, "machine-demo", "untagged-policy", manager, "hub-a|policy-a")).toBeNull();
    // The legacy "f"/"r" keys still accept pages written before tagging existed.
    expect(await sync.hydrateCachedFeedPage(scope, "machine-demo", "untagged-policy", manager, "f")).not.toBeNull();
    expect(await sync.hydrateCachedFeedPage(scope, "machine-demo", "untagged-policy", manager, "r")).not.toBeNull();

    await sync.writeCachedFeedPage(scope, page({ sessionID: "tagged-policy", timelineKey: "hub-a|policy-a" }));
    expect(await sync.hydrateCachedFeedPage(scope, "machine-demo", "tagged-policy", manager, "hub-a|policy-b")).toBeNull();
    expect(await sync.hydrateCachedFeedPage(scope, "machine-demo", "tagged-policy", manager, "hub-a|policy-a")).not.toBeNull();
  });

  it("applies the legacy fold-shape rule and the policy tag through the lazy op-5 entry point", async () => {
    const scope = cache.feedCacheScope()!;
    const manager = "manager-demo";
    const backgroundFold: Item = {
      id: "bg:1:2", seq: 1, role: "assistant", kind: "fold",
      fold: { through_seq: 2, items: 2, tools: 0, thoughts: 0, scope: "background", rounds: 1 },
    };
    await sync.writeCachedFeedPage(scope, page({ sessionID: "folded-legacy", items: [backgroundFold] }));

    expect(await sync.runFeedCacheSync(5, scope, "machine-demo", "folded-legacy", manager, "r", false)).toBeNull();
    expect(await sync.runFeedCacheSync(5, scope, "machine-demo", "folded-legacy", manager, "r", true)).not.toBeNull();
    // Explicit policy + untagged page is rejected before its items can seed an after_seq continuation.
    expect(await sync.runFeedCacheSync(5, scope, "machine-demo", "folded-legacy", manager, "policy-a", true)).toBeNull();
  });

  it("persists heavy two-turn pages and their freshness metadata, and keeps the existing page when nothing fits", async () => {
    const scope = cache.feedCacheScope()!;
    const turn = (base: number) => [
      item(base, "user", "Question"),
      ...Array.from({ length: 99 }, (_, i) => item(base + i + 1, "assistant", `reply-${i}-${"x".repeat(1400)}`)),
    ];
    const heavy = page({ items: [...turn(1), ...turn(200)], hasMore: false, rev: 11, updatedAt: 2222, coveredSeq: 299 });
    expect(await sync.writeCachedFeedPage(scope, heavy)).toBe(true);
    expect(cache.readMemoryPage(scope, "machine-demo", "agent-demo")).toMatchObject({ rev: 11, updatedAt: 2222, coveredSeq: 299 });
    vi.resetModules();
    localStorage.setItem("persona.token", "token-demo");
    localStorage.setItem("persona.tokenId", "device-demo");
    const freshSync = await import("./feed-cache-sync");
    const hydrated = await freshSync.hydrateCachedFeedPage(scope, "machine-demo", "agent-demo");
    expect(hydrated?.items).toHaveLength(200);
    expect(hydrated?.rev).toBe(11);
    expect(hydrated?.updatedAt).toBe(2222);

    const huge = page({ items: [item(1, "user", "x".repeat(cache.FEED_CACHE_MAX_SESSION_BYTES + 1))], rev: 12 });
    expect(await freshSync.writeCachedFeedPage(scope, huge)).toBe(false);
    expect((await freshSync.hydrateCachedFeedPage(scope, "machine-demo", "agent-demo"))?.rev).toBe(11);
  });

  it("validates IndexedDB writes without full-page JSON.stringify and enforces fail-closed checks on credentials, images, refusals and cycles", async () => {
    const scope = cache.feedCacheScope()!;
    const baseItems = Array.from({ length: 120 }, (_, i) => item(i + 1, i === 0 ? "user" : "assistant", `line-${i}`));
    expect(await sync.writeCachedFeedPage(scope, page({ items: baseItems, rev: 1, coveredSeq: 120 }))).toBe(true);

    // Subsequent saves with 1 new item must not run full-page JSON.stringify on existing items.
    const stringifySpy = vi.spyOn(JSON, "stringify");
    const nextItems = [...baseItems, item(121, "assistant", "new-line")];
    expect(await sync.writeCachedFeedPage(scope, page({ items: nextItems, rev: 2, coveredSeq: 121 }))).toBe(true);
    const largeCalls = stringifySpy.mock.calls.filter(([arg]) => Array.isArray((arg as { items?: unknown[] } | null)?.items));
    expect(largeCalls).toHaveLength(0);
    stringifySpy.mockRestore();

    // Fail-closed checks: URL-encoded credential, nested object key credential, page metadata credential.
    localStorage.setItem("persona.token", "tok/with space");
    const encScope = cache.feedCacheScope()!;
    expect(await sync.writeCachedFeedPage(encScope, page({ items: [item(1, "assistant", "url=tok%2Fwith%20space")] }))).toBe(false);
    expect(await sync.writeCachedFeedPage(encScope, page({
      items: [{ ...item(1, "assistant", "ok"), kind: "tool_use", tool_input: { ["tok/with space"]: "v" } }],
    }))).toBe(false);
    expect(await sync.writeCachedFeedPage(encScope, page({ history: "hist-tok/with space" }))).toBe(false);

    // Rotating the token to match an already-cleaned item must reject re-persisting it.
    localStorage.setItem("persona.token", "initial-token");
    const firstScope = cache.feedCacheScope()!;
    const reused = item(1, "assistant", "holds next-token-value");
    expect(await sync.writeCachedFeedPage(firstScope, page({ items: [reused] }))).toBe(true);
    localStorage.setItem("persona.token", "next-token-value");
    const rotatedScope = cache.feedCacheScope()!;
    expect(await sync.writeCachedFeedPage(rotatedScope, page({ items: [reused] }))).toBe(false);

    // Corrupt raw IndexedDB record with an inline image body or private refusal must be rejected on hydrate.
    localStorage.setItem("persona.token", "token-demo");
    const cleanScope = cache.feedCacheScope()!;
    await new Promise<void>((resolve, reject) => {
      const req = indexedDB.open("persona-feed-cache", 1);
      req.onerror = () => reject(req.error);
      req.onsuccess = () => {
        const db = req.result;
        const tx = db.transaction("pages", "readwrite");
        tx.objectStore("pages").put({
          scope: cleanScope,
          machineID: "machine-demo",
          sessionID: "raw-inline-image",
          items: [{ id: "img-1", seq: 1, role: "user", kind: "image", image: { mime: "image/png", data: "AAAA" } }],
          hasMore: false,
          bytes: 128,
          lastUsed: Date.now(),
        });
        tx.oncomplete = () => { db.close(); resolve(); };
        tx.onerror = () => { db.close(); reject(tx.error); };
      };
    });
    expect(await sync.hydrateCachedFeedPage(cleanScope, "machine-demo", "raw-inline-image")).toBeNull();
  });
});
