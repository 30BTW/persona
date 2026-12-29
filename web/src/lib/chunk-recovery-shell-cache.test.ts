// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { clearShellCache, SHELL_CACHE_NAME } from "./chunk-recovery";

function mockCacheStorage(initial: Record<string, string>) {
  const entries = new Map<string, Response>(
    Object.entries(initial).map(([k, v]) => [k, new Response(v, { headers: { "Content-Type": "text/html" } })]),
  );
  const bucketDeletes: string[] = [];
  const entryDeletes: string[] = [];
  const cache = {
    match: async (req: RequestInfo | URL) => entries.get(String(req))?.clone(),
    delete: async (req: RequestInfo | URL) => {
      const k = String(req);
      entryDeletes.push(k);
      return entries.delete(k);
    },
  };
  vi.stubGlobal("caches", {
    open: vi.fn(async (name: string) => {
      expect(name).toBe(SHELL_CACHE_NAME);
      return cache;
    }),
    delete: vi.fn(async (name: string) => {
      bucketDeletes.push(name);
      entries.clear();
      return true;
    }),
  });
  return { entries, bucketDeletes, entryDeletes };
}

afterEach(() => {
  document.head.innerHTML = "";
  document.body.innerHTML = "";
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

describe("clearShellCache (#48590)", () => {
  it("deletes only `/` without deleting the cache bucket when the cached shell matches this stale page", async () => {
    document.head.innerHTML = '<script type="module" src="./assets/main-old.js"></script>';
    const mock = mockCacheStorage({
      "/": '<html><head><script type="module" src="./assets/main-old.js"></script></head></html>',
      "/app-icon-64.png": "icon",
    });

    await clearShellCache();

    expect(mock.bucketDeletes).toEqual([]);
    expect(mock.entryDeletes).toEqual(["/"]);
    expect(mock.entries.has("/")).toBe(false);
    expect(mock.entries.has("/app-icon-64.png")).toBe(true);
  });

  it("preserves a newer build's cached shell when this stale page runs an older entry script", async () => {
    document.head.innerHTML = '<script type="module" src="./assets/main-old.js"></script>';
    const mock = mockCacheStorage({
      "/": '<html><head><script type="module" src="./assets/main-new.js"></script></head></html>',
    });

    await clearShellCache();

    expect(mock.bucketDeletes).toEqual([]);
    expect(mock.entryDeletes).toEqual([]);
    expect(await mock.entries.get("/")?.text()).toContain("main-new.js");
  });

  it("still deletes `/` when the cached HTML has no app assets or the document has no entry script", async () => {
    document.head.innerHTML = '<script type="module" src="./assets/main-old.js"></script>';
    const poisoned = mockCacheStorage({ "/": "<html><body>sign in</body></html>" });
    await clearShellCache();
    expect(poisoned.entryDeletes).toEqual(["/"]);

    document.head.innerHTML = "";
    const noEntry = mockCacheStorage({
      "/": '<html><head><script type="module" src="./assets/main-any.js"></script></head></html>',
    });
    await clearShellCache();
    expect(noEntry.entryDeletes).toEqual(["/"]);
  });

  it("falls back to caches.delete when caches.open is unavailable", async () => {
    const deleted: string[] = [];
    vi.stubGlobal("caches", {
      delete: async (name: string) => {
        deleted.push(name);
        return true;
      },
    });
    await clearShellCache();
    expect(deleted).toEqual([SHELL_CACHE_NAME]);
  });
});
